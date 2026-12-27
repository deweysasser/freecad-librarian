package library

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/fcstd"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

// lib is a library with one account, whose scans a test runs by hand, with its own clock.
type lib struct {
	*Library
	t   *testing.T
	ann store.Account
	dir string // of ann
	f   *follower
	now time.Time
	// The time of the last file written.
	written time.Time
	log     bytes.Buffer
	// Paths read since the last look at it.
	read []string
}

func newLib(t *testing.T) *lib {
	st, err := store.Open(filepath.Join(t.TempDir(), "x.db"))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, st.Close()) })
	l := &lib{t: t, now: time.Now(), written: time.Unix(1_700_000_000, 0)}
	l.Library = New(t.TempDir(), st, zerolog.New(&l.log))
	l.ann = l.account("ann")
	l.dir = filepath.Join(l.root, "ann")
	l.restart()
	return l
}

func (l *lib) account(name string) store.Account {
	a, err := l.st.CreateAccount(l.t.Context(), store.Account{Issuer: "i", Subject: name, Name: name, Dir: name})
	require.NoError(l.t, err)
	require.NoError(l.t, os.Mkdir(filepath.Join(l.root, name), 0o755))
	return a
}

// restart forgets everything but the store.
func (l *lib) restart() {
	old := l.Library
	l.Library = New(old.root, old.st, old.log)
	l.notes = make(chan string, 1000)
	l.reading = func(p string) { l.read = append(l.read, p) }
	l.f = newFollower(l.Library, l.ann)
	l.followers[l.ann.ID] = l.f
}

