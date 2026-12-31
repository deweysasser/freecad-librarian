package store

import (
	"fmt"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenTwice(t *testing.T) {
	file := path.Join(t.TempDir(), "x.db")
	s, err := Open(file)
	require.NoError(t, err)
	a, err := s.CreateAccount(ctx, Account{Issuer: "i", Subject: "s", Name: "Ann", Dir: "ann", ReadOnly: true, LastSignIn: noon})
	require.NoError(t, err)
	require.NoError(t, s.Close())

	s, err = Open(file)
	require.NoError(t, err)
	got, err := s.Account(ctx, a.ID)
	require.NoError(t, err)
	assert.True(t, got.LastSignIn.Equal(noon))
	got.LastSignIn = a.LastSignIn
	assert.Equal(t, a, got)
	_, err = s.Account(ctx, "other")
	assert.Equal(t, ErrNotFound, err)
	for _, same := range []Account{{Issuer: "i", Subject: "s", Dir: "new"}, {Issuer: "i", Subject: "t", Dir: "ann"}, {Issuer: "i", Subject: "u"}} {
		_, err = s.CreateAccount(ctx, same)
		assert.Error(t, err)
	}

	_, err = s.db.Exec(`PRAGMA user_version = 99`)
	require.NoError(t, err)
	require.NoError(t, s.Close())
	_, err = Open(file)
	assert.Error(t, err, "a database from a newer program")
}

func TestNewVersionKeepsDesign(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entry("Jar v1.FCStd"))
	id := l.find(l.ann, ".", "Jar")
	l.tag(l.ann, id, "kitchen", "public")
	first := l.design(l.ann, id).Versions[0].ID

	assert.True(t, l.replace(l.ann, entries("Jar v1.FCStd", "JAR v10.FCStd", "Jar v9.FCStd")...))
	assert.Equal(t, id, l.find(l.ann, ".", "JAR"), "named as the current version is")
	d := l.design(l.ann, id)
	assert.Equal(t, []string{"kitchen", "public"}, d.Tags)
	assert.Equal(t, []string{"JAR v10.FCStd", "Jar v9.FCStd", "Jar v1.FCStd"}, paths(d.Versions))
	assert.Equal(t, first, d.Versions[2].ID)
	assert.Equal(t, "v10", d.Versions[0].Version)
	assert.True(t, d.Versions[0].Current)
	assert.False(t, d.Versions[1].Current)
	assert.True(t, d.Stale, "v9 was saved after v10")
	assert.True(t, d.Modified.Equal(noon.Add(2*time.Second)))
}

func TestSameVersionTwice(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entries("Jar v5.FCStd", "Jar-v5.FCStd")...)
	d := l.design(l.ann, l.find(l.ann, ".", "Jar"))
	assert.Equal(t, []string{"Jar-v5.FCStd", "Jar v5.FCStd"}, paths(d.Versions), "the last saved first")
	assert.False(t, d.Stale)
}

func TestOddNames(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entries("v2.FCStd", "a/v2.FCStd", "Cafe\u0301 v1.FCStd", "Caf\u00c9 v2.FCStd",
		"Tür #1 & 50%.FCStd", "bad \xff v1.FCStd", "bad \xfe v1.FCStd")...)
	assert.Len(t, l.found(l.ann, Query{}), 5, "files with no name but a version are one design too")
	assert.Len(t, l.design(l.ann, l.find(l.ann, ".", "Caf\u00c9")).Versions, 2)
	nameless := l.design(l.ann, l.find(l.ann, "a", ""))
	assert.Equal(t, "v2", nameless.Versions[0].Version)
	assert.Equal(t, []string{"a/v2.FCStd", "v2.FCStd"}, paths(nameless.Versions))
}

