// Package utils holds the scripts the build uses. This tests check-private.sh, which keeps private information out
// of a push.
package utils

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// repo is a repository to push from, with its own private patterns and library of designs.
type repo struct {
	t   *testing.T
	dir string
	env []string
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	base := t.TempDir()
	r := &repo{t: t, dir: filepath.Join(base, "repo")}
	library := filepath.Join(base, "library")
	require.NoError(t, os.MkdirAll(filepath.Join(library, "kitchen"), 0o755))
	for _, name := range []string{"Gadget v1.FCStd", "Gadget v2.FCStd", "Paddle.FCStd", "Box.FCStd"} {
		require.NoError(t, os.WriteFile(filepath.Join(library, "kitchen", name), nil, 0o644))
	}
	linked := filepath.Join(base, "linked") // as a library that is a link to the folder
	require.NoError(t, os.Symlink(library, linked))
	patterns := filepath.Join(base, "patterns")
	require.NoError(t, os.WriteFile(patterns, []byte("# hosts\nsecrethost\ncaféhost\n@example\\.org\n"), 0o644))
	r.env = append(os.Environ(),
		"HOME="+base, "GIT_CONFIG_NOSYSTEM=1",
		"PRIVATE_PATTERNS="+patterns, "PRIVATE_LIBRARY="+linked,
		"GIT_AUTHOR_NAME=Ann", "GIT_AUTHOR_EMAIL=ann@example.com",
		"GIT_COMMITTER_NAME=Ann", "GIT_COMMITTER_EMAIL=ann@example.com")
	r.git("init", "-q", "-b", "main", r.dir)
	r.commit("start", map[string]string{"README.md": "hello\n"})
	return r
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	if args[0] != "init" {
		cmd.Dir = r.dir
	}
	cmd.Env = r.env
	out, err := cmd.CombinedOutput()
	require.NoError(r.t, err, string(out))
	return strings.TrimSpace(string(out))
}

// commit adds files and commits them, and returns the commit.
func (r *repo) commit(message string, files map[string]string) string {
	r.t.Helper()
	for name, content := range files {
		p := filepath.Join(r.dir, name)
		require.NoError(r.t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(r.t, os.WriteFile(p, []byte(content), 0o644))
		r.git("add", name)
	}
	r.git("commit", "-q", "--allow-empty", "-m", message)
	return r.git("rev-parse", "HEAD")
}

// check runs the script, with the lines a hook reads if there are any, and returns whether it let the push go and
// what it said.
func (r *repo) check(stdin string, args ...string) (bool, string) {
	r.t.Helper()
	script, err := filepath.Abs("check-private.sh")
	require.NoError(r.t, err)
	cmd := exec.Command(script, args...)
	cmd.Dir, cmd.Env, cmd.Stdin = r.dir, r.env, strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if _, failed := err.(*exec.ExitError); !failed {
		require.NoError(r.t, err)
	}
	return err == nil, string(out)
}

func TestCheckPrivate(t *testing.T) {
	refused := func(t *testing.T, r *repo, want string, args ...string) {
		t.Helper()
		ok, out := r.check("", args...)
		assert.False(t, ok, out)
		assert.Contains(t, out, want)
	}

	t.Run("clean", func(t *testing.T) {
		r := newRepo(t)
		c := r.commit("add a box", map[string]string{"box.txt": "a Gadgets shelf, a Supergadget and a paddle\n", ".check-private-allow": "paddle\n"})
		ok, out := r.check("", c)
		assert.True(t, ok, out)
	})
	for name, files := range map[string]map[string]string{
		"an added line":                  {"a.txt": "ssh secrethost\n"},
		"a line that starts with ++":     {"a.txt": "++secrethost\n"},
		"a file name":                    {"secrethost.txt": "x\n"},
		"a file name that isn't ASCII":   {"a/caféhost.txt": "x\n"},
		"a design name":                  {"a.txt": "the gadget lid\n"},
		"a design name and its version":  {"a.txt": "Gadgetv3 lid\n"},
		"a design name after an allowed": {"a.txt": "Paddle-Gadget\n"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			require.NoError(t, os.WriteFile(filepath.Join(r.dir, ".check-private-allow"), []byte("paddle\n"), 0o644))
			c := r.commit("add it", files)
			refused(t, r, "add it:", c)
			ok, out := r.check("", c, "^"+c+"~")
			assert.False(t, ok, "with what is left out given too: %s", out)
		})
	}
	t.Run("the message and the author", func(t *testing.T) {
		r := newRepo(t)
		refused(t, r, "secrethost", r.commit("deployed on secrethost", nil))
		r.env = append(r.env, "GIT_AUTHOR_EMAIL=ann@example.org")
		refused(t, r, "@example.org", r.commit("fine", nil))
	})
	t.Run("a file that isn't text", func(t *testing.T) {
		r := newRepo(t)
		refused(t, r, "can't be checked: model.bin", r.commit("add it", map[string]string{"model.bin": "PK\x00\x01secrethost"}))
	})
	t.Run("a tag's message", func(t *testing.T) {
		r := newRepo(t)
		r.git("tag", "-a", "v1", "-m", "as run on secrethost")
		refused(t, r, "tag ", "v1")
		blob := r.git("hash-object", "-w", "README.md")
		r.git("tag", "-a", "file", "-m", "fine", blob)
		refused(t, r, "not a commit", "file")
		r.git("tag", "light", blob)
		refused(t, r, "not a commit", "light")
	})
	t.Run("as a hook", func(t *testing.T) {
		r := newRepo(t)
		old := r.commit("on secrethost", nil)
		r.git("update-ref", "refs/remotes/origin/main", old) // what the remote has is published already
		c := r.commit("fine", nil)
		ok, out := r.check("refs/heads/main "+c+" refs/heads/main "+old+"\n", "--hook", "origin", "url")
		assert.True(t, ok, out)
		ok, out = r.check("refs/heads/main "+c+" refs/heads/main 0000000000000000000000000000000000000000\n", "--hook", "elsewhere", "url")
		assert.False(t, ok, "another remote is checked in full")
		assert.Contains(t, out, "on secrethost")
		ok, out = r.check("refs/heads/main "+c+" refs/heads/secrethost "+old+"\n", "--hook", "origin", "url")
		assert.False(t, ok, "the name a branch gets")
		assert.Contains(t, out, "the name refs/heads/secrethost")
	})
	t.Run("a check that can't run refuses", func(t *testing.T) {
		r := newRepo(t)
		c := r.commit("fine", nil)
		bad := filepath.Join(t.TempDir(), "patterns")
		require.NoError(t, os.WriteFile(bad, []byte("fine\n([unclosed\n"), 0o644))
		for name, env := range map[string]string{
			"a pattern grep can't read": "PRIVATE_PATTERNS=" + bad,
			"no patterns file":          "PRIVATE_PATTERNS=" + filepath.Join(t.TempDir(), "none"),
			"an empty library":          "PRIVATE_LIBRARY=" + t.TempDir(),
		} {
			r.env = append(r.env[:len(r.env):len(r.env)], env)
			ok, out := r.check("", c)
			assert.False(t, ok, "%s: %s", name, out)
			r.env = r.env[:len(r.env)-1]
		}
		ok, out := r.check("", "no-such-revision")
		assert.False(t, ok, out)
	})
}
