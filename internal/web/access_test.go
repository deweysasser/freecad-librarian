package web

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/convert"
)

// asks is what a request in the access table is about. All belongs to ann.
type asks struct {
	design, file string // ID of one of her designs, and of its file
	replaced     string
	token        string // ID of a token of hers
	job          string // a finished export of hers
	n            int    // differs each time
}

// access says who gets what from each route. The first three are browsers that have signed in:
// ann with her own private things, bob with ann's private ones, and bob with her public ones. Then
// nobody, ann with a token that may only read, ann with one that may write, and a disabled account.
var access = map[string]struct {
	target, body                                     string
	headers                                          []string
	owner, other, public, out, read, write, disabled int
}{
	"GET /{$}":                 {target: "/", owner: 200, other: 200, public: 200, out: 200, read: 200, write: 200, disabled: 200},
	"GET /static/{name}":       {target: "/static/app.js", owner: 200, other: 200, public: 200, out: 200, read: 200, write: 200, disabled: 200},
	"GET /healthz":             {target: "/healthz", owner: 200, other: 200, public: 200, out: 200, read: 200, write: 200, disabled: 200},
	"GET /llms.txt":            {target: "/llms.txt", owner: 200, other: 200, public: 200, out: 200, read: 200, write: 200, disabled: 200},
	"GET /api/v1/guide.md":     {target: "/api/v1/guide.md", owner: 200, other: 200, public: 200, out: 200, read: 200, write: 200, disabled: 200},
	"GET /api/v1/openapi.yaml": {target: "/api/v1/openapi.yaml", owner: 200, other: 200, public: 200, out: 200, read: 200, write: 200, disabled: 200},
	// The provider can't be reached here, and nothing has begun.
	"GET /login":         {target: "/login", owner: 503, other: 503, public: 503, out: 503, read: 503, write: 503, disabled: 503},
	"GET /oidc/callback": {target: "/oidc/callback", owner: 400, other: 400, public: 400, out: 400, read: 400, write: 400, disabled: 400},
	"POST /logout":       {target: "/logout", owner: 303, other: 303, public: 303, out: 303, read: 303, write: 303, disabled: 303},

	"GET /api/v1/me":          {target: "/api/v1/me", owner: 200, other: 200, public: 200, out: 401, read: 200, write: 200, disabled: 401},
	"GET /api/v1/designs":     {target: "/api/v1/designs", owner: 200, other: 200, public: 200, out: 401, read: 200, write: 200, disabled: 401},
	"GET /api/v1/tags":        {target: "/api/v1/tags", owner: 200, other: 200, public: 200, out: 401, read: 200, write: 200, disabled: 401},
	"GET /api/v1/tags/export": {target: "/api/v1/tags/export", owner: 200, other: 200, public: 200, out: 401, read: 200, write: 200, disabled: 401},
	"GET /api/v1/folders":     {target: "/api/v1/folders", owner: 200, other: 200, public: 200, out: 401, read: 200, write: 200, disabled: 401},
	"GET /api/v1/events":      {target: "/api/v1/events", owner: 200, other: 200, public: 200, out: 401, read: 200, write: 200, disabled: 401},

	"GET /api/v1/designs/{id}":                  {target: "/api/v1/designs/{design}", owner: 200, other: 404, public: 200, out: 401, read: 200, write: 200, disabled: 401},
	"GET /api/v1/designs/{id}/sharing":          {target: "/api/v1/designs/{design}/sharing", owner: 200, other: 404, public: 403, out: 401, read: 200, write: 200, disabled: 401},
	"PUT /api/v1/designs/{id}/tags/{tag...}":    {target: "/api/v1/designs/{design}/tags/x", owner: 200, other: 404, public: 403, out: 401, read: 403, write: 200, disabled: 401},
	"DELETE /api/v1/designs/{id}/tags/{tag...}": {target: "/api/v1/designs/{design}/tags/x", owner: 200, other: 404, public: 403, out: 401, read: 403, write: 200, disabled: 401},

	// Moving to where it is moves nothing, and what is deleted here is restored after each request.
	"POST /api/v1/designs/{id}/move":    {target: "/api/v1/designs/{design}/move", body: `{"folder":"."}`, owner: 200, other: 404, public: 403, out: 401, read: 403, write: 200, disabled: 401},
	"DELETE /api/v1/designs/{id}":       {target: "/api/v1/designs/{design}", owner: 204, other: 404, public: 403, out: 401, read: 403, write: 204, disabled: 401},
	"POST /api/v1/designs/{id}/restore": {target: "/api/v1/designs/{design}/restore", owner: 204, other: 404, public: 403, out: 401, read: 403, write: 204, disabled: 401},
	"POST /api/v1/files/{id}/move":      {target: "/api/v1/files/{file}/move", body: `{"folder":"."}`, owner: 200, other: 404, public: 403, out: 401, read: 403, write: 200, disabled: 401},
	"DELETE /api/v1/files/{id}":         {target: "/api/v1/files/{file}", owner: 204, other: 404, public: 403, out: 401, read: 403, write: 204, disabled: 401},
	"POST /api/v1/files/{id}/restore":   {target: "/api/v1/files/{file}/restore", owner: 204, other: 404, public: 403, out: 401, read: 403, write: 204, disabled: 401},

	"GET /api/v1/files/{id}":           {target: "/api/v1/files/{file}", owner: 200, other: 404, public: 200, out: 401, read: 200, write: 200, disabled: 401},
	"GET /api/v1/files/{id}/mesh":      {target: "/api/v1/files/{file}/mesh", owner: 200, other: 404, public: 200, out: 401, read: 200, write: 200, disabled: 401},
	"GET /api/v1/files/{id}/thumbnail": {target: "/api/v1/files/{file}/thumbnail", owner: 200, other: 404, public: 200, out: 401, read: 200, write: 200, disabled: 401},
	"POST /api/v1/files/{id}/retry":    {target: "/api/v1/files/{file}/retry", owner: 204, other: 404, public: 403, out: 401, read: 403, write: 204, disabled: 401},
	"PUT /api/v1/files":                {target: "/api/v1/files?path=New{n}.FCStd", body: "x", owner: 201, other: 201, public: 201, out: 401, read: 403, write: 201, disabled: 401},

	"GET /api/v1/files/{id}/3mf":  {target: "/api/v1/files/{file}/3mf", owner: 200, other: 404, public: 200, out: 401, read: 200, write: 200, disabled: 401},
	"POST /api/v1/files/{id}/3mf": {target: "/api/v1/files/{file}/3mf", body: `{}`, owner: 202, other: 404, public: 202, out: 401, read: 403, write: 202, disabled: 401},
	// ann has a key for Bambuddy, and bob has none.
	"GET /api/v1/files/{id}/sent": {target: "/api/v1/files/{file}/sent", owner: 200, other: 404, public: 409, out: 401, read: 200, write: 200, disabled: 401},
	"GET /api/v1/jobs/{id}":       {target: "/api/v1/jobs/{job}", owner: 200, other: 404, public: 404, out: 401, read: 200, write: 200, disabled: 401},
	"GET /api/v1/jobs/{id}/file":  {target: "/api/v1/jobs/{job}/file", owner: 200, other: 404, public: 404, out: 401, read: 200, write: 200, disabled: 401},

	"GET /api/v1/bambuddy": {target: "/api/v1/bambuddy", owner: 200, other: 200, public: 200, out: 401, read: 200, write: 200, disabled: 401},
	// ann has a key, and bob has none.
	"GET /api/v1/bambuddy/folders":         {target: "/api/v1/bambuddy/folders", owner: 200, other: 409, public: 409, out: 401, read: 200, write: 200, disabled: 401},
	"PUT /api/v1/bambuddy/key":             {target: "/api/v1/bambuddy/key", body: `{"key":"bb_new"}`, owner: 204, other: 204, public: 204, out: 401, read: 403, write: 403, disabled: 401},
	"DELETE /api/v1/bambuddy/key":          {target: "/api/v1/bambuddy/key", owner: 204, other: 204, public: 204, out: 401, read: 403, write: 403, disabled: 401},
	"PUT /api/v1/bambuddy/folder":          {target: "/api/v1/bambuddy/folder", body: `{"id":7,"path":"Lids"}`, owner: 204, other: 204, public: 204, out: 401, read: 403, write: 403, disabled: 401},
	"DELETE /api/v1/bambuddy/folder":       {target: "/api/v1/bambuddy/folder", owner: 204, other: 204, public: 204, out: 401, read: 403, write: 403, disabled: 401},
	"PUT /api/v1/bambuddy/remove-older":    {target: "/api/v1/bambuddy/remove-older", owner: 204, other: 204, public: 204, out: 401, read: 403, write: 403, disabled: 401},
	"DELETE /api/v1/bambuddy/remove-older": {target: "/api/v1/bambuddy/remove-older", owner: 204, other: 204, public: 204, out: 401, read: 403, write: 403, disabled: 401},

	"GET /api/v1/replaced":      {target: "/api/v1/replaced", owner: 200, other: 200, public: 200, out: 401, read: 200, write: 200, disabled: 401},
	"GET /api/v1/replaced/{id}": {target: "/api/v1/replaced/{replaced}", owner: 200, other: 404, public: 404, out: 401, read: 200, write: 200, disabled: 401},

	"GET /api/v1/tokens":         {target: "/api/v1/tokens", owner: 200, other: 200, public: 200, out: 401, read: 403, write: 403, disabled: 401},
	"POST /api/v1/tokens":        {target: "/api/v1/tokens", body: `{"name":"n{n}"}`, owner: 201, other: 201, public: 201, out: 401, read: 403, write: 403, disabled: 401},
	"DELETE /api/v1/tokens/{id}": {target: "/api/v1/tokens/{token}", owner: 204, other: 404, public: 404, out: 401, read: 403, write: 403, disabled: 401},
}

