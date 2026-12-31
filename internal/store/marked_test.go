package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What its owner has deleted is for nobody else, and for the owner only when they ask.
func TestMarked(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entries("Jar v1.FCStd", "Jar v2.FCStd", "Jar v2-Lid.stl", "old/Jar v0.FCStd", "Pot v1.FCStd")...)
	jar, pot := l.findMine(l.ann, "Jar"), l.findMine(l.ann, "Pot")
	l.tag(l.ann, pot, Public)
	assert.Len(t, l.design(l.ann, jar).Versions, 3, "a version in another folder is of the same design")
	all := Viewer{Account: l.ann, Deleted: true}
	byPath := map[string]File{}
	for _, f := range allFiles(l.design(l.ann, jar)) {
		byPath[f.Path] = f
	}

	require.NoError(t, l.MarkFiles(ctx, l.ann, []string{byPath["Jar v2.FCStd"].ID}))
	require.NoError(t, l.MarkFiles(ctx, l.bob, []string{byPath["Jar v1.FCStd"].ID}), "another's file is left alone")
	mine := l.design(l.ann, jar)
	assert.Equal(t, []string{"Jar v1.FCStd", "old/Jar v0.FCStd"}, paths(mine.Versions))
	assert.Equal(t, "Jar v1.FCStd", mine.Current.Path)
	with, err := l.Design(ctx, all, jar)
	require.NoError(t, err)
	require.Len(t, with.Versions, 3)
	assert.False(t, with.Versions[0].Deleted.IsZero())
	assert.Equal(t, "Jar v1.FCStd", with.Current.Path, "the current version is one that is not deleted")
	assert.False(t, with.Deleted)

	// The whole design.
	var ids []string
	for _, f := range byPath {
		ids = append(ids, f.ID)
	}
	require.NoError(t, l.MarkFiles(ctx, l.ann, ids))
	assert.Equal(t, []string{"Pot"}, l.found(l.ann, Query{}))
	p, err := l.Search(ctx, all, Query{Sort: SortName})
	require.NoError(t, err)
	require.Len(t, p.Designs, 2)
	assert.True(t, p.Designs[0].Deleted)
	assert.False(t, p.Designs[1].Deleted)
	require.NoError(t, l.AddTag(ctx, l.ann, jar, "kept"), "a deleted design can be tagged")

	// A file that is saved again is no longer the one that was deleted, and one that is moved still is.
	saved := entries("Jar v1.FCStd", "moved/Jar v2.FCStd", "Jar v2-Lid.stl", "old/Jar v0.FCStd", "Pot v1.FCStd")
	saved[0].SHA256, saved[1].SHA256 = "saved again", byPath["Jar v2.FCStd"].SHA256
	l.replace(l.ann, saved...)
	assert.Equal(t, []string{"Jar v1.FCStd"}, paths(l.design(l.ann, jar).Versions))

	with, err = l.Design(ctx, all, jar)
	require.NoError(t, err)
	require.Equal(t, "moved/Jar v2.FCStd", with.Versions[0].Path)
	require.NoError(t, l.UnmarkFiles(ctx, l.ann, []string{with.Versions[0].ID}))
	assert.Len(t, l.design(l.ann, jar).Versions, 2)
	assert.Equal(t, []string{"Pot"}, l.found(l.bob, Query{}), "nothing of this was ever shared")
	_ = pot
}

