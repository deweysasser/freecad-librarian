package web

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/deweysasser/freecad-librarian/internal/auth"
	"github.com/deweysasser/freecad-librarian/internal/library"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

func cond(ifMatch string) library.Condition { return library.Condition{IfMatch: ifMatch} }

// documentedErrors gives the codes that the document names for each route, and under "" those that it
// explains, and under "any" those that every route can give.
func documentedErrors(t *testing.T) map[string][]string {
	t.Helper()
	codes, err := readErrors()
	require.NoError(t, err)
	return codes
}

// readErrors reads the document once, as every refusal in every test is looked up in it.
var readErrors = sync.OnceValues(func() (map[string][]string, error) {
	var doc struct {
		Paths    map[string]map[string]yaml.Node
		Explains map[string]string `yaml:"x-errors"`
		Any      []string          `yaml:"x-error-codes"`
	}
	if err := yaml.Unmarshal(document, &doc); err != nil {
		return nil, err
	}
	codes := map[string][]string{"": slices.Collect(maps.Keys(doc.Explains)), "any": doc.Any}
	for p, methods := range doc.Paths {
		for m, node := range methods {
			if m == "parameters" {
				continue
			}
			var op struct {
				Codes []string `yaml:"x-error-codes"`
			}
			if err := node.Decode(&op); err != nil {
				return nil, err
			}
			codes[strings.ToUpper(m)+" "+p] = op.Codes
		}
	}
	return codes, nil
})

// checkError fails the test if the document does not say that this route can give this error.
func (f *fixture) checkError(r *http.Request, a answer) {
	f.t.Helper()
	var e struct{ Error string }
	if a.StatusCode < 400 || a.Header.Get("Content-Type") != "application/json" || json.Unmarshal([]byte(a.body), &e) != nil {
		return
	}
	mux := http.NewServeMux()
	for _, route := range f.routes() {
		mux.HandleFunc(route.Pattern, route.Handle)
	}
	_, pattern := mux.Handler(r)
	if pattern == "" { // no route at all
		assert.Equal(f.t, "not_found", e.Error)
		return
	}
	codes := documentedErrors(f.t)
	named, ok := codes[strings.ReplaceAll(pattern, "...}", "}")]
	if !ok { // TestDocument tells of that
		return
	}
	assert.Contains(f.t, slices.Concat(codes["any"], named), e.Error, "openapi.yaml does not name this for %s", pattern)
}

func TestDocument(t *testing.T) {
	var documented, routed []string
	codes := documentedErrors(t)
	for route, named := range codes {
		assert.Subset(t, codes[""], named, "%s has codes that x-errors does not explain", route)
		if strings.Contains(route, " ") {
			documented = append(documented, route)
		}
	}
	for _, r := range newFixture(t).routes() {
		if r.Pattern == "GET /{$}" || strings.HasPrefix(r.Pattern, "GET /static/") {
			continue // the page is not part of the API
		}
		routed = append(routed, strings.ReplaceAll(r.Pattern, "...}", "}"))
	}
	assert.ElementsMatch(t, documented, routed)
}

func TestDownload(t *testing.T) {
	f := newFixture(t)
	const name = "Tür #1 & 50%.FCStd"
	f.put(f.ann, "Regal/"+name, "content")
	f.put(f.ann, "Regal/Plain v1.FCStd", "")
	f.index(f.ann)
	d := f.design(f.ann, "Tür #1 & 50%")
	target := "/api/v1/files/" + d.Current.ID
	r := f.as(f.ann, "GET", target, "")
	assert.Equal(t, 200, r.StatusCode)
	assert.Equal(t, "content", r.body)
	assert.EqualValues(t, 7, r.ContentLength)
	etag := r.Header.Get("ETag")
	assert.Equal(t, `"`+sha("content")+`"`, etag)
	assert.Equal(t, "attachment; filename*=utf-8''T%C3%BCr%20#1%20&%2050%25.FCStd", r.Header.Get("Content-Disposition"))
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Disposition"))
	require.NoError(t, err)
	assert.Equal(t, name, params["filename"])
	assert.Equal(t, "nosniff", r.Header.Get("X-Content-Type-Options"))
	assert.Equal(t, "default-src 'self'", r.Header.Get("Content-Security-Policy"))
	assert.Equal(t, "private, no-cache", r.Header.Get("Cache-Control"))

	r = f.as(f.ann, "GET", target, "", "If-None-Match", etag)
	assert.Equal(t, 304, r.StatusCode)
	assert.Empty(t, r.body)
	r = f.as(f.ann, "HEAD", target, "")
	assert.Equal(t, 200, r.StatusCode)
	assert.EqualValues(t, 7, r.ContentLength)
	// Each request reads the whole file, so a part would cost as much as all of it.
	assert.Equal(t, "content", f.as(f.ann, "GET", target, "", "Range", "bytes=1-2").body)
	r = f.as(f.ann, "GET", "/api/v1/files/"+f.design(f.ann, "Plain").Current.ID, "")
	assert.Equal(t, `attachment; filename="Plain v1.FCStd"`, r.Header.Get("Content-Disposition"))
	assert.Equal(t, 200, r.StatusCode)
}

// Something writes into the file, and not over it, while it is sent.
func TestFileThatChangesWhileItIsSent(t *testing.T) {
	name := filepath.Join(t.TempDir(), "x")
	require.NoError(t, os.WriteFile(name, []byte("shared"), 0o644))
	require.NoError(t, os.Chtimes(name, time.Unix(1, 0), time.Unix(1, 0)))
	open, err := os.Open(name)
	require.NoError(t, err)
	defer open.Close()
	s, err := verified(open, sha("shared"))
	require.NoError(t, err)
	b := make([]byte, 2)
	_, err = io.ReadFull(s, b)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(name, []byte("secret"), 0o644))
	n, err := s.Read(b)
	assert.Error(t, err)
	assert.Zero(t, n)
	_, err = verified(open, sha("shared"))
	assert.Error(t, err)
}

