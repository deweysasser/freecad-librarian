package fcstd

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
)

// maxLink is the longest path that Linux opens, in bytes.
const maxLink = 4096

var errNotPlain = errors.New("not an ordinary file, or behind a symlink")

// Lstat describes what is at name, which may not have a symlink in any part but the last.
func Lstat(root *os.Root, name string) (fs.FileInfo, error) {
	for i, c := range name {
		if c != '/' || i == 0 {
			continue
		}
		info, err := root.Lstat(name[:i])
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, &fs.PathError{Op: "open", Path: name, Err: errNotPlain}
		}
	}
	return root.Lstat(name)
}

// Open opens a file for reading. It refuses a path with a symlink in any part, and anything
// that is not an ordinary file.
func Open(root *os.Root, name string) (*os.File, error) {
	want, err := Lstat(root, name)
	if err != nil {
		return nil, err
	}
	refused := &fs.PathError{Op: "open", Path: name, Err: errNotPlain}
	if !want.Mode().IsRegular() {
		return nil, refused
	}
	// Something else may have taken its place by now: a pipe must not block, and a symlink
	// is noticed by leading to another file.
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if got, err := f.Stat(); err != nil || !os.SameFile(got, want) {
		_ = f.Close()
		return nil, refused
	}
	return f, nil
}

// budget reads from r until the context ends or a limit is passed.
type budget struct {
	ctx                    context.Context
	r                      io.Reader
	token, document, total *int64 // bytes left
}

func (b budget) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := b.r.Read(p)
	*b.token -= int64(n)
	*b.document -= int64(n)
	*b.total -= int64(n)
	if *b.token < 0 || *b.document < 0 || *b.total < 0 {
		return 0, ErrTooMuch
	}
	return n, err
}

// links returns the files named by a document's links, as written there, each once. It reads at
// most document bytes, and takes what it read off total.
func links(ctx context.Context, root *os.Root, name string, document int64, total *int64) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := Open(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	z, err := zip.NewReader(f, info.Size())
	if err != nil {
		return nil, err
	}
	doc, err := z.Open("Document.xml")
	if err != nil {
		return nil, err
	}
	defer doc.Close()
	// A header may lie, so budget counts as well, but an honest one saves the reading.
	if info, err := doc.Stat(); err != nil || info.Size() > document {
		return nil, errors.Join(err, ErrTooMuch)
	}
	var out []string
	known := map[string]bool{}
	var left int64
	for d := xml.NewDecoder(budget{ctx, doc, &left, &document, total}); ; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// The decoder holds a whole token in memory, and one of many attributes takes far more
		// than its size. What the decoder read ahead counted for the token before.
		left = maxToken
		token, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		el, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		// Other elements use "file" for a member of the archive, such as a shape.
		for _, a := range el.Attr {
			if a.Name.Local != "file" || !strings.EqualFold(path.Ext(a.Value), ".FCStd") || known[a.Value] {
				continue
			}
			if len(out) == maxLinks || len(a.Value) > maxLink {
				return nil, fmt.Errorf("%w: a document may have %d links of %d bytes", ErrTooMuch, maxLinks, maxLink)
			}
			known[a.Value] = true
			out = append(out, a.Value)
		}
	}
}
