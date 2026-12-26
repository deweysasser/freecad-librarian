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
	"strings"
	"sync"
	"syscall"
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
	ErrBadPath  = errors.New("the path must be of a .FCStd, .3mf, .stl, .step, .stp or .md file in your folder, without hidden names, symlinks or control characters")
	ErrTooLarge = fmt.Errorf("a file can have at most %d MB", fcstd.MaxFile>>20)
)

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
	u, err := receive(ctx, home, body)
	if err != nil {
		return "", "", err
	}
	target := home
	if dir != there {
		if c.IfMatch != "" {
			u.remove()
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
			u.remove()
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
	if !filepath.IsLocal(p) || path.Clean(p) != p || !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl) ||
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
	home *os.Root // where it is
	tmp  string
	info fs.FileInfo
	sha  string
}

// receive writes body to a new file in home.
func receive(ctx context.Context, home *os.Root, body io.Reader) (*upload, error) {
	// Syncthing sends no files with such names, and removes those that a crash has left. The scanner
	// ignores them as well.
	u := &upload{home: home, tmp: ".syncthing.upload-" + rand.Text() + ".tmp"}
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
		u.remove()
		return nil, err
	}
	u.sha = hex.EncodeToString(hash.Sum(nil))
	return u, nil
}

func (u *upload) remove() { _ = u.home.Remove(u.tmp) }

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
	_ = to.Sync() // an error here must not look as if nothing was moved
	return nil
}

// create gives the upload its name if that is free, and otherwise removes it.
func (u *upload) create(target *os.Root, name string) error {
	err := u.rename(target, name, unix.RENAME_NOREPLACE)
	if err != nil {
		u.remove()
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
		u.remove()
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
		u.remove()
		return "", badName(err)
	}
	return name, nil
}

// replace swaps the upload with the file at name, if that has the content wanted, and keeps the
// old one. Others can write to the folder at any moment, and nothing of theirs may be lost.
func (l *Library) replace(ctx context.Context, a store.Account, u *upload, p, name, want string) (err error) {
	// Uploads at least don't meet each other here.
	turn, _ := l.replacers.LoadOrStore(a.ID, &sync.Mutex{})
	turn.(*sync.Mutex).Lock()
	defer turn.(*sync.Mutex).Unlock()

	old, err := fcstd.Open(u.home, name)
	if err != nil {
		u.remove()
		if errors.Is(err, fs.ErrNotExist) {
			return ErrChanged
		}
		return err
	}
	kept, err := l.keep(ctx, a, p, old)
	info, statErr := old.Stat()
	err = errors.Join(err, statErr, old.Close())
	if err == nil && kept.SHA256 != want {
		err = ErrChanged
	}
	if err == nil {
		err = u.home.Chmod(u.tmp, info.Mode().Perm())
	}
	if err != nil {
		u.remove()
		l.drop(a, kept)
		return err
	}
	l.swap("before")
	if err := u.rename(u.home, name, unix.RENAME_EXCHANGE); err != nil {
		u.remove()
		l.drop(a, kept)
		if errors.Is(err, fs.ErrNotExist) {
			return ErrChanged
		}
		return err
	}
	// From here on it does not matter whether the uploader is still there.
	if got, err := u.hash(); err == nil && got == want {
		u.remove()
		return nil
	}

	// Something else was saved there since the check, and is at u.tmp now.
	l.drop(a, kept)
	l.swap("undo")
	err = u.rename(u.home, name, unix.RENAME_EXCHANGE)
	if errors.Is(err, fs.ErrNotExist) { // and then removed what it found
		err = u.rename(u.home, name, unix.RENAME_NOREPLACE)
		return cmp.Or(err, ErrChanged)
	}
	if err != nil {
		return err // u.tmp stays, as it is not ours
	}
	if u.mine() {
		u.remove()
		return ErrChanged
	}
	// It was saved once more, over the upload. That is the newest, so it goes back to its place, and
	// the one before it is kept. Unless that works, u.tmp stays.
	if err := u.rename(u.home, name, unix.RENAME_EXCHANGE); err != nil {
		return err
	}
	f, err := fcstd.Open(u.home, u.tmp)
	if err != nil {
		return err
	}
	_, err = l.keep(context.WithoutCancel(ctx), a, p, f)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	u.remove()
	return ErrChanged
}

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