// A program can set back the time of a file that it writes into, but not the time of that.
func TestFileThatChangesInSecret(t *testing.T) {
	name, then := filepath.Join(t.TempDir(), "x"), time.Unix(1, 0)
	require.NoError(t, os.WriteFile(name, []byte("shared"), 0o644))
	require.NoError(t, os.Chtimes(name, then, then))
	open, err := os.Open(name)
	require.NoError(t, err)
	defer open.Close()
	s, err := verified(open, sha("shared"))
	require.NoError(t, err)
	time.Sleep(20 * time.Millisecond) // the clock of a file system has steps
	require.NoError(t, os.WriteFile(name, []byte("secret"), 0o644))
	require.NoError(t, os.Chtimes(name, then, then))
	n, err := s.Read(make([]byte, 6))
	assert.ErrorIs(t, err, errChanged)
	assert.Zero(t, n)
}

func TestTooManyDownloads(t *testing.T) {
	f, private, _ := newAccess(t)
	a := private()
	targets := []string{"/api/v1/files/" + a.file, "/api/v1/replaced/" + a.replaced}
	for range 2 * maxDownloads {
		for _, target := range targets {
			assert.Equal(t, 200, f.as(f.ann, "GET", target, "").StatusCode, "one after another")
		}
	}
	for range maxDownloads {
		require.True(t, f.downloads.take(f.ann.ID))
	}
	for _, target := range targets {
		r := f.as(f.ann, "GET", target, "")
		assert.Equal(t, 429, r.StatusCode)
		assert.Equal(t, "too_many", r.code())
		assert.NotEmpty(t, r.Header.Get("Retry-After"))
	}
	assert.Equal(t, 200, f.as(f.ann, "GET", targets[0]+"/thumbnail", "").StatusCode, "a page shows many of these")
	assert.Equal(t, 200, f.as(f.ann, "GET", targets[0]+"/mesh", "").StatusCode)
	assert.Equal(t, 404, f.as(f.bob, "GET", targets[0], "").StatusCode)
	assert.Equal(t, maxDownloads, f.downloads.count(f.ann.ID))
}

// slowly notes each piece that is written, and when it would have had to arrive.
type slowly struct {
	recorder
	pieces    []int
	deadlines int
}

func (s *slowly) SetWriteDeadline(time.Time) error { s.deadlines++; return nil }
func (s *slowly) Write(p []byte) (int, error) {
	s.pieces = append(s.pieces, len(p))
	return s.recorder.Write(p)
}

// The time that a client has is for a piece, not for a whole long list.
func TestLongAnswerIsSentInPieces(t *testing.T) {
	w := &slowly{recorder: recorder{header: http.Header{}}}
	long := strings.Repeat("x", 1_000_000)
	reply(&response{ResponseWriter: w, control: http.NewResponseController(w), patience: time.Second}, 200, long)
	assert.Equal(t, len(long)+3, w.body.Len())
	assert.LessOrEqual(t, slices.Max(w.pieces), 32<<10)
	assert.GreaterOrEqual(t, w.deadlines, len(w.pieces))
}

func TestPreview(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "Jar v1.FCStd", freecad(t, "Lid.FCStd"))
	f.put(f.ann, "Lid.FCStd", freecad(t))
	f.put(f.ann, "Jar v1.stl", "x")
	f.index(f.ann)
	jar := f.design(f.ann, "Jar")
	target := "/api/v1/files/" + jar.Current.ID
	r := f.as(f.ann, "GET", target+"/mesh", "")
	assert.Equal(t, 409, r.StatusCode)
	assert.Equal(t, "not_ready", r.code())
	f.convert()
	require.Eventually(t, func() bool { return f.queue.State(jar.Current).Status == "ready" }, 20*time.Second, 5*time.Millisecond)

	r = f.as(f.ann, "GET", target+"/thumbnail", "")
	assert.Equal(t, 200, r.StatusCode)
	assert.Equal(t, "image/png", r.Header.Get("Content-Type"))
	assert.True(t, strings.HasPrefix(r.body, "\x89PNG"))
	assert.Equal(t, `"`+sha(r.body)+`"`, r.Header.Get("ETag"), "of the picture, as a linked file changes it")
	assert.Equal(t, 304, f.as(f.ann, "GET", target+"/thumbnail", "", "If-None-Match", r.Header.Get("ETag")).StatusCode)

	r = f.as(f.ann, "GET", target+"/mesh", "", "Accept-Encoding", "gzip")
	assert.Equal(t, "gzip", r.Header.Get("Content-Encoding"))
	z, err := gzip.NewReader(strings.NewReader(r.body))
	require.NoError(t, err)
	raw, err := io.ReadAll(z)
	require.NoError(t, err)
	assert.Equal(t, triangle(), raw)
	assert.Equal(t, "not_ready", f.as(f.ann, "GET", "/api/v1/files/"+jar.Exports[0].ID+"/mesh", "").code())
}

type designList struct {
	Designs []struct {
		ID, Owner, Folder, Name string
		Mine, Stale             bool
		Tags                    []string
		Versions                int
		Current                 struct {
			ID, Path, Version string
			Conversion        struct{ Status string }
		}
	}
	Total int
	Next  string
}

func TestSearch(t *testing.T) {
	f := newFixture(t)
	for i := range 5 {
		f.put(f.ann, fmt.Sprintf("racks/Rack %d v1.FCStd", i), fmt.Sprint(i))
	}
	f.put(f.ann, "Hook v2.FCStd", "h2")
	f.put(f.ann, "Hook v10.FCStd", "h10")
	f.put(f.bob, "Box.FCStd", "b")
	f.put(f.bob, "Bin.FCStd", "c")
	f.index(f.ann)
	f.index(f.bob)
	f.publish(f.bob, "Box")
	require.NoError(t, f.st.AddTag(t.Context(), f.ann.ID, f.design(f.ann, "Hook").ID, "home"))
	names := func(query string) (names []string) {
		var l designList
		f.as(f.ann, "GET", "/api/v1/designs?"+query, "").json(t, 200, &l)
		for _, d := range l.Designs {
			names = append(names, d.Name)
		}
		slices.Sort(names)
		assert.Equal(t, len(names), l.Total)
		return names
	}
	assert.Len(t, names(""), 7)
	assert.Equal(t, []string{"Box"}, names("scope=shared"))
	assert.Len(t, names("scope=mine"), 6)
	assert.Len(t, names("scope=mine,shared"), 7)
	assert.Equal(t, []string{"Hook"}, names("tag=home"))
	assert.Equal(t, []string{"Hook"}, names("tag=HOME&q=hoo"))
	assert.Empty(t, names("tag=home&tag=x"))
	assert.Len(t, names("tag="), 5)
	assert.Equal(t, []string{"Rack 3"}, names("q=rack+3&folder=racks"))
	assert.Equal(t, []string{"Box", "Hook"}, names("folder=."))
	for _, bad := range []string{"scope=all", "sort=x", "cursor=x", "limit=0", "limit=501", "limit=x", "tag=a+b", "q=" + strings.Repeat("a+", 21)} {
		r := f.as(f.ann, "GET", "/api/v1/designs?"+bad, "")
		assert.Equal(t, 400, r.StatusCode, bad)
		assert.Equal(t, "bad_query", r.code(), bad)
	}

	var all []string
	cursor, pages := "", 0
	for {
		var l designList
		f.as(f.ann, "GET", "/api/v1/designs?sort=name&limit=3&cursor="+cursor, "").json(t, 200, &l)
		assert.Equal(t, 7, l.Total)
		for _, d := range l.Designs {
			all = append(all, d.Name)
		}
		pages++
		if cursor = l.Next; cursor == "" {
			break
		}
	}
	assert.Equal(t, 3, pages)
	assert.Equal(t, []string{"Box", "Hook", "Rack 0", "Rack 1", "Rack 2", "Rack 3", "Rack 4"}, all)

	var l designList
	f.as(f.ann, "GET", "/api/v1/designs?q=hook", "").json(t, 200, &l)
	d := l.Designs[0]
	assert.Equal(t, "v10", d.Current.Version)
	assert.Equal(t, 2, d.Versions)
	assert.Equal(t, "waiting", d.Current.Conversion.Status)
	assert.True(t, d.Mine)
	assert.Equal(t, []string{"home"}, d.Tags)
}