func (a asks) fill(s string, escape bool) string {
	esc := url.PathEscape
	if !escape {
		esc = func(s string) string { return s }
	}
	return strings.NewReplacer("{design}", esc(a.design), "{file}", esc(a.file), "{replaced}", esc(a.replaced), "{token}", esc(a.token), "{job}", esc(a.job), "{n}", fmt.Sprint(a.n)).Replace(s)
}

// newAccess has a private design "Jar" and a public one, "Hook", both converted.
func newAccess(t *testing.T) (f *fixture, private, public func() asks) {
	f = newFixture(t)
	f.put(f.ann, "Jar v1.FCStd", "BAD jar")
	f.put(f.ann, "Jar v2.FCStd", "jar")
	f.put(f.ann, "Hook v1.FCStd", "BAD hook")
	f.put(f.ann, "Hook v2.FCStd", "hook")
	f.index(f.ann)
	f.publish(f.ann, "Hook")
	f.convert()
	for _, d := range []string{"Jar", "Hook"} {
		for _, v := range f.design(f.ann, d).Versions {
			require.Eventually(t, func() bool { s := f.queue.State(v).Status; return s == "ready" || s == "failed" }, 20*time.Second, 5*time.Millisecond)
		}
	}
	_, _, err := f.lib.Upload(t.Context(), f.ann.Account, "Old.FCStd", strings.NewReader("1"), cond(""))
	require.NoError(t, err)
	_, _, err = f.lib.Upload(t.Context(), f.ann.Account, "Old.FCStd", strings.NewReader("2"), cond(sha("1")))
	require.NoError(t, err)
	require.NoError(t, f.st.SetBambuddyKey(t.Context(), f.keys, f.ann.ID, "bb_ann"))
	f.prints.allow("bb_ann")
	made := f.exported(f.ann, f.design(f.ann, "Jar").Current.ID, `{}`)
	require.Equal(t, done, made.State, made.Message)
	n := 0
	of := func(design string) func() asks {
		return func() asks {
			n++
			d := f.design(f.ann, design)
			replaced, err := f.lib.Replaced(f.ann.Account)
			require.NoError(t, err)
			_, err = f.auth.NewToken(t.Context(), f.ann.ID, "spare", false, time.Time{})
			require.NoError(t, err)
			tokens, err := f.st.Tokens(t.Context(), f.ann.ID)
			require.NoError(t, err)
			a := asks{design: d.ID, file: d.Current.ID, replaced: replaced[0].ID, job: made.ID, n: n}
			for _, x := range tokens {
				if x.Name == "spare" {
					a.token = x.ID
				}
			}
			return a
		}
	}
	return f, of("Jar"), of("Hook")
}