func TestExportsNotesAndConflicts(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entries("Jar v1.FCStd", "Jar v2.FCStd", "Jar v1-Lid.stl", "Jar v2.gcode.3mf", "Jar v3-Lid.stl",
		"Jar v2.md", "Jar v2-x.md", "Other.stl",
		"Jar v2.sync-conflict-20260101-120000-ABCDEFG.FCStd", "Jar v1-Lid.sync-conflict-20260101-120000-ABCDEFG.stl",
		"Gone.sync-conflict-20260101-120000-ABCDEFG.FCStd")...)
	assert.Equal(t, []string{"Jar"}, l.found(l.ann, Query{}))
	d := l.design(l.ann, l.find(l.ann, ".", "Jar"))
	assert.Equal(t, []string{"Jar v1-Lid.stl", "Jar v2.gcode.3mf"}, paths(d.Exports))
	assert.Equal(t, d.Versions[1].ID, d.Exports[0].From)
	assert.Equal(t, d.Versions[0].ID, d.Exports[1].From)
	assert.Equal(t, []string{"Jar v3-Lid.stl"}, paths(d.LooseExports))
	assert.Empty(t, d.LooseExports[0].From)
	assert.Equal(t, []string{"Jar v2.md"}, paths(d.Notes))
	assert.Len(t, d.Conflicts, 2)
	assert.Len(t, d.Versions, 2, "a conflict is not a version")

	// The version an export came from goes, and it stays with the design.
	l.replace(l.ann, entries("Jar v1.FCStd", "Jar v2.gcode.3mf")...)
	assert.Equal(t, []string{"Jar v2.gcode.3mf"}, paths(l.design(l.ann, d.ID).LooseExports))
}

func TestReplaceTheSame(t *testing.T) {
	l := newLib(t)
	es := entries("Jar v1.FCStd", "Jar v1-Lid.stl", "Other.stl", "Jar v1.md")
	assert.True(t, l.replace(l.ann, es...))
	es[0], es[1] = es[1], es[0]
	assert.False(t, l.replace(l.ann, es...))

	es[1].SHA256 = "new"
	id := l.design(l.ann, l.find(l.ann, ".", "Jar")).Versions[0].ID
	assert.True(t, l.replace(l.ann, es...))
	f, err := l.File(ctx, Viewer{Account: l.ann}, id)
	require.NoError(t, err)
	assert.Equal(t, "new", f.SHA256, "a file keeps its ID when it is saved again")
	assert.Equal(t, l.ann, f.Account)
	assert.True(t, f.ModTime.Equal(es[1].ModTime))
	es[1].ModTime = noon.Add(time.Nanosecond)
	assert.True(t, l.replace(l.ann, es...))
}

// What an older program worked out, such as who may see an export, must not outlive it.
func TestReplaceAfterRestart(t *testing.T) {
	l := newLib(t)
	es := entries("Jar v5.FCStd", "Jar-Big v1.FCStd", "Jar v5-Big.stl")
	l.replace(l.ann, es...)
	_, err := l.db.Exec(`UPDATE files SET names_private = 0`)
	require.NoError(t, err)
	l.tag(l.ann, l.find(l.ann, "", "Jar"), "public")
	assert.Len(t, l.found(l.bob, Query{Words: []string{"v5-big"}}), 1)

	restarted := &Store{Now: l.Now, db: l.db}
	for _, want := range []bool{true, false} {
		changed, err := restarted.Replace(ctx, l.ann, es)
		require.NoError(t, err)
		assert.Equal(t, want, changed)
	}
	assert.Empty(t, l.found(l.bob, Query{Words: []string{"v5-big"}}))
}

func TestReplaceIsAllOrNothing(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entry("Jar.FCStd"))
	for _, p := range []string{"", ".", "/x.stl", "../x.stl", "a/../x.stl", "a//x.stl", "x\x00.stl"} {
		_, err := l.Replace(ctx, l.ann, []Entry{entry("Pot.FCStd"), {Path: p, Kind: KindExport}})
		assert.Error(t, err, "%q", p)
	}
	_, err := l.Replace(ctx, l.ann, []Entry{entry("Pot.FCStd"), entry("Pot.FCStd")})
	assert.Error(t, err)
	_, err = l.Replace(ctx, l.ann, []Entry{{Path: "Pot.FCStd", Kind: "picture"}})
	assert.Error(t, err)
	assert.Equal(t, []string{"Jar"}, l.found(l.ann, Query{}))

	_, err = l.Replace(ctx, "nobody", []Entry{entry("Pot.FCStd")})
	assert.Equal(t, ErrNotFound, err)
	l.replace(l.bob, entry("Pot.FCStd"))
	assert.Equal(t, []string{"Jar"}, l.found(l.ann, Query{}), "one account's files leave another's alone")
}

