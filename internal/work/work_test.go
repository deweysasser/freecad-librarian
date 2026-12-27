package work

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"io/fs"
	"math"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/convert"
	"github.com/deweysasser/freecad-librarian/internal/fcstd"
	"github.com/deweysasser/freecad-librarian/internal/library"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

// request is what the fake converter got.
type request struct {
	ID, Op, Main string
	Bodies       []any // names, or a name with a label
	Files        []struct {
		Path string
		Size int64
	}
	content map[string]string // by path
}

func (r request) paths() (paths []string) {
	for _, f := range r.Files {
		paths = append(paths, f.Path)
	}
	return paths
}

var body = []convert.Chosen{{Name: "Body"}}

type answer struct {
	Reason string         `json:"reason,omitempty"`
	Detail string         `json:"detail,omitempty"`
	Bodies []convert.Body `json:"bodies,omitempty"`
	data   []byte
	drop   bool // hang up instead
}

// converter stands in for the container.
type converter struct {
	answer func(request) answer // nil makes a triangle of everything

	mu        sync.Mutex
	batches   [][]request
	open, max int
	down      error // refuses connections
}

func (c *converter) dial(context.Context) (io.ReadWriteCloser, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.down != nil {
		return nil, c.down
	}
	client, server := net.Pipe()
	n := len(c.batches)
	c.batches = append(c.batches, nil)
	c.open++
	c.max = max(c.max, c.open)
	go func() {
		defer server.Close()
		c.serve(n, server)
	}()
	return connection{client, c}, nil
}

type connection struct {
	net.Conn
	c *converter
}

func (c connection) Close() error {
	c.c.mu.Lock()
	defer c.c.mu.Unlock()
	c.c.open--
	return c.Conn.Close()
}

func (c *converter) serve(n int, conn io.ReadWriter) {
	r := bufio.NewReader(conn)
	for {
		var size uint32
		if binary.Read(r, binary.BigEndian, &size) != nil {
			return
		}
		h := make([]byte, size)
		_, _ = io.ReadFull(r, h)
		var req request
		_ = json.Unmarshal(h, &req)
		var length uint64
		if binary.Read(r, binary.BigEndian, &length) != nil || req.Op == "end" {
			return
		}
		req.content = map[string]string{}
		for _, f := range req.Files {
			b := make([]byte, f.Size)
			if _, err := io.ReadFull(r, b); err != nil {
				return
			}
			req.content[f.Path] = string(b)
		}
		c.mu.Lock()
		c.batches[n] = append(c.batches[n], req)
		c.mu.Unlock()
		a := answer{data: triangle()}
		if c.answer != nil {
			a = c.answer(req)
		}
		if a.drop {
			return
		}
		h, _ = json.Marshal(struct {
			ID string `json:"id"`
			answer
		}{req.ID, a})
		b := binary.BigEndian.AppendUint32(nil, uint32(len(h)))
		b = append(b, h...)
		b = binary.BigEndian.AppendUint64(b, uint64(len(a.data)))
		if _, err := conn.Write(append(b, a.data...)); err != nil {
			return
		}
	}
}

// got lists the main files of all requests, in order.
func (c *converter) got() (mains []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, b := range c.batches {
		for _, r := range b {
			mains = append(mains, r.Main)
		}
	}
	return mains
}

func (c *converter) requests() [][]request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.batches)
}

// triangle is the smallest mesh.
func triangle() []byte {
	b := binary.LittleEndian.AppendUint32(nil, 3)
	b = binary.LittleEndian.AppendUint32(b, 1)
	for _, v := range []float32{10, 10, 0, 10} {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(v))
	}
	for i := range uint32(3) {
		b = binary.LittleEndian.AppendUint32(b, i)
	}
	for _, v := range []uint16{0, 0, 0, 65535, 0, 0, 0, 65535, 0} {
		b = binary.LittleEndian.AppendUint16(b, v)
	}
	return b
}

// threeMF is a 3MF with some text for its model, and other members if there are any.
func threeMF(text string, others ...string) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range append([]string{"[Content_Types].xml", "3D/3dmodel.model"}, others...) {
		w, _ := z.Create(name)
		_, _ = io.WriteString(w, text)
	}
	_ = z.Close()
	return b.Bytes()
}

type fixture struct {
	*Queue
	t        *testing.T
	c        *converter
	root     string
	ann, bob store.Account
	clock    time.Time // the time of the last file written
}

func newFixture(t *testing.T) *fixture {
	st, err := store.Open(filepath.Join(t.TempDir(), "x.db"))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, st.Close()) })
	f := &fixture{t: t, c: &converter{}, root: t.TempDir(), clock: time.Unix(1_700_000_000, 0)}
	lib := library.New(f.root, st, zerolog.Nop())
	f.Queue = New(&convert.Client{Dial: f.c.dial}, lib, st, filepath.Join(t.TempDir(), "cache"))
	f.log = zerolog.New(zerolog.NewTestWriter(t))
	f.workers = 1 // so that the order is certain
	f.shortest, f.longest = 10*time.Millisecond, 20*time.Millisecond
	f.ann, f.bob = f.account("ann"), f.account("bob")
	return f
}

func (f *fixture) account(name string) store.Account {
	a, err := f.st.CreateAccount(f.t.Context(), store.Account{Issuer: "i", Subject: name, Name: name, Dir: name})
	require.NoError(f.t, err)
	require.NoError(f.t, os.Mkdir(filepath.Join(f.root, name), 0o755))
	return a
}

// saved is a design with some content and links.
func saved(content string, links ...string) string {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, _ := z.Create("Document.xml")
	fmt.Fprintf(w, "<Document><!--%s-->", content)
	for _, l := range links {
		fmt.Fprintf(w, "<XLink file=%q/>", l)
	}
	fmt.Fprint(w, "</Document>")
	_ = z.Close()
	return b.String()
}

// write saves a file later than all before it.
func (f *fixture) write(a store.Account, name, content string) {
	f.t.Helper()
	p := filepath.Join(f.root, a.Dir, name)
	require.NoError(f.t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(f.t, os.WriteFile(p, []byte(content), 0o644))
	f.clock = f.clock.Add(time.Second)
	require.NoError(f.t, os.Chtimes(p, f.clock, f.clock))
}

func (f *fixture) remove(a store.Account, name string) {
	require.NoError(f.t, os.Remove(filepath.Join(f.root, a.Dir, name)))
}

func hashOf(content string) string {
	h := sha256.Sum256([]byte(content))
	return hex.EncodeToString(h[:])
}

// index does what the library does once files are still.
func (f *fixture) index(a store.Account) {
	f.t.Helper()
	var entries []store.Entry
	dir := filepath.Join(f.root, a.Dir)
	require.NoError(f.t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		require.NoError(f.t, err)
		info, err := d.Info()
		require.NoError(f.t, err)
		name, _ := filepath.Rel(dir, p)
		file, err := os.Open(p)
		require.NoError(f.t, err)
		defer file.Close()
		links, err := fcstd.Links(f.t.Context(), file, name)
		require.NoError(f.t, err)
		entries = append(entries, store.Entry{Path: name, Size: info.Size(), ModTime: info.ModTime(), SHA256: hashOf(string(b)), Kind: store.KindDesign, Links: links})
		return nil
	}))
	_, err := f.st.Replace(f.t.Context(), a.ID, entries)
	require.NoError(f.t, err)
	f.replan(a)
}

func (f *fixture) replan(a store.Account) {
	f.t.Helper()
	require.NoError(f.t, f.plan(f.t.Context(), a.ID))
}

// restart forgets everything but the index and the cache.
func (f *fixture) restart() {
	q := New(f.client, f.lib, f.st, f.dir)
	q.workers, q.log, q.shortest, q.longest = f.workers, f.log, f.shortest, f.longest
	f.Queue = q
}

// start runs the queue until the test ends, or the function it returns is called.
func (f *fixture) start() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx) }()
	stop = sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			assert.NoError(f.t, err)
		case <-time.After(10 * time.Second):
			f.t.Error("Run does not end")
		}
	})
	f.t.Cleanup(stop)
	return stop
}

