package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/bambuddy"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

// newSent has the public design "Hook" of ann in the versions 1 to 3, all converted, and a key for each person. It
// gives the IDs of the files, by version.
func newSent(t *testing.T) (*fixture, map[string]string) {
	f := newFixture(t)
	for _, v := range []string{"v1", "v2", "v10"} {
		f.put(f.ann, "Hook "+v+".FCStd", "hook "+v)
	}
	f.index(f.ann)
	f.publish(f.ann, "Hook")
	f.convert()
	files := map[string]string{}
	for _, v := range f.design(f.ann, "Hook").Versions {
		require.Eventually(t, func() bool { return f.queue.State(v).Status == "ready" }, 20*time.Second, 5*time.Millisecond)
		files[v.Version] = v.ID
	}
	f.prints.set(func() { f.prints.users = map[string]int{"bb_ann": 1, "bb_bob": 2, "bb_admin": 9} })
	for _, p := range []*person{f.ann, f.bob} {
		f.prints.allow("bb_" + p.Name)
		require.NoError(t, f.st.SetBambuddyKey(t.Context(), f.keys, p.ID, "bb_"+p.Name))
	}
	f.prints.allow("bb_admin")
	return f, files
}

// delivers sends a file, which must succeed, and removes others, as the person sees them now.
func (f *fixture) delivers(p *person, file string, remove ...sentFile) job {
	f.t.Helper()
	x := f.exported(p, file, wish(remove...))
	require.Equal(f.t, done, x.State, x.Message)
	return x
}

func wish(remove ...sentFile) string {
	list := []removal{}
	for _, r := range remove {
		list = append(list, removal{r.ID, r.Seen})
	}
	b, _ := json.Marshal(map[string]any{"to": "bambuddy", "folder": 7, "remove": list})
	return string(b)
}

func (f *fixture) sent(p *person, file string) []sentFile {
	f.t.Helper()
	var a struct{ Sent []sentFile }
	f.as(p, "GET", "/api/v1/files/"+file+"/sent", "").json(f.t, 200, &a)
	return a.Sent
}

func states(x job) (out []string) {
	for _, r := range x.Removals {
		out = append(out, r.State)
	}
	return out
}

func summary(all []sentFile) (out []string) {
	for _, s := range all {
		out = append(out, fmt.Sprintf("%d %s %s %v", s.ID, s.Version, s.Order, s.Ticked))
	}
	return out
}

func TestSentFiles(t *testing.T) {
	f, files := newSent(t)
	assert.JSONEq(t, `{"sent":[]}`, f.as(f.ann, "GET", "/api/v1/files/"+files["v2"]+"/sent", "").body)
	for _, v := range []string{"v1", "v2", "v10"} {
		f.delivers(f.ann, files[v])
	}
	f.delivers(f.bob, files["v1"])
	assert.Equal(t, []string{"3 v10 newer false", "2 v2 same false", "1 v1 older false"}, summary(f.sent(f.ann, files["v2"])), "nothing is ticked without the setting")
	assert.Equal(t, []string{"4 v1 older false"}, summary(f.sent(f.bob, files["v2"])), "only what he sent himself")

	const setting = "/api/v1/bambuddy/remove-older"
	older := func(p *person) bool {
		var a struct {
			Older *bool `json:"remove_older"`
		}
		f.as(p, "GET", "/api/v1/bambuddy", "").json(t, 200, &a)
		require.NotNil(t, a.Older)
		return *a.Older
	}
	assert.False(t, older(f.ann))
	assert.Equal(t, 204, f.as(f.ann, "PUT", setting, "").StatusCode)
	assert.True(t, older(f.ann))
	assert.False(t, older(f.bob))
	assert.Equal(t, []string{"3 v10 newer false", "2 v2 same false", "1 v1 older true"}, summary(f.sent(f.ann, files["v2"])))
	assert.Equal(t, []string{"3 v10 same false", "2 v2 older true", "1 v1 older true"}, summary(f.sent(f.ann, files["v10"])), "10 is more than 2")

	// The setting alone removes nothing.
	f.prints.removals()
	x := f.delivers(f.ann, files["v10"])
	assert.Empty(t, x.Removals)
	assert.Empty(t, f.prints.removals())

	all := f.sent(f.ann, files["v10"])
	x = f.delivers(f.ann, files["v10"], all[2], all[3])
	assert.Equal(t, []outcome{{2, "Hook v2.3mf", trashed, ""}, {1, "Hook v1.3mf", trashed, ""}}, x.Removals)
	assert.Equal(t, []string{"DELETE library/files/2", "DELETE library/files/1"}, f.prints.removals(), "one by one, by ID, and nothing else")
	assert.Equal(t, []string{"6 v10 same false", "5 v10 same false", "3 v10 same false"}, summary(f.sent(f.ann, files["v10"])))

	assert.Equal(t, 204, f.as(f.ann, "DELETE", setting, "").StatusCode)
	assert.False(t, older(f.ann))
	f.bambuddy = nil
	assert.Equal(t, "bambuddy_off", f.as(f.ann, "PUT", setting, "").code())
	assert.Equal(t, "bambuddy_off", f.as(f.ann, "GET", "/api/v1/files/"+files["v1"]+"/sent", "").code())
}

