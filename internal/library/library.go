// Package library follows each account's folder of designs and keeps the index in step with it.
package library

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/deweysasser/freecad-librarian/internal/fcstd"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

// pace says how long to wait for what.
type pace struct {
	settle   time.Duration // how long a file must be still before it is read
	patience time.Duration // how long files that keep changing may hold up the others
	debounce time.Duration // from an event to a look at the folder
	retry    time.Duration // from a problem to the next look
	rescan   time.Duration // in case an event was missed
	accounts time.Duration // between looks for new accounts
}

var usual = pace{
	settle:   5 * time.Second,
	patience: time.Minute,
	debounce: 500 * time.Millisecond,
	retry:    time.Minute,
	rescan:   10 * time.Minute,
	accounts: 5 * time.Second,
}

// Library follows the folders of all accounts, each on its own, so that trouble with one does
// not hold up another.
type Library struct {
	// ReplacedDir is for the files that uploads replace. Set it before Run and Upload; nothing else may
	// write there.
	ReplacedDir string

	root    string
	st      *store.Store
	log     zerolog.Logger
	pace    pace
	changed chan string
	notes   chan string // from followers, for deliver
	warned  sync.Once   // that not everything can be watched

	turns    sync.Map   // by account ID, a *sync.Mutex for giving uploads their names
	arriving sync.Map   // the IDs of uploads that are under way
	stuck    sync.Map   // the IDs of uploads that have left a file which can't be dealt with, once that is logged
	hashes   sync.Map   // the SHA-256 of each file that an upload has left, by its stat, so that it is read once
	aging    sync.Mutex // held while replaced files go by their age, or one gets more time
	spoiled  sync.Map   // the IDs of replaced files whose description can't be read, once that is logged

	// For tests.
	deaf      bool                 // to events
	reading   func(path string)    // called while a file is open to be read
	replacing func()               // called before each store.Replace
	swapping  func(moment string)  // called "before" an upload is swapped in, before that is undone, when the place is "empty" then, and before one is to "create" a file
	syncing   func(*os.File) error // instead of (*os.File).Sync, for a folder that got a file
	removing  func() error         // called before an upload's temporary file is removed, which its error prevents

	mu        sync.Mutex
	followers map[string]*follower // by account ID

	disabled map[string]bool // for follow only: the accounts that were when it last looked
}

// New prepares to follow the folders in root. Nothing happens before Run.
func New(root string, st *store.Store, log zerolog.Logger) *Library {
	return &Library{
		root:      root,
		st:        st,
		log:       log,
		pace:      usual,
		changed:   make(chan string),
		notes:     make(chan string),
		followers: map[string]*follower{},
		disabled:  map[string]bool{},
	}
}