func (f *fixture) file(a store.Account, name string) store.File {
	f.t.Helper()
	files, err := f.st.Versions(f.t.Context())
	require.NoError(f.t, err)
	for _, v := range files {
		if v.Account == a.ID && v.Path == name {
			return v
		}
	}
	f.t.Fatalf("no file %q", name)
	return store.File{}
}

func (f *fixture) state(a store.Account, name string) State { return f.State(f.file(a, name)) }

func (f *fixture) eventually(what string, is func() bool) {
	f.t.Helper()
	require.Eventually(f.t, is, time.Minute, 2*time.Millisecond, what)
}

func (f *fixture) becomes(a store.Account, name, status string) State {
	f.t.Helper()
	f.eventually(name+" "+status, func() bool { return f.state(a, name).Status == status })
	return f.state(a, name)
}

// idle waits until nothing is left to do.
func (f *fixture) idle() {
	f.t.Helper()
	f.eventually("idle", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.exports) > 0 {
			return false
		}
		for _, designs := range f.designs {
			for _, d := range designs {
				if d.item == nil || d.item.status == Running || d.item.status == Waiting && !d.item.held {
					return false
				}
			}
		}
		return true
	})
}

// sortedTail sorts all lines but the first two.
func sortedTail(s string) string {
	lines := strings.Split(s, "\n")
	slices.Sort(lines[min(2, len(lines)):])
	return strings.Join(lines, "\n")
}

func read(t *testing.T, r io.ReadCloser, err error) []byte {
	t.Helper()
	require.NoError(t, err)
	defer r.Close()
	b, err := io.ReadAll(r)
	require.NoError(t, err)
	return b
}

func TestConverts(t *testing.T) {
	f := newFixture(t)
	bodies := []convert.Body{{Name: "Body", Label: "Lid ü", Kind: "body", Visible: true}}
	f.c.answer = func(request) answer { return answer{Bodies: bodies, data: triangle()} }
	f.write(f.ann, "Box/Jar v1.FCStd", saved("1"))
	f.index(f.ann)
	file := f.file(f.ann, "Box/Jar v1.FCStd")
	assert.Equal(t, State{Status: Waiting}, f.State(file))
	_, err := f.Mesh(file)
	assert.ErrorIs(t, err, ErrNotReady)

	f.start()
	assert.Equal(t, State{Status: Ready, Bodies: bodies}, f.becomes(f.ann, "Box/Jar v1.FCStd", Ready))
	m, err := f.Mesh(file)
	z, err2 := gzip.NewReader(bytes.NewReader(read(t, m, err)))
	require.NoError(t, err2)
	assert.Equal(t, triangle(), read(t, z, nil))
	p, err := f.Thumbnail(file)
	img, err2 := png.Decode(bytes.NewReader(read(t, p, err)))
	require.NoError(t, err2)
	assert.Equal(t, 400, img.Bounds().Dx())

	req := f.c.requests()[0][0]
	assert.Equal(t, "preview", req.Op)
	assert.Equal(t, saved("1"), req.content["Box/Jar v1.FCStd"])

	// Someone else's file ID, or an account that is not the file's, gives nothing.
	file.Account = f.bob.ID
	assert.Equal(t, State{Status: Waiting}, f.State(file))
	_, err = f.Thumbnail(file)
	assert.ErrorIs(t, err, ErrNotReady)
}

func TestBatches(t *testing.T) {
	f := newFixture(t)
	f.c.answer = func(request) answer { return answer{Reason: "empty"} } // nothing to draw
	f.workers = 2
	for i := range 22 {
		f.write(f.ann, fmt.Sprintf("Jar%c%d.FCStd", 'a'+i%26, i), saved(fmt.Sprint(i)))
		f.write(f.bob, fmt.Sprintf("Hook%c%d.FCStd", 'a'+i%26, i), saved(fmt.Sprint(i)))
	}
	f.index(f.ann)
	f.index(f.bob)
	f.start()
	f.idle()
	assert.Len(t, f.c.got(), 44, "the same bytes under two accounts are converted twice")
	for _, b := range f.c.requests() {
		assert.LessOrEqual(t, len(b), convert.MaxBatch)
		for _, r := range b {
			assert.Equal(t, b[0].Main[:3], r.Main[:3], "one batch, one account")
		}
	}
	assert.LessOrEqual(t, f.c.max, 2)
}

func TestSameContentIsConvertedOnce(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.write(f.ann, "copy/Jug.FCStd", saved("1"))
	f.index(f.ann)
	f.start()
	f.idle()
	assert.Len(t, f.c.got(), 1)
	assert.Equal(t, Ready, f.state(f.ann, "Jar.FCStd").Status)
	assert.Equal(t, Ready, f.state(f.ann, "copy/Jug.FCStd").Status)
}

func TestCacheKey(t *testing.T) {
	d := func(missing []string, parts ...string) design {
		out := design{missing: missing}
		for _, p := range parts {
			name, sum, _ := strings.Cut(p, "=")
			out.parts = append(out.parts, part{path: name, sha256: sum})
		}
		return out
	}
	base := d(nil, "a/Jar.FCStd=1", "a/Lid.FCStd=2", "b/Cap.FCStd=3")
	key := cacheKey("ann", "preview", base)
	assert.Equal(t, key, cacheKey("ann", "preview", d(nil, "c/Jug.FCStd=1", "c/Lid.FCStd=2", "b/Cap.FCStd=3")), "moved, but the same to FreeCAD")
	for what, other := range map[string]string{
		"account":      cacheKey("bob", "preview", base),
		"operation":    cacheKey("ann", "3mf", base),
		"main":         cacheKey("ann", "preview", d(nil, "a/Jar.FCStd=9", "a/Lid.FCStd=2", "b/Cap.FCStd=3")),
		"last link":    cacheKey("ann", "preview", d(nil, "a/Jar.FCStd=1", "a/Lid.FCStd=2", "b/Cap.FCStd=9")),
		"links differ": cacheKey("ann", "preview", d(nil, "a/Jar.FCStd=1", "a/Lid.FCStd=3", "b/Cap.FCStd=2")),
		"missing":      cacheKey("ann", "preview", d([]string{"b/Cap.FCStd"}, "a/Jar.FCStd=1", "a/Lid.FCStd=2")),
		"not missing":  cacheKey("ann", "preview", d(nil, "a/Jar.FCStd=1", "a/Lid.FCStd=2")),
	} {
		assert.NotEqual(t, key, other, what)
	}
}

func TestLinkedFileChanges(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Lid.FCStd", saved("lid"))
	f.write(f.ann, "Hook.FCStd", saved("hook"))
	f.write(f.ann, "Mid.FCStd", saved("mid", "Lid.FCStd"))
	f.write(f.ann, "Jar.FCStd", saved("jar", "Mid.FCStd"))
	f.index(f.ann)
	f.start()
	f.idle()
	require.Equal(t, []string{"Jar.FCStd", "Mid.FCStd", "Hook.FCStd", "Lid.FCStd"}, f.c.got())
	assert.Equal(t, []string{"Jar.FCStd", "Lid.FCStd", "Mid.FCStd"}, f.c.requests()[0][0].paths())

	f.write(f.ann, "Lid.FCStd", saved("lid, saved again"))
	f.index(f.ann)
	f.idle()
	assert.ElementsMatch(t, []string{"Jar.FCStd", "Mid.FCStd", "Lid.FCStd"}, f.c.got()[4:])
}

func TestMissingLinkTurnsUp(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Jar.FCStd", saved("jar", "parts/Lid.FCStd", "/home/zoe/Secret.FCStd"))
	f.index(f.ann)
	f.c.answer = func(r request) answer {
		if len(r.Files) == 1 && r.Main == "Jar.FCStd" {
			return answer{Reason: "failed", Detail: "a link is broken"}
		}
		return answer{data: triangle()}
	}
	f.start()
	s := f.becomes(f.ann, "Jar.FCStd", Failed)
	assert.Equal(t, unopened+" "+linksGone, s.Reason)
	assert.Equal(t, "a link is broken\nMissing:\n/home/zoe/Secret.FCStd\nparts/Lid.FCStd", sortedTail(s.Detail))

	f.write(f.ann, "parts/Lid.FCStd", saved("lid"))
	f.index(f.ann)
	s = f.becomes(f.ann, "Jar.FCStd", Ready)
	assert.Equal(t, linksGone, s.Reason)
	assert.Equal(t, "Missing:\n/home/zoe/Secret.FCStd", s.Detail)
}

