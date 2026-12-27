package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/deweysasser/freecad-librarian/internal/fcstd"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

const (
	maxText  = 20_000    // how much of a note can be searched, in bytes
	maxFiles = 20_000    // in one index; matching the names of many more takes minutes
	maxNames = 1_000_000 // looked at in one folder and those in it
)

const (
	problemMissing = "Your folder can't be read. The list is kept as it was until the folder is back."
	problemEmpty   = "Your folder is empty. The list is kept as it was, in case the files are only missing for now. If you removed them all, ask the operator to accept that."
	problemMany    = "Your folder has too many files. The list is kept as it was."
	problemUnseen  = "No file in your folder can be read just now: what is there is too large, or not readable. The list is kept as it was."
	problemIndex   = "The list could not be brought up to date. This is tried again every minute."

	unreadWords = "of your files or folders can't be read."
)

var (
	errTooMany = errors.New("too many files")
	errMoving  = errors.New("the file is changing")
)

// stat is what tells whether a file has changed.
type stat struct {
	size, modified int64
	// The store does not have these, so both are 0 for a file that this run has not seen yet.
	inode   uint64
	changed int64 // when the file or what is said of it changed; no program can set it
}

func statOf(info fs.FileInfo) stat {
	s := stat{size: info.Size(), modified: info.ModTime().UnixNano()}
	if sys, ok := info.Sys().(*syscall.Stat_t); ok {
		s.inode, s.changed = sys.Ino, sys.Ctim.Nano()
	}
	return s
}

// same tells whether nothing speaks for a change from s to t.
func (s stat) same(t stat) bool {
	if s.inode == 0 {
		t.inode, t.changed = 0, 0
	}
	return s == t
}

// file is a file as it was when it was last still.
type file struct {
	store.Entry      // without a note's text once the store has it
	stat        stat // as it was read
	// It is from an earlier run, which may have failed to store a note's text, or did not know the links.
	reread bool
}

// follower keeps one account's index in step with its folder. Only run uses it, except for the
// last few fields.
type follower struct {
	l       *Library
	account store.Account

	known     map[string]file      // what the index has, or gets when all files are still; nil before the first look
	seen      map[string]stat      // the files at the last look
	since     map[string]time.Time // when a file that is not still yet, or not gone for long enough, was first seen so
	unsettled time.Time            // when files began to hold up the index, or it last changed without waiting for them
	looked    time.Duration        // how long the last look took

	watcher *fsnotify.Watcher // nil without events
	watched map[string]bool

	stop  context.CancelFunc
	done  chan struct{}
	woken chan struct{}

	problem     string    // guarded by l.mu
	acceptEmpty bool      // guarded by l.mu
	scanned     time.Time // guarded by l.mu; when a scan was last completed
}

func newFollower(l *Library, a store.Account) *follower {
	return &follower{l: l, account: a, since: map[string]time.Time{}, done: make(chan struct{}), woken: make(chan struct{}, 1)}
}