// write gives each file its own time, as the system's clock may stand still between two writes.
func (l *lib) write(name, content string) {
	l.t.Helper()
	p := filepath.Join(l.dir, name)
	require.NoError(l.t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(l.t, os.WriteFile(p, []byte(content), 0o644))
	l.written = l.written.Add(time.Second)
	require.NoError(l.t, os.Chtimes(p, l.written, l.written))
}

func (l *lib) remove(name string) {
	l.t.Helper()
	require.NoError(l.t, os.RemoveAll(filepath.Join(l.dir, name)))
}

func (l *lib) rename(from, to string) {
	l.t.Helper()
	require.NoError(l.t, os.Rename(filepath.Join(l.dir, from), filepath.Join(l.dir, to)))
}

// after scans once that much later.
func (l *lib) after(d time.Duration) time.Duration {
	l.now = l.now.Add(d)
	return l.f.scan(l.t.Context(), l.now)
}

// settle scans as often as it takes for files that are still.
func (l *lib) settle() {
	l.after(time.Second)
	l.after(5 * time.Second)
}

func (l *lib) entries() map[string]store.Entry {
	l.t.Helper()
	entries, err := l.st.Entries(l.t.Context(), l.ann.ID)
	require.NoError(l.t, err)
	out := map[string]store.Entry{}
	for _, e := range entries {
		out[e.Path] = e
	}
	return out
}

func (l *lib) paths() (paths []string) {
	entries, err := l.st.Entries(l.t.Context(), l.ann.ID)
	require.NoError(l.t, err)
	for _, e := range entries {
		paths = append(paths, e.Path)
	}
	return paths
}

func (l *lib) problem() string { return l.Problem(l.ann.ID) }

func sha(content string) string {
	h := sha256.Sum256([]byte(content))
	return hex.EncodeToString(h[:])
}

func (l *lib) found(words ...string) int {
	page, err := l.st.Search(l.t.Context(), store.Viewer{Account: l.ann.ID}, store.Query{Words: words})
	require.NoError(l.t, err)
	return page.Total
}

func TestKinds(t *testing.T) {
	l := newLib(t)
	want := map[string]string{
		"Jar v1.FCStd":       store.KindDesign,
		"a/b/Jar v2.fcstd":   store.KindDesign,
		"Jar v1.3mf":         store.KindExport,
		"Jar v1.STL":         store.KindExport,
		"Jar v1.step":        store.KindExport,
		"Jar v1.stp":         store.KindExport,
		"Jar v1.md":          store.KindNote,
		"Jar ~syncthing~.md": store.KindNote,
	}
	for _, ext := range []string{"FCStd", "stl", "md"} {
		want["Jar v1.sync-conflict-20260102-030405-ABCDEFG."+ext] = store.KindConflict
	}
	for name := range want {
		l.write(name, name)
	}
	for _, name := range []string{
		".hidden.FCStd", ".git/x.FCStd", ".stversions/Jar.FCStd", ".syncthing.Jar v1.FCStd.tmp",
		"~syncthing~Jar v1.FCStd", "Jar v1.FCBak", "Jar v1.20260102.fcbak", "photo.png", "photo.sync-conflict-1.png", "FCStd",
	} {
		l.write(name, "x")
	}
	require.NoError(t, os.WriteFile(filepath.Join(l.root, "secret.FCStd"), []byte("x"), 0o644))
	require.NoError(t, os.Symlink("../secret.FCStd", filepath.Join(l.dir, "out.FCStd")))
	require.NoError(t, os.Symlink("Jar v1.FCStd", filepath.Join(l.dir, "in.FCStd")))
	require.NoError(t, os.Symlink("a", filepath.Join(l.dir, "linked")))
	require.NoError(t, syscall.Mkfifo(filepath.Join(l.dir, "pipe.FCStd"), 0o644))

	l.settle()
	got := map[string]string{}
	for p, e := range l.entries() {
		got[p] = e.Kind
		assert.Equal(t, sha(p), e.SHA256)
		assert.Equal(t, int64(len(p)), e.Size)
	}
	assert.Equal(t, want, got)
	assert.Empty(t, l.problem())
}

func TestWaitsUntilStill(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	assert.Equal(t, 5*time.Second, l.after(0))
	assert.Equal(t, time.Second, l.after(4*time.Second))
	l.write("Jar v1.FCStd", "growing")
	assert.Equal(t, 5*time.Second, l.after(time.Second))
	assert.Empty(t, l.read)
	assert.Empty(t, l.paths())
	assert.Equal(t, 10*time.Minute, l.after(5*time.Second))
	assert.Equal(t, sha("growing"), l.entries()["Jar v1.FCStd"].SHA256)
}

func TestUnchangedIsNotReadAgain(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.write("Jar v1.stl", "1")
	l.write("Jar v1.md", "about lids")
	l.settle()
	assert.Len(t, l.read, 3)
	l.read = nil
	l.after(time.Hour)
	assert.Empty(t, l.read)
	l.write("Jar v1.stl", "22")
	l.settle()
	assert.Equal(t, []string{"Jar v1.stl"}, l.read)

	// Not after a restart either, nor does that wait. Only the note's text is needed again.
	l.read = nil
	l.restart()
	l.after(time.Second)
	assert.Equal(t, []string{"Jar v1.md"}, l.read)
	l.write("Hook v1.FCStd", "1")
	l.settle()
	assert.Equal(t, 1, l.found("lids"), "the text is still there")
}

func TestNoteText(t *testing.T) {
	l := newLib(t)
	l.write("Jar.FCStd", "1")
	l.write("Jar.md", strings.Repeat("x", maxText-6)+" early "+" late")
	l.settle()
	assert.Equal(t, 1, l.found("early"))
	assert.Equal(t, 0, l.found("late"))
}

func TestNoteTextOutlivesARestart(t *testing.T) {
	l := newLib(t)
	l.write("Jar.FCStd", "1")
	l.write("Jar.md", "about lids")
	l.write("Hook.FCStd", "1")
	l.write("Hook.md", "about coats")
	l.settle()
	for p, k := range l.f.known {
		assert.Empty(t, k.Text, "%s stays in memory", p)
	}
	l.write("Tray.FCStd", "1")
	l.settle()
	assert.Equal(t, 1, l.found("lids"), "though it is not in memory")

	// One can't be read, and the other keeps changing.
	jar := filepath.Join(l.dir, "Jar.md")
	require.NoError(t, os.Chmod(jar, 0))
	l.restart()
	l.write("New.FCStd", "1") // or there is nothing to replace
	for i := range 70 {
		l.write("Hook.md", strings.Repeat("x", i))
		l.after(time.Second)
	}
	assert.Contains(t, l.problem(), "1 of your files")
	assert.Equal(t, 1, l.found("lids"))
	assert.Equal(t, 1, l.found("coats"))

	require.NoError(t, os.Chmod(jar, 0o644))
	l.settle()
	assert.Empty(t, l.problem())
	assert.Equal(t, 1, l.found("lids"))
	assert.Equal(t, 0, l.found("coats"))
}

func TestChangedWhileRead(t *testing.T) {
	for name, change := range map[string]func(l *lib){
		"grows":     func(l *lib) { l.write("Jar v1.FCStd", "longer") },
		"shrinks":   func(l *lib) { l.write("Jar v1.FCStd", "") },
		"same size": func(l *lib) { l.write("Jar v1.FCStd", "9") },
	} {
		t.Run(name, func(t *testing.T) {
			l := newLib(t)
			l.write("Jar v1.FCStd", "1")
			l.write("Hook.FCStd", "1")
			l.after(0)
			l.reading = func(p string) {
				if p == "Jar v1.FCStd" {
					change(l)
				}
			}
			assert.Equal(t, 5*time.Second, l.after(5*time.Second))
			assert.Empty(t, l.paths(), "the other one waits for it")
			l.reading = nil
			l.after(time.Second)
			l.after(5 * time.Second)
			assert.Len(t, l.paths(), 2)
		})
	}
}

// The store decides who sees what from which files move together.
func TestIndexesOneChangeAtOnce(t *testing.T) {
	l := newLib(t)
	l.write("a/Jar v1.FCStd", "1")
	l.write("a/Jar v1.stl", "2")
	l.settle()
	l.rename("a/Jar v1.FCStd", "Jar v1.FCStd")
	l.after(time.Second)
	l.rename("a/Jar v1.stl", "Jar v1.stl")
	l.after(4 * time.Second)
	l.after(time.Second)
	assert.Equal(t, []string{"a/Jar v1.FCStd", "a/Jar v1.stl"}, l.paths(), "half of it is not indexed")
	l.after(4 * time.Second)
	assert.Equal(t, []string{"Jar v1.FCStd", "Jar v1.stl"}, l.paths())
}

func TestFileGoneForAMoment(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.write("Hook.FCStd", "1")
	l.settle()
	l.remove("Jar v1.FCStd")
	l.after(time.Second)
	l.write("Jar v1.FCStd", "2")
	l.after(time.Second)
	assert.Len(t, l.paths(), 2)
	l.after(5 * time.Second)
	assert.Equal(t, sha("2"), l.entries()["Jar v1.FCStd"].SHA256)
	l.remove("Jar v1.FCStd")
	l.settle()
	assert.Equal(t, []string{"Hook.FCStd"}, l.paths())
}

func TestPatienceEnds(t *testing.T) {
	l := newLib(t)
	l.write("Log.md", "0")
	l.write("Hook.FCStd", "1")
	l.settle()
	was := l.entries()["Log.md"]

	l.write("Jar v1.FCStd", "1")
	l.write("Growing.stl", "")
	l.remove("Hook.FCStd")
	indexed := map[string]int{}
	for i := range 130 {
		if i == 70 {
			l.write("Late.FCStd", "1")
		}
		l.write("Log.md", strings.Repeat("x", i+2))
		l.write("Growing.stl", strings.Repeat("x", i+2))
		l.after(time.Second)
		for _, p := range l.paths() {
			if _, ok := indexed[p]; !ok {
				indexed[p] = i
			}
		}
	}
	assert.Equal(t, 60, indexed["Jar v1.FCStd"])
	assert.Equal(t, 120, indexed["Late.FCStd"], "the next change waits as long")
	assert.Equal(t, []string{"Jar v1.FCStd", "Late.FCStd", "Log.md"}, l.paths(), "one that never was still is not there")
	got := l.entries()["Log.md"]
	assert.Equal(t, was.SHA256, got.SHA256, "the old one stays")
	l.after(5 * time.Second)
	assert.Equal(t, []string{"Growing.stl", "Jar v1.FCStd", "Late.FCStd", "Log.md"}, l.paths())
	assert.Equal(t, sha(strings.Repeat("x", 131)), l.entries()["Log.md"].SHA256)
}

// It is still at every look, and changes at every read.
func TestPatienceEndsWithFileThatChangesWhileRead(t *testing.T) {
	l := newLib(t)
	l.write("Log.md", "0")
	l.write("Hook.FCStd", "1")
	l.settle()
	l.reading = func(p string) {
		if p == "Log.md" {
			l.write(p, l.written.String())
		}
	}
	l.write("Log.md", "1")
	l.write("Jar v1.FCStd", "1")
	indexed := 0
	for i := range 90 {
		l.after(time.Second)
		if len(l.paths()) == 3 {
			indexed = i
			break
		}
	}
	assert.InDelta(t, 60, indexed, 6)
	assert.Equal(t, sha("0"), l.entries()["Log.md"].SHA256)
}

// What came before a folder went missing does not use up the patience for when it is back.
func TestPatienceStartsAgainAfterAProblem(t *testing.T) {
	l := newLib(t)
	l.write("Hook.FCStd", "1")
	l.settle()
	l.write("Jar v1.FCStd", "1")
	l.after(time.Second)
	require.NoError(t, os.Rename(l.dir, l.dir+".away"))
	l.after(time.Second)
	l.after(time.Hour)
	require.NoError(t, os.Rename(l.dir+".away", l.dir))
	l.write("Jar v2.FCStd", "1")
	l.after(time.Second)
	assert.Equal(t, []string{"Hook.FCStd"}, l.paths())
	l.after(5 * time.Second)
	assert.Len(t, l.paths(), 3)
}

func TestProblemEndsWhenTheFolderIsBack(t *testing.T) {
	l := newLib(t)
	l.write("Hook.FCStd", "1")
	l.settle()
	require.NoError(t, os.Rename(l.dir, l.dir+".away"))
	l.after(time.Second)
	require.Equal(t, problemMissing, l.problem())
	require.NoError(t, os.Mkdir(l.dir, 0o755))
	l.after(time.Second)
	assert.Equal(t, problemMissing, l.problem(), "an empty one is no better")
	l.remove("")
	require.NoError(t, os.Rename(l.dir+".away", l.dir))
	l.write("Jar v1.FCStd", "1")
	assert.Equal(t, 5*time.Second, l.after(time.Second))
	assert.Empty(t, l.problem(), "though the new file has to settle")
}

// A tool that keeps times can put another file of the same size in place.
func TestReplacedWithSameSizeAndTime(t *testing.T) {
	for _, restart := range []bool{false, true} {
		l := newLib(t)
		l.write("Jar v1.FCStd", "1")
		l.write("Tray.FCStd", "1")
		l.settle()
		if restart {
			l.restart()
			l.write("Hook.FCStd", "1") // so that the first look does not read yet
			l.after(time.Second)
		}
		at := func(name string) time.Time {
			info, err := os.Stat(filepath.Join(l.dir, name))
			require.NoError(t, err)
			return info.ModTime()
		}
		jar, tray := at("Jar v1.FCStd"), at("Tray.FCStd")
		l.write("new", "2")
		require.NoError(t, os.Chtimes(filepath.Join(l.dir, "new"), jar, jar))
		l.rename("new", "Jar v1.FCStd")
		time.Sleep(20 * time.Millisecond) // the clock of change times has coarse steps
		l.write("Tray.FCStd", "3")
		require.NoError(t, os.Chtimes(filepath.Join(l.dir, "Tray.FCStd"), tray, tray))
		l.settle()
		assert.Equal(t, sha("2"), l.entries()["Jar v1.FCStd"].SHA256, "restart: %t", restart)
		assert.Equal(t, sha("3"), l.entries()["Tray.FCStd"].SHA256, "restart: %t", restart)
	}
}

// Some file systems give a file another inode number now and then. It must not hold up the index.
func TestOnlyInodeOrChangeTimeDiffers(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.settle()
	l.read = nil
	time.Sleep(20 * time.Millisecond) // the clock of change times has coarse steps
	require.NoError(t, os.Chmod(filepath.Join(l.dir, "Jar v1.FCStd"), 0o600))
	l.after(time.Second)
	assert.Equal(t, []string{"Jar v1.FCStd"}, l.read, "read again at once")
	l.after(time.Second)
	assert.Len(t, l.read, 1, "and only once")
}

func TestFileFrom1970(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	require.NoError(t, os.Chtimes(filepath.Join(l.dir, "Jar v1.FCStd"), time.Unix(0, 0), time.Unix(0, 0)))
	l.settle()
	require.Len(t, l.paths(), 1)
	l.read = nil
	l.restart()
	assert.Equal(t, 10*time.Minute, l.after(time.Second))
	assert.Empty(t, l.read)
}

func TestMissingFolderKeepsTheIndex(t *testing.T) {
	away := func(l *lib) { require.NoError(l.t, os.Rename(l.dir, l.dir+".away")) }
	back := func(l *lib) { require.NoError(l.t, os.Rename(l.dir+".away", l.dir)) }
	for name, c := range map[string]struct {
		lose, restore func(l *lib)
		problem       string
	}{
		"removed": {away, back, problemMissing},
		"emptied": {
			func(l *lib) { away(l); require.NoError(l.t, os.Mkdir(l.dir, 0o755)) },
			func(l *lib) { l.remove(""); back(l) }, problemEmpty},
		"nothing to index left": {
			func(l *lib) { away(l); l.write(".stfolder/x", ""); l.write("readme.txt", "x") },
			func(l *lib) { l.remove(""); back(l) }, problemEmpty},
		"unreadable": {
			func(l *lib) { require.NoError(l.t, os.Chmod(l.dir, 0)) },
			func(l *lib) { require.NoError(l.t, os.Chmod(l.dir, 0o755)) }, problemMissing},
		"a symlink": {
			func(l *lib) { away(l); require.NoError(l.t, os.Symlink("ann.away", l.dir)) },
			func(l *lib) { l.remove(""); back(l) }, problemMissing},
		"library gone": {
			func(l *lib) { require.NoError(l.t, os.Rename(l.root, l.root+".away")) },
			func(l *lib) { require.NoError(l.t, os.Rename(l.root+".away", l.root)) }, problemMissing},
		"only a growing file": {
			func(l *lib) {
				away(l)
				for i := range 70 {
					l.write("New.FCStd", strings.Repeat("x", i))
					l.after(time.Second)
				}
			},
			func(l *lib) { l.remove(""); back(l) }, problemEmpty},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", name, restart), func(t *testing.T) {
				l := newLib(t)
				l.write("Jar v1.FCStd", "1")
				l.write("a/Secret name.stl", "1")
				l.settle()
				was := l.entries()
				require.Len(t, was, 2)
				if restart {
					l.restart()
				}
				c.lose(l)
				for range 70 {
					if name == "only a growing file" {
						l.write("New.FCStd", l.now.String())
					}
					l.after(time.Second)
				}
				assert.Equal(t, was, l.entries())
				assert.Equal(t, c.problem, l.problem())
				assert.Contains(t, l.log.String(), c.problem)
				assert.NotContains(t, l.log.String(), l.root)

				c.restore(l)
				l.settle()
				assert.Equal(t, was, l.entries())
				assert.Empty(t, l.problem())
			})
		}
	}
}