// What the index does not list is not part of the library, and nothing would tell of its changes.
func TestLinkToUnlistedFile(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Jar.FCStd", saved("jar", "Lid.FCStd"))
	f.index(f.ann)
	f.write(f.ann, "Lid.FCStd", saved("lid"))
	f.restart()
	f.start()
	f.replan(f.ann)
	f.idle()
	assert.Equal(t, []string{"Jar.FCStd"}, f.c.requests()[0][0].paths())
}

func TestFailureStaysUntilAsked(t *testing.T) {
	f := newFixture(t)
	f.c.answer = func(r request) answer {
		return answer{Reason: "failed", Detail: "OSError: cannot read '/tmp/job-3/in/Private folder/Jar.FCStd'"}
	}
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	stop := f.start()
	s := f.becomes(f.ann, "Jar.FCStd", Failed)
	assert.Equal(t, unopened, s.Reason, "nothing that the design or the converter says")
	assert.Equal(t, "OSError: cannot read '/tmp/job-3/in/Private folder/Jar.FCStd'", s.Detail)
	f.replan(f.ann)
	f.idle()
	stop()

	// Not after a restart either.
	f.restart()
	f.replan(f.ann)
	assert.Equal(t, Failed, f.state(f.ann, "Jar.FCStd").Status)
	stop = f.start()
	f.idle()
	assert.Len(t, f.c.got(), 1)
	stop()

	// After the operator's command it is tried once more.
	n, err := ForgetFailures(f.dir)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	f.restart()
	f.start()
	f.becomes(f.ann, "Jar.FCStd", Failed)
	f.idle()
	assert.Len(t, f.c.got(), 2)

	f.c.answer = nil
	f.Retry(f.file(f.ann, "Jar.FCStd"))
	f.becomes(f.ann, "Jar.FCStd", Ready)
	f.Retry(f.file(f.ann, "Jar.FCStd"))
	f.idle()
	assert.Len(t, f.c.got(), 3, "only a failure is tried again")
}

func TestReasons(t *testing.T) {
	for name, c := range map[string]struct {
		answer answer
		want   State
	}{
		"timeout":  {answer{Reason: "timeout", Detail: "FreeCAD took more than 120 seconds"}, State{Status: Failed, Reason: tooSlow, Detail: "FreeCAD took more than 120 seconds"}},
		"silent":   {answer{Reason: "failed"}, State{Status: Failed, Reason: unopened}},
		"memory":   {answer{Reason: "failed", Detail: "FreeCAD needed too much memory"}, State{Status: Failed, Reason: tooHeavy, Detail: "FreeCAD needed too much memory"}},
		"crash":    {answer{Reason: "failed", Detail: "FreeCAD stopped: Aborted"}, State{Status: Failed, Reason: stopped, Detail: "FreeCAD stopped: Aborted"}},
		"large":    {answer{Reason: "failed", Detail: "the result is too large"}, State{Status: Failed, Reason: tooMuch, Detail: "the result is too large"}},
		"empty":    {answer{Reason: "empty", Detail: "ignored"}, State{Status: Empty}},
		"no mesh":  {answer{}, State{Status: Failed, Reason: badMesh}},
		"bad mesh": {answer{data: append(triangle(), 0)}, State{Status: Failed, Reason: badMesh}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.c.answer = func(request) answer { return c.answer }
			f.write(f.ann, "Jar.FCStd", saved("1"))
			f.index(f.ann)
			f.start()
			f.idle()
			assert.Equal(t, c.want, f.state(f.ann, "Jar.FCStd"))
			f.replan(f.ann)
			f.idle()
			assert.Len(t, f.c.got(), 1)
		})
	}
}

// Bodies come from the converter, so their number, kinds and names are only claims.
func TestClaimedBodies(t *testing.T) {
	claims := []convert.Body{
		{Name: "Body", Label: "Lid\u202e\n" + strings.Repeat("é", 500), Kind: "body"},
		{Name: "Body", Label: "again", Kind: "body"},
		{Name: "Box", Label: "Box", Kind: "<script>"},
		{Name: "", Kind: "body"},
		{Name: "a\x00b", Kind: "body"},
		{Name: strings.Repeat("x", 201), Kind: "body"},
	}
	for i := range 2 * maxBodies {
		claims = append(claims, convert.Body{Name: fmt.Sprintf("B%d", i), Kind: "solid"})
	}
	got := believable(claims)
	require.Len(t, got, maxBodies)
	assert.Equal(t, "Lid"+strings.Repeat("é", 98), got[0].Label)
	assert.Equal(t, "B0", got[1].Name)
}

func TestDroppedConnection(t *testing.T) {
	f := newFixture(t)
	drops := 0
	f.c.answer = func(r request) answer {
		if r.Main == "Jar3.FCStd" && drops == 0 {
			drops++
			return answer{drop: true}
		}
		return answer{data: triangle()}
	}
	for i := range 6 {
		f.write(f.ann, fmt.Sprintf("Jar%d.FCStd", i), saved(fmt.Sprint(i)))
	}
	f.index(f.ann)
	f.start()
	f.idle()
	for i := range 6 {
		assert.Equal(t, Ready, f.state(f.ann, fmt.Sprintf("Jar%d.FCStd", i)).Status)
	}
	got := f.c.requests()
	require.Len(t, got, 2)
	assert.Len(t, got[0], 3, "5, 4, 3")
	assert.Len(t, got[1], 4, "2, 1, 0 and 3 again")
}

// A design that always breaks the converter costs the others nothing, and is given up.
func TestDesignThatBreaksTheConverter(t *testing.T) {
	f := newFixture(t)
	f.c.answer = func(r request) answer { return answer{drop: r.Main == "Bad.FCStd", data: triangle()} }
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.write(f.ann, "Jug.FCStd", saved("2"))
	f.write(f.ann, "Bad.FCStd", saved("3"))
	f.index(f.ann)
	f.start()
	f.idle()
	assert.Equal(t, []string{"Bad.FCStd", "Jug.FCStd", "Jar.FCStd", "Bad.FCStd"}, f.c.got())
	assert.Equal(t, State{Status: Failed, Reason: broke}, f.state(f.ann, "Bad.FCStd"))

	f.write(f.ann, "Hook.FCStd", saved("4"))
	f.index(f.ann)
	f.idle()
	assert.Len(t, f.c.got(), 5, "it stays failed")
}

// While the converter itself is broken, no design may be blamed for good, and nothing else needs to
// happen for them to be tried again.
func TestConverterRecovers(t *testing.T) {
	f := newFixture(t)
	f.recheck = 100 * time.Millisecond
	f.c.down = errors.New("no socket")
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.write(f.ann, "Hook.FCStd", saved("2"))
	f.index(f.ann)
	f.start()
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, Waiting, f.state(f.ann, "Jar.FCStd").Status)

	var broken atomic.Bool
	broken.Store(true)
	f.c.answer = func(request) answer { return answer{drop: broken.Load(), data: triangle()} }
	f.c.mu.Lock()
	f.c.down = nil
	f.c.mu.Unlock()
	doubted := State{Status: Waiting, Reason: notWorking}
	f.eventually("both doubted", func() bool {
		return reflect.DeepEqual(f.state(f.ann, "Jar.FCStd"), doubted) && reflect.DeepEqual(f.state(f.ann, "Hook.FCStd"), doubted)
	})
	n := len(f.c.got())
	time.Sleep(450 * time.Millisecond)
	probes := f.c.got()[n:]
	assert.InDelta(t, 4, len(probes), 2, "one at each recheck")
	assert.Contains(t, probes, "Jar.FCStd")
	assert.Contains(t, probes, "Hook.FCStd")

	broken.Store(false)
	f.becomes(f.ann, "Hook.FCStd", Ready)
	f.becomes(f.ann, "Jar.FCStd", Ready)
}

