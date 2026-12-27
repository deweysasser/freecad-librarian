package program

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zenizh/go-capturer"

	"github.com/deweysasser/freecad-librarian/internal/auth"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var o Options
	k, err := o.Parse(append([]string{"--quiet"}, args...))
	if err != nil {
		return "", err
	}
	k.BindTo(t.Context(), (*context.Context)(nil))
	out := capturer.CaptureStdout(func() { err = k.Run(&o) })
	return out, err
}

func TestAccountCommands(t *testing.T) {
	data, lib := t.TempDir(), t.TempDir()
	_, err := run(t, "account", "list", "--data", data)
	require.Error(t, err, "a wrong --data")
	left, err := os.ReadDir(data)
	require.NoError(t, err)
	assert.Empty(t, left, "no new database there")

	// It stays open, as in a server.
	st, err := store.Open(filepath.Join(data, databaseName))
	require.NoError(t, err)
	defer st.Close()
	a, err := st.CreateAccount(t.Context(), store.Account{Issuer: "https://id.example", Subject: "sub-1", Name: "Ann B", Dir: "ann", LastSignIn: time.Now()})
	require.NoError(t, err)

	out, err := run(t, "account", "list", "--data", data)
	require.NoError(t, err)
	assert.Regexp(t, `ann +Ann B +.*https://id\.example +sub-1 +`+a.ID, out, "the ID is what the log and the metrics have")
	assert.NotContains(t, out, "disabled")

	key := [32]byte{1}
	require.NoError(t, st.AddSession(t.Context(), a.ID, key, time.Now().Add(time.Hour)))
	_, err = run(t, "account", "disable", "ann", "--data", data)
	require.NoError(t, err)
	_, err = st.SessionAccount(t.Context(), key)
	assert.Equal(t, store.ErrNotFound, err)
	out, err = run(t, "account", "list", "--data", data)
	require.NoError(t, err)
	assert.Contains(t, out, "disabled")
	_, err = run(t, "account", "enable", "ann", "--data", data)
	require.NoError(t, err)
	a, err = st.Account(t.Context(), a.ID)
	require.NoError(t, err)
	assert.False(t, a.Disabled)
	_, err = run(t, "account", "disable", "Ann B", "--data", data)
	assert.Error(t, err, "names are not unique, folders are")

	accept := func() error {
		_, err := run(t, "account", "accept-empty", "ann", "--data", data, "--library", lib)
		return err
	}
	has := func() int {
		entries, err := st.Entries(t.Context(), a.ID)
		require.NoError(t, err)
		return len(entries)
	}
	_, err = st.Replace(t.Context(), a.ID, []store.Entry{{Path: "Jar.FCStd", SHA256: "x", Kind: store.KindDesign}})
	require.NoError(t, err)
	assert.Error(t, accept(), "the folder is missing")
	assert.Equal(t, 1, has())
	design := filepath.Join(lib, "ann", "Hook.FCStd")
	require.NoError(t, os.Mkdir(filepath.Dir(design), 0o700))
	require.NoError(t, os.WriteFile(design, nil, 0o600))
	assert.Error(t, accept(), "there is a design")
	assert.Equal(t, 1, has())
	require.NoError(t, os.Remove(design))
	assert.NoError(t, accept())
	assert.Zero(t, has())

	assert.Contains(t, AcceptEmpty{}.Help(), "public")
}

func TestAuthSettings(t *testing.T) {
	links := filepath.Join(t.TempDir(), "accounts.yaml")
	require.NoError(t, os.WriteFile(links, []byte("- {issuer: https://id.example, subject: s, dir: ann, readonly: true}\n"), 0o600))
	t.Setenv("OIDC_CLIENT_SECRET", "s3cret")
	s := AuthSettings{OIDCIssuer: "https://id.example", OIDCClientID: "c", OIDCGroup: new("makers"), OIDCGroupsClaim: "roles", PublicURL: "https://x.example", Accounts: NotBlank(links)}
	got, err := s.Config("127.0.0.1:1", "/library")
	require.NoError(t, err)
	assert.Equal(t, auth.Config{Issuer: "https://id.example", ClientID: "c", ClientSecret: "s3cret", Group: "makers", GroupsClaim: "roles",
		PublicURL: "https://x.example", Links: []auth.Link{{Issuer: "https://id.example", Subject: "s", Dir: "ann", ReadOnly: true}},
		Listen: "127.0.0.1:1", Library: "/library"}, got)

	require.NoError(t, os.WriteFile(links, []byte("- {issuer: i, subject: s, folder: ann}\n"), 0o600))
	_, err = s.Config("", "")
	assert.ErrorContains(t, err, "--accounts")
	s.Accounts = NotBlank(links + "x")
	_, err = s.Config("", "")
	assert.Error(t, err)
}

