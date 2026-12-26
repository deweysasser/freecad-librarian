package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAccounts(t *testing.T) {
	l := newLib(t)
	off, err := l.CreateAccount(ctx, Account{Issuer: "i", Subject: "s", Name: "Cat", Dir: "Cat", Disabled: true, LastSignIn: noon})
	require.NoError(t, err)

	got, err := l.Accounts(ctx)
	require.NoError(t, err)
	require.Len(t, got, 3)
	assert.Equal(t, []string{"Cat", "ann", "bob"}, []string{got[0].Dir, got[1].Dir, got[2].Dir})
	assert.True(t, got[0].LastSignIn.Equal(noon))
	got[0].LastSignIn = off.LastSignIn
	assert.Equal(t, off, got[0])
	assert.Equal(t, l.ann, got[1].ID)
	assert.False(t, got[1].Disabled)
}

// What Entries returns, with the notes' text, must be good enough for Replace.
func TestEntries(t *testing.T) {
	l := newLib(t)
	in := entries("Jar v1.FCStd", "Jar v1.md", "Jar v1.stl", "Jar v1.sync-conflict-1.FCStd", "a/of nothing.stl")
	in[1].Text = "about lids"
	l.replace(l.ann, in...)
	l.replace(l.bob, entry("Hook.FCStd"))

	got, err := l.Entries(ctx, l.ann)
	require.NoError(t, err)
	require.Len(t, got, len(in))
	for i, e := range got {
		assert.True(t, e.ModTime.Equal(in[i].ModTime))
		e.ModTime = in[i].ModTime
		want := in[i]
		want.Text = "" // read it from the note again
		assert.Equal(t, want, e)
	}
	changed, err := l.Replace(ctx, l.ann, got)
	require.NoError(t, err)
	assert.False(t, changed)

	got, err = l.Entries(ctx, "nobody")
	require.NoError(t, err)
	assert.Empty(t, got)
}
