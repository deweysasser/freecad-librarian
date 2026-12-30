package library

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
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

// movable tells whether p can be the path of a file in the index, a conflict copy too.
func movable(p string) bool {
	if len(p) > maxPath || !filepath.IsLocal(p) || path.Clean(p) != p || !utf8.ValidString(p) || strings.ContainsFunc(p, unicode.IsControl) ||
		strings.Count(p, "/") > fcstd.MaxDepth {
		return false
	}
	for part := range strings.SplitSeq(p, "/") {
		if ignored(part) || len(part) > unix.NAME_MAX {
			return false
		}
	}
	_, ok := kindOf(path.Base(p))
	return ok
}

// renameIn moves a file from one open folder to another, with the flags of renameat2.
func renameIn(from *os.Root, name string, to *os.Root, as string, flags uint) error {
	f, err := from.Open(".")
	if err != nil {
		return err
	}
	defer f.Close()
	t, err := to.Open(".")
	if err != nil {
		return err
	}
	defer t.Close()
	if err := unix.Renameat2(int(f.Fd()), name, int(t.Fd()), as, flags); err != nil {
		return os.NewSyscallError("renameat2", err)
	}
	_ = t.Sync()
	_ = f.Sync()
	return nil
}

// turn waits until nothing else writes to an account's folder, and gives what ends the turn.
func (l *Library) turn(a store.Account) func() {
	turn, _ := l.turns.LoadOrStore(a.ID, &sync.Mutex{})
	turn.(*sync.Mutex).Lock()
	return turn.(*sync.Mutex).Unlock
}

// Remove takes the file at p out of an account's folder for good, if it has the content sha and its owner has that
// still deleted. It gives ErrChanged if the file is another one by now, or gone, or restored. The index follows later.
//
// The file is read first. Then it gets the name of an upload under way, which takes it from the index in one step,
// and is removed only if nobody has written to it since before it was read. Otherwise it goes back. What a crash
// leaves, sweep keeps with the replaced files.
func (l *Library) Remove(ctx context.Context, a store.Account, p, sha string) error {
	if a.ReadOnly {
		return ErrReadOnly
	}
	if !movable(p) {
		return ErrBadPath
	}
	folder, err := l.Folder(a)
	if err != nil {
		return err
	}
	defer folder.Close()
	name := path.Base(p)
	home, err := openFolder(folder, path.Dir(p))
	if errors.Is(err, fs.ErrNotExist) {
		return ErrChanged
	}
	if err != nil {
		return err
	}
	defer home.Close()
	id := rand.Text()
	l.arriving.Store(id, true)
	defer l.arriving.Delete(id)
	defer l.turn(a)()

	old, err := fcstd.Open(home, name)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrChanged
	}
	if err != nil {
		return err
	}
	before, err := old.Stat()
	hash := sha256.New()
	if err == nil {
		_, err = io.Copy(hash, untilDone{ctx, old})
	}
	if l.reading != nil {
		l.reading(p)
	}
	if err = errors.Join(err, old.Close()); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != sha {
		return ErrChanged
	}
	// Reading takes a while, and the owner may have restored it in that time.
	if still, err := l.st.Marked(ctx, store.Mark{Account: a.ID, SHA256: sha}); err != nil || !still {
		return cmp.Or(err, ErrChanged)
	}
	u := &upload{l: l, a: a, id: id, home: home, tmp: tmpPrefix + id + tmpSuffix, info: before}
	if err := renameIn(home, name, home, u.tmp, unix.RENAME_NOREPLACE); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return ErrChanged
		}
		return err
	}
	if u.mine() {
		if err := u.remove(); err != nil {
			u.stays(err) // it is out of the index; sweep deals with what is left
		}
		return nil
	}
	// Somebody saved it again since it was read. It goes back, unless its name is taken by now: then it is kept as
	// what an upload has left.
	if err := renameIn(home, u.tmp, home, name, unix.RENAME_NOREPLACE); err != nil {
		u.stays(u.rescue(ctx, p))
	}
	return ErrChanged
}

