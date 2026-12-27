package library

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/deweysasser/freecad-librarian/internal/fcstd"
	"github.com/deweysasser/freecad-librarian/internal/names"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

// Condition says what an upload may do when the path is taken. The zero Condition refuses it. Set
// only one of the two.
type Condition struct {
	IfMatch     string // SHA-256 of the content to replace
	NextVersion bool   // save under the next free version instead
}

// What Upload refuses. The texts are fit for the person who uploads.
var (
	ErrExists   = errors.New("there is a file with this name already")
	ErrChanged  = errors.New("the file is no longer the one to be replaced")
	ErrReadOnly = errors.New("this folder is read-only here")
	ErrBadPath  = errors.New("the path must be of a .FCStd, .3mf, .stl, .step, .stp or .md file in your folder, with at most 1,000 bytes and without hidden names, symlinks or control characters")
	ErrTooLarge = fmt.Errorf("a file can have at most %d MB", fcstd.MaxFile>>20)
)

// maxPath is far below what Linux allows, so that the path also fits where the folder is synced to.
const maxPath = 1000

// Upload saves a file in an account's folder, in one step, and makes the folders it needs. It never
// overwrites anything but the content that c names, and that is kept: see Replaced. savedAs is the
// path, which differs for a next version, and if a folder is there under a name that only looks different.
// sha is the SHA-256. The index follows later.
//
// An error other than those above is not the uploader's, or it is body's or ctx's.
func (l *Library) Upload(ctx context.Context, a store.Account, p string, body io.Reader, c Condition) (savedAs, sha string, err error) {
	if a.ReadOnly {
		return "", "", ErrReadOnly
	}
	if !uploadable(p) {
		return "", "", ErrBadPath
	}
	folder, err := l.Folder(a)
	if err != nil {
		return "", "", err
	}
	defer folder.Close()
	dir, name := path.Split(p)
	dir = path.Clean(dir)
	there, dir, err := existing(folder, dir)
	if err != nil {
		return "", "", err
	}
	p = path.Join(dir, name)
	if info, err := fcstd.Lstat(folder, p); err == nil && !info.Mode().IsRegular() {
		return "", "", ErrBadPath
	}

	home, err := openFolder(folder, there)
	if err != nil {
		return "", "", err
	}
	defer home.Close()
	id := rand.Text()
	l.arriving.Store(id, true)
	defer l.arriving.Delete(id)
	u, err := l.receive(ctx, a, id, home, body)
	if err != nil {
		return "", "", err
	}
	// Uploads at least don't meet each other here.
	turn, _ := l.turns.LoadOrStore(a.ID, &sync.Mutex{})
	turn.(*sync.Mutex).Lock()
	defer turn.(*sync.Mutex).Unlock()
	target := home
	if dir != there {
		if c.IfMatch != "" {
			_ = u.remove()
			return "", "", ErrChanged
		}
		// Another upload may have made some of the folders since, with other names that look the same.
		_, now, err := existing(home, strings.TrimPrefix(dir, there+"/"))
		if err != nil {
			_ = u.remove()
			return "", "", err
		}
		dir = path.Join(there, now)
		missing := strings.TrimPrefix(dir, there+"/")
		undo := func() {
			for d := missing; d != "."; d = path.Dir(d) {
				_ = home.Remove(d) // only if it is empty
			}
		}
		if err = home.MkdirAll(missing, 0o777); err == nil {
			target, err = openFolder(home, missing)
		}
		if err != nil {
			_ = u.remove()
			undo()
			return "", "", badName(err)
		}
		defer target.Close()
		defer func() {
			if err != nil {
				undo()
			}
		}()
	}

	switch {
	case c.IfMatch != "":
		err = l.replace(ctx, a, u, p, name, c.IfMatch)
	case c.NextVersion:
		name, err = u.next(target, name)
	default:
		err = u.create(target, name)
	}
	if err != nil {
		return "", "", err
	}
	return path.Join(dir, name), u.sha, nil
}

// uploadable tells whether the index would have a file with this path, and not as a conflict.
func uploadable(p string) bool {
	if len(p) > maxPath || !filepath.IsLocal(p) || path.Clean(p) != p || !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl) ||
		strings.Count(p, "/") > fcstd.MaxDepth {
		return false
	}
	for part := range strings.SplitSeq(p, "/") {
		if ignored(part) || len(part) > unix.NAME_MAX {
			return false
		}
	}
	kind, ok := kindOf(path.Base(p))
	return ok && kind != store.KindConflict
}