// One success between two outages is no proof against designs that met both.
func TestSecondOutage(t *testing.T) {
	f := newFixture(t)
	var broken atomic.Bool
	broken.Store(true)
	works := make(chan struct{}, 1) // lets one design through
	f.c.answer = func(r request) answer {
		select {
		case <-works:
			return answer{Reason: "empty"}
		default:
			return answer{Reason: "empty", drop: broken.Load()}
		}
	}
	for i := range 6 {
		f.write(f.ann, fmt.Sprintf("Jar%c.FCStd", 'a'+i), saved(fmt.Sprint(i)))
	}
	f.index(f.ann)
	stop := f.start()
	count := func(is func(*item) bool) (n int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, it := range f.items {
			if is(it) {
				n++
			}
		}
		return n
	}
	doubted := func(it *item) bool { return it.doubted }
	f.eventually("first outage", func() bool { return count(doubted) == 6 })
	works <- struct{}{}
	f.release() // as a recheck does
	failed := func(it *item) bool { return it.status == Failed }
	empty := func(it *item) bool { return it.status == Empty }
	f.eventually("second outage", func() bool { return count(empty) == 1 && count(doubted)+count(failed) == 5 })
	assert.Zero(t, count(failed))

	broken.Store(false)
	f.release()
	f.idle()
	stop()
	assert.Equal(t, 6, count(empty))
}

func TestDesignThatBreaksTheConverterAfterAnOutage(t *testing.T) {
	f := newFixture(t)
	var broken atomic.Bool
	broken.Store(true)
	f.c.answer = func(r request) answer {
		return answer{Reason: "empty", drop: broken.Load() || r.Main == "Bad.FCStd"}
	}
	for i := range 4 {
		f.write(f.ann, fmt.Sprintf("Jar%c.FCStd", 'a'+i), saved(fmt.Sprint(i)))
	}
	f.write(f.ann, "Bad.FCStd", saved("bad"))
	f.index(f.ann)
	f.recheck = 50 * time.Millisecond
	f.start()
	f.eventually("doubted", func() bool { return f.state(f.ann, "Bad.FCStd").Reason == notWorking })
	broken.Store(false)
	f.idles("the others", 4) // there may be nothing left then to show that the converter works
	f.blamed("Bad.FCStd")
}

// In a library where everything else is converted, only a new design shows that the converter works.
func TestDesignThatBreaksTheConverterAlone(t *testing.T) {
	f := newFixture(t)
	f.c.answer = func(r request) answer { return answer{Reason: "empty", drop: r.Main == "Bad.FCStd"} }
	f.write(f.ann, "Bad.FCStd", saved("bad"))
	f.index(f.ann)
	f.recheck = time.Hour
	f.start()
	f.blamed("Bad.FCStd")
}

// idles waits until n designs are converted.
func (f *fixture) idles(what string, n int) {
	f.t.Helper()
	f.eventually(what, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		done := 0
		for _, it := range f.items {
			if it.status == Empty {
				done++
			}
		}
		return done >= n
	})
}

// blamed saves new designs, one whenever nothing goes on, until the one with a name is given up. That must not take many.
func (f *fixture) blamed(name string) {
	f.t.Helper()
	for i := 0; ; i++ {
		f.eventually(name+" is given up or doubted", func() bool {
			s := f.state(f.ann, name)
			return s.Status == Failed || s.Reason == notWorking
		})
		if s := f.state(f.ann, name); s.Status == Failed {
			assert.Equal(f.t, broke, s.Reason)
			return
		}
		require.Less(f.t, i, 3, "a converter has worked so often")
		pot := fmt.Sprintf("Pot%c.FCStd", 'a'+i)
		f.write(f.ann, pot, saved(pot))
		f.index(f.ann)
		f.replan(f.ann)
		f.becomes(f.ann, pot, Empty)
	}
}

func TestRetryOfDoubted(t *testing.T) {
	f := newFixture(t)
	var broken atomic.Bool
	broken.Store(true)
	f.c.answer = func(request) answer { return answer{drop: broken.Load(), data: triangle()} }
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	f.start()
	f.eventually("doubted", func() bool { return f.state(f.ann, "Jar.FCStd").Reason == notWorking })
	broken.Store(false)
	f.Retry(f.file(f.ann, "Jar.FCStd"))
	f.becomes(f.ann, "Jar.FCStd", Ready)
}

// One account's trouble must not make others wait, nor someone who waits for an export.
func TestPauseIsForOneAccount(t *testing.T) {
	f := newFixture(t)
	f.shortest, f.longest = time.Hour, time.Hour
	f.c.answer = func(r request) answer {
		if r.Op == "3mf" {
			return answer{data: threeMF("")}
		}
		return answer{drop: r.Main == "Bad.FCStd", data: triangle()}
	}
	f.write(f.ann, "Bad.FCStd", saved("1"))
	f.index(f.ann)
	f.start()
	f.eventually("dropped", func() bool { return len(f.c.got()) == 1 && f.state(f.ann, "Bad.FCStd").Status == Waiting })
	_, err := f.Export(t.Context(), f.ann.ID, f.file(f.ann, "Bad.FCStd"), body)
	require.NoError(t, err)

	f = newFixture(t)
	f.shortest, f.longest = time.Hour, time.Hour
	f.c.answer = func(r request) answer { return answer{drop: r.Main == "Bad.FCStd", data: triangle()} }
	f.write(f.ann, "Bad.FCStd", saved("1"))
	f.index(f.ann)
	f.start()
	f.eventually("dropped", func() bool { return len(f.c.got()) == 1 && f.state(f.ann, "Bad.FCStd").Status == Waiting })
	f.write(f.bob, "Hook.FCStd", saved("1"))
	f.index(f.bob)
	f.becomes(f.bob, "Hook.FCStd", Ready)
}

func TestExportsLeaveOnePlace(t *testing.T) {
	f := newFixture(t)
	f.workers = 2
	stopAsking, cancel := context.WithCancel(t.Context())
	defer cancel()
	var exporting, most atomic.Int32
	started := make(chan struct{}, 1000)
	f.c.answer = func(r request) answer {
		if r.Op != "3mf" {
			return answer{Reason: "empty"}
		}
		if n := exporting.Add(1); n > most.Load() {
			most.Store(n)
		}
		defer exporting.Add(-1)
		started <- struct{}{}
		time.Sleep(20 * time.Millisecond)
		return answer{data: threeMF("")}
	}
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	f.start()
	f.idle()
	jar := f.file(f.ann, "Jar.FCStd")
	var askers sync.WaitGroup
	for range 4 {
		askers.Go(func() {
			for stopAsking.Err() == nil {
				if _, err := f.Export(stopAsking, f.ann.ID, jar, body); errors.Is(err, ErrBusy) {
					time.Sleep(time.Millisecond)
				}
			}
		})
	}
	<-started
	f.eventually("alone, they may have both", func() bool { return most.Load() == 2 })
	for i := range 5 {
		f.write(f.bob, fmt.Sprintf("Hook%c.FCStd", 'a'+i), saved(fmt.Sprint(i)))
	}
	f.index(f.bob)
	deadline := time.Now().Add(5 * time.Second)
	for i := range 5 {
		for f.state(f.bob, fmt.Sprintf("Hook%c.FCStd", 'a'+i)).Status != Empty {
			require.True(t, time.Now().Before(deadline), "previews of another account starve")
			time.Sleep(time.Millisecond)
		}
	}
	cancel()
	askers.Wait()
}

