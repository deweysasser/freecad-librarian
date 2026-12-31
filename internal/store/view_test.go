package store

import (
	"context"
	"fmt"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	ctx  = context.Background()
	day  = 24 * time.Hour
	noon = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
)

// lib is a store with two accounts and a clock that a test can move.
type lib struct {
	*Store
	t        testing.TB
	now      time.Time
	ann, bob string
}

func newLib(t testing.TB) *lib {
	s, err := Open(path.Join(t.TempDir(), "odd #1 & 50%?.db"))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, s.Close()) })
	l := &lib{Store: s, t: t, now: noon}
	s.Now = func() time.Time { return l.now }
	l.ann, l.bob = l.account("Ann"), l.account("Bob")
	return l
}

func (l *lib) account(name string) string {
	a, err := l.CreateAccount(ctx, Account{Issuer: "https://id.example", Subject: "sub-" + name, Name: name, Dir: strings.ToLower(name)})
	require.NoError(l.t, err)
	return a.ID
}

// entry is a file whose content is its path. Each has its own time, in order of its version
// unless a test says otherwise.
func entry(p string) Entry {
	kind := KindExport
	switch strings.ToLower(path.Ext(p)) {
	case ".fcstd":
		kind = KindDesign
	case ".md":
		kind = KindNote
	}
	if Conflict(p) {
		kind = KindConflict
	}
	return Entry{Path: p, Size: 10, ModTime: noon, SHA256: "sha of " + p, Kind: kind}
}

func entries(paths ...string) []Entry {
	var out []Entry
	for i, p := range paths {
		e := entry(p)
		e.ModTime = noon.Add(time.Duration(i) * time.Second)
		out = append(out, e)
	}
	return out
}

func (l *lib) replace(account string, es ...Entry) bool {
	l.t.Helper()
	changed, err := l.Replace(ctx, account, es)
	require.NoError(l.t, err)
	return changed
}

// find is the ID of the one design with this name that v sees in a search of a folder, with those inside it.
func (l *lib) find(account, folder, name string) string {
	l.t.Helper()
	p, err := l.Search(ctx, Viewer{Account: account}, Query{Folder: folder})
	require.NoError(l.t, err)
	id := ""
	for _, c := range p.Designs {
		if c.Name == name {
			require.Empty(l.t, id, "two designs called %q", name)
			id = c.ID
		}
	}
	require.NotEmpty(l.t, id, "design %q in %q", name, folder)
	return id
}

func (l *lib) design(account, id string) Design {
	l.t.Helper()
	d, err := l.Design(ctx, Viewer{Account: account}, id)
	require.NoError(l.t, err)
	return d
}

func (l *lib) tag(account, id string, tags ...string) {
	l.t.Helper()
	for _, tag := range tags {
		require.NoError(l.t, l.AddTag(ctx, account, id, tag))
	}
}

// found is the names of the designs a search returns, and checks the count beside them.
func (l *lib) found(account string, q Query) []string {
	l.t.Helper()
	p, err := l.Search(ctx, Viewer{Account: account}, q)
	require.NoError(l.t, err)
	require.Equal(l.t, len(p.Designs), p.Total)
	out := []string{}
	for _, c := range p.Designs {
		out = append(out, c.Name)
	}
	return out
}

func paths(files []File) []string {
	out := []string{}
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}

func annsFiles() []Entry {
	es := entries(
		"box/Jar v1.FCStd", "box/Jar v2.FCStd", "box/Jar v2-Lid.stl", "box/Jar v9-Gone.stl", "box/Jar v2.md",
		"box/Jar v1.sync-conflict-20260101-120000-ABCDEFG.FCStd",
		"secret/Jar v2-Hidden.stl", "secret/Jar v2.md", "secret/Jar v8-Lost.stl")
	for i := range es {
		if es[i].Kind == KindNote {
			es[i].Text = "words in " + path.Dir(es[i].Path) + "note"
		}
	}
	return es
}

func allFiles(d Design) []File {
	var out []File
	for _, fs := range [][]File{d.Versions, d.Exports, d.LooseExports, d.Notes, d.Conflicts} {
		out = append(out, fs...)
	}
	return out
}

