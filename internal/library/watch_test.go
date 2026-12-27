package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/store"
)

// start runs the library with short waits, and stops it with the test. Only events and the
// waits given can make it notice something: the rest is an hour.
func start(t *testing.T, l *lib, p pace) {
	or := func(d *time.Duration, usual time.Duration) {
		if *d == 0 {
			*d = usual
		}
	}
	or(&p.settle, 200*time.Millisecond)
	or(&p.debounce, 20*time.Millisecond)
	or(&p.accounts, 50*time.Millisecond)
	or(&p.patience, time.Hour)
	or(&p.retry, time.Hour)
	or(&p.rescan, time.Hour)
	old := l.Library
	l.Library = New(old.root, old.st, zerolog.Nop())
	l.deaf, l.replacing, l.pace = old.deaf, old.replacing, p
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- l.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			assert.NoError(t, err)
		case <-time.After(10 * time.Second):
			t.Error("Run does not end")
		}
	})
}

func (l *lib) eventually(what string, f func() bool) {
	l.t.Helper()
	require.Eventually(l.t, f, 10*time.Second, 10*time.Millisecond, what)
}

func (l *lib) indexed(p, content string) {
	l.t.Helper()
	l.eventually(p, func() bool { return l.entries()[p].SHA256 == sha(content) })
}

func TestWatch(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	start(t, l, pace{})
	l.indexed("Jar v1.FCStd", "1")
	assert.Equal(t, l.ann.ID, <-l.Changed())

	l.write("Jar v2.FCStd", "2")
	l.indexed("Jar v2.FCStd", "2")
	assert.Equal(t, l.ann.ID, <-l.Changed())
	l.write("Jar v2.FCStd", "saved")
	l.indexed("Jar v2.FCStd", "saved")

	l.write("new/folder/Hook.FCStd", "3")
	l.indexed("new/folder/Hook.FCStd", "3")
	l.write("new/folder/Hook v2.FCStd", "4")
	l.indexed("new/folder/Hook v2.FCStd", "4")

	l.remove("Jar v1.FCStd")
	l.eventually("removal", func() bool { return len(l.paths()) == 3 })
}

func TestWatchMovedFolder(t *testing.T) {
	l := newLib(t)
	l.write("a/b/Jar v1.FCStd", "1")
	start(t, l, pace{})
	l.indexed("a/b/Jar v1.FCStd", "1")
	l.rename("a", "moved")
	l.indexed("moved/b/Jar v1.FCStd", "1")
	l.write("moved/b/Jar v1.FCStd", "2")
	l.indexed("moved/b/Jar v1.FCStd", "2")
	l.write("a/b/Jar v1.FCStd", "3")
	l.indexed("a/b/Jar v1.FCStd", "3")
	l.write("moved/b/Jar v1.FCStd", "4")
	l.indexed("moved/b/Jar v1.FCStd", "4")
}

// An empty folder that moves changes no file, so nothing but its watch makes the library look.
func TestWatchMovedEmptyFolder(t *testing.T) {
	l := newLib(t)
	l.write("Hook.FCStd", "1")
	require.NoError(t, os.MkdirAll(filepath.Join(l.dir, "a/b"), 0o755))
	start(t, l, pace{})
	l.indexed("Hook.FCStd", "1")
	l.rename("a", "moved")
	time.Sleep(300 * time.Millisecond)
	l.write("moved/b/Hook.FCStd", "1")
	l.indexed("moved/b/Hook.FCStd", "1")
	require.NoError(t, os.MkdirAll(filepath.Join(l.dir, "a/b"), 0o755))
	time.Sleep(300 * time.Millisecond)
	l.write("moved/b/Jar v1.FCStd", "1")
	l.indexed("moved/b/Jar v1.FCStd", "1")
	l.write("a/b/Jar v1.FCStd", "2")
	l.indexed("a/b/Jar v1.FCStd", "2")
}

func TestGrowingFileIsNotIndexed(t *testing.T) {
	l := newLib(t)
	start(t, l, pace{settle: time.Second})
	for i := range 30 {
		l.write("Jar v1.FCStd", fmt.Sprint(i))
		time.Sleep(50 * time.Millisecond)
		require.Empty(t, l.paths())
	}
	l.indexed("Jar v1.FCStd", "29")
}

func TestRescanWithoutEvents(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.deaf = true
	start(t, l, pace{rescan: 300 * time.Millisecond})
	l.indexed("Jar v1.FCStd", "1")
	l.write("a/Jar v2.FCStd", "2")
	l.indexed("a/Jar v2.FCStd", "2")
}

