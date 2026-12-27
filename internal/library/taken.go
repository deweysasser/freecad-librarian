package library

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"path"

	"github.com/deweysasser/freecad-librarian/internal/fcstd"
	"github.com/deweysasser/freecad-librarian/internal/names"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

// Taken finds the file because of which Upload gave ErrExists for p, so that its owner can choose to replace
// just that. It sets only Path, Size, ModTime and SHA256. The name can differ from p's as Upload describes.
func (l *Library) Taken(ctx context.Context, a store.Account, p string) (e store.Entry, err error) {
	folder, err := l.Folder(a)
	if err != nil {
		return e, err
	}
	defer folder.Close()
	dir, name := path.Split(p)
	if _, dir, err = existing(folder, path.Clean(dir)); err != nil {
		return e, err
	}
	there, key := "", names.Key(name)
	err = readDir(folder, dir, func(d fs.DirEntry) error {
		if d.Name() == name || there == "" && names.Key(d.Name()) == key {
			there = d.Name()
		}
		return nil
	})
	if err != nil {
		return e, err
	}
	e.Path = path.Join(dir, cmp.Or(there, name))
	f, err := fcstd.Open(folder, e.Path)
	if err != nil {
		return e, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return e, err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, untilDone{ctx, f}); err != nil {
		return e, err
	}
	e.Size, e.ModTime, e.SHA256 = info.Size(), info.ModTime(), hex.EncodeToString(hash.Sum(nil))
	return e, nil
}
