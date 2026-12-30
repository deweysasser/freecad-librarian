package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/deweysasser/freecad-librarian/internal/names"
)

// reachable is the rule for who may see what. It holds for a design d and the account :viewer:
// their own designs, and those of others with a version that is shared. A disabled account sees
// nothing and shows nothing, and an unknown or empty one sees nothing. What its owner has deleted is for nobody else.
var reachable = `(d.vanished IS NULL
	AND EXISTS (SELECT 1 FROM accounts a WHERE a.id = :viewer AND a.disabled = 0)
	AND (d.account = :viewer
		OR EXISTS (SELECT 1 FROM accounts a WHERE a.id = d.account AND a.disabled = 0)
		AND EXISTS (SELECT 1 FROM files s WHERE s.design = d.id AND s.kind = '` + KindDesign + `' AND ` + shared("s") + ` AND NOT ` + withdrawn("s") + `)))`

// visible is that rule for a design in a list or by itself: its owner sees one that is deleted only with :deleted. A
// design is deleted when all its versions are. This is not part of the rule for each file, which would look through
// the versions once for every file.
var visible = `(` + reachable + ` AND (d.account <> :viewer OR :deleted
	OR EXISTS (SELECT 1 FROM files s WHERE s.design = d.id AND s.kind = '` + KindDesign + `' AND NOT ` + marked("s") + `)))`

const isPublic = `EXISTS (SELECT 1 FROM tags p WHERE p.design = d.id AND p.tag = '` + Public + `')`

// visibleFile is the rule for a file of design d, whose table has the name f in the
// query. Its owner sees a deleted file only with :deleted. Others see only content that was shared under this very design, and nothing that withdrawn tells of.
func visibleFile(f string) string {
	return `(` + reachable + ` AND ` + f + `.design = d.id
		AND (d.account = :viewer AND (:deleted OR NOT ` + marked(f) + `) OR ` + shared(f) + ` AND NOT ` + withdrawn(f) + `))`
}

// withdrawn is whether deleting keeps file f from others: it is deleted, or links to a deleted file, whose content its
// preview would show, or it was made from a version that is one of the two. MarkFiles ends the sharing of a design
// when that happens to a shared file, and adding public leaves such files out: see grantAll. So this is a second
// check, for content that comes to a public design by another way.
func withdrawn(f string) string {
	showsDeleted := func(f string) string {
		// CROSS JOIN keeps this order: the few links of the file first, then the one file at each path.
		return marked(f) + ` OR EXISTS (SELECT 1 FROM links l CROSS JOIN files t ON t.account = ` + f + `.account AND t.path = l.path
			WHERE l.file = ` + f + `.id AND ` + marked("t") + `)`
	}
	// Most accounts have nothing deleted, and then there is nothing to look up for each file.
	return `(EXISTS (SELECT 1 FROM marked any WHERE any.account = ` + f + `.account)
		AND (` + showsDeleted(f) + ` OR EXISTS (SELECT 1 FROM files o WHERE o.id = ` + f + `.made_from AND (` + showsDeleted("o") + `))))`
}

// sharedNow is whether others get file f at this moment: for the owner's own view, and for the converter.
func sharedNow(f string) string { return shared(f) + ` AND NOT ` + withdrawn(f) }

// shared is the one rule for whether others may have a file of design d, in any form: the file, a
// preview or a 3MF. Nothing else decides that. It is about the file with the content and the links
// that the index has; see File.Same.
func shared(f string) string {
	return `(` + isPublic + ` AND ` + publishable(f) + ` AND ` + granted(f) + ` AND NOT EXISTS (` + unagreed(f) + `))`
}

// unagreed is the links of a file, however indirect and also those that lead nowhere, that the owner
// of design d has not agreed to share. A preview shows what is linked, and code in a design made by
// somebody else can give it away.
func unagreed(f string) string {
	return `SELECT l.path FROM links l WHERE l.file = ` + f + `.id
		AND NOT EXISTS (SELECT 1 FROM agreed y WHERE y.design = d.id AND y.path = l.path)`
}

// publishable is which files of design d others see from the moment it is published. Exports
// and notes are matched to designs by name, so it is only those in the design's own folder
// that can belong to no other design. A design can have versions in other folders, which are its owner's alone, and
// so is what was made from them.
func publishable(f string) string {
	return `(` + inOwnFolder(f) + ` AND ` + f + `.names_private = 0
		AND ` + f + `.kind IN ('` + KindDesign + `', '` + KindExport + `', '` + KindNote + `'))`
}

