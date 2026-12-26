package fcstd

import (
	"archive/zip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// design writes a file as FreeCAD does, linking to the given files.
func design(t *testing.T, dir, name string, links ...string) {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	f, err := os.Create(path)
	require.NoError(t, err)
	defer f.Close()
	z := zip.NewWriter(f)
	w, err := z.Create("Document.xml")
	require.NoError(t, err)
	var xml strings.Builder
	xml.WriteString(`<?xml version='1.0' encoding='utf-8'?><Document><Part file="PartShape.brp"/><XLink file="" name="Body"/>`)
	for _, l := range links {
		xml.WriteString(`<XLink file="` + strings.ReplaceAll(l, "&", "&amp;") + `" stamp="x" name="Body"/>`)
	}
	xml.WriteString(`</Document>`)
	_, err = io.WriteString(w, xml.String())
	require.NoError(t, err)
	require.NoError(t, z.Close())
}

func closure(t *testing.T, dir, main string) (files, missing []string, err error) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer root.Close()
	return Closure(t.Context(), root, main)
}

func TestClosure(t *testing.T) {
	outer := t.TempDir()
	dir := filepath.Join(outer, "ann")
	design(t, outer, "bob/Secret.FCStd")
	design(t, dir, "Boxes/Tray v2.FCStd", "Lid & Pin.FCStd", "../Parts/Screw.FCStd", "Lid & Pin.FCStd")
	design(t, dir, "Boxes/Lid & Pin.FCStd", "../Parts/Screw.FCStd", "Tray v2.FCStd") // a loop
	design(t, dir, "Parts/Screw.FCStd", "Gone.FCStd", "../../bob/Secret.FCStd", outer+"/bob/Secret.FCStd")

	files, missing, err := closure(t, dir, "Boxes/Tray v2.FCStd")
	require.NoError(t, err)
	assert.Equal(t, []string{"Boxes/Tray v2.FCStd", "Boxes/Lid & Pin.FCStd", "Parts/Screw.FCStd"}, files)
	assert.Equal(t, []string{"Parts/Gone.FCStd", "../bob/Secret.FCStd", outer + "/bob/Secret.FCStd"}, missing)
}

func TestClosureRefusesSymlinks(t *testing.T) {
	dir := t.TempDir()
	design(t, dir, "Parts/Screw.FCStd")
	design(t, dir, "Tray.FCStd", "Linked/Screw.FCStd", "Screw.FCStd")
	require.NoError(t, os.Symlink("Parts", filepath.Join(dir, "Linked")))
	require.NoError(t, os.Symlink("Parts/Screw.FCStd", filepath.Join(dir, "Screw.FCStd")))

	files, missing, err := closure(t, dir, "Tray.FCStd")
	require.NoError(t, err)
	assert.Equal(t, []string{"Tray.FCStd"}, files)
	assert.Equal(t, []string{"Linked/Screw.FCStd", "Screw.FCStd"}, missing)

	_, _, err = closure(t, dir, "Screw.FCStd")
	assert.Error(t, err)
}

func TestClosureOfBrokenFiles(t *testing.T) {
	dir := t.TempDir()
	design(t, dir, "Tray.FCStd", "Broken.FCStd")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Broken.FCStd"), []byte("not a zip"), 0o644))

	files, missing, err := closure(t, dir, "Tray.FCStd")
	require.NoError(t, err, "FreeCAD decides what a broken part means")
	assert.Equal(t, []string{"Tray.FCStd", "Broken.FCStd"}, files)
	assert.Empty(t, missing)

	_, _, err = closure(t, dir, "Broken.FCStd")
	assert.ErrorContains(t, err, "zip")
	_, _, err = closure(t, dir, "Absent.FCStd")
	assert.ErrorIs(t, err, fs.ErrNotExist)
}
