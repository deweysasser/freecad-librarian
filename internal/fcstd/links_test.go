package fcstd

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// many returns n different links.
func many(prefix string, n int) (links []string) {
	for i := range n {
		links = append(links, fmt.Sprintf("%s%d.FCStd", prefix, i))
	}
	return links
}

func TestClosureLimitsLinksOfOneDocument(t *testing.T) {
	dir := t.TempDir()
	design(t, dir, "Full.FCStd", many("a", maxLinks-1)...)
	design(t, dir, "Over.FCStd", many("a", maxLinks+1)...)
	design(t, dir, "Same.FCStd", strings.Split(strings.Repeat("a.FCStd,", 3*maxLinks)+"b.FCStd", ",")...)
	design(t, dir, "Main.FCStd", "Over.FCStd")

	files, missing, err := closure(t, dir, "Full.FCStd")
	require.NoError(t, err)
	assert.Equal(t, maxLinks, len(files)+len(missing))
	_, _, err = closure(t, dir, "Over.FCStd")
	assert.ErrorIs(t, err, ErrTooMuch)
	_, _, err = closure(t, dir, "Main.FCStd")
	assert.ErrorIs(t, err, ErrTooMuch, "a linked file may not hide it")
	_, missing, err = closure(t, dir, "Same.FCStd")
	require.NoError(t, err, "one part used many times is one link")
	assert.Equal(t, []string{"a.FCStd", "b.FCStd"}, missing)
}

func TestClosureLimitsFiles(t *testing.T) {
	dir := t.TempDir()
	design(t, dir, "Main.FCStd", "A.FCStd", "B.FCStd")
	design(t, dir, "A.FCStd", many("a", maxLinks/2)...)
	design(t, dir, "B.FCStd", many("b", maxLinks/2)...)
	_, _, err := closure(t, dir, "Main.FCStd")
	assert.ErrorIs(t, err, ErrTooMuch)
}

// The limit has to act while reading: this document never gets to its end.
func TestClosureStopsReadingAtTheLimit(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "Main.FCStd"))
	require.NoError(t, err)
	z := zip.NewWriter(f)
	w, err := z.Create("Document.xml")
	require.NoError(t, err)
	_, err = io.WriteString(w, `<Document>`)
	require.NoError(t, err)
	for _, l := range many("a", maxLinks+1) {
		_, err = fmt.Fprintf(w, `<XLink file="%s"/>`, l)
		require.NoError(t, err)
	}
	_, err = io.WriteString(w, `</Broken>`)
	require.NoError(t, err)
	require.NoError(t, z.Close())
	require.NoError(t, f.Close())
	_, _, err = closure(t, dir, "Main.FCStd")
	assert.ErrorIs(t, err, ErrTooMuch)
}

func TestClosureLimitsBytes(t *testing.T) {
	dir := t.TempDir()
	padded := func(name string, size int, links ...string) {
		design(t, dir, name, append(links, strings.Repeat("x", size))...)
	}
	padded("Main.FCStd", 1000, "A.FCStd", "B.FCStd")
	padded("A.FCStd", 1000)
	padded("B.FCStd", 1000)
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer root.Close()

	files, _, _, err := closureWithin(t.Context(), root, "Main.FCStd", 1500, 5000)
	require.NoError(t, err)
	assert.Len(t, files, 3)
	_, _, _, err = closureWithin(t.Context(), root, "Main.FCStd", 1000, 5000)
	assert.ErrorIs(t, err, ErrTooMuch, "one document")
	_, _, _, err = closureWithin(t.Context(), root, "Main.FCStd", 1500, 3000)
	assert.ErrorIs(t, err, ErrTooMuch, "all together")
}

func TestClosureRefusesHugeDocument(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "Main.FCStd"))
	require.NoError(t, err)
	z := zip.NewWriter(f)
	w, err := z.Create("Document.xml")
	require.NoError(t, err)
	_, err = io.WriteString(w, `<Document>`)
	require.NoError(t, err)
	line := []byte(strings.Repeat(" ", 1<<20-7) + "<a></a>")
	for range 201 {
		_, err = w.Write(line)
		require.NoError(t, err)
	}
	_, err = io.WriteString(w, `</Document>`)
	require.NoError(t, err)
	require.NoError(t, z.Close())
	require.NoError(t, f.Close())
	_, _, err = closure(t, dir, "Main.FCStd")
	assert.ErrorIs(t, err, ErrTooMuch)
}

