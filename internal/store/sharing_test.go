package store

import (
	"path"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// as is a file with some content.
func as(p, content string) Entry {
	e := entry(p)
	e.SHA256 = content
	return e
}

// names decides which exports may belong to another design, and Replace has to store that.
func TestOwnerOnlyFromNames(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entries("Jar v5.FCStd", "Jar-Big v1.FCStd", "Jar v5-Big.stl", "Jar v5-Lid.stl")...)
	id := l.find(l.ann, "", "Jar")
	l.tag(l.ann, id, "public")
	assert.Equal(t, []string{"Jar v5-Big.stl", "Jar v5-Lid.stl"}, paths(l.design(l.ann, id).Exports))
	assert.Equal(t, []string{"Jar v5-Lid.stl"}, paths(l.design(l.bob, id).Exports))

	// The other design goes, and it stays hidden.
	l.replace(l.ann, entries("Jar v5.FCStd", "Jar v5-Big.stl", "Jar v5-Lid.stl")...)
	assert.Equal(t, []string{"Jar v5-Lid.stl"}, paths(l.design(l.bob, id).Exports))
	// A new name does not make it other content.
	l.replace(l.ann, entry("Jar v5.FCStd"), as("Jar v5-Huge.stl", entry("Jar v5-Big.stl").SHA256))
	assert.Empty(t, l.design(l.bob, id).Exports)
}

// Files that vanish, move or return must never show another user more than before.
func TestSharingNeverWidensByMatching(t *testing.T) {
	moved := entry("other/Jar-Big v1-Lid.stl")
	moved.SHA256 = entry("Jar-Big v1-Lid.stl").SHA256
	saved := entry("Jar-Big v1-Lid.stl")
	saved.SHA256 = "saved again"
	jar, big, lid := entry("Jar.FCStd"), entry("Jar-Big v1.FCStd"), entry("Jar-Big v1-Lid.stl")
	otherJar := entry("other/Jar.FCStd")
	for name, steps := range map[string][][]Entry{
		"stays":                {{jar, otherJar, lid}},
		"away for a while":     {{jar, otherJar}, {jar, otherJar, lid}},
		"moved":                {{jar, otherJar, moved}},
		"copied, then deleted": {{jar, otherJar, lid, moved}, {jar, otherJar, moved}},
		"deleted, then moved":  {{jar, otherJar}, {jar, otherJar, moved}},
		"moved, then back":     {{jar, otherJar, moved}, {jar, otherJar, lid}},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLib(t)
			l.replace(l.ann, jar, otherJar, big, lid)
			l.tag(l.ann, l.find(l.ann, ".", "Jar"), "public")
			l.tag(l.ann, l.find(l.ann, "other", "Jar"), "public")
			for _, step := range steps {
				l.replace(l.ann, step...)
				assert.Empty(t, l.found(l.bob, Query{Words: []string{"lid"}}))
			}
			assert.Len(t, l.found(l.ann, Query{Words: []string{"lid"}}), 1, "the owner still has it")
		})
	}

	// Content that was never anywhere is Jar's, by all that the names say.
	l := newLib(t)
	l.replace(l.ann, jar, big, lid)
	l.tag(l.ann, l.find(l.ann, ".", "Jar"), "public")
	l.replace(l.ann, jar, saved)
	assert.Len(t, l.found(l.bob, Query{Words: []string{"lid"}}), 1)

	// Back with its first design, it is shared as any other.
	l = newLib(t)
	otherBig := entry("other/Jar-Big v1.FCStd")
	l.replace(l.ann, big, otherBig, lid)
	id := l.find(l.ann, ".", "Jar-Big")
	l.tag(l.ann, id, "public")
	l.tag(l.ann, l.find(l.ann, "other", "Jar-Big"), "public")
	l.replace(l.ann, big, otherBig, moved)
	assert.Empty(t, l.found(l.bob, Query{Words: []string{"lid"}}))
	l.replace(l.ann, big, otherBig, lid)
	assert.Len(t, l.design(l.bob, id).Exports, 1)

	// It had no design when it was first seen.
	l = newLib(t)
	l.replace(l.ann, lid)
	l.replace(l.ann, big, lid)
	id = l.find(l.ann, ".", "Jar-Big")
	l.tag(l.ann, id, "public")
	assert.Len(t, l.design(l.bob, id).Exports, 1)
}