func TestAcceptEmpty(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.settle()
	l.AcceptEmpty(l.ann.ID) // too early to mean anything
	l.AcceptEmpty("nobody")

	l.remove("Jar v1.FCStd")
	l.settle()
	assert.Equal(t, problemEmpty, l.problem())
	assert.Len(t, l.paths(), 1)
	l.AcceptEmpty(l.ann.ID)
	assert.Len(t, l.f.woken, 1)
	l.after(time.Second)
	assert.Empty(t, l.paths())
	assert.Empty(t, l.problem())

	l.write("Jar v1.FCStd", "1")
	l.settle()
	l.remove("Jar v1.FCStd")
	l.settle()
	assert.Len(t, l.paths(), 1, "it counts once")

	// Files that come back before it is used end it, and so does a folder that goes away.
	l.AcceptEmpty(l.ann.ID)
	l.write("Jar v1.FCStd", "2")
	l.settle()
	l.remove("Jar v1.FCStd")
	l.settle()
	assert.Len(t, l.paths(), 1)
	l.AcceptEmpty(l.ann.ID)
	l.remove("")
	l.after(time.Second)
	require.NoError(t, os.Mkdir(l.dir, 0o755))
	l.after(time.Second)
	assert.Len(t, l.paths(), 1)
}

// The operator's command may run in another process, which has only the store.
func TestIndexEmptiedByAnotherProgram(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.settle()
	l.remove("Jar v1.FCStd")
	l.settle()
	require.Equal(t, problemEmpty, l.problem())
	_, err := l.st.Replace(t.Context(), l.ann.ID, nil)
	require.NoError(t, err)
	l.after(time.Minute)
	assert.Empty(t, l.problem())
}