// Deleting a file that others see takes public off its design, and off every design that links to it: nothing that
// shows the deleted content stays with others, also when it is restored or removed.
func TestMarkedEndsSharing(t *testing.T) {
	l := newLib(t)
	had := append(entries("Part.FCStd", "Pot v1.FCStd", "Pot v2.FCStd", "Pot v2-Lid.stl", "old/Pot v0.FCStd", "Cup v1.FCStd", "Cup v2.FCStd"),
		linked("Jar v1.FCStd", "jar", "Part.FCStd"))
	l.replace(l.ann, had...)
	jar, pot, part, cup := l.findMine(l.ann, "Jar"), l.findMine(l.ann, "Pot"), l.findMine(l.ann, "Part"), l.findMine(l.ann, "Cup")
	for _, id := range []string{jar, pot, cup} {
		l.tag(l.ann, id, Public)
	}
	require.Len(t, l.design(l.bob, jar).Versions, 1)
	require.Len(t, allFiles(l.design(l.bob, pot)), 3)
	gone := func(design string) {
		t.Helper()
		_, err := l.Design(ctx, Viewer{Account: l.bob}, design)
		assert.ErrorIs(t, err, ErrNotFound)
		_, err = l.Design(ctx, Viewer{Account: l.bob, Deleted: true}, design)
		assert.ErrorIs(t, err, ErrNotFound, "asking for what is deleted shows nothing of others")
		assert.NotContains(t, l.design(l.ann, design).Tags, Public)
	}
	byPath := map[string]File{}
	for _, f := range allFiles(l.design(l.ann, pot)) {
		byPath[f.Path] = f
	}

	// A version that is its owner's alone changes nothing for others.
	require.NoError(t, l.MarkFiles(ctx, l.ann, []string{byPath["old/Pot v0.FCStd"].ID}))
	assert.Len(t, allFiles(l.design(l.bob, pot)), 3)

	// A shared one ends it, with the export that was made from it.
	require.NoError(t, l.MarkFiles(ctx, l.ann, []string{byPath["Pot v2.FCStd"].ID}))
	gone(pot)
	_, err := l.File(ctx, Viewer{Account: l.bob}, byPath["Pot v2-Lid.stl"].ID)
	assert.ErrorIs(t, err, ErrNotFound)
	assert.Empty(t, l.found(l.bob, Query{Words: []string{"lid"}}))
	require.NoError(t, l.UnmarkFiles(ctx, l.ann, []string{byPath["Pot v2.FCStd"].ID}))
	gone(pot)
	for i := range 2 { // nor when the file is removed, and something else changes
		l.replace(l.ann, append(slices.DeleteFunc(slices.Clone(had), func(e Entry) bool { return e.Path == "Pot v2.FCStd" }), entry(fmt.Sprintf("Unrelated%d.stl", i)))...)
		gone(pot)
	}

	// A file that links to a deleted one would show it in its preview.
	require.NoError(t, l.MarkFiles(ctx, l.ann, []string{l.design(l.ann, part).Current.ID}))
	gone(jar)
	assert.Len(t, l.design(l.bob, cup).Versions, 2, "a design that has nothing to do with it stays")

	// Content that was deleted before it came to a public design is not shown either: not the file, nor what was made
	// from it, nor what links to it or was made from that.
	had = append(entries("Part.FCStd", "Cup v1.FCStd", "Cup v2.FCStd", "Cup v2-Lid.stl", "Cup v1.stl", "Bowl v1.FCStd"),
		linked("Bowl v2.FCStd", "bowl", "Part.FCStd"), as("Bowl v2-Rim.stl", "rim"))
	l.replace(l.ann, had...)
	bowl := l.findMine(l.ann, "Bowl")
	require.NoError(t, l.RemoveTag(ctx, l.ann, cup, Public))
	require.NoError(t, l.MarkFiles(ctx, l.ann, []string{l.design(l.ann, cup).Versions[0].ID}))
	l.tag(l.ann, cup, Public)
	l.tag(l.ann, bowl, Public)
	for _, v := range []Viewer{{Account: l.bob}, {Account: l.bob, Deleted: true}} {
		theirs, err := l.Design(ctx, v, cup)
		require.NoError(t, err)
		assert.Equal(t, []string{"Cup v1.FCStd", "Cup v1.stl"}, paths(allFiles(theirs)))
		theirs, err = l.Design(ctx, v, bowl)
		require.NoError(t, err)
		assert.Equal(t, []string{"Bowl v1.FCStd"}, paths(allFiles(theirs)))
	}
	shared, _ := l.flagged(l.ann, cup)
	assert.Equal(t, []string{"Cup v1.FCStd", "Cup v1.stl"}, shared, "and its owner is not told that others see what they don't")
	versions, err := l.Versions(ctx)
	require.NoError(t, err)
	for _, v := range versions {
		assert.Equal(t, v.Path == "Cup v1.FCStd" || v.Path == "Bowl v1.FCStd", *v.Shared, "what the converter is told: %s", v.Path)
	}

	// That lasts when the deleted files are removed and their marks forgotten, and for exports that come later.
	marks, err := l.Marks(ctx, l.now.Add(day))
	require.NoError(t, err)
	left := slices.DeleteFunc(had, func(e Entry) bool { return e.Path == "Part.FCStd" || e.Path == "Cup v2.FCStd" })
	left = append(left, entry("Cup v2-Foot.stl"), entry("Bowl v2-Foot.stl"))
	for i := range 2 {
		l.replace(l.ann, append(left, entry(fmt.Sprintf("Other%d.stl", i)))...)
		for _, m := range marks {
			require.NoError(t, l.DropMark(ctx, m))
		}
		assert.Equal(t, []string{"Cup v1.FCStd", "Cup v1.stl"}, paths(allFiles(l.design(l.bob, cup))))
		theirs := l.design(l.bob, bowl)
		assert.Equal(t, []string{"Bowl v1.FCStd"}, paths(theirs.Versions), "a link that its owner never agreed to share")
		assert.Empty(t, theirs.Exports)
	}
}