// scan looks at the folder once, and brings the index up to date if the files are still. It
// returns when to look again.
//
// The index changes only when every change in the folder has settled, as the store decides from
// what moves together who may see it. When something never settles, the rest is indexed after
// pace.patience, and then that often; what is not still keeps its place in the index, or waits.
// While a version is not still, every new or changed export and note waits too, in every folder,
// for as long as that lasts.
func (f *follower) scan(ctx context.Context, now time.Time) time.Duration {
	pace := f.l.pace
	if f.known == nil {
		if err := f.load(ctx); err != nil {
			return f.hold(ctx, problemIndex, err)
		}
	}
	folder, err := f.l.Folder(f.account)
	if err != nil {
		return f.hold(ctx, problemMissing, err)
	}
	defer folder.Close()
	start := time.Now()
	s, err := f.look(ctx, folder)
	f.looked = time.Since(start)
	if errors.Is(err, errTooMany) {
		for _, p := range s.uploads { // or what a crash has left there would never go
			f.l.sweep(ctx, f.account, folder, p, now)
		}
		return f.hold(ctx, problemMany, err)
	}
	if err != nil {
		return f.hold(ctx, problemMissing, err)
	}
	for _, p := range s.uploads {
		f.l.sweep(ctx, f.account, folder, p, now)
	}
	next := pace.rescan
	if f.watcher != nil && f.unwatch(s.watched) {
		next = pace.debounce
	}

	f.compare(s, now)
	f.l.mu.Lock()
	was := f.problem
	f.l.mu.Unlock()
	if (was == problemMissing || was == problemMany) && len(s.files) > 0 {
		f.setProblem(ctx, "", nil)
	}
	if f.waits(now) {
		return min(next, f.wait(now))
	}
	entries, unread, err := f.read(ctx, folder, now)
	if err != nil {
		return next // ctx has ended
	}
	for _, p := range s.unseen {
		kind, _ := kindOf(path.Base(p))
		if i := slices.IndexFunc(entries, func(e store.Entry) bool { return e.Path == p }); i >= 0 {
			entries[i].Unseen = true // what it was before it grew so large
		} else {
			entries = append(entries, store.Entry{Path: p, Kind: kind, Unseen: true})
		}
	}
	if len(f.since) == 0 {
		f.unsettled = time.Time{} // and not before, as a file may change at every read
	}
	if f.waits(now) { // something changed while it was read
		return min(next, f.wait(now))
	}
	if len(entries) > 0 && !slices.ContainsFunc(entries, func(e store.Entry) bool { return !e.Unseen }) {
		return f.hold(ctx, problemUnseen, nil) // and the files may only be missing for now, as for an empty folder
	}
	if len(entries) == 0 {
		if held, err := f.holdsEmpty(ctx); err != nil {
			return f.hold(ctx, problemIndex, err)
		} else if held {
			return f.hold(ctx, problemEmpty, nil)
		}
	}
	if f.l.replacing != nil {
		f.l.replacing()
	}
	changed, err := f.l.st.Replace(ctx, f.account.ID, entries)
	if err != nil {
		return f.hold(ctx, problemIndex, err)
	}
	if changed {
		f.l.log.Info().Str("account", f.account.ID).Int("files", len(entries)).Dur("took", time.Since(start)).Msg("Indexed")
		f.note(ctx)
	}
	for p, was := range f.known {
		if _, there := f.seen[p]; !there && f.since[p].IsZero() {
			delete(f.known, p)
		} else if was.Text != "" {
			was.Text, was.TextUnknown = "", true
			f.known[p] = was
		}
	}
	var problems []string
	if unread += len(s.unread); unread > 0 {
		problems = append(problems, fmt.Sprintf("%d "+unreadWords+" What was known of them is kept.", unread))
	}
	if s.large > 0 {
		problems = append(problems, fmt.Sprintf("%d of your files are larger than %d MB and are not listed.", s.large, fcstd.MaxFile>>20))
	}
	f.setProblem(ctx, strings.Join(problems, " "), nil)
	f.l.mu.Lock()
	f.scanned = now
	f.l.mu.Unlock()
	if len(f.since) > 0 {
		f.unsettled = now
		return min(next, f.wait(now))
	}
	return next
}

// load starts from the index of an earlier run, so that nothing unchanged is read or waited for.
func (f *follower) load(ctx context.Context) error {
	entries, err := f.l.st.Entries(ctx, f.account.ID)
	if err != nil {
		return err
	}
	f.known, f.seen = map[string]file{}, map[string]stat{}
	for _, e := range entries {
		s := stat{size: e.Size}
		if !e.ModTime.IsZero() { // the store's word for 1970
			s.modified = e.ModTime.UnixNano()
		}
		note := e.Kind == store.KindNote
		e.TextUnknown = note
		f.known[e.Path] = file{Entry: e, stat: s, reread: note || slices.Contains(e.Links, fcstd.Unknown)}
		f.seen[e.Path] = s
	}
	return nil
}

// sighting is what one look at a folder finds.
type sighting struct {
	files   map[string]stat
	unread  map[string]bool // folders
	large   int             // files left out
	unseen  []string        // versions among them
	uploads []string        // under way, or left by a crash
	watched map[string]bool
}