func TestUnreadable(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.write("Jar v1.stl", "1")
	l.write("deep/er/Hook.FCStd", "1")
	l.settle()

	l.write("Jar v1.stl", "new")
	require.NoError(t, os.Chmod(filepath.Join(l.dir, "Jar v1.stl"), 0))
	l.write("Locked.FCStd", "1")
	require.NoError(t, os.Chmod(filepath.Join(l.dir, "Locked.FCStd"), 0))
	require.NoError(t, os.Chmod(filepath.Join(l.dir, "deep"), 0))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(l.dir, "deep"), 0o755) })
	l.write("Tray.FCStd", "1")
	l.settle()
	assert.Equal(t, []string{"Jar v1.FCStd", "Jar v1.stl", "Tray.FCStd", "deep/er/Hook.FCStd"}, l.paths())
	assert.Equal(t, sha("1"), l.entries()["Jar v1.stl"].SHA256)
	assert.Contains(t, l.problem(), "3 of your files or folders can't be read")
	assert.NotContains(t, l.log.String(), "Locked")

	require.NoError(t, os.Chmod(filepath.Join(l.dir, "deep"), 0o755))
	require.NoError(t, os.Chmod(filepath.Join(l.dir, "Jar v1.stl"), 0o644))
	l.remove("Locked.FCStd")
	l.settle()
	assert.Empty(t, l.problem())
	assert.Equal(t, sha("new"), l.entries()["Jar v1.stl"].SHA256)
}