// inOwnFolder is whether file f, and the version it was made from, are in the folder of design d. See place.sureOf,
// which is the same rule for files that are not indexed yet.
func inOwnFolder(f string) string {
	return `(` + f + `.folder = d.folder AND NOT EXISTS (SELECT 1 FROM files o WHERE o.id = ` + f + `.made_from AND o.folder <> d.folder))`
}

// withheld is which files of a public design are not shared since holdBack ended that.
func withheld(f string) string {
	return `(` + isPublic + ` AND ` + publishable(f) + ` AND NOT ` + granted(f) + ` AND EXISTS (SELECT 1 FROM past_places w
		WHERE w.account = d.account AND w.sha256 = ` + f + `.sha256 AND w.design = '` + heldBack + `'))`
}

func granted(f string) string {
	return `EXISTS (SELECT 1 FROM grants g WHERE g.design = d.id AND g.sha256 = ` + f + `.sha256 AND g.kind IN ('', ` + f + `.kind))`
}

// What depends on a design's versions is worked out from those that the viewer sees, so that
// nothing tells of the others. A design that others see always has one that they see.
var (
	newestVersion = `(SELECT v.id FROM files v WHERE v.kind = '` + KindDesign + `' AND ` + visibleFile("v") + ` ORDER BY ` + marked("v") + `, v.rank LIMIT 1)` // one that is not deleted, if any
	lastSaved     = `(SELECT max(v.modified) FROM files v WHERE v.kind = '` + KindDesign + `' AND ` + visibleFile("v") + `)`
	versionCount  = `(SELECT count(*) FROM files v WHERE v.kind = '` + KindDesign + `' AND ` + visibleFile("v") + `)`
	exportCount   = `(SELECT count(*) FROM files e WHERE e.design = d.id AND e.kind = '` + KindExport + `' AND ` + visibleFile("e") + `)`
	madeFrom      = `ifnull((SELECT v.id FROM files v WHERE v.id = f.made_from AND ` + visibleFile("v") + `), '')`
)

// Scopes for Query and the counts. An empty scope is both.
const (
	ScopeMine   = "mine"
	ScopeShared = "shared" // other people's public designs
)

// Orders for Query.
const (
	SortRecent = "recent" // last saved first; the default
	SortName   = "name"
)

const (
	defaultLimit = 100
	maxLimit     = 500
	maxTerms     = 20  // words, and tags, in one query
	maxWord      = 100 // bytes
)

// ErrBadQuery means a query has an unknown scope or order, a bad cursor or tag, or too many or
// too long words.
var ErrBadQuery = errors.New("bad query")

// Viewer is who is asking. With Deleted they see what they have deleted themselves as well.
type Viewer struct {
	Account string
	Deleted bool
}

func (v Viewer) args() []any {
	return []any{sql.Named("viewer", v.Account), sql.Named("deleted", v.Deleted)}
}

// Query narrows a search. A design must match all of it.
type Query struct {
	Words  []string // each is in the name, a file's name, a note or a tag
	Tags   []string // Untagged finds designs without any
	Folder string   // a version is in this one or inside it; "" is all, "." the top one alone
	Scope  string
	Sort   string
	Cursor string // Page.Next of the page before
	Limit  int
}

// Page is a part of a search's result.
type Page struct {
	Designs []Card
	Total   int    // designs on all pages
	Next    string // Cursor for the next page, "" on the last
}

// Card is a design in a list.
type Card struct {
	ID       string
	Owner    string // name, for show
	Mine     bool
	Folder   string
	Name     string // empty for a file called just "v2"
	Tags     []string
	Modified time.Time // when any version was last saved
	Stale    bool      // an older version was saved after the current one
	Versions int
	Exports  int
	Current  File
	Deleted  bool // by its owner: all its versions are
	// Folders is every folder with a version that the viewer sees, and the folders those are in, sorted; the top one
	// is left out. They are groups that a design is in by where its files are, as tags are by its owner's choice.
	Folders []string
}

