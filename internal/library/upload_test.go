package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/fcstd"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

func newUploads(t *testing.T) *lib {
	l := newLib(t)
	l.ReplacedDir = filepath.Join(t.TempDir(), "replaced")
	return l
}

func (l *lib) upload(p, content string, c Condition) (string, error) {
	l.t.Helper()
	saved, hash, err := l.Upload(l.t.Context(), l.ann, p, strings.NewReader(content), c)
	if err == nil {
		assert.Equal(l.t, sha(content), hash)
	}
	return saved, err
}

func (l *lib) content(p string) string {
	l.t.Helper()
	b, err := os.ReadFile(filepath.Join(l.dir, p))
	require.NoError(l.t, err)
	return string(b)
}

// files lists everything in ann's folder, hidden files too.
func (l *lib) files() (files []string) {
	l.t.Helper()
	require.NoError(l.t, filepath.WalkDir(l.dir, func(p string, d os.DirEntry, err error) error {
		if p != l.dir {
			rel, _ := filepath.Rel(l.dir, p)
			files = append(files, rel)
		}
		return err
	}))
	return files
}

func (l *lib) replaced() (contents []string) {
	l.t.Helper()
	list, err := l.Replaced(l.ann)
	require.NoError(l.t, err)
	for _, r := range list {
		f, again, err := l.OpenReplaced(l.ann, r.ID)
		require.NoError(l.t, err)
		b, err := io.ReadAll(f)
		require.NoError(l.t, err)
		require.NoError(l.t, f.Close())
		assert.Equal(l.t, r, again)
		assert.Equal(l.t, sha(string(b)), r.SHA256)
		assert.EqualValues(l.t, len(b), r.Size)
		contents = append(contents, r.Path+"="+string(b))
	}
	return contents
}

func TestUpload(t *testing.T) {
	l := newUploads(t)
	saved, err := l.upload("Jar v1.FCStd", "1", Condition{})
	require.NoError(t, err)
	assert.Equal(t, "Jar v1.FCStd", saved)
	_, err = l.upload("new/folder/Jar v1.stl", "2", Condition{})
	require.NoError(t, err)
	assert.Equal(t, []string{"Jar v1.FCStd", "new", "new/folder", "new/folder/Jar v1.stl"}, l.files())

	_, err = l.upload("Jar v1.FCStd", "3", Condition{})
	assert.ErrorIs(t, err, ErrExists)
	_, err = l.upload("Jar v1.FCStd", "1", Condition{})
	assert.ErrorIs(t, err, ErrExists, "the same content too")
	assert.Equal(t, "1", l.content("Jar v1.FCStd"))
	assert.Empty(t, l.replaced())
	assert.Len(t, l.files(), 4)
}

func TestReplace(t *testing.T) {
	l := newUploads(t)
	l.write("a/Jar v1.FCStd", "old")
	require.NoError(t, os.Chmod(filepath.Join(l.dir, "a/Jar v1.FCStd"), 0o640))
	l.swapping = func(string) { t.Error("the file is moved before its content is checked") }
	for _, wrong := range []string{sha("other"), "x"} {
		_, err := l.upload("a/Jar v1.FCStd", "new", Condition{IfMatch: wrong})
		assert.ErrorIs(t, err, ErrChanged)
	}
	_, err := l.upload("a/None.FCStd", "new", Condition{IfMatch: sha("old")})
	assert.ErrorIs(t, err, ErrChanged)
	_, err = l.upload("b/None.FCStd", "new", Condition{IfMatch: sha("old")})
	assert.ErrorIs(t, err, ErrChanged)
	assert.Equal(t, "old", l.content("a/Jar v1.FCStd"))
	assert.Empty(t, l.replaced())

	l.swapping = nil
	_, err = l.upload("a/Jar v1.FCStd", "new", Condition{IfMatch: sha("old")})
	require.NoError(t, err)
	assert.Equal(t, "new", l.content("a/Jar v1.FCStd"))
	assert.Equal(t, []string{"a/Jar v1.FCStd=old"}, l.replaced())
	assert.Equal(t, []string{"a", "a/Jar v1.FCStd"}, l.files())
	info, err := os.Stat(filepath.Join(l.dir, "a/Jar v1.FCStd"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o640), info.Mode())
}

func TestTwoUploadsAtOnce(t *testing.T) {
	for range 20 {
		l := newUploads(t)
		l.write("Jar v1.FCStd", "old")
		errs := map[string]error{"a": nil, "b": nil, "c": nil}
		var mu sync.Mutex
		var all sync.WaitGroup
		for content := range map[string]error{"a": nil, "b": nil, "c": nil} {
			all.Go(func() {
				_, _, err := l.Upload(t.Context(), l.ann, "Jar v1.FCStd", strings.NewReader(content), Condition{IfMatch: sha("old")})
				mu.Lock()
				defer mu.Unlock()
				errs[content] = err
			})
		}
		all.Wait()
		won := 0
		for content, err := range errs {
			if err == nil {
				won++
				assert.Equal(t, content, l.content("Jar v1.FCStd"))
			} else {
				assert.ErrorIs(t, err, ErrChanged)
			}
		}
		assert.Equal(t, 1, won)
		assert.Equal(t, []string{"Jar v1.FCStd=old"}, l.replaced())
		assert.Len(t, l.files(), 1)
	}
}