func TestBurst(t *testing.T) {
	l := newLib(t)
	l.write("Hook.FCStd", "1")
	var replaced atomic.Int32
	l.replacing = func() { replaced.Add(1) }
	start(t, l, pace{settle: 500 * time.Millisecond})
	l.indexed("Hook.FCStd", "1")
	before := replaced.Load()
	for i := range 500 {
		l.write(fmt.Sprintf("%d/Jar v%d.FCStd", i%10, i), "1")
	}
	l.eventually("all", func() bool { return len(l.paths()) == 501 })
	time.Sleep(time.Second) // for any that change nothing
	got := replaced.Load() - before
	assert.Positive(t, got)
	assert.LessOrEqual(t, got, int32(3))
}

func TestAccounts(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	require.NoError(t, os.Chmod(l.dir, 0))
	start(t, l, pace{retry: 100 * time.Millisecond})
	l.eventually("problem", func() bool { return l.problem() == problemMissing })
	assert.Equal(t, l.ann.ID, <-l.Changed(), "a problem is a change")

	// Another account appears, and ann's trouble is not its own. Being disabled does not matter.
	bob, err := l.st.CreateAccount(t.Context(), store.Account{Issuer: "i", Subject: "bob", Name: "bob", Dir: "bob", Disabled: true})
	require.NoError(t, err)
	l.write("../bob/Hook.FCStd", "1")
	l.eventually("bob's file", func() bool {
		e, err := l.st.Entries(t.Context(), bob.ID)
		return err == nil && len(e) == 1
	})
	assert.Empty(t, l.Problem(bob.ID))
	assert.Empty(t, l.Problem("nobody"))

	require.NoError(t, os.Chmod(l.dir, 0o755))
	l.indexed("Jar v1.FCStd", "1")
	l.eventually("no problem", func() bool { return l.problem() == "" })
}

// Nobody has to read Changed for the index to follow.
func TestSlowReader(t *testing.T) {
	l := newLib(t)
	start(t, l, pace{})
	for i := range 3 {
		l.write("Jar v1.FCStd", fmt.Sprint(i))
		l.indexed("Jar v1.FCStd", fmt.Sprint(i))
	}
	time.Sleep(50 * time.Millisecond) // the index is there just before the note
	assert.Equal(t, l.ann.ID, <-l.Changed())
	select {
	case <-l.Changed():
		t.Error("the same news twice")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestAcceptEmptyWhileRunning(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	start(t, l, pace{})
	l.indexed("Jar v1.FCStd", "1")
	l.remove("Jar v1.FCStd")
	l.eventually("problem", func() bool { return l.problem() == problemEmpty })
	l.AcceptEmpty(l.ann.ID)
	l.eventually("empty", func() bool { return len(l.paths()) == 0 && l.problem() == "" })
}

func TestCannotWatchIsSaidOnce(t *testing.T) {
	l := newLib(t)
	l.cannotWatch(&os.PathError{Op: "add", Path: "Secret name", Err: errors.New("no space")})
	l.cannotWatch(errors.New("again"))
	assert.Contains(t, l.log.String(), "no space")
	assert.NotContains(t, l.log.String(), "Secret")
	assert.NotContains(t, l.log.String(), "again")
}

// A symlink that takes a folder's place must not let the library look outside.
func TestFolderSwappedForSymlink(t *testing.T) {
	l := newLib(t)
	l.write("../bob/Secret.FCStd", "1")
	l.write("a/Jar.FCStd", "1")
	start(t, l, pace{})
	l.indexed("a/Jar.FCStd", "1")
	l.write("Hook.FCStd", "1")
	l.remove("a")
	require.NoError(t, os.Symlink("../bob", filepath.Join(l.dir, "a")))
	l.eventually("only the hook", func() bool { p := l.paths(); return len(p) == 1 && p[0] == "Hook.FCStd" })
}

// The operator's commands change only the database.
func TestDisablingIsNoticed(t *testing.T) {
	l := newLib(t)
	l.pace = usual
	l.pace.accounts = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- l.Run(ctx) }()
	defer func() { cancel(); assert.NoError(t, <-done) }()
	for _, disabled := range []bool{true, false} {
		for quiet := false; !quiet; { // what the start had to say
			select {
			case <-l.Changed():
			case <-time.After(300 * time.Millisecond):
				quiet = true
			}
		}
		require.NoError(t, l.st.SetDisabled(t.Context(), l.ann.ID, disabled))
		select {
		case id := <-l.Changed():
			assert.Equal(t, l.ann.ID, id)
		case <-time.After(10 * time.Second):
			t.Fatal("nobody was told")
		}
	}
}
