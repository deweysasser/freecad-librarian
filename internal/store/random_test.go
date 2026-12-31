package store

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// model is what the random test knows by itself: files as the owner put them, and where each
// content came from. A design is named "folder/Name": what has that name in other folders is of the same design for
// its owner, and for sharing it is as far away as another design.
type model struct {
	files     map[string]string // content by path
	places    map[string]set    // by content: the designs it has been on, "" for none
	published map[string]set    // by design: what it had when the owner added public, or got since as its own
	listed    map[string]set    // by design: what it had when the owner added public
	held      map[string]set    // by design: exports and notes it had or got while a version was hidden, and which were not listed
	promised  map[string]set    // by design: what others must see for as long as it is there; for what is not listed, see auto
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

// auto is content that is promised only for files of this kind.
func auto(p, content string) string { return entry(p).Kind + " " + content }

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

// TestSharingAtRandom checks three promises over random changes to a library. Content that was
// only ever in private designs is not served to others, unless public was added to the design
// it is on after it got there. While a public design has a hidden version, of its exports and notes only those
// are served that it had when public was added, and the others not later either. And
// what is new on a public design is served at once, an export or note if the design has nothing hidden.
//
// SHARING_SEED=1000 SHARING_TIME=10m starts at another seed and runs for longer.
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
	// Pure Go SQLite is slow under -race, so time is the limit. A seed always does the same.
	seed, limit := uint64(0), 4*time.Second
	if v := os.Getenv("SHARING_SEED"); v != "" {
		var err error
		seed, err = strconv.ParseUint(v, 10, 64)
		require.NoError(t, err)
	}
	if v := os.Getenv("SHARING_TIME"); v != "" {
		var err error
		limit, err = time.ParseDuration(v)
		require.NoError(t, err)
	}
	t.Logf("from seed %d", seed)
	start, first := time.Now(), seed
	for ; time.Since(start) < limit || (served == 0 || hidden == 0) && seed < first+50; seed++ {
		r := rand.New(rand.NewPCG(seed, 4))
		l := newLib(t)
		m := &model{map[string]string{}, map[string]set{}, map[string]set{}, map[string]set{}, map[string]set{}, map[string]set{}}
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
			p, err := l.Search(ctx, Viewer{Account: l.ann}, Query{})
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
			p, err := l.Search(ctx, Viewer{Account: l.bob}, Query{})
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
		secretive := set{} // public designs that had a version or a conflicting copy that others don't see

		for range 6 {
			m.files[anyPath()] = fresh()
		}
		history = append(history, "start", fmt.Sprint(m.files))
		for range 25 {
			_, wasPublic := designs()
			made := map[string]string{} // new exports and notes, by path, with their design
			switch r.IntN(9) {
			case 0, 1: // the owner publishes
				ids, public := designs()
				for _, d := range slices.Sorted(maps.Keys(ids)) {
					if !public[d] && r.IntN(2) == 0 {
						history = append(history, "publish "+d)
						l.tag(l.ann, ids[d], Public)
						delete(m.held, d)
						for p, content := range m.files {
							if m.place(p) == d && entry(p).Kind != KindConflict {
								add(m.published, d, content)
								add(m.listed, d, content)
								add(m.promised, d, content)
							}
						}
					}
				}
			case 2:
				ids, public := designs()
				if d := designOf(anyPath()); public[d] && r.IntN(2) == 0 {
					history = append(history, "unpublish "+d)
					require.NoError(t, l.RemoveTag(ctx, l.ann, ids[d], Public))
					delete(m.published, d)
					delete(m.listed, d)
					delete(m.promised, d)
				}
			default: // files change, one or two at a time
				old := set{}
				for content := range m.places {
					old[content] = true
				}
				for range 1 + r.IntN(2) {
					from, to := existing(), anyPath()
					switch op := r.IntN(13) / 2; { // the last one half as often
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
					case op == 6: // a design goes, and its exports may stay
						for p, content := range m.files {
							if isVersion(p) && designOf(p) == designOf(from) {
								gone[p] = content
								delete(m.files, p)
							}
						}
						history = append(history, "delete all versions of "+designOf(from))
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
					delete(m.published, d) // what was shared before counts no more
					delete(m.listed, d)
					if ids[d] != "" {
						for p := range m.files {
							content := m.files[p]
							require.False(t, isVersion(p) && designOf(p) == d && before[p] == content && content != "",
								"seed %d: %s is no longer public, and still has a version that was shared: %v", seed, d, history)
						}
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
					if !old[content] && isVersion(p) {
						add(m.promised, d, auto(p, content))
					} else if !old[content] {
						made[p] = d
					}
				}
			}

			before = bob()
			_, public := designs()
			had := secretive
			secretive = set{}
			for p := range m.files {
				if strings.HasSuffix(p, ".FCStd") && before[p] == "" {
					secretive[designOf(p)] = true
					for d := range public { // a version in another folder is one of the design that others don't see
						if path.Base(d) == path.Base(designOf(p)) {
							secretive[d] = true
						}
					}
				}
			}
			for p, d := range made {
				add(m.promised, d, auto(p, m.files[p]))
			}
			for d := range public {
				if !had[d] && !secretive[d] {
					continue
				}
				for p, content := range m.files {
					if m.place(p) == d && !isVersion(p) && !m.listed[d][content] {
						add(m.held, d, content)
					}
				}
				for promise := range m.promised[d] {
					if kind, _, one := strings.Cut(promise, " "); one && kind != KindDesign {
						delete(m.promised[d], promise)
					}
				}
			}
			var orphans int
			require.NoError(t, l.db.QueryRow(`SELECT count(*) FROM grants g
				WHERE NOT EXISTS (SELECT 1 FROM tags t WHERE t.design = g.design AND t.tag = 'public')`).Scan(&orphans))
			require.Zero(t, orphans, "seed %d: grants of a design that is not public: %v", seed, history)
			for p, content := range before {
				require.True(t, public[designOf(p)] && m.files[p] == content && m.published[designOf(p)][content],
					"seed %d: others are served %s=%s: %v", seed, p, content, history)
				require.True(t, isVersion(p) || !m.held[designOf(p)][content], "seed %d: others are served %s=%s: %v", seed, p, content, history)
			}
			for p, content := range m.files {
				d := m.place(p)
				if public[d] && entry(p).Kind != KindConflict && (m.promised[d][content] || m.promised[d][auto(p, content)]) {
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
	t.Logf("%d seeds: shared files seen %d times, and hidden ones of public designs %d times", seed-first, served, hidden)
	assert.Positive(t, served)
	assert.Positive(t, hidden)
}

// ids is the designs that Ann sees.
func ids(l *lib) []string {
	p, err := l.Search(ctx, Viewer{Account: l.ann}, Query{})
	require.NoError(l.t, err)
	var out []string
	for _, c := range p.Designs {
		out = append(out, c.ID)
	}
	return out
}