// Something else saves the file between the check and the swap.
func TestWriteDuringTheSwap(t *testing.T) {
	save := func(l *lib, content string) { // as FreeCAD and Syncthing do
		l.write("other", content)
		l.rename("other", "Jar v1.FCStd")
	}
	add := func(l *lib, more string) { // into the same file, not over it
		f, err := os.OpenFile(filepath.Join(l.dir, "Jar v1.FCStd"), os.O_WRONLY|os.O_APPEND, 0)
		require.NoError(t, err)
		_, _ = f.WriteString(more)
		require.NoError(t, f.Close())
	}
	start := func(during func(l *lib, moment string)) *lib {
		l := newUploads(t)
		l.write("Jar v1.FCStd", "old")
		l.swapping = func(moment string) { during(l, moment) }
		_, err := l.upload("Jar v1.FCStd", "mine", Condition{IfMatch: sha("old")})
		assert.ErrorIs(t, err, ErrChanged)
		assert.Len(t, l.files(), 1)
		return l
	}
	l := start(func(l *lib, moment string) {
		if moment == "before" {
			save(l, "theirs")
		}
	})
	assert.Equal(t, "theirs", l.content("Jar v1.FCStd"))
	assert.Empty(t, l.replaced(), "nothing was replaced")

	l = start(func(l *lib, moment string) {
		if moment == "before" {
			add(l, "er")
		}
	})
	assert.Equal(t, "older", l.content("Jar v1.FCStd"))

	l = start(func(l *lib, moment string) {
		if moment == "before" {
			save(l, "theirs")
		} else {
			add(l, " and theirs")
		}
	})
	assert.Equal(t, "mine and theirs", l.content("Jar v1.FCStd"))
	assert.Equal(t, []string{"Jar v1.FCStd=theirs"}, l.replaced())

	// Again, before the swap is undone. The last one stays, and the other is kept.
	l = start(func(l *lib, moment string) { save(l, moment) })
	assert.Equal(t, "undo", l.content("Jar v1.FCStd"))
	assert.Equal(t, []string{"Jar v1.FCStd=before"}, l.replaced())

	l = start(func(l *lib, moment string) {
		if moment == "before" {
			save(l, "theirs")
		} else {
			l.remove("Jar v1.FCStd")
		}
	})
	assert.Equal(t, "theirs", l.content("Jar v1.FCStd"))

	// Again, but something new is there before theirs is back.
	l = start(func(l *lib, moment string) {
		switch moment {
		case "before":
			save(l, "theirs")
		case "undo":
			l.remove("Jar v1.FCStd")
		case "empty":
			save(l, "newest")
		}
	})
	assert.Equal(t, "newest", l.content("Jar v1.FCStd"))
	assert.Equal(t, []string{"Jar v1.FCStd=theirs"}, l.replaced())
}

// theirsAfter saves the file between the check and the swap.
func theirsAfter(l *lib, then func()) func(string) {
	return func(moment string) {
		if moment == "before" {
			l.write("Jar v1.FCStd", "theirs")
		} else if then != nil {
			then()
		}
	}
}

// A file has moved even if its folder can't be synced after that.
func TestFailedSyncOfTheFolder(t *testing.T) {
	start := func() *lib {
		l := newUploads(t)
		l.write("Jar v1.FCStd", "old")
		l.syncing = func(*os.File) error { return &os.PathError{Op: "sync", Path: l.dir, Err: syscall.EIO} }
		t.Cleanup(func() {
			assert.Contains(t, l.log.String(), "input/output error")
			assert.NotContains(t, l.log.String(), l.dir)
		})
		return l
	}
	l := start()
	_, err := l.upload("Jar v1.FCStd", "new", Condition{IfMatch: sha("old")})
	require.NoError(t, err)
	assert.Equal(t, "new", l.content("Jar v1.FCStd"))
	assert.Equal(t, []string{"Jar v1.FCStd=old"}, l.replaced())
	assert.Equal(t, []string{"Jar v1.FCStd"}, l.files())

	l = start()
	_, err = l.upload("Lid.FCStd", "new", Condition{})
	require.NoError(t, err)
	saved, err := l.upload("Jar v1.FCStd", "newer", Condition{NextVersion: true})
	require.NoError(t, err)
	assert.Equal(t, "Jar v2.FCStd", saved)
	assert.Equal(t, "new", l.content("Lid.FCStd"))
	assert.Equal(t, "newer", l.content("Jar v2.FCStd"))
	assert.Equal(t, []string{"Jar v1.FCStd", "Jar v2.FCStd", "Lid.FCStd"}, l.files())

	l = start()
	l.swapping = theirsAfter(l, nil)
	_, err = l.upload("Jar v1.FCStd", "mine", Condition{IfMatch: sha("old")})
	assert.ErrorIs(t, err, ErrChanged)
	assert.Equal(t, "theirs", l.content("Jar v1.FCStd"))
	assert.Empty(t, l.replaced())
	assert.Equal(t, []string{"Jar v1.FCStd"}, l.files())
}

