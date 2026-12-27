package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSent(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "x.db"))
	require.NoError(t, err)
	defer s.Close()
	ctx := t.Context()
	ann, err := s.CreateAccount(ctx, Account{Issuer: "i", Subject: "ann", Dir: "ann"})
	require.NoError(t, err)
	bob, err := s.CreateAccount(ctx, Account{Issuer: "i", Subject: "bob", Dir: "bob"})
	require.NoError(t, err)
	for _, d := range []string{"hook", "lid"} {
		_, err = s.db.ExecContext(ctx, `INSERT INTO designs (id, account, folder, key) VALUES (?, ?, '.', ?)`, d, ann.ID, d)
		require.NoError(t, err)
	}
	nobody := 0
	at := time.Unix(1700000000, 5)
	add := func(account, server, design string, id int, user *int) Sent {
		f := Sent{account, server, id, design, "Hook v1.FCStd", "Hook v1.3mf", 7, 10, "abc", user, at.Add(time.Duration(id))}
		require.NoError(t, s.AddSent(ctx, f))
		return f
	}
	one, two := add(ann.ID, "a", "hook", 1, &nobody), add(ann.ID, "a", "hook", 2, nil)
	add(ann.ID, "a", "lid", 3, nil)
	add(ann.ID, "b", "hook", 1, nil)
	theirs := add(bob.ID, "a", "hook", 1, nil)
	has := func(account string, want ...Sent) {
		t.Helper()
		got, err := s.SentOf(ctx, account, "a", "hook")
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	has(ann.ID, two, one)
	has(bob.ID, theirs)
	require.NoError(t, s.ForgetSent(ctx, ann.ID, "a", 1))
	require.NoError(t, s.ForgetSent(ctx, ann.ID, "a", 1))
	has(ann.ID, two)
	has(bob.ID, theirs)
	assert.Error(t, s.AddSent(ctx, Sent{Account: ann.ID, Server: "a", ID: 2, Design: "lid"}), "it does not replace another")
	has(ann.ID, two)
	for id, want := range map[int]bool{1: false, 2: true, 3: true} {
		got, err := s.HasSent(ctx, ann.ID, "a", id)
		require.NoError(t, err)
		assert.Equal(t, want, got, id)
	}

	older := func(account string) bool {
		on, err := s.RemoveOlder(ctx, account)
		require.NoError(t, err)
		return on
	}
	assert.False(t, older(ann.ID))
	require.NoError(t, s.SetRemoveOlder(ctx, ann.ID, true))
	require.NoError(t, s.SetRemoveOlder(ctx, ann.ID, true))
	assert.True(t, older(ann.ID))
	assert.False(t, older(bob.ID))
	require.NoError(t, s.SetRemoveOlder(ctx, ann.ID, false))
	assert.False(t, older(ann.ID))
	require.NoError(t, s.SetDisabled(ctx, ann.ID, true))
	assert.ErrorIs(t, s.SetRemoveOlder(ctx, ann.ID, true), ErrNotFound)
}
