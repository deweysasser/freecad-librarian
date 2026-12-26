package fcstd

import (
	"archive/zip"
	"context"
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

	files, _, err := closureWithin(t.Context(), root, "Main.FCStd", 1500, 5000)
	require.NoError(t, err)
	assert.Len(t, files, 3)
	_, _, err = closureWithin(t.Context(), root, "Main.FCStd", 1000, 5000)
	assert.ErrorIs(t, err, ErrTooMuch, "one document")
	_, _, err = closureWithin(t.Context(), root, "Main.FCStd", 1500, 3000)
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