// Design is a design with all its files that the viewer may see.
type Design struct {
	Card
	Versions     []File // newest version first
	Exports      []File
	LooseExports []File // of a version that is gone, or that the viewer doesn't see
	Notes        []File
	Conflicts    []File   // owner only
	OldTags      []string // owner only: tags of a vanished design that had one of these files
}

// File is one file of a design.
type File struct {
	ID      string
	Account string `json:"-"` // the owner's ID
	Design  string
	Path    string // in the owner's directory
	Kind    string
	Size    int64
	ModTime time.Time
	SHA256  string
	Deleted time.Time // when its owner deleted it, or zero
	Version string    // "v5"; only on versions
	Current bool      // it is the design's highest version, of those the viewer sees
	From    string    // ID of the version an export or note belongs to, if the viewer sees it

	// Links is all that a version links to, as unagreed says: paths in the owner's directory, sorted, and
	// what fcstd.IsPath tells from paths if there is more. They are not for others than the owner.
	Links []string `json:"-"`

	Shared *bool `json:",omitempty"` // others see it now; only from Versions, and as the next

	// Only in a Design, and only for its owner; nil otherwise.
	Shareable *bool    `json:",omitempty"` // others would see it if the owner added Public now
	Unagreed  []string `json:"-"`          // of Links; why a version of a public design is not shared
	Withheld  bool     `json:"-"`          // an export or note that is not shared as the design has or had a version that is not
}

// Same tells whether f and g are the same file with the same content and links, so that what the store
// has decided about one holds for whatever was made of the other.
func (f File) Same(g File) bool {
	return f.ID == g.ID && f.Account == g.Account && f.SHA256 == g.SHA256 && slices.Equal(f.Links, g.Links)
}

// packed is SQL for a list of paths in one value, which unpack reads. A path can have any byte but 0.
func packed(paths string) string {
	return `(SELECT ifnull(group_concat(hex(path), ' '), '') FROM (` + paths + `))`
}

func unpack(list string) (paths []string) {
	for _, p := range strings.Fields(list) {
		b, _ := hex.DecodeString(p) // SQLite wrote it
		paths = append(paths, string(b))
	}
	slices.Sort(paths)
	return paths
}

// fileColumns are for a file f of design d, with the SQL for whether it is the newest version
// and which one it was made from. What a viewer is told of those must depend on what they see.
func fileColumns(current, from string) string {
	return `f.id, f.account, f.design, f.path, f.kind, f.size, f.modified, f.sha256, ` + current + `, ` + from + `,
		` + packed(`SELECT l.path FROM links l WHERE l.file = f.id`) + `,
		ifnull((SELECT m.time FROM marked m WHERE m.account = f.account AND m.sha256 = f.sha256), 0)`
}

// into is where the values of fileColumns go. Call done after scanning.
func (f *File) into() (dest []any, done func()) {
	var modified, deleted int64
	var links string
	return []any{&f.ID, &f.Account, &f.Design, &f.Path, &f.Kind, &f.Size, &modified, &f.SHA256, &f.Current, &f.From, &links, &deleted}, func() {
		f.Links = unpack(links)
		f.Deleted = fromNanos(deleted)
		f.ModTime = fromNanos(modified)
		if f.Kind == KindDesign {
			_, v := names.Split(stem(f.Path))
			f.Version = v.Label
		}
	}
}

func scanFile(rows *sql.Rows) (f File, err error) {
	dest, done := f.into()
	err = rows.Scan(dest...)
	done()
	return f, err
}

var cardColumns = `d.id, d.account = :viewer, d.folder, d.key, ` + lastSaved + `, ` + versionCount + `, ` + exportCount + `,
	(SELECT name FROM accounts a WHERE a.id = d.account),
	(SELECT ifnull(group_concat(tag, ' '), '') FROM tags t WHERE t.design = d.id),
	NOT EXISTS (SELECT 1 FROM files s WHERE s.design = d.id AND s.kind = '` + KindDesign + `' AND NOT ` + marked("s") + `),
	` + versionFolders + `, ` + fileColumns(`1`, `''`)

// versionFolders is the folders of the versions of design d that the viewer sees, for unpack.
var versionFolders = packed(`SELECT DISTINCT v.folder AS path FROM files v WHERE v.kind = '` + KindDesign + `' AND ` + visibleFile("v"))