func TestExportsOfTwoOwnersLeaveOnePlace(t *testing.T) {
	f := newFixture(t)
	f.workers = 2
	eve := f.account("eve")
	asking, cancel := context.WithCancel(t.Context())
	defer cancel()
	var exporting, most atomic.Int32
	f.c.answer = func(r request) answer {
		if r.Op != "3mf" {
			time.Sleep(5 * time.Millisecond)
			return answer{Reason: "empty"}
		}
		if n := exporting.Add(1); n > most.Load() {
			most.Store(n)
		}
		defer exporting.Add(-1)
		time.Sleep(20 * time.Millisecond)
		return answer{data: threeMF("")}
	}
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	f.write(f.bob, "Jug.FCStd", saved("1"))
	f.index(f.bob)
	f.start()
	f.idle()
	jar, jug := f.file(f.ann, "Jar.FCStd"), f.file(f.bob, "Jug.FCStd")
	var askers sync.WaitGroup
	defer askers.Wait()
	defer cancel()
	for i := range 6 {
		askers.Go(func() {
			for asking.Err() == nil {
				if _, err := f.Export(asking, f.ann.ID, []store.File{jar, jug}[i%2], body); errors.Is(err, ErrBusy) {
					time.Sleep(time.Millisecond)
				}
			}
		})
	}
	f.eventually("without previews, they may have both", func() bool { return most.Load() == 2 })
	for i := range 5 {
		f.write(eve, fmt.Sprintf("Hook%c.FCStd", 'a'+i), saved(fmt.Sprint(i)))
	}
	f.index(eve)
	deadline := time.Now().Add(3 * time.Second)
	for i := range 5 {
		for f.state(eve, fmt.Sprintf("Hook%c.FCStd", 'a'+i)).Status != Empty {
			require.True(t, time.Now().Before(deadline), "previews starve")
			time.Sleep(time.Millisecond)
		}
	}
}

func TestFileFrom1970(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Jar.FCStd", saved("1"))
	require.NoError(t, os.Chtimes(filepath.Join(f.root, "ann/Jar.FCStd"), time.Unix(0, 0), time.Unix(0, 0)))
	f.index(f.ann)
	f.start()
	f.becomes(f.ann, "Jar.FCStd", Ready)
}

func TestCacheThatCannotBeWritten(t *testing.T) {
	f := newFixture(t)
	f.probe = 30 * time.Millisecond
	var log bytes.Buffer
	f.log = zerolog.New(zerolog.SyncWriter(&log))
	f.c.answer = func(r request) answer {
		if r.Op == "3mf" {
			return answer{data: threeMF("")}
		}
		return answer{data: triangle()}
	}
	for i := range 4 {
		f.write(f.ann, fmt.Sprintf("Jar%c.FCStd", 'a'+i), saved(fmt.Sprint(i)))
	}
	f.index(f.ann)
	dir := filepath.Join(f.dir, f.ann.ID)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Chmod(dir, 0o500))
	defer os.Chmod(dir, 0o700)
	f.recheck = 40 * time.Millisecond
	assert.Empty(t, f.Problem())
	stop := f.start()
	f.eventually("problem", func() bool { return f.Problem() != "" })
	time.Sleep(200 * time.Millisecond)
	assert.Len(t, f.c.got(), 1, "nothing is converted only to be thrown away")
	assert.Equal(t, State{Status: Waiting, Reason: unsaved}, f.state(f.ann, "Jard.FCStd"))
	_, err := f.Export(t.Context(), f.ann.ID, f.file(f.ann, "Jara.FCStd"), body)
	assert.NoError(t, err)

	require.NoError(t, os.Chmod(dir, 0o700))
	f.idle()
	assert.Equal(t, Ready, f.state(f.ann, "Jard.FCStd").Status)
	assert.Empty(t, f.Problem())
	stop()
	assert.Equal(t, 1, strings.Count(log.String(), "Can't write"), log.String())
}

// Each wake makes a worker look at everything, so results that are there already must not cause any.
func TestReadyDesignsWakeNobody(t *testing.T) {
	f := newFixture(t)
	f.c.answer = func(request) answer { return answer{Reason: "empty"} }
	for i := range 20 {
		f.write(f.ann, fmt.Sprintf("Jar%c.FCStd", 'a'+i), saved(fmt.Sprint(i)))
	}
	f.index(f.ann)
	stop := f.start()
	f.idle()
	stop()
	f.restart()
	before := f.news
	f.replan(f.ann)
	f.replan(f.ann)
	assert.Equal(t, before, f.news)
}

func TestUnreadableCacheIsNotLost(t *testing.T) {
	f := newFixture(t)
	var log bytes.Buffer
	f.log = zerolog.New(&log)
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	stop := f.start()
	f.idle()
	dir := filepath.Join(f.dir, f.ann.ID)
	require.NoError(t, os.Chmod(dir, 0))
	defer os.Chmod(dir, 0o700)
	jar := f.file(f.ann, "Jar.FCStd")
	_, err := f.Mesh(jar)
	assert.ErrorIs(t, err, fs.ErrPermission)
	assert.NotContains(t, err.Error(), f.dir)
	for range 3 {
		assert.Equal(t, State{Status: Ready}, f.State(jar))
	}
	stop()
	assert.Equal(t, 1, strings.Count(log.String(), "can't be read"))

	f.restart()
	assert.ErrorIs(t, f.plan(t.Context(), f.ann.ID), fs.ErrPermission)
	f.start()
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, Waiting, f.State(jar).Status)
	require.NoError(t, os.Chmod(dir, 0o700))
	f.replan(f.ann)
	assert.Equal(t, Ready, f.State(jar).Status)
	assert.Len(t, f.c.got(), 1)

	require.NoError(t, os.WriteFile(f.name(f.designs[f.ann.ID][jar.ID].item, outcomeExt), []byte("{"), 0o600))
	assert.Equal(t, Waiting, f.State(jar).Status, "invalid content is lost")
	f.becomes(f.ann, "Jar.FCStd", Ready)
	assert.Len(t, f.c.got(), 2)
}

func TestExportEndsWithTheQueue(t *testing.T) {
	f := newFixture(t)
	arrived := make(chan struct{}, 10)
	f.c.answer = func(request) answer { arrived <- struct{}{}; <-t.Context().Done(); return answer{drop: true} }
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	stop := f.start()
	<-arrived
	done := make(chan error, 1)
	go func() {
		_, err := f.Export(context.Background(), f.ann.ID, f.file(f.ann, "Jar.FCStd"), body)
		done <- err
	}()
	f.eventually("export waits", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.exports) == 1 })
	stop()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, ErrUnavailable)
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting")
	}
}

func TestDroppedExportWithoutAsker(t *testing.T) {
	f := newFixture(t)
	arrived, proceed := make(chan struct{}, 10), make(chan struct{})
	f.c.answer = func(r request) answer {
		if r.Op == "3mf" {
			arrived <- struct{}{}
			<-proceed
			return answer{drop: true}
		}
		return answer{Reason: "empty"}
	}
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	f.start()
	f.idle()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := f.Export(ctx, f.ann.ID, f.file(f.ann, "Jar.FCStd"), body)
		done <- err
	}()
	<-arrived
	cancel()
	assert.ErrorIs(t, <-done, context.Canceled)
	close(proceed)
	time.Sleep(100 * time.Millisecond)
	f.idle()
	assert.Len(t, f.c.got(), 2)
}

func TestAccountIsDisabledWhileItWaits(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.write(f.ann, "Hook.FCStd", saved("2"))
	f.index(f.ann)
	require.NoError(t, f.st.SetDisabled(t.Context(), f.ann.ID, true))
	j, ok := f.take(t.Context())
	require.True(t, ok)
	f.batch(t.Context(), j)
	assert.Empty(t, f.c.got())
	assert.Empty(t, f.designs)
	assert.Empty(t, f.items, "they would use up the tries after an outage")

	require.NoError(t, f.st.SetDisabled(t.Context(), f.ann.ID, false))
	f.replan(f.ann)
	assert.Len(t, f.items, 2)
	require.NoError(t, f.st.SetDisabled(t.Context(), f.ann.ID, true))
	f.replan(f.ann)
	assert.Empty(t, f.items)
}

// slow is a disk that takes nothing until the test lets it.
type slow struct{ reading, proceed chan struct{} }