// existing is the part of dir that is there, and all of dir, with the names that the folders have. A name matches
// one that differs only in case, or in how Unicode writes the same letters, as create says of files. It gives
// ErrBadPath if something in dir is no folder.
func existing(folder *os.Root, dir string) (there, all string, err error) {
	there = "."
	if dir == "." {
		return ".", ".", nil
	}
	parts := strings.Split(dir, "/")
	for i, part := range parts {
		info, err := fcstd.Lstat(folder, path.Join(there, part))
		if errors.Is(err, fs.ErrNotExist) {
			if part, err = alike(folder, there, part); part == "" && err == nil {
				return there, path.Join(there, path.Join(parts[i:]...)), nil
			}
			if err == nil {
				info, err = fcstd.Lstat(folder, path.Join(there, part))
			}
		}
		if err != nil {
			return "", "", err
		}
		if !info.IsDir() {
			return "", "", ErrBadPath
		}
		there = path.Join(there, part)
	}
	return there, there, nil
}

// alike finds a folder in dir whose name only looks different, or "".
func alike(folder *os.Root, dir, name string) (found string, err error) {
	key := names.Key(name)
	err = readDir(folder, dir, func(d fs.DirEntry) error {
		if d.IsDir() && names.Key(d.Name()) == key && !ignored(d.Name()) && (found == "" || d.Name() < found) {
			found = d.Name()
		}
		return nil
	})
	return found, err
}

// openFolder opens a folder in root, unless there is a symlink in its path.
func openFolder(root *os.Root, dir string) (*os.Root, error) {
	want, err := fcstd.Lstat(root, dir)
	if err != nil {
		return nil, err
	}
	d, err := root.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if got, err := d.Stat("."); err != nil || !os.SameFile(got, want) {
		_ = d.Close()
		return nil, errMoving
	}
	return d, nil
}

func badName(err error) error {
	if errors.Is(err, unix.ENAMETOOLONG) {
		return ErrBadPath
	}
	return err
}

// upload is a file that has arrived but does not have its name yet.
type upload struct {
	l    *Library
	a    store.Account
	id   string   // also of the file that it replaces, so that sweep knows what a crash has left
	home *os.Root // where it is
	tmp  string
	info fs.FileInfo
	sha  string
}

// Syncthing sends no files with such names, and deletes them after a day. The scanner ignores them.
const tmpPrefix, tmpSuffix = ".syncthing.upload-", ".tmp"

// Only just what rand.Text makes, as Syncthing calls its own part of a file "upload-x.stl"
// ".syncthing.upload-x.stl.tmp".
var tmpName = regexp.MustCompile(`^` + regexp.QuoteMeta(tmpPrefix) + `([A-Z2-7]{26})` + regexp.QuoteMeta(tmpSuffix) + `$`)

// uploadID is the ID in the name of a file that is, or was, an upload under way, or "".
func uploadID(name string) string {
	if m := tmpName.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	return ""
}

// receive writes body to a new file in home.
func (l *Library) receive(ctx context.Context, a store.Account, id string, home *os.Root, body io.Reader) (*upload, error) {
	u := &upload{l: l, a: a, id: id, home: home, tmp: tmpPrefix + id + tmpSuffix}
	f, err := home.OpenFile(u.tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return nil, err
	}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, hash), io.LimitReader(untilDone{ctx, body}, fcstd.MaxFile+1))
	if err == nil && n > fcstd.MaxFile {
		err = ErrTooLarge
	}
	if err == nil {
		err = f.Sync()
	}
	if err == nil {
		u.info, err = f.Stat()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		_ = u.remove()
		return nil, err
	}
	u.sha = hex.EncodeToString(hash.Sum(nil))
	return u, nil
}

// remove removes what is at u.tmp. If that fails, sweep tries again.
func (u *upload) remove() error {
	if u.a.ReadOnly {
		return ErrReadOnly
	}
	if u.l.removing != nil {
		if err := u.l.removing(); err != nil {
			return err
		}
	}
	return u.home.Remove(u.tmp)
}

// rename moves the upload to a name in target, with the flags of renameat2.
func (u *upload) rename(target *os.Root, name string, flags uint) error {
	from, err := u.home.Open(".")
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := target.Open(".")
	if err != nil {
		return err
	}
	defer to.Close()
	if err := unix.Renameat2(int(from.Fd()), u.tmp, int(to.Fd()), name, flags); err != nil {
		return os.NewSyscallError("renameat2", err)
	}
	sync := (*os.File).Sync
	if u.l.syncing != nil {
		sync = u.l.syncing
	}
	if err := sync(to); err != nil { // which must not look as if nothing was moved
		u.l.log.Warn().Err(cause(err)).Str("account", u.a.ID).Msg("An upload is saved, but a loss of power now could undo that: its folder can't be synced")
	}
	return nil
}

