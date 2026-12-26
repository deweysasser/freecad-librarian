package store

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
	// Under a new name it is a new file.
	renamed := entry("Jar v5-Huge.stl")
	renamed.SHA256 = entry("Jar v5-Big.stl").SHA256
	l.replace(l.ann, entry("Jar v5.FCStd"), renamed)
	assert.Equal(t, []string{"Jar v5-Huge.stl"}, paths(l.design(l.bob, id).Exports))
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
		"stays":                   {{jar, otherJar, lid}},
		"saved again":             {{jar, otherJar, saved}},
		"away for a while":        {{jar, otherJar}, {jar, otherJar, lid}},
		"away, then another file": {{jar, otherJar}, {jar, otherJar, saved}},
		"moved":                   {{jar, otherJar, moved}},
		"copied, then deleted":    {{jar, otherJar, lid, moved}, {jar, otherJar, moved}},
		"deleted, then moved":     {{jar, otherJar}, {jar, otherJar, moved}},
		"moved, then back":        {{jar, otherJar, moved}, {jar, otherJar, lid}},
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

	// Back with its first design, it is shared as any other.
	l := newLib(t)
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
			_, err := l.Design(ctx, Viewer{l.bob}, id)
			if c.public {
				assert.NoError(t, err)
			} else {
				assert.Equal(t, ErrNotFound, err)
			}
		})
	}
}

// Copies with different pasts: nothing says which one a new copy is, so it stays hidden, even
// on a design that one of them came from and after the others are forgotten.
func TestCopiesWithDifferentPasts(t *testing.T) {
	copyIn := func(folder string) Entry {
		e := entry(folder + "/Jar v1.stl")
		e.SHA256 = "one content"
		return e
	}
	l := newLib(t)
	jars := entries("a/Jar v1.FCStd", "b/Jar v1.FCStd")
	l.replace(l.ann, append(jars, copyIn("a"), copyIn("b"))...)
	l.tag(l.ann, l.find(l.ann, "a", "Jar"), "public")
	l.replace(l.ann, jars...)
	for range 2 {
		l.replace(l.ann, append(jars, copyIn("a"))...)
		assert.Empty(t, l.found(l.bob, Query{Words: []string{".stl"}}))
		l.now = l.now.Add(91 * day)
	}

	// What has been gone for over 90 days is forgotten.
	l.replace(l.ann, jars...)
	l.now = l.now.Add(91 * day)
	l.replace(l.ann, append(jars, copyIn("a"))...)
	assert.Len(t, l.found(l.bob, Query{Words: []string{".stl"}}), 1)
}

// One file takes the place of another: the path is known, and the content has its own past.
func TestExportMovedOverAnother(t *testing.T) {
	as := func(p, content string) Entry {
		e := entry(p)
		e.SHA256 = content
		return e
	}
	designs := entries("open/Jar v1.FCStd", "shut/Jar v1.FCStd", "shut/Pot v1.FCStd")
	const open, shut, pot = "open/Jar v1.stl", "shut/Jar v1.stl", "shut/Pot v1.stl"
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
	as := func(p, content string) Entry {
		e := entry(p)
		e.SHA256 = content
		return e
	}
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
			_, err := l.Design(ctx, Viewer{l.bob}, id)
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

// Publishing a design is agreeing to share the files it has, whatever their past.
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
		l.tag(l.ann, id, "public")
	}

	require.NoError(t, l.RemoveTag(ctx, l.ann, id, "public"))
	shared, shareable := l.flagged(l.ann, id)
	assert.Empty(t, shared)
	assert.Equal(t, []string{"Jar.FCStd", "Jar-Big v1-Lid.stl"}, shareable, "not the one in another folder")
	l.tag(l.ann, id, "kitchen")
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