func TestReplacedDesignIsNoLongerPublic(t *testing.T) {
	same := entry("Jar v2.FCStd")
	same.SHA256 = entry("Jar v1.FCStd").SHA256
	saved := entry("Jar v1.FCStd")
	saved.SHA256 = "saved again"
	for name, c := range map[string]struct {
		next   []Entry
		public bool
	}{
		"unrelated":   {entries("Jar v2.FCStd"), false},
		"renamed":     {[]Entry{same}, true},
		"saved again": {[]Entry{saved}, true},
		"one is left": {entries("Jar v0.FCStd", "Jar v9.FCStd"), true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLib(t)
			l.replace(l.ann, entries("Jar v0.FCStd", "Jar v1.FCStd")...)
			id := l.find(l.ann, "", "Jar")
			l.tag(l.ann, id, "kitchen", "public")
			l.replace(l.ann, c.next...)
			assert.Contains(t, l.design(l.ann, id).Tags, "kitchen")
			_, err := l.Design(ctx, Viewer{Account: l.bob}, id)
			if c.public {
				assert.NoError(t, err)
			} else {
				assert.Equal(t, ErrNotFound, err)
			}
		})
	}
}

// One file takes the place of another: the path is known, and the content has its own past.
func TestExportMovedOverAnother(t *testing.T) {
	designs := entries("open/Jar v1.FCStd", "shut/Jug v1.FCStd", "shut/Pot v1.FCStd")
	const open, shut, pot = "open/Jar v1.stl", "shut/Jug v1.stl", "shut/Pot v1.stl"
	for name, c := range map[string]struct {
		steps  [][]Entry
		shared bool
	}{
		"saved again":                 {[][]Entry{{as(open, "new"), as(shut, "S"), as(pot, "P")}}, true},
		"saved again, then as before": {[][]Entry{{as(open, "new"), as(shut, "S")}, {as(open, "O"), as(shut, "S")}}, true},
		"moved over it":               {[][]Entry{{as(open, "S"), as(pot, "P")}}, false},
		"renamed over it":             {[][]Entry{{as(open, "P"), as(shut, "S")}}, false},
		"gone first":                  {[][]Entry{{as(open, "O")}, {as(open, "S")}}, false},
		"swapped":                     {[][]Entry{{as(open, "P"), as(shut, "S"), as(pot, "O")}}, false},
		"swapped in two steps":        {[][]Entry{{as(open, "O"), as(pot, "O")}, {as(open, "P"), as(pot, "O")}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLib(t)
			l.replace(l.ann, append(designs, as(open, "O"), as(shut, "S"), as(pot, "P"))...)
			id := l.find(l.ann, "open", "Jar")
			l.tag(l.ann, id, "public")
			assert.Len(t, l.design(l.bob, id).Exports, 1)
			for _, step := range c.steps {
				l.replace(l.ann, append(designs, step...)...)
			}
			want := 0
			if c.shared {
				want = 1
			}
			assert.Len(t, l.design(l.bob, id).Exports, want)
			// It stays so when the files are saved again.
			last := append(designs, c.steps[len(c.steps)-1]...)
			for i := range last {
				last[i].ModTime = last[i].ModTime.Add(day)
			}
			l.replace(l.ann, last...)
			assert.Len(t, l.design(l.bob, id).Exports, want)
		})
	}
}

func TestDesignMovedOverAPublicOne(t *testing.T) {
	const jar, pot = "Jar.FCStd", "Pot.FCStd"
	for name, c := range map[string]struct {
		steps  [][]Entry
		public bool
	}{
		"saved again":          {[][]Entry{{as(jar, "new"), as(pot, "P")}}, true},
		"copied elsewhere":     {[][]Entry{{as(jar, "J"), as(pot, "J")}}, true},
		"moved over it":        {[][]Entry{{as(jar, "P")}}, false},
		"copied over it":       {[][]Entry{{as(jar, "P"), as(pot, "P")}}, false},
		"gone first":           {[][]Entry{{as(jar, "J")}, {as(jar, "P")}}, false},
		"swapped":              {[][]Entry{{as(jar, "P"), as(pot, "J")}}, false},
		"swapped in two steps": {[][]Entry{{as(jar, "J"), as(pot, "J")}, {as(jar, "P"), as(pot, "J")}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLib(t)
			l.replace(l.ann, as(jar, "J"), as(pot, "P"))
			id := l.find(l.ann, "", "Jar")
			l.tag(l.ann, id, "public")
			for _, step := range c.steps {
				l.replace(l.ann, step...)
			}
			_, err := l.Design(ctx, Viewer{Account: l.bob}, id)
			if c.public {
				assert.NoError(t, err)
			} else {
				assert.Equal(t, ErrNotFound, err)
			}
		})
	}
}

// flagged is the paths of the files that the owner is told others see, and would see.
func (l *lib) flagged(account, id string) (shared, shareable []string) {
	l.t.Helper()
	for _, f := range allFiles(l.design(account, id)) {
		if *f.Shared {
			shared = append(shared, f.Path)
		}
		if *f.Shareable {
			shareable = append(shareable, f.Path)
		}
	}
	return shared, shareable
}