func TestVanishedDesign(t *testing.T) {
	for _, c := range []struct {
		away time.Duration
		tags []string
	}{{0, []string{"kitchen"}}, {90 * day, []string{"kitchen"}}, {90*day + time.Second, nil}} {
		l := newLib(t)
		l.replace(l.ann, entries("Jar v1.FCStd", "Jar v1.stl")...)
		id := l.find(l.ann, ".", "Jar")
		l.tag(l.ann, id, "kitchen", "public")
		files := allFiles(l.design(l.ann, id))

		l.replace(l.ann, entry("Jar v1.stl")) // an export alone is no design
		l.seesNothing(l.ann, id, files)
		l.seesNothing(l.bob, id, files)

		l.now = l.now.Add(c.away)
		l.replace(l.ann, entry("Jar v2.FCStd"))
		back := l.find(l.ann, ".", "Jar")
		assert.ElementsMatch(t, c.tags, l.design(l.ann, back).Tags, "after %v", c.away)
		assert.Equal(t, c.tags != nil, id == back)
		assert.Empty(t, l.found(l.bob, Query{}), "public never comes back by itself")
	}
}

func TestOldTags(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entries("Jar v1.FCStd", "Jar v2.FCStd")...)
	l.tag(l.ann, l.find(l.ann, ".", "Jar"), "kitchen", "glass", "public")
	renamed := entry("Pot v1.FCStd")
	renamed.SHA256 = entry("Jar v1.FCStd").SHA256

	// The files go one at a time, as they do in a sync.
	l.replace(l.ann, renamed, entry("Jar v2.FCStd"))
	pot := l.find(l.ann, ".", "Pot")
	assert.Empty(t, l.design(l.ann, pot).OldTags, "Jar is still there")
	l.replace(l.ann, renamed, entry("Unrelated.FCStd"))
	d := l.design(l.ann, pot)
	assert.Equal(t, []string{"glass", "kitchen"}, d.OldTags)
	assert.Empty(t, d.Tags, "offered, not moved")
	assert.Empty(t, l.design(l.ann, l.find(l.ann, ".", "Unrelated")).OldTags)

	l.tag(l.ann, pot, "glass")
	assert.Equal(t, []string{"kitchen"}, l.design(l.ann, pot).OldTags)
	l.now = l.now.Add(90*day + time.Second)
	assert.Empty(t, l.design(l.ann, pot).OldTags)
}

func TestTags(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entries("Jar.FCStd", "Pot.FCStd", "Cup.FCStd")...)
	jar, pot := l.find(l.ann, ".", "Jar"), l.find(l.ann, ".", "Pot")
	l.tag(l.ann, jar, "Kitchen", "kitchen", "a_b.c:d/e-9", strings.Repeat("x", 50))
	l.tag(l.ann, pot, "kitchen")
	assert.Equal(t, []string{"a_b.c:d/e-9", "kitchen", strings.Repeat("x", 50)}, l.design(l.ann, jar).Tags)
	for _, bad := range []string{"", " x", "x ", "x\n", "a b", "tür", "a,b", "PUBL\u0130C", "\u212aitchen", "<b>", "x\x00", strings.Repeat("x", 51)} {
		assert.Equal(t, ErrBadTag, l.AddTag(ctx, l.ann, jar, bad), "%q", bad)
		assert.Equal(t, ErrBadTag, l.RemoveTag(ctx, l.ann, jar, bad), "%q", bad)
	}
	tags, err := l.Tags(ctx, Viewer{Account: l.ann}, ScopeMine)
	require.NoError(t, err)
	assert.Equal(t, []TagCount{{Untagged, 1}, {"a_b.c:d/e-9", 1}, {"kitchen", 2}, {strings.Repeat("x", 50), 1}}, tags)
	assert.Equal(t, []string{"Cup"}, l.found(l.ann, Query{Tags: []string{Untagged}}))

	require.NoError(t, l.RemoveTag(ctx, l.ann, jar, "KITCHEN"))
	require.NoError(t, l.RemoveTag(ctx, l.ann, jar, "kitchen"), "gone already")
	assert.Equal(t, []string{"Pot"}, l.found(l.ann, Query{Tags: []string{"kitchen"}}))

	for i := range maxTags - 1 {
		l.tag(l.ann, pot, fmt.Sprint("t", i))
	}
	assert.Equal(t, ErrTooManyTags, l.AddTag(ctx, l.ann, pot, "more"))
	assert.NoError(t, l.AddTag(ctx, l.ann, pot, "kitchen"), "one it has")
}

