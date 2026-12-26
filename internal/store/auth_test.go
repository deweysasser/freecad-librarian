package store

import (
	"crypto/sha256"
	"errors"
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

func TestLinkAccounts(t *testing.T) {
	l := newLib(t)
	of := func(id string) Account {
		a, err := l.Account(ctx, id)
		require.NoError(t, err)
		return a
	}
	ann, bob := of(l.ann), of(l.bob)
	link := func(a Account, dir string) Link { return Link{Issuer: a.Issuer, Subject: a.Subject, Dir: dir} }
	stranger := Account{Issuer: ann.Issuer, Subject: "nobody yet"}

	require.NoError(t, l.LinkAccounts(ctx, []Link{{ann.Issuer, ann.Subject, "work", true}, link(stranger, "ann")}))
	assert.Equal(t, "work", of(l.ann).Dir)
	assert.True(t, of(l.ann).ReadOnly)
	require.NoError(t, l.LinkAccounts(ctx, []Link{link(ann, "Work")}), "its own folder is not in the way")
	require.NoError(t, l.LinkAccounts(ctx, []Link{link(ann, "bob"), link(bob, "WORK")}), "a swap")
	assert.Equal(t, "bob", of(l.ann).Dir)
	assert.Equal(t, "WORK", of(l.bob).Dir)
	for range 2 { // in either order, a chain
		require.NoError(t, l.LinkAccounts(ctx, []Link{link(ann, "work"), link(bob, "new")}))
		require.NoError(t, l.LinkAccounts(ctx, []Link{link(bob, "work"), link(ann, "new")}))
	}

	for name, bad := range map[string][]Link{
		"held":            {link(ann, "moved"), link(stranger, "Work")},
		"not a name":      {link(ann, "moved"), link(bob, "../x")},
		"twice":           {link(ann, "same"), link(bob, "SAME")},
		"twice, promised": {link(ann, "same"), link(stranger, "same")},
	} {
		var at *LinkError
		require.ErrorAs(t, l.LinkAccounts(ctx, bad), &at, name)
		assert.Equal(t, 1, at.Entry, name)
		assert.Equal(t, "new", of(l.ann).Dir, "nothing has changed")
		assert.Equal(t, "work", of(l.bob).Dir)
	}
	err := l.LinkAccounts(ctx, []Link{link(stranger, "work")})
	assert.ErrorIs(t, err, ErrDirTaken)
	var at *LinkError
	require.ErrorAs(t, err, &at)
	assert.Equal(t, bob.Issuer, at.Holder)
}

func TestEmptyIndexOnlyAsItWas(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entries("Jar v1.FCStd", "a.md")...)
	had, err := l.Entries(ctx, l.ann)
	require.NoError(t, err)
	l.replace(l.ann, entries("Jar v1.FCStd", "a.md", "Jar v2.FCStd")...)
	yes := func() error { return nil }
	assert.Error(t, l.EmptyIndex(ctx, l.ann, had, yes))
	had, err = l.Entries(ctx, l.ann)
	require.NoError(t, err)
	assert.Len(t, had, 3)
	no := errors.New("a file came")
	assert.ErrorIs(t, l.EmptyIndex(ctx, l.ann, had, func() error { return no }), no)
	still, err := l.Entries(ctx, l.ann)
	require.NoError(t, err)
	assert.Equal(t, had, still)
	require.NoError(t, l.EmptyIndex(ctx, l.ann, had, yes))
	had, err = l.Entries(ctx, l.ann)
	require.NoError(t, err)
	assert.Empty(t, had)
}

func TestOpenAsItIs(t *testing.T) {
	file := path.Join(t.TempDir(), "x.db")
	_, err := OpenAsItIs(file)
	require.Error(t, err)
	assert.NoFileExists(t, file)
	all := migrations
	defer func() { migrations = all }()
	migrations = all[:1]
	s, err := Open(file)
	require.NoError(t, err)
	require.NoError(t, s.Close())
	migrations = all
	for range 2 {
		_, err = OpenAsItIs(file)
		require.ErrorContains(t, err, "version", "it stays old")
	}
	s, err = Open(file)
	require.NoError(t, err)
	require.NoError(t, s.Close())
	s, err = OpenAsItIs(file)
	require.NoError(t, err)
	require.NoError(t, s.Close())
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
