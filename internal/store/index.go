package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/deweysasser/freecad-librarian/internal/names"
)

// Kinds of Entry.
const (
	KindDesign   = "design"
	KindExport   = "export"
	KindNote     = "note"
	KindConflict = "conflict" // a copy that Syncthing made of any of these
)

// maxText is how much of a note can be searched, in bytes.
const maxText = 20000

// Entry is a file found in an account's directory.
type Entry struct {
	Path    string // in the account's directory
	Size    int64
	ModTime time.Time
	SHA256  string
	Kind    string
	Text    string // of a note, only for search; the first 20,000 bytes are enough
}

// place is where a file belongs.
type place struct {
	design       *group // nil if nowhere
	from         string // path of the version an export or note belongs to
	namesPrivate bool   // the name fits another design as well
}

// group is a design as its files describe it.
type group struct {
	folder, key string
	versions    []Entry // the current one first
	id          string
}

// Replace makes the index of one account match entries, in one transaction. The first time
// after a start it always does the work and reports a change, as an older program may have
// matched the same files by other rules.
func (s *Store) Replace(ctx context.Context, account string, entries []Entry) (changed bool, err error) {
	entries = slices.Clone(entries)
	slices.SortFunc(entries, func(a, b Entry) int { return cmp.Compare(a.Path, b.Path) })
	for i, e := range entries {
		// These errors leave out the path: they may end up in a log.
		switch {
		case !filepath.IsLocal(e.Path) || path.Clean(e.Path) != e.Path || e.Path == "." || strings.ContainsRune(e.Path, 0):
			return false, errors.New("index: a path is not a plain relative one")
		case i > 0 && entries[i-1].Path == e.Path:
			return false, errors.New("index: a path is there twice")
		case !slices.Contains([]string{KindDesign, KindExport, KindNote, KindConflict}, e.Kind):
			return false, fmt.Errorf("index: unknown kind %q", e.Kind)
		}
	}
	_, arranged := s.arranged.Load(account)
	err = s.read(ctx, func(tx *sql.Tx) error {
		had, err := indexOf(ctx, tx, account)
		changed = !arranged || !same(had, entries)
		return err
	})
	if err != nil || !changed {
		return false, err
	}
	// Matching is the slow part, so it happens before other writers have to wait.
	groups, places, err := arrange(ctx, entries)
	if err != nil {
		return false, err
	}
	now := s.Now()
	err = s.write(ctx, func(tx *sql.Tx) error {
		return replace(ctx, tx, now, account, entries, groups, places)
	})
	if err != nil {
		return false, err
	}
	s.arranged.Store(account, true)
	return true, nil
}

// indexed is a file that the index has.
type indexed struct {
	id, path, kind, sha256, design string
	size, modified                 int64
	past
}

// past is what matching an export or note must not forget: visibility may only narrow when
// the files around it change, until the owner publishes the design it is on. See the columns
// of the same names.
type past struct {
	home    string
	doubted bool
}

// and joins what is remembered of one file in several places.
func (p past) and(q past) past {
	return past{
		home:    cmp.Or(p.home, q.home),
		doubted: p.doubted || q.doubted || p.home != "" && q.home != "" && p.home != q.home,
	}
}

// indexOf is an account's files by path.
func indexOf(ctx context.Context, tx *sql.Tx, account string) (map[string]indexed, error) {
	var known int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM accounts WHERE id = ?`, account).Scan(&known); err != nil {
		return nil, err
	}
	if known == 0 {
		return nil, ErrNotFound
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, path, kind, sha256, ifnull(design, ''), size, modified, home, doubted FROM files WHERE account = ?`, account)
	files, err := collect(rows, err, func(rows *sql.Rows) (f indexed, err error) {
		err = rows.Scan(&f.id, &f.path, &f.kind, &f.sha256, &f.design, &f.size, &f.modified, &f.home, &f.doubted)
		return f, err
	})
	had := map[string]indexed{}
	for _, f := range files {
		had[f.path] = f
	}
	return had, err
}