// inFolder is whether design d has a version that the viewer sees in the folder %s, or in one inside it.
var inFolder = `EXISTS (SELECT 1 FROM files v WHERE v.kind = '` + KindDesign + `' AND ` + visibleFile("v") + `
	AND (v.folder = %s OR substr(v.folder, 1, length(%s) + 1) = %s || '/'))`

// withParents adds to folders those that they are in, without the top one, and sorts them.
func withParents(folders []string) []string {
	all := map[string]bool{}
	for _, f := range folders {
		for ; f != "." && f != "/" && !all[f]; f = path.Dir(f) {
			all[f] = true
		}
	}
	out := make([]string, 0, len(all))
	for f := range all {
		out = append(out, f)
	}
	slices.Sort(out)
	return out
}

// cardTables has one row for each design that the viewer sees.
var cardTables = ` FROM designs d JOIN files f ON f.id = ` + newestVersion + ` `

type cardRow struct {
	Card
	key string
}

func scanCard(rows *sql.Rows) (c cardRow, err error) {
	var modified int64
	var tags, folders string
	dest, done := c.Current.into()
	err = rows.Scan(append([]any{&c.ID, &c.Mine, &c.Folder, &c.key, &modified, &c.Card.Versions, &c.Card.Exports, &c.Owner, &tags, &c.Deleted, &folders}, dest...)...)
	done()
	c.Folders = withParents(unpack(folders))
	c.Name, _ = names.Split(stem(c.Current.Path))
	c.Modified = fromNanos(modified)
	c.Stale = c.Modified.After(c.Current.ModTime)
	c.Tags = strings.Fields(tags) // no tag has a space
	slices.Sort(c.Tags)
	return c, err
}

// filter is a WHERE clause and its arguments. It always starts from visible.
type filter struct {
	where string
	args  []any
}

func (v Viewer) filter(scope string) (*filter, error) {
	f := &filter{where: ` WHERE ` + visible, args: v.args()}
	switch scope {
	case "":
	case ScopeMine:
		f.where += ` AND d.account = :viewer`
	case ScopeShared:
		f.where += ` AND d.account <> :viewer`
	default:
		return nil, ErrBadQuery
	}
	return f, nil
}

// and adds a condition, in which each %s stands for the value.
func (f *filter) and(condition string, value any) {
	name := fmt.Sprintf("p%d", len(f.args))
	f.where += ` AND (` + strings.ReplaceAll(condition, "%s", ":"+name) + `)`
	f.args = append(f.args, sql.Named(name, value))
}

// cursor is the last design of a page.
type cursor struct {
	Sort     string
	Modified int64
	Key      []byte // not a string, since JSON would change one that is not UTF-8
	ID       string
}