// look finds every file that belongs in the index, without reading any. With errTooMany it gives what it has found.
func (f *follower) look(ctx context.Context, folder *os.Root) (*sighting, error) {
	s := &sighting{files: map[string]stat{}, unread: map[string]bool{}, watched: map[string]bool{}}
	names := 0
	for dirs := []string{"."}; len(dirs) > 0; {
		dir := dirs[len(dirs)-1]
		dirs = dirs[:len(dirs)-1]
		f.watch(dir, s.watched) // first, so that nothing falls between looking and watching
		err := readDir(folder, dir, func(d fs.DirEntry) error {
			if names++; names > maxNames {
				return errTooMany
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			p := path.Join(dir, d.Name())
			kind, wanted := kindOf(d.Name())
			switch {
			case d.Type().IsRegular() && uploadID(d.Name()) != "":
				s.uploads = append(s.uploads, p)
			case d.IsDir() && !ignored(d.Name()):
				if strings.Count(p, "/") >= fcstd.MaxDepth {
					s.unread[p] = true
				} else {
					dirs = append(dirs, p)
				}
			case d.Type().IsRegular() && wanted:
				info, err := folder.Lstat(p)
				if errors.Is(err, fs.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
					return nil
				}
				if err != nil {
					return err
				}
				if len(s.files)+len(s.unseen) == maxFiles {
					return errTooMany
				}
				if info.Size() > fcstd.MaxFile {
					s.large++
					if store.Unseeable(p, kind) {
						s.unseen = append(s.unseen, p)
					}
					return nil
				}
				if len(s.files)+len(s.unseen) == maxFiles {
					return errTooMany
				}
				s.files[p] = statOf(info)
			}
			return nil
		})
		switch {
		case err == nil:
		case dir == "." || errors.Is(err, errTooMany) || ctx.Err() != nil:
			return s, err
		case !errors.Is(err, fs.ErrNotExist):
			s.unread[dir] = true
		}
	}
	return s, nil
}

// readDir calls each for everything in a folder. It holds only a part of a large one in memory.
func readDir(folder *os.Root, dir string, each func(fs.DirEntry) error) error {
	want, err := fcstd.Lstat(folder, dir)
	if err != nil {
		return err
	}
	d, err := folder.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer d.Close()
	if got, err := d.Stat(); err != nil || !os.SameFile(got, want) {
		return errMoving
	}
	for {
		some, err := d.ReadDir(1000)
		for _, e := range some {
			if err := each(e); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// ignored are names that no file or folder in an index has.
func ignored(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "~syncthing~") ||
		strings.EqualFold(path.Ext(name), ".FCBak")
}

// kindOf tells what a file is by its name, and whether it belongs in the index at all.
func kindOf(name string) (kind string, ok bool) {
	if ignored(name) {
		return "", false
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".fcstd":
		kind = store.KindDesign
	case ".3mf", ".stl", ".step", ".stp":
		kind = store.KindExport
	case ".md":
		kind = store.KindNote
	default:
		return "", false
	}
	if store.Conflict(name) {
		kind = store.KindConflict
	}
	return kind, true
}

// compare finds what has changed since the last look, and what has been still for long enough.
func (f *follower) compare(s *sighting, now time.Time) {
	for p, was := range f.seen {
		if _, there := s.files[p]; there {
			continue
		}
		if s.hides(p) {
			s.files[p] = was
			continue
		}
		f.since[p] = now
	}
	for p, is := range s.files {
		was, there := f.seen[p]
		if !there || was.size != is.size || was.modified != is.modified {
			f.since[p] = now // read tells the rest: another inode alone only means to read it again
		} else if k, ok := f.known[p]; ok && was.inode == 0 {
			k.stat = is // from now on another file in its place is noticed
			f.known[p] = k
		}
	}
	f.seen = s.files
	for p, t := range f.since {
		if now.Sub(t) >= f.l.pace.settle {
			delete(f.since, p)
		}
	}
}

// hides tells whether a path is in a folder that could not be read.
func (s *sighting) hides(p string) bool {
	for len(s.unread) > 0 && p != "." {
		p = path.Dir(p)
		if s.unread[p] {
			return true
		}
	}
	return false
}

// waits tells whether the index should wait for files to become still.
func (f *follower) waits(now time.Time) bool {
	if len(f.since) == 0 {
		return false
	}
	if f.unsettled.IsZero() {
		f.unsettled = now
	}
	return now.Sub(f.unsettled) < f.l.pace.patience
}

// wait is how long until every file may be still, or patience ends.
func (f *follower) wait(now time.Time) time.Duration {
	var last time.Time
	for _, t := range f.since {
		if t.After(last) {
			last = t
		}
	}
	return min(last.Add(f.l.pace.settle).Sub(now), f.unsettled.Add(f.l.pace.patience).Sub(now))
}

// read gives the entries for the index. It reads the files that are new or have changed, once
// they are still. unread counts those that it can't.
//
// While any version is not still, the other new and changed files wait with it. They may be made from it, and what is
// new to a public design is shared, before it is known whether others may see the version. That holds for all folders,
// as a copy of the same content elsewhere must be known when one is shared. So versions are read first.
func (f *follower) read(ctx context.Context, folder *os.Root, now time.Time) (entries []store.Entry, unread int, err error) {
	var versions, others []string
	for p := range f.seen {
		if kind, _ := kindOf(path.Base(p)); store.Unseeable(p, kind) {
			versions = append(versions, p)
		} else {
			others = append(others, p)
		}
	}
	busy := slices.ContainsFunc(slices.Collect(maps.Keys(f.since)), func(p string) bool {
		kind, _ := kindOf(path.Base(p))
		return store.Unseeable(p, kind)
	})
	for _, p := range append(versions, others...) {
		is := f.seen[p]
		kind, _ := kindOf(path.Base(p))
		version := store.Unseeable(p, kind)
		_, moving := f.since[p]
		moving = moving || busy && !version
		was, known := f.known[p]
		unreadable := false
		if !moving && (!known || was.reread || !was.stat.same(is)) {
			e, err := f.readFile(ctx, folder, p, is)
			switch {
			case ctx.Err() != nil:
				return nil, 0, ctx.Err()
			case err == nil:
				was, known = file{Entry: e, stat: is}, true
				f.known[p] = was
			case errors.Is(err, errMoving) || errors.Is(err, fs.ErrNotExist):
				f.since[p] = now
				busy = busy || version
			default:
				unread++
				unreadable = true
			}
		}
		// What is made from a version that can't be read must not be shared as if it were not there.
		switch {
		case known:
			e := was.Entry
			e.Unseen = unreadable && version
			entries = append(entries, e)
		case unreadable && version:
			entries = append(entries, store.Entry{Path: p, Kind: kind, Unseen: true})
		}
	}
	for p, was := range f.known {
		if _, there := f.seen[p]; there {
			continue
		}
		if _, moving := f.since[p]; moving {
			entries = append(entries, was.Entry)
		}
	}
	return entries, unread, nil
}

// readFile reads a file, unless it is not, or does not stay, as it was seen.
func (f *follower) readFile(ctx context.Context, folder *os.Root, p string, seen stat) (store.Entry, error) {
	r, err := fcstd.Open(folder, p)
	if err != nil {
		return store.Entry{}, err
	}
	defer r.Close()
	if f.l.reading != nil {
		f.l.reading(p)
	}
	kind, _ := kindOf(path.Base(p))
	hash := sha256.New()
	var text strings.Builder
	var to io.Writer = hash
	if kind == store.KindNote {
		to = io.MultiWriter(hash, &head{&text, maxText})
	}
	n, err := io.Copy(to, io.LimitReader(untilDone{ctx, r}, seen.size+1))
	if err != nil {
		return store.Entry{}, err
	}
	var links []string
	if strings.EqualFold(path.Ext(p), ".fcstd") {
		if links, err = fcstd.Links(ctx, r, p); err != nil {
			return store.Entry{}, err
		}
	}
	info, err := r.Stat() // last, so that the hash and the links are of the same content
	if err != nil {
		return store.Entry{}, err
	}
	if n != seen.size || !seen.same(statOf(info)) {
		return store.Entry{}, errMoving
	}
	return store.Entry{
		Path: p, Size: n, ModTime: info.ModTime(), SHA256: hex.EncodeToString(hash.Sum(nil)), Kind: kind, Text: text.String(), Links: links,
	}, nil
}

// head keeps the first bytes written to it.
type head struct {
	to   *strings.Builder
	left int
}

func (h *head) Write(p []byte) (int, error) {
	n := min(len(p), h.left)
	h.left -= n
	h.to.Write(p[:n])
	return len(p), nil
}

// untilDone reads until its context ends.
type untilDone struct {
	ctx context.Context
	r   io.Reader
}

func (u untilDone) Read(p []byte) (int, error) {
	if err := u.ctx.Err(); err != nil {
		return 0, err
	}
	return u.r.Read(p)
}

// holdsEmpty tells whether an empty folder must not empty the index. It asks the store, as
// another program may have emptied the index for the operator.
func (f *follower) holdsEmpty(ctx context.Context) (bool, error) {
	f.l.mu.Lock()
	accepted := f.acceptEmpty
	f.l.mu.Unlock()
	if accepted {
		return false, nil
	}
	had, err := f.l.st.Entries(ctx, f.account.ID)
	return len(had) > 0, err
}

// hold leaves the index as it is, and says why.
func (f *follower) hold(ctx context.Context, problem string, err error) time.Duration {
	f.unsettled = time.Time{} // files that come back have all the time to settle
	if ctx.Err() == nil {
		f.setProblem(ctx, problem, err)
	}
	return f.l.pace.retry
}

func (f *follower) setProblem(ctx context.Context, problem string, err error) {
	f.l.mu.Lock()
	was := f.problem
	f.problem = problem
	if problem != problemEmpty {
		f.acceptEmpty = false
	}
	f.l.mu.Unlock()
	if was == problem {
		return
	}
	if problem == "" {
		f.l.log.Info().Str("account", f.account.ID).Msg("The folder is well again")
	} else {
		f.l.log.Warn().Str("account", f.account.ID).AnErr("cause", cause(err)).Msg(problem)
	}
	f.note(ctx)
}

// note tells the reader of Changed.
func (f *follower) note(ctx context.Context) {
	select {
	case f.l.notes <- f.account.ID:
	case <-ctx.Done():
	}
}

// cause is an error without the path it is about, which does not belong in a log.
func cause(err error) error {
	var p *fs.PathError
	if errors.As(err, &p) {
		return p.Err
	}
	return err
}