// seesNothing checks every read there is.
func (l *lib) seesNothing(viewer, design string, files []File) {
	l.t.Helper()
	v := Viewer{Account: viewer}
	_, err := l.Design(ctx, v, design)
	assert.Equal(l.t, ErrNotFound, err)
	for _, f := range files {
		_, err := l.File(ctx, v, f.ID)
		assert.Equal(l.t, ErrNotFound, err, f.Path)
	}
	for _, scope := range []string{"", ScopeMine, ScopeShared} {
		assert.Empty(l.t, l.found(viewer, Query{Scope: scope}))
		assert.Empty(l.t, l.found(viewer, Query{Scope: scope, Words: []string{"jar"}}))
		assert.Empty(l.t, l.found(viewer, Query{Scope: scope, Tags: []string{"kitchen"}}))
		assert.Empty(l.t, l.found(viewer, Query{Scope: scope, Folder: "box"}))
		tags, err := l.Tags(ctx, v, scope)
		assert.NoError(l.t, err)
		assert.Empty(l.t, tags)
		folders, err := l.Folders(ctx, v, scope)
		assert.NoError(l.t, err)
		assert.Empty(l.t, folders)
	}
}

func TestPrivateDesignIsAbsentForOthers(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, annsFiles()...)
	id := l.find(l.ann, "box", "Jar")
	l.tag(l.ann, id, "kitchen")

	d := l.design(l.ann, id)
	files := allFiles(d)
	require.Len(t, files, 9, "the owner sees every file")
	for _, f := range files {
		got, err := l.File(ctx, Viewer{Account: l.ann}, f.ID)
		require.NoError(t, err)
		f.Shared, f.Shareable = nil, nil // only a Design has these
		assert.Equal(t, f, got)
	}

	l.seesNothing(l.bob, id, files)
	l.seesNothing("", id, files)
	l.seesNothing("no such account", id, files)

	_, missing := l.Design(ctx, Viewer{Account: l.bob}, "no such design")
	assert.Equal(t, ErrNotFound, missing, "private and missing look the same")
	_, missing = l.File(ctx, Viewer{Account: l.bob}, "no such file")
	assert.Equal(t, ErrNotFound, missing)
}

func TestPublicDesign(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, append(annsFiles(), entry("box/Pot.FCStd"))...)
	id := l.find(l.ann, "box", "Jar")
	l.tag(l.ann, id, "kitchen", "public")
	l.tag(l.ann, l.find(l.ann, "box", "Pot"), "kitchen", "private-tag")

	mine := l.design(l.ann, id)
	d := l.design(l.bob, id)
	assert.Equal(t, "Ann", d.Owner)
	assert.False(t, d.Mine)
	assert.True(t, mine.Mine)
	assert.Equal(t, []string{"kitchen", "public"}, d.Tags)
	assert.Equal(t, []string{"box/Jar v2.FCStd", "box/Jar v1.FCStd"}, paths(d.Versions))
	assert.Equal(t, []string{"box/Jar v2-Lid.stl"}, paths(d.Exports))
	assert.Equal(t, []string{"box/Jar v9-Gone.stl"}, paths(d.LooseExports))
	assert.Equal(t, []string{"box/Jar v2.md"}, paths(d.Notes))
	assert.Empty(t, d.Conflicts)

	seen := map[string]bool{}
	for _, f := range allFiles(d) {
		seen[f.ID] = true
	}
	for _, f := range allFiles(mine) {
		_, err := l.File(ctx, Viewer{Account: l.bob}, f.ID)
		if seen[f.ID] {
			assert.NoError(t, err, f.Path)
		} else {
			assert.Equal(t, ErrNotFound, err, f.Path)
		}
	}

	// A search must not tell Bob about files he can't see.
	for word, want := range map[string]int{"jar": 1, "lid": 1, "gone": 1, "boxnote": 1, "kitchen": 1,
		"hidden": 0, "lost": 0, "secretnote": 0, "sync-conflict": 0, "pot": 0} {
		assert.Len(t, l.found(l.bob, Query{Words: []string{word}}), want, word)
	}
	for _, word := range []string{"hidden", "lost", "secretnote", "sync-conflict"} {
		assert.Len(t, l.found(l.ann, Query{Words: []string{word}}), 1, word)
	}
	assert.Len(t, l.found(l.bob, Query{Scope: ScopeShared}), 1)
	assert.Empty(t, l.found(l.bob, Query{Scope: ScopeMine}))
	assert.Empty(t, l.found(l.ann, Query{Scope: ScopeShared}))

	tags, err := l.Tags(ctx, Viewer{Account: l.bob}, "")
	require.NoError(t, err)
	assert.Equal(t, []TagCount{{"kitchen", 1}, {"public", 1}}, tags)
	folders, err := l.Folders(ctx, Viewer{Account: l.bob}, "")
	require.NoError(t, err)
	assert.Equal(t, []FolderCount{{"box", 1}}, folders)

	// A later version is public too, and taking the tag away hides it all.
	l.replace(l.ann, append(annsFiles(), entry("box/Jar v3.FCStd"))...)
	assert.Len(t, l.design(l.bob, id).Versions, 3)
	require.NoError(t, l.RemoveTag(ctx, l.ann, id, "public"))
	l.seesNothing(l.bob, id, allFiles(mine))
}