func TestTagsAndFolders(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "a/Jar.FCStd", "1")
	f.put(f.ann, "b/Hook.FCStd", "2")
	f.put(f.ann, "Box.FCStd", "3")
	f.index(f.ann)
	jar := "/api/v1/designs/" + f.design(f.ann, "Jar").ID + "/tags/"
	var got struct{ Tags []string }
	for _, tag := range []string{"Rack", "room%2Fkitchen", "a/b", "%2E", "x:y"} {
		f.as(f.ann, "PUT", jar+tag, "").json(t, 200, &got)
	}
	assert.Equal(t, []string{".", "a/b", "rack", "room/kitchen", "x:y"}, got.Tags)
	for _, bad := range []string{"", "a%20b", "PUBL%C4%B0C", strings.Repeat("a", 51)} {
		assert.Equal(t, "bad_tag", f.as(f.ann, "PUT", jar+bad, "").code(), bad)
	}
	f.as(f.ann, "DELETE", jar+"RACK", "").json(t, 200, &got)
	assert.Equal(t, []string{".", "a/b", "room/kitchen", "x:y"}, got.Tags)

	type counts struct {
		Tags []struct {
			Tag   string
			Count int
		}
		Folders []struct {
			Folder string
			Count  int
		}
		Next string
	}
	var tags []string
	cursor := ""
	for {
		var c counts
		f.as(f.ann, "GET", "/api/v1/tags?limit=2&cursor="+cursor, "").json(t, 200, &c)
		assert.LessOrEqual(t, len(c.Tags), 2)
		for _, x := range c.Tags {
			tags = append(tags, fmt.Sprintf("%s=%d", x.Tag, x.Count))
		}
		if cursor = c.Next; cursor == "" {
			break
		}
	}
	assert.Equal(t, []string{"=2", ".=1", "a/b=1", "room/kitchen=1", "x:y=1"}, tags, "the empty one counts the untagged")
	var c counts
	f.as(f.ann, "GET", "/api/v1/folders?scope=mine", "").json(t, 200, &c)
	assert.Len(t, c.Folders, 3)
	assert.Equal(t, "bad_query", f.as(f.ann, "GET", "/api/v1/tags?cursor=%25", "").code())
	assert.Equal(t, "bad_query", f.as(f.ann, "GET", "/api/v1/folders?scope=x", "").code())

	// It has none of what others share, though Ann sees that.
	f.put(f.bob, "Pot.FCStd", "4")
	f.index(f.bob)
	f.publish(f.bob, "Pot")
	assert.Contains(t, f.as(f.ann, "GET", "/api/v1/designs?scope=shared", "").body, "Pot")
	r := f.as(f.ann, "GET", "/api/v1/tags/export", "")
	assert.JSONEq(t, `{"designs":[{"folder":"a","name":"Jar","tags":[".","a/b","room/kitchen","x:y"]}]}`, r.body)
	assert.Contains(t, r.Header.Get("Content-Disposition"), "attachment")
}

type sharingJSON struct {
	Public bool
	Files  []struct {
		Path            string
		Linked, Missing []string
	}
	Complete bool
}

func (s sharingJSON) paths() (p []string) {
	for _, f := range s.Files {
		p = append(p, f.Path)
	}
	return p
}