// Syncthing deletes files with a name such as the upload has at first. What somebody else saved must
// not stay under one, even if the swap can't be undone.
func TestSwapThatCannotBeUndone(t *testing.T) {
	l := newUploads(t)
	l.write("Jar v1.FCStd", "old")
	l.swapping = theirsAfter(l, func() { require.NoError(t, os.Chmod(l.dir, 0o555)) })
	defer os.Chmod(l.dir, 0o755)
	_, err := l.upload("Jar v1.FCStd", "mine", Condition{IfMatch: sha("old")})
	assert.ErrorIs(t, err, syscall.EACCES)
	assert.Equal(t, "mine", l.content("Jar v1.FCStd"))
	assert.Equal(t, []string{"Jar v1.FCStd=theirs", "Jar v1.FCStd=old"}, l.replaced(), "at once, as Syncthing may delete what stays")
	assert.Equal(t, "theirs", l.content(l.files()[0]))
	assert.Contains(t, l.log.String(), "permission denied")
	assert.NotContains(t, l.log.String(), "Jar")
	require.NoError(t, os.Chmod(l.dir, 0o755))
	l.after(0)
	assert.Equal(t, []string{"Jar v1.FCStd"}, l.files())
	assert.Equal(t, []string{"Jar v1.FCStd=theirs", "Jar v1.FCStd=old"}, l.replaced())

	// Nor can it be kept: then it gets a name that people see.
	l = newUploads(t)
	l.write("Jar v1.FCStd", "old")
	kept := filepath.Join(l.ReplacedDir, l.ann.ID)
	l.swapping = theirsAfter(l, func() {
		l.write("other", "newest")
		l.rename("other", "Jar v1.FCStd")
		require.NoError(t, os.Chmod(kept, 0o500))
	})
	defer os.Chmod(kept, 0o700)
	_, err = l.upload("Jar v1.FCStd", "mine", Condition{IfMatch: sha("old")})
	assert.ErrorIs(t, err, ErrChanged)
	assert.Equal(t, "newest", l.content("Jar v1.FCStd"))
	files := l.files()
	require.Len(t, files, 2)
	kind, _ := kindOf(files[1])
	assert.Equal(t, store.KindConflict, kind)
	assert.Equal(t, "theirs", l.content(files[1]))

	// Nothing works at all. Then the next look at the folder deals with it.
	l = newUploads(t)
	l.write("Jar v1.FCStd", "old")
	setTheirs := func(mode os.FileMode) {
		require.NoError(t, os.Chmod(filepath.Join(l.dir, l.files()[0]), mode))
	}
	l.swapping = theirsAfter(l, func() {
		setTheirs(0)
		require.NoError(t, os.Chmod(l.dir, 0o555))
	})
	_, err = l.upload("Jar v1.FCStd", "mine", Condition{IfMatch: sha("old")})
	require.NoError(t, os.Chmod(l.dir, 0o755))
	setTheirs(0o644)
	assert.ErrorIs(t, err, syscall.EACCES)
	assert.Len(t, l.files(), 2)
	l.f.account.ReadOnly = true
	l.after(48 * time.Hour)
	assert.Len(t, l.files(), 2, "nothing is changed in a read-only folder")
	l.f.account.ReadOnly = false
	l.after(0)
	assert.Equal(t, []string{"Jar v1.FCStd"}, l.files())
	assert.Contains(t, l.replaced(), "Jar v1.FCStd=theirs")
}

// What a crash leaves in the folder is dealt with at the next start.
func TestLeftByACrash(t *testing.T) {
	crash := func(set func(l *lib)) *lib {
		l := newUploads(t)
		l.write("a/Jar v1.FCStd", "old")
		set(l)
		func() {
			defer func() { require.NotNil(t, recover()) }()
			_, _ = l.upload("a/Jar v1.FCStd", "mine", Condition{IfMatch: sha("old")})
		}()
		require.Len(t, l.files(), 3)
		dir := l.ReplacedDir
		l.restart()
		l.ReplacedDir = dir
		return l
	}
	l := crash(func(l *lib) {
		l.swapping = func(moment string) {
			if moment == "undo" {
				panic("crash")
			}
			l.write("a/Jar v1.FCStd", "theirs")
		}
	})
	l.after(0)
	assert.Equal(t, []string{"a", "a/Jar v1.FCStd"}, l.files())
	assert.Contains(t, l.replaced(), "a/Jar v1.FCStd=theirs")

	// The swap was over, but for the old file, of which there is a copy.
	l = crash(func(l *lib) { l.syncing = func(*os.File) error { panic("crash") } })
	l.after(0)
	assert.Equal(t, []string{"a", "a/Jar v1.FCStd"}, l.files())
	assert.Equal(t, "mine", l.content("a/Jar v1.FCStd"))
	assert.Equal(t, []string{"a/Jar v1.FCStd=old"}, l.replaced())

	// Without a description it may be half an upload, or have been there for so long that the description
	// is gone. It is kept, once it is surely not another server's.
	l.write("a/.syncthing.upload-ABCDEFGHIJKLMNOPQRSTUVW234.tmp", "left")
	l.after(time.Hour)
	assert.Len(t, l.files(), 3)
	l.after(24 * time.Hour)
	assert.Equal(t, []string{"a", "a/Jar v1.FCStd"}, l.files())
	assert.Equal(t, []string{"a/unknown name=left", "a/Jar v1.FCStd=old"}, l.replaced())
	assert.Contains(t, l.log.String(), "is kept with the replaced ones")
}

// A spoiled description does not tell whose the content is, so that stays.
func TestLeftByACrashWithoutADescription(t *testing.T) {
	const id = "ABCDEFGHIJKLMNOPQRSTUVW234"
	l := newUploads(t)
	l.write("a/.syncthing.upload-"+id+".tmp", "theirs")
	kept := filepath.Join(l.ReplacedDir, l.ann.ID)
	require.NoError(t, os.MkdirAll(kept, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(kept, id+".json"), nil, 0o600))
	require.NoError(t, os.Chmod(kept, 0o500))
	l.after(48 * time.Hour)
	assert.Equal(t, []string{"a", "a/.syncthing.upload-" + id + ".tmp"}, l.files(), "it can't be kept elsewhere")
	require.NoError(t, os.Chmod(kept, 0o700))
	l.after(0)
	assert.Equal(t, []string{"a"}, l.files())
	assert.Equal(t, []string{"a/unknown name=theirs"}, l.replaced())
}

