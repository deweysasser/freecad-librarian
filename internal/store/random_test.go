package store

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// model is what the random test knows by itself: files as the owner put them, and where each
// content came from. A design is named "folder/Name".
type model struct {
	files     map[string]string // content by path
	places    map[string]set    // by content: the designs it has been on, "" for none
	published map[string]set    // by design: what it had when the owner added public, or got since as its own
	promised  map[string]set    // by design: what others must see for as long as it is there
}

type set map[string]bool

func add(m map[string]set, key, value string) {
	if m[key] == nil {
		m[key] = set{}
	}
	m[key][value] = true
}

func designOf(p string) string {
	name, _, _ := strings.Cut(path.Base(p), " v")
	return path.Dir(p) + "/" + name
}

func isVersion(p string) bool { return entry(p).Kind == KindDesign }

// place is the design that the file is on, if that is in its own folder. An export or note is
// made from the version that it is named for, in whatever folder that is; an export of a
// version that is nowhere is still on the design.
func (m *model) place(p string) string {
	stem, _, _ := strings.Cut(path.Base(p), ".")
	version, _, _ := strings.Cut(stem, "-")
	own, elsewhere := false, false
	for q := range m.files {
		if !isVersion(q) {
			continue
		}
		if path.Base(q) == version+".FCStd" {
			if path.Dir(q) == path.Dir(p) {
				return designOf(p)
			}
			elsewhere = true
		}
		own = own || designOf(q) == designOf(p)
	}
	byName := strings.HasSuffix(p, ".FCStd") || strings.HasSuffix(p, ".stl") && !elsewhere
	if own && byName {
		return designOf(p)
	}
	return ""
}