// A public design shares what is in its folder. When that gets another name it is public no more, and publishing it
// is agreeing to share the files it has, whatever their past.
func TestPublishAfterFolderRename(t *testing.T) {
	l := newLib(t)
	names := []string{"Jar v1.FCStd", "Jar v1-Lid.stl", "Jar v1.md"}
	in := func(folder string) (es []Entry, ps []string) {
		for _, n := range names {
			e := entry(folder + "/" + n)
			e.SHA256 = "content of " + n
			es, ps = append(es, e), append(ps, e.Path)
		}
		return es, ps
	}
	box, _ := in("box")
	l.replace(l.ann, box...)
	l.tag(l.ann, l.find(l.ann, "", "Jar"), "public")
	crate, all := in("crate")
	l.replace(l.ann, crate...)
	id := l.find(l.ann, "crate", "Jar")
	shared, shareable := l.flagged(l.ann, id)
	assert.Empty(t, shared)
	assert.Equal(t, all, shareable)
	assert.NotContains(t, l.design(l.ann, id).Tags, Public)

	l.tag(l.ann, id, "public")
	check := func() {
		t.Helper()
		assert.Equal(t, all, paths(allFiles(l.design(l.bob, id))))
		shared, shareable = l.flagged(l.ann, id)
		assert.Equal(t, all, shared)
		assert.Equal(t, all, shareable)
	}
	check()
	l.replace(l.ann, append(crate, entry("Unrelated.stl"))...)
	check()
	l.replace(l.ann, crate[0])
	l.replace(l.ann, crate...)
	check() // the files it was published with, back after a while
}

func TestPublishAgain(t *testing.T) {
	l := newLib(t)
	jar, big, lid, away := entry("Jar.FCStd"), entry("Jar-Big v1.FCStd"), entry("Jar-Big v1-Lid.stl"), entry("away/Jar.stl")
	l.replace(l.ann, jar, big, lid, away)
	id := l.find(l.ann, ".", "Jar")
	l.tag(l.ann, id, "public")

	l.replace(l.ann, jar, lid, away)
	for range 2 {
		assert.Equal(t, []string{"Jar.FCStd"}, paths(allFiles(l.design(l.bob, id))))
		shared, shareable := l.flagged(l.ann, id)
		assert.Equal(t, []string{"Jar.FCStd"}, shared)
		assert.Equal(t, shared, shareable, "nothing more to be had by adding a tag it has")
		l.tag(l.ann, id, "public", "kitchen")
	}

	require.NoError(t, l.RemoveTag(ctx, l.ann, id, "public"))
	shared, shareable := l.flagged(l.ann, id)
	assert.Empty(t, shared)
	assert.Equal(t, []string{"Jar.FCStd", "Jar-Big v1-Lid.stl"}, shareable, "not the one in another folder")
	l.tag(l.ann, id, "public")
	assert.Equal(t, shareable, paths(allFiles(l.design(l.bob, id))))

	// What the names say now is never cleared, and is history once they stop saying it.
	l = newLib(t)
	v5, b, part := entry("Jar v5.FCStd"), entry("Jar-Big v1.FCStd"), entry("Jar v5-Big.stl")
	l.replace(l.ann, v5, b, part)
	id = l.find(l.ann, ".", "Jar")
	l.tag(l.ann, id, "public")
	assert.Empty(t, l.design(l.bob, id).Exports)
	_, shareable = l.flagged(l.ann, id)
	assert.NotContains(t, shareable, part.Path)
	l.replace(l.ann, v5, part)
	assert.Empty(t, l.design(l.bob, id).Exports)
	require.NoError(t, l.RemoveTag(ctx, l.ann, id, "public"))
	l.tag(l.ann, id, "public")
	assert.Equal(t, []string{part.Path}, paths(l.design(l.bob, id).Exports))
}

// The owner publishes while a Replace is on its way. A file that was not on the design then
// is shared only if its past allows it.
func TestPublishDuringReplace(t *testing.T) {
	l := newLib(t)
	jar, big, lid, fresh := entry("Jar.FCStd"), entry("Jar-Big v1.FCStd"), entry("Jar-Big v1-Lid.stl"), entry("Jar-Rim.stl")
	l.replace(l.ann, jar, big, lid)
	id := l.find(l.ann, ".", "Jar")
	published := false
	l.Now = func() time.Time { // called between matching the files and writing them
		if !published {
			published = true
			l.tag(l.ann, id, "public")
		}
		return l.now
	}
	l.replace(l.ann, jar, lid, fresh)
	require.True(t, published)
	assert.Equal(t, []string{"Jar-Big v1-Lid.stl", "Jar-Rim.stl"}, paths(l.design(l.ann, id).Exports))
	assert.Equal(t, []string{"Jar-Rim.stl"}, paths(l.design(l.bob, id).Exports))
}