func TestAccess(t *testing.T) {
	f, private, public := newAccess(t)
	dan := f.person("dan")
	require.NoError(t, f.st.SetDisabled(t.Context(), dan.ID, true))
	seen := map[string]bool{}
	for _, route := range f.routes() {
		row, ok := access[route.Pattern]
		seen[route.Pattern] = true
		if !assert.True(t, ok, "%s has no row", route.Pattern) {
			continue
		}
		method, _, _ := strings.Cut(route.Pattern, " ")
		for _, c := range []struct {
			who     string
			want    int
			about   func() asks
			headers []string
		}{
			{"owner", row.owner, private, bySession(f.ann)},
			{"other", row.other, private, bySession(f.bob)},
			{"public", row.public, public, bySession(f.bob)},
			{"out", row.out, public, nil},
			{"a wrong token", row.out, public, byToken("fcl_x")},
			{"read", row.read, private, byToken(f.ann.read)},
			{"write", row.write, private, byToken(f.ann.write)},
			{"disabled", row.disabled, public, bySession(dan)},
			{"disabled, by token", row.disabled, public, byToken(dan.write)},
		} {
			a := c.about()
			ctx, cancel := context.WithCancel(t.Context())
			r := f.request(method, a.fill(row.target, true), a.fill(row.body, false), append(c.headers, row.headers...)...).WithContext(ctx)
			resp, err := http.DefaultTransport.RoundTrip(r)
			require.NoError(t, err)
			assert.Equal(t, c.want, resp.StatusCode, "%s as %s", route.Pattern, c.who)
			cancel() // an event stream has no end
			_ = resp.Body.Close()
			marks, err := f.st.Marks(t.Context(), time.Now().Add(time.Hour))
			require.NoError(t, err)
			for _, m := range marks { // what a request deleted is there for the next one
				require.NoError(t, f.st.DropMark(t.Context(), m))
			}
			if route.Pattern == "POST /logout" { // which did what it should
				for _, p := range []*person{f.ann, f.bob} {
					_ = f.st.AddSession(t.Context(), p.ID, sha256.Sum256([]byte(p.session)), time.Now().Add(time.Hour))
				}
			}
		}
	}
	for pattern := range access {
		assert.True(t, seen[pattern], "%s is no route", pattern)
	}
}

