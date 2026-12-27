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

	"github.com/deweysasser/freecad-librarian/internal/fcstd"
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

	// The note's text could not be read just now. The index keeps the text that it has for this
	// path and content, if any, and takes the text when a later Replace has it.
	TextUnknown bool

	// Links is what a FreeCAD file itself links to, from fcstd.Links. Replace finds the rest.
	Links []string
}

// place is where a file belongs.
type place struct {
	design       *group // nil if nowhere
	rank         int    // of a version; 0 is the highest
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
	id, path, kind, sha256 string
	design                 string // its place; see sureOf
	size, modified         int64
	textUnknown            bool
	linksUnknown           bool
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
	rows, err := tx.QueryContext(ctx, `SELECT f.id, f.path, f.kind, f.sha256, f.size, f.modified, f.text_unknown,
			CASE WHEN f.folder = d.folder AND f.names_private = 0 THEN d.id ELSE '' END,
			EXISTS (SELECT 1 FROM links l WHERE l.file = f.id AND l.direct AND l.path = ?)
		FROM files f LEFT JOIN designs d ON d.id = f.design WHERE f.account = ?`, fcstd.Unknown, account)
	files, err := collect(rows, err, func(rows *sql.Rows) (f indexed, err error) {
		err = rows.Scan(&f.id, &f.path, &f.kind, &f.sha256, &f.size, &f.modified, &f.textUnknown, &f.design, &f.linksUnknown)
		return f, err
	})
	had := map[string]indexed{}
	for _, f := range files {
		had[f.path] = f
	}
	return had, err
}

// whereabouts is the designs that content is or was on, by SHA-256. One of them is "" if it
// was anywhere that is not surely a design's.
type whereabouts map[string]map[string]bool

func (w whereabouts) add(sha256, design string) {
	if w[sha256] == nil {
		w[sha256] = map[string]bool{}
	}
	w[sha256][design] = true
}

// only reports whether content is known on this design and nowhere else.
func (w whereabouts) only(sha256, design string) bool {
	return len(w[sha256]) == 1 && w[sha256][design]
}