// Each case starts with open/Jar public and shut/Pot private, and says what Bob sees last.
func TestContentIsSharedNotPaths(t *testing.T) {
	const jar, lid, pot, rim = "open/Jar v1.FCStd", "open/Jar v1-Lid.stl", "shut/Pot v1.FCStd", "shut/Pot v1-Rim.stl"
	const conflict = ".sync-conflict-20260101-120000-ABCDEFG"
	type files map[string]string
	start := files{jar: "J", lid: "L", pot: "P", rim: "R"}
	copied := files{jar: "J", lid: "L", "shut/Jar v1.FCStd": "J", "shut/Jar v1-Lid.stl": "L"}
	worked := files{jar: "J", lid: "L", "shut/Jar v1.FCStd": "J2", "shut/Jar v1-Lid.stl": "L2"}
	for name, c := range map[string]struct {
		steps []files
		want  files
	}{
		// Ordinary work on a public design.
		"export again":              {[]files{{jar: "J", lid: "L2", pot: "P"}}, files{jar: "J", lid: "L2"}},
		"export again, in two":      {[]files{{jar: "J"}, {jar: "J", lid: "L2"}}, files{jar: "J", lid: "L2"}},
		"new version and export":    {[]files{{jar: "J", "open/Jar v2.FCStd": "J2", "open/Jar v2.stl": "L2"}}, files{jar: "J", "open/Jar v2.FCStd": "J2", "open/Jar v2.stl": "L2"}},
		"back after a while":        {[]files{{jar: "J"}, {jar: "J", lid: "L"}}, files{jar: "J", lid: "L"}},
		"renamed inside":            {[]files{{"open/Jar v3.FCStd": "J", "open/Jar v3-Top.stl": "L"}}, files{"open/Jar v3.FCStd": "J", "open/Jar v3-Top.stl": "L"}},
		"its own conflict restored": {[]files{{jar: "J", lid: "L", "open/Jar v1" + conflict + ".FCStd": "C"}, {jar: "C", lid: "L"}}, files{jar: "C", lid: "L"}},
		"copied elsewhere":          {[]files{copied}, files{jar: "J", lid: "L"}},

		// Work in a private copy, and bring it back.
		"copy, moved back":           {[]files{copied, worked, {jar: "J", lid: "L2", "shut/Jar v1.FCStd": "J2"}}, files{jar: "J"}},
		"copy, swapped":              {[]files{copied, worked, {jar: "J", lid: "L2", "shut/Jar v1.FCStd": "J2", "shut/Jar v1-Lid.stl": "L"}}, files{jar: "J"}},
		"copy, copied back":          {[]files{copied, worked, {jar: "J", lid: "L2", "shut/Jar v1.FCStd": "J2", "shut/Jar v1-Lid.stl": "L2"}}, files{jar: "J"}},
		"copy, design moved back":    {[]files{copied, worked, {jar: "J2"}}, nil},
		"copy, back as next version": {[]files{copied, worked, {jar: "J", "open/Jar v2.FCStd": "J2"}}, files{jar: "J"}},

		// Private content under a name that was shared.
		"onto a path that was free":    {[]files{{jar: "J", pot: "P", rim: "R"}, {jar: "J", pot: "P", lid: "R"}}, files{jar: "J"}},
		"private conflicts moved over": {[]files{{jar: "J", lid: "L", pot: "P", "shut/Pot v1" + conflict + ".FCStd": "PC", "shut/Pot v1" + conflict + ".stl": "RC"}, {jar: "J", "open/Jar v2.FCStd": "PC", lid: "RC", pot: "P"}}, files{jar: "J"}},
		"a file that fitted nothing":   {[]files{{jar: "J", "Stray.stl": "S"}, {jar: "J", lid: "S"}}, files{jar: "J"}},
		"by way of a conflict copy":    {[]files{{jar: "J", "open/Jar v1" + conflict + ".FCStd": "P"}, {jar: "J", "open/Jar v2.FCStd": "P"}}, files{jar: "J"}},
		"a conflict, copied first":     {[]files{{jar: "J", "open/Jar v1" + conflict + ".FCStd": "C"}, {jar: "J", "open/Jar v1" + conflict + ".FCStd": "C", "shut/Pot v2.FCStd": "C"}, {jar: "J", "open/Jar v2.FCStd": "C"}}, files{jar: "J"}},
		"from another folder":          {[]files{{jar: "J", "out/Jar v1-Lid.stl": "O"}, {jar: "J", lid: "O"}}, files{jar: "J"}},
		"private, and a new version":   {[]files{{jar: "P", "open/Jar v2.FCStd": "new"}}, nil},
		"as another design's part":     {[]files{{jar: "J", "open/Jar-Big v1.FCStd": "B", "open/Jar v1-Big.stl": "BL"}, {jar: "J", "open/Jar v1-Big.stl": "BL"}}, files{jar: "J"}},
		"in two places at once":        {[]files{{jar: "J", lid: "new", "Stray.stl": "new"}}, files{jar: "J"}},
		"as the only version left":     {[]files{{jar: "J", "open/Jar v2.FCStd": "P"}, {"open/Jar v2.FCStd": "P"}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLib(t)
			put := func(fs files) {
				var es []Entry
				for p, content := range fs {
					es = append(es, as(p, content))
				}
				l.replace(l.ann, es...)
			}
			put(start)
			id := l.find(l.ann, "open", "Jar")
			l.tag(l.ann, id, "public")
			for _, step := range c.steps {
				put(step)
			}
			for range 2 { // and it stays so
				got := files(nil)
				if d, err := l.Design(ctx, Viewer{Account: l.bob}, id); err == nil {
					got = files{}
					for _, f := range allFiles(d) {
						got[f.Path] = f.SHA256
					}
				}
				assert.Equal(t, c.want, got)
				assert.Equal(t, c.want != nil, slices.Contains(l.design(l.ann, id).Tags, Public))
				last := files{"Unrelated.stl": "U"}
				for p, content := range c.steps[len(c.steps)-1] {
					last[p] = content
				}
				l.now = l.now.Add(91 * day)
				put(last)
			}
			// Publishing again shares all that is in the design's folder now, but for conflicts.
			require.NoError(t, l.RemoveTag(ctx, l.ann, id, "public"))
			l.tag(l.ann, id, "public")
			mine, bobs := l.design(l.ann, id), l.design(l.bob, id)
			mine.Conflicts = nil
			there := slices.DeleteFunc(paths(allFiles(mine)), func(p string) bool { return path.Dir(p) != mine.Folder })
			assert.Equal(t, there, paths(allFiles(bobs)))
		})
	}
}