func TestSharing(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "rack/Rack v1.FCStd", freecad(t, "../parts/Foot.FCStd"))
	f.put(f.ann, "rack/Rack v2.FCStd", freecad(t, "../parts/Foot.FCStd", "Rack v1.FCStd", "gone.FCStd"))
	f.put(f.ann, "rack/Rack v2.stl", "x")
	f.put(f.ann, "elsewhere/Rack v2.stl", "y")
	f.put(f.ann, "parts/Foot.FCStd", freecad(t, "Screw.FCStd"))
	f.put(f.ann, "parts/Screw.FCStd", freecad(t))
	f.index(f.ann)
	id := f.design(f.ann, "Rack").ID
	want := []string{"rack/Rack v2.FCStd", "rack/Rack v1.FCStd", "rack/Rack v2.stl"}
	parts := func(s sharingJSON) {
		t.Helper()
		assert.True(t, s.Complete)
		assert.ElementsMatch(t, want, s.paths())
		for _, f := range s.Files {
			switch f.Path {
			case want[0]:
				assert.ElementsMatch(t, []string{"parts/Foot.FCStd", "parts/Screw.FCStd", "rack/Rack v1.FCStd"}, f.Linked)
				assert.Equal(t, []string{"rack/gone.FCStd"}, f.Missing)
			case want[1]:
				assert.ElementsMatch(t, []string{"parts/Foot.FCStd", "parts/Screw.FCStd"}, f.Linked)
				assert.Empty(t, f.Missing)
			default:
				assert.Empty(t, append(f.Linked, f.Missing...))
			}
		}
	}

	var before sharingJSON
	f.as(f.ann, "GET", "/api/v1/designs/"+id+"/sharing", "").json(t, 200, &before)
	assert.False(t, before.Public)
	parts(before)
	assert.Equal(t, 404, f.as(f.bob, "GET", "/api/v1/designs/"+id, "").StatusCode, "asking changes nothing")

	var after struct {
		Tags    []string
		Sharing sharingJSON
	}
	f.as(f.ann, "PUT", "/api/v1/designs/"+id+"/tags/Public", "").json(t, 200, &after)
	assert.Equal(t, []string{"public"}, after.Tags)
	assert.True(t, after.Sharing.Public)
	parts(after.Sharing)

	// What moves there later is not shared by itself, and the list says so.
	f.put(f.ann, "rack/Rack v3.FCStd", freecad(t, "Screw.FCStd"))
	f.put(f.ann, "other/Copy.FCStd", freecad(t, "Screw.FCStd"))
	f.index(f.ann)
	var d struct {
		Versions []struct {
			Path              string
			Shared, Shareable *bool
		}
	}
	f.as(f.ann, "GET", "/api/v1/designs/"+id, "").json(t, 200, &d)
	require.Len(t, d.Versions, 3)
	assert.False(t, *d.Versions[0].Shared)
	assert.True(t, *d.Versions[1].Shared)
	f.as(f.ann, "GET", "/api/v1/designs/"+id+"/sharing", "").json(t, 200, &before)
	assert.ElementsMatch(t, want, before.paths())
	theirs := f.as(f.bob, "GET", "/api/v1/designs/"+id, "")
	theirs.json(t, 200, &d)
	assert.Len(t, d.Versions, 2)
	for _, private := range []string{"shareable", "shared", "v3", "parts/", "elsewhere"} {
		assert.NotContains(t, theirs.body, private)
	}
	f.as(f.ann, "DELETE", "/api/v1/designs/"+id+"/tags/public", "").json(t, 200, &after)
	assert.Equal(t, 404, f.as(f.bob, "GET", "/api/v1/designs/"+id, "").StatusCode)
}

// A design is shared only with the list that its owner has seen, if they say which that was.
func TestShareOnlyWhatWasListed(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "Rack.FCStd", freecad(t, "Foot.FCStd"))
	f.index(f.ann)
	target := "/api/v1/designs/" + f.design(f.ann, "Rack").ID
	look := func() string {
		t.Helper()
		r := f.as(f.ann, "GET", target+"/sharing", "")
		require.Equal(t, 200, r.StatusCode)
		require.Regexp(t, quotedSHA, r.Header.Get("ETag"))
		return r.Header.Get("ETag")
	}
	share := func(etag string) answer { return f.as(f.ann, "PUT", target+"/tags/public", "", "If-Match", etag) }
	seen := look()
	assert.Equal(t, seen, look())
	for i, change := range []func(){
		func() { f.put(f.ann, "Foot.FCStd", freecad(t)) }, // a missing part turns up
		func() { f.put(f.ann, "Foot.FCStd", freecad(t, "Screw.FCStd")) },
		func() { f.put(f.ann, "Rack.stl", "x") },
		func() { f.put(f.ann, "Rack.stl", "y") },
		func() { f.put(f.ann, "Foot.FCStd", "not a zip") }, // now the list may lack something
	} {
		change()
		f.index(f.ann)
		r := share(seen)
		assert.Equal(t, 412, r.StatusCode, i)
		assert.Equal(t, "changed", r.code())
		assert.Equal(t, 404, f.as(f.bob, "GET", target, "").StatusCode)
		seen = look()
	}
	for _, bad := range []string{"*", "x", `W/` + seen} {
		assert.Equal(t, "bad_query", share(bad).code())
	}
	assert.Equal(t, "bad_query", f.as(f.ann, "PUT", target+"/tags/x", "", "If-Match", seen).code())

	// The index moves on after the list is made: the last look is in the same step as the change.
	old := f.design(f.ann, "Rack")
	f.put(f.ann, "Rack v2.FCStd", freecad(t))
	f.index(f.ann)
	list, err := f.sharingOf(t.Context(), old)
	require.NoError(t, err)
	r := f.request("PUT", "/", "", "If-Match", `"`+list.etag()+`"`)
	r.SetPathValue("tag", "public")
	w := httptest.NewRecorder()
	f.addTag(w, r.WithContext(context.WithValue(t.Context(), askKey{}, ask{who: auth.Who{Account: f.ann.Account}, mine: true, design: &old})))
	assert.Equal(t, 412, w.Code)
	assert.Equal(t, 404, f.as(f.bob, "GET", target, "").StatusCode)

	assert.Equal(t, 200, share(look()).StatusCode)
	assert.Equal(t, 200, f.as(f.bob, "GET", target, "").StatusCode)
	assert.Equal(t, 200, share(look()).StatusCode, "again")

	whole := sharing{Complete: true}
	assert.NotEqual(t, whole.etag(), sharing{}.etag(), "that a list may lack something is a part of it")
}

// A list that may lack something says so.
func TestSharingOfWhatCannotBeRead(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "Broken.FCStd", "no zip file")
	f.put(f.ann, "Rack.FCStd", freecad(t, "Broken.FCStd"))
	f.put(f.ann, "Fine.FCStd", freecad(t, "gone.FCStd"))
	f.index(f.ann)
	for name, want := range map[string]bool{"Broken": false, "Rack": false, "Fine": true} {
		var s sharingJSON
		f.as(f.ann, "GET", "/api/v1/designs/"+f.design(f.ann, name).ID+"/sharing", "").json(t, 200, &s)
		assert.Equal(t, want, s.Complete, name)
		require.Len(t, s.Files, 1)
		if name == "Rack" {
			assert.Equal(t, []string{"Broken.FCStd"}, s.Files[0].Linked)
		}
	}
}

