// Package fcstd reads FreeCAD files without FreeCAD.
package fcstd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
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
	maxLinks    = 1000      // files that one document links to; also files and missing links in a closure
)

// ErrTooMuch means that a file, or the files it links to, exceed a limit. No honest design comes
// near one, so nothing is returned rather than a part.
var ErrTooMuch = errors.New("the design or its links are too large")

// Closure returns main and every file it links to, directly or not, as paths in root. missing
// lists the links that lead to nothing in root, or through a symlink.
func Closure(ctx context.Context, root *os.Root, main string) (files []string, missing []string, err error) {
	files, missing, _, err = closureWithin(ctx, root, main, maxDocument, maxClosure)
	return files, missing, err
}

// ClosureUnread is Closure that also gives those files whose own links can't be read, so that more may
// be missing from both lists.
func ClosureUnread(ctx context.Context, root *os.Root, main string) (files, missing, unread []string, err error) {
	return closureWithin(ctx, root, main, maxDocument, maxClosure)
}

func closureWithin(ctx context.Context, root *os.Root, main string, document, total int64) (files, missing, unread []string, err error) {
	main = path.Clean(main)
	files = []string{main}
	known := map[string]bool{main: true}
	for i := 0; i < len(files); i++ {
		found, err := links(ctx, root, files[i], document, &total)
		// A linked file that can't be read is still sent: FreeCAD decides what that means.
		if err != nil && (i == 0 || errors.Is(err, ErrTooMuch) || ctx.Err() != nil) {
			return nil, nil, nil, fmt.Errorf("reading the links of %q: %w", main, err)
		}
		if err != nil {
			unread = append(unread, files[i])
		}
		for _, l := range found {
			if err := ctx.Err(); err != nil {
				return nil, nil, nil, err
			}
			if !path.IsAbs(l) {
				l = path.Join(path.Dir(files[i]), l)
			}
			if known[l] {
				continue
			}
			if len(known) == maxLinks {
				return nil, nil, nil, fmt.Errorf("%w: %q has over %d linked files", ErrTooMuch, main, maxLinks)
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
	return files, missing, unread, nil
}
