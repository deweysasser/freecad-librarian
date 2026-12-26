// Package fcstd reads FreeCAD files without FreeCAD.
package fcstd

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
)

// maxDocument limits what one Document.xml may expand to.
const maxDocument = 200 << 20

// Closure returns main and every file it links to, directly or not, as paths in root. missing
// lists the links that lead to nothing in root, or through a symlink.
func Closure(root *os.Root, main string) (files []string, missing []string, err error) {
	main = path.Clean(main)
	files = []string{main}
	for i := 0; i < len(files); i++ {
		found, err := links(root, files[i])
		if err != nil && i == 0 {
			return nil, nil, fmt.Errorf("reading the links of %q: %w", main, err)
		}
		// A linked file that can't be read is still sent: FreeCAD decides what that means.
		for _, l := range found {
			if !path.IsAbs(l) {
				l = path.Join(path.Dir(files[i]), l)
			}
			if slices.Contains(files, l) || slices.Contains(missing, l) {
				continue
			}
			f, err := open(root, l)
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

// open refuses a path with a symlink in any part, and anything that is not an ordinary file.
func open(root *os.Root, name string) (*os.File, error) {
	for i, c := range name + "/" {
		if c != '/' || i == 0 {
			continue
		}
		info, err := root.Lstat(name[:i])
		if err != nil {
			return nil, err
		}
		if info.Mode()&fs.ModeSymlink != 0 || i == len(name) && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%q is not an ordinary file", name)
		}
	}
	return root.Open(name)
}

// links returns the files named by a document's links, as written there.
func links(root *os.Root, name string) ([]string, error) {
	f, err := open(root, name)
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
	var out []string
	for d := xml.NewDecoder(io.LimitReader(doc, maxDocument)); ; {
		token, err := d.RawToken()
		if d.InputOffset() >= maxDocument {
			return nil, errors.New("Document.xml is too large")
		}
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
			if a.Name.Local == "file" && strings.EqualFold(path.Ext(a.Value), ".FCStd") {
				out = append(out, a.Value)
			}
		}
	}
}