func TestSearch(t *testing.T) {
	l := newLib(t)
	note := entry("Jar v1.md")
	note.Text = "Fits the TALL shelf, 100% snug, caf\xe9"
	l.replace(l.ann, append(entries("Jar v1.FCStd", "Jar v1-Lid.stl", "sub/Snake_case.FCStd", "sub/Snakescase.FCStd", "Café.FCStd"), note)...)
	l.tag(l.ann, l.find(l.ann, ".", "Jar"), "kitchen", "glass")
	l.tag(l.ann, l.find(l.ann, ".", "Café"), "kitchen")

	for _, c := range []struct {
		words, tags []string
		want        []string
	}{
		{words: []string{"JAR"}, want: []string{"Jar"}},
		{words: []string{"jar", "lid", "tall", "glas", ".fcstd"}, want: []string{"Jar"}},
		{words: []string{"jar", "nope"}, want: []string{}},
		{words: []string{"100%"}, want: []string{"Jar"}},
		{words: []string{"%"}, want: []string{"Jar"}},
		{words: []string{"_"}, want: []string{"Snake_case"}},
		{words: []string{"'"}, want: []string{}},
		{words: []string{""}, want: []string{"Café", "Jar", "Snake_case", "Snakescase"}},
		{words: []string{"CAFE\u0301"}, want: []string{"Café"}},
		{tags: []string{"kitchen"}, want: []string{"Café", "Jar"}},
		{tags: []string{"Kitchen", "glass"}, want: []string{"Jar"}},
		{tags: []string{"kitchen", Untagged}, want: []string{}},
		{words: []string{"v1"}, tags: []string{"kitchen"}, want: []string{"Jar"}},
	} {
		assert.ElementsMatch(t, c.want, l.found(l.ann, Query{Words: c.words, Tags: c.tags}), "%+v", c)
	}
	assert.Equal(t, []string{"Snake_case", "Snakescase"}, l.found(l.ann, Query{Folder: "sub", Sort: SortName}))
	assert.Equal(t, []string{"Café", "Snakescase", "Snake_case", "Jar"}, l.found(l.ann, Query{}), "last saved first")
	folders, err := l.Folders(ctx, Viewer{Account: l.ann}, "")
	require.NoError(t, err)
	assert.Equal(t, []FolderCount{{".", 2}, {"sub", 2}}, folders)

	p, err := l.Search(ctx, Viewer{Account: l.ann}, Query{Words: []string{"jar"}})
	require.NoError(t, err)
	c := p.Designs[0]
	assert.Equal(t, "Ann", c.Owner)
	assert.Equal(t, []string{"glass", "kitchen"}, c.Tags)
	assert.Equal(t, 1, c.Versions)
	assert.Equal(t, l.design(l.ann, c.ID).Versions[0].ID, c.Current.ID)

	for _, q := range []Query{{Scope: "all"}, {Sort: "size"}, {Cursor: "!"}, {Cursor: "e30"},
		{Words: []string{strings.Repeat("x", 101)}}, {Tags: []string{"publ\u0130c"}},
		{Words: make([]string, maxTerms+1)}, {Tags: make([]string, maxTerms+1)}} {
		_, err := l.Search(ctx, Viewer{Account: l.ann}, q)
		assert.Equal(t, ErrBadQuery, err)
	}
	_, err = l.Tags(ctx, Viewer{Account: l.ann}, "all")
	assert.Equal(t, ErrBadQuery, err)
}

