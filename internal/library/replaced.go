package library

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/deweysasser/freecad-librarian/internal/store"
)

// keepReplaced is how long a file that an upload has replaced can be had back.
const keepReplaced = 30 * 24 * time.Hour

// Replaced is a file that an upload has replaced.
type Replaced struct {
	ID     string
	Path   string // where it was
	SHA256 string
	Size   int64
	Time   time.Time // when it was replaced
}

// A replaced file is ReplacedDir/account/ID, and what is known of it has infoExt added. That is
// written last: without it there is no such file.
const infoExt = ".json"

func (l *Library) replacedName(a store.Account, id string) string {
	return filepath.Join(l.ReplacedDir, a.ID, id)
}

// keep copies a file to where replaced files are. id is new.
func (l *Library) keep(ctx context.Context, a store.Account, id, p string, from io.Reader) (Replaced, error) {
	if l.ReplacedDir == "" {
		return Replaced{}, errors.New("there is no folder for replaced files")
	}
	r := Replaced{ID: id, Path: p, Time: time.Now().UTC()}
	name := l.replacedName(a, r.ID)
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return Replaced{}, err
	}
	hash := sha256.New()
	err := writeSynced(name, func(w io.Writer) (err error) {
		r.Size, err = io.Copy(io.MultiWriter(w, hash), untilDone{ctx, from})
		return err
	})
	r.SHA256 = hex.EncodeToString(hash.Sum(nil))
	if err == nil {
		err = writeWhole(name+infoExt, func(w io.Writer) error { return json.NewEncoder(w).Encode(r) })
	}
	if err == nil {
		err = syncDir(filepath.Dir(name))
	}
	if err != nil {
		l.drop(a, r)
		return Replaced{}, err
	}
	return r, nil
}

func writeSynced(name string, write func(io.Writer) error) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = write(f)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// writeWhole writes a file that has its name only once it is complete.
func writeWhole(name string, write func(io.Writer) error) error {
	tmp := name + ".tmp"
	err := writeSynced(tmp, write)
	if err == nil {
		err = os.Rename(tmp, name)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

func syncDir(name string) error {
	d, err := os.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// drop removes a kept file again. The zero Replaced is none.
func (l *Library) drop(a store.Account, r Replaced) {
	if r.ID != "" {
		_ = os.Remove(l.replacedName(a, r.ID) + infoExt)
		_ = os.Remove(l.replacedName(a, r.ID))
	}
}

// Replaced lists the files of an account that uploads have replaced in the last 30 days, the
// newest first. Only their owner may see them, public or not.
func (l *Library) Replaced(a store.Account) ([]Replaced, error) {
	files, err := os.ReadDir(filepath.Join(l.ReplacedDir, a.ID))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var list []Replaced
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), infoExt)
		if !ok {
			continue
		}
		r, err := l.replacedInfo(a, id)
		switch {
		case err == nil:
			list = append(list, r)
		case errors.Is(err, errDescription) || !errors.Is(err, store.ErrNotFound): // else it was removed in the meantime
			if _, logged := l.spoiled.LoadOrStore(id, true); !logged {
				l.log.Warn().Err(cause(err)).Str("account", a.ID).Str("id", id).Msg("The description of a replaced file can't be read")
			}
		}
	}
	slices.SortFunc(list, func(r, s Replaced) int { return cmp.Or(s.Time.Compare(r.Time), cmp.Compare(r.ID, s.ID)) })
	return list, nil
}

// errDescription is for a file whose description a crash or the disk has spoiled.
var errDescription = fmt.Errorf("it is not whole: %w", store.ErrNotFound)

func (l *Library) replacedInfo(a store.Account, id string) (r Replaced, err error) {
	// IDs are of capital letters and digits. An ID with anything else could lead elsewhere.
	if id == "" || strings.Trim(id, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
		return r, store.ErrNotFound
	}
	b, err := os.ReadFile(l.replacedName(a, id) + infoExt)
	if errors.Is(err, fs.ErrNotExist) {
		return r, store.ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if json.Unmarshal(b, &r) != nil || r.ID != id {
		return Replaced{}, errDescription
	}
	return r, nil
}

// OpenReplaced opens a replaced file of this account, or gives store.ErrNotFound.
func (l *Library) OpenReplaced(a store.Account, id string) (*os.File, Replaced, error) {
	r, err := l.replacedInfo(a, id)
	if err != nil {
		return nil, r, err
	}
	f, err := os.Open(l.replacedName(a, id))
	if errors.Is(err, fs.ErrNotExist) {
		err = store.ErrNotFound
	}
	return f, r, err
}

// cleanReplaced removes what is too old, and what a crash has left without a description.
func (l *Library) cleanReplaced(now time.Time) {
	accounts, err := os.ReadDir(l.ReplacedDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		l.log.Err(cause(err)).Msg("Can't remove old replaced files")
	}
	for _, dir := range accounts {
		a := store.Account{ID: dir.Name()}
		files, err := os.ReadDir(filepath.Join(l.ReplacedDir, a.ID))
		if err != nil {
			l.log.Err(cause(err)).Str("account", a.ID).Msg("Can't remove old replaced files")
		}
		for _, f := range files {
			id := strings.TrimSuffix(f.Name(), infoExt)
			r, err := l.replacedInfo(a, id)
			switch {
			case err == nil && now.Sub(r.Time) > keepReplaced:
				l.drop(a, r)
			case errors.Is(err, store.ErrNotFound):
				most := 24 * time.Hour
				if errors.Is(err, errDescription) {
					most = keepReplaced // the content may still be wanted
				}
				if info, err := f.Info(); err == nil && now.Sub(info.ModTime()) > most {
					_ = os.Remove(filepath.Join(l.ReplacedDir, a.ID, f.Name()))
				}
			}
		}
	}
}