// A hidden version must not show in anything that is worked out from the versions.
func TestHiddenVersion(t *testing.T) {
	l := newLib(t)
	v1, v2 := as("Jar v1.FCStd", "J"), as("JAR v2.FCStd", "P")
	v2.ModTime = noon.Add(time.Hour)
	lid := as("Jar v2-Lid.stl", "L")
	l.replace(l.ann, v1, as("Pot.FCStd", "P"))
	id := l.find(l.ann, ".", "Jar")
	l.tag(l.ann, id, "public")
	before := l.design(l.bob, id)
	l.replace(l.ann, v1, v2)
	assert.Equal(t, before, l.design(l.bob, id))
	p, err := l.Search(ctx, Viewer{Account: l.bob}, Query{})
	require.NoError(t, err)
	assert.Equal(t, []Card{before.Card}, p.Designs)
	assert.Empty(t, l.found(l.bob, Query{Words: []string{"v2"}}))
	mine := l.design(l.ann, id)
	assert.Equal(t, "JAR", mine.Name)
	assert.Len(t, mine.Versions, 2)
	_, err = l.File(ctx, Viewer{Account: l.bob}, mine.Versions[0].ID)
	assert.Equal(t, ErrNotFound, err)
	f, err := l.File(ctx, Viewer{Account: l.bob}, mine.Versions[1].ID)
	require.NoError(t, err)
	assert.True(t, f.Current, "as far as Bob can tell")

	// Nor does an export of the hidden version, though it is new.
	l.replace(l.ann, v1, v2, lid)
	assert.Equal(t, before, l.design(l.bob, id))
	mine = l.design(l.ann, id)
	require.Len(t, mine.Exports, 1)
	assert.Equal(t, mine.Versions[0].ID, mine.Exports[0].From)
	assert.True(t, mine.Exports[0].Withheld)
	_, err = l.File(ctx, Viewer{Account: l.bob}, mine.Exports[0].ID)
	assert.Equal(t, ErrNotFound, err)
}

// The index run that finds a version hidden ends what its design shared by itself, whatever hides the version.
func TestHiddenVersionHoldsExportsBack(t *testing.T) {
	for reason, change := range map[string]string{
		"grant":  `DELETE FROM grants WHERE sha256 = (SELECT sha256 FROM files WHERE id = ?)`,
		"name":   `UPDATE files SET names_private = 1 WHERE id = ?`,
		"folder": `UPDATE files SET folder = 'other' WHERE id = ?`,
		"links":  `INSERT INTO links (file, path, direct) VALUES (?, 'Diary.FCStd', 1)`,
	} {
		t.Run(reason, func(t *testing.T) {
			l := newLib(t)
			had := entries("Jar v1.FCStd", "Jar v2.FCStd", "Jar v2-Lid.stl", "Jar v1.md")
			l.replace(l.ann, had...)
			id := l.find(l.ann, "", "Jar")
			l.tag(l.ann, id, Public)
			had = append(had, entries("Jar v1-Rim.stl", "Jar v2.md")...)
			l.replace(l.ann, had...)
			require.Len(t, allFiles(l.design(l.bob, id)), 6)
			_, err := l.db.Exec(change, l.design(l.ann, id).Versions[0].ID)
			require.NoError(t, err)
			// The same run makes the version all right again.
			l.replace(l.ann, append(had, entry("Jar v1-Foot.stl"))...)
			theirs := l.design(l.bob, id)
			theirs.Versions = nil
			want := []string{"Jar v2-Lid.stl", "Jar v1.md"}
			if reason == "folder" { // what was made from a version in another folder is not for others either
				want = want[1:]
			}
			assert.ElementsMatch(t, want, paths(allFiles(theirs)))
		})
	}
}