// Each of these is shown with what has happened, is not ticked, and is not removed by somebody who has not seen it so.
func TestSentFilesThatChanged(t *testing.T) {
	f, files := newSent(t)
	require.NoError(t, f.st.SetRemoveOlder(t.Context(), f.ann.ID, true))
	f.prints.set(func() { f.prints.admin = true })
	for name, c := range map[string]struct {
		change  func(p *printed)
		problem string // "" if it can be removed all the same, by one who has seen it
	}{
		"renamed":       {func(p *printed) { p.name = "Mine.3mf" }, ""},
		"moved":         {func(p *printed) { p.folder, p.folderName = 8, "Attic" }, ""},
		"moved out":     {func(p *printed) { p.folder = 0 }, ""},
		"other content": {func(p *printed) { p.sha256 = sha("x") }, otherContent},
		"no hash":       {func(p *printed) { p.sha256 = "" }, otherContent},
		"other size":    {func(p *printed) { p.size++ }, otherContent},
		"another user":  {func(p *printed) { p.user = 5 }, otherUser},
		"external":      {func(p *printed) { p.path = "/mnt/nas/Hook v1.3mf" }, isExternal},
	} {
		t.Run(name, func(t *testing.T) {
			id := f.delivers(f.ann, files["v1"]).BambuddyID
			find := func() sentFile {
				for _, s := range f.sent(f.ann, files["v2"]) {
					if s.ID == id {
						return s
					}
				}
				require.Fail(t, "it is not listed")
				return sentFile{}
			}
			before := find()
			require.True(t, before.Ticked)
			f.prints.mu.Lock()
			c.change(f.prints.files[id])
			f.prints.mu.Unlock()
			now := find()
			assert.False(t, now.Ticked)
			assert.Equal(t, c.problem, now.Problem)
			assert.Equal(t, c.problem == "", now.Seen != "")
			assert.True(t, now.Problem != "" || now.Moved || now.SentAs != "")
			f.prints.removals()

			reason := c.problem
			if reason == "" {
				reason = otherNow
			}
			x := f.delivers(f.ann, files["v2"], before)
			assert.Equal(t, []outcome{{id, "Hook v1.3mf", kept, reason}}, x.Removals)
			assert.Empty(t, f.prints.removals())
			if c.problem == "" {
				assert.Equal(t, []string{trashed}, states(f.delivers(f.ann, files["v2"], now)))
				assert.Equal(t, []string{fmt.Sprint("DELETE library/files/", id)}, f.prints.removals())
			}
		})
	}
}

