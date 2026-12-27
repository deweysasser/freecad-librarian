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
	assert.Error(t, s.AddSent(ctx, Sent{Account: ann.ID, Server: "a", ID: 2, Design: "lid", Size: 10, SHA256: "abc"}), "it does not replace the same")
	has(ann.ID, two)
	for _, c := range []struct {
		id   int
		size int64
		sha  string
		want bool
	}{{1, 10, "abc", false}, {2, 10, "abc", true}, {3, 10, "abc", true}, {2, 11, "abc", false}, {2, 10, "abd", false}} {
		got, err := s.HasSent(ctx, Sent{Account: ann.ID, Server: "a", ID: c.id, Size: c.size, SHA256: c.sha})
		require.NoError(t, err)
		assert.Equal(t, c.want, got, c)
	}
	// With other content the old one is gone, but only this account's and only if the new one can be saved.
	other := Sent{Account: ann.ID, Server: "a", ID: 2, Design: "none", SHA256: "new", Time: at}
	assert.Error(t, s.AddSent(ctx, other))
	has(ann.ID, two)
	other.Design, other.ID = "lid", 1
	require.NoError(t, s.AddSent(ctx, other))
	other.ID = 2
	require.NoError(t, s.AddSent(ctx, other))
	got, err := s.SentOf(ctx, ann.ID, "a", "hook")
	require.NoError(t, err)
	assert.Empty(t, got)
	has(bob.ID, theirs)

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