// What is private looks exactly like what does not exist, whatever is asked about it.
func TestPrivateIsLikeAbsent(t *testing.T) {
	f, private, _ := newAccess(t)
	random := asks{design: "QQQQQQQQQQQQQQQQQQQQQQQQQQ", file: "QQQQQQQQQQQQQQQQQQQQQQQQQQ", replaced: "QQQQQQQQQQQQQQQQQQQQQQQQQQ", token: "QQQQQQQQQQQQQQQQQQQQQQQQQQ", job: "QQQQQQQQQQQQQQQQQQQQQQQQQQ"}
	n := 0
	for pattern, row := range access {
		if !strings.Contains(pattern, "{id}") {
			continue
		}
		n++
		method, _, _ := strings.Cut(pattern, " ")
		ask := func(a asks) (int, http.Header, string) {
			r := f.as(f.bob, method, a.fill(row.target, true), a.fill(row.body, false), row.headers...)
			r.Header.Del("Date")
			return r.StatusCode, r.Header, r.body
		}
		status, header, body := ask(private())
		status2, header2, body2 := ask(random)
		assert.Equal(t, 404, status, pattern)
		assert.Equal(t, status2, status, pattern)
		assert.Equal(t, header2, header, pattern)
		assert.Equal(t, body2, body, pattern)
	}
	assert.Greater(t, n, 9)
}

// What the converter says of a design is for its owner alone, wherever it could show.
func TestDetailIsForTheOwner(t *testing.T) {
	f, _, public := newAccess(t)
	target := "/api/v1/designs/" + public().design
	assert.Contains(t, f.as(f.ann, "GET", target, "").body, "SECRET")
	theirs := f.as(f.bob, "GET", target, "")
	assert.Contains(t, theirs.body, `"failed"`)
	assert.Contains(t, theirs.body, `"reason"`)
	assert.NotContains(t, theirs.body, "SECRET")
	assert.NotContains(t, theirs.body, `"detail"`)

	// In a list there is only the current version.
	require.NoError(t, os.Remove(filepath.Join(f.root, "ann", "Hook v2.FCStd")))
	f.index(f.ann)
	assert.Contains(t, f.as(f.ann, "GET", "/api/v1/designs", "").body, "SECRET")
	theirs = f.as(f.bob, "GET", "/api/v1/designs", "")
	assert.Contains(t, theirs.body, `"failed"`)
	assert.NotContains(t, theirs.body, "SECRET")
}