// Nothing is removed unless the new file is surely there.
func TestNothingRemovedWithoutArrival(t *testing.T) {
	f, files := newSent(t)
	f.delivers(f.ann, files["v1"])
	old := f.sent(f.ann, files["v2"])
	f.prints.removals()
	for _, status := range []int{403, 404, 500, 502, 504} {
		f.prints.set(func() { f.prints.failUpload = status })
		x := f.exported(f.ann, files["v2"], wish(old...))
		assert.Equal(t, broken, x.State)
		assert.Empty(t, x.Removals)
		assert.Empty(t, f.prints.asked, "it is not even asked: %d", status)
	}
	f.prints.set(func() { f.prints.failUpload = 0 })
	f.prints.set(func() { f.prints.lose = true }) // it has arrived, but the answer hasn't
	assert.Equal(t, "bambuddy_failed", f.exported(f.ann, files["v2"], wish(old...)).Error)
	assert.Empty(t, f.prints.asked)
	f.prints.set(func() { f.prints.lose = false })
	assert.Equal(t, []string{"1 v1 older false"}, summary(f.sent(f.ann, files["v2"])), "what may not be there is not remembered")
}

// Whatever a request says, only the person's own entries of this design count.
func TestRemovalsOfOthers(t *testing.T) {
	f, files := newSent(t)
	f.put(f.ann, "Lid v1.FCStd", "lid")
	f.index(f.ann)
	f.queue.Note(f.ann.ID)
	lid := f.design(f.ann, "Lid").Current
	require.Eventually(t, func() bool { return f.queue.State(lid).Status == "ready" }, 20*time.Second, 5*time.Millisecond)

	theirs := f.delivers(f.ann, files["v1"]).BambuddyID
	other := f.delivers(f.ann, lid.ID).BambuddyID
	f.prints.set(func() { f.prints.users["bb_bob"] = 1 }) // even where Bambuddy would allow it
	hers, lids := f.sent(f.ann, files["v2"])[0], f.sent(f.ann, lid.ID)[0]
	f.prints.removals()
	unknown := sentFile{ID: 77, Seen: "x"}
	x := f.delivers(f.bob, files["v2"], hers, unknown)
	assert.Equal(t, []outcome{{ID: theirs, State: kept, Reason: notSent}, {ID: 77, State: kept, Reason: notSent}}, x.Removals)
	x = f.delivers(f.ann, files["v2"], lids)
	assert.Equal(t, []outcome{{ID: other, State: kept, Reason: notSent}}, x.Removals)
	assert.Empty(t, f.prints.removals())

	target := "/api/v1/files/" + files["v2"] + "/3mf"
	for _, bad := range []string{
		`{"remove":[{"id":1,"seen":"x"}]}`,
		`{"to":"bambuddy","remove":[{"id":1}]}`,
		`{"to":"bambuddy","remove":[{"id":0,"seen":"x"}]}`,
		`{"to":"bambuddy","remove":[{"id":-1,"seen":"x"}]}`,
		`{"to":"bambuddy","remove":[{"id":1,"seen":"x"},{"id":1,"seen":"x"}]}`,
		`{"to":"bambuddy","remove":[1]}`,
		`{"to":"bambuddy","remove":"all"}`,
	} {
		assert.Equal(t, "bad_query", f.as(f.ann, "POST", target, bad).code(), bad)
	}
	assert.False(t, removable(make([]removal, maxRemovals+1), true))

	// Entries belong to one address, as another server has other files with these IDs.
	elsewhere, err := bambuddy.Parse(f.bambuddy.Base.String() + "/")
	require.NoError(t, err)
	assert.Equal(t, f.bambuddy.Address(), elsewhere.Address())
	was := f.bambuddy.Address()
	require.NoError(t, f.st.AddSent(t.Context(), store.Sent{Account: f.ann.ID, Server: was + "/other", ID: 5000, Design: lid.Design, File: "Lid v0.FCStd", Name: "x"}))
	assert.Equal(t, []string{fmt.Sprint(other, " v1 same false")}, summary(f.sent(f.ann, lid.ID)))
	x = f.delivers(f.ann, lid.ID, sentFile{ID: 5000, Seen: "x"})
	assert.Equal(t, notSent, x.Removals[0].Reason)
	assert.Empty(t, f.prints.removals())
}

