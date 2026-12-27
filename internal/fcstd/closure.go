// Package fcstd reads FreeCAD files without FreeCAD.
package fcstd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
)

const (
	// MaxFile is the largest file that is read, and MaxDepth how many folders deep one may be.
	MaxFile  = 200 << 20
	MaxDepth = 100
)

const (
	// What a zip file may list its members with, in bytes. The largest of 344 real files has
	// 57,802 for 874 members. Each member takes some ten times its bytes in memory.
	maxDirectory = 1 << 20

	maxDocument = 200 << 20 // what one Document.xml may expand to
	maxClosure  = 400 << 20 // what all those of one closure may
	maxToken    = 1 << 20   // one tag or text in it; the largest in 344 real files has 2,248 bytes
	maxLinkText = 64 << 10  // the links of one document together; the most in 344 real files is 64 bytes

	// MaxLinks is how many files one document links to; also files and missing links in a closure.
	MaxLinks = 1000
)

// What stands in a list of links for those that are not in it.
const (
	Unread  = "links that can't be read"
	TooMuch = "too many links"
	Unknown = "links that nobody has looked for" // since the index has them
)

// IsPath tells a link from Unread, TooMuch and Unknown.
func IsPath(link string) bool { return strings.EqualFold(path.Ext(link), ".FCStd") }

// ErrTooMuch means that a file, or the files it links to, exceed a limit. No honest design comes
// near one, so nothing is returned rather than a part.
var ErrTooMuch = errors.New("the design or its links are too large")

// resolve makes a path in the library of a link in the file at name. One that leads out of it stays so.
func resolve(name, link string) string {
	if path.IsAbs(link) {
		return link
	}
	return path.Join(path.Dir(name), link)
}

// Links returns what the open file f, which is at name in the library, links to directly: paths there, or
// Unread or TooMuch. An error is ctx's, or one of reading, and says nothing of the content.
func Links(ctx context.Context, f *os.File, name string) ([]string, error) {
	total := int64(maxDocument)
	found, err := linksIn(ctx, f, maxDocument, &total)
	var reading *fs.PathError
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, ErrTooMuch):
		return []string{TooMuch}, nil
	case errors.As(err, &reading) && !errors.Is(err, fs.ErrNotExist): // that is a missing Document.xml
		return nil, err
	case err != nil:
		return []string{Unread}, nil
	}
	out := []string{}
	for _, l := range found {
		if l = resolve(name, l); l != name && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out, nil
}

// Closure returns main and every file it links to, directly or not, as paths in root. missing
// lists the links that lead to nothing in root, or through a symlink.
func Closure(ctx context.Context, root *os.Root, main string) (files []string, missing []string, err error) {
	return closureWithin(ctx, root, main, maxDocument, maxClosure)
}

func closureWithin(ctx context.Context, root *os.Root, main string, document, total int64) (files, missing []string, err error) {
	main = path.Clean(main)
	files = []string{main}
	known := map[string]bool{main: true}
	for i := 0; i < len(files); i++ {
		found, err := links(ctx, root, files[i], document, &total)
		// A linked file that can't be read is still sent: FreeCAD decides what that means.
		if err != nil && (i == 0 || errors.Is(err, ErrTooMuch) || ctx.Err() != nil) {
			return nil, nil, fmt.Errorf("reading the links of %q: %w", main, err)
		}
		for _, l := range found {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			l = resolve(files[i], l)
			if known[l] {
				continue
			}
			if len(known) == MaxLinks {
				return nil, nil, fmt.Errorf("%w: %q has over %d linked files", ErrTooMuch, main, MaxLinks)
			}
			known[l] = true
			f, err := Open(root, l)
			if err != nil {
				missing = append(missing, l)
				continue
			}
			_ = f.Close()
			files = append(files, l)
		}
	}
	return files, missing, nil
}
