package convert

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"iter"
	"net"
	"os"
	"os/exec"
	"slices"
	"sync"
	"time"
)

// File is one file the converter may open.
type File struct {
	Path string // relative to the user's directory
	Data io.Reader
	Size int64
}

// Request asks for one design to be converted.
type Request struct {
	ID, Op, Main string   // Op: "preview" or "3mf"; Main is one of Files
	Files        []File   // Main and everything it links to
	Bodies       []string // object names; only for "3mf"
}

// Body is something in a design that can be printed.
type Body struct {
	Name    string `json:"name"`
	Label   string `json:"label"`
	Kind    string `json:"kind"` // "body", "link" or "solid"
	Visible bool   `json:"visible"`
}

// Reply is what the converter made of a request. It comes from code that a design may have taken
// over, so its contents are only claims.
type Reply struct {
	ID, Reason, Detail string // Reason: "" (worked), "empty", "failed", "timeout"
	Bodies             []Body
	Data               []byte // raw mesh, or a 3MF
}

var reasons = []string{"", "empty", "failed", "timeout"}

// Dialer connects to a converter that nobody has used yet.
type Dialer func(ctx context.Context) (io.ReadWriteCloser, error)

// Socket connects to a Unix socket whose listener starts a converter for each connection.
func Socket(path string) Dialer {
	return func(ctx context.Context) (io.ReadWriteCloser, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}
}

// Command runs a converter itself, for development and tests.
func Command(argv ...string) Dialer {
	return func(context.Context) (io.ReadWriteCloser, error) {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stderr = os.Stderr
		in, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return &command{Reader: out, WriteCloser: in, cmd: cmd}, nil
	}
}

type command struct {
	io.Reader
	io.WriteCloser
	cmd *exec.Cmd
}

// Close lets the converter see the end of its input and stop by itself, because killing
// "podman run" would leave its container behind.
func (c *command) Close() error {
	_ = c.WriteCloser.Close()
	kill := time.AfterFunc(10*time.Second, func() { _ = c.cmd.Process.Kill() })
	defer kill.Stop()
	return c.cmd.Wait()
}

// Client converts designs.
type Client struct{ Dial Dialer }

// Batch uses one connection. All requests must belong to one user. It calls got once for each
// request, in order, unless it returns an error.
func (c *Client) Batch(ctx context.Context, reqs iter.Seq[Request], got func(Reply)) error {
	conn, err := c.Dial(ctx)
	if err != nil {
		return fmt.Errorf("connecting to the converter: %w", err)
	}
	var once sync.Once
	hangUp := func() { once.Do(func() { _ = conn.Close() }) }
	defer hangUp()
	defer context.AfterFunc(ctx, hangUp)()

	r, w := bufio.NewReader(conn), bufio.NewWriter(conn)
	for req := range reqs {
		h, size := req.header()
		if size > maxBody {
			got(Reply{ID: req.ID, Reason: "failed", Detail: "the design and the files it links to are over 500 MB"})
			continue
		}
		reply, err := exchange(r, w, h, req.Files)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return fmt.Errorf("converting %q: %w", req.ID, err)
		}
		got(reply)
	}
	// Every reply is in, so it doesn't matter if the converter has already gone.
	_ = writeFrame(w, requestHeader{Op: "end"})
	_ = w.Flush()
	return nil
}

func (req Request) header() (requestHeader, int64) {
	h := requestHeader{ID: req.ID, Op: req.Op, Main: req.Main, Bodies: req.Bodies}
	var size int64
	for _, f := range req.Files {
		h.Files = append(h.Files, fileHeader{Path: f.Path, Size: f.Size})
		size += f.Size
	}
	return h, size
}

// exchange waits for the reply before anything else is sent: the converter takes any input during
// a job, or the end of it, as a sign that nobody wants the result.
func exchange(r io.Reader, w *bufio.Writer, h requestHeader, files []File) (Reply, error) {
	if err := writeFrame(w, h, files...); err != nil {
		return Reply{}, err
	}
	if err := w.Flush(); err != nil {
		return Reply{}, err
	}
	reply, data, err := readFrame[replyHeader](r)
	if err != nil {
		return Reply{}, err
	}
	if reply.ID != h.ID {
		return Reply{}, fmt.Errorf("the reply is for another request, %q", reply.ID)
	}
	if !slices.Contains(reasons, reply.Reason) {
		return Reply{}, fmt.Errorf("unknown reason %q", reply.Reason)
	}
	return Reply{ID: reply.ID, Reason: reply.Reason, Detail: reply.Detail, Bodies: reply.Bodies, Data: data}, nil
}