// pastOf finds what is remembered of a file. For one that is new to the index, that is of a
// file that was at its path, or one of the same name and content that is or was in any folder:
// an owner who renames a file starts it afresh. For one whose content changed, it is its own
// past and that of the new content under any name, as another file may have replaced it.
func pastOf(ctx context.Context, tx *sql.Tx, account string, had map[string]indexed) (func(Entry) past, error) {
	type content struct{ name, sha256 string }
	contentOf := func(p, sha256 string) content { return content{names.Key(path.Base(p)), sha256} }
	byPath, byContent, bySHA256 := map[string]past{}, map[content]past{}, map[string]past{}
	remember := func(f indexed) {
		c := contentOf(f.path, f.sha256)
		byContent[c] = byContent[c].and(f.past)
		bySHA256[f.sha256] = bySHA256[f.sha256].and(f.past)
	}
	for _, f := range had {
		remember(f)
	}
	rows, err := tx.QueryContext(ctx, `SELECT path, sha256, home, doubted FROM vanished_files WHERE account = ?`, account)
	gone, err := collect(rows, err, func(rows *sql.Rows) (f indexed, err error) {
		err = rows.Scan(&f.path, &f.sha256, &f.home, &f.doubted)
		return f, err
	})
	for _, f := range gone {
		remember(f)
		byPath[f.path] = byPath[f.path].and(f.past)
	}
	return func(e Entry) past {
		if f, ok := had[e.Path]; ok {
			if f.sha256 == e.SHA256 {
				return f.past
			}
			return f.past.and(bySHA256[e.SHA256])
		}
		return byPath[e.Path].and(byContent[contentOf(e.Path, e.SHA256)])
	}, err
}

func same(had map[string]indexed, entries []Entry) bool {
	return len(had) == len(entries) && !slices.ContainsFunc(entries, func(e Entry) bool {
		f, ok := had[e.Path]
		return !ok || f.kind != e.Kind || f.sha256 != e.SHA256 || f.size != e.Size || f.modified != nanos(e.ModTime)
	})
}

