package web

import (
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/store"
)

// sees gives the names of the exports and notes of Ann's Rack that Bob sees, after checking that every way agrees.
func (f *fixture) seesOf(names ...string) (seen []string) {
	f.t.Helper()
	d := f.design(f.ann, "Rack")
	theirs := f.as(f.bob, "GET", "/api/v1/designs/"+d.ID, "").body
	sharing := f.as(f.ann, "GET", "/api/v1/designs/"+d.ID+"/sharing", "").body
	exports := 0
	for _, x := range slices.Concat(d.Exports, d.LooseExports, d.Notes) {
		got := f.as(f.bob, "GET", "/api/v1/files/"+x.ID, "").StatusCode == 200
		assert.Equal(f.t, got, *x.Shared, x.Path)
		assert.Equal(f.t, got, strings.Contains(theirs, x.ID), x.Path)
		assert.Equal(f.t, got, strings.Contains(sharing, x.ID), x.Path)
		assert.Equal(f.t, got, f.why(x.ID) == "", x.Path)
		if x.Kind == store.KindNote {
			found := f.as(f.bob, "GET", "/api/v1/designs?q="+url.QueryEscape(word(x.Path)), "").body
			assert.Equal(f.t, got, strings.Contains(found, d.ID), "found by a word in "+x.Path)
		} else if got {
			exports++
		}
		if got && slices.Contains(names, x.Path) {
			seen = append(seen, x.Path)
		}
	}
	var card struct{ Designs []struct{ Exports int } }
	f.as(f.bob, "GET", "/api/v1/designs?q=rack", "").json(f.t, 200, &card)
	require.Len(f.t, card.Designs, 1)
	assert.Equal(f.t, exports, card.Designs[0].Exports)
	slices.Sort(seen)
	return seen
}

// word is one that only the note at p has.
func word(p string) string {
	return "zz" + strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, strings.ToLower(p))
}

// why is the reason that Ann gets for a file of Rack that others don't see.
func (f *fixture) why(id string) string {
	f.t.Helper()
	type file struct{ ID, Hidden string }
	var d struct {
		Versions, Exports, Notes []file
		Loose                    []file `json:"loose_exports"`
	}
	f.as(f.ann, "GET", "/api/v1/designs/"+f.design(f.ann, "Rack").ID, "").json(f.t, 200, &d)
	for _, x := range slices.Concat(d.Versions, d.Exports, d.Loose, d.Notes) {
		if x.ID == id {
			return x.Hidden
		}
	}
	require.Fail(f.t, "not there")
	return ""
}

func (f *fixture) idOf(name string) string {
	f.t.Helper()
	d := f.design(f.ann, "Rack")
	for _, x := range slices.Concat(d.Exports, d.LooseExports, d.Notes) {
		if x.Path == name {
			return x.ID
		}
	}
	require.Fail(f.t, "no "+name)
	return ""
}

func (f *fixture) save(names ...string) {
	f.t.Helper()
	for _, name := range names {
		f.put(f.ann, name, "made: "+word(name))
	}
}

func (f *fixture) gone(name string) {
	f.t.Helper()
	require.NoError(f.t, os.Remove(filepath.Join(f.root, "ann", name)))
}

func (f *fixture) shareAgain() {
	f.t.Helper()
	target := "/api/v1/designs/" + f.design(f.ann, "Rack").ID
	require.Equal(f.t, 200, f.as(f.ann, "DELETE", target+"/tags/public", "").StatusCode)
	list := f.as(f.ann, "GET", target+"/sharing", "")
	for _, x := range f.design(f.ann, "Rack").LooseExports {
		assert.Contains(f.t, list.body, x.ID, "the list has it")
	}
	require.Equal(f.t, 200, f.as(f.ann, "PUT", target+"/tags/public", "").StatusCode)
}