// What the flags give reaches the checks: --local-user with a secret in the environment, too.
func TestLocalUserFlag(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "x.db"))
	require.NoError(t, err)
	defer st.Close()
	start := func(listen string, args ...string) error {
		var o struct {
			AuthSettings
		}
		k, err := kong.New(&o)
		require.NoError(t, err)
		_, err = k.Parse(args)
		require.NoError(t, err)
		c, err := o.Config(listen, t.TempDir())
		require.NoError(t, err)
		_, err = auth.New(t.Context(), c, st, zerolog.Nop())
		return err
	}
	t.Setenv("OIDC_CLIENT_SECRET", "")
	assert.NoError(t, start("127.0.0.1:0", "--local-user", "ann"))
	assert.Error(t, start(":0", "--local-user", "ann"))
	assert.Error(t, start("127.0.0.1:0", "--local-user", "ann", "--oidc-group", "x"))
	assert.Error(t, start("127.0.0.1:0", "--local-user", "ann", "--oidc-groups-claim", "x"))
	assert.Error(t, start("127.0.0.1:0"), "no way to sign in")
	t.Setenv("OIDC_CLIENT_SECRET", "x")
	assert.Error(t, start("127.0.0.1:0", "--local-user", "ann"))
	assert.NoError(t, start("127.0.0.1:0", "--oidc-issuer", "https://id.example", "--oidc-client-id", "c", "--public-url", "https://x.example"))
}

// Every setting has a variable, which a flag overrules.
func TestSettingsFromTheEnvironment(t *testing.T) {
	links := filepath.Join(t.TempDir(), "accounts.yaml")
	require.NoError(t, os.WriteFile(links, nil, 0o600))
	want := AuthSettings{OIDCIssuer: "i", OIDCClientID: "c", OIDCGroup: new("g"), OIDCGroupsClaim: "r", PublicURL: "p", Accounts: NotBlank(links), LocalUser: "l"}
	for k, v := range map[string]string{"OIDC_ISSUER": "i", "OIDC_CLIENT_ID": "c", "OIDC_GROUP": "g", "OIDC_GROUPS_CLAIM": "r",
		"PUBLIC_URL": "p", "ACCOUNTS": links, "LOCAL_USER": "l"} {
		t.Setenv("FCL_"+k, v)
	}
	var o struct{ AuthSettings }
	k, err := kong.New(&o)
	require.NoError(t, err)
	_, err = k.Parse(nil)
	require.NoError(t, err)
	assert.Equal(t, want, o.AuthSettings)
	_, err = k.Parse([]string{"--oidc-issuer", "flag"})
	require.NoError(t, err)
	assert.EqualValues(t, "flag", o.OIDCIssuer)

	data := t.TempDir()
	t.Setenv("FCL_DATA", data)
	t.Setenv("FCL_LIBRARY", data)
	var all Options
	_, err = all.Parse([]string{"account", "accept-empty", "ann"})
	require.NoError(t, err)
	assert.EqualValues(t, data, all.Account.Data)
	assert.EqualValues(t, data, all.Account.AcceptEmpty.Library)
}

// An empty group would let everybody in, where the operator meant to give one.
func TestEmptyGroupIsRefused(t *testing.T) {
	config := func(args ...string) (auth.Config, error) {
		var o struct{ AuthSettings }
		k, err := kong.New(&o)
		require.NoError(t, err)
		_, err = k.Parse(args)
		require.NoError(t, err)
		return o.Config("", "")
	}
	for _, blank := range []string{"", " ", "\t"} {
		_, err := config("--oidc-group=" + blank)
		assert.ErrorContains(t, err, "--oidc-group", "%q", blank)
	}
	c, err := config()
	assert.NoError(t, err)
	assert.Empty(t, c.Group)
	t.Setenv("FCL_OIDC_GROUP", "")
	_, err = config()
	assert.ErrorContains(t, err, "FCL_OIDC_GROUP")
	c, err = config("--oidc-group=g")
	assert.NoError(t, err)
	assert.Equal(t, "g", c.Group)
}

func TestAccountCommandsDoNotMigrate(t *testing.T) {
	data := t.TempDir()
	file := filepath.Join(data, databaseName)
	require.NoError(t, os.WriteFile(file, nil, 0o600)) // version 0
	_, err := run(t, "account", "list", "--data", data)
	assert.ErrorContains(t, err, "version")
}

