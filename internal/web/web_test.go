package web

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/auth"
	"github.com/deweysasser/freecad-librarian/internal/bambuddy"
	"github.com/deweysasser/freecad-librarian/internal/convert"
	"github.com/deweysasser/freecad-librarian/internal/fcstd"
	"github.com/deweysasser/freecad-librarian/internal/library"
	"github.com/deweysasser/freecad-librarian/internal/store"
	"github.com/deweysasser/freecad-librarian/internal/work"
)

const issuer = "https://id.example.org"

// fixture is a server with two people. Nothing follows their folders: a test calls index.
type fixture struct {
	*Server
	t        *testing.T
	st       *store.Store
	root     string // of the library
	url      string
	ann, bob *person
	log      bytes.Buffer
	stop     context.CancelFunc
	prints   prints
}

// person has every way to come in.
type person struct {
	store.Account
	session, read, write string
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{t: t, root: t.TempDir()}
	var err error
	f.st, err = store.Open(filepath.Join(t.TempDir(), "x.db"))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, f.st.Close()) })
	log := zerolog.New(zerolog.SyncWriter(&f.log)).Level(zerolog.DebugLevel)
	a, err := auth.New(t.Context(), auth.Config{Issuer: issuer, ClientID: "c", ClientSecret: "s", GroupsClaim: "groups",
		PublicURL: "http://127.0.0.1", Library: f.root}, f.st, log)
	require.NoError(t, err)
	lib := library.New(f.root, f.st, zerolog.Nop())
	lib.ReplacedDir = filepath.Join(t.TempDir(), "replaced")
	queue := work.New(&convert.Client{Dial: fakeConverter}, lib, f.st, filepath.Join(t.TempDir(), "cache"))
	prints := httptest.NewServer(&f.prints)
	t.Cleanup(prints.Close)
	f.prints.keys = map[string]bool{}
	client, err := bambuddy.Parse(prints.URL)
	require.NoError(t, err)
	keys, err := store.NewSealer(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	require.NoError(t, err)
	ctx, stop := context.WithCancel(context.Background())
	f.stop = stop
	f.Server, err = New(ctx, a, f.st, lib, queue, Export{Dir: filepath.Join(t.TempDir(), "exports"), Bambuddy: client, Keys: keys}, log)
	require.NoError(t, err)
	f.ann, f.bob = f.person("ann"), f.person("bob")
	s := httptest.NewServer(f.Handler())
	t.Cleanup(func() {
		stop()
		s.CloseClientConnections()
		s.Close()
		f.Wait()
	})
	f.url = s.URL
	return f
}

func (f *fixture) person(name string) *person {
	f.t.Helper()
	a, err := f.st.CreateAccount(f.t.Context(), store.Account{Issuer: issuer, Subject: name, Name: name, Dir: name, LastSignIn: time.Now()})
	require.NoError(f.t, err)
	require.NoError(f.t, os.Mkdir(filepath.Join(f.root, name), 0o755))
	p := &person{Account: a, session: "session-of-" + name}
	require.NoError(f.t, f.st.AddSession(f.t.Context(), a.ID, sha256.Sum256([]byte(p.session)), time.Now().Add(time.Hour)))
	p.read, err = f.auth.NewToken(f.t.Context(), a.ID, "read", false, time.Time{})
	require.NoError(f.t, err)
	p.write, err = f.auth.NewToken(f.t.Context(), a.ID, "write", true, time.Time{})
	require.NoError(f.t, err)
	return p
}

// convert starts the queue. The designs must be in the index already.
func (f *fixture) convert() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- f.queue.Run(ctx) }()
	f.t.Cleanup(func() { cancel(); assert.NoError(f.t, <-done) })
}

func (f *fixture) put(p *person, name, content string) {
	f.t.Helper()
	file := filepath.Join(f.root, p.Dir, name)
	require.NoError(f.t, os.MkdirAll(filepath.Dir(file), 0o755))
	require.NoError(f.t, os.WriteFile(file, []byte(content), 0o644))
}

// index brings the index in step with a person's folder.
func (f *fixture) index(p *person) {
	f.t.Helper()
	root := os.DirFS(filepath.Join(f.root, p.Dir))
	var entries []store.Entry
	require.NoError(f.t, fs.WalkDir(root, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(root, name)
		require.NoError(f.t, err)
		info, err := d.Info()
		require.NoError(f.t, err)
		e := store.Entry{Path: name, Size: info.Size(), ModTime: info.ModTime(), SHA256: sha(string(b)), Kind: store.KindExport}
		switch {
		case strings.Contains(name, ".sync-conflict-"):
			e.Kind = store.KindConflict
		case path.Ext(name) == ".FCStd":
			e.Kind = store.KindDesign
		case path.Ext(name) == ".md":
			e.Kind, e.Text = store.KindNote, string(b)
		}
		if path.Ext(name) == ".FCStd" {
			file, err := os.Open(filepath.Join(f.root, p.Dir, name))
			require.NoError(f.t, err)
			defer file.Close()
			e.Links, err = fcstd.Links(f.t.Context(), file, name)
			require.NoError(f.t, err)
		}
		entries = append(entries, e)
		return nil
	}))
	_, err := f.st.Replace(f.t.Context(), p.ID, entries)
	require.NoError(f.t, err)
}