// keepDeleted is how long a file that its owner has deleted stays in the folder.
const keepDeleted = 30 * 24 * time.Hour

// purge removes the files that were deleted long enough ago. A mark is forgotten only when the index has its content
// nowhere, which is the next time round: until then the file would show again.
func (l *Library) purge(ctx context.Context, now time.Time) {
	marks, err := l.st.Marks(ctx, now.Add(-keepDeleted))
	if err != nil {
		l.log.Err(err).Msg("Can't list the deleted files to remove")
		return
	}
	woken := map[string]bool{}
	for _, m := range marks {
		if ctx.Err() != nil {
			return
		}
		a, err := l.st.Account(ctx, m.Account)
		var paths []string
		if err == nil {
			paths, err = l.st.MarkedPaths(ctx, m)
		}
		switch {
		case err == nil && len(paths) == 0, errors.Is(err, store.ErrNotFound):
			err = l.st.DropMark(ctx, m)
		case err == nil && a.ReadOnly: // nothing is removed for it, and the files stay deleted
		case err == nil:
			if err = l.st.HoldBackMadeFrom(ctx, m); err != nil {
				break
			}
			for _, p := range paths {
				if e := l.Remove(ctx, a, p, m.SHA256); e != nil && !errors.Is(e, ErrChanged) && !errors.Is(e, ErrBadPath) {
					err = e
				}
			}
			woken[a.ID] = true
		}
		if err != nil && ctx.Err() == nil {
			l.log.Err(cause(err)).Str("account", m.Account).Msg("Can't remove a deleted file. This is tried again")
		}
	}
	for id := range woken { // not every folder can be watched
		l.wake(id)
	}
}

// Move moves the file at p into the folder to, "." for the top one, and makes that folder if it is missing. It never
// replaces a file: it gives ErrExists if the folder has one with that name, or with a name that only looks
// different. It gives the new path. The index follows later, and knows the content again.
func (l *Library) Move(ctx context.Context, a store.Account, p, to string) (moved string, err error) {
	if a.ReadOnly {
		return "", ErrReadOnly
	}
	name := path.Base(p)
	to = path.Clean(to)
	if !movable(p) || !movable(path.Join(to, name)) {
		return "", ErrBadPath
	}
	folder, err := l.Folder(a)
	if err != nil {
		return "", err
	}
	defer folder.Close()
	defer l.turn(a)()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	there, dir, err := existing(folder, to)
	if err != nil {
		return "", err
	}
	if dir == path.Dir(p) {
		return p, nil
	}
	from, err := openFolder(folder, path.Dir(p))
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrChanged
	}
	if err != nil {
		return "", err
	}
	defer from.Close()
	if info, err := from.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		return "", ErrChanged
	} else if err != nil {
		return "", err
	} else if !info.Mode().IsRegular() {
		return "", ErrBadPath
	}
	if dir != there {
		if err := folder.MkdirAll(dir, 0o777); err != nil {
			return "", badName(err)
		}
		defer func() {
			if err != nil {
				for d := dir; d != there && d != "."; d = path.Dir(d) {
					_ = folder.Remove(d) // only if it is empty
				}
			}
		}()
	}
	target, err := openFolder(folder, dir)
	if err != nil {
		return "", err
	}
	defer target.Close()
	key := names.Key(name)
	err = readDir(target, ".", func(d fs.DirEntry) error {
		if names.Key(d.Name()) == key {
			return ErrExists
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	err = renameIn(from, name, target, name, unix.RENAME_NOREPLACE)
	switch {
	case errors.Is(err, fs.ErrExist):
		return "", ErrExists
	case errors.Is(err, fs.ErrNotExist):
		return "", ErrChanged
	case err != nil:
		return "", badName(err)
	}
	l.wake(a.ID) // not every folder can be watched, and the page waits for this
	return path.Join(dir, name), nil
}

// wake has an account's folder read soon.
func (l *Library) wake(account string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if f := l.followers[account]; f != nil {
		f.wake()
	}
}