// The list of what is shared comes from the index, and once it is shared nothing takes that list away.
func TestSharingWithoutTheFolder(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "Jar v1.FCStd", freecad(t, "Foot.FCStd"))
	f.put(f.ann, "Foot.FCStd", freecad(t))
	f.index(f.ann)
	id := f.design(f.ann, "Jar").ID
	target := "/api/v1/designs/" + id + "/tags/public"
	folder := filepath.Join(f.root, "ann")
	require.NoError(t, os.Rename(folder, folder+".away"))
	r := f.as(f.ann, "PUT", target, "")
	assert.Equal(t, 200, r.StatusCode, "the index knows the links")
	assert.Contains(t, r.body, `"linked":["Foot.FCStd"]`)
	assert.Equal(t, 200, f.as(f.ann, "PUT", "/api/v1/designs/"+id+"/tags/x", "").StatusCode)
	assert.Equal(t, 200, f.as(f.ann, "DELETE", target, "").StatusCode)
	require.NoError(t, os.Rename(folder+".away", folder))

	// Here it all goes away in the middle: first the folder, then the design too.
	for _, gone := range []func(){
		func() { require.NoError(t, os.Rename(folder, folder+".away")) },
		func() { _, err := f.st.Replace(t.Context(), f.ann.ID, nil); require.NoError(t, err) },
	} {
		d := f.design(f.ann, "Jar")
		r := httptest.NewRequest("PUT", target, nil)
		r.SetPathValue("tag", "Public")
		r = r.WithContext(context.WithValue(r.Context(), askKey{}, ask{who: auth.Who{Account: f.ann.Account}, mine: true, design: &d}))
		w := httptest.NewRecorder()
		f.changeTag(w, r, func(ctx context.Context, account, design, tag string) error {
			defer gone()
			return f.st.AddTag(ctx, account, design, tag)
		})
		var after struct {
			Tags    []string
			Sharing sharingJSON
		}
		answer{w.Result(), w.Body.String()}.json(t, 200, &after)
		assert.Equal(t, []string{"public", "x"}, after.Tags)
		assert.True(t, after.Sharing.Public)
		require.Len(t, after.Sharing.Files, 1)
		assert.Equal(t, []string{"Foot.FCStd"}, after.Sharing.Files[0].Linked)
		if _, err := os.Stat(folder); err != nil {
			require.NoError(t, os.Rename(folder+".away", folder))
		}
	}
}

func TestUploads(t *testing.T) {
	f := newFixture(t)
	var saved struct{ Path, SHA256 string }
	put := func(target, body string, headers ...string) answer {
		return f.as(f.ann, "PUT", target, body, headers...)
	}
	r := put(upload("new/Tür #1 & 50%.FCStd"), "1")
	r.json(t, 201, &saved)
	assert.Equal(t, "new/Tür #1 & 50%.FCStd", saved.Path)
	assert.Equal(t, sha("1"), saved.SHA256)
	assert.Equal(t, `"`+sha("1")+`"`, r.Header.Get("ETag"))
	put(upload("Jar v5.FCStd"), "5").json(t, 201, &saved)

	for _, c := range []struct {
		target, body string
		headers      []string
		status       int
		code         string
	}{
		{upload("Jar v5.FCStd"), "6", nil, 409, "exists"},
		{upload("Jar v5.FCStd"), "6", []string{"If-Match", `"` + sha("x") + `"`}, 412, "changed"},
		{upload("Jar v5.FCStd"), "6", []string{"If-Match", "*"}, 400, "bad_query"},
		{upload("Jar v5.FCStd"), "6", []string{"If-Match", ""}, 400, "bad_query"},
		{upload("Jar v5.FCStd"), "6", []string{"If-Match", `W/"` + sha("5") + `"`}, 400, "bad_query"},
		{upload("Jar v5.FCStd") + "&as=next-version", "6", []string{"If-Match", `"` + sha("5") + `"`}, 400, "bad_query"},
		{upload("Jar v5.FCStd") + "&as=x", "6", nil, 400, "bad_query"},
		{upload("../bob/Jar.FCStd"), "6", nil, 400, "bad_path"},
		{upload("Jar.exe"), "6", nil, 400, "bad_path"},
		{"/api/v1/files", "6", nil, 400, "bad_path"},
	} {
		r := put(c.target, c.body, c.headers...)
		assert.Equal(t, c.status, r.StatusCode, "%s %v", c.target, c.headers)
		assert.Equal(t, c.code, r.code(), "%s %v", c.target, c.headers)
	}
	b, err := os.ReadFile(filepath.Join(f.root, "ann", "Jar v5.FCStd"))
	require.NoError(t, err)
	assert.Equal(t, "5", string(b))

	// Who is refused is told what is there, whatever its case and even if it belongs to no design.
	put(upload("Alone.stl"), "alone").json(t, 201, &saved)
	var now struct{ There struct{ SHA256 string } }
	put(upload("Alone.stl"), "6", "If-Match", `"`+sha("x")+`"`).json(t, 412, &now)
	assert.Equal(t, sha("alone"), now.There.SHA256)
	for target, there := range map[string][2]string{"Jar v5.FCStd": {"Jar v5.FCStd", "5"}, "jar V5.fcstd": {"Jar v5.FCStd", "5"}, "alone.STL": {"Alone.stl", "alone"}} {
		var no struct {
			Error string
			There struct {
				Path, SHA256 string
				Size         int
				Modified     time.Time
			}
		}
		put(upload(target), "6").json(t, 409, &no)
		assert.Equal(t, "exists", no.Error)
		assert.Equal(t, there[0], no.There.Path)
		assert.Equal(t, sha(there[1]), no.There.SHA256)
		assert.Equal(t, len(there[1]), no.There.Size)
		assert.WithinDuration(t, time.Now(), no.There.Modified, time.Minute)
	}

	put(upload("Jar v5.FCStd"), "6", "If-Match", `"`+sha("5")+`"`).json(t, 200, &saved)
	put(upload("Jar v5.FCStd")+"&as=next-version", "7").json(t, 201, &saved)
	assert.Equal(t, "Jar v6.FCStd", saved.Path)

	var kept struct {
		Files []struct {
			ID, Path string
			Size     int
		}
	}
	f.as(f.ann, "GET", "/api/v1/replaced", "").json(t, 200, &kept)
	require.Len(t, kept.Files, 1)
	r = f.as(f.ann, "GET", "/api/v1/replaced/"+kept.Files[0].ID, "")
	assert.Equal(t, "5", r.body)
	assert.Equal(t, `attachment; filename="Jar v5.FCStd"`, r.Header.Get("Content-Disposition"))

	require.NoError(t, f.st.LinkAccounts(t.Context(), []store.Link{{Issuer: issuer, Subject: "ann", Dir: "ann", ReadOnly: true}}))
	r = put(upload("x.FCStd"), "1")
	assert.Equal(t, 403, r.StatusCode)
	assert.Equal(t, "read_only", r.code())
}