func TestRemovalRights(t *testing.T) {
	f, files := newSent(t)
	require.NoError(t, f.st.SetRemoveOlder(t.Context(), f.ann.ID, true))
	f.delivers(f.ann, files["v1"])
	f.delivers(f.ann, files["v1"])
	old := f.sent(f.ann, files["v2"])
	require.Len(t, old, 2)

	// The key of an administrator can remove everything, but it is not who sent this.
	for _, key := range []string{"bb_admin", "bb_bob"} {
		require.NoError(t, f.st.SetBambuddyKey(t.Context(), f.keys, f.ann.ID, key))
		for _, s := range f.sent(f.ann, files["v2"]) {
			assert.Equal(t, otherUser, s.Problem)
			assert.False(t, s.Ticked)
		}
		x := f.delivers(f.ann, files["v10"], old...)
		assert.Len(t, x.Removals, 2)
		assert.Equal(t, otherUser, x.Removals[0].Reason)
	}
	require.NoError(t, f.st.SetBambuddyKey(t.Context(), f.keys, f.ann.ID, "bb_ann"))
	mine := func() (n int) {
		for _, s := range f.sent(f.ann, files["v2"]) {
			if s.Ticked {
				n++
			}
		}
		return n
	}
	assert.Equal(t, 2, mine(), "they are not forgotten")

	f.prints.set(func() { f.prints.noDelete = true })
	assert.Zero(t, mine())
	assert.Contains(t, f.delivers(f.ann, files["v10"], old...).Removals[1].Reason, "does not let this API key delete files")
	f.prints.set(func() { f.prints.noDelete = false })
	assert.Empty(t, f.prints.removals())

	f.prints.set(func() { f.prints.refuse = 403 })
	x := f.delivers(f.ann, files["v10"], old...)
	assert.Contains(t, x.Removals[1].Reason, "“Manage Library”")
	assert.Len(t, f.prints.removals(), 1, "it doesn't go on")
	f.prints.set(func() { f.prints.refuse = 0 })

	f.prints.set(func() { f.prints.noRead = true })
	x = f.delivers(f.ann, files["v10"], old...)
	assert.Contains(t, x.Unconfirmed, "“Read Status”")
	assert.Equal(t, []string{kept, kept}, states(x))
	r := f.as(f.ann, "GET", "/api/v1/files/"+files["v2"]+"/sent", "")
	assert.Equal(t, "bambuddy_rights", r.code())
	assert.Empty(t, f.prints.removals())
	f.prints.set(func() { f.prints.noRead = false })

	assert.NotContains(t, r.body+fmt.Sprint(x), "SECRET")
	assert.NotContains(t, f.log.String(), "SECRET")
	assert.NotContains(t, f.log.String(), "bb_")
}

func TestRemovalEnds(t *testing.T) {
	f, files := newSent(t)
	for range 4 {
		f.delivers(f.ann, files["v1"])
	}
	old := f.sent(f.ann, files["v2"])

	// Gone already, or put in the trash there: forgotten without a word.
	f.prints.set(func() { f.prints.files[4].trashed = true })
	delete(f.prints.files, 3)
	x := f.delivers(f.ann, files["v2"], old[0], old[1])
	assert.Empty(t, x.Removals)
	assert.Empty(t, f.prints.removals())
	known := func() (ids []int) {
		all, err := f.st.SentOf(t.Context(), f.ann.ID, f.bambuddy.Address(), f.design(f.ann, "Hook").ID)
		require.NoError(t, err)
		for _, s := range all {
			ids = append(ids, s.ID)
		}
		return ids
	}
	assert.Equal(t, []int{5, 2, 1}, known())

	// Nobody knows what came of it.
	f.prints.set(func() { f.prints.hangUp = true })
	x = f.delivers(f.ann, files["v2"], old[2], old[3])
	require.Len(t, x.Removals, 2)
	assert.Equal(t, []string{unknown, kept}, []string{x.Removals[0].State, x.Removals[1].State})
	assert.Contains(t, x.Removals[0].Reason, "the connection broke off")
	assert.Equal(t, []string{"DELETE library/files/2"}, f.prints.removals())
	f.prints.set(func() { f.prints.hangUp = false })
	assert.Equal(t, []string{"6 v2 same false", "5 v2 same false", "1 v1 older false"}, summary(f.sent(f.ann, files["v2"])), "it was in the trash")
	assert.Equal(t, []int{6, 5, 1}, known())

	// It changes between the send and its removal.
	f.prints.set(func() {
		f.prints.before = func(r *http.Request) {
			if r.URL.Path == "/api/v1/auth/me" {
				f.prints.files[1].name = "Kept.3mf" // the lock is held here
			}
		}
	})
	x = f.delivers(f.ann, files["v2"], old[3])
	assert.Equal(t, otherNow, x.Removals[0].Reason)
	f.prints.set(func() { f.prints.before = nil })
	assert.Empty(t, f.prints.removals())

	// An ID can come again once its file is purged. That is the new file.
	f.prints.set(func() { f.prints.files = map[int]*printed{} })
	f.prints.set(func() { f.prints.uploaded = nil })
	assert.Empty(t, f.sent(f.ann, files["v2"]), "this forgets it")
	x = f.delivers(f.ann, files["v2"], old[3])
	assert.Equal(t, 1, x.BambuddyID)
	assert.Equal(t, isNew, x.Removals[0].Reason)
	assert.Empty(t, f.prints.removals())
	assert.Equal(t, []string{"1 v2 same false"}, summary(f.sent(f.ann, files["v2"])))
}