// A name that is not UTF-8 keeps its case, and the note's text must not.
func TestSearchNoteWithOddName(t *testing.T) {
	l := newLib(t)
	note := entry("Jar\xff.md")
	note.Text = "TALL"
	l.replace(l.ann, entry("Jar\xff.FCStd"), note)
	assert.Len(t, l.found(l.ann, Query{Words: []string{"tall"}}), 1)
}

func TestCursor(t *testing.T) {
	for _, sort := range []string{SortRecent, SortName} {
		l := newLib(t)
		var es []Entry
		for i := range 11 {
			e := entry(fmt.Sprintf("Jar%c.FCStd", 'a'+i))
			if i > 5 {
				e = entry(fmt.Sprintf("%d/Pot%d \xff.FCStd", i, i)) // one time, and names that sort alike but for a digit
			}
			es = append(es, e)
		}
		l.replace(l.ann, es...)
		seen, q := map[string]int{}, Query{Sort: sort, Limit: 2}
		for n := 0; ; n++ {
			require.Less(t, n, 10)
			p, err := l.Search(ctx, Viewer{Account: l.ann}, q)
			require.NoError(t, err)
			for _, c := range p.Designs {
				seen[c.Folder+c.Name]++
			}
			if q.Cursor = p.Next; q.Cursor == "" {
				break
			}
			_, err = l.Search(ctx, Viewer{Account: l.ann}, Query{Sort: map[string]string{SortRecent: SortName, SortName: SortRecent}[sort], Cursor: q.Cursor})
			assert.Equal(t, ErrBadQuery, err, "a cursor from the other order")
			extra := entry(fmt.Sprintf("Extra%d.FCStd", n))
			extra.ModTime = noon.Add(time.Hour)
			es = append(es, extra)
			l.replace(l.ann, es...)
		}
		for _, e := range es[:11] {
			name := strings.TrimSuffix(path.Base(e.Path), ".FCStd")
			assert.Equal(t, 1, seen[path.Dir(e.Path)+name], e.Path)
		}
		for name, n := range seen {
			assert.Equal(t, 1, n, name)
		}
	}
}

func TestVersions(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entries("Jar v1.FCStd", "Jar v2.FCStd", "Jar v2.stl", "Pot.FCStd")...)
	l.replace(l.bob, entry("Cup.FCStd"))
	vs, err := l.Versions(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"Pot.FCStd", "Jar v2.FCStd", "Cup.FCStd", "Jar v1.FCStd"}, paths(vs), "current ones first, newest first")
	assert.Equal(t, l.ann, vs[0].Account)
	assert.Equal(t, "sha of Pot.FCStd", vs[0].SHA256)
	assert.True(t, vs[0].Current)
	assert.False(t, vs[3].Current)
}

// A note that could not be read just now keeps the text it had.
func TestTextUnknown(t *testing.T) {
	l := newLib(t)
	jar, note := entry("Jar.FCStd"), entry("Jar.md")
	unknown := note
	unknown.TextUnknown = true
	note.Text = "tall"
	tall := func() int { return len(l.found(l.ann, Query{Words: []string{"tall"}})) }

	l.replace(l.ann, jar, note)
	l.arranged.Clear() // as after a restart
	assert.True(t, l.replace(l.ann, jar, unknown))
	assert.Equal(t, 1, tall())
	assert.False(t, l.replace(l.ann, jar, unknown))
	assert.False(t, l.replace(l.ann, jar, note), "it has the text")
	unknown.ModTime = noon.Add(time.Hour)
	assert.True(t, l.replace(l.ann, jar, unknown))
	assert.Equal(t, 1, tall())

	// The old text is not that of new content.
	unknown.SHA256, note.SHA256, note.ModTime = "new", "new", unknown.ModTime
	assert.True(t, l.replace(l.ann, jar, unknown))
	assert.Zero(t, tall())
	assert.Len(t, l.found(l.ann, Query{Words: []string{"jar.md"}}), 1)
	assert.False(t, l.replace(l.ann, jar, unknown))
	assert.True(t, l.replace(l.ann, jar, note), "only the text is new")
	assert.Equal(t, 1, tall())
	assert.False(t, l.replace(l.ann, jar, note))
}
