// Package convert sends designs to the converter: FreeCAD in a container that nothing here trusts.
package convert

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
)

// A frame is a uint32 length, a JSON header, a uint64 length and a body. Lengths are big-endian.
const (
	maxHeader = 1 << 20
	maxBody   = 500 << 20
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
	Bodies []string     `json:"bodies,omitempty"`
}

type replyHeader struct {
	ID     string `json:"id"`
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
	Bodies []Body `json:"bodies,omitempty"`
}

// writeFrame sends header and then files, as one body.
func writeFrame(w io.Writer, header any, files ...File) error {
	h, err := json.Marshal(header)
	if err != nil {
		return err
	}
	if len(h) > maxHeader {
		return fmt.Errorf("header of %d bytes is too large", len(h))
	}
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
			return fmt.Errorf("sending %q: %w", f.Path, err)
		}
	}
	return nil
}

// readFrame believes neither length: memory grows only as data arrives.
func readFrame[H any](r io.Reader) (header H, body []byte, err error) {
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
	if size > maxBody {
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