// Search lists the designs that v may see and that match q.
func (s *Store) Search(ctx context.Context, v Viewer, q Query) (Page, error) {
	f, err := v.filter(q.Scope)
	if err != nil {
		return Page{}, err
	}
	if len(q.Words) > maxTerms || len(q.Tags) > maxTerms {
		return Page{}, ErrBadQuery
	}
	for _, word := range q.Words {
		if len(word) > maxWord {
			return Page{}, ErrBadQuery
		}
		// instr has no wildcards. Only files that v may see can match.
		f.and(`instr(d.key, %s)
			OR EXISTS (SELECT 1 FROM tags t WHERE t.design = d.id AND instr(t.tag, %s))
			OR EXISTS (SELECT 1 FROM files f WHERE instr(f.search, %s) AND `+visibleFile("f")+`)`, names.Key(word))
	}
	for _, tag := range q.Tags {
		if tag == Untagged {
			f.where += ` AND NOT EXISTS (SELECT 1 FROM tags t WHERE t.design = d.id)`
			continue
		}
		tag, err := NormalTag(tag)
		if err != nil {
			return Page{}, ErrBadQuery
		}
		f.and(`EXISTS (SELECT 1 FROM tags t WHERE t.design = d.id AND t.tag = %s)`, tag)
	}
	if q.Folder != "" {
		f.and(inFolder, q.Folder)
	}
	order := cmp.Or(q.Sort, SortRecent)
	if order != SortRecent && order != SortName {
		return Page{}, ErrBadQuery
	}
	limit := defaultLimit
	if q.Limit > 0 {
		limit = min(q.Limit, maxLimit)
	}

	var page Page
	err = s.read(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM designs d`+f.where, f.args...).Scan(&page.Total); err != nil {
			return err
		}
		if q.Cursor != "" {
			var c cursor
			raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
			if err != nil || json.Unmarshal(raw, &c) != nil || c.Sort != order {
				return ErrBadQuery
			}
			f.args = append(f.args, sql.Named("id", c.ID))
			if order == SortName {
				f.and(`(d.key, d.id) > (%s, :id)`, string(c.Key))
			} else {
				f.and(`(`+lastSaved+`, d.id) < (%s, :id)`, c.Modified)
			}
		}
		by := ` ORDER BY ` + lastSaved + ` DESC, d.id DESC`
		if order == SortName {
			by = ` ORDER BY d.key, d.id`
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+cardColumns+cardTables+f.where+by+fmt.Sprintf(` LIMIT %d`, limit+1), f.args...)
		cards, err := collect(rows, err, scanCard)
		if err != nil {
			return err
		}
		if len(cards) > limit {
			cards = cards[:limit]
			last := cards[limit-1]
			raw, err := json.Marshal(cursor{Sort: order, Modified: nanos(last.Modified), Key: []byte(last.key), ID: last.ID})
			if err != nil {
				return err
			}
			page.Next = base64.RawURLEncoding.EncodeToString(raw)
		}
		for _, c := range cards {
			page.Designs = append(page.Designs, c.Card)
		}
		return nil
	})
	if err != nil {
		return Page{}, err
	}
	return page, nil
}

// Design is one design, or ErrNotFound if v may not see it.
func (s *Store) Design(ctx context.Context, v Viewer, id string) (Design, error) {
	var d Design
	err := s.read(ctx, func(tx *sql.Tx) error {
		f, err := v.filter("")
		if err != nil {
			return err
		}
		f.and(`d.id = %s`, id)
		rows, err := tx.QueryContext(ctx, `SELECT `+cardColumns+cardTables+f.where, f.args...)
		cards, err := collect(rows, err, scanCard)
		if err != nil {
			return err
		}
		if len(cards) == 0 {
			return ErrNotFound
		}
		d.Card = cards[0].Card

		// Current and From are left to the loop below. Here each would search all versions again
		// for every file.
		rows, err = tx.QueryContext(ctx, `SELECT `+fileColumns(`0`, `ifnull(f.made_from, '')`)+`,
			CASE WHEN d.account = :viewer THEN `+sharedNow("f")+` END,
			CASE WHEN d.account = :viewer THEN `+publishable("f")+` AND NOT `+withdrawn("f")+` AND (`+shared("f")+` OR NOT `+isPublic+`) END,
			CASE WHEN d.account = :viewer AND `+isPublic+` AND `+publishable("f")+` THEN `+packed(unagreed("f"))+` ELSE '' END,
			d.account = :viewer AND `+withheld("f")+`
			FROM designs d JOIN files f ON `+visibleFile("f")+f.where+` ORDER BY f.rank, f.path`, f.args...)
		files, err := collect(rows, err, func(rows *sql.Rows) (f File, err error) {
			dest, done := f.into()
			var unagreed string
			err = rows.Scan(append(dest, &f.Shared, &f.Shareable, &unagreed, &f.Withheld)...)
			done()
			f.Unagreed = unpack(unagreed)
			return f, err
		})
		if err != nil {
			return err
		}
		seen := map[string]bool{} // IDs of versions
		for _, f := range files {
			if f.Kind == KindDesign {
				f.Current = len(seen) == 0
				seen[f.ID] = true
				d.Versions = append(d.Versions, f)
			}
		}
		for _, f := range files {
			if !seen[f.From] {
				f.From = "" // it is gone, or not for this viewer to know of
			}
			list := &d.Exports
			switch {
			case f.Kind == KindDesign:
				continue
			case f.Kind == KindNote:
				list = &d.Notes
			case f.Kind == KindConflict:
				list = &d.Conflicts
			case f.From == "":
				list = &d.LooseExports
			}
			*list = append(*list, f)
		}
		d.Current = d.Versions[0]
		if i := slices.IndexFunc(d.Versions, func(f File) bool { return f.Deleted.IsZero() }); i > 0 {
			d.Current = d.Versions[i]
		}
		// For the owner only. Vanished designs are hidden from everything else, and lost Public as
		// they went.
		f.args = append(f.args, sql.Named("since", nanos(s.Now().Add(-keep))))
		rows, err = tx.QueryContext(ctx, `
			SELECT DISTINCT t.tag
			FROM designs d
			JOIN files f ON f.design = d.id AND f.kind = '`+KindDesign+`'
			JOIN past_places gone ON gone.account = f.account AND gone.sha256 = f.sha256
			JOIN designs old ON old.id = gone.design AND old.account = d.account AND old.vanished >= :since
			JOIN tags t ON t.design = old.id`+f.where+` AND d.account = :viewer
				AND NOT EXISTS (SELECT 1 FROM tags has WHERE has.design = d.id AND has.tag = t.tag)
			ORDER BY t.tag`, f.args...)
		d.OldTags, err = collect(rows, err, scanString)
		return err
	})
	if err != nil {
		return Design{}, err
	}
	return d, nil
}

// File is one file, or ErrNotFound if v may not see it.
func (s *Store) File(ctx context.Context, v Viewer, id string) (File, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+fileColumns(`f.id = `+newestVersion, madeFrom)+` FROM files f JOIN designs d ON `+visibleFile("f")+` WHERE f.id = :id`,
		append(v.args(), sql.Named("id", id))...)
	files, err := collect(rows, err, scanFile)
	if err != nil {
		return File{}, err
	}
	if len(files) == 0 {
		return File{}, ErrNotFound
	}
	return files[0], nil
}

// TagCount is a tag, or Untagged, and how many designs have it.
type TagCount struct {
	Tag   string
	Count int
}

// Tags counts the tags of the designs that v may see.
func (s *Store) Tags(ctx context.Context, v Viewer, scope string) ([]TagCount, error) {
	f, err := v.filter(scope)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT ifnull(t.tag, ''), count(*)
		FROM designs d LEFT JOIN tags t ON t.design = d.id`+f.where+` GROUP BY t.tag ORDER BY t.tag`, f.args...)
	return collect(rows, err, func(rows *sql.Rows) (c TagCount, err error) {
		err = rows.Scan(&c.Tag, &c.Count)
		return c, err
	})
}