// create gives the upload its name if that is free, and otherwise removes it. A name is taken as well
// if one that is there differs only in case, or in how Unicode writes the same letters: for the index,
// Windows and macOS those are one.
func (u *upload) create(target *os.Root, name string) error {
	key := names.Key(name)
	err := readDir(target, ".", func(d fs.DirEntry) error {
		if names.Key(d.Name()) == key {
			return fs.ErrExist
		}
		return nil
	})
	if err == nil {
		u.l.swap("create")
		err = u.rename(target, name, unix.RENAME_NOREPLACE)
	}
	if err != nil {
		_ = u.remove()
	}
	if errors.Is(err, fs.ErrExist) {
		return ErrExists
	}
	return badName(err)
}

// next gives the upload the name for the version after the highest one that is there.
func (u *upload) next(target *os.Root, name string) (string, error) {
	ext := path.Ext(name)
	design, _ := names.Split(strings.TrimSuffix(name, ext))
	kind, _ := kindOf(name)
	var newest string
	var highest names.Version
	err := readDir(target, ".", func(d fs.DirEntry) error {
		k, ok := kindOf(d.Name())
		e := path.Ext(d.Name())
		if !ok || k != kind || !strings.EqualFold(e, ext) || !d.Type().IsRegular() {
			return nil
		}
		stem := strings.TrimSuffix(d.Name(), e)
		other, v := names.Split(stem)
		if names.Key(other) == names.Key(design) && (newest == "" || cmp.Or(names.Compare(v, highest), strings.Compare(d.Name(), newest)) > 0) {
			newest, highest = d.Name(), v
		}
		return nil
	})
	if err != nil {
		_ = u.remove()
		return "", err
	}
	after := func(name string) string {
		e := path.Ext(name)
		return names.Next(strings.TrimSuffix(name, e)) + e
	}
	if newest != "" {
		name = after(newest)
	}
	for range 1000 {
		err = u.rename(target, name, unix.RENAME_NOREPLACE)
		if !errors.Is(err, fs.ErrExist) {
			break
		}
		name = after(name)
	}
	if err != nil {
		_ = u.remove()
		return "", badName(err)
	}
	return name, nil
}

// replace swaps the upload with the file at name, if that has the content wanted, and keeps the
// old one. Others can write to the folder at any moment, and nothing of theirs may be lost.
func (l *Library) replace(ctx context.Context, a store.Account, u *upload, p, name, want string) (err error) {
	old, err := fcstd.Open(u.home, name)
	if err != nil {
		_ = u.remove()
		if errors.Is(err, fs.ErrNotExist) {
			return ErrChanged
		}
		return err
	}
	kept, err := l.keep(ctx, a, u.id, p, old)
	info, statErr := old.Stat()
	err = errors.Join(err, statErr, old.Close())
	if err == nil && kept.SHA256 != want {
		err = ErrChanged
	}
	if err == nil {
		err = u.home.Chmod(u.tmp, info.Mode().Perm())
	}
	if err != nil {
		_ = u.remove()
		l.drop(a, kept)
		return err
	}
	l.swap("before")
	if err := u.rename(u.home, name, unix.RENAME_EXCHANGE); err != nil {
		_ = u.remove()
		l.drop(a, kept)
		if errors.Is(err, fs.ErrNotExist) {
			return ErrChanged
		}
		return err
	}
	// From here on it does not matter whether the uploader is still there.
	if got, err := u.hash(); err == nil && got == want {
		_ = u.remove()
		return nil
	}

	// Something else was saved there since the check, and is at u.tmp now.
	l.swap("undo")
	err = u.undo(ctx, p, name)
	if _, gone := u.home.Lstat(u.tmp); errors.Is(gone, fs.ErrNotExist) { // else sweep needs to know its path
		l.drop(a, kept)
	}
	return err
}

// undo takes the upload back out of its place, and never gives nil.
func (u *upload) undo(ctx context.Context, p, name string) error {
	err := u.rename(u.home, name, unix.RENAME_EXCHANGE)
	switch {
	case errors.Is(err, fs.ErrNotExist): // the upload was removed there
		u.l.swap("empty")
		if err = u.rename(u.home, name, unix.RENAME_NOREPLACE); err == nil {
			return ErrChanged
		}
		if errors.Is(err, fs.ErrExist) { // and then another file saved
			err = nil
		}
	case err == nil:
		if u.mine() {
			_ = u.remove()
			return ErrChanged
		}
		// It was saved once more, over the upload. That is the newest, so it goes back to its place.
		err = u.rename(u.home, name, unix.RENAME_EXCHANGE)
	}
	if err != nil {
		u.l.log.Err(cause(err)).Str("account", u.a.ID).Msg("Can't undo a replacement. The file that it replaced is kept with the replaced ones")
	}
	rescued := u.rescue(ctx, p)
	u.stays(rescued)
	return cmp.Or(err, rescued, ErrChanged)
}