func TestLargeFile(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.write("Huge.stl", "")
	require.NoError(t, os.Truncate(filepath.Join(l.dir, "Huge.stl"), 1<<43))
	l.settle()
	assert.Equal(t, []string{"Jar v1.FCStd"}, l.paths())
	assert.Contains(t, l.problem(), "1 of your files are larger than 200 MB")
}

// A version that is too large to read is still one that others don't see.
func TestLargeVersionHidesItsExports(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.settle()
	p, err := l.st.Search(t.Context(), store.Viewer{Account: l.ann.ID}, store.Query{})
	require.NoError(t, err)
	require.Len(t, p.Designs, 1)
	id := p.Designs[0].ID
	require.NoError(t, l.st.AddTag(t.Context(), l.ann.ID, id, store.Public))
	l.write("Jar v2.FCStd", "")
	require.NoError(t, os.Truncate(filepath.Join(l.dir, "Jar v2.FCStd"), fcstd.MaxFile+1))
	l.write("Jar v2-Lid.stl", "lid")
	l.settle()
	theirs, err := l.st.Design(t.Context(), store.Viewer{Account: l.account("bob").ID}, id)
	require.NoError(t, err)
	assert.Empty(t, append(theirs.Exports, theirs.LooseExports...))
	mine, err := l.st.Design(t.Context(), store.Viewer{Account: l.ann.ID}, id)
	require.NoError(t, err)
	require.Len(t, mine.LooseExports, 1, "its owner has it, though not with a version")
}

