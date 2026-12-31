package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Designs with one name in several folders become one, and that shares nothing which was not shared before.
func TestMergeMigration(t *testing.T) {
	l := newLib(t)
	_, err := l.db.Exec(`DROP INDEX designs_key`)
	require.NoError(t, err)
	design := func(id, folder, key string, vanished bool, tags ...string) {
		t.Helper()
		var gone any
		if vanished {
			gone = 1
		}
		_, err := l.db.Exec(`INSERT INTO designs (id, account, folder, key, vanished) VALUES (?, ?, ?, ?, ?)`, id, l.ann, folder, key, gone)
		require.NoError(t, err)
		for _, tag := range tags {
			_, err = l.db.Exec(`INSERT INTO tags (design, tag) VALUES (?, ?)`, id, tag)
			require.NoError(t, err)
			if tag == Public {
				_, err = l.db.Exec(`INSERT INTO grants (design, sha256, kind) VALUES (?1, 'sha of ' || ?1, ''); INSERT INTO agreed (design, path) VALUES (?1, 'linked by ' || ?1)`, id)
				require.NoError(t, err)
			}
		}
		if !vanished {
			_, err = l.db.Exec(`INSERT INTO files (id, account, path, folder, kind, size, modified, sha256, search, text_unknown, design, rank, names_private)
				VALUES ('file of ' || ?1, ?2, ?3 || '/' || ?4 || '.FCStd', ?3, 'design', 1, 1, 'sha of ' || ?1, '', 0, ?1, 0, 0)`, id, l.ann, folder, key)
			require.NoError(t, err)
		}
	}
	design("jar1", "a", "jar", false, Public, "x")
	design("jar2", "b", "jar", false, Public, "y")
	design("pot1", "a", "pot", false, Public)
	design("pot2", "b", "pot", false, "x")
	design("lid1", "a", "lid", false)
	design("lid2", "b", "lid", false, Public)
	design("cup1", "a", "cup", true, "old")
	design("cup2", "b", "cup", false, Public)
	design("mug1", "a", "mug", false, "x", "y")
	design("mug2", "b", "mug", false, "y", "z")
	design("one1", "a", "one", false, Public, "x")
	_, err = l.db.Exec(`INSERT INTO designs (id, account, folder, key) VALUES ('bobs', ?, 'a', 'jar')`, l.bob)
	require.NoError(t, err)

	_, err = l.db.Exec(mergeSchema)
	require.NoError(t, err)

	strings := func(query string, args ...any) []string {
		t.Helper()
		rows, err := l.db.Query(query, args...)
		out, err := collect(rows, err, scanString)
		require.NoError(t, err)
		return out
	}
	assert.Equal(t, []string{"bobs", "cup2", "jar1", "lid1", "mug1", "one1", "pot1"}, strings(`SELECT id FROM designs ORDER BY id`),
		"one of each name and account is left, and not one that had vanished")
	for id, want := range map[string][]string{
		"jar1": {Public, "x", "y"},
		"pot1": {"x"},
		"lid1": nil,
		"cup2": {"old", Public},
		"mug1": {"x", "y", "z"},
		"one1": {Public, "x"},
	} {
		assert.Equal(t, want, strings(`SELECT tag FROM tags WHERE design = ? ORDER BY tag`, id), id)
	}
	assert.Equal(t, []string{"sha of cup2", "sha of jar1", "sha of one1"}, strings(`SELECT sha256 FROM grants ORDER BY sha256`),
		"only what the one that is left had shared itself")
	assert.Equal(t, []string{"linked by cup2", "linked by jar1", "linked by one1"}, strings(`SELECT path FROM agreed ORDER BY path`))
	assert.Equal(t, []string{"cup2", "jar1", "jar1", "lid1", "lid1", "mug1", "mug1", "one1", "pot1", "pot1"}, strings(`SELECT design FROM files ORDER BY design`))
	_, err = l.db.Exec(`INSERT INTO designs (id, account, folder, key) VALUES ('again', ?, 'c', 'jar')`, l.ann)
	assert.Error(t, err, "a name is there once for an account")
}
