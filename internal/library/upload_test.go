package library

import (
	"context"
	"errors"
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
	assert.Equal(t, []string{"Jar v1.FCStd=old"}, l.replaced(), "no copy of what stays, or there would be one more each time")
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
	assert.Contains(t, l.log.String(), "left by a crash")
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

// What can't be removed stays for as long as that is so. A copy at each look would fill the disk.
func TestLeftoverThatCannotBeRemoved(t *testing.T) {
	const id = "ABCDEFGHIJKLMNOPQRSTUVW234"
	const left = "a/.syncthing.upload-" + id + ".tmp"
	describe := func(l *lib, id, content string) {
		_, err := l.keep(t.Context(), l.ann, id, "a/Jar v1.FCStd", strings.NewReader(content))
		require.NoError(t, err)
	}
	for name, c := range map[string]struct {
		before        func(l *lib)
		held, handled []string // with the folder read-only, and then not
	}{
		"other content": {func(l *lib) { describe(l, id, "old") },
			[]string{"a/Jar v1.FCStd=old"}, []string{"a/Jar v1.FCStd=theirs", "a/Jar v1.FCStd=old"}},
		"same content": {func(l *lib) { describe(l, id, "theirs") },
			[]string{"a/Jar v1.FCStd=theirs"}, []string{"a/Jar v1.FCStd=theirs"}},
		"spoiled description": {func(l *lib) {
			describe(l, id, "old")
			require.NoError(t, os.Truncate(filepath.Join(l.ReplacedDir, l.ann.ID, id+".json"), 0))
		}, nil, []string{"a/unknown name=theirs"}},
		"no description": {func(*lib) {}, nil, []string{"a/unknown name=theirs"}},
		"a crash after the copy": {func(l *lib) {
			describe(l, id, "old")
			describe(l, "COPY", "theirs")
		}, []string{"a/Jar v1.FCStd=theirs", "a/Jar v1.FCStd=old"}, []string{"a/Jar v1.FCStd=theirs", "a/Jar v1.FCStd=old"}},
	} {
		t.Run(name, func(t *testing.T) {
			l := newUploads(t)
			l.write(left, "theirs")
			c.before(l)
			folder := filepath.Join(l.dir, "a")
			require.NoError(t, os.Chmod(folder, 0o500))
			defer os.Chmod(folder, 0o755)
			l.now = l.now.Add(48 * time.Hour)
			kept := filepath.Join(l.ReplacedDir, l.ann.ID)
			before, _ := os.ReadDir(kept)
			for range 3 {
				l.after(10 * time.Minute)
				assert.Equal(t, c.held, l.replaced())
				after, _ := os.ReadDir(kept)
				assert.Len(t, after, len(before))
				assert.Equal(t, "theirs", l.content(left))
			}
			assert.Equal(t, 1, strings.Count(l.log.String(), "Can't clean up"), "once for each run")

			require.NoError(t, os.Chmod(folder, 0o755))
			for range 2 {
				l.after(10 * time.Minute)
				assert.Equal(t, c.handled, l.replaced())
				assert.Equal(t, []string{"a"}, l.files())
			}
		})
	}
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
