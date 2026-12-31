package store

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"path"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/fcstd"
)

func linked(p, content string, links ...string) Entry {
	e := as(p, content)
	e.Links = links
	return e
}

func TestLinksOfAFile(t *testing.T) {
	l := newLib(t)
	odd := "parts/\xff\nb c.FCStd" // a path can have any byte, and must not become two
	es := []Entry{
		linked("Jar.FCStd", "1", odd, "Gone.FCStd"),
		linked(odd, "2", "parts/Pin.FCStd"),
		linked("parts/Pin.FCStd", "3", "Jar.FCStd", "/abs/x.FCStd"), // a loop
		linked("Loop.FCStd", "4", "parts/Pin.FCStd"),
	}
	l.replace(l.ann, es...)
	id := l.find(l.ann, ".", "Jar")
	want := []string{"/abs/x.FCStd", "Gone.FCStd", odd, "parts/Pin.FCStd"}
	slices.Sort(want)
	assert.Equal(t, want, l.design(l.ann, id).Versions[0].Links)
	assert.Equal(t, want, l.design(l.ann, id).Current.Links)
	files, err := l.Versions(ctx)
	require.NoError(t, err)
	for _, f := range files {
		if f.Path == "Jar.FCStd" {
			assert.Equal(t, want, f.Links)
			assert.False(t, *f.Shared)
		}
	}
	entries, err := l.Entries(ctx, l.ann)
	require.NoError(t, err)
	for _, e := range entries {
		i := slices.IndexFunc(es, func(x Entry) bool { return x.Path == e.Path })
		assert.ElementsMatch(t, es[i].Links, e.Links, "only what the file itself says")
	}
	changed, err := l.Replace(ctx, l.ann, entries)
	require.NoError(t, err)
	assert.False(t, changed)
}

func TestClosuresAreLimited(t *testing.T) {
	var many []string
	for i := range fcstd.MaxLinks - 1 {
		many = append(many, fmt.Sprintf("p%d.FCStd", i))
	}
	got := closures([]Entry{linked("A.FCStd", "", "B.FCStd"), linked("B.FCStd", "", many...), linked("C.FCStd", "", "A.FCStd")})
	assert.Contains(t, got["A.FCStd"], fcstd.TooMuch)
	assert.Contains(t, got["C.FCStd"], fcstd.TooMuch)
	assert.Equal(t, many, got["B.FCStd"])

	// All together too. What a file itself links to is there in any case.
	var es []Entry
	for i := range 2000 {
		es = append(es, linked(fmt.Sprintf("p%d.FCStd", i), "", many...))
	}
	got = closures(es)
	last := got["p1999.FCStd"]
	assert.Contains(t, last, fcstd.TooMuch)
	assert.Contains(t, last, many[500])
}

// Files from before links were looked at are hidden until somebody has looked, and nothing was agreed to.
func TestMigrationAddsLinks(t *testing.T) {
	file := path.Join(t.TempDir(), "x.db")
	all := migrations
	migrations = all[:3]
	defer func() { migrations = all }()
	s, err := Open(file)
	require.NoError(t, err)
	a, err := s.CreateAccount(ctx, Account{Issuer: "i", Subject: "s", Name: "Ann", Dir: "ann"})
	require.NoError(t, err)
	b, err := s.CreateAccount(ctx, Account{Issuer: "i", Subject: "t", Name: "Bob", Dir: "bob"})
	require.NoError(t, err)
	_, err = s.db.Exec(`INSERT INTO designs (id, account, folder, key) VALUES ('d', ?1, '.', 'jar');
		INSERT INTO tags VALUES ('d', 'public'); INSERT INTO grants VALUES ('d', 'sha');`, a.ID)
	require.NoError(t, err)
	_, err = s.db.Exec(`INSERT INTO files VALUES ('f', ?1, 'Jar.FCStd', '.', 'design', 1, 1, 'sha', '', 0, 'd', NULL, 0, 0)`, a.ID)
	require.NoError(t, err)
	require.NoError(t, s.Close())

	migrations = all
	s, err = Open(file)
	require.NoError(t, err)
	defer s.Close()
	sees := func() bool {
		_, err := s.File(ctx, Viewer{Account: b.ID}, "f")
		return err == nil
	}
	assert.False(t, sees())
	es, err := s.Entries(ctx, a.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{fcstd.Unknown}, es[0].Links)
	_, err = s.Replace(ctx, a.ID, es)
	require.NoError(t, err)
	assert.False(t, sees())
	es[0].Links = []string{"Lid.FCStd"}
	changed, err := s.Replace(ctx, a.ID, es)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.False(t, sees(), "nobody has agreed to the lid")
	es[0].Links, es[0].SHA256 = nil, "sha2"
	_, err = s.Replace(ctx, a.ID, es)
	require.NoError(t, err)
	assert.True(t, sees())
}

