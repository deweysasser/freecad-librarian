package store

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBambuddyFolder(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "x.db"))
	require.NoError(t, err)
	defer s.Close()
	ctx, k := t.Context(), sealer(t, "a")
	ann, err := s.CreateAccount(ctx, Account{Issuer: "i", Subject: "ann", Dir: "ann"})
	require.NoError(t, err)
	bob, err := s.CreateAccount(ctx, Account{Issuer: "i", Subject: "bob", Dir: "bob"})
	require.NoError(t, err)
	has := func(account string, want *Folder) {
		t.Helper()
		got, err := s.BambuddyFolder(ctx, account)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}

	has(ann.ID, nil)
	require.NoError(t, s.SetBambuddyKey(ctx, k, ann.ID, "bb_x"))
	require.NoError(t, s.SetBambuddyFolder(ctx, ann.ID, Folder{7, "Lids"}))
	require.NoError(t, s.SetBambuddyFolder(ctx, ann.ID, Folder{8, "Lids/Small"}))
	has(ann.ID, &Folder{8, "Lids/Small"})
	has(bob.ID, nil)
	require.NoError(t, s.DeleteBambuddyKey(ctx, ann.ID))
	has(ann.ID, &Folder{8, "Lids/Small"})
	require.NoError(t, s.DeleteBambuddyFolder(ctx, ann.ID))
	require.NoError(t, s.DeleteBambuddyFolder(ctx, ann.ID), "it is gone, as asked")
	has(ann.ID, nil)
	require.NoError(t, s.SetDisabled(ctx, ann.ID, true))
	assert.ErrorIs(t, s.SetBambuddyFolder(ctx, ann.ID, Folder{7, "Lids"}), ErrNotFound)
}

// A database from before there were default folders keeps its Bambuddy keys.
func TestOlderDatabaseKeepsKeys(t *testing.T) {
	now := slices.Clone(migrations)
	defer func() { migrations = now }()
	for _, had := range []int{3, 4, 5} {
		name, ctx, k := filepath.Join(t.TempDir(), "x.db"), t.Context(), sealer(t, "a")
		migrations = now[:had]
		s, err := Open(name)
		require.NoError(t, err)
		ann, err := s.CreateAccount(ctx, Account{Issuer: "i", Subject: "ann", Dir: "ann"})
		require.NoError(t, err)
		require.NoError(t, s.SetBambuddyKey(ctx, k, ann.ID, "bb_x"))
		require.NoError(t, s.Close())

		migrations = now
		s, err = Open(name)
		require.NoError(t, err, fmt.Sprint("with ", had))
		key, err := s.BambuddyKey(ctx, k, ann.ID)
		require.NoError(t, err)
		assert.Equal(t, "bb_x", key)
		require.NoError(t, s.SetBambuddyFolder(ctx, ann.ID, Folder{7, "Lids"}))
		require.NoError(t, s.Close())
	}
}