// Exports and notes have no links, but what is in them can come from a hidden version.
func TestExportsOfAHiddenVersion(t *testing.T) {
	hidden := []string{"Rack v3.3mf", "Rack v3.md", "Rack v3.step", "Rack v3.stl", "Rack v3-Leg.stl"}
	loose := []string{"Rack.3mf", "Rack.step", "Rack.stl", "Rack v9.stl"}
	slices.Sort(hidden)
	slices.Sort(loose)
	all := slices.Sorted(slices.Values(slices.Concat(hidden, loose)))
	unnoted := slices.DeleteFunc(slices.Clone(all), func(name string) bool { return name == "Rack v3.md" }) // a note needs its version
	private := freecad(t, "parts/Foot.FCStd", "Diary.FCStd")

	t.Run("with it", func(t *testing.T) {
		f := rackFixture(t)
		f.save(all...)
		f.save("Rack v1.stl")
		f.change("Rack v3.FCStd", private)
		assert.Empty(t, f.seesOf(all...))
		assert.Equal(t, []string{"Rack v1.stl"}, f.seesOf("Rack v1.stl"), "an ordinary one is shared as before")
		assert.Equal(t, `Others don't see it, as the version that it was made from links to files that you have not agreed to share: "Diary.FCStd".`, f.why(f.idOf("Rack v3.3mf")))
		assert.Contains(t, f.why(f.idOf("Rack.stl")), "may be made from a version that they did not see")

		f.shareAgain()
		assert.Equal(t, all, f.seesOf(all...))
	})
	t.Run("after it", func(t *testing.T) {
		f := rackFixture(t)
		f.change("Rack v3.FCStd", private)
		f.save(all...)
		f.save("Rack v1.3mf", "Rack v1.md")
		f.index(f.ann)
		assert.Empty(t, f.seesOf(all...))
		assert.Equal(t, []string{"Rack v1.3mf", "Rack v1.md"}, f.seesOf("Rack v1.3mf", "Rack v1.md"))
		f.index(f.ann)
		assert.Empty(t, f.seesOf(all...), "nor later")
		f.shareAgain()
		assert.Equal(t, all, f.seesOf(all...))
	})
	t.Run("before it", func(t *testing.T) {
		f := rackFixture(t)
		f.save(all...)
		f.index(f.ann)
		assert.Equal(t, unnoted, f.seesOf(all...))
		f.change("Rack v3.FCStd", private)
		assert.Equal(t, loose, f.seesOf(all...), "what was shared stays so, unless its name says that it is of the hidden version")
	})
	// What was made from a hidden version is still that when the version has changed or gone.
	for name, end := range map[string]func(f *fixture){
		"the version goes":    func(f *fixture) { f.gone("Rack v3.FCStd") },
		"the version changes": func(f *fixture) { f.put(f.ann, "Rack v3.FCStd", freecad(t, "parts/Foot.FCStd")) },
	} {
		t.Run(name, func(t *testing.T) {
			f := rackFixture(t)
			f.save(all...)
			f.change("Rack v3.FCStd", private)
			end(f)
			f.index(f.ann)
			f.index(f.ann)
			assert.Empty(t, f.seesOf(all...))
			assert.Contains(t, f.why(f.idOf("Rack v3.3mf")), "may be made from")
			f.save("Rack v1.stl", "Rack v8.stl")
			f.index(f.ann)
			assert.Equal(t, []string{"Rack v1.stl", "Rack v8.stl"}, f.seesOf("Rack v1.stl", "Rack v8.stl"), "new ones are shared again")
			f.shareAgain()
			assert.Subset(t, f.seesOf(all...), unnoted)
		})
	}
	t.Run("saved while the version goes", func(t *testing.T) {
		f := rackFixture(t)
		f.change("Rack v3.FCStd", private)
		f.save(all...)
		f.gone("Rack v3.FCStd")
		f.index(f.ann)
		assert.Empty(t, f.seesOf(all...))
	})
	t.Run("a part links elsewhere", func(t *testing.T) {
		f := rackFixture(t)
		f.save("Rack v1.stl", "Rack.stl")
		f.change("parts/Foot.FCStd", freecad(t, "../Diary.FCStd"), "Rack v2.FCStd", freecad(t, "parts/Gone.FCStd"))
		assert.Empty(t, f.seesOf("Rack v1.stl", "Rack.stl"))
		f.save("Rack v2.stl")
		f.index(f.ann)
		assert.Equal(t, []string{"Rack v2.stl"}, f.seesOf("Rack v2.stl"))
	})
	// The other reasons for which others don't see a version.
	secret := freecad(t, "parts/Gone.FCStd")
	t.Run("the version was elsewhere", func(t *testing.T) {
		f := rackFixture(t)
		f.put(f.ann, "Secret.FCStd", secret)
		f.index(f.ann)
		f.change("Rack v3.FCStd", secret)
		f.save(all...)
		f.save("Rack v1.stl")
		f.index(f.ann)
		assert.Empty(t, f.seesOf(all...))
		assert.Equal(t, []string{"Rack v1.stl"}, f.seesOf("Rack v1.stl"))
		assert.Equal(t, "Others don't see it, as they don't see the version that it was made from.", f.why(f.idOf("Rack v3.3mf")))
		f.gone("Rack v3.FCStd")
		f.index(f.ann)
		assert.Empty(t, f.seesOf(all...))
		f.change("Rack v3.FCStd", secret)
		f.shareAgain()
		assert.Equal(t, all, f.seesOf(all...))
	})
	t.Run("a version is moved there with its exports", func(t *testing.T) {
		f := rackFixture(t)
		f.put(f.ann, "Secret.FCStd", secret)
		f.index(f.ann)
		f.gone("Secret.FCStd")
		f.save(all...)
		f.change("Rack v3.FCStd", secret)
		assert.Empty(t, f.seesOf(all...))
	})
	t.Run("a version that was hidden and is saved anew", func(t *testing.T) {
		f := rackFixture(t)
		f.put(f.ann, "Secret.FCStd", secret)
		f.index(f.ann)
		f.change("Rack v3.FCStd", secret)
		f.save("Rack v3.3mf")
		f.index(f.ann)
		f.change("Rack v3.FCStd", freecad(t, "parts/Gone.FCStd", "parts/Foot.FCStd", "Rack v3.FCStd"))
		f.save("Rack v3.stl")
		f.index(f.ann)
		assert.Equal(t, []string{"Rack v3.stl"}, f.seesOf("Rack v3.3mf", "Rack v3.stl"), "the older one shows what was there before")
	})
	t.Run("a conflicting copy", func(t *testing.T) {
		f := rackFixture(t)
		f.put(f.ann, "Rack v1.sync-conflict-20260101-120000-ABCDEFG.FCStd", secret)
		f.save(all...)
		f.save("Rack v1.stl")
		f.save("Rack v1.sync-conflict-20260101-120000-ABCDEFG.stl")
		f.index(f.ann)
		assert.Empty(t, f.seesOf(all...))
		assert.Equal(t, []string{"Rack v1.stl"}, f.seesOf("Rack v1.stl"), "its name says that it is of the version itself")
		conflicts := f.design(f.ann, "Rack").Conflicts
		require.Len(t, conflicts, 2)
		for _, c := range conflicts {
			assert.Equal(t, 404, f.as(f.bob, "GET", "/api/v1/files/"+c.ID, "").StatusCode)
		}
	})
	t.Run("a name for the owner only", func(t *testing.T) {
		f := rackFixture(t)
		f.put(f.ann, "Rack-Leg v1.FCStd", freecad(t, "Leg.FCStd")) // private, and "Rack v1-Leg" can be of it
		f.save("Rack v1-Leg.stl", "Rack v1.stl", "Rack.stl")
		f.index(f.ann)
		assert.Equal(t, 404, f.as(f.bob, "GET", "/api/v1/files/"+f.idOf("Rack v1-Leg.stl"), "").StatusCode)
		for _, name := range []string{"Rack v1.stl", "Rack.stl"} {
			assert.Equal(t, 200, f.as(f.bob, "GET", "/api/v1/files/"+f.idOf(name), "").StatusCode, "no version is hidden")
		}
	})
}
