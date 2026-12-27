package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/store"
	"github.com/deweysasser/freecad-librarian/internal/work"
)

// ready waits until everything in a person's index is converted.
func (f *fixture) ready(p *person) {
	f.t.Helper()
	f.queue.Note(p.ID)
	require.Eventually(f.t, func() bool {
		all, err := f.st.Versions(f.t.Context())
		require.NoError(f.t, err)
		for _, v := range all {
			if v.Account == p.ID && f.queue.State(v).Status != work.Ready {
				return false
			}
		}
		return true
	}, 20*time.Second, 5*time.Millisecond)
}

// change saves files, by name and content, and waits until they are indexed and converted.
func (f *fixture) change(files ...string) {
	f.t.Helper()
	for i := 0; i < len(files); i += 2 {
		f.put(f.ann, files[i], files[i+1])
	}
	f.index(f.ann)
	f.ready(f.ann)
}

func (f *fixture) version(name string) store.File {
	f.t.Helper()
	all, err := f.st.Versions(f.t.Context())
	require.NoError(f.t, err)
	for _, v := range all {
		if v.Path == name {
			return v
		}
	}
	require.Fail(f.t, "no version "+name)
	return store.File{}
}

// shows checks what Bob gets of a version in every way there is, and what Ann is told.
func (f *fixture) shows(name string, want bool) {
	f.t.Helper()
	v := f.version(name)
	target := "/api/v1/files/" + v.ID
	status, started := 404, 404
	if want {
		status, started = 200, 202
	}
	for _, way := range []string{"", "/mesh", "/thumbnail", "/3mf"} {
		assert.Equal(f.t, status, f.as(f.bob, "GET", target+way, "").StatusCode, name+way)
		assert.Equal(f.t, 200, f.as(f.ann, "GET", target+way, "").StatusCode, name+way)
	}
	r := f.as(f.bob, "POST", target+"/3mf", `{}`)
	assert.Equal(f.t, started, r.StatusCode, name)
	if want {
		var x job
		r.json(f.t, 202, &x)
		x = f.ends(f.bob, x.ID)
		assert.Equal(f.t, done, x.State, x.Message)
		require.Eventually(f.t, func() bool { return f.exporting.count(f.bob.ID) == 0 }, 5*time.Second, time.Millisecond)
	}
	all := f.as(f.bob, "GET", "/api/v1/designs", "").body + f.as(f.bob, "GET", "/api/v1/designs/"+v.Design, "").body
	assert.Equal(f.t, want, strings.Contains(all, v.ID), "listed: "+name)
	for _, mine := range f.design(f.ann, "Rack").Versions {
		if mine.ID == v.ID {
			assert.Equal(f.t, want, *mine.Shared, name)
		}
	}
}

// reason is why Ann is told that others don't see a version.
func (f *fixture) reason(name string) string {
	f.t.Helper()
	v := f.version(name)
	var d struct {
		Versions []struct{ ID, Hidden string }
	}
	f.as(f.ann, "GET", "/api/v1/designs/"+v.Design, "").json(f.t, 200, &d)
	for _, x := range d.Versions {
		if x.ID == v.ID {
			return x.Hidden
		}
	}
	require.Fail(f.t, "not there")
	return ""
}

// rackFixture has a public design "Rack v1" with a private part "Foot", all converted.
func rackFixture(t *testing.T) *fixture {
	f := newFixture(t)
	f.put(f.ann, "Rack v1.FCStd", freecad(t, "parts/Foot.FCStd", "parts/Gone.FCStd"))
	f.put(f.ann, "parts/Foot.FCStd", freecad(t))
	f.put(f.ann, "Diary.FCStd", freecad(t))
	f.index(f.ann)
	f.publish(f.ann, "Rack")
	f.convert()
	f.ready(f.ann)
	f.shows("Rack v1.FCStd", true)
	assert.Empty(t, f.reason("Rack v1.FCStd"))
	return f
}

func TestNewVersionWithANewLink(t *testing.T) {
	f := rackFixture(t)
	f.change("Rack v2.FCStd", freecad(t, "parts/Foot.FCStd"), "Rack v3.FCStd", freecad(t, "parts/Foot.FCStd", "Diary.FCStd"))
	f.shows("Rack v1.FCStd", true)
	f.shows("Rack v2.FCStd", true)
	f.shows("Rack v3.FCStd", false)
	assert.Equal(t, `Others don't see it, as it links to files that you have not agreed to share: "Diary.FCStd".`, f.reason("Rack v3.FCStd"))
	theirs := f.as(f.bob, "GET", "/api/v1/designs/"+f.version("Rack v3.FCStd").Design, "")
	for _, private := range []string{"Diary", "v3", "hidden", "parts/"} {
		assert.NotContains(t, theirs.body, private)
	}

	id := f.design(f.ann, "Rack").ID
	assert.Contains(t, f.as(f.ann, "GET", "/api/v1/designs/"+id+"/sharing", "").body, `"public":true`)
	assert.NotContains(t, f.as(f.ann, "GET", "/api/v1/designs/"+id+"/sharing", "").body, "Diary", "it lists what others see")
	require.Equal(t, 200, f.as(f.ann, "PUT", "/api/v1/designs/"+id+"/tags/public", "").StatusCode)
	f.shows("Rack v3.FCStd", false) // it had the tag already
	require.Equal(t, 200, f.as(f.ann, "DELETE", "/api/v1/designs/"+id+"/tags/public", "").StatusCode)
	assert.Contains(t, f.as(f.ann, "GET", "/api/v1/designs/"+id+"/sharing", "").body, "Diary")
	require.Equal(t, 200, f.as(f.ann, "PUT", "/api/v1/designs/"+id+"/tags/public", "").StatusCode)
	f.shows("Rack v3.FCStd", true)
	assert.Empty(t, f.reason("Rack v3.FCStd"))
}