const leftID = "ABCDEFGHIJKLMNOPQRSTUVW234"
const left = "a/.syncthing.upload-" + leftID + ".tmp"

// describe adds a replaced file of that age.
func (l *lib) describe(id, p, content string, age time.Duration) {
	l.t.Helper()
	r, err := l.keep(l.t.Context(), l.ann, id, p, strings.NewReader(content))
	require.NoError(l.t, err)
	r.Time = r.Time.Add(-age)
	require.NoError(l.t, writeWhole(l.replacedName(l.ann, id)+infoExt, func(w io.Writer) error { return json.NewEncoder(w).Encode(r) }))
}

// again starts the server anew.
func (l *lib) again() {
	dir, removing := l.ReplacedDir, l.removing
	l.restart()
	l.ReplacedDir, l.removing = dir, removing
}

// Whatever is known of a leftover, and whether it can be removed or not, there is one copy of it.
func TestLeftover(t *testing.T) {
	const p, unknown = "a/Jar v1.FCStd", "a/unknown name"
	const day = 24 * time.Hour
	spoil := func(l *lib) {
		require.NoError(l.t, os.Truncate(l.replacedName(l.ann, leftID)+infoExt, 0))
	}
	states := map[string]struct {
		before func(l *lib)
		path   string // of the copy
		reads  int    // at the first look: one to know the content, and one to copy it
	}{
		"other content":      {func(l *lib) { l.describe(leftID, p, "old", 0) }, p, 2},
		"same content":       {func(l *lib) { l.describe(leftID, p, "theirs", 0) }, p, 1},
		"other content, old": {func(l *lib) { l.describe(leftID, p, "old", 31*day) }, p, 2},
		"same content, old": {func(l *lib) {
			l.describe(leftID, p, "theirs", 31*day)
			require.NoError(l.t, os.WriteFile(l.replacedName(l.ann, leftID)+infoExt+".tmp", nil, 0o600)) // from a crash
		}, p, 1},
		"same content, aging":   {func(l *lib) { l.describe(leftID, p, "theirs", 30*day-time.Minute) }, p, 1},
		"other content spoiled": {func(l *lib) { l.describe(leftID, p, "old", 0); spoil(l) }, unknown, 2},
		"same content spoiled":  {func(l *lib) { l.describe(leftID, p, "theirs", 0); spoil(l) }, unknown, 2},
		"missing":               {func(*lib) {}, unknown, 2},
		"a crash after the copy": {func(l *lib) {
			l.describe(leftID, p, "old", 0)
			l.describe(leftID+"COPY", p, "theirs", 0)
		}, p, 1},
		"replaced there before": {func(l *lib) {
			l.describe(leftID, p, "old", 0)
			l.describe("OTHER", p, "theirs", 29*day)
		}, p, 1},
		"replaced elsewhere": {func(l *lib) {
			l.describe(leftID, p, "old", 0)
			l.describe("OTHER", "b/Jar v1.FCStd", "theirs", 0)
		}, p, 2},
		"replaced by an upload that may yet fail": {func(l *lib) {
			l.describe(leftID, p, "old", 0)
			l.describe("OTHER", p, "theirs", 0)
			l.arriving.Store("OTHER", true)
			l.t.Cleanup(func() { assert.Len(l.t, l.replaced(), 3) })
		}, p, 2},
		"the content of the copy is lost": {func(l *lib) {
			l.describe(leftID, p, "theirs", 0)
			require.NoError(l.t, os.Remove(l.replacedName(l.ann, leftID)))
			l.t.Cleanup(func() { assert.FileExists(l.t, l.replacedName(l.ann, leftID)+infoExt) })
		}, p, 2},
	}
	folders := map[string]func(l *lib) (free func()){
		"writable": nil,
		"mode 0500": func(l *lib) func() {
			folder := filepath.Join(l.dir, "a")
			require.NoError(l.t, os.Chmod(folder, 0o500))
			l.t.Cleanup(func() { _ = os.Chmod(folder, 0o755) })
			return func() { require.NoError(l.t, os.Chmod(folder, 0o755)) }
		},
		"looks writable": func(l *lib) func() {
			l.removing = func() error { return &os.PathError{Op: "unlinkat", Path: left, Err: syscall.EPERM} }
			return func() { l.removing = nil }
		},
		"read-only account": func(l *lib) func() {
			l.ann.ReadOnly, l.f.account.ReadOnly = true, true
			return func() { l.ann.ReadOnly, l.f.account.ReadOnly = false, false }
		},
	}
	for state, c := range states {
		for folder, hold := range folders {
			for _, restart := range []bool{false, true} {
				if restart && strings.Contains(state, "may yet fail") {
					continue // it has ended then
				}
				t.Run(fmt.Sprintf("%s/%s/restart %v", state, folder, restart), func(t *testing.T) {
					l := newUploads(t)
					l.write(left, "theirs")
					c.before(l)
					copies := func() (n int) {
						list, err := l.Replaced(l.ann)
						require.NoError(t, err)
						for _, r := range list {
							b, err := os.ReadFile(l.replacedName(l.ann, r.ID))
							if r.Path == c.path && err == nil && string(b) == "theirs" {
								if _, busy := l.arriving.Load(r.ID); !busy {
									n++
									assert.Less(t, time.Since(r.Time), keepReplaced-leastKept+time.Minute, "time to notice")
								}
							}
						}
						return n
					}
					free := func() {}
					if hold != nil {
						free = hold(l)
					}
					l.now = l.now.Add(48 * time.Hour)
					reads, runs := c.reads, 1
					for look := range 3 {
						if look == 1 && restart {
							l.again()
							if hold != nil {
								reads, runs = reads+1, 2
							}
						}
						l.after(10 * time.Minute)
						assert.Equal(t, 1, copies())
						assert.Len(t, l.read, reads, "it is read again only after a restart")
						if hold != nil {
							assert.Equal(t, "theirs", l.content(left))
						}
					}
					if hold == nil {
						runs = 0
					}
					assert.Equal(t, runs, strings.Count(l.log.String(), "Can't clean up"), "once for each run")
					assert.NotContains(t, l.log.String(), "upload-")
					assert.NotContains(t, l.log.String(), "Jar")

					// Descriptions go by their age, which must not lead to another copy.
					l.cleanReplaced(time.Now())
					l.after(10 * time.Minute)
					free()
					for range 2 {
						l.after(10 * time.Minute)
						assert.Equal(t, []string{"a"}, l.files())
						assert.Equal(t, 1, copies())
					}
					assert.Len(t, l.read, reads)
					l.cleanReplaced(time.Now().Add(leastKept - time.Minute))
					assert.Equal(t, 1, copies())
				})
			}
		}
	}
}