// Without users in Bambuddy, all files are nobody's.
func TestRemovalWithoutUsers(t *testing.T) {
	f, files := newSent(t)
	f.prints.set(func() { f.prints.users["bb_ann"] = 0 })
	f.delivers(f.ann, files["v1"])
	assert.Equal(t, []string{trashed}, states(f.delivers(f.ann, files["v2"], f.sent(f.ann, files["v2"])...)))
}

// What is made private meanwhile is neither sent nor listed, but a token that may send may remove.
func TestRemovalAccess(t *testing.T) {
	f, files := newSent(t)
	f.delivers(f.bob, files["v1"])
	old := f.sent(f.bob, files["v2"])
	f.prints.removals()
	require.NoError(t, f.st.RemoveTag(t.Context(), f.ann.ID, f.design(f.ann, "Hook").ID, "public"))
	assert.Equal(t, 404, f.as(f.bob, "GET", "/api/v1/files/"+files["v2"]+"/sent", "").StatusCode)
	assert.Equal(t, 404, f.as(f.bob, "POST", "/api/v1/files/"+files["v2"]+"/3mf", wish(old...)).StatusCode)
	assert.Empty(t, f.prints.asked)
	f.publish(f.ann, "Hook")
	assert.Equal(t, []string{trashed}, states(f.delivers(f.bob, files["v2"], old...)))
}