// A file with the name of a public design, in another folder, is the owner's alone, also as the highest version.
func TestPublicDesignKeepsItsFolder(t *testing.T) {
	l := newLib(t)
	had := entries("open/Lid v1.FCStd", "open/Lid v1.stl")
	l.replace(l.ann, had...)
	lid := l.findMine(l.ann, "Lid")
	l.tag(l.ann, lid, Public)
	had = append(had, entry("secret/Lid v9.FCStd"), entry("secret/Lid v9.stl"))
	check := func() {
		t.Helper()
		theirs := l.design(l.bob, lid)
		assert.Equal(t, []string{"open/Lid v1.FCStd", "open/Lid v1.stl"}, paths(allFiles(theirs)))
		assert.Equal(t, "open", theirs.Folder)
		assert.Equal(t, []string{"open"}, theirs.Folders)
		mine := l.design(l.ann, lid)
		assert.Len(t, mine.Versions, 2)
		assert.Equal(t, "open", mine.Folder)
		assert.Empty(t, l.found(l.bob, Query{Folder: "secret"}))
	}
	l.replace(l.ann, had...)
	check()
	for i := range had { // and when all is saved again
		had[i].ModTime = had[i].ModTime.Add(day)
	}
	l.replace(l.ann, had...)
	check()

	// Brought into its folder, it is content from elsewhere.
	l.replace(l.ann, had[0], had[1], as("open/Lid v9.FCStd", had[2].SHA256))
	assert.Equal(t, []string{"open/Lid v1.FCStd", "open/Lid v1.stl"}, paths(allFiles(l.design(l.bob, lid))))

	// What is no longer public has the folder of its current version.
	l.replace(l.ann, had...)
	require.NoError(t, l.RemoveTag(ctx, l.ann, lid, Public))
	assert.Equal(t, "secret", l.design(l.ann, lid).Folder)

	// With its only shared version gone to another folder it is not public any more.
	l.replace(l.ann, entries("box/Pot v1.FCStd")...)
	pot := l.findMine(l.ann, "Pot")
	l.tag(l.ann, pot, Public)
	l.replace(l.ann, entries("crate/Pot v1.FCStd")...)
	assert.NotContains(t, l.design(l.ann, pot).Tags, Public)
	assert.Equal(t, "crate", l.design(l.ann, pot).Folder)
	_, err := l.Design(ctx, Viewer{Account: l.bob}, pot)
	assert.ErrorIs(t, err, ErrNotFound)
}