func TestTooManyFiles(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.settle()
	for i := range maxFiles {
		require.NoError(t, os.WriteFile(filepath.Join(l.dir, fmt.Sprintf("%d.stl", i)), nil, 0o644))
	}
	l.settle()
	assert.Len(t, l.paths(), 1)
	assert.Equal(t, problemMany, l.problem())
}

func TestScanned(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.after(time.Second)
	assert.Zero(t, l.Scanned()[l.ann.ID], "the file has not settled")
	l.after(5 * time.Second)
	done := l.now
	assert.Equal(t, done, l.Scanned()[l.ann.ID])
	require.NoError(t, os.Rename(l.dir, l.dir+"x"))
	l.after(time.Hour)
	assert.Equal(t, done, l.Scanned()[l.ann.ID], "the folder is missing")
}

func TestScanStopsWithItsContext(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.after(0)
	ctx, cancel := context.WithCancel(t.Context())
	l.reading = func(string) { cancel() }
	l.f.scan(ctx, l.now.Add(5*time.Second))
	assert.Empty(t, l.paths())
	assert.Empty(t, l.problem())
}

func TestOpen(t *testing.T) {
	l := newLib(t)
	l.write("a/Jar v1.FCStd", "1")
	require.NoError(t, os.WriteFile(filepath.Join(l.root, "secret"), []byte("x"), 0o644))
	require.NoError(t, os.Symlink("a", filepath.Join(l.dir, "linked")))
	f, err := l.Open(l.ann, "a/Jar v1.FCStd")
	require.NoError(t, err)
	b := make([]byte, 10)
	n, _ := f.Read(b)
	assert.Equal(t, "1", string(b[:n]))
	require.NoError(t, f.Close())
	for _, p := range []string{"../secret", "linked/Jar v1.FCStd", "a", "none", "", filepath.Join(l.root, "secret")} {
		_, err := l.Open(l.ann, p)
		assert.Error(t, err, p)
	}
	for _, dir := range []string{"..", ".", "ann/", "./ann", "ann/a", "ann/../ann", "ann/linked", "/", "", "ann/../../x", "secret"} {
		_, err := l.Folder(store.Account{Dir: dir})
		assert.Error(t, err, dir)
	}
	_, err = l.Open(l.ann, "none")
	assert.True(t, errors.Is(err, os.ErrNotExist))
}

// freecad is a design that links to others.
func freecad(t *testing.T, links ...string) string {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create("Document.xml")
	require.NoError(t, err)
	_, _ = io.WriteString(w, "<Document>")
	for _, l := range links {
		_, _ = io.WriteString(w, `<XLink file="`+l+`"/>`)
	}
	_, _ = io.WriteString(w, "</Document>")
	require.NoError(t, z.Close())
	return b.String()
}