// A database of before the grants had kinds keeps only those of versions.
func TestMigrationOfGrants(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, append(entries("Jar v1.FCStd", "Jar v1.stl", "Jar v1.md"), linked("Jar v2.FCStd", "2", "Diary.FCStd"))...)
	id := l.find(l.ann, "", "Jar")
	l.tag(l.ann, id, Public)
	_, err := l.db.Exec(`DELETE FROM agreed; CREATE TABLE old (design TEXT NOT NULL REFERENCES designs (id) ON DELETE CASCADE, sha256 TEXT NOT NULL,
			PRIMARY KEY (design, sha256)) STRICT, WITHOUT ROWID;
		INSERT INTO old SELECT design, sha256 FROM grants; DROP TABLE grants; ALTER TABLE old RENAME TO grants;` + grantsSchema)
	require.NoError(t, err)
	assert.Equal(t, []string{"Jar v1.FCStd"}, paths(allFiles(l.design(l.bob, id))), "before any index run")
	require.NoError(t, l.RemoveTag(ctx, l.ann, id, Public))
	l.tag(l.ann, id, Public)
	assert.Len(t, allFiles(l.design(l.bob, id)), 4)
}

func TestSameContentPublishedTwice(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, as("a/Jar.FCStd", "J"), as("a/Jar.stl", "L"), as("b/Jug.FCStd", "J"), as("b/Jug.stl", "L"))
	a, b := l.find(l.ann, "a", "Jar"), l.find(l.ann, "b", "Jug")
	l.tag(l.ann, a, "public")
	_, err := l.Design(ctx, Viewer{Account: l.bob}, b)
	assert.Equal(t, ErrNotFound, err)
	l.tag(l.ann, b, "public")
	assert.Len(t, allFiles(l.design(l.bob, a)), 2)
	assert.Len(t, allFiles(l.design(l.bob, b)), 2)
	require.NoError(t, l.RemoveTag(ctx, l.ann, a, "public"))
	assert.Len(t, allFiles(l.design(l.bob, b)), 2)
}

// Taking public off ends all that was shared, also what is not there at the time.
func TestUnpublishForgetsWhatWasShared(t *testing.T) {
	l := newLib(t)
	jar, lid, pot := as("Jar.FCStd", "J"), as("Jar.stl", "L"), as("Pot.FCStd", "P")
	l.replace(l.ann, jar, lid, pot)
	id := l.find(l.ann, ".", "Jar")
	l.tag(l.ann, id, "public")
	l.replace(l.ann, jar, pot, as("Pot.stl", "L"))
	require.NoError(t, l.RemoveTag(ctx, l.ann, id, "public"))
	l.tag(l.ann, id, "public")
	l.replace(l.ann, jar, pot, lid)
	assert.Empty(t, l.design(l.bob, id).Exports)
}

// A design that vanished starts afresh when it is published again.
func TestVanishingForgetsWhatWasShared(t *testing.T) {
	l := newLib(t)
	jar, lid, pot := as("Jar.FCStd", "J"), as("Jar.stl", "L"), as("Pot.FCStd", "P")
	l.replace(l.ann, jar, lid, pot)
	id := l.find(l.ann, ".", "Jar")
	l.tag(l.ann, id, "public")
	l.replace(l.ann, pot, as("Pot.stl", "L"))
	l.replace(l.ann, jar, pot, as("Pot.stl", "L"))
	l.tag(l.ann, id, "public")
	l.replace(l.ann, jar, pot, lid)
	assert.Empty(t, l.design(l.bob, id).Exports)
}

// AddTag relies on nothing that may be left from before.
func TestPublishStartsAfresh(t *testing.T) {
	l := newLib(t)
	jar, lid := as("Jar.FCStd", "J"), as("Jar.stl", "L")
	l.replace(l.ann, jar, as("Pot.stl", "L"))
	id := l.find(l.ann, ".", "Jar")
	_, err := l.db.Exec(`INSERT INTO grants (design, sha256, kind) VALUES (?, 'L', '')`, id)
	require.NoError(t, err)
	l.tag(l.ann, id, "public")
	l.replace(l.ann, jar, lid)
	assert.Empty(t, l.design(l.bob, id).Exports)
}