func (s slow) Read(p []byte) (int, error) {
	s.reading <- struct{}{}
	<-s.proceed
	return len(p), nil
}

func TestCacheTestHoldsUpNothing(t *testing.T) {
	f := newFixture(t)
	s := slow{make(chan struct{}, 100), make(chan struct{})}
	f.filling = s
	f.probe = 10 * time.Millisecond
	f.unsaved, f.unsavedOf = 100_000, f.ann.ID
	stop := f.start()
	<-s.reading
	f.write(f.bob, "Jar.FCStd", saved("1"))
	f.index(f.bob)
	f.mu.Lock()
	for id := range f.designs[f.bob.ID] {
		f.designs[f.bob.ID][id] = &design{file: f.designs[f.bob.ID][id].file}
	}
	f.mu.Unlock()
	f.look <- f.bob.ID // only Run's loop plans it again
	f.eventually("planned", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, d := range f.designs[f.bob.ID] {
			return d.item != nil
		}
		return false
	})
	assert.Empty(t, s.reading, "one at a time")
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	time.Sleep(50 * time.Millisecond)
	s.proceed <- struct{}{} // what was being written; ctx ends the rest
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still writing")
	}
	assert.NotEmpty(t, f.Problem())
	left, _ := filepath.Glob(filepath.Join(f.dir, "*", "*"))
	assert.Empty(t, left)
}

func TestOneThumbnailAtATime(t *testing.T) {
	f := newFixture(t)
	f.workers = 2
	for i := range 3 {
		f.write(f.ann, fmt.Sprintf("Jar%c.FCStd", 'a'+i), saved(fmt.Sprint(i)))
	}
	f.index(f.ann)
	f.drawing.Lock() // as if another were being drawn
	f.start()
	f.eventually("both at work", func() bool { return len(f.c.got()) == 2 })
	time.Sleep(200 * time.Millisecond)
	assert.Len(t, f.c.got(), 2)
	cached, _ := filepath.Glob(filepath.Join(f.dir, "*", "*"))
	assert.Empty(t, cached)
	f.drawing.Unlock()
	f.idle()
	assert.Len(t, f.c.got(), 3)
}

func TestRecheck(t *testing.T) {
	f := newFixture(t)
	f.recheck = 100 * time.Millisecond
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	jar := filepath.Join(f.root, "ann/Jar.FCStd")
	require.NoError(t, os.Chmod(jar, 0))
	unused := filepath.Join(f.dir, f.ann.ID, "unused.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(unused), 0o700))
	require.NoError(t, os.WriteFile(unused, nil, 0o600))
	old := time.Now().Add(-2 * time.Hour)
	require.NoError(t, os.Chtimes(unused, old, old))
	f.start()
	f.eventually("held", func() bool { return f.state(f.ann, "Jar.FCStd").Reason == moved })
	require.NoError(t, os.Chmod(jar, 0o644))
	f.becomes(f.ann, "Jar.FCStd", Ready) // though the index says nothing new
	f.eventually("cleaned", func() bool { _, err := os.Stat(unused); return errors.Is(err, fs.ErrNotExist) })
}

// A result must belong to the content that its key names.
func TestFileChangesBeforeItIsSent(t *testing.T) {
	for name, change := range map[string]func(f *fixture){
		"other content, same size and time": func(f *fixture) {
			was := f.clock
			f.write(f.ann, "Lid.FCStd", saved("LID"))
			require.NoError(f.t, os.Chtimes(filepath.Join(f.root, "ann/Lid.FCStd"), was, was))
		},
		"shorter": func(f *fixture) { f.write(f.ann, "Lid.FCStd", "x") },
		"gone":    func(f *fixture) { f.remove(f.ann, "Lid.FCStd") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.write(f.ann, "Jar.FCStd", saved("jar", "Lid.FCStd"))
			f.write(f.ann, "Lid.FCStd", saved("lid"))
			f.index(f.ann)
			change(f)
			f.start()
			f.idle()
			assert.Equal(t, State{Status: Waiting, Reason: moved}, f.state(f.ann, "Jar.FCStd"))
			cached, _ := filepath.Glob(filepath.Join(f.dir, "*", "*"))
			assert.Empty(t, cached)

			f.write(f.ann, "Lid.FCStd", saved("new"))
			f.index(f.ann)
			f.becomes(f.ann, "Jar.FCStd", Ready)
		})
	}
}

// The index may be behind the folder when the links are read.
func TestFileChangesBeforeItsLinksAreRead(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Lid.FCStd", saved("lid"))
	f.write(f.ann, "Jar.FCStd", saved("jar"))
	f.index(f.ann)
	f.write(f.ann, "Jar.FCStd", saved("jar", "Lid.FCStd"))
	f.restart()
	f.replan(f.ann)
	assert.Equal(t, State{Status: Waiting}, f.state(f.ann, "Jar.FCStd"))
	assert.Nil(t, f.designs[f.ann.ID][f.file(f.ann, "Jar.FCStd").ID].item)
	f.index(f.ann)
	f.start()
	f.becomes(f.ann, "Jar.FCStd", Ready)
	assert.Len(t, f.c.requests()[0][0].Files, 2)
}

// The two lists that a plan is made from, and the folder, may each be of another moment.
func TestExamineWaitsForTheIndex(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Jar.FCStd", saved("jar", "Lid.FCStd"))
	f.index(f.ann)
	jar := f.file(f.ann, "Jar.FCStd")
	entries := map[string]store.Entry{"Jar.FCStd": {Path: "Jar.FCStd", Size: jar.Size, ModTime: jar.ModTime, SHA256: jar.SHA256}}
	folder, err := f.lib.Folder(f.ann)
	require.NoError(t, err)
	defer folder.Close()
	d := examine(folder, jar, entries)
	assert.Equal(t, []string{"Lid.FCStd"}, d.missing)

	older := jar
	older.SHA256 = hashOf("before")
	d = examine(folder, older, entries)
	assert.Nil(t, d)

	entries["Lid.FCStd"] = store.Entry{Path: "Lid.FCStd"} // listed, but just removed
	d = examine(folder, jar, entries)
	assert.Nil(t, d)
}

func TestStopsInTheMiddle(t *testing.T) {
	f := newFixture(t)
	var log bytes.Buffer
	f.log = zerolog.New(&log)
	arrived := make(chan struct{}, 10)
	f.c.answer = func(request) answer { arrived <- struct{}{}; <-t.Context().Done(); return answer{drop: true} }
	for i := range 5 {
		f.write(f.ann, fmt.Sprintf("Jar%c.FCStd", 'a'+i), saved(fmt.Sprint(i)))
	}
	f.index(f.ann)
	stop := f.start()
	<-arrived
	stop()
	assert.Empty(t, log.String())
	cached, _ := filepath.Glob(filepath.Join(f.dir, "*", "*"))
	assert.Empty(t, cached, "stopping is no failure of the design")
}

func TestFullBatchEndsWell(t *testing.T) {
	f := newFixture(t)
	var log bytes.Buffer
	f.log = zerolog.New(&log)
	f.c.answer = func(request) answer { return answer{Reason: "empty"} }
	for i := range convert.MaxBatch + 1 {
		f.write(f.ann, fmt.Sprintf("Jar%c.FCStd", 'a'+i), saved(fmt.Sprint(i)))
	}
	f.index(f.ann)
	stop := f.start()
	f.idle()
	stop()
	got := f.c.requests()
	require.Len(t, got, 2)
	assert.Len(t, got[0], convert.MaxBatch)
	assert.Empty(t, log.String())
}

func TestOrder(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Jar v1.FCStd", saved("1"))
	f.write(f.ann, "Jar v3.FCStd", saved("3"))
	f.write(f.ann, "Hook.FCStd", saved("hook"))
	f.write(f.ann, "Jar v2.FCStd", saved("2")) // the last saved, but not the current one
	f.index(f.ann)
	f.start()
	f.idle()
	assert.Equal(t, []string{"Hook.FCStd", "Jar v3.FCStd", "Jar v2.FCStd", "Jar v1.FCStd"}, f.c.got())
}

