package bambuddy

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const key = "bb_secret-key"

// fake is as much of Bambuddy 1.4.1 as is used here.
type fake struct {
	status int    // if not 0, it refuses everything with this
	answer string // if not "", all that it answers

	folder, name, content string // of the last upload
	length                int64
	requests              int
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.requests++
	reply := func(status int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
	switch {
	case f.status != 0:
		w.Header().Set("Location", "/elsewhere")
		reply(f.status, `{"detail":"SECRET of Bambuddy"}`)
	case r.Header.Get("X-API-Key") != key:
		reply(401, `{"detail":"Invalid API key"}`)
	case f.answer != "":
		reply(200, f.answer)
	case r.Method == "GET" && r.URL.Path == "/base/api/v1/library/folders":
		reply(200, `[{"id":3,"name":"Parts","parent_id":null,"can_write":true,"children":[{"id":7,"name":"Lids","can_write":true,"children":[]},
			{"id":8,"name":"Not mine","can_write":false,"children":[]}]},{"id":4,"name":"Disk","can_write":true,"external_readonly":true},{"id":5,"name":"Old version"}]`)
	case r.Method == "POST" && r.URL.Path == "/base/api/v1/library/files":
		f.length = r.ContentLength
		file, header, err := r.FormFile("file")
		if err != nil {
			reply(422, `{"detail":"no file"}`)
			return
		}
		b, _ := io.ReadAll(file)
		f.folder, f.name, f.content = r.URL.RawQuery, header.Filename, string(b)
		if f.folder == "folder_id=99" {
			reply(404, `{"detail":"Folder not found"}`)
			return
		}
		reply(200, `{"id":42,"filename":"x","metadata":{}}`)
	default:
		reply(404, `{"detail":"Not Found"}`)
	}
}

func start(t *testing.T, h http.Handler) *Client {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	base, err := url.Parse(s.URL + "/base")
	require.NoError(t, err)
	return &Client{Base: base}
}

func upload(c *Client, key string, folder *int, name string) (int, error) {
	return c.Upload(context.Background(), key, folder, name, strings.NewReader("PK content"), 10)
}

func TestUpload(t *testing.T) {
	f := &fake{}
	c := start(t, f)
	id, err := upload(c, key, nil, `Tür "1".3mf`)
	require.NoError(t, err)
	assert.Equal(t, 42, id)
	assert.Equal(t, fake{name: "Tür _1_.3mf", content: "PK content", length: f.length, requests: 1}, *f, "Bambuddy takes no such name")
	assert.Positive(t, f.length, "not in chunks")
	folder := 7
	_, err = upload(c, key, &folder, "a<b>c:d/e\\f|g?h*i\n.3mf")
	require.NoError(t, err)
	assert.Equal(t, "folder_id=7", f.folder)
	assert.Equal(t, "a_b_c_d_e_f_g_h_i_.3mf", f.name)
	folder = 99
	_, err = upload(c, key, &folder, "x.3mf")
	assert.ErrorIs(t, err, ErrFolder)
}

func TestFolders(t *testing.T) {
	c := start(t, &fake{})
	folders, err := c.Folders(t.Context(), key)
	require.NoError(t, err)
	assert.Equal(t, []Folder{{3, "Parts"}, {7, "Parts/Lids"}, {5, "Old version"}}, folders)
}

// Each folder's path repeats those above it, so a small answer could become a huge list.
func TestTooManyFolders(t *testing.T) {
	chain := func(depth, name int) string {
		return strings.Repeat(`[{"id":1,"can_write":false,"name":"`+strings.Repeat("x", name)+`","children":`, depth) + "[]" + strings.Repeat("}]", depth)
	}
	wide := func(n int) string { return "[" + strings.Repeat(`{"id":1,"name":"x"},`, n-1) + `{"id":1,"name":"x"}]` }
	folders := func(answer string) ([]Folder, error) {
		require.Less(t, len(answer), maxAnswer)
		return start(t, &fake{answer: answer}).Folders(t.Context(), key)
	}
	for name, answer := range map[string]string{
		"deep, with long names": chain(3000, 1000),
		"long names":            chain(maxDepth, 5000),
		"deep":                  chain(maxDepth+1, 1),
		"many":                  wide(maxFolders + 1),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		got, err := folders(answer)
		runtime.ReadMemStats(&after)
		assert.ErrorIs(t, err, ErrFailed, name)
		assert.ErrorContains(t, err, "too many", name)
		assert.Empty(t, got, name)
		assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(100<<20), name)
	}
	_, err := folders(chain(maxDepth, 100))
	assert.NoError(t, err)
	got, err := folders(wide(maxFolders))
	assert.NoError(t, err)
	assert.Len(t, got, maxFolders)
}

func TestRefusals(t *testing.T) {
	for status, want := range map[int]error{401: ErrKey, 403: ErrRights, 301: ErrFailed, 302: ErrFailed, 307: ErrFailed, 308: ErrFailed, 404: ErrFailed, 413: ErrFailed, 500: ErrFailed} {
		f := &fake{status: status}
		c := start(t, f)
		_, err := upload(c, key, nil, "x.3mf")
		_, err2 := c.Folders(t.Context(), key)
		for _, err := range []error{err, err2} {
			assert.ErrorIs(t, err, want, status)
			assert.NotContains(t, err.Error(), "SECRET")
			assert.NotContains(t, err.Error(), key)
		}
		assert.Equal(t, 2, f.requests, "it does not follow or repeat: %d", status)
	}
	c := start(t, &fake{})
	_, err := upload(c, "bb_wrong", nil, "x.3mf")
	assert.ErrorIs(t, err, ErrKey)
}