// lapsing is a context that ends once it has been asked a number of times.
type lapsing struct {
	context.Context
	left int
}

func (c *lapsing) Err() error {
	if c.left--; c.left < 0 {
		return context.Canceled
	}
	return nil
}

func TestClosureStopsWithItsContext(t *testing.T) {
	dir := t.TempDir()
	design(t, dir, "Chain0.FCStd", "Chain1.FCStd")
	design(t, dir, "Chain1.FCStd", "Chain0.FCStd")
	design(t, dir, "Long.FCStd", many("a", 900)...)
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer root.Close()
	for _, main := range []string{"Chain0.FCStd", "Long.FCStd"} {
		asked := &lapsing{t.Context(), 1 << 30}
		_, _, err = Closure(asked, root, main)
		require.NoError(t, err)
		n := 1<<30 - asked.left
		require.Greater(t, n, 2, main)
		for after := 0; after < n; after += 1 + n/50 {
			_, _, err = Closure(&lapsing{t.Context(), after}, root, main)
			require.ErrorIs(t, err, context.Canceled, "%s after %d", main, after)
		}
	}
}

func TestOpen(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a"), []byte("x"), 0o644))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "d"), 0o755))
	require.NoError(t, os.Symlink("a", filepath.Join(dir, "link")))
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o644))
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer root.Close()

	f, err := Open(root, "a")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	for _, name := range []string{"d", "link", "pipe", "none", "a/", "", "/", "../" + filepath.Base(dir) + "/a", filepath.Join(dir, "a"), "a\x00"} {
		done := make(chan error, 1)
		go func() {
			_, err := Open(root, name)
			done <- err
		}()
		select {
		case err := <-done:
			assert.Error(t, err, "%q", name)
		case <-time.After(10 * time.Second):
			t.Fatalf("opening %q hangs", name)
		}
	}
}

// The decoder keeps one token in memory, and attributes there take many times their size.
func TestClosureLimitsOneToken(t *testing.T) {
	for name, parts := range map[string][3]string{
		"attributes": {`<Document`, strings.Repeat(` a=""`, 10_000), `/>`},
		"text":       {`<Document>`, strings.Repeat("x", 50_000), `</Document>`},
		"comment":    {`<!--`, strings.Repeat("x", 50_000), `--><Document/>`},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			f, err := os.Create(filepath.Join(dir, "Main.FCStd"))
			require.NoError(t, err)
			z := zip.NewWriter(f)
			w, err := z.Create("Document.xml")
			require.NoError(t, err)
			_, err = io.WriteString(w, parts[0])
			require.NoError(t, err)
			for range 400 { // 4 million attributes, or 20 MB
				_, err = io.WriteString(w, parts[1])
				require.NoError(t, err)
			}
			_, err = io.WriteString(w, parts[2])
			require.NoError(t, err)
			require.NoError(t, z.Close())
			require.NoError(t, f.Close())

			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, _, err = closure(t, dir, "Main.FCStd")
			runtime.ReadMemStats(&after)
			assert.ErrorIs(t, err, ErrTooMuch)
			used := (after.TotalAlloc - before.TotalAlloc) >> 20
			t.Logf("allocated %d MB", used)
			assert.Less(t, used, uint64(100))
		})
	}
}

// The limit is for each token, so a long document of short ones is fine.
func TestClosureOfManyTokens(t *testing.T) {
	dir := t.TempDir()
	links := []string{"A.FCStd"}
	for range 3 * maxToken / 40 {
		links = append(links, "A.FCStd")
	}
	design(t, dir, "Main.FCStd", links...)
	_, missing, err := closure(t, dir, "Main.FCStd")
	require.NoError(t, err)
	assert.Equal(t, []string{"A.FCStd"}, missing)
}

