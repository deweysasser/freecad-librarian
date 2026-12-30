package store

import (
	"context"
	"database/sql"
	_ "embed"
	"time"
)

//go:embed marked.sql
var markedSchema string

// Mark is content that its owner has deleted, and that may still be in the folder.
type Mark struct {
	Account, SHA256 string
	Time            time.Time
}

// marked is whether the owner has deleted file f, as it is now.
func marked(f string) string {
	return `EXISTS (SELECT 1 FROM marked m WHERE m.account = ` + f + `.account AND m.sha256 = ` + f + `.sha256)`
}

// MarkFiles marks files of an account as deleted, by their IDs. Those that are not the account's are left out.
func (s *Store) MarkFiles(ctx context.Context, account string, files []string) error {
	now := nanos(s.Now())
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, id := range files {
			if _, err := tx.ExecContext(ctx, `INSERT INTO marked (account, sha256, time)
				SELECT f.account, f.sha256, ? FROM files f WHERE f.account = ? AND f.id = ?
				ON CONFLICT DO NOTHING`, now, account, id); err != nil {
				return err
			}
		}
		// A design whose shared versions are all deleted is not public any more, also if they are restored.
		_, err := unpublishBare(ctx, tx, account)
		return err
	})
}

// HoldBackMadeFrom ends the sharing of the exports and notes that were made from a version with this content, for
// good: the version is about to be removed, and after that nothing tells what they were made from.
func (s *Store) HoldBackMadeFrom(ctx context.Context, m Mark) error {
	now := nanos(s.Now())
	return s.write(ctx, func(tx *sql.Tx) error {
		const made = ` FROM files e JOIN files v ON v.id = e.made_from WHERE v.account = ? AND v.sha256 = ? AND v.kind = '` + KindDesign + `'`
		if _, err := tx.ExecContext(ctx, `INSERT INTO past_places (account, sha256, design, seen)
			SELECT DISTINCT e.account, e.sha256, '`+heldBack+`', ?`+made+`
			ON CONFLICT DO UPDATE SET seen = excluded.seen`, now, m.Account, m.SHA256); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM grants WHERE (design, sha256) IN (SELECT e.design, e.sha256`+made+`)`, m.Account, m.SHA256)
		return err
	})
}

// UnmarkFiles takes the marks from files of an account again.
func (s *Store) UnmarkFiles(ctx context.Context, account string, files []string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, id := range files {
			if _, err := tx.ExecContext(ctx, `DELETE FROM marked WHERE account = ?1
				AND sha256 = (SELECT f.sha256 FROM files f WHERE f.account = ?1 AND f.id = ?2)`, account, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// Marks lists the marks that were made before a time, of all accounts.
func (s *Store) Marks(ctx context.Context, before time.Time) ([]Mark, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT account, sha256, time FROM marked WHERE time < ? ORDER BY account, sha256`, nanos(before))
	return collect(rows, err, func(rows *sql.Rows) (m Mark, err error) {
		var at int64
		err = rows.Scan(&m.Account, &m.SHA256, &at)
		m.Time = fromNanos(at)
		return m, err
	})
}

// Marked is whether a mark is still there: the owner may have restored the content since it was listed.
func (s *Store) Marked(ctx context.Context, m Mark) (still bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM marked WHERE account = ? AND sha256 = ?)`, m.Account, m.SHA256).Scan(&still)
	return still, err
}

// MarkedPaths is where the index has the content of a mark.
func (s *Store) MarkedPaths(ctx context.Context, m Mark) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path FROM files WHERE account = ? AND sha256 = ? ORDER BY path`, m.Account, m.SHA256)
	return collect(rows, err, scanString)
}

// DropMark forgets a mark.
func (s *Store) DropMark(ctx context.Context, m Mark) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM marked WHERE account = ? AND sha256 = ?`, m.Account, m.SHA256)
	return err
}