// arrange groups the versions into designs, and finds a place for everything else. The
// entries must be sorted, so that the result does not depend on the order of a scan.
func arrange(ctx context.Context, entries []Entry) ([]*group, map[string]place, error) {
	type folderKey struct{ folder, key string }
	var groups []*group
	byKey := map[folderKey]*group{}
	first := map[string]*group{} // by key, in any folder
	places := map[string]place{}
	var versions []names.Item

	for _, e := range entries {
		if e.Kind != KindDesign {
			continue
		}
		name, _ := names.Split(stem(e.Path))
		k := folderKey{path.Dir(e.Path), names.Key(name)}
		g := byKey[k]
		if g == nil {
			g = &group{folder: k.folder, key: k.key}
			groups, byKey[k] = append(groups, g), g
			if first[k.key] == nil {
				first[k.key] = g
			}
		}
		g.versions = append(g.versions, e)
		places[e.Path] = place{design: g}
		versions = append(versions, names.Item{ID: e.Path, Folder: k.folder, Stem: stem(e.Path)})
	}
	for _, g := range groups {
		slices.SortStableFunc(g.versions, func(a, b Entry) int {
			return newestFirst(stem(a.Path), stem(b.Path), a.ModTime, b.ModTime)
		})
	}

	matcher := names.NewMatcher(versions)
	for _, e := range entries {
		if e.Kind == KindDesign {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		folder, ext := path.Dir(e.Path), strings.ToLower(path.Ext(e.Path))
		// "Jar v5.sync-conflict-20260101-120000-ABCDEFG.FCStd" is a copy of "Jar v5.FCStd".
		original, _, _ := strings.Cut(stem(e.Path), ".sync-conflict-")
		if e.Kind == KindConflict && ext == ".fcstd" {
			name, _ := names.Split(original)
			places[e.Path] = place{design: byKey[folderKey{folder, names.Key(name)}]}
			continue
		}
		item := names.Item{ID: e.Path, Folder: folder, Stem: stem(e.Path)}
		if e.Kind == KindConflict {
			item.Stem = original
		}
		m, ok := matcher.Match(item, e.Kind == KindNote || ext == ".md")
		if !ok {
			continue
		}
		p := place{namesPrivate: m.OwnerOnly}
		if m.DesignStem != nil {
			p.design, p.from = places[m.DesignStem.ID].design, m.DesignStem.ID
		} else {
			// Only a name is known. The design beside the export is the likely one.
			p.design = cmp.Or(byKey[folderKey{folder, m.Loose}], first[m.Loose])
		}
		places[e.Path] = p
	}
	return groups, places, nil
}

// home names a design in the way files.home does. A key has no slash.
func (g *group) home() string { return g.folder + "/" + g.key }

// newestFirst orders versions of one design: the highest first, then the last saved.
func newestFirst(stemA, stemB string, savedA, savedB time.Time) int {
	_, a := names.Split(stemA)
	_, b := names.Split(stemB)
	return cmp.Or(names.Compare(b, a), savedB.Compare(savedA))
}

func replace(ctx context.Context, tx *sql.Tx, now time.Time, account string, entries []Entry, groups []*group, places map[string]place) error {
	had, err := indexOf(ctx, tx, account)
	if err != nil {
		return err
	}
	exec := func(query string, args ...any) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	}

	// Forget what has been gone too long, before a design can find its old tags again.
	limit := nanos(now.Add(-keep))
	if err := exec(`DELETE FROM designs WHERE account = ? AND vanished < ?`, account, limit); err != nil {
		return err
	}
	if err := exec(`DELETE FROM vanished_versions WHERE vanished < ? AND design IN (SELECT id FROM designs WHERE account = ?)`, limit, account); err != nil {
		return err
	}

	if err := exec(`DELETE FROM vanished_files WHERE account = ? AND vanished < ?`, account, limit); err != nil {
		return err
	}
	remembered, err := pastOf(ctx, tx, account, had)
	if err != nil {
		return err
	}

	rows, err := tx.QueryContext(ctx, `SELECT design, sha256 FROM vanished_versions WHERE design IN (SELECT id FROM designs WHERE account = ?)`, account)
	versions, err := collect(rows, err, func(rows *sql.Rows) (f indexed, err error) {
		err = rows.Scan(&f.design, &f.sha256)
		return f, err
	})
	if err != nil {
		return err
	}
	earlier := map[string][]indexed{} // versions by design ID
	for _, f := range had {
		if f.kind == KindDesign {
			earlier[f.design] = append(earlier[f.design], f)
			versions = append(versions, f)
		}
	}
	designsOf := map[string][]string{} // IDs of the designs that have or had a content
	for _, v := range versions {
		designsOf[v.sha256] = append(designsOf[v.sha256], v.design)
	}
	ids := map[string]string{} // file IDs by path
	for _, e := range entries {
		ids[e.Path] = cmp.Or(had[e.Path].id, rand.Text())
	}

	for _, g := range groups {
		current := g.versions[0]
		name, _ := names.Split(stem(current.Path))
		last := current.ModTime
		for _, v := range g.versions {
			if v.ModTime.After(last) {
				last = v.ModTime
			}
		}
		// A design that returns finds its ID and tags again.
		err := tx.QueryRowContext(ctx, `
			INSERT INTO designs (id, account, folder, key, name, modified, stale) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (account, folder, key) DO UPDATE
			SET name = excluded.name, modified = excluded.modified, stale = excluded.stale, vanished = NULL
			RETURNING id`,
			rand.Text(), account, g.folder, g.key, name, nanos(last), last.After(current.ModTime)).Scan(&g.id)
		if err != nil {
			return err
		}
		// When not one version is left of those it had, these may be other files that took its
		// name, and nobody has agreed to share them. One that was saved again is left, unless
		// its new content is another design's.
		foreign := func(v Entry) bool {
			return slices.ContainsFunc(designsOf[v.SHA256], func(id string) bool { return id != g.id })
		}
		stays := func(old indexed) bool {
			return slices.ContainsFunc(g.versions, func(v Entry) bool {
				return v.SHA256 == old.sha256 || v.Path == old.path && !foreign(v)
			})
		}
		if old := earlier[g.id]; len(old) > 0 && !slices.ContainsFunc(old, stays) {
			if err := exec(`DELETE FROM tags WHERE design = ? AND tag = ?`, g.id, Public); err != nil {
				return err
			}
		}
	}

	contents := map[string]string{} // content by path
	for _, e := range entries {
		contents[e.Path] = e.SHA256
	}
	for _, f := range had {
		content, stays := contents[f.path]
		if stays && content == f.sha256 {
			continue
		}
		// This content is gone from here. It may turn up somewhere else.
		if f.kind == KindDesign {
			if err := exec(`INSERT INTO vanished_versions (design, sha256, vanished) VALUES (?, ?, ?)
				ON CONFLICT DO UPDATE SET vanished = excluded.vanished`, f.design, f.sha256, nanos(now)); err != nil {
				return err
			}
		}
		if f.home != "" || f.doubted {
			if err := exec(`INSERT INTO vanished_files (account, path, sha256, home, doubted, vanished) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT DO UPDATE SET home = excluded.home, doubted = excluded.doubted, vanished = excluded.vanished`,
				account, f.path, f.sha256, f.home, f.doubted, nanos(now)); err != nil {
				return err
			}
		}
		if stays {
			continue
		}
		if err := exec(`DELETE FROM files WHERE id = ?`, f.id); err != nil {
			return err
		}
	}

	put, err := tx.PrepareContext(ctx, `
		INSERT INTO files (id, account, path, folder, kind, size, modified, sha256, search, design, made_from, current, names_private, history_private, home, doubted)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, nullif(?, ''), nullif(?, ''), ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE
		SET kind = excluded.kind, size = excluded.size, modified = excluded.modified, sha256 = excluded.sha256, search = excluded.search,
			design = excluded.design, made_from = excluded.made_from, current = excluded.current,
			names_private = excluded.names_private, history_private = excluded.history_private,
			home = excluded.home, doubted = excluded.doubted`)
	if err != nil {
		return err
	}
	defer put.Close()
	for _, versions := range []bool{true, false} { // versions first: the others refer to them
		for _, e := range entries {
			if (e.Kind == KindDesign) != versions {
				continue
			}
			p, design := places[e.Path], ""
			if p.design != nil {
				design = p.design.id
			}
			current := versions && p.design.versions[0].Path == e.Path
			search := names.Key(path.Base(e.Path))
			if e.Kind == KindNote {
				search += "\n" + names.Key(strings.ToValidUTF8(e.Text[:min(len(e.Text), maxText)], "\uFFFD"))
			}
			var known past
			historyPrivate := false
			if e.Kind == KindExport || e.Kind == KindNote {
				here := ""
				if p.design != nil {
					here = p.design.home()
				}
				known = remembered(e)
				known.home = cmp.Or(known.home, here)
				known.doubted = known.doubted || p.namesPrivate
				historyPrivate = known.doubted || known.home != here
			}
			if _, err := put.ExecContext(ctx, ids[e.Path], account, e.Path, path.Dir(e.Path), e.Kind, e.Size, nanos(e.ModTime), e.SHA256,
				search, design, ids[p.from], current, p.namesPrivate, historyPrivate, known.home, known.doubted); err != nil {
				return err
			}
		}
	}

	// A design with no version left is hidden, and is no longer public if it returns: another
	// file may take its name.
	const empty = ` account = ? AND vanished IS NULL AND NOT EXISTS (SELECT 1 FROM files f WHERE f.design = designs.id)`
	if err := exec(`DELETE FROM tags WHERE tag = ? AND design IN (SELECT id FROM designs WHERE`+empty+`)`, Public, account); err != nil {
		return err
	}
	return exec(`UPDATE designs SET vanished = ? WHERE`+empty, nanos(now), account)
}