// Content is remembered for as long as it is anywhere in the library, and 90 days more.
func TestContentIsForgotten(t *testing.T) {
	l := newLib(t)
	jar, lid := as("Jar.FCStd", "J"), as("Jar.stl", "R")
	l.replace(l.ann, jar, as("Pot.FCStd", "P"), as("Pot.stl", "R"))
	id := l.find(l.ann, ".", "Jar")
	l.tag(l.ann, id, "public")
	for range 3 {
		l.replace(l.ann, jar, lid)
		assert.Empty(t, l.design(l.bob, id).Exports)
		l.now = l.now.Add(200 * day) // nothing changes meanwhile
		l.replace(l.ann, jar)
		l.now = l.now.Add(90 * day)
	}
	l.now = l.now.Add(time.Second)
	l.replace(l.ann, jar, lid)
	assert.Len(t, l.design(l.bob, id).Exports, 1)
}

// A card counts the exports that the viewer sees.
func TestExportCount(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, as("a/Jar v2.FCStd", "J"), as("a/Jar v2.stl", "1"), as("a/Jar v1.stl", "2"), as("b/Jar v2.stl", "3"), as("a/Jar v2.md", "4"))
	id := l.find(l.ann, "a", "Jar")
	l.tag(l.ann, id, "public")
	for viewer, want := range map[string]int{l.ann: 3, l.bob: 2} {
		page, err := l.Search(ctx, Viewer{Account: viewer}, Query{})
		require.NoError(t, err)
		require.Len(t, page.Designs, 1)
		assert.Equal(t, want, page.Designs[0].Exports)
	}
}

// What arrives between looking at the list and publishing must not go out unseen.
func TestPublishOnlyWhatWasListed(t *testing.T) {
	l := newLib(t)
	jar, lid := as("Jar.FCStd", "J"), as("Jar.stl", "L")
	l.replace(l.ann, jar)
	id := l.find(l.ann, ".", "Jar")
	listed := func() []File {
		d := l.design(l.ann, id)
		return slices.Concat(d.Versions, d.Exports)
	}
	before := listed()
	refused := func() {
		t.Helper()
		require.ErrorIs(t, l.Publish(ctx, l.ann, id, before), ErrOutOfDate)
		assert.Empty(t, l.design(l.ann, id).Tags)
		_, err := l.Design(ctx, Viewer{Account: l.bob}, id)
		assert.ErrorIs(t, err, ErrNotFound)
	}
	l.replace(l.ann, jar, lid) // one more
	refused()
	before = listed()
	l.replace(l.ann, jar, as("Jar.stl", "L2")) // other content
	refused()
	before = listed()
	l.replace(l.ann, jar) // one less
	refused()

	require.NoError(t, l.Publish(ctx, l.ann, id, listed()))
	assert.Len(t, l.design(l.bob, id).Versions, 1)
	require.NoError(t, l.Publish(ctx, l.ann, id, nil), "it is public already, and nothing more is shared")
	assert.ErrorIs(t, l.Publish(ctx, l.bob, id, listed()), ErrNotFound)
}

// A version that can't be indexed is one that others don't see: what is made from it, and what its design shared by
// itself, is its owner's alone.
func TestUnseenVersion(t *testing.T) {
	l := newLib(t)
	unseen := func(p string) Entry { return Entry{Path: p, Kind: KindDesign, Unseen: true} }
	had := entries("Jar v1.FCStd", "Jar v1-Lid.stl", "Kitchen/Jug v1.FCStd")
	l.replace(l.ann, had...)
	id, other := l.find(l.ann, ".", "Jar"), l.find(l.ann, "Kitchen", "Jug")
	l.tag(l.ann, id, Public)
	l.tag(l.ann, other, Public)
	had = append(had, entry("Jar v1-Rim.stl")) // shared by itself, as it is new
	l.replace(l.ann, had...)
	require.ElementsMatch(t, []string{"Jar v1.FCStd", "Jar v1-Lid.stl", "Jar v1-Rim.stl"}, paths(allFiles(l.design(l.bob, id))))

	// Only that changes, and it is noticed.
	assert.True(t, l.replace(l.ann, append(had, unseen("Jar v2.FCStd"))...))
	assert.False(t, l.replace(l.ann, append(had, unseen("Jar v2.FCStd"))...))
	had = append(had, entry("Jar v2-Lid.stl"), entry("Kitchen/Jug v3-Lid.stl"))
	l.replace(l.ann, append(had, unseen("Jar v2.FCStd"), unseen("Kitchen/Jug v3.FCStd"))...)
	assert.ElementsMatch(t, []string{"Jar v1.FCStd", "Jar v1-Lid.stl"}, paths(allFiles(l.design(l.bob, id))))
	assert.ElementsMatch(t, []string{"Kitchen/Jug v1.FCStd"}, paths(allFiles(l.design(l.bob, other))))
	assert.Len(t, allFiles(l.design(l.ann, id)), 4, "its owner has all")

	// When it can be read, nothing comes back by itself.
	l.replace(l.ann, append(had, entry("Jar v2.FCStd"), entry("Kitchen/Jug v3.FCStd"))...)
	theirs := l.design(l.bob, id)
	theirs.Versions = nil
	assert.ElementsMatch(t, []string{"Jar v1-Lid.stl"}, paths(allFiles(theirs)))
}