// Run keeps the index in step with the folders until ctx ends, and then returns nil. An account
// that is created meanwhile is followed too. Call it once.
func (l *Library) Run(ctx context.Context) error {
	var running sync.WaitGroup
	defer running.Wait()
	running.Go(func() { l.deliver(ctx) })
	running.Go(func() {
		for ctx.Err() == nil {
			l.cleanReplaced(time.Now())
			l.purge(ctx, time.Now())
			select {
			case <-ctx.Done():
			case <-time.After(time.Hour):
			}
		}
	})
	tick := time.NewTicker(l.pace.accounts)
	defer tick.Stop()
	for {
		if err := l.follow(ctx, &running); err != nil && ctx.Err() == nil {
			l.log.Err(err).Msg("Can't list the accounts to follow")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// follow starts a follower for each account that has none, or whose folder is another now, or has
// become read-only or writable.
func (l *Library) follow(ctx context.Context, running *sync.WaitGroup) error {
	accounts, err := l.st.Accounts(ctx)
	if err != nil {
		return err
	}
	for _, a := range accounts {
		// The operator's command works on the database alone, and pages that are open must hear of it.
		if was, known := l.disabled[a.ID]; known && was != a.Disabled {
			select {
			case l.notes <- a.ID:
			case <-ctx.Done():
				return nil
			}
		}
		l.disabled[a.ID] = a.Disabled
		l.mu.Lock()
		old := l.followers[a.ID]
		l.mu.Unlock()
		if old != nil {
			if old.account.Dir == a.Dir && old.account.ReadOnly == a.ReadOnly {
				continue
			}
			old.stop()
			<-old.done
		}
		f := newFollower(l, a)
		ctx, stop := context.WithCancel(ctx)
		f.stop = stop
		l.mu.Lock()
		l.followers[a.ID] = f
		l.mu.Unlock()
		running.Go(func() { f.run(ctx) })
	}
	return nil
}

// Changed gives the ID of an account each time its index or its Problem has changed. Changes
// that nobody has received yet are given once. It is for a single reader.
func (l *Library) Changed() <-chan string { return l.changed }

// deliver keeps notes for the reader of Changed, so that a slow one holds up nobody.
func (l *Library) deliver(ctx context.Context) {
	var waiting []string
	for {
		var out chan string
		var first string
		if len(waiting) > 0 {
			out, first = l.changed, waiting[0]
		}
		select {
		case <-ctx.Done():
			return
		case id := <-l.notes:
			if !slices.Contains(waiting, id) {
				waiting = append(waiting, id)
			}
		case out <- first:
			waiting = waiting[1:]
		}
	}
}

// Folder opens an account's folder. Close it after use.
func (l *Library) Folder(a store.Account) (*os.Root, error) {
	root, err := os.OpenRoot(l.root)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	refused := &fs.PathError{Op: "open", Path: a.Dir, Err: errors.New("not a folder in the library, or a symlink")}
	// One plain name, as "." has everyone's files, and "ann/x" would have some of ann's.
	if !filepath.IsLocal(a.Dir) || a.Dir == "." || strings.Contains(a.Dir, "/") {
		return nil, refused
	}
	want, err := root.Lstat(a.Dir)
	if err != nil {
		return nil, err
	}
	if !want.IsDir() {
		return nil, refused
	}
	folder, err := root.OpenRoot(a.Dir)
	if err != nil {
		return nil, err
	}
	if got, err := folder.Stat("."); err != nil || !os.SameFile(got, want) {
		_ = folder.Close()
		return nil, refused
	}
	return folder, nil
}

// Open opens a file of an account for reading. It refuses a path with a symlink in any part.
// It does not ask who wants it: take the path from what the store shows that person.
func (l *Library) Open(a store.Account, path string) (*os.File, error) {
	folder, err := l.Folder(a)
	if err != nil {
		return nil, err
	}
	defer folder.Close()
	return fcstd.Open(folder, path)
}

// Problem says, for its owner, why an account's index is held or lacks some files, or "".
func (l *Library) Problem(account string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f := l.followers[account]; f != nil {
		return f.problem
	}
	return ""
}

// Kind names in a word why an account's index is not up to date, for a metric: "missing", "empty", "many", "index",
// "unread" or "large". It is "" if there is no problem. "large" is the least, and only there if there is no other.
func (l *Library) Kind(account string) string {
	problem := l.Problem(account)
	switch problem {
	case "":
		return ""
	case problemMissing:
		return "missing"
	case problemEmpty:
		return "empty"
	case problemMany:
		return "many"
	case problemIndex:
		return "index"
	}
	if strings.Contains(problem, unreadWords) {
		return "unread"
	}
	return "large"
}

// Scanned says when the index of each account was last known to be in step with its folder, by the
// account's ID. The time is zero if it never was since the start.
func (l *Library) Scanned() map[string]time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	times := map[string]time.Time{}
	for id, f := range l.followers {
		times[id] = f.scanned
	}
	return times
}

// AcceptEmpty lets the index of an account become empty, once, if it is held at this moment
// because the folder is. Otherwise it does nothing: a permission kept for later could let a
// missing disk empty the index.
func (l *Library) AcceptEmpty(account string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f := l.followers[account]; f != nil && f.problem == problemEmpty {
		f.acceptEmpty = true
		f.wake()
	}
}

// Empty tells whether an account's folder is there and has nothing that belongs in the index, not
// even a file or folder that can't be listed. It needs no Run.
func (l *Library) Empty(ctx context.Context, a store.Account) (bool, error) {
	folder, err := l.Folder(a)
	if err != nil {
		return false, err
	}
	defer folder.Close()
	s, err := newFollower(l, a).look(ctx, folder)
	if errors.Is(err, errTooMany) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return len(s.files) == 0 && len(s.unread) == 0 && s.large == 0, nil
}