func TestLinksAreIndexed(t *testing.T) {
	l := newLib(t)
	l.write("a/Rack v1.FCStd", freecad(t, "../parts/Foot.FCStd", "Rack v1.FCStd", "/x/Abs.FCStd"))
	l.write("a/Rack v2.sync-conflict-20260101-120000-ABCDEFG.FCStd", freecad(t, "Pin.FCStd"))
	l.write("a/Broken.FCStd", "no zip file")
	l.write("a/Rack v1.stl", freecad(t, "Pin.FCStd"))
	l.settle()
	links := func() map[string][]string {
		m := map[string][]string{}
		for p, e := range l.entries() {
			m[path.Base(p)] = e.Links
		}
		return m
	}
	want := map[string][]string{
		"Rack v1.FCStd": {"/x/Abs.FCStd", "parts/Foot.FCStd"},
		"Rack v2.sync-conflict-20260101-120000-ABCDEFG.FCStd": {"a/Pin.FCStd"},
		"Broken.FCStd": {fcstd.Unread},
		"Rack v1.stl":  nil,
	}
	assert.Equal(t, want, links())
	l.restart()
	l.read = nil
	l.settle()
	assert.Empty(t, l.read, "the index has them")
	assert.Equal(t, want, links())

	l.write("a/Rack v1.FCStd", freecad(t))
	l.settle()
	want["Rack v1.FCStd"] = nil
	assert.Equal(t, want, links())

	// An index from before there were links gets them.
	entries, err := l.st.Entries(t.Context(), l.ann.ID)
	require.NoError(t, err)
	for i := range entries {
		if entries[i].SHA256 = "x" + entries[i].SHA256; strings.HasSuffix(entries[i].Path, ".FCStd") {
			entries[i].Links = []string{fcstd.Unknown}
		}
	}
	_, err = l.st.Replace(t.Context(), l.ann.ID, entries)
	require.NoError(t, err)
	l.restart()
	l.after(time.Second)
	assert.Equal(t, want, links())
}

func TestKindOfAProblem(t *testing.T) {
	l := newLib(t)
	l.write("Jar.FCStd", "1")
	l.settle()
	assert.Empty(t, l.Kind(l.ann.ID))
	l.write("Big.FCStd", "")
	require.NoError(t, os.Truncate(filepath.Join(l.dir, "Big.FCStd"), fcstd.MaxFile+1))
	l.settle()
	assert.Equal(t, "large", l.Kind(l.ann.ID))
	l.write("closed/x.FCStd", "1")
	require.NoError(t, os.Chmod(filepath.Join(l.dir, "closed"), 0))
	defer func() { _ = os.Chmod(filepath.Join(l.dir, "closed"), 0o755) }()
	l.settle()
	assert.Equal(t, "unread", l.Kind(l.ann.ID))
	require.NoError(t, os.Rename(l.dir, l.dir+".away"))
	l.settle()
	assert.Equal(t, "missing", l.Kind(l.ann.ID), "a file that is too large does not hide it")
	require.NoError(t, os.Rename(l.dir+".away", l.dir))
}

// A version that was read before, and then grows too large or can't be read, holds its design back the same way.
func TestKnownVersionThatCanNoLongerBeRead(t *testing.T) {
	for name, change := range map[string]func(l *lib, p string){
		"large":      func(l *lib, p string) { require.NoError(t, os.Truncate(p, fcstd.MaxFile+1)) },
		"unreadable": func(l *lib, p string) { l.write("Jar v2.FCStd", "2 changed"); require.NoError(t, os.Chmod(p, 0)) },
	} {
		t.Run(name, func(t *testing.T) {
			l := newLib(t)
			l.write("Jar v1.FCStd", "1")
			l.write("Jar v2.FCStd", "2")
			l.settle()
			p, err := l.st.Search(t.Context(), store.Viewer{Account: l.ann.ID}, store.Query{})
			require.NoError(t, err)
			require.Len(t, p.Designs, 1)
			id := p.Designs[0].ID
			require.NoError(t, l.st.AddTag(t.Context(), l.ann.ID, id, store.Public))
			change(l, filepath.Join(l.dir, "Jar v2.FCStd"))
			defer func() { _ = os.Chmod(filepath.Join(l.dir, "Jar v2.FCStd"), 0o644) }()
			l.write("Jar v2-Lid.stl", "lid")
			l.settle()
			assert.NotContains(t, l.problem(), "index")
			theirs, err := l.st.Design(t.Context(), store.Viewer{Account: l.account("bob").ID}, id)
			require.NoError(t, err)
			assert.Empty(t, append(theirs.Exports, theirs.LooseExports...))
			mine, err := l.st.Design(t.Context(), store.Viewer{Account: l.ann.ID}, id)
			require.NoError(t, err)
			assert.Len(t, append(mine.Exports, mine.LooseExports...), 1)
		})
	}
}

// What is new while a version never becomes still waits for it, so that it can't be shared before the version is known.
// That is so in other folders too: a copy there must be known when one of them is shared.
func TestExportsWaitForTheirVersion(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.write("Jar v1-Lid.stl", "lid")
	l.write("Other/Pot.stl", "pot")
	l.settle()
	l.write("Jar v2.FCStd", "")
	l.write("Jar v1-Lid.stl", "lid, changed")
	l.write("Jar v2-Lid.stl", "new lid")
	l.write("Other/Pot.stl", "pot, changed")
	for i := range 70 {
		l.write("Jar v2.FCStd", strings.Repeat("x", i))
		l.after(time.Second)
	}
	e := l.entries()
	assert.NotContains(t, e, "Jar v2.FCStd")
	assert.NotContains(t, e, "Jar v2-Lid.stl")
	assert.Equal(t, sha("lid"), e["Jar v1-Lid.stl"].SHA256, "as it was")
	assert.Equal(t, sha("pot"), e["Other/Pot.stl"].SHA256, "another folder waits too")
	l.settle()
	e = l.entries()
	assert.Contains(t, e, "Jar v2.FCStd")
	assert.Contains(t, e, "Jar v2-Lid.stl")
	assert.Equal(t, sha("lid, changed"), e["Jar v1-Lid.stl"].SHA256)
}