// A program that says how much it sends is refused before it does.
func TestLargeUpload(t *testing.T) {
	f := newFixture(t)
	conn, err := net.Dial("tcp", strings.TrimPrefix(f.url, "http://"))
	require.NoError(t, err)
	defer conn.Close()
	fmt.Fprintf(conn, "PUT %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n\r\n", upload("x.FCStd"), f.ann.write, 200<<20+1)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	assert.Equal(t, 413, resp.StatusCode)
}

// Slow uploads must not take all there is, and one that stands still ends.
func TestStalledUploads(t *testing.T) {
	f := newFixture(t)
	f.patience = 500 * time.Millisecond
	var conns []net.Conn
	for i := range maxUploads {
		conn, err := net.Dial("tcp", strings.TrimPrefix(f.url, "http://"))
		require.NoError(t, err)
		defer conn.Close()
		require.NoError(t, conn.SetDeadline(time.Now().Add(20*time.Second)))
		fmt.Fprintf(conn, "PUT %s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: 10\r\n\r\nhalf", upload(fmt.Sprintf("x%d.FCStd", i)), f.ann.write)
		conns = append(conns, conn)
	}
	require.Eventually(t, func() bool { return f.uploads.count(f.ann.ID) == maxUploads }, 5*time.Second, time.Millisecond)
	r := f.as(f.ann, "PUT", upload("y.FCStd"), "1")
	assert.Equal(t, 429, r.StatusCode)
	assert.Equal(t, "too_many", r.code())
	assert.NotEmpty(t, r.Header.Get("Retry-After"))
	assert.Equal(t, 201, f.as(f.bob, "PUT", upload("y.FCStd"), "1").StatusCode, "each person apart")

	resp, err := http.ReadResponse(bufio.NewReader(conns[0]), nil)
	require.NoError(t, err)
	assert.Equal(t, 400, resp.StatusCode)
	assert.Eventually(t, func() bool { return f.uploads.count(f.ann.ID) == 0 }, 5*time.Second, time.Millisecond)
	assert.Equal(t, 201, f.as(f.ann, "PUT", upload("y.FCStd"), "1").StatusCode)
	left, err := os.ReadDir(filepath.Join(f.root, "ann"))
	require.NoError(t, err)
	assert.Len(t, left, 1)
}

func TestTokens(t *testing.T) {
	f := newFixture(t)
	var made struct{ Token string }
	f.as(f.ann, "POST", "/api/v1/tokens", `{"name":"Laptop","write":true,"expires":"`+time.Now().AddDate(1, 0, 0).Format(time.RFC3339)+`"}`).json(t, 201, &made)
	assert.Equal(t, 200, f.send(f.request("GET", "/api/v1/me", "", byToken(made.Token)...)).StatusCode)
	r := f.as(f.ann, "GET", "/api/v1/tokens?limit=2", "")
	assert.NotContains(t, r.body, made.Token)
	var list struct {
		Tokens []struct {
			ID, Name      string
			Write         bool
			Expires, Used *time.Time
		}
		Next string
	}
	r.json(t, 200, &list)
	require.Len(t, list.Tokens, 2)
	assert.Equal(t, "Laptop", list.Tokens[0].Name)
	assert.True(t, list.Tokens[0].Write)
	assert.NotNil(t, list.Tokens[0].Expires)
	assert.NotNil(t, list.Tokens[0].Used)
	assert.Nil(t, list.Tokens[1].Expires)
	laptop := list.Tokens[0].ID
	f.as(f.ann, "GET", "/api/v1/tokens?limit=2&cursor="+list.Next, "").json(t, 200, &list)
	assert.Len(t, list.Tokens, 1)
	for _, bad := range []string{``, `{}`, `{"name":""}`, `{"name":"x","expires":"2000-01-01T00:00:00Z"}`, `{"name":"x","wirte":true}`, `{"name":"x"} {}`, `[]`} {
		assert.Equal(t, 400, f.as(f.ann, "POST", "/api/v1/tokens", bad).StatusCode, bad)
	}
	assert.Equal(t, 413, f.as(f.ann, "POST", "/api/v1/tokens", `{"name":"`+strings.Repeat("x", 100_000)+`"}`).StatusCode)
	assert.Equal(t, 204, f.as(f.ann, "DELETE", "/api/v1/tokens/"+laptop, "").StatusCode)
	assert.Equal(t, 401, f.send(f.request("GET", "/api/v1/me", "", byToken(made.Token)...)).StatusCode)
}

func TestOtherSites(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "Jar.FCStd", "1")
	f.index(f.ann)
	target := "/api/v1/designs/" + f.design(f.ann, "Jar").ID + "/tags/public"
	for _, h := range [][]string{{"Sec-Fetch-Site", "cross-site"}, {"Sec-Fetch-Site", "same-site"}, {"Origin", "https://evil.example.org"}} {
		for _, r := range []answer{f.as(f.ann, "PUT", target, "", h...), f.as(f.ann, "POST", "/logout", "", h...), f.as(f.ann, "PUT", upload("x.FCStd"), "1", h...)} {
			assert.Equal(t, 403, r.StatusCode, h)
			assert.Equal(t, "other_site", r.code(), h)
		}
	}
	assert.Equal(t, 200, f.as(f.ann, "PUT", target, "", "Sec-Fetch-Site", "same-origin").StatusCode)
}

func TestErrors(t *testing.T) {
	f := newFixture(t)
	r := f.send(f.request("GET", "/api/v1/designs", "", "Cookie", "freecad-librarian=ended"))
	assert.Equal(t, 401, r.StatusCode)
	assert.Equal(t, "signed_out", r.code())
	assert.Empty(t, r.Header.Get("Location"))
	r = f.as(f.ann, "GET", "/api/v1/nothing", "")
	assert.Equal(t, 404, r.StatusCode)
	assert.Equal(t, "not_found", r.code())
	assert.Equal(t, "no-store", r.Header.Get("Cache-Control"))
	assert.Equal(t, "DENY", r.Header.Get("X-Frame-Options"))
	assert.Equal(t, "default-src 'self'", r.Header.Get("Content-Security-Policy"))
}