func TestOddAnswers(t *testing.T) {
	for name, answer := range map[string]string{
		"no JSON":   "SECRET <html>",
		"no id":     `{"SECRET":1}`,
		"id 0":      `{"id":0,"x":"SECRET"}`,
		"id -1":     `{"id":-1}`,
		"folder 0":  `[{"id":1,"name":"a","children":[{"id":0,"name":"SECRET"}]}]`,
		"folder -1": `[{"id":-1,"name":"SECRET"}]`,
		"no name":   `[{"id":1,"name":""}]`,
		"too large": `{"id":1,"x":"` + strings.Repeat("SECRET", maxAnswer/6) + `"}`,
		"deep":      strings.Repeat(`[{"id":1,"name":"SECRET","children":`, 20000),
	} {
		c := start(t, &fake{answer: answer})
		_, err := upload(c, key, nil, "x.3mf")
		_, err2 := c.Folders(t.Context(), key)
		for _, err := range []error{err, err2} {
			assert.ErrorIs(t, err, ErrFailed, name)
			assert.NotContains(t, err.Error(), "SECRET", name)
		}
	}
	// What is no HTTP at all is quoted by Go's own error.
	c := start(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		_, _ = io.WriteString(conn, "SECRET\r\n\r\n")
		_ = conn.Close()
	}))
	_, err := c.Folders(t.Context(), key)
	assert.ErrorIs(t, err, ErrFailed)
	assert.NotContains(t, err.Error(), "SECRET")
}

func TestSilence(t *testing.T) {
	stop := make(chan struct{})
	c := start(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-stop
	}))
	defer close(stop)
	c.limit = 50 * time.Millisecond
	begin := time.Now()
	_, err := upload(c, key, nil, "x.3mf")
	assert.ErrorIs(t, err, ErrFailed)
	assert.ErrorContains(t, err, "took too long. "+maybe)
	_, err = c.Folders(t.Context(), key)
	assert.ErrorIs(t, err, ErrFailed)
	assert.NotContains(t, err.Error(), maybe)
	assert.Less(t, time.Since(begin), 5*time.Second)
}

const maybe = "The file may have arrived all the same"

// Only when it is unknown whether the file has arrived is the person told to look.
func TestMayHaveArrived(t *testing.T) {
	for name, c := range map[string]*Client{
		"broken off": start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			conn, _, _ := w.(http.Hijacker).Hijack()
			_ = conn.Close()
		})),
		"answer cut short": start(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"id":`)
		})),
		"nonsense": start(t, &fake{answer: "{}"}),
		"a proxy":  start(t, &fake{status: 504}),
	} {
		_, err := upload(c, key, nil, "x.3mf")
		assert.ErrorIs(t, err, ErrFailed, name)
		assert.ErrorContains(t, err, maybe, name)
	}
	gone := httptest.NewServer(nil)
	gone.Close()
	nobody, err := Parse(gone.URL)
	require.NoError(t, err)
	for name, c := range map[string]*Client{"nobody there": nobody, "refused": start(t, &fake{status: 413}), "no key": start(t, &fake{status: 401})} {
		_, err := upload(c, key, nil, "x.3mf")
		require.Error(t, err, name)
		assert.NotContains(t, err.Error(), maybe, name)
	}
}

func TestShortFile(t *testing.T) {
	c := start(t, &fake{})
	_, err := c.Upload(t.Context(), key, nil, "x.3mf", bytes.NewReader(nil), 10)
	assert.ErrorIs(t, err, ErrFailed)
}

func TestParse(t *testing.T) {
	c, err := Parse("https://prints.example.org/base/")
	require.NoError(t, err)
	assert.Equal(t, "https://prints.example.org/base/api/v1/x", c.Base.JoinPath("api/v1/x").String())
	for _, bad := range []string{"", "prints.example.org", "ftp://x", "http://", "http://ann:SECRET@x", "http://x/?a=SECRET", "http://x/#a", "http://x:SECRET/", "%"} {
		_, err := Parse(bad)
		require.Error(t, err, bad)
		assert.NotContains(t, err.Error(), "SECRET")
	}
}

func TestCheckKey(t *testing.T) {
	assert.NoError(t, CheckKey(key))
	for _, bad := range []string{"", "a b", "a\nb", "ü", strings.Repeat("x", 201)} {
		assert.Error(t, CheckKey(bad), bad)
	}
}

func TestPrivate(t *testing.T) {
	for address, want := range map[string]bool{
		"https://print.example.org": true, "http://localhost:8000": true, "http://127.0.0.1:8000": true, "http://[::1]:8000": true,
		"http://print.example.org": false, "http://192.168.1.4:8000": false, "http://localhost.example.org": false,
	} {
		c, err := Parse(address)
		require.NoError(t, err)
		assert.Equal(t, want, c.Private(), address)
	}
}
