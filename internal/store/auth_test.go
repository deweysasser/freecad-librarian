package store

import (
	"crypto/sha256"
	"path"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A database from before there were sessions gets them, and keeps what it has.
func TestMigrationAddsSessions(t *testing.T) {
	file := path.Join(t.TempDir(), "x.db")
	all := migrations
	migrations = all[:1]
	defer func() { migrations = all }()
	s, err := Open(file)
	require.NoError(t, err)
	a, err := s.CreateAccount(ctx, Account{Issuer: "i", Subject: "s", Name: "Ann", Dir: "ann"})
	require.NoError(t, err)
	require.Error(t, s.AddSession(ctx, a.ID, sha256.Sum256(nil), time.Now().Add(time.Hour)))
	require.NoError(t, s.Close())

	migrations = all
	s, err = Open(file)
	require.NoError(t, err)
	defer s.Close()
	require.NoError(t, s.AddSession(ctx, a.ID, sha256.Sum256(nil), time.Now().Add(time.Hour)))
	got, err := s.SessionAccount(ctx, sha256.Sum256(nil))
	require.NoError(t, err)
	assert.Equal(t, a, got)
}

func TestAccountsNeverShareAFolder(t *testing.T) {
	l := newLib(t)
	_, err := l.CreateAccount(ctx, Account{Issuer: "i", Subject: "1", Dir: "J\u00fcrgen"})
	require.NoError(t, err)
	for _, dir := range []string{"ann", "ANN", "j\u00fcrgen", "Ju\u0308rgen", "\uff41nn"} {
		_, err := l.CreateAccount(ctx, Account{Issuer: "i", Subject: "2", Dir: dir})
		assert.ErrorIs(t, err, ErrDirTaken, dir)
	}
	for _, dir := range []string{"", ".", "..", "../x", "a/b", "/a", "a/", ".hidden", "a\x00b", "a\nb", "a\\b", "\xff"} {
		_, err := l.CreateAccount(ctx, Account{Issuer: "i", Subject: "2", Dir: dir})
		assert.Error(t, err, "%q", dir)
	}
}

func TestLinkAccount(t *testing.T) {
	l := newLib(t)
	a, err := l.Account(ctx, l.ann)
	require.NoError(t, err)
	require.NoError(t, l.LinkAccount(ctx, a.Issuer, a.Subject, "work", true))
	a, err = l.Account(ctx, l.ann)
	require.NoError(t, err)
	assert.Equal(t, "work", a.Dir)
	assert.True(t, a.ReadOnly)
	require.NoError(t, l.LinkAccount(ctx, a.Issuer, a.Subject, "Work", false), "its own folder is not in the way")

	assert.ErrorIs(t, l.LinkAccount(ctx, a.Issuer, a.Subject, "BOB", false), ErrDirTaken)
	assert.ErrorIs(t, l.LinkAccount(ctx, a.Issuer, "nobody yet", "bob", false), ErrDirTaken)
	assert.NoError(t, l.LinkAccount(ctx, a.Issuer, "nobody yet", "free", false))
	assert.Error(t, l.LinkAccount(ctx, a.Issuer, a.Subject, "../x", false))
}

func TestTokensAreTheirOwnersOnly(t *testing.T) {
	l := newLib(t)
	made, err := l.AddToken(ctx, l.ann, sha256.Sum256([]byte("a")), Token{Name: "plugin", Write: true})
	require.NoError(t, err)
	assert.Equal(t, ErrNotFound, l.DeleteToken(ctx, l.bob, made.ID))
	theirs, err := l.Tokens(ctx, l.bob)
	require.NoError(t, err)
	assert.Empty(t, theirs)
	mine, err := l.Tokens(ctx, l.ann)
	require.NoError(t, err)
	assert.Equal(t, []Token{made}, mine)
	require.NoError(t, l.DeleteToken(ctx, l.ann, made.ID))
	assert.Equal(t, ErrNotFound, l.DeleteToken(ctx, l.ann, made.ID))
}