// Whatever happens to the links, others see a version just when all it leads to was agreed to.
func TestAgreedLinksAtRandom(t *testing.T) {
	parts := []string{"p/A.FCStd", "p/B.FCStd", "p/C.FCStd", "p/D.FCStd", "p/E.FCStd", "p/F.FCStd"}
	versions := []string{"Rack v1.FCStd", "Rack v2.FCStd", "Rack v3.FCStd"}
	seen, hidden := 0, 0
	for seed := range uint64(5) {
		r := rand.New(rand.NewPCG(seed, 7))
		l := newLib(t)
		files, n := map[string]Entry{}, 0
		save := func(p string) {
			n++
			var links []string
			for _, q := range parts {
				if r.IntN(5) == 0 && q != p {
					links = append(links, q)
				}
			}
			files[p] = linked(p, fmt.Sprint("c", n), links...)
		}
		reach := func(p string) map[string]bool {
			out := map[string]bool{}
			var follow func(string)
			follow = func(q string) {
				for _, x := range files[q].Links {
					if !out[x] {
						out[x] = true
						follow(x)
					}
				}
			}
			follow(p)
			delete(out, p)
			return out
		}
		index := func() { l.replace(l.ann, slices.Collect(maps.Values(files))...) }
		for _, p := range versions {
			save(p)
		}
		index()
		id, agreed := l.find(l.ann, ".", "Rack"), map[string]bool{}
		for step := range 40 {
			switch p := parts[r.IntN(len(parts))]; r.IntN(8) {
			case 0:
				require.NoError(t, l.RemoveTag(ctx, l.ann, id, Public))
				l.tag(l.ann, id, Public)
				clear(agreed)
				for _, v := range versions {
					maps.Copy(agreed, reach(v))
				}
			case 1:
				delete(files, p)
			case 2, 3:
				save(versions[r.IntN(len(versions))])
			default:
				save(p)
			}
			index()
			public := slices.Contains(l.design(l.ann, id).Tags, Public)
			any := false
			for _, f := range l.design(l.ann, id).Versions {
				want := public
				for x := range reach(f.Path) {
					want = want && agreed[x]
					assert.Equal(t, public && !agreed[x], slices.Contains(f.Unagreed, x), "seed %d, step %d", seed, step)
				}
				_, err := l.File(ctx, Viewer{Account: l.bob}, f.ID)
				require.Equal(t, want, err == nil, "seed %d, step %d: %s", seed, step, f.Path)
				require.Equal(t, want, *f.Shared)
				if any = any || want; want {
					seen++
				} else if public {
					hidden++
				}
			}
			_, err := l.Design(ctx, Viewer{Account: l.bob}, id)
			require.Equal(t, any, err == nil)
			require.Equal(t, any, len(l.found(l.bob, Query{})) == 1)
		}
	}
	t.Logf("seen %d times, hidden %d times", seen, hidden)
	assert.Greater(t, seen, 50)
	assert.Greater(t, hidden, 50)
}