func TestAccountsTakeTurns(t *testing.T) {
	f := newFixture(t)
	f.turn = 0 // so that a turn is one design
	for i := range 3 {
		f.write(f.bob, fmt.Sprintf("Bob%c.FCStd", 'a'+i), saved(fmt.Sprint(i)))
	}
	for i := range 3 {
		f.write(f.ann, fmt.Sprintf("Ann%c v1.FCStd", 'a'+i), saved("old"+fmt.Sprint(i)))
		f.write(f.ann, fmt.Sprintf("Ann%c v2.FCStd", 'a'+i), saved(fmt.Sprint(i)))
	}
	f.index(f.ann)
	f.index(f.bob)
	f.start()
	f.idle()
	got := f.c.got()
	require.Len(t, got, 9)
	for i := range 3 {
		assert.NotEqual(t, got[2*i][:3], got[2*i+1][:3], got)
	}
	for _, p := range got[6:] {
		assert.Contains(t, p, " v1", "older versions wait for everyone's current ones")
	}
}

// Someone waits for an export, so a batch of another account makes room for it.
func TestExportGoesFirst(t *testing.T) {
	f := newFixture(t)
	arrived, proceed := make(chan struct{}, 100), make(chan struct{})
	f.c.answer = func(r request) answer {
		if r.Op == "3mf" {
			return answer{data: threeMF(fmt.Sprint(r.Bodies))}
		}
		arrived <- struct{}{}
		<-proceed
		return answer{data: triangle()}
	}
	for i := range 5 {
		f.write(f.ann, fmt.Sprintf("Jar%d.FCStd", i), saved(fmt.Sprint(i)))
	}
	f.write(f.bob, "Hook.FCStd", saved("hook"))
	f.index(f.ann)
	f.start()
	<-arrived
	f.index(f.bob)
	type result struct {
		data []byte
		err  error
	}
	results := make(chan result, 1)
	hook := f.file(f.bob, "Hook.FCStd")
	go func() {
		b, err := f.Export(t.Context(), f.bob.ID, hook, []convert.Chosen{{Name: "Body"}, {Name: "Box", Label: "Part 2"}})
		results <- result{b, err}
	}()
	f.eventually("export waits", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.exports) == 1 })
	close(proceed)
	r := <-results
	require.NoError(t, r.err)
	assert.Equal(t, threeMF("[Body map[label:Part 2 name:Box]]"), r.data)
	got := f.c.requests()
	assert.Len(t, got[0], 1)
	assert.Equal(t, "3mf", got[1][0].Op)
	assert.Equal(t, "Hook.FCStd", got[1][0].Main)
	f.idle()
}

// A public design may take its converter over, and so must never meet what its owner keeps private.
func TestExportForOthersIsAlone(t *testing.T) {
	f := newFixture(t)
	arrived, proceed := make(chan struct{}, 100), make(chan struct{})
	f.c.answer = func(r request) answer {
		if r.Op == "3mf" {
			return answer{data: threeMF("")}
		}
		arrived <- struct{}{}
		<-proceed
		return answer{data: triangle()}
	}
	for i := range 6 {
		f.write(f.ann, fmt.Sprintf("Jar%d.FCStd", i), saved(fmt.Sprint(i)))
		f.write(f.bob, fmt.Sprintf("Hook%d.FCStd", i), saved(fmt.Sprint(i)))
	}
	f.index(f.ann)
	f.index(f.bob)
	jar, hook := f.file(f.ann, "Jar0.FCStd"), f.file(f.bob, "Hook0.FCStd")
	require.NoError(t, f.st.AddTag(t.Context(), f.ann.ID, jar.Design, store.Public))
	require.NoError(t, f.st.AddTag(t.Context(), f.bob.ID, hook.Design, store.Public))
	f.start()
	<-arrived // the others wait now
	var asking sync.WaitGroup
	for _, ask := range []struct {
		viewer store.Account
		file   store.File
	}{{f.ann, jar}, {f.bob, jar}, {f.bob, jar}, {f.ann, hook}, {f.bob, hook}, {f.ann, hook}} {
		asking.Go(func() {
			_, err := f.Export(t.Context(), ask.viewer.ID, ask.file, []convert.Chosen{{Name: ask.viewer.Name}})
			assert.NoError(t, err)
		})
	}
	f.eventually("exports wait", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.exports) == 6 })
	close(proceed)
	asking.Wait()
	f.idle()
	foreign, shared := 0, 0
	for _, batch := range f.c.requests() {
		for _, r := range batch {
			assert.Equal(t, batch[0].Main[:3], r.Main[:3], "one connection, one owner")
			if r.Op == "3mf" && (r.Bodies[0] == "ann") != (r.Main[:3] == "Jar") {
				foreign++
				assert.Len(t, batch, 1, "a connection with a job for somebody else")
			}
		}
		if len(batch) > 1 {
			shared++
		}
	}
	assert.Equal(t, 4, foreign)
	assert.Positive(t, shared, "the owners' own jobs still share")
}

// The picture of a shared design is for others too, so it is not made where a private one is.
func TestSharedAndPrivateDesignsNeverMeet(t *testing.T) {
	f := newFixture(t)
	for i := range 12 {
		f.write(f.ann, fmt.Sprintf("%c/Jar.FCStd", 'a'+i), saved(fmt.Sprint(i)))
	}
	f.index(f.ann)
	public := map[string]bool{}
	for _, i := range []int{1, 2, 3, 7} {
		jar := f.file(f.ann, fmt.Sprintf("%c/Jar.FCStd", 'a'+i))
		require.NoError(t, f.st.AddTag(t.Context(), f.ann.ID, jar.Design, store.Public))
		public[jar.Path] = true
	}
	f.replan(f.ann)
	f.start()
	f.idle()
	assert.Len(t, f.c.got(), 12)
	longest := 0
	for _, batch := range f.c.requests() {
		longest = max(longest, len(batch))
		for _, r := range batch {
			assert.Equal(t, public[batch[0].Main], public[r.Main], "%s with %s", r.Main, batch[0].Main)
		}
	}
	assert.Greater(t, longest, 2)
}

func TestIs3MF(t *testing.T) {
	assert.True(t, is3MF(threeMF("x")))
	assert.True(t, is3MF(threeMF("x", "_rels/.rels")))
	for what, data := range map[string][]byte{
		"nothing":           nil,
		"only its start":    []byte("PK\x03\x04"),
		"a design":          []byte(saved("private")),
		"a design within":   threeMF("x", "Document.xml"),
		"in a folder":       threeMF("x", "a/document.XML"),
		"something before":  append([]byte("private"), threeMF("x")...),
		"without its model": bytes.ReplaceAll(threeMF("x"), []byte("3D/3dmodel.model"), []byte("3D/3dmodel.other")),
		"without its types": bytes.ReplaceAll(threeMF("x"), []byte("[Content_Types].xml"), []byte("[Content_Typos].xml")),
	} {
		assert.False(t, is3MF(data), what)
	}
}

func TestExportErrors(t *testing.T) {
	f := newFixture(t)
	reply := answer{}
	f.c.answer = func(r request) answer {
		if r.Op == "3mf" {
			return reply
		}
		return answer{data: triangle()}
	}
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	jar := f.file(f.ann, "Jar.FCStd")
	f.start()
	f.idle()
	export := func() error {
		b, err := f.Export(t.Context(), f.ann.ID, jar, body)
		assert.Empty(t, b)
		return err
	}
	assert.Equal(t, &ExportError{Reason: badMesh}, export())
	reply = answer{Reason: "failed", Detail: "ValueError: there is no body named 'Body'"}
	assert.Equal(t, &ExportError{noExport, "ValueError: there is no body named 'Body'"}, export())
	assert.EqualError(t, export(), noExport)
	reply = answer{drop: true}
	n := len(f.c.got())
	assert.ErrorIs(t, export(), ErrUnavailable)
	assert.Len(t, f.c.got(), n+2, "tried twice")
	assert.Equal(t, Ready, f.state(f.ann, "Jar.FCStd").Status)

	_, err := f.Export(t.Context(), f.ann.ID, jar, nil)
	assert.ErrorContains(t, err, noExport)
	other := jar
	other.SHA256 = "x"
	_, err = f.Export(t.Context(), f.ann.ID, other, body)
	assert.ErrorIs(t, err, ErrNotReady)

	f.write(f.ann, "Jar.FCStd", saved("2"))
	reply = answer{}
	assert.ErrorIs(t, export(), ErrChanged)
}