func TestOldTagsAreTheOwnersAlone(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entry("Jar.FCStd"))
	l.tag(l.ann, l.find(l.ann, "", "Jar"), "kitchen", "public")
	moved := entry("Pot.FCStd")
	moved.SHA256 = entry("Jar.FCStd").SHA256
	l.replace(l.ann, moved)
	id := l.find(l.ann, "", "Pot")
	l.tag(l.ann, id, "public")
	assert.Equal(t, []string{"kitchen"}, l.design(l.ann, id).OldTags)
	assert.Empty(t, l.design(l.bob, id).OldTags)

	// The same file in Bob's library offers him nothing of Ann's.
	l.replace(l.bob, moved)
	assert.Empty(t, l.design(l.bob, l.findMine(l.bob, "Pot")).OldTags)
}

func (l *lib) findMine(account, name string) string {
	l.t.Helper()
	p, err := l.Search(ctx, Viewer{Account: account}, Query{Scope: ScopeMine, Words: []string{name}})
	require.NoError(l.t, err)
	require.Len(l.t, p.Designs, 1)
	return p.Designs[0].ID
}

// One name in two folders is one design, and its folder is that of its current version. Others see only what is there.
func TestDesignInTwoFolders(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entries("open/Jar v2.FCStd", "shut/Jar v1.FCStd",
		"open/Jar v7-Open.stl", "shut/Jar v7-Shut.stl", "out/Jar v7-Out.stl")...)
	id := l.find(l.ann, "open", "Jar")
	assert.Equal(t, id, l.find(l.ann, "shut", "Jar"), "it is found by any folder with a version")
	_, err := l.Search(ctx, Viewer{Account: l.ann}, Query{Folder: "out"})
	require.NoError(t, err)
	assert.Empty(t, l.found(l.ann, Query{Folder: "out"}), "an export alone does not put it in a folder")
	l.tag(l.ann, id, "public")

	mine := l.design(l.ann, id)
	assert.Equal(t, "open", mine.Folder)
	assert.Equal(t, []string{"open", "shut"}, mine.Folders)
	assert.Equal(t, []string{"open/Jar v2.FCStd", "shut/Jar v1.FCStd"}, paths(mine.Versions))
	all := mine.LooseExports
	assert.Equal(t, []string{"open/Jar v7-Open.stl", "out/Jar v7-Out.stl", "shut/Jar v7-Shut.stl"}, paths(all))

	theirs := l.design(l.bob, id)
	assert.Equal(t, []string{"open/Jar v2.FCStd"}, paths(theirs.Versions))
	assert.Equal(t, []string{"open"}, theirs.Folders, "nor are they told where the rest is")
	assert.Equal(t, []string{"open/Jar v7-Open.stl"}, paths(theirs.LooseExports))
	for _, w := range []string{"out", "shut"} {
		assert.Empty(t, l.found(l.bob, Query{Words: []string{"v7-" + w}}), w)
	}
	assert.Empty(t, l.found(l.bob, Query{Folder: "shut"}))
	for _, f := range append(all[1:], mine.Versions[1]) {
		_, err := l.File(ctx, Viewer{Account: l.bob}, f.ID)
		assert.Equal(t, ErrNotFound, err, f.Path)
	}
	folders, err := l.Folders(ctx, Viewer{Account: l.bob}, "")
	require.NoError(t, err)
	assert.Equal(t, []FolderCount{{"open", 1}}, folders)
}

// A folder has the designs in the folders inside it as well, and the top one only its own.
func TestFoldersWithin(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entries("Top.FCStd", "a/Jar.FCStd", "a/b/Pot.FCStd", "a/b/c/Pot v2.FCStd", "ab/Lid.FCStd")...)
	assert.ElementsMatch(t, []string{"Jar", "Pot"}, l.found(l.ann, Query{Folder: "a"}))
	assert.Equal(t, []string{"Pot"}, l.found(l.ann, Query{Folder: "a/b"}))
	assert.Equal(t, []string{"Top"}, l.found(l.ann, Query{Folder: "."}))
	assert.Empty(t, l.found(l.ann, Query{Folder: "a/"}))
	assert.Empty(t, l.found(l.ann, Query{Folder: "b"}))
	folders, err := l.Folders(ctx, Viewer{Account: l.ann}, "")
	require.NoError(t, err)
	assert.Equal(t, []FolderCount{{".", 1}, {"a", 2}, {"a/b", 1}, {"a/b/c", 1}, {"ab", 1}}, folders)
	assert.Equal(t, []string{"a", "a/b", "a/b/c"}, l.design(l.ann, l.findMine(l.ann, "Pot")).Folders)
}