// An agreed part that starts to link to something else takes all that shows it away: the previews in the
// cache, and what was exported before.
func TestAgreedPartLinksElsewhere(t *testing.T) {
	f := rackFixture(t)
	rack := f.version("Rack v1.FCStd")
	x := f.exported(f.bob, rack.ID, `{}`)
	require.Equal(t, done, x.State)
	mine := f.exported(f.ann, rack.ID, `{}`)

	f.change("parts/Foot.FCStd", freecad(t, "Foot.FCStd")) // other content, and nothing new in it
	f.shows("Rack v1.FCStd", true)
	assert.Equal(t, 200, f.as(f.bob, "GET", x.Result, "").StatusCode)

	f.change("parts/Pin.FCStd", freecad(t, "../Diary.FCStd"), "parts/Foot.FCStd", freecad(t, "Pin.FCStd"))
	f.shows("Rack v1.FCStd", false)
	assert.Contains(t, f.reason("Rack v1.FCStd"), `"Diary.FCStd", "parts/Pin.FCStd"`)
	for _, target := range []string{"/api/v1/jobs/" + x.ID, x.Result, "/api/v1/designs/" + rack.Design} {
		assert.Equal(t, 404, f.as(f.bob, "GET", target, "").StatusCode, target)
	}
	assert.Equal(t, 200, f.as(f.ann, "GET", mine.Result, "").StatusCode)
	for target, want := range map[string]string{
		"/api/v1/designs": `{"designs":[],"next":"","total":0}`, "/api/v1/designs?q=rack&scope=shared": `{"designs":[],"next":"","total":0}`,
		"/api/v1/tags": `{"next":"","tags":[]}`, "/api/v1/folders": `{"folders":[],"next":""}`,
	} {
		assert.JSONEq(t, want, f.as(f.bob, "GET", target, "").body, target)
	}
	assert.Equal(t, []string{"public"}, f.design(f.ann, "Rack").Tags)

	f.change("parts/Foot.FCStd", freecad(t))
	f.shows("Rack v1.FCStd", true)
}

func TestMissingLinkThatAppears(t *testing.T) {
	f := rackFixture(t)
	f.change("Rack v2.FCStd", freecad(t, "parts/Later.FCStd"))
	f.shows("Rack v2.FCStd", false)
	assert.Contains(t, f.reason("Rack v2.FCStd"), "parts/Later.FCStd")
	f.change("parts/Later.FCStd", freecad(t))
	f.shows("Rack v2.FCStd", false)

	f.change("parts/Gone.FCStd", freecad(t)) // its owner was told that this will show
	f.shows("Rack v1.FCStd", true)
	f.change("parts/Gone.FCStd", freecad(t, "../Diary.FCStd"))
	f.shows("Rack v1.FCStd", false)
}

// What a version links to can't be told, so nobody knows what it shows.
func TestLinksThatCannotBeRead(t *testing.T) {
	f := rackFixture(t)
	f.change("Rack v2.FCStd", "no zip file")
	f.shows("Rack v2.FCStd", false)
	assert.Contains(t, f.reason("Rack v2.FCStd"), "can't be told")
}

// Between a save and the next index others get what was shared before, or nothing.
func TestSavedButNotIndexed(t *testing.T) {
	f := rackFixture(t)
	target := "/api/v1/files/" + f.version("Rack v1.FCStd").ID
	before := f.as(f.bob, "GET", target+"/mesh", "")
	for _, c := range [][2]string{
		{"parts/Foot.FCStd", freecad(t, "../Diary.FCStd")},
		{"Rack v1.FCStd", freecad(t, "parts/Foot.FCStd", "Diary.FCStd")},
	} {
		was, err := os.ReadFile(filepath.Join(f.root, "ann", c[0]))
		require.NoError(t, err)
		f.put(f.ann, c[0], c[1])
		f.queue.Note(f.ann.ID)
		x := f.exported(f.bob, f.version("Rack v1.FCStd").ID, `{}`)
		assert.Equal(t, "changed", x.Error, c[0])
		if r := f.as(f.bob, "GET", target+"/mesh", ""); r.StatusCode == 200 {
			assert.Equal(t, before.body, r.body)
		}
		if c[0] == "Rack v1.FCStd" {
			assert.Equal(t, 404, f.as(f.bob, "GET", target, "").StatusCode)
		}
		f.put(f.ann, c[0], string(was))
		f.index(f.ann)
		f.ready(f.ann)
	}
}

// A request may have been let in just before the index moved on, and get its answer after.
func TestAnswerIsForWhatWasDecided(t *testing.T) {
	f := rackFixture(t)
	let, err := f.st.File(t.Context(), store.Viewer{Account: f.bob.ID}, f.version("Rack v1.FCStd").ID)
	require.NoError(t, err)
	f.change("parts/Foot.FCStd", freecad(t, "../Diary.FCStd"))
	_, err = f.queue.Mesh(let)
	assert.ErrorIs(t, err, work.ErrNotReady)
	_, err = f.queue.Thumbnail(let)
	assert.ErrorIs(t, err, work.ErrNotReady)
	assert.Equal(t, work.State{Status: work.Waiting}, f.queue.State(let))
	chosen, err := choose(bodies, nil, false)
	require.NoError(t, err)
	_, err = f.queue.Export(t.Context(), f.bob.ID, let, chosen)
	assert.ErrorIs(t, err, work.ErrNotReady)
	// The queue asks again itself.
	_, err = f.queue.Export(t.Context(), f.bob.ID, f.version("Rack v1.FCStd"), chosen)
	assert.ErrorIs(t, err, store.ErrNotFound)
}