// The other copy may be about to go: a leftover that stays keeps its own until the owner had time to see it.
func TestLeftoverThatOutlivesItsDescription(t *testing.T) {
	l := newUploads(t)
	l.write(left, "theirs")
	l.describe(leftID, "a/Jar v1.FCStd", "old", 0)
	l.removing = func() error { return syscall.EPERM }
	l.after(0)
	l.drop(l.ann, Replaced{ID: leftID})
	l.now = l.now.Add(48 * time.Hour)
	l.after(0)
	assert.Equal(t, []string{"a/Jar v1.FCStd=theirs"}, l.replaced(), "no second one under an unknown name")
}

// If it can't be kept it gets a name that people see, but not where nothing may be changed.
func TestLeftoverThatCannotBeKept(t *testing.T) {
	l := newUploads(t)
	l.write(left, "theirs")
	l.describe(leftID, "a/Jar v1.FCStd", "old", 0)
	kept := filepath.Join(l.ReplacedDir, l.ann.ID)
	require.NoError(t, os.Chmod(kept, 0o500))
	defer os.Chmod(kept, 0o700)
	l.f.account.ReadOnly = true
	l.after(0)
	assert.Equal(t, []string{"a", left}, l.files())
	l.f.account.ReadOnly = false
	l.after(0)
	files := l.files()
	require.Len(t, files, 2)
	assert.Contains(t, files[1], "a/Jar v1.sync-conflict-")
	assert.Equal(t, "theirs", l.content(files[1]))
}

// What is written after the copy was made is not in it, so the file must stay for the next look.
func TestLeftoverThatChanges(t *testing.T) {
	l := newUploads(t)
	l.write(left, "theirs")
	l.describe(leftID, "a/Jar v1.FCStd", "newest", 0) // so what is read is kept already
	l.reading = func(string) {
		l.reading = nil
		time.Sleep(20 * time.Millisecond) // the clock of the file system is coarse
		l.write(left, "newest")
	}
	l.removing = func() error { t.Error("it is removed though it has changed"); return syscall.EPERM }
	l.after(0)
	assert.Equal(t, "newest", l.content(left))
	assert.NotContains(t, l.log.String(), "Can't clean up", "it is no failure")
	l.removing = nil
	l.after(0)
	assert.Equal(t, []string{"a"}, l.files())
}

// Uploads whose temporary file can't be removed although the folder can be written.
func TestUploadThatLeavesAFile(t *testing.T) {
	start := func(swapping func(l *lib) func(string)) (*lib, error) {
		l := newUploads(t)
		l.write("Jar v1.FCStd", "old")
		l.removing = func() error { return syscall.EPERM }
		l.swapping = swapping(l)
		_, err := l.upload("Jar v1.FCStd", "mine", Condition{IfMatch: sha("old")})
		return l, err
	}
	check := func(l *lib, want ...string) {
		for range 3 {
			assert.Equal(t, want, l.replaced())
			assert.Len(t, l.files(), 2)
			l.after(10 * time.Minute)
		}
		assert.Equal(t, 1, strings.Count(l.log.String(), "Can't clean up"))
		l.removing = nil
		l.after(10 * time.Minute)
		assert.Equal(t, want, l.replaced())
		assert.Equal(t, []string{"Jar v1.FCStd"}, l.files())
	}
	l, err := start(func(*lib) func(string) { return nil })
	require.NoError(t, err)
	assert.Equal(t, "mine", l.content("Jar v1.FCStd"))
	check(l, "Jar v1.FCStd=old")

	l, err = start(func(l *lib) func(string) {
		return func(moment string) {
			l.write("other", moment)
			l.rename("other", "Jar v1.FCStd")
		}
	})
	assert.Error(t, err)
	assert.Equal(t, "undo", l.content("Jar v1.FCStd"))
	check(l, "Jar v1.FCStd=before", "Jar v1.FCStd=old")
}