// FolderCount is a folder, "." for the top one, and how many designs have a version in it or, but for the top one,
// inside it.
type FolderCount struct {
	Folder string
	Count  int
}

// Folders counts the designs that v may see in each folder.
func (s *Store) Folders(ctx context.Context, v Viewer, scope string) ([]FolderCount, error) {
	f, err := v.filter(scope)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+versionFolders+` FROM designs d`+f.where, f.args...)
	designs, err := collect(rows, err, scanString)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, packed := range designs {
		folders := unpack(packed)
		if slices.Contains(folders, ".") {
			counts["."]++
		}
		for _, folder := range withParents(folders) {
			counts[folder]++
		}
	}
	list := make([]FolderCount, 0, len(counts))
	for folder, n := range counts {
		list = append(list, FolderCount{folder, n})
	}
	slices.SortFunc(list, func(a, b FolderCount) int { return cmp.Compare(a.Folder, b.Folder) })
	return list, nil
}

// Versions lists every version of every design whose account is not disabled, for the
// converter: current versions first, and the last saved first. It asks nobody's permission,
// so nothing from it may go into an answer to a request.
func (s *Store) Versions(ctx context.Context) ([]File, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+fileColumns(`f.rank = 0`, `''`)+`, `+sharedNow("f")+`
		FROM files f JOIN designs d ON d.id = f.design JOIN accounts a ON a.id = f.account AND a.disabled = 0
		WHERE f.kind = '`+KindDesign+`' ORDER BY min(f.rank, 1), f.modified DESC, f.id`)
	return collect(rows, err, func(rows *sql.Rows) (f File, err error) {
		dest, done := f.into()
		err = rows.Scan(append(dest, &f.Shared)...)
		done()
		return f, err
	})
}

// mustOwn is ErrNotFound unless account owns a design that it can see.
func mustOwn(ctx context.Context, tx *sql.Tx, account, design string) error {
	f, err := Viewer{Account: account, Deleted: true}.filter(ScopeMine) // a deleted one can still lose its public tag
	if err != nil {
		return err
	}
	f.and(`d.id = %s`, design)
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM designs d`+f.where, f.args...).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// stem is a file's name without its extension.
func stem(p string) string {
	base := path.Base(p)
	return strings.TrimSuffix(base, path.Ext(base))
}