// A 2xx with an ID is not enough: nothing is remembered or removed unless the new file is found there.
func TestArrivalIsConfirmed(t *testing.T) {
	f, files := newSent(t)
	f.delivers(f.ann, files["v1"])
	f.delivers(f.ann, files["v1"])
	old := f.sent(f.ann, files["v2"])
	before, err := f.st.SentOf(t.Context(), f.ann.ID, f.bambuddy.Address(), f.design(f.ann, "Hook").ID)
	require.NoError(t, err)
	require.Len(t, before, 2)
	f.prints.set(func() { f.prints.admin = true })
	f.prints.set(func() {
		f.prints.files[77] = &printed{name: "other.3mf", path: "archive/x.3mf", sha256: sha("x"), size: 1, user: 1}
	})
	same := func(why string) {
		t.Helper()
		assert.Empty(t, f.prints.removals(), why)
		now, err := f.st.SentOf(t.Context(), f.ann.ID, f.bambuddy.Address(), f.design(f.ann, "Hook").ID)
		require.NoError(t, err)
		assert.Equal(t, before, now, why)
	}
	for _, c := range []struct {
		status int
		answer string
	}{{200, `{"id":999}`}, {202, `{"id":998}`}, {200, `{"id":77,"filename":"other.3mf","file_size":1}`}, {200, `{"id":1}`}} {
		f.prints.set(func() { f.prints.claimed, f.prints.claim = c.status, c.answer })
		x := f.delivers(f.ann, files["v2"], old...)
		assert.NotEmpty(t, x.Unconfirmed, c.answer)
		assert.Equal(t, []string{kept, kept}, states(x))
		assert.Equal(t, []outcome{{2, "Hook v1.3mf", kept, notConfirmed}, {1, "Hook v1.3mf", kept, notConfirmed}}, x.Removals)
		same(c.answer)
		x = f.delivers(f.ann, files["v2"])
		assert.NotEmpty(t, x.Unconfirmed, "without ticks: %s", c.answer)
		assert.Empty(t, x.Removals)
		same(c.answer)
	}
	f.prints.set(func() { f.prints.claim = "" })

	// It is there, but not as it should be.
	for name, change := range map[string]func(*printed){
		"size":     func(p *printed) { p.size++ },
		"content":  func(p *printed) { p.sha256 = sha("x") },
		"no hash":  func(p *printed) { p.sha256 = "" },
		"owner":    func(p *printed) { p.user = 5 },
		"external": func(p *printed) { p.path = "/mnt/nas/Hook v2.3mf" },
	} {
		f.prints.set(func() {
			f.prints.before = func(r *http.Request) {
				if r.URL.Path == "/api/v1/auth/me" {
					change(f.prints.files[len(f.prints.uploaded)])
				}
			}
		})
		x := f.delivers(f.ann, files["v2"], old...)
		f.prints.set(func() { f.prints.before = nil })
		assert.NotEmpty(t, x.Unconfirmed, name)
		same(name)
	}

	// Only the lookup fails: the send counts, with or without ticks.
	for _, ticks := range [][]sentFile{nil, old} {
		f.prints.set(func() { f.prints.noRead = true })
		x := f.delivers(f.ann, files["v2"], ticks...)
		assert.Contains(t, x.Unconfirmed, "“Read Status”")
		assert.Positive(t, x.BambuddyID)
		assert.Len(t, x.Removals, len(ticks))
		f.prints.set(func() { f.prints.noRead = false })
		same("no right")
		f.prints.set(func() { f.prints.before = func(*http.Request) { panic(http.ErrAbortHandler) } })
		x = f.delivers(f.ann, files["v2"], ticks...)
		assert.Contains(t, x.Unconfirmed, "the connection broke off")
		f.prints.set(func() { f.prints.before = nil })
		same("no answer")
	}
	x := f.delivers(f.ann, files["v2"], old...)
	assert.Empty(t, x.Unconfirmed)
	assert.Equal(t, []string{trashed, trashed}, states(x))
}

// Bambuddy uses an ID again once its file is purged. The entry of that file gives way to the new one, whatever its design.
func TestIDThatComesAgain(t *testing.T) {
	f, files := newSent(t)
	f.put(f.ann, "Lid v1.FCStd", "lid")
	f.index(f.ann)
	f.queue.Note(f.ann.ID)
	lid := f.design(f.ann, "Lid").Current
	require.Eventually(t, func() bool { return f.queue.State(lid).Status == "ready" }, 20*time.Second, 5*time.Millisecond)
	f.delivers(f.ann, files["v1"])
	c := f.choice(f.ann, lid.ID)
	x := f.exported(f.ann, lid.ID, strings.Replace(c.of("Body"), "{", `{"to":"bambuddy",`, 1)) // other content than Hook has
	require.Equal(t, 2, x.BambuddyID)
	require.Empty(t, x.Unconfirmed)

	delete(f.prints.files, 2)
	f.prints.set(func() { f.prints.uploaded = f.prints.uploaded[:1] })
	old := f.sent(f.ann, files["v2"])
	require.Len(t, old, 1)
	x = f.delivers(f.ann, files["v2"], old...)
	assert.Equal(t, 2, x.BambuddyID)
	assert.Empty(t, x.Unconfirmed)
	assert.Equal(t, []string{trashed}, states(x))
	assert.Equal(t, []string{"2 v2 same false"}, summary(f.sent(f.ann, files["v2"])))
	assert.Empty(t, f.sent(f.ann, lid.ID))
}

