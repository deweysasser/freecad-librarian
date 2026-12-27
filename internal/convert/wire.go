// Package convert sends designs to the converter: FreeCAD in a container that nothing here trusts.
package convert

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A frame is a uint32 length, a JSON header, a uint64 length and a body. Lengths are big-endian.
const (
	maxHeader  = 1 << 20
	maxBody    = 500 << 20
	maxPreview = 100 << 20 // a preview's mesh
)

type fileHeader struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// requestHeader precedes the contents of Files, in order. Op "end" ends a batch.
type requestHeader struct {
	ID     string       `json:"id,omitempty"`
	Op     string       `json:"op"`
	Main   string       `json:"main,omitempty"`
	Files  []fileHeader `json:"files,omitempty"`
	Bodies []any        `json:"bodies,omitempty"` // a name, or a chosenHeader

}

// chosenHeader is a body with another label. A converter that doesn't know of these fails, and does
// not make a 3MF with the label that must not be in it.
type chosenHeader struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

type replyHeader struct {
	ID     string `json:"id"`
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
	Bodies []Body `json:"bodies,omitempty"`
}

func encodeHeader(header any) ([]byte, error) {
	h, err := json.Marshal(header)
	if err == nil && len(h) > maxHeader {
		err = fmt.Errorf("header of %d bytes is too large", len(h))
	}
	return h, err
}

// writeFrame sends an encoded header and then files, as one body.
func writeFrame(w io.Writer, h []byte, files ...File) error {
	var size int64
	for _, f := range files {
		size += f.Size
	}
	b := binary.BigEndian.AppendUint32(nil, uint32(len(h)))
	b = append(b, h...)
	b = binary.BigEndian.AppendUint64(b, uint64(size))
	if _, err := w.Write(b); err != nil {
		return err
	}
	for _, f := range files {
		if _, err := io.CopyN(w, f.Data, f.Size); err != nil {
			return fmt.Errorf("sending a file: %w", err) // its path does not belong in a log
		}
	}
	return nil
}

// readFrame believes neither length: memory grows only as data arrives, and to limit at most.
func readFrame[H any](r io.Reader, limit uint64) (header H, body []byte, err error) {
	var n uint32
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return header, nil, fmt.Errorf("reading header length: %w", err)
	}
	if n > maxHeader {
		return header, nil, fmt.Errorf("header of %d bytes is too large", n)
	}
	h, err := readN(r, int64(n))
	if err != nil {
		return header, nil, fmt.Errorf("reading header: %w", err)
	}
	if err := json.Unmarshal(h, &header); err != nil {
		return header, nil, fmt.Errorf("header is not valid: %w", err)
	}
	var size uint64
	if err := binary.Read(r, binary.BigEndian, &size); err != nil {
		return header, nil, fmt.Errorf("reading body length: %w", err)
	}
	if size > limit {
		return header, nil, fmt.Errorf("body of %d bytes is too large", size)
	}
	body, err = readN(r, int64(size))
	if err != nil {
		return header, nil, fmt.Errorf("reading body: %w", err)
	}
	return header, body, nil
}

func readN(r io.Reader, n int64) ([]byte, error) {
	var b bytes.Buffer
	if _, err := io.CopyN(&b, r, n); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// printable makes text that a converter chose fit for a log: at most 200 bytes, and no control characters.
func printable(s string) string {
	var b strings.Builder
	for _, c := range s {
		if !unicode.IsPrint(c) {
			continue
		}
		if b.Len()+utf8.RuneLen(c) > 200 {
			break
		}
		b.WriteRune(c)
	}
	return b.String()
}