// A version that could be read before, and a conflict copy, are unseen as well.
func TestUnseenKnownVersionAndCopy(t *testing.T) {
	for name, change := range map[string]func(had []Entry) []Entry{
		"known": func(had []Entry) []Entry {
			had[1].Unseen = true // Jar v2, as it was read before
			return had
		},
		"copy": func(had []Entry) []Entry {
			return append(had, Entry{Path: "Jar v2.sync-conflict-20260101-120000-ABCDEFG.FCStd", Kind: KindConflict, Unseen: true})
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLib(t)
			had := entries("Jar v1.FCStd", "Jar v2.FCStd", "Jar v2-Lid.stl")
			l.replace(l.ann, had...)
			id := l.find(l.ann, ".", "Jar")
			l.tag(l.ann, id, Public)
			had = append(had, entry("Jar v2-Rim.stl")) // shared by itself, as it is new
			l.replace(l.ann, had...)
			require.Len(t, allFiles(l.design(l.bob, id)), 4)
			had = change(append(had, entry("Jar v2-Foot.stl")))
			l.replace(l.ann, had...)
			theirs := l.design(l.bob, id)
			assert.ElementsMatch(t, []string{"Jar v1.FCStd", "Jar v2.FCStd", "Jar v2-Lid.stl"}, paths(allFiles(theirs)))
			assert.Len(t, l.design(l.ann, id).Versions, 2, "the version stays as it was")
		})
	}
}

// Publishing after a version nobody can read appears shares nothing made from it.
func TestPublishedAfterAnUnseenVersion(t *testing.T) {
	for _, folder := range []string{".", "a.sync-conflict-20260101-120000-ABCDEFG"} { // only the file's name makes a copy
		l := newLib(t)
		in := func(p string) string { return path.Join(folder, p) }
		had := append(entries(in("Jar v1.FCStd")), Entry{Path: in("Jar v2.FCStd"), Kind: KindDesign, Unseen: true}, entry(in("Jar v2-Lid.stl")))
		l.replace(l.ann, had...)
		id := l.find(l.ann, folder, "Jar")
		l.tag(l.ann, id, Public)
		assert.ElementsMatch(t, []string{in("Jar v1.FCStd")}, paths(allFiles(l.design(l.bob, id))), folder)
	}
}

// A version that the index has stays as it was when the scan no longer knows what it was, as when it grows too
// large: its design keeps it, and stays public.
func TestUnseenVersionKeepsItsPlace(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entries("Jar v1.FCStd", "Jar v1-Lid.stl")...)
	id := l.find(l.ann, ".", "Jar")
	l.tag(l.ann, id, Public)
	assert.True(t, l.replace(l.ann, Entry{Path: "Jar v1.FCStd", Kind: KindDesign, Unseen: true}, entry("Jar v1-Lid.stl")))
	assert.Equal(t, id, l.find(l.ann, ".", "Jar"))
	assert.ElementsMatch(t, []string{"Jar v1.FCStd", "Jar v1-Lid.stl"}, paths(allFiles(l.design(l.bob, id))))
	assert.False(t, l.replace(l.ann, Entry{Path: "Jar v1.FCStd", Kind: KindDesign, Unseen: true}, entry("Jar v1-Lid.stl")))
}

// isUnseeable says in SQL what Unseeable says.
func TestUnseeableInSQL(t *testing.T) {
	l := newLib(t)
	for _, kind := range []string{KindDesign, KindExport, KindNote, KindConflict} {
		for _, p := range []string{"Jar.FCStd", "a/Jar v2.fcstd", "Jar.FCStd.stl", "Jar v2.sync-conflict-20260101-120000-ABCDEFG.FCStd",
			"Jar v2.sync-conflict-20260101-120000-ABCDEFG.stl", "Jar.md", "x.fcstd/Jar.3mf", "Jar.FCSTD"} {
			var is bool
			require.NoError(t, l.db.QueryRow(`SELECT `+isUnseeable+` FROM (SELECT ? AS kind, ? AS path) f`, kind, p).Scan(&is))
			assert.Equal(t, Unseeable(p, kind), is, "%s %s", kind, p)
		}
	}
}