// A version that turns out to change while it is read holds back what is read after it.
func TestVersionThatChangesWhileRead(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.settle()
	// An export that never becomes still makes the index go on without it, once a minute.
	for i := range 130 {
		l.write("Other/Spin.stl", strings.Repeat("x", i))
		if i == 70 {
			l.write("Jar v1.FCStd", "2")
			l.write("Jar v1-Lid.stl", "lid")
			l.read = nil
			l.reading = func(p string) {
				l.read = append(l.read, p)
				if p == "Jar v1.FCStd" {
					l.write("Jar v1.FCStd", "3, while it is read")
				}
			}
		}
		l.after(time.Second)
	}
	require.Contains(t, l.read, "Jar v1.FCStd")
	assert.NotContains(t, l.entries(), "Jar v1-Lid.stl")
}

// A version that can't be read, as it has never been, holds back what is new of its design.
func TestNewVersionThatCantBeRead(t *testing.T) {
	for name, change := range map[string]func(l *lib){
		"unreadable": func(l *lib) {
			l.write("Jar v2.FCStd", "2")
			require.NoError(t, os.Chmod(filepath.Join(l.dir, "Jar v2.FCStd"), 0))
		},
		"a large copy of a version": func(l *lib) {
			p := "Jar v1.sync-conflict-20260101-120000-ABCDEFG.FCStd"
			l.write(p, "")
			require.NoError(t, os.Truncate(filepath.Join(l.dir, p), fcstd.MaxFile+1))
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLib(t)
			l.write("Jar v1.FCStd", "1")
			l.settle()
			p, err := l.st.Search(t.Context(), store.Viewer{Account: l.ann.ID}, store.Query{})
			require.NoError(t, err)
			require.Len(t, p.Designs, 1)
			id := p.Designs[0].ID
			require.NoError(t, l.st.AddTag(t.Context(), l.ann.ID, id, store.Public))
			change(l)
			defer func() { _ = os.Chmod(filepath.Join(l.dir, "Jar v2.FCStd"), 0o644) }()
			l.write("Jar v2-Lid.stl", "lid")
			l.write("Jar v1-Rim.stl", "rim")
			l.settle()
			theirs, err := l.st.Design(t.Context(), store.Viewer{Account: l.account("bob").ID}, id)
			require.NoError(t, err)
			assert.Empty(t, append(theirs.Exports, theirs.LooseExports...))
		})
	}
}

// A folder whose only files can't be read keeps its index, and says why.
func TestNothingThereCanBeRead(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.settle()
	require.NoError(t, os.Truncate(filepath.Join(l.dir, "Jar v1.FCStd"), fcstd.MaxFile+1))
	l.settle()
	l.after(2 * time.Minute)
	assert.Equal(t, []string{"Jar v1.FCStd"}, l.paths())
	assert.Equal(t, problemUnseen, l.problem())
}

// A design whose one version grows too large keeps it, and stays public, long after the scan has forgotten what it
// was.
func TestOnlyVersionGrowsTooLarge(t *testing.T) {
	l := newLib(t)
	l.write("Jar v1.FCStd", "1")
	l.write("Jar v1-Lid.stl", "lid")
	l.settle()
	p, err := l.st.Search(t.Context(), store.Viewer{Account: l.ann.ID}, store.Query{})
	require.NoError(t, err)
	require.Len(t, p.Designs, 1)
	id := p.Designs[0].ID
	require.NoError(t, l.st.AddTag(t.Context(), l.ann.ID, id, store.Public))
	require.NoError(t, os.Truncate(filepath.Join(l.dir, "Jar v1.FCStd"), fcstd.MaxFile+1))
	l.settle()
	for range 5 {
		l.after(time.Minute)
	}
	bob := l.account("bob")
	theirs, err := l.st.Design(t.Context(), store.Viewer{Account: bob.ID}, id)
	require.NoError(t, err)
	require.Len(t, theirs.Versions, 1)
	assert.Equal(t, "Jar v1.FCStd", theirs.Versions[0].Path)
}