func TestMe(t *testing.T) {
	f := newFixture(t)
	var me struct {
		Name, Folder        string
		Local, Token, Write bool
		ReadOnly            bool  `json:"read_only"`
		MaxUpload           int64 `json:"max_upload"`
	}
	f.as(f.ann, "GET", "/api/v1/me", "").json(t, 200, &me)
	assert.Equal(t, "ann", me.Name)
	assert.Equal(t, "ann", me.Folder)
	assert.False(t, me.Local || me.Token || me.ReadOnly)
	assert.True(t, me.Write)
	assert.EqualValues(t, 200<<20, me.MaxUpload)
	f.send(f.request("GET", "/api/v1/me", "", byToken(f.ann.read)...)).json(t, 200, &me)
	assert.True(t, me.Token)
	assert.False(t, me.Write)
}

// Names and search words are private, and logs are kept elsewhere.
func TestLogHasNoNames(t *testing.T) {
	f := newFixture(t)
	f.as(f.ann, "GET", "/api/v1/designs?q=diary", "")
	f.as(f.ann, "PUT", upload("Diary.FCStd"), "1")
	f.as(f.ann, "PUT", upload("Diary.FCStd"), "1")
	f.as(f.ann, "GET", "/diary", "")
	r := f.request("GET", "/api/v1/me", "", byToken(f.ann.read)...)
	f.send(r)
	log := f.log.String()
	assert.NotContains(t, strings.ToLower(log), "diary")
	assert.NotContains(t, log, f.ann.read)
	assert.Contains(t, log, "PUT /api/v1/files")
	assert.Contains(t, log, f.ann.ID)
}

func TestMetrics(t *testing.T) {
	f, _, _ := newAccess(t)
	r := f.request("GET", "/metrics", "")
	w := &recorder{header: http.Header{}}
	f.Metrics().ServeHTTP(w, r)
	assert.Contains(t, w.body.String(), "librarian_designs 2\n")
	assert.Contains(t, w.body.String(), `librarian_versions{conversion="ready"} 2`)
	assert.Contains(t, w.body.String(), `librarian_versions{conversion="failed"} 2`)
	assert.Contains(t, w.body.String(), `librarian_versions{conversion="waiting"} 0`)
	assert.NotContains(t, w.body.String(), "Jar")
	assert.Equal(t, 404, f.as(f.ann, "GET", "/metrics", "").StatusCode)
}

// Somebody who does not read must not keep the numbers from others.
func TestMetricsWithASlowReader(t *testing.T) {
	f := newFixture(t)
	site := f.Metrics()
	stuck, held := make(chan bool), make(chan bool)
	defer close(held)
	go site.ServeHTTP(writerFunc(func(p []byte) (int, error) { close(stuck); <-held; return len(p), nil }), f.request("GET", "/metrics", ""))
	<-stuck
	done := make(chan bool)
	w := &slowly{recorder: recorder{header: http.Header{}}}
	go func() { site.ServeHTTP(w, f.request("GET", "/metrics", "")); close(done) }()
	select {
	case <-done:
		assert.Contains(t, w.body.String(), "librarian_designs 0\n")
		assert.NotZero(t, w.deadlines, "such a reader has only so long")
	case <-time.After(10 * time.Second):
		assert.Fail(t, "it waits for the other reader")
	}
}

type writerFunc func([]byte) (int, error)

func (writerFunc) Header() http.Header           { return http.Header{} }
func (writerFunc) WriteHeader(int)               {}
func (w writerFunc) Write(p []byte) (int, error) { return w(p) }

type recorder struct {
	header http.Header
	body   strings.Builder
}

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) WriteHeader(int)             {}
func (r *recorder) Write(p []byte) (int, error) { return r.body.Write(p) }

// stream reads events until the test ends.
type stream struct {
	t      *testing.T
	events chan string // closed at the end of the stream
}

func (f *fixture) listen(headers []string) *stream {
	f.t.Helper()
	resp, err := http.DefaultTransport.RoundTrip(f.request("GET", "/api/v1/events", "", headers...))
	require.NoError(f.t, err)
	f.t.Cleanup(func() { _ = resp.Body.Close() })
	require.Equal(f.t, 200, resp.StatusCode)
	require.Equal(f.t, "text/event-stream", resp.Header.Get("Content-Type"))
	s := &stream{f.t, make(chan string, 100)}
	started := make(chan bool)
	go func() {
		defer close(s.events)
		lines := bufio.NewScanner(resp.Body)
		for n := 0; lines.Scan(); n++ {
			if n == 0 {
				close(started)
			}
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				s.events <- data
			}
		}
	}()
	<-started
	return s
}

func (s *stream) want(data string) {
	s.t.Helper()
	select {
	case got := <-s.events:
		assert.Equal(s.t, data, got)
	case <-time.After(10 * time.Second):
		assert.Fail(s.t, "no event "+data)
	}
}

// rest is what comes until nothing does.
func (s *stream) rest() (events []string) {
	for {
		select {
		case e := <-s.events:
			events = append(events, e)
		case <-time.After(6 * time.Second): // a busy machine needs more than one, and with -race more than three
			return events
		}
	}
}

func (s *stream) silent() {
	s.t.Helper()
	select {
	case got, ok := <-s.events:
		assert.Fail(s.t, "an event", "%q %t", got, ok)
	case <-time.After(300 * time.Millisecond):
	}
}

func (s *stream) ended() {
	s.t.Helper()
	select {
	case _, ok := <-s.events:
		assert.False(s.t, ok)
	case <-time.After(10 * time.Second):
		assert.Fail(s.t, "the stream goes on")
	}
}

func TestEvents(t *testing.T) {
	f := newFixture(t)
	f.pause = 10 * time.Millisecond
	f.put(f.ann, "Hook.FCStd", "1")
	f.put(f.ann, "Jar.FCStd", "1")
	f.index(f.ann)
	f.publish(f.ann, "Hook")
	hook, jar := f.design(f.ann, "Hook").ID, f.design(f.ann, "Jar").ID
	ann, bob := f.listen(bySession(f.ann)), f.listen(byToken(f.bob.read))
	const mine, shared = `{"scope":"mine"}`, `{"scope":"shared"}`

	f.as(f.ann, "PUT", "/api/v1/designs/"+jar+"/tags/x", "")
	ann.want(mine)
	bob.silent()
	f.as(f.ann, "PUT", "/api/v1/designs/"+hook+"/tags/x", "")
	ann.want(mine)
	bob.want(shared)

	// The index changes, and the queue finds a private file.
	f.put(f.ann, "Private.FCStd", "2")
	f.index(f.ann)
	f.queue.Note(f.ann.ID)
	ann.want(mine)
	bob.silent()
	f.put(f.ann, "Hook v2.FCStd", "3")
	f.index(f.ann)
	f.queue.Note(f.ann.ID)
	ann.want(mine)
	bob.want(shared)

	// Conversions, of private designs too. When the queue starts it says so to everyone.
	f.convert()
	ann.want(mine)
	assert.Contains(t, bob.rest(), shared)
	f.as(f.ann, "DELETE", "/api/v1/designs/"+hook+"/tags/public", "")
	bob.want(shared)
	bob.silent()
	f.as(f.ann, "PUT", "/api/v1/designs/"+jar+"/tags/y", "")
	f.put(f.ann, "Private v2.FCStd", "4")
	f.index(f.ann)
	f.queue.Note(f.ann.ID)
	bob.silent()
}

