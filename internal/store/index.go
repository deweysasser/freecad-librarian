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
	design    *group // nil if nowhere
	from      string // path of the version an export or note belongs to
	ownerOnly bool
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
	err = s.write(ctx, func(tx *sql.Tx) error {
		return replace(ctx, tx, s.Now(), account, entries, groups, places)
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
	rows, err := tx.QueryContext(ctx, `SELECT id, path, kind, sha256, ifnull(design, ''), size, modified FROM files WHERE account = ?`, account)
	files, err := collect(rows, err, func(rows *sql.Rows) (f indexed, err error) {
		err = rows.Scan(&f.id, &f.path, &f.kind, &f.sha256, &f.design, &f.size, &f.modified)
		return f, err
	})
	had := map[string]indexed{}
	for _, f := range files {
		had[f.path] = f
	}
	return had, err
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
		m, ok := names.MatchExport(item, versions, e.Kind == KindNote || ext == ".md")
		if !ok {
			continue
		}
		p := place{ownerOnly: m.OwnerOnly}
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
	}

	for _, f := range had {
		if _, stays := ids[f.path]; stays {
			continue
		}
		if f.kind == KindDesign {
			if err := exec(`INSERT INTO vanished_versions (design, sha256, vanished) VALUES (?, ?, ?)
				ON CONFLICT DO UPDATE SET vanished = excluded.vanished`, f.design, f.sha256, nanos(now)); err != nil {
				return err
			}
		}
		if err := exec(`DELETE FROM files WHERE id = ?`, f.id); err != nil {
			return err
		}
	}

	put, err := tx.PrepareContext(ctx, `
		INSERT INTO files (id, account, path, folder, kind, size, modified, sha256, search, design, made_from, current, owner_only)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, nullif(?, ''), nullif(?, ''), ?, ?)
		ON CONFLICT (id) DO UPDATE
		SET kind = excluded.kind, size = excluded.size, modified = excluded.modified, sha256 = excluded.sha256, search = excluded.search,
			design = excluded.design, made_from = excluded.made_from, current = excluded.current, owner_only = excluded.owner_only`)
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
			search := path.Base(e.Path)
			if e.Kind == KindNote {
				search += "\n" + strings.ToValidUTF8(e.Text[:min(len(e.Text), maxText)], "\uFFFD")
			}
			if _, err := put.ExecContext(ctx, ids[e.Path], account, e.Path, path.Dir(e.Path), e.Kind, e.Size, nanos(e.ModTime), e.SHA256,
				names.Key(search), design, ids[p.from], current, p.ownerOnly); err != nil {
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
