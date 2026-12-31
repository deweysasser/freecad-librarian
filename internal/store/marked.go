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
//
// A design is not public any more when a file that it shares is deleted, or one that its files link to: exports,
// previews and 3MF files may all show the deleted content, and taking public off is the one thing that ends all of
// that, also after the file is removed or restored. Its owner can add public again, and sees then what that shares.
func (s *Store) MarkFiles(ctx context.Context, account string, files []string) error {
	now := nanos(s.Now())
	return s.write(ctx, func(tx *sql.Tx) error {
		for _, id := range files {
			// All files with this content are deleted with it.
			const same = `f.account = ?1 AND f.sha256 = (SELECT x.sha256 FROM files x WHERE x.account = ?1 AND x.id = ?2)`
			rows, err := tx.QueryContext(ctx, `SELECT d.id FROM files f JOIN designs d ON d.id = f.design WHERE `+same+` AND `+shared("f")+`
				UNION SELECT d.id FROM files f JOIN links l ON l.path = f.path JOIN files o ON o.id = l.file AND o.account = f.account
					JOIN designs d ON d.id = o.design WHERE `+same+` AND `+isPublic, account, id)
			showing, err := collect(rows, err, scanString)
			if err != nil {
				return err
			}
			for _, design := range showing {
				if err := unpublish(ctx, tx, design); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO marked (account, sha256, time)
				SELECT f.account, f.sha256, ? FROM files f WHERE f.account = ? AND f.id = ?
				ON CONFLICT DO NOTHING`, now, account, id); err != nil {
				return err
			}
		}
		return nil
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
