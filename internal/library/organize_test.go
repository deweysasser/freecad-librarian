package library

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/store"
)

func (l *lib) there(name string) bool {
	_, err := os.Lstat(filepath.Join(l.dir, name))
	return err == nil
}

func (l *lib) names(dir string) (names []string) {
	files, err := os.ReadDir(filepath.Join(l.dir, dir))
	require.NoError(l.t, err)
	for _, f := range files {
		names = append(names, f.Name())
	}
	return names
}

// deleted writes and indexes files with this content, one design each, and has the owner delete those that at gives a
// time for.
func (l *lib) deleted(files map[string]string, at func(p string) time.Time) {
	l.t.Helper()
	ctx := l.t.Context()
	var es []store.Entry
	for p, content := range files {
		l.write(p, content)
		es = append(es, store.Entry{Path: p, Kind: store.KindDesign, SHA256: sha(content)})
	}
	_, err := l.st.Replace(ctx, l.ann.ID, es)
	require.NoError(l.t, err)
	d, err := l.st.Search(ctx, store.Viewer{Account: l.ann.ID}, store.Query{})
	require.NoError(l.t, err)
	require.Len(l.t, d.Designs, len(files))
	now := l.st.Now
	defer func() { l.st.Now = now }()
	for _, c := range d.Designs {
		if when := at(c.Current.Path); !when.IsZero() {
			l.st.Now = func() time.Time { return when }
			require.NoError(l.t, l.st.MarkFiles(ctx, l.ann.ID, []string{c.Current.ID}))
		}
	}
}

func justNow(string) time.Time { return time.Now() }

func TestRemove(t *testing.T) {
	l := newLib(t)
	ctx := t.Context()
	l.deleted(map[string]string{"a/Jar v1.FCStd": "1", "a/Pot v2.FCStd": "2", "a/Kept v1.FCStd": "kept"}, func(p string) (at time.Time) {
		if p != "a/Kept v1.FCStd" {
			at = time.Now()
		}
		return at
	})

	assert.ErrorIs(t, l.Remove(ctx, l.ann, "a/Jar v1.FCStd", sha("other")), ErrChanged, "another content than the one deleted")
	assert.ErrorIs(t, l.Remove(ctx, l.ann, "a/Kept v1.FCStd", sha("kept")), ErrChanged, "its owner has not deleted it")
	assert.ErrorIs(t, l.Remove(ctx, l.ann, "a/Gone.FCStd", sha("1")), ErrChanged)
	assert.ErrorIs(t, l.Remove(ctx, l.ann, "b/Jar v1.FCStd", sha("1")), ErrChanged)
	assert.ErrorIs(t, l.Remove(ctx, l.ann, "../ann/a/Jar v1.FCStd", sha("1")), ErrBadPath)
	assert.ErrorIs(t, l.Remove(ctx, l.ann, "a/.hidden.FCStd", sha("1")), ErrBadPath)
	assert.Equal(t, []string{"Jar v1.FCStd", "Kept v1.FCStd", "Pot v2.FCStd"}, l.names("a"), "nothing is gone, and nothing is left behind")

	require.NoError(t, os.Symlink(filepath.Join(l.dir, "a/Pot v2.FCStd"), filepath.Join(l.dir, "a/Link.FCStd")))
	assert.Error(t, l.Remove(ctx, l.ann, "a/Link.FCStd", sha("2")))
	assert.True(t, l.there("a/Link.FCStd") && l.there("a/Pot v2.FCStd"))
	require.NoError(t, os.Remove(filepath.Join(l.dir, "a/Link.FCStd")))

	readOnly := l.ann
	readOnly.ReadOnly = true
	assert.ErrorIs(t, l.Remove(ctx, readOnly, "a/Jar v1.FCStd", sha("1")), ErrReadOnly)

	require.NoError(t, l.Remove(ctx, l.ann, "a/Jar v1.FCStd", sha("1")))
	assert.Equal(t, []string{"Kept v1.FCStd", "Pot v2.FCStd"}, l.names("a"))
}

// A file that is saved again while it is read for its removal stays.
func TestRemoveWhileSaved(t *testing.T) {
	l := newLib(t)
	l.deleted(map[string]string{"Jar v1.FCStd": "1"}, justNow)
	l.reading = func(string) { l.write("Jar v1.FCStd", "saved again") }
	assert.ErrorIs(t, l.Remove(t.Context(), l.ann, "Jar v1.FCStd", sha("1")), ErrChanged)
	assert.Equal(t, []string{"Jar v1.FCStd"}, l.names("."))
	b, err := os.ReadFile(filepath.Join(l.dir, "Jar v1.FCStd"))
	require.NoError(t, err)
	assert.Equal(t, "saved again", string(b))
}