// TestSharingAtRandom checks two promises over random changes to a library. Content that was
// only ever in private designs is not served to others, unless public was added to the design
// it is on after it got there. And what is new on a public design is served at once.
func TestSharingAtRandom(t *testing.T) {
	paths := []string{}
	for _, folder := range []string{"open/", "shut/"} {
		for _, name := range []string{"Jar v1.FCStd", "Jar v2.FCStd", "Pot v1.FCStd", "Jar v1-Lid.stl", "Jar v1.md", "Pot v1-Rim.stl",
			"Jar v1.sync-conflict-20260101-120000-ABCDEFG.FCStd"} {
			paths = append(paths, folder+name)
		}
	}
	paths = append(paths, "Stray.stl")

	served, hidden := 0, 0
	for seed := range uint64(5) {
		r := rand.New(rand.NewPCG(seed, 4))
		l := newLib(t)
		m := &model{map[string]string{}, map[string]set{}, map[string]set{}, map[string]set{}}
		history := []string{}
		contents := 0
		fresh := func() string { contents++; return fmt.Sprint("c", contents) }
		anyPath := func() string { return paths[r.IntN(len(paths))] }
		existing := func() string {
			ps := slices.Sorted(maps.Keys(m.files))
			if len(ps) == 0 {
				return ""
			}
			return ps[r.IntN(len(ps))]
		}
		// designs is the IDs of all designs, and which are public, as the owner sees them.
		designs := func() (ids map[string]string, public set) {
			ids, public = map[string]string{}, set{}
			p, err := l.Search(ctx, Viewer{l.ann}, Query{})
			require.NoError(t, err)
			for _, c := range p.Designs {
				ids[c.Folder+"/"+c.Name] = c.ID
				if slices.Contains(c.Tags, Public) {
					public[c.Folder+"/"+c.Name] = true
				}
			}
			return ids, public
		}
		// bob is the content that Bob is served, by path.
		bob := func() map[string]string {
			out := map[string]string{}
			p, err := l.Search(ctx, Viewer{l.bob}, Query{})
			require.NoError(t, err)
			require.Len(t, p.Designs, p.Total)
			for _, c := range p.Designs {
				for _, f := range allFiles(l.design(l.bob, c.ID)) {
					out[f.Path] = f.SHA256
				}
			}
			return out
		}
		gone := map[string]string{} // deleted content that may come back, by path
		before := map[string]string{}

		for range 40 {
			_, wasPublic := designs()
			switch r.IntN(8) {
			case 0: // the owner publishes
				ids, public := designs()
				for _, d := range slices.Sorted(maps.Keys(ids)) {
					if !public[d] && r.IntN(2) == 0 {
						history = append(history, "publish "+d)
						l.tag(l.ann, ids[d], Public)
						for p, content := range m.files {
							if m.place(p) == d && entry(p).Kind != KindConflict {
								add(m.published, d, content)
								add(m.promised, d, content)
							}
						}
					}
				}
			case 1:
				ids, public := designs()
				if d := designOf(anyPath()); public[d] && r.IntN(2) == 0 {
					history = append(history, "unpublish "+d)
					require.NoError(t, l.RemoveTag(ctx, l.ann, ids[d], Public))
					delete(m.published, d)
					delete(m.promised, d)
				}
			default: // files change, one or two at a time
				old := set{}
				for content := range m.places {
					old[content] = true
				}
				for range 1 + r.IntN(2) {
					from, to := existing(), anyPath()
					switch op := r.IntN(6); {
					case op <= 1 || from == "":
						m.files[to] = fresh()
						history = append(history, "save "+to+"="+m.files[to])
					case op == 2:
						gone[from] = m.files[from]
						delete(m.files, from)
						history = append(history, "delete "+from)
					case op == 3:
						content := m.files[from]
						delete(m.files, from)
						m.files[to] = content
						history = append(history, "move "+from+" to "+to)
					case op == 4 && m.files[to] != "":
						m.files[from], m.files[to] = m.files[to], m.files[from]
						history = append(history, "swap "+from+" and "+to)
					case op == 5 && len(gone) > 0:
						p := slices.Sorted(maps.Keys(gone))[r.IntN(len(gone))]
						m.files[to] = gone[p]
						history = append(history, "restore "+gone[p]+" as "+to)
					default:
						m.files[to] = m.files[from]
						history = append(history, "copy "+from+" to "+to)
					}
				}
				if r.IntN(10) == 0 {
					history = append(history, "restart")
					l.arranged.Clear()
				}
				var es []Entry
				for p, content := range m.files {
					es = append(es, as(p, content))
				}
				l.replace(l.ann, es...)
				history = append(history, "|")

				ids, public := designs()
				for d := range wasPublic {
					if public[d] {
						continue
					}
					if ids[d] != "" {
						for p := range m.files {
							content := m.files[p]
							require.False(t, isVersion(p) && designOf(p) == d && before[p] == content && content != "",
								"seed %d: %s is no longer public, and still has a version that was shared: %v", seed, d, history)
						}
						delete(m.published, d) // what was shared before counts no more
					}
					delete(m.promised, d)
				}
				for p, content := range m.files {
					add(m.places, content, m.place(p))
				}
				for p, content := range m.files {
					d := m.place(p)
					if !public[d] || entry(p).Kind == KindConflict || len(m.places[content]) != 1 {
						continue
					}
					add(m.published, d, content) // it was never anywhere else
					if !old[content] {
						add(m.promised, d, content)
					}
				}
			}

			before = bob()
			_, public := designs()
			for p, content := range before {
				require.True(t, public[designOf(p)] && m.files[p] == content && m.published[designOf(p)][content],
					"seed %d: others are served %s=%s: %v", seed, p, content, history)
			}
			for p, content := range m.files {
				d := m.place(p)
				if public[d] && entry(p).Kind != KindConflict && m.promised[d][content] {
					require.Equal(t, content, before[p], "seed %d: %s=%s is hidden: %v", seed, p, content, history)
				}
			}
			for d := range public {
				require.True(t, slices.ContainsFunc(slices.Collect(maps.Keys(before)), func(p string) bool { return isVersion(p) && designOf(p) == d }),
					"seed %d: public %s has nothing to show: %v", seed, d, history)
			}
			// What the owner is told is what others get.
			for _, id := range ids(l) {
				for _, f := range allFiles(l.design(l.ann, id)) {
					require.Equal(t, before[f.Path] != "", *f.Shared, "seed %d: %s: %v", seed, f.Path, history)
					if *f.Shared {
						served++
					} else if public[designOf(f.Path)] {
						hidden++
					}
				}
			}
		}
	}
	assert.Greater(t, served, 20, "the test shares something")
	assert.Greater(t, hidden, 20, "and has something to hide")
}

// ids is the designs that Ann sees.
func ids(l *lib) []string {
	p, err := l.Search(ctx, Viewer{l.ann}, Query{})
	require.NoError(l.t, err)
	var out []string
	for _, c := range p.Designs {
		out = append(out, c.ID)
	}
	return out
}