// Syncthing names its own temporary files after those of people.
func TestFilesOfSyncthingStay(t *testing.T) {
	l := newUploads(t)
	for _, name := range []string{"upload-bracket.stl", "upload-", "upload-LEFT", "upload-abcdefghijklmnopqrstuvw234",
		"upload-ABCDEFGHIJKLMNOPQRSTUVW2345", "upload-ABCDEFGHIJKLMNOPQRSTUVW231", "Jar v1.FCStd"} {
		l.write(".syncthing."+name+".tmp", "x")
	}
	l.after(48 * time.Hour)
	assert.Len(t, l.files(), 7)
	assert.Empty(t, l.replaced())
}

// A look at the folder must leave alone what is still arriving.
func TestLookDuringAnUpload(t *testing.T) {
	l := newUploads(t)
	l.write("Jar v1.FCStd", "old")
	l.swapping = func(string) { l.after(48 * time.Hour) }
	_, err := l.upload("Jar v1.FCStd", "new", Condition{IfMatch: sha("old")})
	require.NoError(t, err)
	assert.Equal(t, "new", l.content("Jar v1.FCStd"))
	assert.Equal(t, []string{"Jar v1.FCStd=old"}, l.replaced())
}

// Windows and macOS take such names for one, and so does the index.
func TestNamesThatDifferOnlyInWriting(t *testing.T) {
	l := newUploads(t)
	l.write("T\u00fcr v1.FCStd", "1")
	for _, p := range []string{"t\u00fcr v1.FCStd", "T\u00fcr v1.fcstd", "Tu\u0308r V1.FCStd"} {
		_, err := l.upload(p, "2", Condition{})
		assert.ErrorIs(t, err, ErrExists, p)
		_, err = l.upload(p, "2", Condition{IfMatch: sha("1")})
		assert.ErrorIs(t, err, ErrChanged, "%s: to replace a file takes its exact name", p)
	}
	assert.Len(t, l.files(), 1)
	for _, p := range []string{"T\u00fcr v1.stl", "T\u00fcr v01.FCStd", "x/t\u00fcr v1.FCStd"} {
		_, err := l.upload(p, "2", Condition{})
		assert.NoError(t, err, p)
	}
	var won atomic.Int32
	var all sync.WaitGroup
	for _, p := range []string{"Lid.FCStd", "lid.FCStd", "LID.FCStd", "liD.FCStd"} {
		all.Go(func() {
			if _, err := l.upload(p, "2", Condition{}); err == nil {
				won.Add(1)
			}
		})
	}
	all.Wait()
	assert.EqualValues(t, 1, won.Load())
}

func TestNextVersion(t *testing.T) {
	next := Condition{NextVersion: true}
	for _, c := range []struct {
		there        []string
		upload, want string
	}{
		{[]string{"Jar v5.FCStd", "Jar v7.FCStd"}, "Jar v5.FCStd", "Jar v8.FCStd"},
		{[]string{"Jar v5.FCStd", "jar-v07.fcstd"}, "Jar v5.FCStd", "jar-v08.fcstd"},
		{[]string{"Jar.FCStd"}, "Jar.FCStd", "Jar v2.FCStd"},
		{[]string{"Jar v0_4_1.FCStd", "Jar v0_4.FCStd"}, "Jar.FCStd", "Jar v0_4_2.FCStd"},
		{[]string{"Jar v3.stl", "Jar Lid v4.FCStd", "Jar v6.sync-conflict-20260101-000000-AAAAAAA.FCStd", "x/Jar v9.FCStd"}, "Jar v1.FCStd", "Jar v1.FCStd"},
		{nil, "new/Jar v5.FCStd", "new/Jar v5.FCStd"},
		{[]string{"Jar v7.FCStd", "Jar v8.FCStd/x.md"}, "Jar v7.FCStd", "Jar v9.FCStd"},
	} {
		l := newUploads(t)
		for _, p := range c.there {
			l.write(p, "1")
		}
		saved, err := l.upload(c.upload, "2", next)
		require.NoError(t, err)
		assert.Equal(t, c.want, saved)
		assert.Equal(t, "2", l.content(c.want))
	}
}

func TestNextVersionAtOnce(t *testing.T) {
	l := newUploads(t)
	l.write("Jar v1.FCStd", "1")
	var all sync.WaitGroup
	for range 5 {
		all.Go(func() {
			_, err := l.upload("Jar v1.FCStd", "2", Condition{NextVersion: true})
			assert.NoError(t, err)
		})
	}
	all.Wait()
	assert.Len(t, l.files(), 6)
}