// Several pages of one person ask once for what the person sees.
func TestStreamsShareALook(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "Hook.FCStd", "1")
	f.index(f.ann)
	bob := store.Viewer{Account: f.bob.ID}
	before := time.Now()
	first, err := f.shared(t.Context(), bob, before)
	require.NoError(t, err)
	f.publish(f.ann, "Hook")
	again, err := f.shared(t.Context(), bob, before)
	require.NoError(t, err)
	assert.Equal(t, first, again, "there is one from after what this stream was told")
	fresh, err := f.shared(t.Context(), bob, time.Now())
	require.NoError(t, err)
	assert.NotEqual(t, first, fresh)
	own, err := f.shared(t.Context(), store.Viewer{Account: f.ann.ID}, before)
	require.NoError(t, err)
	assert.Equal(t, first, own, "ann sees nothing of others, as bob did")

	ended, end := context.WithCancel(t.Context())
	end()
	_, err = f.shared(ended, bob, time.Now())
	assert.Error(t, err)
	after, err := f.shared(t.Context(), bob, before)
	require.NoError(t, err)
	assert.Equal(t, fresh, after, "a look that broke off is none")
}

// What is shared when a stream begins, and no longer soon after, must give an event. A look from before
// would be the same as the one after it.
func TestStreamBeginsWithAFreshLook(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "Hook.FCStd", "1")
	f.index(f.ann)
	target := "/api/v1/designs/" + f.design(f.ann, "Hook").ID + "/tags/public"
	_, err := f.shared(t.Context(), store.Viewer{Account: f.bob.ID}, time.Now())
	require.NoError(t, err)
	f.as(f.ann, "PUT", target, "")
	bob := f.listen(bySession(f.bob))
	f.as(f.ann, "DELETE", target, "")
	bob.want(`{"scope":"shared"}`)
}

func TestEventsEnd(t *testing.T) {
	f := newFixture(t)
	f.recheck, f.patience = 50*time.Millisecond, 100*time.Millisecond
	ann, bob := f.listen(bySession(f.ann)), f.listen(byToken(f.bob.read))
	time.Sleep(3 * f.patience) // a quiet stream is no stalled one
	bob.silent()
	assert.Equal(t, 303, f.as(f.ann, "POST", "/logout", "").StatusCode)
	ann.ended()
	bob.silent()
	require.NoError(t, f.st.SetDisabled(t.Context(), f.bob.ID, true))
	bob.ended()
	assert.Eventually(t, func() bool { return f.streams.count(f.ann.ID)+f.streams.count(f.bob.ID) == 0 }, 5*time.Second, time.Millisecond)
}

func TestEventsEndWithTheServer(t *testing.T) {
	f := newFixture(t)
	ctx, stop := context.WithCancel(t.Context())
	f.stopping = ctx.Done()
	ann := f.listen(bySession(f.ann))
	stop()
	ann.ended()
}

func TestTooManyStreams(t *testing.T) {
	f := newFixture(t)
	for range maxStreams {
		f.listen(bySession(f.ann))
	}
	assert.Equal(t, 429, f.as(f.ann, "GET", "/api/v1/events", "").StatusCode)
}

// Whoever shows a preview learns from the list when there is another one, even if the file is the same
// because only a part it links to has changed. Nothing in that tells of the part.
func TestPreviewAddress(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "Rack.FCStd", freecad(t, "hidden/Foot.FCStd"))
	f.put(f.ann, "Rack.stl", "x")
	f.put(f.ann, "hidden/Foot.FCStd", freecad(t))
	f.index(f.ann)
	f.publish(f.ann, "Rack")
	f.convert()
	look := func(p *person, last string) (now string) {
		t.Helper()
		require.Eventually(t, func() bool {
			var list struct {
				Designs []struct {
					Name    string
					Exports int
					Current struct{ Conversion struct{ Preview string } }
				}
			}
			f.as(p, "GET", "/api/v1/designs?q=rack", "").json(t, 200, &list)
			require.Len(t, list.Designs, 1)
			assert.Equal(t, 1, list.Designs[0].Exports)
			now = list.Designs[0].Current.Conversion.Preview
			return now != "" && now != last
		}, 20*time.Second, 5*time.Millisecond)
		return now
	}
	first := look(f.ann, "")
	assert.Equal(t, first, look(f.bob, ""))
	assert.Equal(t, first, look(f.ann, ""), "it stays while nothing changes")
	f.put(f.ann, "hidden/Foot.FCStd", freecad(t, "Foot.FCStd")) // a link to itself is no new one
	ctx, cancel := context.WithCancel(t.Context())
	followed := make(chan error)
	go func() { followed <- f.lib.Run(ctx) }() // it finds the change and tells the queue
	defer func() { cancel(); assert.NoError(t, <-followed) }()
	second := look(f.ann, first)
	assert.Equal(t, second, look(f.bob, first))
}

// Programs find the documents from llms.txt, without signing in.
func TestLLMs(t *testing.T) {
	f := newFixture(t)
	r := f.send(f.request("GET", "/llms.txt", ""))
	require.Equal(t, 200, r.StatusCode)
	assert.Equal(t, "text/plain; charset=utf-8", r.Header.Get("Content-Type"))
	assert.True(t, strings.HasPrefix(r.body, "# freecad-librarian\n\n> "), "the format wants a title and a summary first")
	links := regexp.MustCompile(`\]\(([^)]*)\)`).FindAllStringSubmatch(r.body, -1)
	require.Len(t, links, 2)
	for _, l := range links {
		assert.Equal(t, 200, f.send(f.request("GET", l[1], "")).StatusCode, l[1])
	}
}
