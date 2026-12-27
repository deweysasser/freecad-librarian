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
	why, exports := f.reasons(), 0
	for _, x := range slices.Concat(d.Exports, d.LooseExports, d.Notes) {
		got := f.as(f.bob, "GET", "/api/v1/files/"+x.ID, "").StatusCode == 200
		assert.Equal(f.t, got, *x.Shared, x.Path)
		assert.Equal(f.t, got, strings.Contains(theirs, x.ID), x.Path)
		assert.Equal(f.t, got, strings.Contains(sharing, x.ID), x.Path)
		assert.False(f.t, got && why[x.ID] != "", x.Path)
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

// reasons is why Ann is told that others don't see files of Rack, by ID.
func (f *fixture) reasons() map[string]string {
	f.t.Helper()
	type file struct{ ID, Hidden string }
	var d struct {
		Versions, Exports, Notes []file
		Loose                    []file `json:"loose_exports"`
	}
	f.as(f.ann, "GET", "/api/v1/designs/"+f.design(f.ann, "Rack").ID, "").json(f.t, 200, &d)
	why := map[string]string{}
	for _, x := range slices.Concat(d.Versions, d.Exports, d.Loose, d.Notes) {
		why[x.ID] = x.Hidden
	}
	return why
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

// others are the exports and notes of Rack that nobody else may see while a version of it is hidden, whatever their names
// say. All can be of a version 3.
var others = []string{"RACK V3.stl", "Rack - v3.3mf", "Rack v1-Leg v3.stl", "Rack v1.3mf", "Rack v1.md", "Rack v3-Leg.stl", "Rack v3.3mf",
	"Rack v3.md", "Rack v3.step", "Rack-Leg v3.stl", "Rack-v3.stl", "Rack.stl"}

// While others don't see a version of a design, they see only those of its exports and notes that its owner agreed to
// share, and that does not end by itself.
func TestExportsWhileAVersionIsHidden(t *testing.T) {
	secret := freecad(t, "parts/Gone.FCStd")
	listed := []string{"Rack v1-Listed.stl", "Rack v2.md", "Rack-Listed v3.stl"}
	restore := func(f *fixture) { f.put(f.ann, "parts/Foot.FCStd", freecad(t)) }
	without := func(name string) func(f *fixture) { return func(f *fixture) { f.gone(name) } }
	save := func(name, content string) func(f *fixture) { return func(f *fixture) { f.put(f.ann, name, content) } }
	private := save("Rack v3.FCStd", freecad(t, "parts/Foot.FCStd", "Diary.FCStd"))
	for name, c := range map[string]struct{ hide, end func(f *fixture) }{
		"links, and it goes": {private, without("Rack v3.FCStd")},
		"links, and it is renamed": {private, func(f *fixture) {
			require.NoError(t, os.Rename(filepath.Join(f.root, "ann", "Rack v3.FCStd"), filepath.Join(f.root, "ann", "Shelf.FCStd")))
		}},
		"links, and it is fixed":               {private, save("Rack v3.FCStd", freecad(t, "parts/Foot.FCStd"))},
		"links, beside one without a number":   {save("Rack.FCStd", freecad(t, "Diary.FCStd")), without("Rack.FCStd")},
		"links, and names differ only in case": {save("RACK v1.FCStd", freecad(t, "Diary.FCStd")), without("RACK v1.FCStd")},
		"links that can't be read":             {save("Rack v3.FCStd", "no zip file"), without("Rack v3.FCStd")},
		"links of a part":                      {save("parts/Foot.FCStd", freecad(t, "../Diary.FCStd")), restore},
		"it was elsewhere":                     {save("Rack v3.FCStd", secret), without("Rack v3.FCStd")},
		"it was elsewhere, and is saved anew":  {save("Rack v3.FCStd", secret), save("Rack v3.FCStd", freecad(t, "parts/Gone.FCStd", "parts/Foot.FCStd"))},
		"a conflicting copy": {save("Rack v1.sync-conflict-20260101-120000-ABCDEFG.FCStd", secret),
			without("Rack v1.sync-conflict-20260101-120000-ABCDEFG.FCStd")},
	} {
		orders := []string{"export first"}
		if strings.HasPrefix(name, "links, and it") { // how it is hidden makes no difference to the order
			orders = append(orders, "together", "version first", "export as the version goes")
		}
		for _, order := range orders {
			t.Run(name+"/"+order, func(t *testing.T) {
				t.Parallel()
				f := newFixture(t)
				f.put(f.ann, "Rack v1.FCStd", freecad(t, "parts/Foot.FCStd", "parts/Gone.FCStd"))
				f.put(f.ann, "Rack v2.FCStd", freecad(t, "parts/Gone.FCStd", "parts/Gone.FCStd")) // others always see it
				f.put(f.ann, "Secret.FCStd", secret)
				restore(f)
				f.save(listed...)
				f.index(f.ann)
				f.publish(f.ann, "Rack")

				if order == "export first" {
					f.save(others...)
					f.index(f.ann)
					assert.Subset(t, f.seesOf(others...), []string{"Rack-v3.stl", "Rack.stl"}, "nothing is hidden yet")
				}
				c.hide(f)
				if order == "together" {
					f.save(others...)
				}
				f.index(f.ann)
				if order == "version first" {
					f.save(others...)
					f.index(f.ann)
				}
				check := func(when string) {
					assert.Empty(t, f.seesOf(others...), when)
					assert.Equal(t, listed, f.seesOf(listed...), when)
				}
				check("hidden")

				c.end(f)
				if order == "export as the version goes" {
					f.save(others...)
				}
				f.index(f.ann)
				check("ended")
				f.index(f.ann)
				assert.Contains(t, f.reasons()[f.idOf("Rack-v3.stl")], "has or had a version that they don't see")
				from := filepath.Join(f.root, "ann", "Rack-v3.stl")
				require.NoError(t, os.Rename(from, filepath.Join(f.root, "ann", "Rack v2-Leg.stl")))
				f.index(f.ann)
				assert.Empty(t, f.seesOf("Rack v2-Leg.stl"), "renamed")
				require.NoError(t, os.Rename(filepath.Join(f.root, "ann", "Rack v2-Leg.stl"), from))
				f.save("Rack v2-New.stl")
				f.index(f.ann)
				check("back")
				assert.Equal(t, []string{"Rack v2-New.stl"}, f.seesOf("Rack v2-New.stl"), "new ones are shared again")

				c.hide(f)
				f.index(f.ann)
				check("hidden again")
				assert.Empty(t, f.seesOf("Rack v2-New.stl"))
				f.shareAgain()
				assert.Subset(t, f.seesOf(others...), []string{"RACK V3.stl", "Rack v1.3mf", "Rack-v3.stl", "Rack.stl"})
				assert.ElementsMatch(t, append(listed, "Rack v2-New.stl"), f.seesOf(append(listed, "Rack v2-New.stl")...))
			})
		}
	}
}

// What is deleted before a version is hidden, and comes back after, is held back too.
func TestExportAwayWhileAVersionIsHidden(t *testing.T) {
	f := rackFixture(t)
	f.save("Rack.stl")
	f.index(f.ann)
	assert.Equal(t, []string{"Rack.stl"}, f.seesOf("Rack.stl"))
	f.gone("Rack.stl")
	f.index(f.ann)
	f.change("Rack v3.FCStd", freecad(t, "Diary.FCStd"))
	f.gone("Rack v3.FCStd")
	f.index(f.ann)
	f.save("Rack.stl")
	f.index(f.ann)
	assert.Empty(t, f.seesOf("Rack.stl"))
}

// A copy of a hidden version under the name of an export is no way around either.
func TestHiddenVersionAsAnExport(t *testing.T) {
	f := rackFixture(t)
	private := freecad(t, "Diary.FCStd")
	f.change("Rack v3.FCStd", private)
	f.put(f.ann, "Rack.stl", private)
	f.index(f.ann)
	assert.Equal(t, 404, f.as(f.bob, "GET", "/api/v1/files/"+f.idOf("Rack.stl"), "").StatusCode)
}

func TestExportsOfVersionsThatOthersSee(t *testing.T) {
	f := rackFixture(t)
	f.change("Rack v2.FCStd", freecad(t, "parts/Foot.FCStd"))
	f.save("Rack v1.3mf", "Rack v2.md", "Rack v2-Leg.step", "Rack-v3.stl", "Rack.stl")
	f.index(f.ann)
	f.shows("Rack v2.FCStd", true)
	want := []string{"Rack v1.3mf", "Rack v2-Leg.step", "Rack v2.md", "Rack-v3.stl", "Rack.stl"}
	assert.Equal(t, want, f.seesOf(want...))

	// A name that fits a private design is the owner's alone, and hides nothing else.
	f.put(f.ann, "Rack-Leg v1.FCStd", freecad(t, "Leg.FCStd"))
	f.save("Rack v1-Leg.stl")
	f.index(f.ann)
	assert.Equal(t, 404, f.as(f.bob, "GET", "/api/v1/files/"+f.idOf("Rack v1-Leg.stl"), "").StatusCode)
	assert.Equal(t, 200, f.as(f.bob, "GET", "/api/v1/files/"+f.idOf("Rack v1.3mf"), "").StatusCode)
}

// Between a save and the next index others get what was shared before, or nothing.
func TestExportSavedButNotIndexed(t *testing.T) {
	f := rackFixture(t)
	f.save("Rack.stl")
	f.index(f.ann)
	target := "/api/v1/files/" + f.idOf("Rack.stl")
	assert.Equal(t, 200, f.as(f.bob, "GET", target, "").StatusCode)
	f.put(f.ann, "Rack v3.FCStd", freecad(t, "Diary.FCStd"))
	f.put(f.ann, "Rack.stl", "made of v3")
	r := f.as(f.bob, "GET", target, "")
	assert.Equal(t, 404, r.StatusCode)
	assert.NotContains(t, r.body, "made of v3")
	f.index(f.ann)
	assert.Equal(t, 404, f.as(f.bob, "GET", target, "").StatusCode)
}