func TestUploadRefusals(t *testing.T) {
	l := newUploads(t)
	l.write("a/Jar v1.FCStd", "1")
	require.NoError(t, os.Symlink("a", filepath.Join(l.dir, "linked")))
	require.NoError(t, os.Symlink("a/Jar v1.FCStd", filepath.Join(l.dir, "Link.FCStd")))
	require.NoError(t, os.Mkdir(filepath.Join(l.root, "bob"), 0o755))
	before := l.files()
	for _, p := range []string{
		"", ".", "..", "/", "../bob/x.FCStd", "a/../../bob/x.FCStd", "a/../x.FCStd", "./x.FCStd", "a//x.FCStd", "a/", "/x.FCStd", l.dir + "/x.FCStd",
		".x.FCStd", ".FCStd", ".stfolder/x.FCStd", "a/.x/x.FCStd", "~syncthing~x.FCStd", "x.FCStd1", "x.FCBak", "x.exe", "x", "a/x.FCStd/",
		"linked/x.FCStd", "linked/new/x.FCStd", "linked/Jar v1.FCStd", "Link.FCStd", "a/Jar v1.FCStd/x.FCStd",
		"x\n.FCStd", "x\x00.FCStd", "x\xff.FCStd", "Jar v1.sync-conflict-20260101-000000-AAAAAAA.FCStd",
		strings.Repeat("x", 300) + ".FCStd", strings.Repeat("d/", fcstd.MaxDepth+1) + "x.FCStd",
		strings.Repeat(strings.Repeat("d", 199)+"/", 4) + strings.Repeat("x", 195) + ".FCStd",
	} {
		for _, c := range []Condition{{}, {IfMatch: sha("1")}, {NextVersion: true}} {
			_, err := l.upload(p, "2", c)
			assert.ErrorIs(t, err, ErrBadPath, "%.60q %v", p, c)
		}
	}
	assert.Equal(t, before, l.files())

	readOnly := l.ann
	readOnly.ReadOnly = true
	_, _, err := l.Upload(t.Context(), readOnly, "x.FCStd", strings.NewReader("1"), Condition{})
	assert.ErrorIs(t, err, ErrReadOnly)
	assert.Equal(t, before, l.files())
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// Whatever stops an upload, nothing of it stays.
func TestUploadThatFails(t *testing.T) {
	l := newUploads(t)
	broken := errors.New("the network is gone")
	ctx, cancel := context.WithCancel(t.Context())
	for _, c := range []struct {
		body io.Reader
		want error
	}{
		{io.LimitReader(zeros{}, fcstd.MaxFile+1), ErrTooLarge},
		{io.MultiReader(strings.NewReader("half"), errReader{broken}), broken},
		{io.MultiReader(strings.NewReader("half"), funcReader(func([]byte) (int, error) { cancel(); return 1, nil }), zeros{}), context.Canceled},
	} {
		_, _, err := l.Upload(ctx, l.ann, "new/x.FCStd", c.body, Condition{})
		assert.ErrorIs(t, err, c.want)
		assert.Empty(t, l.files())
	}
	_, _, err := l.Upload(t.Context(), l.ann, "x.FCStd", io.LimitReader(zeros{}, fcstd.MaxFile), Condition{})
	assert.NoError(t, err, "just the limit")
	_, err = l.upload(strings.Repeat(strings.Repeat("d", 199)+"/", 4)+strings.Repeat("x", 194)+".FCStd", "1", Condition{})
	assert.NoError(t, err, "just the longest path")
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

type funcReader func([]byte) (int, error)

func (r funcReader) Read(p []byte) (int, error) { return r(p) }

// A limit on the size of files stops a write in the middle, as a full disk does. It is so large because
// it counts for the logs of the test itself too.
func TestFullDisk(t *testing.T) {
	const large = 21 << 20
	old := strings.Repeat("x", large)
	l := newUploads(t)
	l.write("Jar v1.FCStd", old)
	signal.Ignore(syscall.SIGXFSZ)
	defer signal.Reset(syscall.SIGXFSZ)
	var was syscall.Rlimit
	require.NoError(t, syscall.Getrlimit(syscall.RLIMIT_FSIZE, &was))
	limited := was
	limited.Cur = 20 << 20
	require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limited))
	_, _, added := l.Upload(t.Context(), l.ann, "x.FCStd", io.LimitReader(zeros{}, large), Condition{})
	// Here the old file can't be kept, so it must stay.
	_, _, replaced := l.Upload(t.Context(), l.ann, "Jar v1.FCStd", strings.NewReader("new"), Condition{IfMatch: sha(old)})
	require.NoError(t, syscall.Setrlimit(syscall.RLIMIT_FSIZE, &was))
	assert.ErrorIs(t, added, syscall.EFBIG)
	assert.ErrorIs(t, replaced, syscall.EFBIG)
	assert.Equal(t, []string{"Jar v1.FCStd"}, l.files())
	assert.Len(t, l.content("Jar v1.FCStd"), large)
	assert.Empty(t, l.replaced())
}

func TestReplacedFiles(t *testing.T) {
	l := newUploads(t)
	bob := l.account("bob")
	l.write("Jar v1.FCStd", "0")
	for i, content := range []string{"1", "2"} {
		_, err := l.upload("Jar v1.FCStd", content, Condition{IfMatch: sha(string(rune('0' + i)))})
		require.NoError(t, err)
	}
	assert.Equal(t, []string{"Jar v1.FCStd=1", "Jar v1.FCStd=0"}, l.replaced(), "the newest first")
	list, err := l.Replaced(l.ann)
	require.NoError(t, err)
	theirs, err := l.Replaced(bob)
	require.NoError(t, err)
	assert.Empty(t, theirs)
	for _, id := range []string{"", ".", "..", "x", "../" + l.ann.ID + "/" + list[0].ID, list[0].ID + ".json"} {
		_, _, err := l.OpenReplaced(l.ann, id)
		assert.ErrorIs(t, err, store.ErrNotFound, id)
	}
	_, _, err = l.OpenReplaced(bob, list[0].ID)
	assert.ErrorIs(t, err, store.ErrNotFound)

	// A crash may leave content without its description.
	orphan := filepath.Join(l.ReplacedDir, l.ann.ID, "ORPHAN")
	require.NoError(t, os.WriteFile(orphan, nil, 0o600))
	l.cleanReplaced(time.Now().Add(29 * 24 * time.Hour))
	assert.Len(t, l.replaced(), 2)
	assert.NoFileExists(t, orphan)
	l.cleanReplaced(time.Now().Add(31 * 24 * time.Hour))
	left, err := os.ReadDir(filepath.Join(l.ReplacedDir, l.ann.ID))
	require.NoError(t, err)
	assert.Empty(t, left)
}

