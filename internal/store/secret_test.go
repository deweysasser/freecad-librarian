package store

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sealer(t *testing.T, fill string) *Sealer {
	s, err := NewSealer(base64.StdEncoding.EncodeToString([]byte(strings.Repeat(fill, 32))))
	require.NoError(t, err)
	return s
}

func TestSealer(t *testing.T) {
	for _, bad := range []string{"", "SECRET", "SECRET!!", base64.StdEncoding.EncodeToString(make([]byte, 16)), base64.StdEncoding.EncodeToString(make([]byte, 33))} {
		_, err := NewSealer(bad)
		require.Error(t, err, bad)
		assert.NotContains(t, err.Error(), "SECRET")
	}
	_, err := NewSealer(" " + base64.StdEncoding.EncodeToString(make([]byte, 32)) + "\n")
	assert.NoError(t, err)
}

func TestBambuddyKey(t *testing.T) {
	name := filepath.Join(t.TempDir(), "x.db")
	s, err := Open(name)
	require.NoError(t, err)
	defer s.Close()
	ctx, k := t.Context(), sealer(t, "a")
	ann, err := s.CreateAccount(ctx, Account{Issuer: "i", Subject: "ann", Dir: "ann"})
	require.NoError(t, err)
	bob, err := s.CreateAccount(ctx, Account{Issuer: "i", Subject: "bob", Dir: "bob"})
	require.NoError(t, err)

	_, err = s.BambuddyKey(ctx, k, ann.ID)
	assert.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, s.SetBambuddyKey(ctx, k, ann.ID, "bb_first"))
	require.NoError(t, s.SetBambuddyKey(ctx, k, ann.ID, "bb_second"))
	got, err := s.BambuddyKey(ctx, k, ann.ID)
	require.NoError(t, err)
	assert.Equal(t, "bb_second", got)
	_, err = s.BambuddyKey(ctx, sealer(t, "b"), ann.ID)
	assert.ErrorIs(t, err, ErrSealed, "with another LIBRARIAN_KEY")

	// Whoever can write to the database can't give themselves another's key.
	_, err = s.db.Exec(`INSERT INTO bambuddy_keys SELECT ?, sealed FROM bambuddy_keys WHERE account = ?`, bob.ID, ann.ID)
	require.NoError(t, err)
	_, err = s.BambuddyKey(ctx, k, bob.ID)
	assert.ErrorIs(t, err, ErrSealed)
	_, err = s.db.Exec(`UPDATE bambuddy_keys SET sealed = x'01' WHERE account = ?`, bob.ID)
	require.NoError(t, err)
	_, err = s.BambuddyKey(ctx, k, bob.ID)
	assert.ErrorIs(t, err, ErrSealed)

	for _, f := range []string{name, name + "-wal"} {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		assert.NotContains(t, string(b), "bb_")
	}

	require.NoError(t, s.DeleteBambuddyKey(ctx, ann.ID))
	require.NoError(t, s.DeleteBambuddyKey(ctx, ann.ID), "it is gone, as asked")
	_, err = s.BambuddyKey(ctx, k, ann.ID)
	assert.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, s.SetDisabled(ctx, ann.ID, true))
	assert.ErrorIs(t, s.SetBambuddyKey(ctx, k, ann.ID, "bb_x"), ErrNotFound)
}
