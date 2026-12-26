package library

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/store"
)

func TestEmpty(t *testing.T) {
	root := t.TempDir()
	l := New(root, nil, zerolog.Nop())
	ann := store.Account{Dir: "ann"}
	_, err := l.Empty(t.Context(), ann)
	assert.Error(t, err, "a missing folder is not an empty one")

	dir := filepath.Join(root, "ann")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub", ".git"), 0o700))
	write := func(name string) string {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
		return p
	}
	write("Jar.FCBak")
	write("sub/.git/Jar.FCStd")
	write("photo.jpg")
	empty, err := l.Empty(t.Context(), ann)
	require.NoError(t, err)
	assert.True(t, empty, "nothing there belongs in an index")

	for _, name := range []string{"sub/Jar.FCStd", "a.md", "Jar.sync-conflict-1.FCStd"} {
		p := write(name)
		empty, err = l.Empty(t.Context(), ann)
		require.NoError(t, err)
		assert.False(t, empty, name)
		require.NoError(t, os.Remove(p))
	}
	big := write("big.stl")
	require.NoError(t, os.Truncate(big, 1<<40))
	empty, err = l.Empty(t.Context(), ann)
	require.NoError(t, err)
	assert.False(t, empty, "a file that is too large is still one")
	require.NoError(t, os.Remove(big))

	if os.Getuid() != 0 {
		require.NoError(t, os.Chmod(filepath.Join(dir, "sub"), 0))
		defer os.Chmod(filepath.Join(dir, "sub"), 0o700)
		empty, err = l.Empty(t.Context(), ann)
		require.NoError(t, err)
		assert.False(t, empty, "nobody knows what is in a folder that can't be read")
	}
}