// A crash or a bad disk may leave a description that can't be read. That must not hide the others.
func TestUnreadableDescription(t *testing.T) {
	l := newUploads(t)
	l.write("Jar v1.FCStd", "old")
	_, err := l.upload("Jar v1.FCStd", "new", Condition{IfMatch: sha("old")})
	require.NoError(t, err)
	dir := filepath.Join(l.ReplacedDir, l.ann.ID)
	for name, content := range map[string]string{"EMPTY.json": "", "EMPTY": "x", "NULL.json": "null", "HALF.json": `{"ID":"HA`, "HALF.json.tmp": ""} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	assert.Equal(t, []string{"Jar v1.FCStd=old"}, l.replaced())
	l.replaced()
	assert.Equal(t, 1, strings.Count(l.log.String(), "EMPTY"), "not at each request")
	_, _, err = l.OpenReplaced(l.ann, "EMPTY")
	assert.ErrorIs(t, err, store.ErrNotFound)

	l.cleanReplaced(time.Now().Add(29 * 24 * time.Hour))
	assert.FileExists(t, filepath.Join(dir, "EMPTY"), "perhaps somebody wants it back")
	l.cleanReplaced(time.Now().Add(31 * 24 * time.Hour))
	left, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, left)
}

// The description gets its name only when it is complete.
func TestDescriptionIsWrittenApart(t *testing.T) {
	name := filepath.Join(t.TempDir(), "X.json")
	assert.Error(t, writeWhole(name, func(w io.Writer) error {
		_, _ = io.WriteString(w, "half")
		assert.NoFileExists(t, name)
		return errors.New("full")
	}))
	assert.NoFileExists(t, name)
	assert.NoFileExists(t, name+".tmp")
}

// Folders that only look different are one to Windows and macOS, so an upload makes no second one.
func TestUploadToAFolderThatIsThere(t *testing.T) {
	l := newUploads(t)
	l.write("Kitchen/Jars/Jar v1.FCStd", "1")
	l.write("caf\u00e9/Cup.FCStd", "1")
	for p, want := range map[string]string{
		"kitchen/jars/Lid.FCStd": "Kitchen/Jars/Lid.FCStd",
		"KITCHEN/new/Hook.FCStd": "Kitchen/new/Hook.FCStd",
		"cafe\u0301/Ladle.FCStd": "caf\u00e9/Ladle.FCStd",
	} {
		saved, err := l.upload(p, "x", Condition{})
		require.NoError(t, err, p)
		assert.Equal(t, want, saved)
		assert.Equal(t, "x", l.content(want))
	}
	saved, err := l.upload("kitchen/jars/Jar.FCStd", "2", Condition{NextVersion: true})
	require.NoError(t, err)
	assert.Equal(t, "Kitchen/Jars/Jar v2.FCStd", saved)

	_, err = l.upload("kitchen/JARS/Jar v1.FCStd", "2", Condition{})
	assert.ErrorIs(t, err, ErrExists)
	there, err := l.Taken(t.Context(), l.ann, "kitchen/JARS/jar v1.FCStd")
	require.NoError(t, err)
	assert.Equal(t, "Kitchen/Jars/Jar v1.FCStd", there.Path)
	saved, err = l.upload("kitchen/JARS/Jar v1.FCStd", "3", Condition{IfMatch: sha("1")})
	require.NoError(t, err)
	assert.Equal(t, "Kitchen/Jars/Jar v1.FCStd", saved)
	assert.Equal(t, []string{"Kitchen/Jars/Jar v1.FCStd=1"}, l.replaced())

	// On Linux both can be there all the same. Then the exact name counts.
	l.write("kitchen/Own.FCStd", "1")
	for _, dir := range []string{"kitchen", "Kitchen"} {
		saved, err = l.upload(dir+"/Two.FCStd", "x", Condition{})
		require.NoError(t, err)
		assert.Equal(t, dir+"/Two.FCStd", saved)
	}

	require.NoError(t, os.Symlink("Kitchen", filepath.Join(l.dir, "Link")))
	_, err = l.upload("Link/x.FCStd", "x", Condition{})
	assert.ErrorIs(t, err, ErrBadPath)
	saved, err = l.upload("link/x.FCStd", "x", Condition{})
	require.NoError(t, err)
	assert.Equal(t, "link/x.FCStd", saved, "a symlink is no folder here")
}

func TestUploadsMakeOneFolder(t *testing.T) {
	for range 10 {
		l := newUploads(t)
		var all sync.WaitGroup
		for i, dir := range []string{"New/In", "new/in", "NEW/IN", "new/In"} {
			all.Go(func() {
				_, _, err := l.Upload(t.Context(), l.ann, fmt.Sprintf("%s/x%d.FCStd", dir, i), strings.NewReader("x"), Condition{})
				assert.NoError(t, err)
			})
		}
		all.Wait()
		assert.Len(t, l.files(), 2+4, l.files())
	}
}

// Somebody saves a file there after the upload has looked whether the name is free.
func TestNameTakenAtTheLastMoment(t *testing.T) {
	l := newUploads(t)
	l.swapping = func(moment string) {
		assert.Equal(t, "create", moment)
		l.write("Jar.FCStd", "theirs")
	}
	_, err := l.upload("Jar.FCStd", "mine", Condition{})
	assert.ErrorIs(t, err, ErrExists)
	assert.Equal(t, "theirs", l.content("Jar.FCStd"))
	assert.Equal(t, []string{"Jar.FCStd"}, l.files())
}