// A blank folder is not the current one. Other blank settings are as if left out.
func TestBlankSettings(t *testing.T) {
	t.Setenv("OIDC_CLIENT_SECRET", "")
	data := t.TempDir()
	st, err := store.Open(filepath.Join(data, databaseName))
	require.NoError(t, err)
	require.NoError(t, st.Close())
	t.Chdir(data) // where a blank folder used to lead
	settings := func(args ...string) (auth.Config, error) {
		var o struct{ AuthSettings }
		k, err := kong.New(&o)
		require.NoError(t, err)
		if _, err = k.Parse(args); err != nil {
			return auth.Config{}, err
		}
		return o.Config("", "")
	}
	for _, blank := range []string{"", "  "} {
		for name, args := range map[string][]string{
			"data":    {"account", "list"},
			"library": {"account", "accept-empty", "ann", "--data", data},
		} {
			_, err := run(t, append(args, "--"+name+"="+blank)...)
			assert.ErrorContains(t, err, "--"+name)
			assert.ErrorContains(t, err, "blank")
			t.Run(name, func(t *testing.T) {
				t.Setenv("FCL_"+strings.ToUpper(name), blank)
				_, err := run(t, args...)
				assert.ErrorContains(t, err, "FCL_"+strings.ToUpper(name))
				assert.ErrorContains(t, err, "blank")
			})
		}
		for _, name := range []string{"oidc-issuer", "public-url", "accounts"} {
			_, err := settings("--" + name + "=" + blank)
			assert.ErrorContains(t, err, "blank", name)
		}
		got, err := settings("--oidc-client-id="+blank, "--oidc-groups-claim="+blank, "--local-user="+blank)
		require.NoError(t, err)
		assert.Equal(t, auth.Config{GroupsClaim: "groups"}, got)
		t.Run("others", func(t *testing.T) {
			for _, name := range []string{"DEBUG", "QUIET", "OUTPUT_FORMAT", "OIDC_CLIENT_ID", "OIDC_GROUPS_CLAIM", "LOCAL_USER"} {
				t.Setenv("FCL_"+name, blank)
			}
			_, err := run(t, "account", "list", "--data", data)
			assert.NoError(t, err)
			got, err := settings()
			require.NoError(t, err)
			assert.Equal(t, auth.Config{GroupsClaim: "groups"}, got)
		})
	}
	_, err = run(t, "account", "list", "--data", filepath.Join(data, databaseName))
	assert.ErrorContains(t, err, "folder")
	_, err = run(t, "account", "list", "--data", filepath.Join(data, "missing"))
	assert.Error(t, err)

	// Only what is used matters: a flag wins, and other commands' settings are theirs.
	t.Setenv("FCL_DATA", "")
	t.Setenv("FCL_LIBRARY", "")
	t.Setenv("FCL_PUBLIC_URL", "")
	_, err = run(t, "account", "list", "--data", data)
	assert.NoError(t, err)
	got, err := settings("--public-url=https://x.example")
	require.NoError(t, err)
	assert.Equal(t, "https://x.example", got.PublicURL)
	got, err = settings("--public-url=https://x.example", "--public-url=https://y.example")
	require.NoError(t, err)
	assert.Equal(t, "https://y.example", got.PublicURL, "the last one, as with other flags")
	_, err = settings()
	assert.ErrorContains(t, err, "FCL_PUBLIC_URL")
}

func TestRetryFailed(t *testing.T) {
	data := t.TempDir()
	_, err := run(t, "retry-failed", "--data", data)
	assert.ErrorContains(t, err, "no database")
	st, err := store.Open(filepath.Join(data, databaseName))
	require.NoError(t, err)
	require.NoError(t, st.Close())
	cache := filepath.Join(data, "cache", "ann")
	require.NoError(t, os.MkdirAll(cache, 0o700))
	for name, content := range map[string]string{
		"a.json": `{"Status":"failed","Reason":"x"}`, "b.json": `{"Status":"failed"}`, "c.json": `{"Status":"ready"}`, "c.mesh.gz": "x", "d.json": `{"Status":"empty"}`, "e.json": "{",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(cache, name), []byte(content), 0o600))
	}
	unlock, err := lock(filepath.Join(data, "lock"))
	require.NoError(t, err)
	_, err = run(t, "retry-failed", "--data", data)
	assert.ErrorContains(t, err, "another server is using this folder")
	unlock()

	out, err := run(t, "retry-failed", "--data", data)
	require.NoError(t, err)
	assert.Contains(t, out, "2 failures are forgotten")
	left, err := os.ReadDir(cache)
	require.NoError(t, err)
	var names []string
	for _, f := range left {
		names = append(names, f.Name())
	}
	assert.Equal(t, []string{"c.json", "c.mesh.gz", "d.json", "e.json"}, names)
}