func TestTooManyExports(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	jar := f.file(f.ann, "Jar.FCStd")
	ctx, cancel := context.WithCancel(t.Context()) // the queue is not running
	var askers sync.WaitGroup
	for range maxExports {
		askers.Go(func() { _, _ = f.Export(ctx, f.ann.ID, jar, body) })
	}
	f.eventually("full", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.exports) == maxExports })
	_, err := f.Export(ctx, f.ann.ID, jar, body)
	assert.ErrorIs(t, err, ErrBusy)
	cancel()
	askers.Wait()
}

func TestMissingLinks(t *testing.T) {
	links := make([]string, 12)
	for i := range links {
		links[i] = fmt.Sprintf("L%d\n.FCStd", i)
	}
	got := missingLinks(links)
	assert.Contains(t, got, "\nL9.FCStd\nand 2 more")
	assert.NotContains(t, got, "L10")
}

func TestExportCanBeGivenUp(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := f.Export(ctx, f.ann.ID, f.file(f.ann, "Jar.FCStd"), body) // the queue is not running
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Empty(t, f.exports)
}

func TestTooManyLinks(t *testing.T) {
	f := newFixture(t)
	links := make([]string, 1001)
	for i := range links {
		links[i] = fmt.Sprintf("L%d.FCStd", i)
	}
	f.write(f.ann, "Jar.FCStd", saved("1", links...))
	f.index(f.ann)
	f.start()
	f.idle()
	assert.Equal(t, State{Status: Failed, Reason: tooMuch}, f.state(f.ann, "Jar.FCStd"))
	assert.Empty(t, f.c.got())
	f.Retry(f.file(f.ann, "Jar.FCStd"))
	f.becomes(f.ann, "Jar.FCStd", Failed)
}

// The client refuses it without reading it, so its content can't be compared.
func TestTooLargeToSend(t *testing.T) {
	f := newFixture(t)
	jar := saved("jar", "0.FCStd", "1.FCStd", "2.FCStd")
	f.write(f.ann, "Jar.FCStd", jar)
	entries := []store.Entry{{Path: "Jar.FCStd", Size: int64(len(jar)), ModTime: f.clock, SHA256: hashOf(jar), Kind: store.KindDesign,
		Links: []string{"0.FCStd", "1.FCStd", "2.FCStd"}}}
	for i := range 3 {
		name := fmt.Sprintf("%d.FCStd", i)
		p := filepath.Join(f.root, "ann", name)
		f.write(f.ann, name, "")
		require.NoError(t, os.Truncate(p, 199<<20))
		require.NoError(t, os.Chtimes(p, f.clock, f.clock))
		// Not versions, so that only the jar is converted.
		entries = append(entries, store.Entry{Path: name, Size: 199 << 20, ModTime: f.clock, SHA256: hashOf(name), Kind: store.KindConflict})
	}
	_, err := f.st.Replace(t.Context(), f.ann.ID, entries)
	require.NoError(t, err)
	f.replan(f.ann)
	f.start()
	f.idle()
	s := f.state(f.ann, "Jar.FCStd")
	assert.Equal(t, Failed, s.Status)
	assert.Equal(t, tooMuch, s.Reason)
	assert.Empty(t, f.c.got())
}

func TestNotReallyADesign(t *testing.T) {
	f := newFixture(t)
	f.c.answer = func(request) answer { return answer{Reason: "failed", Detail: "not a design"} }
	f.write(f.ann, "Jar.FCStd", "text")
	f.write(f.ann, "None.FCStd", "")
	f.index(f.ann)
	f.start()
	f.idle()
	assert.Equal(t, State{Status: Failed, Reason: unopened, Detail: "not a design"}, f.state(f.ann, "Jar.FCStd"))
	assert.Equal(t, State{Status: Failed, Reason: unopened, Detail: "not a design"}, f.state(f.ann, "None.FCStd"))
}

func TestLostCacheIsMadeAgain(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	f.start()
	f.idle()
	require.NoError(t, os.RemoveAll(f.dir))
	_, err := f.Mesh(f.file(f.ann, "Jar.FCStd"))
	assert.ErrorIs(t, err, ErrNotReady)
	f.becomes(f.ann, "Jar.FCStd", Ready)
	assert.Len(t, f.c.got(), 2)
}

func TestClean(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.write(f.ann, "Hook.FCStd", saved("2"))
	f.write(f.ann, "Mug.FCStd", saved("3"))
	f.write(f.bob, "Bin.FCStd", saved("4"))
	f.index(f.ann)
	f.index(f.bob)
	f.start()
	f.idle()
	files := func() int {
		n, err := filepath.Glob(filepath.Join(f.dir, "*", "*"))
		require.NoError(t, err)
		return len(n)
	}
	require.Equal(t, 12, files())
	f.remove(f.ann, "Jar.FCStd")
	f.index(f.ann)
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, f.ann.ID, "tmp-1"), nil, 0o600))
	f.clean()
	assert.Equal(t, 13, files(), "too new: something may be writing it")

	// The folder is ahead of the index, so which result Mug has is not known for now.
	f.write(f.ann, "Mug.FCStd", saved("3"))
	f.mu.Lock()
	mug := f.designs[f.ann.ID][f.file(f.ann, "Mug.FCStd").ID]
	mug.item = nil
	f.mu.Unlock()
	f.replan(f.ann)
	require.Nil(t, f.designs[f.ann.ID][mug.file.ID].item)
	// Nothing is known of an account that is disabled, or was not looked at yet.
	f.mu.Lock()
	delete(f.designs, f.bob.ID)
	f.mu.Unlock()

	old := time.Now().Add(-2 * time.Hour)
	all, _ := filepath.Glob(filepath.Join(f.dir, "*", "*"))
	for _, p := range all {
		require.NoError(t, os.Chtimes(p, old, old))
	}
	f.clean()
	assert.Equal(t, 9, files())
	m, err := f.Mesh(f.file(f.ann, "Hook.FCStd"))
	read(t, m, err)
}

func TestDisabledAccountIsLeftAlone(t *testing.T) {
	f := newFixture(t)
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	assert.Len(t, f.designs, 1)
	a, err := f.st.CreateAccount(t.Context(), store.Account{Issuer: "i", Subject: "eve", Dir: "eve", Disabled: true})
	require.NoError(t, err)
	f.designs[a.ID] = map[string]*design{"x": {}}
	f.replan(a)
	assert.NotContains(t, f.designs, a.ID)
}

func TestWatch(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	one, two := f.Watch(ctx), f.Watch(t.Context())
	f.write(f.ann, "Jar.FCStd", saved("1"))
	f.index(f.ann)
	f.write(f.bob, "Jar.FCStd", saved("1"))
	f.index(f.bob)
	assert.Equal(t, f.ann.ID, <-one)
	for range 2 {
		<-two
	}
	cancel()
	f.eventually("closed", func() bool { _, open := <-one; return !open })
	f.start()
	for f.state(f.ann, "Jar.FCStd").Status != Ready { // a reader that asks after each note sees it
		select {
		case <-two:
		case <-time.After(5 * time.Second):
			t.Fatal("no note")
		}
	}
}

// With the real library: a file that is saved gets converted.
func TestFollowsTheLibrary(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.start()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- f.lib.Run(ctx) }()
	defer func() { cancel(); <-done }()
	f.write(f.ann, "Jar.FCStd", saved("1"))
	require.Eventually(t, func() bool { return len(f.c.got()) == 1 }, 20*time.Second, 50*time.Millisecond)
	f.becomes(f.ann, "Jar.FCStd", Ready)
}