// rescue deals with what is at u.tmp, which somebody else has saved as p, or may have. The replaced files
// get one copy of it, which goes only by its age. After that it is removed, but nothing depends on that:
// if it fails, the next sweep finds the copy and only tries the removal again.
func (u *upload) rescue(ctx context.Context, p string) error {
	info, err := u.home.Lstat(u.tmp)
	if err != nil {
		return err
	}
	is := statOf(info)
	if err := u.copyOnce(ctx, p, is); err != nil {
		return u.show(p, err)
	}
	if info, err := u.home.Lstat(u.tmp); err != nil {
		return err
	} else if statOf(info) != is { // so the copy may be of something else
		return errMoving
	}
	if err := u.remove(); err != nil {
		return err
	}
	u.l.hashes.Delete(is)
	return nil
}

// copyOnce puts what is at u.tmp with the replaced files, unless it is there. It reads it only if it has
// changed since it was last read.
func (u *upload) copyOnce(ctx context.Context, p string, is stat) error {
	sha, read := u.l.hashes.Load(is)
	if !read {
		got, err := u.hash()
		if err != nil {
			return err
		}
		sha = got
		u.l.hashes.Store(is, got)
	}
	if kept, err := u.l.kept(u.a, u.id, p, sha.(string)); kept || err != nil {
		return err
	}
	f, err := u.open()
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := u.l.keep(context.WithoutCancel(ctx), u.a, u.id+rand.Text(), p, f); err != nil {
		return err
	}
	u.l.log.Warn().Str("account", u.a.ID).Msg("A file left by an upload, or saved by somebody else during it, is kept with the replaced ones")
	return nil
}

// show gives what is at u.tmp, and can't be kept because of err, a name that its owner sees among the
// conflicts. It stays if its name is not known.
func (u *upload) show(p string, err error) error {
	name := path.Base(p)
	if _, ok := kindOf(name); !ok || u.a.ReadOnly {
		return err
	}
	ext := path.Ext(name)
	name = strings.TrimSuffix(name, ext) + time.Now().Format(".sync-conflict-20060102-150405-") + u.id[:min(7, len(u.id))] + ext
	if renamed := u.rename(u.home, name, unix.RENAME_NOREPLACE); renamed != nil {
		return renamed
	}
	u.l.log.Err(cause(err)).Str("account", u.a.ID).Msg("Can't keep a file that was saved during an upload. It stays in its folder as a conflict")
	return nil
}

// stays logs, once for each run, why there is still a file at u.tmp.
func (u *upload) stays(err error) {
	if err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, errMoving) {
		return
	}
	if _, logged := u.l.stuck.LoadOrStore(u.id, true); !logged {
		u.l.log.Err(cause(err)).Str("account", u.a.ID).Msg("Can't clean up after an upload. This is tried again at each scan")
	}
}

// notRunning is for how long nothing has happened to a file that is surely no upload under way, not even
// one of another server. It is short, as Syncthing deletes such files after a day.
const notRunning = time.Hour

// sweep deals with a file at p that has the name of an upload under way, but is what one has left.
func (l *Library) sweep(ctx context.Context, a store.Account, folder *os.Root, p string, now time.Time) {
	id := uploadID(path.Base(p))
	if _, busy := l.arriving.Load(id); busy || l.ReplacedDir == "" {
		return
	}
	u := &upload{l: l, a: a, id: id, tmp: path.Base(p)}
	home, err := openFolder(folder, path.Dir(p))
	if err != nil {
		u.stays(err)
		return
	}
	defer home.Close()
	u.home = home
	r, err := l.replacedInfo(a, id)
	if err != nil {
		r.Path = path.Join(path.Dir(p), unknownName)
	}
	if errors.Is(err, store.ErrNotFound) && !errors.Is(err, errDescription) {
		// Most likely half an upload, but the description may also have been removed for its age.
		if info, err := home.Lstat(u.tmp); err != nil || now.Sub(time.Unix(0, statOf(info).changed)) < notRunning {
			u.stays(err)
			return
		}
	}
	u.stays(u.rescue(ctx, r.Path))
}

// unknownName stands for the name of a file of which only the folder is known.
const unknownName = "unknown name"

func (l *Library) swap(moment string) {
	if l.swapping != nil {
		l.swapping(moment)
	}
}

func (u *upload) open() (*os.File, error) {
	f, err := fcstd.Open(u.home, u.tmp)
	if err == nil && u.l.reading != nil {
		u.l.reading(u.tmp)
	}
	return f, err
}

// hash is the SHA-256 of what is at u.tmp.
func (u *upload) hash() (string, error) {
	f, err := u.open()
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}

// mine tells whether what is at u.tmp is still the upload, and nobody has written to it.
func (u *upload) mine() bool {
	info, err := u.home.Lstat(u.tmp)
	return err == nil && os.SameFile(info, u.info) && info.Size() == u.info.Size() && info.ModTime().Equal(u.info.ModTime())
}