// The owner is told what others see, and it is what they really see.
func TestOwnerSeesWhatIsShared(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, append(annsFiles(), entry("box/Jar-Big.FCStd"), entry("box/Jar v2-Big.stl"))...)
	id := l.find(l.ann, "box", "Jar")
	flags := func() (shared, shareable []string) {
		d := l.design(l.ann, id)
		for _, f := range allFiles(d) {
			if *f.Shared {
				shared = append(shared, f.ID)
			}
			if *f.Shareable {
				shareable = append(shareable, f.ID)
			}
		}
		assert.Equal(t, d.Versions[0], d.Current)
		return shared, shareable
	}
	shared, shareable := flags()
	assert.Empty(t, shared)
	l.tag(l.ann, id, "public")
	var bobs []string
	d := l.design(l.bob, id)
	for _, f := range append(allFiles(d), d.Current) {
		assert.Nil(t, f.Shared)
		assert.Nil(t, f.Shareable)
	}
	for _, f := range allFiles(d) {
		bobs = append(bobs, f.ID)
	}
	require.Len(t, bobs, 5)
	assert.Equal(t, bobs, shareable, "as foretold")
	shared, shareable = flags()
	assert.Equal(t, bobs, shared)
	assert.Equal(t, bobs, shareable)
}

func TestAtOnce(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, annsFiles()...)
	id := l.find(l.ann, "box", "Jar")
	more := append(annsFiles(), entry("box/Jar v3.FCStd"))
	var wg sync.WaitGroup
	for _, f := range []func(i int) error{
		func(i int) error {
			_, err := l.Replace(ctx, l.ann, [][]Entry{annsFiles(), more}[i%2])
			return err
		},
		func(i int) error {
			return []func(context.Context, string, string, string) error{l.AddTag, l.RemoveTag}[i%2](ctx, l.ann, id, "public")
		},
		func(int) error {
			d, err := l.Design(ctx, Viewer{Account: l.bob}, id)
			if err == ErrNotFound {
				return nil
			}
			assert.Contains(t, d.Tags, "public")
			assert.Empty(t, d.Conflicts)
			assert.Len(t, d.Versions, d.Card.Versions, "one state of the database")
			return err
		},
		func(int) error {
			p, err := l.Search(ctx, Viewer{Account: l.bob}, Query{Words: []string{"jar"}})
			assert.Len(t, p.Designs, p.Total)
			return err
		},
	} {
		wg.Go(func() {
			for i := range 30 {
				assert.NoError(t, f(i))
			}
		})
	}
	wg.Wait()
}

// An export that may belong to another design is its owner's alone, even beside a public one.
func TestOwnerOnlyExport(t *testing.T) {
	for i := range 4 {
		loose, reason := i%2 == 1, i/2
		l := newLib(t)
		l.replace(l.ann, entries("Jar v1.FCStd", "Jar v1-Lid.stl", "Jar v7-Rim.stl")...)
		id := l.find(l.ann, "", "Jar")
		l.tag(l.ann, id, "public")
		word, list := "lid", func(d Design) []File { return d.Exports }
		if loose {
			word, list = "rim", func(d Design) []File { return d.LooseExports }
		}
		files := list(l.design(l.bob, id))
		require.Len(t, files, 1)

		_, err := l.db.Exec([]string{`UPDATE files SET names_private = 1 WHERE id = ?`,
			`DELETE FROM grants WHERE sha256 = (SELECT sha256 FROM files WHERE id = ?)`}[reason], files[0].ID)
		require.NoError(t, err)
		assert.Empty(t, list(l.design(l.bob, id)))
		_, err = l.File(ctx, Viewer{Account: l.bob}, files[0].ID)
		assert.Equal(t, ErrNotFound, err)
		assert.Empty(t, l.found(l.bob, Query{Words: []string{word}}))

		assert.Len(t, list(l.design(l.ann, id)), 1)
		assert.Len(t, l.found(l.ann, Query{Words: []string{word}}), 1)
		_, err = l.File(ctx, Viewer{Account: l.ann}, files[0].ID)
		assert.NoError(t, err)
	}
}