// design finds a person's own design by its name.
func (f *fixture) design(p *person, name string) store.Design {
	f.t.Helper()
	v := store.Viewer{Account: p.ID}
	page, err := f.st.Search(f.t.Context(), v, store.Query{Scope: store.ScopeMine})
	require.NoError(f.t, err)
	for _, c := range page.Designs {
		if c.Name == name {
			d, err := f.st.Design(f.t.Context(), v, c.ID)
			require.NoError(f.t, err)
			return d
		}
	}
	require.Fail(f.t, "no design "+name)
	return store.Design{}
}

func (f *fixture) publish(p *person, name string) {
	f.t.Helper()
	require.NoError(f.t, f.st.AddTag(f.t.Context(), p.ID, f.design(p, name).ID, store.Public))
}

func sha(content string) string {
	h := sha256.Sum256([]byte(content))
	return hex.EncodeToString(h[:])
}

type answer struct {
	*http.Response
	body string
}

// json reads the answer into v, after checking its status.
func (a answer) json(t *testing.T, status int, v any) {
	t.Helper()
	require.Equal(t, status, a.StatusCode, a.body)
	require.Equal(t, "application/json", a.Header.Get("Content-Type"))
	require.NoError(t, json.Unmarshal([]byte(a.body), v), a.body)
}

func (a answer) code() string {
	var e struct{ Error, Message string }
	if json.Unmarshal([]byte(a.body), &e) != nil || e.Message == "" {
		return "no proper error: " + a.body
	}
	return e.Error
}

func (f *fixture) request(method, target, body string, headers ...string) *http.Request {
	f.t.Helper()
	r, err := http.NewRequestWithContext(f.t.Context(), method, f.url+target, strings.NewReader(body))
	require.NoError(f.t, err)
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	return r
}

func bySession(p *person) []string { return []string{"Cookie", "freecad-librarian=" + p.session} }
func byToken(secret string) []string {
	return []string{"Authorization", "Bearer " + secret}
}

func (f *fixture) send(r *http.Request) answer {
	f.t.Helper()
	c := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(r)
	require.NoError(f.t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	require.NoError(f.t, err)
	a := answer{resp, string(b)}
	f.checkError(r, a)
	return a
}

// as sends a request from a person's browser.
func (f *fixture) as(p *person, method, target, body string, headers ...string) answer {
	f.t.Helper()
	return f.send(f.request(method, target, body, append(bySession(p), headers...)...))
}

func upload(p string) string { return "/api/v1/files?path=" + url.QueryEscape(p) }

// freecad is a design that links to others.
func freecad(t *testing.T, links ...string) string {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create("Document.xml")
	require.NoError(t, err)
	_, _ = io.WriteString(w, "<Document>")
	for _, l := range links {
		_, _ = io.WriteString(w, `<XLink file="`+l+`" name="Body"/>`)
	}
	_, _ = io.WriteString(w, "</Document>")
	require.NoError(t, z.Close())
	return b.String()
}

// bodies are what the fake converter finds in every design. FreeCAD names a link after the linked part.
var bodies = []convert.Body{
	{Name: "Body", Label: "Lid", Kind: "body", Visible: true},
	{Name: "Hidden_spring", Label: "Hidden spring", Kind: "link", Visible: true},
	{Name: "Spare", Label: "Spare", Kind: "body"},
	{Name: "Box", Label: "Box", Kind: "solid"},
}

// fakeConverter makes a triangle of everything, but fails with a telling text for what contains "BAD".
func fakeConverter(context.Context) (io.ReadWriteCloser, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		r := bufio.NewReader(server)
		for {
			var size uint32
			if binary.Read(r, binary.BigEndian, &size) != nil {
				return
			}
			h := make([]byte, size)
			_, _ = io.ReadFull(r, h)
			var length uint64
			var req struct {
				ID, Op string
				Bodies []any
			}
			if binary.Read(r, binary.BigEndian, &length) != nil || json.Unmarshal(h, &req) != nil || req.Op == "end" {
				return
			}
			content := make([]byte, length)
			if _, err := io.ReadFull(r, content); err != nil {
				return
			}
			reply, data := map[string]any{"id": req.ID, "bodies": bodies}, triangle()
			if req.Op == "3mf" {
				reply, data = map[string]any{"id": req.ID}, model(req.Bodies)
			}
			if bytes.Contains(content, []byte("BAD")) {
				reply, data = map[string]any{"id": req.ID, "reason": "failed", "detail": "SECRET of the design"}, nil
			}
			h, _ = json.Marshal(reply)
			b := binary.BigEndian.AppendUint32(nil, uint32(len(h)))
			b = append(b, h...)
			b = binary.BigEndian.AppendUint64(b, uint64(len(data)))
			if _, err := server.Write(append(b, data...)); err != nil {
				return
			}
		}
	}()
	return client, nil
}

// model is a 3MF as converter/job.py makes it, with the bodies' own labels unless the request has others.
func model(chosen []any) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	_, _ = z.Create("[Content_Types].xml")
	w, _ := z.Create("3D/3dmodel.model")
	for _, c := range chosen {
		label := ""
		if other, ok := c.(map[string]any); ok {
			label = other["label"].(string)
		}
		for _, have := range bodies {
			if have.Name == c {
				label = have.Label
			}
		}
		_, _ = io.WriteString(w, `<object name="`+label+`"/>`)
	}
	_ = z.Close()
	return b.Bytes()
}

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

func (s *slots) count(account string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used[account]
}
