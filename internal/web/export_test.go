package web

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
	"gopkg.in/yaml.v3"

	"github.com/deweysasser/freecad-librarian/internal/bambuddy"
	"github.com/deweysasser/freecad-librarian/internal/convert"
	"github.com/deweysasser/freecad-librarian/internal/store"
	"github.com/deweysasser/freecad-librarian/internal/work"
)

// prints is as much of Bambuddy as the server needs.
type prints struct {
	mu       sync.Mutex
	keys     map[string]bool
	status   int           // refuses with this if not 0
	hold     chan struct{} // if not nil, an upload waits for it
	arrived  int
	uploaded []string // key, folder and name of each
	content  string

	// What there is, by ID. See aboutFile.
	files      map[int]*printed
	users      map[string]int // by key; 1 if it isn't here
	admin      bool           // everybody sees and may delete all
	noRead     bool
	noDelete   bool                  // the user there may not
	refuse     int                   // the answer to a DELETE, if not 0
	failUpload int                   // the answer to an upload, if not 0
	claim      string                // the answer to an upload that stores nothing, if not ""
	claimed    int                   // and its status
	forGood    bool                  // a DELETE bypasses the trash
	lose       bool                  // the answer to an upload never comes
	hangUp     bool                  // after a DELETE was done
	asked      []string              // everything but uploads and folders, as method and path
	before     func(r *http.Request) // if not nil, it is called with each of those
}

// printed is a file in Bambuddy.
type printed struct {
	name, folderName, path, sha256 string
	size, folder, user             int
	trashed                        bool
}

// set changes the fake while the server may be asking it.
func (p *prints) set(change func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	change()
}

func (p *prints) user(key string) int {
	if u, ok := p.users[key]; ok {
		return u
	}
	return 1
}

// aboutFile answers as Bambuddy 1.4.1 did when it was tried.
func (p *prints) aboutFile(w http.ResponseWriter, r *http.Request, key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.before != nil {
		p.before(r)
	}
	p.asked = append(p.asked, r.Method+" "+strings.TrimPrefix(r.URL.Path, "/api/v1/"))
	say := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	detail := func(status int, text string) { say(status, map[string]string{"detail": "SECRET " + text}) }
	user := p.user(key)
	if r.URL.Path == "/api/v1/auth/me" {
		rights := []string{"library:upload", "library:read_own"}
		if !p.noDelete {
			rights = append(rights, "library:delete_own")
		}
		say(200, map[string]any{"id": user, "username": "SECRET", "permissions": rights})
		return
	}
	id, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/api/v1/library/files/"))
	f := p.files[id]
	switch {
	case err != nil:
		detail(404, "Not Found")
	case r.Method == "GET" && p.noRead:
		detail(403, "no can_read_status")
	case f == nil || f.trashed:
		detail(404, "File not found")
	case r.Method == "GET" && f.user != user && !p.admin:
		detail(404, "File not found")
	case r.Method == "GET":
		answer := map[string]any{"id": id, "filename": f.name, "file_path": f.path, "file_size": f.size, "file_hash": f.sha256,
			"created_by_id": f.user, "is_external": false, "folder_id": nil, "folder_name": nil} // also of an external one
		if f.user == 0 {
			answer["created_by_id"] = nil
		}
		if f.folder != 0 {
			answer["folder_id"], answer["folder_name"] = f.folder, f.folderName
		}
		say(200, answer)
	case r.Method != "DELETE":
		detail(405, "Method Not Allowed")
	case p.refuse != 0:
		detail(p.refuse, "no")
	case f.user != user && !p.admin:
		detail(403, "You can only delete your own files")
	default:
		f.trashed = true
		if p.hangUp {
			panic(http.ErrAbortHandler)
		}
		say(200, map[string]any{"status": "success", "trashed": !p.forGood && !strings.HasPrefix(f.path, "/")})
	}
}

