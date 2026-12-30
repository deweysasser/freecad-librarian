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
	assert.Len(t, l.design(l.ann, jar).Versions, 3, "a version in another folder is of the same design")
	l.tag(l.ann, jar, Public)
	l.tag(l.ann, pot, Public)
	all := Viewer{Account: l.ann, Deleted: true}
	byPath := map[string]File{}
	for _, f := range allFiles(l.design(l.ann, jar)) {
		byPath[f.Path] = f
	}
	require.Len(t, l.design(l.bob, jar).Versions, 2, "of the versions, others see those in the design's folder")

	require.NoError(t, l.MarkFiles(ctx, l.ann, []string{byPath["Jar v2.FCStd"].ID}))
	require.NoError(t, l.MarkFiles(ctx, l.bob, []string{byPath["Jar v1.FCStd"].ID}), "another's file is left alone")
	mine := l.design(l.ann, jar)
	assert.Equal(t, []string{"Jar v1.FCStd", "old/Jar v0.FCStd"}, paths(mine.Versions))
	assert.Equal(t, "Jar v1.FCStd", mine.Current.Path)
	assert.Equal(t, []string{"Jar v1.FCStd"}, paths(l.design(l.bob, jar).Versions))
	_, err := l.File(ctx, Viewer{Account: l.bob}, byPath["Jar v2.FCStd"].ID)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = l.File(ctx, Viewer{Account: l.bob, Deleted: true}, byPath["Jar v2.FCStd"].ID)
	assert.ErrorIs(t, err, ErrNotFound, "asking for what is deleted shows nothing of others")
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
	assert.Equal(t, []string{"Pot"}, l.found(l.bob, Query{}))
	_, err = l.Design(ctx, Viewer{Account: l.bob, Deleted: true}, jar)
	assert.ErrorIs(t, err, ErrNotFound)
	p, err := l.Search(ctx, all, Query{Sort: SortName})
	require.NoError(t, err)
	require.Len(t, p.Designs, 2)
	assert.True(t, p.Designs[0].Deleted)
	assert.False(t, p.Designs[1].Deleted)

	// A file that is saved again is no longer the one that was deleted.
	saved := entries("Jar v1.FCStd", "Jar v2.FCStd", "Jar v2-Lid.stl", "old/Jar v0.FCStd", "Pot v1.FCStd")
	saved[0].SHA256 = "saved again"
	l.replace(l.ann, saved...)
	assert.Equal(t, []string{"Jar v1.FCStd"}, paths(l.design(l.ann, jar).Versions))

	require.NoError(t, l.UnmarkFiles(ctx, l.ann, ids))
	assert.Len(t, l.design(l.ann, jar).Versions, 3)
}

// A mark is for content: a deleted file that is moved, by whatever, stays deleted, and what was made from a deleted
// version is not for others.
func TestMarkedContent(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entries("Jar v1.FCStd", "Jar v2.FCStd", "Jar v2-Lid.stl")...)
	jar := l.findMine(l.ann, "Jar")
	l.tag(l.ann, jar, Public)
	mine := l.design(l.ann, jar)
	v2, lid := mine.Versions[0], mine.Exports[0]
	require.Equal(t, "Jar v2.FCStd", v2.Path)
	require.NoError(t, l.MarkFiles(ctx, l.ann, []string{v2.ID}))

	assert.Equal(t, []string{"Jar v1.FCStd"}, paths(allFiles(l.design(l.bob, jar))))
	_, err := l.File(ctx, Viewer{Account: l.bob}, lid.ID)
	assert.ErrorIs(t, err, ErrNotFound)
	assert.Empty(t, l.found(l.bob, Query{Words: []string{"lid"}}))
	assert.Equal(t, []string{"Jar v1.FCStd", "Jar v2-Lid.stl"}, paths(allFiles(l.design(l.ann, jar))), "its owner still has the export")
	shared, _ := l.flagged(l.ann, jar)
	assert.Equal(t, []string{"Jar v1.FCStd"}, shared, "and is not told that others see what they don't")

	moved := entries("Jar v1.FCStd", "Jar v3.FCStd", "Jar v2-Lid.stl")
	moved[1].SHA256 = v2.SHA256
	l.replace(l.ann, moved...)
	assert.Equal(t, []string{"Jar v1.FCStd"}, paths(l.design(l.ann, jar).Versions))
	assert.Equal(t, []string{"Jar v1.FCStd"}, paths(l.design(l.bob, jar).Versions))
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

// Deleting withdraws more than the file: what links to it, the public tag of a design with nothing else to show, and
// for good the exports of a version that is removed.
func TestMarkedWithdraws(t *testing.T) {
	l := newLib(t)
	had := append(entries("Part.FCStd", "Pot v1.FCStd", "Pot v2.FCStd", "Pot v2-Lid.stl"), linked("Jar v1.FCStd", "jar", "Part.FCStd"))
	l.replace(l.ann, had...)
	jar, pot, part := l.findMine(l.ann, "Jar"), l.findMine(l.ann, "Pot"), l.findMine(l.ann, "Part")
	l.tag(l.ann, jar, Public)
	l.tag(l.ann, pot, Public)
	require.Len(t, l.design(l.bob, jar).Versions, 1)

	// A file that links to a deleted one would show it in its preview.
	linkedTo := l.design(l.ann, part).Current.ID
	require.NoError(t, l.MarkFiles(ctx, l.ann, []string{linkedTo}))
	_, err := l.Design(ctx, Viewer{Account: l.bob}, jar)
	assert.ErrorIs(t, err, ErrNotFound)
	shared, _ := l.flagged(l.ann, jar)
	assert.Empty(t, shared)
	require.NoError(t, l.UnmarkFiles(ctx, l.ann, []string{linkedTo}))
	assert.Len(t, l.design(l.bob, jar).Versions, 1)

	// A version that is removed after it was deleted takes the sharing of its exports along.
	v2 := l.design(l.ann, pot).Versions[0]
	require.NoError(t, l.MarkFiles(ctx, l.ann, []string{v2.ID}))
	require.NoError(t, l.HoldBackMadeFrom(ctx, Mark{Account: l.ann, SHA256: v2.SHA256}))
	gone := slices.DeleteFunc(slices.Clone(had), func(e Entry) bool { return e.Path == "Pot v2.FCStd" })
	for range 2 {
		l.replace(l.ann, gone...)
		assert.Equal(t, []string{"Pot v1.FCStd"}, paths(allFiles(l.design(l.bob, pot))))
		assert.Equal(t, []string{"Pot v2-Lid.stl"}, paths(l.design(l.ann, pot).LooseExports), "its owner still has the export")
		gone = append(gone, entry(fmt.Sprintf("Unrelated%d.stl", len(gone))))
	}

	// A public design with all its shared versions deleted is not public, and a new file does not make it so.
	require.NoError(t, l.MarkFiles(ctx, l.ann, []string{l.design(l.ann, pot).Versions[0].ID}))
	deleted, err := l.Design(ctx, Viewer{Account: l.ann, Deleted: true}, pot)
	require.NoError(t, err)
	assert.NotContains(t, deleted.Tags, Public)
	l.replace(l.ann, append(gone, entry("Pot v3.FCStd"))...)
	_, err = l.Design(ctx, Viewer{Account: l.bob}, pot)
	assert.ErrorIs(t, err, ErrNotFound)
	assert.NotContains(t, l.design(l.ann, pot).Tags, Public)
}