func TestDisabledAccount(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, annsFiles()...)
	id := l.find(l.ann, "box", "Jar")
	l.tag(l.ann, id, "public")
	files := allFiles(l.design(l.ann, id))
	disable := func(account string, on bool) {
		_, err := l.db.Exec(`UPDATE accounts SET disabled = ? WHERE id = ?`, on, account)
		require.NoError(t, err)
	}

	disable(l.ann, true)
	l.seesNothing(l.bob, id, files)
	l.seesNothing(l.ann, id, files)
	assert.Equal(t, ErrNotFound, l.AddTag(ctx, l.ann, id, "x"))
	vs, err := l.Versions(ctx)
	require.NoError(t, err)
	assert.Empty(t, vs, "nothing to convert")

	disable(l.ann, false)
	disable(l.bob, true)
	l.seesNothing(l.bob, id, files)
}

func TestOnlyTheOwnerTags(t *testing.T) {
	l := newLib(t)
	l.replace(l.ann, entry("Jar.FCStd"))
	id := l.find(l.ann, "", "Jar")
	l.tag(l.ann, id, "kitchen")
	for range 2 { // private, then public
		for _, account := range []string{l.bob, ""} {
			assert.Equal(t, ErrNotFound, l.AddTag(ctx, account, id, "mine"))
			assert.Equal(t, ErrNotFound, l.RemoveTag(ctx, account, id, "kitchen"))
			assert.Equal(t, ErrNotFound, l.AddTag(ctx, account, "no such design", "mine"))
			assert.Equal(t, ErrNotFound, l.RemoveTag(ctx, account, "no such design", "mine"))
		}
		assert.Contains(t, l.design(l.ann, id).Tags, "kitchen")
		assert.NotContains(t, l.design(l.ann, id).Tags, "mine")
		l.tag(l.ann, id, "public")
	}
	l.replace(l.ann)
	assert.Equal(t, ErrNotFound, l.AddTag(ctx, l.ann, id, "public"), "a vanished design can't be shared")
}

// bigDesigns publishes designs of Ann's with so many versions, each with an export, and
// returns their IDs by name.
func (l *lib) bigDesigns(sizes map[string]int) map[string]string {
	l.t.Helper()
	var es []Entry
	for name, n := range sizes {
		for i := range n {
			es = append(es, entry(fmt.Sprintf("%s v%d.FCStd", name, i+1)), entry(fmt.Sprintf("%s v%d-Lid.stl", name, i+1)))
		}
	}
	l.replace(l.ann, es...)
	ids := map[string]string{}
	for name := range sizes {
		ids[name] = l.find(l.ann, "", name)
		l.tag(l.ann, ids[name], "public")
	}
	return ids
}

// The time to show a design must grow with its files, not with their square. It is compared
// with that of a smaller design, so that -race or a busy machine doesn't matter.
func TestBigDesign(t *testing.T) {
	l := newLib(t)
	const small, big = 125, 1000
	ids := l.bigDesigns(map[string]int{"Jar": small, "Pot": big})
	// With something deleted, each file is looked at for whether it shows that.
	_, err := l.db.Exec(`INSERT INTO marked (account, sha256, time) VALUES (?, 'content that is nowhere', 1)`, l.ann)
	require.NoError(t, err)
	for who, account := range map[string]string{"owner": l.ann, "other": l.bob} {
		d := l.design(account, ids["Pot"])
		assert.Len(t, d.Versions, big)
		assert.Len(t, d.Exports, big)
		assert.Equal(t, d.Versions[0], d.Current)
		assert.Equal(t, "v1000", d.Current.Version)

		best := func(id string) time.Duration {
			out := time.Hour
			for range 3 {
				start := time.Now()
				l.design(account, id)
				out = min(out, time.Since(start))
			}
			return out
		}
		a, b := best(ids["Jar"]), best(ids["Pot"])
		assert.Less(t, b, 3*big/small*a, "%s: %v for %d versions, and %v for %d", who, a, small, b, big)
	}
}

func BenchmarkBigDesign(b *testing.B) {
	l := newLib(b)
	id := l.bigDesigns(map[string]int{"Jar": 3000})["Jar"]
	for who, account := range map[string]string{"owner": l.ann, "other": l.bob} {
		b.Run("Design/"+who, func(b *testing.B) {
			for b.Loop() {
				l.design(account, id)
			}
		})
		b.Run("Search/"+who, func(b *testing.B) {
			for b.Loop() {
				l.found(account, Query{Words: []string{"v2999-lid"}})
			}
		})
		file := l.design(account, id).Current.ID
		b.Run("File/"+who, func(b *testing.B) {
			for b.Loop() {
				_, err := l.File(ctx, Viewer{Account: account}, file)
				require.NoError(b, err)
			}
		})
	}
}