// removals is the files that Bambuddy was asked to remove, in this order, and forgets them.
func (p *prints) removals() (all []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range p.asked {
		if !strings.HasPrefix(a, "GET ") {
			all = append(all, a)
		}
	}
	p.asked = nil
	return all
}

func (p *prints) allow(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys[key] = true
}

func (p *prints) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("X-API-Key")
	p.mu.Lock()
	allowed, status, hold := p.keys[key], p.status, p.hold
	p.arrived++
	p.mu.Unlock()
	if !allowed {
		status = 401
	}
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"detail":"SECRET of Bambuddy, `+key+`"}`)
		return
	}
	if r.URL.Path != "/api/v1/library/files" && r.URL.Path != "/api/v1/library/folders" {
		p.aboutFile(w, r, key)
		return
	}
	if r.Method == http.MethodGet {
		_, _ = io.WriteString(w, `[{"id":7,"name":"Lids","can_write":true,"children":[]}]`)
		return
	}
	if p.failUpload != 0 {
		w.WriteHeader(p.failUpload)
		return
	}
	f, h, err := r.FormFile("file")
	if err != nil {
		w.WriteHeader(422)
		return
	}
	b, _ := io.ReadAll(f)
	if hold != nil {
		<-hold
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.claim != "" {
		w.WriteHeader(p.claimed)
		_, _ = io.WriteString(w, p.claim)
		return
	}
	p.uploaded = append(p.uploaded, key+" "+r.URL.RawQuery+" "+h.Filename)
	p.content = string(b)
	if p.files == nil {
		p.files = map[int]*printed{}
	}
	folder, _ := strconv.Atoi(r.URL.Query().Get("folder_id"))
	n := printed{name: h.Filename, path: "archive/library/files/x.3mf", sha256: sha(string(b)), size: len(b), folder: folder, user: p.user(key)}
	if folder != 0 {
		n.folderName = "Lids"
	}
	p.files[len(p.uploaded)] = &n
	if p.lose {
		panic(http.ErrAbortHandler)
	}
	_, _ = fmt.Fprintf(w, `{"id":%d}`, len(p.uploaded))
}

func (f *fixture) start(p *person, file, body string) job {
	f.t.Helper()
	var x job
	f.as(p, "POST", "/api/v1/files/"+file+"/3mf", body).json(f.t, 202, &x)
	return x
}

// ends waits until a job is over.
func (f *fixture) ends(p *person, id string) (x job) {
	f.t.Helper()
	require.Eventually(f.t, func() bool {
		x = job{}
		f.as(p, "GET", "/api/v1/jobs/"+id, "").json(f.t, 200, &x)
		return x.over()
	}, 20*time.Second, 5*time.Millisecond)
	return x
}

func (f *fixture) exported(p *person, file, body string) job {
	f.t.Helper()
	x := f.ends(p, f.start(p, file, body).ID)
	require.Eventually(f.t, func() bool { return f.exporting.count(p.ID)+f.sends.count(p.ID) == 0 }, 5*time.Second, time.Millisecond)
	return x
}

// contents is everything in a 3MF, with the names of the files in it.
func contents(t *testing.T, threeMF string) string {
	t.Helper()
	z, err := zip.NewReader(strings.NewReader(threeMF), int64(len(threeMF)))
	require.NoError(t, err)
	out := z.Comment
	for _, f := range z.File {
		r, err := f.Open()
		require.NoError(t, err)
		b, err := io.ReadAll(r)
		require.NoError(t, err)
		out += f.Name + f.Comment + string(f.Extra) + string(b)
	}
	return out
}

func (f *fixture) kept() []string {
	list, err := filepath.Glob(filepath.Join(f.jobs.dir, "*"))
	require.NoError(f.t, err)
	return list
}

// newExports has a public design "Hook v1", converted, and returns its file's ID.
func newExports(t *testing.T) (*fixture, string) {
	f := newFixture(t)
	f.put(f.ann, "Hook v1.FCStd", "hook")
	f.index(f.ann)
	f.publish(f.ann, "Hook")
	f.convert()
	v := f.design(f.ann, "Hook").Current
	require.Eventually(t, func() bool { return f.queue.State(v).Status == "ready" }, 20*time.Second, 5*time.Millisecond)
	return f, v.ID
}

type choice struct {
	Bodies []struct {
		Name, Label, Kind string
		Ticked            bool
	}
	BodiesID string `json:"bodies_id"`
}

func (f *fixture) choice(p *person, file string) (c choice) {
	f.t.Helper()
	f.as(p, "GET", "/api/v1/files/"+file+"/3mf", "").json(f.t, 200, &c)
	return c
}

func (c choice) of(names ...string) string {
	b, _ := json.Marshal(map[string]any{"bodies": append([]string{}, names...), "bodies_id": c.BodiesID})
	return string(b)
}

func TestExport(t *testing.T) {
	f, hook := newExports(t)
	target := "/api/v1/files/" + hook + "/3mf"
	c := f.choice(f.ann, hook)
	var ticked []string
	for _, b := range c.Bodies {
		if b.Ticked {
			ticked = append(ticked, b.Name)
		}
	}
	assert.Equal(t, []string{"Body", "Hidden_spring", "Spare"}, ticked, "every body, and else what is visible")

	get := func(body string) string {
		x := f.exported(f.ann, hook, body)
		require.Equal(t, done, x.State, x.Message)
		assert.Equal(t, "Hook v1.3mf", x.Name)
		assert.WithinDuration(t, time.Now().Add(time.Hour), x.Until, time.Minute)
		r := f.as(f.ann, "GET", x.Result, "")
		require.Equal(t, 200, r.StatusCode)
		assert.Equal(t, `attachment; filename="Hook v1.3mf"`, r.Header.Get("Content-Disposition"))
		assert.EqualValues(t, x.Size, len(r.body))
		return contents(t, r.body)
	}
	assert.Equal(t, `[Content_Types].xml3D/3dmodel.model<object name="Lid"/><object name="Hidden spring"/><object name="Spare"/>`, get(`{}`))
	assert.Equal(t, `[Content_Types].xml3D/3dmodel.model<object name="Lid"/><object name="Box"/>`, get(c.of("Box", "Body")), "in the design's order")

	for body, code := range map[string]string{
		c.of():                "bad_bodies",
		c.of("Nothing"):       "bad_bodies",
		c.of("Body", "Body"):  "bad_bodies",
		c.of("Body", "#2"):    "bad_bodies", // she knows it by its name
		`{"bodies":["Body"]}`: "bad_query",
		`{"to":"printer"}`:    "bad_query",
		`{"folder":1}`:        "bad_query",
		`{"x":1}`:             "bad_query",
		`{} {}`:               "bad_query",
		``:                    "bad_query",
	} {
		r := f.as(f.ann, "POST", target, body)
		assert.Equal(t, 400, r.StatusCode, body)
		assert.Equal(t, code, r.code(), body)
	}
	assert.Equal(t, 0, f.exporting.count(f.ann.ID))
}

// The list may have changed since the person chose, and a name or number in it may mean another body.
func TestExportOfAChangedList(t *testing.T) {
	f, hook := newExports(t)
	mine, theirs := f.choice(f.ann, hook), f.choice(f.bob, hook)
	assert.Equal(t, mine.BodiesID, theirs.BodiesID)
	f.put(f.ann, "Hook v1.FCStd", "other")
	f.index(f.ann)
	f.queue.Note(f.ann.ID)
	r := f.as(f.ann, "POST", "/api/v1/files/"+hook+"/3mf", mine.of("Body"))
	assert.Equal(t, 409, r.StatusCode)
	v := f.design(f.ann, "Hook").Current
	require.Equal(t, hook, v.ID)
	assert.NotEqual(t, f.bodiesID(v, bodies), mine.BodiesID)
	assert.NotEqual(t, f.bodiesID(v, bodies), f.bodiesID(v, bodies[1:]))
	theirs.BodiesID = strings.Repeat("0", 32)
	f, hook = newExports(t)
	for _, p := range []*person{f.ann, f.bob} {
		r = f.as(p, "POST", "/api/v1/files/"+hook+"/3mf", theirs.of("Body"))
		assert.Equal(t, 409, r.StatusCode)
		assert.Equal(t, "changed", r.code())
	}
}

// Somebody else's 3MF has the linked part, but nothing that it is called.
func TestExportForOthers(t *testing.T) {
	f, hook := newExports(t)
	c := f.choice(f.bob, hook)
	require.Equal(t, "#2", c.Bodies[1].Name)
	assert.Empty(t, c.Bodies[1].Label)
	for _, body := range []string{`{}`, c.of("#2", "Body")} {
		x := f.exported(f.bob, hook, body)
		require.Equal(t, done, x.State, x.Message)
		all := contents(t, f.as(f.bob, "GET", x.Result, "").body)
		assert.Contains(t, all, `<object name="Lid"/><object name="Part 2"/>`)
		assert.NotContains(t, strings.ToLower(all), "spring")
	}
	for _, name := range []string{"Hidden_spring", "#1", "#3", "#5", "#0", "#02", "#-1", "#", "#2 "} {
		assert.Equal(t, "bad_bodies", f.as(f.bob, "POST", "/api/v1/files/"+hook+"/3mf", c.of(name)).code(), name)
	}

	// A job and its result are for the one who asked.
	x := f.exported(f.bob, hook, `{}`)
	for _, target := range []string{"/api/v1/jobs/" + x.ID, x.Result} {
		assert.Equal(t, 200, f.as(f.bob, "GET", target, "").StatusCode)
		assert.Equal(t, 404, f.as(f.ann, "GET", target, "").StatusCode)
	}

	// What is made private meanwhile doesn't go out, however far it is.
	require.NoError(t, f.st.RemoveTag(t.Context(), f.ann.ID, f.design(f.ann, "Hook").ID, "public"))
	for _, target := range []string{"/api/v1/jobs/" + x.ID, x.Result} {
		assert.Equal(t, 404, f.as(f.bob, "GET", target, "").StatusCode, target)
	}
	assert.Equal(t, 404, f.as(f.bob, "POST", "/api/v1/files/"+hook+"/3mf", `{}`).StatusCode)
	f.publish(f.ann, "Hook")
	assert.Equal(t, 200, f.as(f.bob, "GET", x.Result, "").StatusCode)
	f.put(f.ann, "Hook v1.FCStd", "never public before")
	f.index(f.ann)
	assert.Equal(t, 404, f.as(f.bob, "GET", x.Result, "").StatusCode, "it is of content that is no longer there")
}

func TestExportFails(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "Hook.FCStd", "BAD hook")
	f.put(f.ann, "Hook.stl", "x")
	f.index(f.ann)
	f.publish(f.ann, "Hook")
	d := f.design(f.ann, "Hook")
	assert.Equal(t, "not_ready", f.as(f.ann, "POST", "/api/v1/files/"+d.Current.ID+"/3mf", `{}`).code())
	assert.Equal(t, "not_ready", f.as(f.ann, "GET", "/api/v1/files/"+d.Current.ID+"/3mf", "").code())
	assert.Equal(t, "not_ready", f.as(f.ann, "POST", "/api/v1/files/"+d.Exports[0].ID+"/3mf", `{}`).code())

	for _, mine := range []bool{true, false} {
		x := &job{ID: "x", account: f.bob.ID, mine: mine, State: making}
		code, message, detail := f.explain(x, &work.ExportError{Reason: "FreeCAD could not make this 3MF.", Detail: "SECRET"})
		assert.Equal(t, []string{"export_failed", "FreeCAD could not make this 3MF.", "SECRET"}, []string{code, message, detail})
	}
	assert.NotContains(t, f.log.String(), "SECRET")

	// The queue knows the owner's text, and only the owner gets it. This version is not in the queue.
	for _, p := range []*person{f.ann, f.bob} {
		x := &job{ID: "y" + p.Name, File: d.Current.ID, account: p.ID, mine: p == f.ann, exported: d.Current, State: making}
		f.jobs.add(x)
		f.run(x, d.Current, nil, nil, nil, func() {})
		got := f.ends(p, x.ID)
		assert.Equal(t, broken, got.State)
		assert.Equal(t, "export_failed", got.Error)
		assert.Equal(t, p == f.ann, got.Detail != "", "a detail for %s", p.Name)
		assert.Equal(t, 404, f.as(p, "GET", "/api/v1/jobs/"+x.ID+"/file", "").StatusCode)
	}
}

// A slow Bambuddy takes places for sending only.
func TestSlowBambuddy(t *testing.T) {
	f, hook := newExports(t)
	hold := make(chan struct{})
	f.prints.set(func() { f.prints.hold = hold })
	f.prints.allow("bb_bob")
	require.NoError(t, f.st.SetBambuddyKey(t.Context(), f.keys, f.bob.ID, "bb_bob"))
	target := "/api/v1/files/" + hook + "/3mf"
	var last job
	for range maxSends {
		last = f.start(f.bob, hook, `{"to":"bambuddy"}`)
	}
	require.Eventually(t, func() bool { return f.exporting.count(f.bob.ID) == 0 }, 10*time.Second, time.Millisecond)
	r := f.as(f.bob, "POST", target, `{"to":"bambuddy"}`)
	assert.Equal(t, 429, r.StatusCode)
	assert.NotEmpty(t, r.Header.Get("Retry-After"))
	for range maxExports + 1 {
		assert.Equal(t, done, f.ends(f.bob, f.start(f.bob, hook, `{}`).ID).State)
		require.Eventually(t, func() bool { return f.exporting.count(f.bob.ID) == 0 }, 5*time.Second, time.Millisecond)
	}
	close(hold)
	f.ends(f.bob, last.ID)
	require.Eventually(t, func() bool { return f.sends.count(f.bob.ID) == 0 }, 5*time.Second, time.Millisecond)

	for range maxExports {
		require.True(t, f.exporting.take(f.bob.ID))
	}
	for _, body := range []string{`{}`, `{"to":"bambuddy"}`} {
		assert.Equal(t, 429, f.as(f.bob, "POST", target, body).StatusCode)
	}
	assert.Zero(t, f.sends.count(f.bob.ID), "a refusal takes no place")
	assert.Equal(t, done, f.exported(f.ann, hook, `{}`).State)
}

// The document names each code that a job can fail with.
func TestJobErrors(t *testing.T) {
	f := newFixture(t)
	var doc struct {
		Components struct {
			Schemas struct {
				Job struct {
					Properties struct{ Error struct{ Enum []string } }
				} `yaml:"Job"`
			}
		}
	}
	require.NoError(t, yaml.Unmarshal(document, &doc))
	var codes []string
	for _, err := range []error{store.ErrNotFound, work.ErrNotReady, work.ErrChanged, work.ErrBusy, unix.ENOSPC, io.ErrUnexpectedEOF, &work.ExportError{}, work.ErrUnavailable,
		errNoBambuddy, errNoKey, bambuddy.ErrKey, bambuddy.ErrRights, bambuddy.ErrFolder, bambuddy.ErrFailed} {
		code, _, _ := f.explain(&job{}, err)
		codes = append(codes, code)
	}
	assert.Equal(t, codes, doc.Components.Schemas.Job.Properties.Error.Enum)
	assert.Subset(t, documentedErrors(t)[""], codes)
}

func TestKeptExports(t *testing.T) {
	f, hook := newExports(t)
	theirs := f.exported(f.bob, hook, `{}`)
	first := f.exported(f.ann, hook, `{}`)
	f.jobs.most = theirs.Size + 2*first.Size // hers are larger, with the longer name
	second, third := f.exported(f.ann, hook, `{}`), f.exported(f.ann, hook, `{}`)
	there := func(p *person, x job) bool { return f.as(p, "GET", x.Result, "").StatusCode == 200 }
	assert.False(t, there(f.ann, first), "the oldest of whoever has the most")
	assert.True(t, there(f.ann, second))
	assert.True(t, there(f.ann, third))
	assert.True(t, there(f.bob, theirs))
	assert.Len(t, f.kept(), 3)

	f.jobs.most = 1
	x := f.exported(f.ann, hook, `{}`)
	assert.Equal(t, "too_many", x.Error, "larger than all there is")
	assert.Len(t, f.kept(), 3, "nobody loses a result for nothing")
	f.jobs.mu.Lock()
	for len(f.jobs.all) > 0 {
		f.jobs.forget(f.jobs.all[0])
	}
	f.jobs.mu.Unlock()
	assert.Empty(t, f.kept())

	f.jobs.most, f.jobs.life = maxKept, 50*time.Millisecond
	x = f.exported(f.ann, hook, `{}`)
	require.Eventually(t, func() bool { return f.as(f.ann, "GET", "/api/v1/jobs/"+x.ID, "").StatusCode == 404 }, 5*time.Second, 5*time.Millisecond)
	assert.Empty(t, f.kept())

	f.jobs.life = time.Hour
	for range maxJobs + 3 {
		f.exported(f.ann, hook, `{}`)
	}
	assert.Len(t, f.kept(), maxJobs)
	assert.Len(t, f.jobs.all, maxJobs)

	// A server that starts knows none of them.
	odd := filepath.Join(t.TempDir(), "a[b")
	require.NoError(t, os.Mkdir(odd, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(odd, "x.3mf"), nil, 0o600))
	require.NoError(t, (&jobs{dir: odd}).empty())
	assert.NoFileExists(t, filepath.Join(odd, "x.3mf"))
	other := &jobs{dir: f.jobs.dir}
	require.NoError(t, os.WriteFile(filepath.Join(f.jobs.dir, "note"), nil, 0o600))
	require.NoError(t, other.empty())
	assert.Equal(t, []string{filepath.Join(f.jobs.dir, "note")}, f.kept(), "only what is its own")
}

func TestRoomForExports(t *testing.T) {
	j := &jobs{dir: t.TempDir(), most: 10, life: time.Hour}
	add := func(id, state string, size int) error {
		x := &job{ID: id, account: "ann", State: state}
		j.add(x)
		return j.keep(x, make([]byte, size))
	}
	require.NoError(t, add("a", sending, 6))
	require.NoError(t, add("b", done, 4))
	assert.ErrorIs(t, add("c", making, 5), errNoRoom, "what is being sent must stay")
	assert.FileExists(t, j.path("b"), "nobody loses a result for nothing")
	assert.NoError(t, add("d", making, 4))
	assert.NoFileExists(t, j.path("b"))
	assert.FileExists(t, j.path("a"))

	j = &jobs{dir: filepath.Join(j.dir, "none"), most: 10, life: time.Hour}
	assert.Error(t, add("a", making, 9))
	assert.Zero(t, j.all[0].kept, "what was not saved takes no room")
}

func TestStopDuringAnExport(t *testing.T) {
	f, hook := newExports(t)
	hold := make(chan struct{})
	defer close(hold)
	f.prints.set(func() { f.prints.hold = hold })
	f.prints.allow("bb_ann")
	require.NoError(t, f.st.SetBambuddyKey(t.Context(), f.keys, f.ann.ID, "bb_ann"))
	f.start(f.ann, hook, `{"to":"bambuddy"}`)
	require.Eventually(t, func() bool { f.prints.mu.Lock(); defer f.prints.mu.Unlock(); return f.prints.arrived == 1 }, 10*time.Second, time.Millisecond)
	assert.Len(t, f.kept(), 1)
	f.stop()
	begin := time.Now()
	f.Wait()
	assert.Less(t, time.Since(begin), 5*time.Second)
	assert.Empty(t, f.kept())
}

func TestDefaultFolder(t *testing.T) {
	f, _ := newExports(t)
	folder := func(p *person) string {
		var a struct{ Folder json.RawMessage }
		f.as(p, "GET", "/api/v1/bambuddy", "").json(t, 200, &a)
		return string(a.Folder)
	}
	const target = "/api/v1/bambuddy/folder"
	assert.Equal(t, "null", folder(f.bob))
	for _, bad := range []string{``, `{}`, `null`, `{"id":7}`, `{"id":0,"path":"x"}`, `{"id":-7,"path":"x"}`, `{"id":7,"path":""}`, `{"id":"7","path":"x"}`, `{"id":7,"path":"x","y":1}`,
		`{"id":7,"path":"` + strings.Repeat("x", maxFolderPath+1) + `"}`} {
		assert.Equal(t, "bad_query", f.as(f.bob, "PUT", target, bad).code(), "%.40s", bad)
	}
	assert.Equal(t, "null", folder(f.bob))
	for _, path := range []string{"Lids", "Kitchen/Lids <b>"} {
		require.Equal(t, 204, f.as(f.bob, "PUT", target, `{"id":7,"path":"`+path+`"}`).StatusCode)
	}
	assert.JSONEq(t, `{"id":7,"path":"Kitchen/Lids <b>"}`, folder(f.bob))
	assert.Equal(t, "null", folder(f.ann))
	assert.Equal(t, 204, f.as(f.bob, "DELETE", "/api/v1/bambuddy/key", "").StatusCode)
	assert.NotEqual(t, "null", folder(f.bob), "it stays without a key")
	assert.Equal(t, 204, f.as(f.bob, "DELETE", target, "").StatusCode)
	assert.Equal(t, "null", folder(f.bob))
	f.bambuddy = nil
	assert.Equal(t, "bambuddy_off", f.as(f.bob, "PUT", target, `{"id":7,"path":"Lids"}`).code())
}

func TestBambuddy(t *testing.T) {
	f, hook := newExports(t)
	about := func(p *person) (a struct {
		On, Key bool
		Problem string
	}) {
		f.as(p, "GET", "/api/v1/bambuddy", "").json(t, 200, &a)
		return a
	}
	target := "/api/v1/files/" + hook + "/3mf"
	assert.False(t, about(f.bob).Key)
	assert.True(t, about(f.bob).On)
	assert.Equal(t, "no_bambuddy_key", f.as(f.bob, "POST", target, `{"to":"bambuddy"}`).code())
	for _, bad := range []string{`{"key":""}`, `{"key":"a b"}`, `{"key":"` + strings.Repeat("x", 201) + `"}`} {
		assert.Equal(t, "bad_key", f.as(f.bob, "PUT", "/api/v1/bambuddy/key", bad).code())
	}
	save := func(p *person, key string) {
		r := f.as(p, "PUT", "/api/v1/bambuddy/key", `{"key":" `+key+` "}`)
		require.Equal(t, 204, r.StatusCode, r.body)
	}
	save(f.bob, "bb_wrong")
	x := f.exported(f.bob, hook, `{"to":"bambuddy"}`)
	assert.Equal(t, []string{broken, "bambuddy_key"}, []string{x.State, x.Error})
	assert.Equal(t, "bambuddy_key", f.as(f.bob, "GET", "/api/v1/bambuddy/folders", "").code())

	save(f.bob, "bb_bob")
	f.prints.allow("bb_bob")
	assert.True(t, about(f.bob).Key)
	assert.False(t, about(f.ann).Key)
	assert.JSONEq(t, `{"folders":[{"id":7,"path":"Lids"}]}`, f.as(f.bob, "GET", "/api/v1/bambuddy/folders", "").body)
	x = f.exported(f.bob, hook, `{"to":"bambuddy","folder":7}`)
	require.Equal(t, done, x.State, x.Message)
	assert.Equal(t, 1, x.BambuddyID)
	assert.Empty(t, x.Result)
	assert.Equal(t, []string{"bb_bob folder_id=7 Hook v1.3mf"}, f.prints.uploaded)
	all := contents(t, f.prints.content)
	assert.Contains(t, all, "Part 2")
	assert.NotContains(t, strings.ToLower(all), "spring")
	assert.Empty(t, f.kept(), "Bambuddy has it")

	for status, code := range map[int]string{403: "bambuddy_rights", 500: "bambuddy_failed", 302: "bambuddy_failed"} {
		f.prints.set(func() { f.prints.status = status })
		x = f.exported(f.bob, hook, `{"to":"bambuddy"}`)
		assert.Equal(t, []string{broken, code}, []string{x.State, x.Error})
		assert.NotContains(t, x.Message, "SECRET")
		r := f.as(f.bob, "GET", "/api/v1/bambuddy/folders", "")
		assert.Equal(t, code, r.code())
		assert.NotContains(t, r.body, "SECRET")
	}
	f.prints.set(func() { f.prints.status = 0 })

	assert.Equal(t, 204, f.as(f.bob, "DELETE", "/api/v1/bambuddy/key", "").StatusCode)
	assert.False(t, about(f.bob).Key)

	f.Server.keys = nil
	assert.Contains(t, about(f.bob).Problem, "LIBRARIAN_KEY")
	assert.Equal(t, "bambuddy_off", f.as(f.bob, "PUT", "/api/v1/bambuddy/key", `{"key":"x"}`).code())
	f.bambuddy = nil
	assert.Contains(t, about(f.bob).Problem, "--bambuddy-url")
	assert.False(t, about(f.bob).On)
	for _, r := range []answer{f.as(f.bob, "GET", "/api/v1/bambuddy/folders", ""), f.as(f.bob, "POST", target, `{"to":"bambuddy"}`)} {
		assert.Equal(t, "bambuddy_off", r.code())
	}
	assert.Equal(t, done, f.exported(f.bob, hook, `{}`).State, "a download needs none of it")
	assert.NotContains(t, f.log.String(), "bb_")
	assert.NotContains(t, f.log.String(), "SECRET")
}

// Between the wish and the sending somebody can lose the design, the key or the account.
func TestSendingLooksAgain(t *testing.T) {
	f, hook := newExports(t)
	f.prints.allow("bb_bob")
	require.NoError(t, f.st.SetBambuddyKey(t.Context(), f.keys, f.bob.ID, "bb_bob"))
	v := f.design(f.ann, "Hook").Current
	send := func(id string) job {
		x := &job{ID: id, File: hook, To: "bambuddy", Name: "Hook v1.3mf", account: f.bob.ID, exported: v, State: making}
		f.jobs.add(x)
		chosen, err := choose(bodies, nil, false)
		require.NoError(t, err)
		f.run(x, v, chosen, nil, nil, func() {})
		got, ok := f.jobs.find(f.bob.ID, id)
		require.True(t, ok)
		return got
	}
	assert.Equal(t, done, send("a").State)
	require.NoError(t, f.st.RemoveTag(t.Context(), f.ann.ID, f.design(f.ann, "Hook").ID, "public"))
	assert.Equal(t, "not_found", send("b").Error)
	f.publish(f.ann, "Hook")
	assert.Equal(t, done, send("c").State)
	require.NoError(t, f.st.DeleteBambuddyKey(t.Context(), f.bob.ID))
	assert.Equal(t, "no_bambuddy_key", send("d").Error)
	require.NoError(t, f.st.SetBambuddyKey(t.Context(), f.keys, f.bob.ID, "bb_bob"))
	require.NoError(t, f.st.SetDisabled(t.Context(), f.bob.ID, true))
	assert.Equal(t, "not_found", send("e").Error)
	own := &job{ID: "own", File: hook, To: "bambuddy", account: f.bob.ID, mine: true, State: making}
	f.jobs.add(own)
	f.run(own, v, []convert.Chosen{{Name: "Body"}}, nil, nil, func() {})
	assert.Equal(t, "not_found", own.Error, "nor their own, once the account is disabled")
	assert.Len(t, f.prints.uploaded, 2)
	assert.Empty(t, f.kept())
}
