package convert

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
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
	Bodies       []Chosen // only for "3mf"
}

// Chosen is a body that goes into a 3MF.
type Chosen struct {
	Name  string // as in Body
	Label string // what the 3MF calls it instead of its own label, or ""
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

// Command runs a converter itself, for development and tests. A "podman run" must have the options
// --log-driver=none -a stdin -a stdout: otherwise podman copies every reply to the journal, which
// is hundreds of megabytes for a library, and what a design prints as well.
func Command(argv ...string) Dialer {
	return func(context.Context) (io.ReadWriteCloser, error) {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Stderr = os.Stderr
		cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { // the server's own secrets
			return strings.HasPrefix(v, "LIBRARIAN_KEY=") || strings.HasPrefix(v, "OIDC_CLIENT_SECRET=")
		})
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

// MaxBatch is how many requests one batch may hold.
const MaxBatch = 20

// exchangeLimit is what converter/worker.py gives a job, 2 minutes or 5 for a 3MF, and time to move the files.
// The converter's own limit does not count here: a design may have taken it over. The unit in deploy/ must
// give a container MaxBatch times the longest.
func exchangeLimit(op string) time.Duration {
	if op == "3mf" {
		return 6 * time.Minute
	}
	return 3 * time.Minute
}

// endLimit is how long a converter may take to hear that a batch has ended.
const endLimit = 10 * time.Second

// Client converts designs.
type Client struct {
	Dial  Dialer
	limit time.Duration // for tests; 0 means exchangeLimit
}

// Batch uses one connection for at most MaxBatch requests, which must all belong to one user. It
// calls got once for each request, in order, and hangs up on a converter that is silent for too long.
//
// The caller must run at most two batches at once: the socket accepts a few more connections, but
// the converters' memory is planned for two. After an error the requests without a reply have not
// been judged, and the caller decides whether to send them again.
func (c *Client) Batch(ctx context.Context, reqs iter.Seq[Request], got func(Reply)) error {
	conn, err := c.Dial(ctx)
	if err != nil {
		return fmt.Errorf("connecting to the converter: %w", err)
	}
	var once sync.Once
	hangUp := func() { once.Do(func() { _ = conn.Close() }) }
	defer hangUp()

	r, w := bufio.NewReader(conn), bufio.NewWriter(conn)
	n := 0
	for req := range reqs {
		if n++; n > MaxBatch {
			return fmt.Errorf("a batch of more than %d requests", MaxBatch)
		}
		header, size := req.header()
		h, err := encodeHeader(header)
		if err == nil && size > maxBody {
			err = errors.New("the design and the files it links to are over 500 MB")
		}
		if err != nil {
			got(Reply{ID: req.ID, Reason: "failed", Detail: err.Error()})
			continue
		}
		limit := cmp.Or(c.limit, exchangeLimit(req.Op))
		timer, cancel := context.WithTimeout(ctx, limit)
		stop := context.AfterFunc(timer, hangUp)
		reply, err := exchange(r, w, h, req)
		stop()
		late := timer.Err() != nil
		cancel()
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil && late:
			return fmt.Errorf("converting %q: no reply within %v", req.ID, limit)
		case err != nil:
			return fmt.Errorf("converting %q: %w", req.ID, err)
		}
		got(reply)
	}
	// Every reply is in, so it doesn't matter if the converter has already gone, or takes no more.
	timer, cancel := context.WithTimeout(ctx, min(cmp.Or(c.limit, endLimit), endLimit))
	defer cancel()
	defer context.AfterFunc(timer, hangUp)()
	if h, err := encodeHeader(requestHeader{Op: "end"}); err == nil {
		_ = writeFrame(w, h)
		_ = w.Flush()
	}
	return nil
}

func (req Request) header() (requestHeader, int64) {
	h := requestHeader{ID: req.ID, Op: req.Op, Main: req.Main}
	for _, b := range req.Bodies {
		if b.Label == "" {
			h.Bodies = append(h.Bodies, b.Name)
		} else {
			h.Bodies = append(h.Bodies, chosenHeader(b))
		}
	}
	var size int64
	for _, f := range req.Files {
		h.Files = append(h.Files, fileHeader{Path: f.Path, Size: f.Size})
		size += f.Size
	}
	return h, size
}

// wholeFile makes up what a file lacks, so that a file cut short while it is sent leaves the
// stream in step. Its result is thrown away.
type wholeFile struct {
	r       io.Reader
	problem string // why it is cut short, or ""
}

func (f *wholeFile) Read(p []byte) (int, error) {
	if f.problem == "" {
		n, err := f.r.Read(p)
		if n > 0 || err == nil {
			return n, nil
		}
		f.problem = "changed while it was read"
		if !errors.Is(err, io.EOF) {
			var at *fs.PathError
			if errors.As(err, &at) {
				err = at.Err // the path may be the server's own
			}
			f.problem = "could not be read: " + err.Error()
		}
	}
	clear(p)
	return len(p), nil
}

// exchange waits for the reply before anything else is sent: the converter takes any input during
// a job, or the end of it, as a sign that nobody wants the result.
func exchange(r io.Reader, w *bufio.Writer, h []byte, req Request) (Reply, error) {
	files, sources := slices.Clone(req.Files), make([]*wholeFile, len(req.Files))
	for i, f := range files {
		sources[i] = &wholeFile{r: f.Data}
		files[i].Data = sources[i]
	}
	if err := writeFrame(w, h, files...); err != nil {
		return Reply{}, err
	}
	if err := w.Flush(); err != nil {
		return Reply{}, err
	}
	limit := uint64(maxPreview)
	if req.Op == "3mf" {
		limit = maxBody
	}
	reply, data, err := readFrame[replyHeader](r, limit)
	if err != nil {
		return Reply{}, err
	}
	// These errors go to a log, so they leave out what the converter wrote.
	if reply.ID != req.ID {
		return Reply{}, errors.New("the reply is for another request")
	}
	if !slices.Contains(reasons, reply.Reason) {
		return Reply{}, errors.New("the reply has an unknown reason")
	}
	for i, f := range sources {
		if f.problem != "" {
			return Reply{ID: req.ID, Reason: "failed", Detail: fmt.Sprintf("%q %s", req.Files[i].Path, f.problem)}, nil
		}
	}
	return Reply{ID: reply.ID, Reason: reply.Reason, Detail: printable(reply.Detail), Bodies: reply.Bodies, Data: data}, nil
}
