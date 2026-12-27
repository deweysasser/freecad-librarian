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
	"slices"
	"strings"
	"sync"
	"syscall"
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
// path, which differs only for a next version, and sha the SHA-256. The index follows later.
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
	there, err := existing(folder, dir)
	if err != nil {
		return "", "", err
	}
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
	target := home
	if dir != there {
		if c.IfMatch != "" {
			_ = u.remove()
			return "", "", ErrChanged
		}
		// Only now, so that an upload that fails leaves no folders.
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

	// Uploads at least don't meet each other here.
	turn, _ := l.turns.LoadOrStore(a.ID, &sync.Mutex{})
	turn.(*sync.Mutex).Lock()
	defer turn.(*sync.Mutex).Unlock()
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

// existing is the part of dir that is there. It gives ErrBadPath if something in it is no folder.
func existing(folder *os.Root, dir string) (string, error) {
	for {
		info, err := fcstd.Lstat(folder, dir)
		switch {
		case err == nil && info.IsDir():
			return dir, nil
		case err == nil:
			return "", ErrBadPath
		case !errors.Is(err, fs.ErrNotExist):
			// Lstat has one error of its own, for a file or symlink on the way.
			var no syscall.Errno
			if errors.As(err, &no) {
				return "", err
			}
			return "", ErrBadPath
		case dir == ".":
			return "", err
		}
		dir = path.Dir(dir)
	}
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
func (u *upload) remove() error { return u.home.Remove(u.tmp) }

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
	if rescued != nil {
		u.l.log.Err(cause(rescued)).Str("account", u.a.ID).Msg("A file that was saved during an upload has a hidden name for now, as it can't be moved")
	}
	return cmp.Or(err, rescued, ErrChanged)
}

// rescue keeps what is at u.tmp, which somebody else has saved as p, with the replaced files. If that
// fails it gets a name that its owner sees among the conflicts, or stays if its name is not known. If
// it can't be removed it stays too, and no copy is kept, as each further try would add another.
func (u *upload) rescue(ctx context.Context, p string) error {
	f, err := fcstd.Open(u.home, u.tmp)
	var copied Replaced
	if err == nil {
		copied, err = u.l.keep(context.WithoutCancel(ctx), u.a, rand.Text(), p, f)
		err = errors.Join(err, f.Close())
	}
	if err == nil {
		if err = u.remove(); err != nil && !errors.Is(err, fs.ErrNotExist) {
			u.l.drop(u.a, copied)
			return err
		}
		return nil
	}
	if _, ok := kindOf(path.Base(p)); !ok {
		return err
	}
	name := path.Base(p)
	ext := path.Ext(name)
	name = strings.TrimSuffix(name, ext) + time.Now().Format(".sync-conflict-20060102-150405-") + u.id[:min(7, len(u.id))] + ext
	if renamed := u.rename(u.home, name, unix.RENAME_NOREPLACE); renamed != nil {
		return renamed
	}
	u.l.log.Err(cause(err)).Str("account", u.a.ID).Msg("Can't keep a file that was saved during an upload. It stays in its folder as a conflict")
	return nil
}

// writable gives an error if nothing can be removed from u.home.
func (u *upload) writable() error {
	d, err := u.home.Open(".")
	if err != nil {
		return err
	}
	defer d.Close()
	return os.NewSyscallError("faccessat", unix.Faccessat(int(d.Fd()), ".", unix.W_OK|unix.X_OK, 0))
}

// sweep deals with a file that a crash has left at p, under the name of an upload under way.
func (l *Library) sweep(ctx context.Context, a store.Account, folder *os.Root, p string, now time.Time) error {
	id := uploadID(path.Base(p))
	if _, busy := l.arriving.Load(id); busy || a.ReadOnly || l.ReplacedDir == "" {
		return nil
	}
	home, err := openFolder(folder, path.Dir(p))
	if err != nil {
		return err
	}
	defer home.Close()
	u := &upload{l: l, a: a, id: id, home: home, tmp: path.Base(p)}
	r, err := l.replacedInfo(a, id)
	switch {
	case err == nil:
	case errors.Is(err, errDescription):
		r.Path = path.Join(path.Dir(p), unknownName)
	case errors.Is(err, store.ErrNotFound):
		// Most likely half an upload, but the description may also have been removed for its age.
		info, err := home.Lstat(u.tmp)
		if err != nil || now.Sub(time.Unix(0, statOf(info).changed)) < 24*time.Hour { // or of another server
			return err
		}
		r.Path = path.Join(path.Dir(p), unknownName)
	default:
		return err
	}
	if err := u.writable(); err != nil { // before a large file is read for nothing at each look
		return err
	}
	got, err := u.hash()
	if err != nil {
		return err
	}
	kept, err := l.Replaced(a)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(kept, func(r Replaced) bool { return r.SHA256 == got }) {
		return u.remove()
	}
	// Either an upload before the swap, or what somebody else saved, after it. Nothing tells which.
	if err := u.rescue(ctx, r.Path); err != nil {
		return err
	}
	l.log.Warn().Str("account", a.ID).Msg("A file left by a crash during an upload is kept with the replaced ones")
	return nil
}

// unknownName stands for the name of a file of which only the folder is known.
const unknownName = "unknown name"

func (l *Library) swap(moment string) {
	if l.swapping != nil {
		l.swapping(moment)
	}
}

// hash is the SHA-256 of what is at u.tmp.
func (u *upload) hash() (string, error) {
	f, err := fcstd.Open(u.home, u.tmp)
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