func same(had map[string]indexed, entries []Entry) bool {
	return len(had) == len(entries) && !slices.ContainsFunc(entries, func(e Entry) bool {
		f, ok := had[e.Path]
		return !ok || f.kind != e.Kind || f.sha256 != e.SHA256 || f.size != e.Size || f.modified != nanos(e.ModTime) ||
			f.textUnknown && !e.TextUnknown || f.linksUnknown && !slices.Contains(e.Links, fcstd.Unknown)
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
		versions = append(versions, names.Item{ID: e.Path, Folder: k.folder, Stem: stem(e.Path)})
	}
	for _, g := range groups {
		slices.SortStableFunc(g.versions, func(a, b Entry) int {
			return newestFirst(stem(a.Path), stem(b.Path), a.ModTime, b.ModTime)
		})
		for i, v := range g.versions {
			places[v.Path] = place{design: g, rank: i}
		}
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

// newestFirst orders versions of one design: the highest first, then the last saved.
func newestFirst(stemA, stemB string, savedA, savedB time.Time) int {
	_, a := names.Split(stemA)
	_, b := names.Split(stemB)
	return cmp.Or(names.Compare(b, a), savedB.Compare(savedA))
}

// sureOf is the design that a file surely belongs to, or "". An export that was only matched
// by name, from another folder or with another design as likely, may be a private one's.
func (p place) sureOf(e Entry) string {
	if p.design == nil || p.design.folder != path.Dir(e.Path) || p.namesPrivate {
		return ""
	}
	return p.design.id
}

func replace(ctx context.Context, tx *sql.Tx, now time.Time, account string, entries []Entry, groups []*group, places map[string]place) error {
	exec := func(query string, args ...any) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	}

	// Forget what has been gone too long, before anything can be known by it.
	limit := nanos(now.Add(-keep))
	if err := exec(`UPDATE past_places SET seen = ?1 WHERE account = ?2
			AND sha256 IN (SELECT sha256 FROM files WHERE account = ?2)`, nanos(now), account); err != nil {
		return err
	}
	if err := exec(`DELETE FROM past_places WHERE account = ? AND seen < ?`, account, limit); err != nil {
		return err
	}
	if err := exec(`DELETE FROM designs WHERE account = ? AND vanished < ?`, account, limit); err != nil {
		return err
	}

	had, err := indexOf(ctx, tx, account)
	if err != nil {
		return err
	}
	for _, g := range groups {
		// A design that returns finds its ID and tags again.
		err := tx.QueryRowContext(ctx, `INSERT INTO designs (id, account, folder, key) VALUES (?, ?, ?, ?)
			ON CONFLICT (account, folder, key) DO UPDATE SET vanished = NULL RETURNING id`,
			rand.Text(), account, g.folder, g.key).Scan(&g.id)
		if err != nil {
			return err
		}
	}
	hidden := hiddenVersions{files: map[string]bool{}, designs: map[string]bool{}}
	if err := hidden.add(ctx, tx, account); err != nil { // a new export may be of one that is changed or gone now
		return err
	}
	if err := putFiles(ctx, tx, account, entries, places, had); err != nil {
		return err
	}

	// Where all content is, and where it was: what is no longer in a place goes to past_places.
	is, known := whereabouts{}, whereabouts{}
	for _, e := range entries {
		is.add(e.SHA256, places[e.Path].sureOf(e))
		known.add(e.SHA256, places[e.Path].sureOf(e))
	}
	for _, f := range had {
		if is[f.sha256][f.design] {
			continue
		}
		if err := exec(`INSERT INTO past_places (account, sha256, design, seen) VALUES (?, ?, ?, ?)
			ON CONFLICT DO UPDATE SET seen = excluded.seen`, account, f.sha256, f.design, nanos(now)); err != nil {
			return err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT sha256, design FROM past_places WHERE account = ?`, account)
	past, err := collect(rows, err, func(rows *sql.Rows) (f indexed, err error) {
		err = rows.Scan(&f.sha256, &f.design)
		return f, err
	})
	if err != nil {
		return err
	}
	for _, f := range past {
		known.add(f.sha256, f.design)
	}
	if err := share(ctx, tx, now, account, entries, groups, places, had, known, hidden); err != nil {
		return err
	}

	// A design with no version left is hidden.
	return exec(`UPDATE designs SET vanished = ? WHERE account = ? AND vanished IS NULL
		AND NOT EXISTS (SELECT 1 FROM files f WHERE f.design = designs.id)`, nanos(now), account)
}

// madeFromID is the ID of the version that an export or note belongs to, or "".
func madeFromID(ctx context.Context, tx *sql.Tx, account, p string) (id string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT ifnull(made_from, '') FROM files WHERE account = ? AND path = ?`, account, p).Scan(&id)
	return id, err
}

// putFiles makes the files of an account those in entries.
func putFiles(ctx context.Context, tx *sql.Tx, account string, entries []Entry, places map[string]place, had map[string]indexed) error {
	ids := map[string]string{} // by path
	for _, e := range entries {
		ids[e.Path] = cmp.Or(had[e.Path].id, rand.Text())
	}
	for _, f := range had {
		if ids[f.path] == "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM files WHERE id = ?`, f.id); err != nil {
				return err
			}
		}
	}
	put, err := tx.PrepareContext(ctx, `
		INSERT INTO files (id, account, path, folder, kind, size, modified, sha256, search, design, made_from, rank, names_private, text_unknown)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, nullif(?, ''), nullif(?, ''), ?, ?, ?)
		ON CONFLICT (id) DO UPDATE
		SET kind = excluded.kind, size = excluded.size, modified = excluded.modified, sha256 = excluded.sha256,
			design = excluded.design, made_from = excluded.made_from, rank = excluded.rank, names_private = excluded.names_private,
			search = CASE WHEN excluded.text_unknown AND files.sha256 = excluded.sha256 THEN files.search ELSE excluded.search END,
			text_unknown = CASE WHEN excluded.text_unknown AND files.sha256 = excluded.sha256 THEN files.text_unknown ELSE excluded.text_unknown END`)
	if err != nil {
		return err
	}
	defer put.Close()
	link, err := tx.PrepareContext(ctx, `INSERT INTO links (file, path, direct) VALUES (?, ?, ?)`)
	if err != nil {
		return err
	}
	defer link.Close()
	if _, err := tx.ExecContext(ctx, `DELETE FROM links WHERE file IN (SELECT id FROM files WHERE account = ?)`, account); err != nil {
		return err
	}
	links := closures(entries)
	for _, versions := range []bool{true, false} { // versions first: the others refer to them
		for _, e := range entries {
			if (e.Kind == KindDesign) != versions {
				continue
			}
			p, design := places[e.Path], ""
			if p.design != nil {
				design = p.design.id
			}
			search := names.Key(path.Base(e.Path))
			if e.Kind == KindNote {
				search += "\n" + names.Key(strings.ToValidUTF8(e.Text[:min(len(e.Text), maxText)], "\uFFFD"))
			}
			if _, err := put.ExecContext(ctx, ids[e.Path], account, e.Path, path.Dir(e.Path), e.Kind, e.Size, nanos(e.ModTime), e.SHA256,
				search, design, ids[p.from], p.rank, p.namesPrivate, e.Kind == KindNote && e.TextUnknown); err != nil {
				return err
			}
			for _, l := range links[e.Path] {
				if _, err := link.ExecContext(ctx, ids[e.Path], l, slices.Contains(e.Links, l)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// maxFollowed is how much work the links of one account may make, in links and bytes of them. That
// is 20,000 files with 50 links each; 344 real ones have some 100 links in all.
const maxFollowed = 64 << 20

// closures finds all that each file links to, directly or not, by its path. It has the file's direct links
// in any case, and fcstd.TooMuch if it lacks others.
func closures(entries []Entry) map[string][]string {
	direct := map[string][]string{}
	for _, e := range entries {
		if len(e.Links) > 0 {
			direct[e.Path] = e.Links
		}
	}
	all, left := map[string][]string{}, maxFollowed
	for _, e := range entries {
		from, links := e.Path, e.Links
		known := map[string]bool{from: true}
		var found []string
		add := func(l string) {
			if !known[l] {
				known[l] = true
				found = append(found, l)
			}
		}
		for _, l := range links {
			add(l)
		}
		for i := 0; i < len(found); i++ {
			for _, l := range direct[found[i]] {
				if left -= 64 + len(l); left < 0 || len(known) >= fcstd.MaxLinks && !known[l] {
					add(fcstd.TooMuch)
					break
				}
				add(l)
			}
			if known[fcstd.TooMuch] {
				break
			}
		}
		if len(found) > 0 {
			all[from] = found
		}
	}
	return all
}

// hiddenVersions are the versions of public designs that others don't see, and those designs. A copy that Syncthing
// made of a version is one too.
type hiddenVersions struct{ files, designs map[string]bool }

func (h hiddenVersions) add(ctx context.Context, tx *sql.Tx, account string) error {
	rows, err := tx.QueryContext(ctx, `SELECT f.id, d.id FROM files f JOIN designs d ON d.id = f.design
		WHERE f.account = ? AND `+isPublic+`
			AND (f.kind = '`+KindDesign+`' AND NOT `+sharedItself("f")+` OR f.kind = '`+KindConflict+`' AND lower(f.path) LIKE '%.fcstd')`, account)
	found, err := collect(rows, err, func(rows *sql.Rows) (f indexed, err error) {
		err = rows.Scan(&f.id, &f.design)
		return f, err
	})
	for _, f := range found {
		h.files[f.id], h.designs[f.design] = true, true
	}
	return err
}

// fromHidden is a place in past_places for exports and notes that came while a version was hidden that they may be
// made from. So they never share themselves, whatever becomes of that version. No design has such an ID.
const fromHidden = "a hidden version"

// share decides what a change in the files means for the public designs. Content that is new
// is shared with its design, as the owner expects of a design they work on. Content that is or
// was anywhere else is not: a file that is moved, copied or matched anew never shares itself.
// Nor does an export or note of a hidden version, or of no certain one while the design has a hidden one: what is
// in it can come from what its owner has not shared.
func share(ctx context.Context, tx *sql.Tx, now time.Time, account string, entries []Entry, groups []*group, places map[string]place, had map[string]indexed,
	known whereabouts, hidden hiddenVersions) error {
	rows, err := tx.QueryContext(ctx, `SELECT d.id FROM designs d WHERE d.account = ? AND `+isPublic, account)
	ids, err := collect(rows, err, scanString)
	if err != nil {
		return err
	}
	public := map[string]bool{}
	for _, id := range ids {
		public[id] = true
	}

	earlier := map[string][]indexed{} // versions by design
	for _, f := range had {
		if f.kind == KindDesign {
			earlier[f.design] = append(earlier[f.design], f)
		}
	}
	for _, g := range groups {
		// When not one version is left of those it had, these may be other files that took its
		// name. One that was saved again is left, unless its new content is from elsewhere.
		stays := func(old indexed) bool {
			return slices.ContainsFunc(g.versions, func(v Entry) bool {
				return v.SHA256 == old.sha256 || v.Path == old.path && known.only(v.SHA256, g.id)
			})
		}
		if public[g.id] && !slices.ContainsFunc(earlier[g.id], stays) {
			public[g.id] = false
			if err := unpublish(ctx, tx, g.id); err != nil {
				return err
			}
		}
	}

	grant := func(e Entry, design string) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO grants (design, sha256) VALUES (?, ?) ON CONFLICT DO NOTHING`, design, e.SHA256)
		return err
	}
	// Versions first, as what others don't see of those decides about the rest.
	for _, e := range entries {
		design := places[e.Path].sureOf(e)
		if e.Kind == KindDesign && public[design] && known.only(e.SHA256, design) {
			if err := grant(e, design); err != nil {
				return err
			}
		}
	}
	if err := hidden.add(ctx, tx, account); err != nil {
		return err
	}
	for _, e := range entries {
		design := places[e.Path].sureOf(e)
		if e.Kind == KindDesign || e.Kind == KindConflict || !public[design] || !known.only(e.SHA256, design) {
			continue
		}
		if hidden.designs[design] {
			from, err := madeFromID(ctx, tx, account, e.Path)
			if err != nil {
				return err
			}
			if from == "" || hidden.files[from] {
				if _, err := tx.ExecContext(ctx, `INSERT INTO past_places (account, sha256, design, seen)
					SELECT ?1, ?2, ?3, ?4 WHERE NOT EXISTS (SELECT 1 FROM grants WHERE design = ?5 AND sha256 = ?2)
					ON CONFLICT DO UPDATE SET seen = excluded.seen`, account, e.SHA256, fromHidden, nanos(now), design); err != nil {
					return err
				}
				continue
			}
		}
		if err := grant(e, design); err != nil {
			return err
		}
	}

	// A public design has a version that others see. The last such one may have just gone, or
	// every version: such a design is not public if it returns, as another file may take its name.
	rows, err = tx.QueryContext(ctx, `SELECT d.id FROM designs d WHERE d.account = ? AND `+isPublic+`
		AND NOT EXISTS (SELECT 1 FROM files f WHERE f.design = d.id AND f.kind = '`+KindDesign+`' AND `+granted("f")+`)`, account)
	bare, err := collect(rows, err, scanString)
	if err != nil {
		return err
	}
	for _, id := range bare {
		if err := unpublish(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}