// So does one that its owner restores in that time.
func TestRemoveWhileRestored(t *testing.T) {
	l := newLib(t)
	ctx := t.Context()
	l.deleted(map[string]string{"Jar v1.FCStd": "1"}, justNow)
	l.reading = func(string) {
		assert.NoError(t, l.st.DropMark(ctx, store.Mark{Account: l.ann.ID, SHA256: sha("1")}))
	}
	assert.ErrorIs(t, l.Remove(ctx, l.ann, "Jar v1.FCStd", sha("1")), ErrChanged)
	assert.Equal(t, []string{"Jar v1.FCStd"}, l.names("."))
}

func TestPurge(t *testing.T) {
	l := newLib(t)
	ctx := t.Context()
	start := time.Now()
	long := start.Add(-keepDeleted - time.Hour)
	l.deleted(map[string]string{"Old v1.FCStd": "old", "Saved v1.FCStd": "before", "Moved v1.FCStd": "moved", "Twice v1.FCStd": "old",
		"New v1.FCStd": "new"}, func(p string) time.Time {
		if p == "New v1.FCStd" {
			return start.Add(-keepDeleted + time.Hour)
		}
		return long
	})
	marks := func() (shas []string) {
		ms, err := l.st.Marks(ctx, start.Add(time.Hour))
		require.NoError(t, err)
		for _, m := range ms {
			shas = append(shas, m.SHA256)
		}
		return shas
	}
	require.Len(t, marks(), 4)
	l.write("Saved v1.FCStd", "after") // so the mark is for what is no longer there
	require.NoError(t, os.Rename(filepath.Join(l.dir, "Moved v1.FCStd"), filepath.Join(l.dir, "Elsewhere v1.FCStd")))

	l.purge(ctx, start)
	assert.Equal(t, []string{"Elsewhere v1.FCStd", "New v1.FCStd", "Saved v1.FCStd"}, l.names("."),
		"only what was deleted 30 days ago, and is still that where the index has it, is gone")
	assert.Len(t, marks(), 4, "the marks stay while the index has the files")

	// The index follows, with the file that was moved by hand: that is still deleted, and goes next.
	_, err := l.st.Replace(ctx, l.ann.ID, []store.Entry{
		{Path: "Elsewhere v1.FCStd", Kind: store.KindDesign, SHA256: sha("moved")},
		{Path: "New v1.FCStd", Kind: store.KindDesign, SHA256: sha("new")},
		{Path: "Saved v1.FCStd", Kind: store.KindDesign, SHA256: sha("after")},
	})
	require.NoError(t, err)
	l.purge(ctx, start)
	assert.Equal(t, []string{"New v1.FCStd", "Saved v1.FCStd"}, l.names("."))
	assert.ElementsMatch(t, []string{sha("new"), sha("moved")}, marks())
}

func TestMove(t *testing.T) {
	l := newLib(t)
	ctx := t.Context()
	l.write("a/Jar v1.FCStd", "1")
	l.write("b/jar V1.fcstd", "other")

	moved, err := l.Move(ctx, l.ann, "a/Jar v1.FCStd", "new/deep")
	require.NoError(t, err)
	assert.Equal(t, "new/deep/Jar v1.FCStd", moved)
	assert.True(t, l.there("new/deep/Jar v1.FCStd") && !l.there("a/Jar v1.FCStd"))

	_, err = l.Move(ctx, l.ann, "new/deep/Jar v1.FCStd", "b")
	assert.ErrorIs(t, err, ErrExists, "a name that only looks different is taken too")
	assert.True(t, l.there("new/deep/Jar v1.FCStd") && l.there("b/jar V1.fcstd"))

	for _, to := range []string{"..", "../bob", "/tmp", ".hidden", "a/../../x"} {
		_, err = l.Move(ctx, l.ann, "new/deep/Jar v1.FCStd", to)
		assert.ErrorIs(t, err, ErrBadPath, to)
	}
	_, err = l.Move(ctx, l.ann, "a/Gone.FCStd", "b")
	assert.ErrorIs(t, err, ErrChanged)
	_, err = l.Move(ctx, l.ann, "a/Gone.FCStd", "never")
	assert.ErrorIs(t, err, ErrChanged)
	assert.False(t, l.there("never"), "a folder made for nothing is removed again")

	moved, err = l.Move(ctx, l.ann, "new/deep/Jar v1.FCStd", ".")
	require.NoError(t, err)
	assert.Equal(t, "Jar v1.FCStd", moved)
}