// The name and label of a link are those of the part that it leads to, which may be private.
func TestLinksAreNamedForTheOwnerOnly(t *testing.T) {
	f, _, public := newAccess(t)
	target := "/api/v1/designs/" + public().design
	bodiesFor := func(p *person) (b []convert.Body, body string) {
		var d struct {
			Current struct {
				Conversion struct{ Bodies []convert.Body }
			}
		}
		r := f.as(p, "GET", target, "")
		r.json(t, 200, &d)
		return d.Current.Conversion.Bodies, r.body + f.as(p, "GET", "/api/v1/designs", "").body
	}
	mine, _ := bodiesFor(f.ann)
	assert.Equal(t, bodies, mine)
	theirs, all := bodiesFor(f.bob)
	assert.Equal(t, []convert.Body{bodies[0], {Name: "#2", Kind: "link", Visible: true}, bodies[2], bodies[3]}, theirs)
	assert.NotContains(t, all, "spring")
	mine, _ = bodiesFor(f.ann)
	assert.Equal(t, bodies, mine, "what the queue keeps stays as it is")
}

// A public assembly shows a private part. Others get that picture, and nothing else of the part.
func TestPrivatePartOfAPublicAssembly(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "Rack.FCStd", freecad(t, "hidden/Foot.FCStd", "hidden/Gone.FCStd"))
	f.put(f.ann, "hidden/Foot.FCStd", freecad(t))
	f.index(f.ann)
	f.publish(f.ann, "Rack")
	f.convert()
	rack, foot := f.design(f.ann, "Rack"), f.design(f.ann, "Foot")
	require.Eventually(t, func() bool { return f.queue.State(rack.Current).Status == "ready" }, 20*time.Second, 5*time.Millisecond)
	require.Eventually(t, func() bool { return f.queue.State(foot.Current).Status == "ready" }, 20*time.Second, 5*time.Millisecond)

	mine := f.as(f.ann, "GET", "/api/v1/designs/"+rack.ID, "")
	assert.Contains(t, mine.body, "Gone", "the owner is told what is missing")
	for _, target := range []string{"/mesh", "/thumbnail", ""} {
		assert.Equal(t, 200, f.as(f.bob, "GET", "/api/v1/files/"+rack.Current.ID+target, "").StatusCode, target)
		assert.Equal(t, 404, f.as(f.bob, "GET", "/api/v1/files/"+foot.Current.ID+target, "").StatusCode, target)
	}
	assert.Equal(t, 404, f.as(f.bob, "GET", "/api/v1/designs/"+foot.ID, "").StatusCode)
	for _, target := range []string{"/api/v1/designs", "/api/v1/designs?q=foot", "/api/v1/designs/" + rack.ID, "/api/v1/designs/" + rack.ID + "/sharing",
		"/api/v1/files/" + rack.Current.ID + "/mesh", "/api/v1/files/" + rack.Current.ID + "/thumbnail", "/api/v1/folders", "/api/v1/tags"} {
		r := f.as(f.bob, "GET", target, "")
		all := r.body + fmt.Sprint(r.Header)
		for _, private := range []string{"Foot", "Gone", "hidden", foot.ID, foot.Current.ID, foot.Current.SHA256} {
			assert.NotContains(t, all, private, target)
		}
	}
}

// The index is behind the folder for some seconds. What is private and moved over a shared path
// must not go out in that time.
func TestPrivateFileOverASharedPath(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "Hook v1.FCStd", "shared")
	f.put(f.ann, "Diary.FCStd", "secret")
	f.index(f.ann)
	f.publish(f.ann, "Hook")
	target := "/api/v1/files/" + f.design(f.ann, "Hook").Current.ID
	assert.Equal(t, "shared", f.as(f.bob, "GET", target, "").body)
	require.NoError(t, os.Rename(filepath.Join(f.root, "ann", "Diary.FCStd"), filepath.Join(f.root, "ann", "Hook v1.FCStd")))

	theirs, absent := f.as(f.bob, "GET", target, ""), f.as(f.bob, "GET", "/api/v1/files/none", "")
	assert.Equal(t, 404, theirs.StatusCode)
	assert.Equal(t, absent.body, theirs.body)
	absent.Header.Del("Date")
	theirs.Header.Del("Date")
	assert.Equal(t, absent.Header, theirs.Header)
	mine := f.as(f.ann, "GET", target, "")
	assert.Equal(t, 409, mine.StatusCode)
	assert.Equal(t, "changed", mine.code())

	require.NoError(t, os.Remove(filepath.Join(f.root, "ann", "Hook v1.FCStd")))
	assert.Equal(t, absent.body, f.as(f.bob, "GET", target, "").body)
	assert.Equal(t, "changed", f.as(f.ann, "GET", target, "").code())
}
