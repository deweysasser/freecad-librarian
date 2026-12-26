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