// If Bambuddy removes one for good, no other is tried.
func TestRemovedForGood(t *testing.T) {
	f, files := newSent(t)
	for range 3 {
		f.delivers(f.ann, files["v1"])
	}
	old := f.sent(f.ann, files["v2"])
	f.prints.removals()
	f.prints.set(func() { f.prints.forGood = true })
	x := f.delivers(f.ann, files["v2"], old...)
	assert.Equal(t, []string{deleted, kept, kept}, states(x))
	assert.Contains(t, x.Removals[1].Reason, "nothing more was tried")
	assert.Len(t, f.prints.removals(), 1)
	assert.Equal(t, []string{"4 v2 same false", "2 v1 older false", "1 v1 older false"}, summary(f.sent(f.ann, files["v2"])))
}

// What Bambuddy has is remembered although the server stops just then, and nothing more is removed.
func TestStopAfterArrival(t *testing.T) {
	f, files := newSent(t)
	f.delivers(f.ann, files["v1"])
	old := f.sent(f.ann, files["v2"])
	f.prints.removals()
	f.prints.set(func() { f.prints.before = func(*http.Request) { f.stop() } })
	f.start(f.ann, files["v2"], wish(old...))
	require.Eventually(t, func() bool { return f.life.Err() != nil }, 20*time.Second, time.Millisecond)
	begin := time.Now()
	f.Wait()
	assert.Less(t, time.Since(begin), 5*time.Second)
	assert.Empty(t, f.prints.removals())
	all, err := f.st.SentOf(t.Context(), f.ann.ID, f.bambuddy.Address(), f.design(f.ann, "Hook").ID)
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, 2, all[0].ID)
}

// Once the server is to stop, nothing more is removed, and that is known.
func TestStopBeforeARemoval(t *testing.T) {
	f, files := newSent(t)
	f.delivers(f.ann, files["v1"])
	old := f.sent(f.ann, files["v2"])
	f.stop()
	x := &job{ID: "x", account: f.ann.ID}
	was, err := f.st.SentOf(t.Context(), f.ann.ID, f.bambuddy.Address(), f.design(f.ann, "Hook").ID)
	require.NoError(t, err)
	gone, o, stop := f.remove(x, "bb_ann", bambuddy.User{ID: 1, CanDelete: true}, was[0], old[0].Seen)
	assert.False(t, gone)
	assert.Equal(t, kept, o.State, "it never left")
	assert.Error(t, stop)
	assert.Empty(t, f.prints.removals())
}

func TestOutlast(t *testing.T) {
	life, stop := context.WithCancel(t.Context())
	ctx, cancel := outlast(life, 500*time.Millisecond) // long enough for a slow run to look
	defer cancel()
	stop()
	assert.NoError(t, ctx.Err())
	<-ctx.Done()
	ctx, cancel = outlast(t.Context(), time.Hour)
	cancel()
	assert.Error(t, ctx.Err())
}

func TestListOfAnotherRun(t *testing.T) {
	f, files := newSent(t)
	f.delivers(f.ann, files["v1"])
	old := f.sent(f.ann, files["v2"])
	f.secret = []byte("another") // as after a new start
	for _, seen := range []string{old[0].Seen, "x"} {
		old[0].Seen = seen
		assert.Equal(t, []outcome{{1, "Hook v1.3mf", kept, outOfDate}}, f.delivers(f.ann, files["v2"], old[0]).Removals)
	}
	assert.Equal(t, "The list is out of date. Load it again.", outOfDate)
}

// A file without a version can be the current one.
func TestNoVersionIsNotTicked(t *testing.T) {
	f, files := newSent(t)
	require.NoError(t, f.st.SetRemoveOlder(t.Context(), f.ann.ID, true))
	f.put(f.ann, "Hook.FCStd", "hook without")
	f.index(f.ann)
	f.queue.Note(f.ann.ID)
	var plain string
	for _, v := range f.design(f.ann, "Hook").Versions {
		if v.Version == "" {
			plain = v.ID
			require.Eventually(t, func() bool { return f.queue.State(v).Status == "ready" }, 20*time.Second, 5*time.Millisecond)
		}
	}
	require.NotEmpty(t, plain)
	f.delivers(f.ann, plain)
	f.delivers(f.ann, files["v1"])
	assert.Equal(t, []string{"2 v1 older true", "1  older false"}, summary(f.sent(f.ann, files["v2"])))
}