// zipped makes a file of a document and n empty members.
func zipped(t *testing.T, dir, name string, n int) {
	t.Helper()
	f, err := os.Create(filepath.Join(dir, name))
	require.NoError(t, err)
	z := zip.NewWriter(f)
	w, err := z.Create("Document.xml")
	require.NoError(t, err)
	_, err = io.WriteString(w, `<Document><XLink file="A.FCStd"/></Document>`)
	require.NoError(t, err)
	for i := range n {
		_, err := z.CreateRaw(&zip.FileHeader{Name: fmt.Sprintf("%x", i)})
		require.NoError(t, err)
	}
	require.NoError(t, z.Close())
	require.NoError(t, f.Close())
}

func TestClosureLimitsZipDirectory(t *testing.T) {
	dir := t.TempDir()
	design(t, dir, "A.FCStd")
	zipped(t, dir, "Large.FCStd", 5000) // the largest real one has 874
	zipped(t, dir, "Over.FCStd", 300_000)
	files, _, err := closure(t, dir, "Large.FCStd")
	require.NoError(t, err)
	assert.Len(t, files, 2)

	// The end record says there are few members, or none of the directory's size.
	b, err := os.ReadFile(filepath.Join(dir, "Over.FCStd"))
	require.NoError(t, err)
	end := bytes.LastIndex(b, []byte("PK\x05\x06"))
	lying := bytes.Clone(b)
	end64 := bytes.LastIndex(lying, []byte("PK\x06\x06"))
	require.Greater(t, end64, 0)
	binary.LittleEndian.PutUint64(lying[end64+24:], 1)
	binary.LittleEndian.PutUint64(lying[end64+32:], 1)
	binary.LittleEndian.PutUint16(lying[end+8:], 0xffff)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Lying.FCStd"), lying, 0o644))

	for _, name := range []string{"Over.FCStd", "Lying.FCStd"} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, _, err = closure(t, dir, name)
		runtime.ReadMemStats(&after)
		assert.ErrorIs(t, err, ErrTooMuch, name)
		used := (after.TotalAlloc - before.TotalAlloc) >> 20
		t.Logf("%s allocated %d MB", name, used)
		assert.Less(t, used, uint64(30), name)
	}
}

// The limit on the list of members does not count what is read of the document.
func TestClosureOfDocumentLargerThanDirectoryLimit(t *testing.T) {
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "Main.FCStd"))
	require.NoError(t, err)
	z := zip.NewWriter(f)
	w, err := z.CreateHeader(&zip.FileHeader{Name: "Document.xml", Method: zip.Store})
	require.NoError(t, err)
	_, err = io.WriteString(w, `<Document>`+strings.Repeat(`<a>some text</a>`, 3*maxDirectory/16)+`<XLink file="A.FCStd"/></Document>`)
	require.NoError(t, err)
	require.NoError(t, z.Close())
	require.NoError(t, f.Close())
	_, missing, err := closure(t, dir, "Main.FCStd")
	require.NoError(t, err)
	assert.Equal(t, []string{"A.FCStd"}, missing)
}

func TestClosureLimitsFileSize(t *testing.T) {
	dir := t.TempDir()
	design(t, dir, "Main.FCStd", "Huge.FCStd")
	design(t, dir, "Huge.FCStd")
	require.NoError(t, os.Truncate(filepath.Join(dir, "Huge.FCStd"), 200<<20+1))
	for _, name := range []string{"Huge.FCStd", "Main.FCStd"} {
		_, _, err := closure(t, dir, name)
		assert.ErrorIs(t, err, ErrTooMuch, name)
	}
}

func TestClosureLimitsDepth(t *testing.T) {
	dir := t.TempDir()
	deepest := strings.Repeat("d/", 100) + "A.FCStd"
	design(t, dir, deepest)
	design(t, dir, "d/"+deepest)
	design(t, dir, "Main.FCStd", deepest, "d/"+deepest)
	files, missing, err := closure(t, dir, "Main.FCStd")
	require.NoError(t, err)
	assert.Equal(t, []string{"Main.FCStd", deepest}, files)
	assert.Equal(t, []string{"d/" + deepest}, missing)
}
