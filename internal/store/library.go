package store

import (
	"context"
	"database/sql"
)

// Accounts lists every account, disabled ones too. It is for the library's own work of
// following folders: it asks nobody's permission, so nothing from it may go into an answer to
// a request.
func (s *Store) Accounts(ctx context.Context) ([]Account, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, issuer, subject, name, dir, read_only, disabled, last_sign_in FROM accounts ORDER BY dir`)
	return collect(rows, err, func(rows *sql.Rows) (a Account, err error) {
		var signIn int64
		err = rows.Scan(&a.ID, &a.Issuer, &a.Subject, &a.Name, &a.Dir, &a.ReadOnly, &a.Disabled, &signIn)
		a.LastSignIn = fromNanos(signIn)
		return a, err
	})
}

// Entries lists the files that Replace last put in an account's index, by path, so that the
// library need not read an unchanged file again. Text is always empty: a note must be read
// again before it goes back to Replace, or a search no longer finds its words. Like Accounts
// it asks nobody's permission, so nothing from it may go into an answer to a request.
func (s *Store) Entries(ctx context.Context, account string) ([]Entry, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT path, size, modified, sha256, kind, `+packed(`SELECT l.path FROM links l WHERE l.file = f.id AND l.direct`)+` FROM files f WHERE account = ? ORDER BY path`, account)
	return collect(rows, err, func(rows *sql.Rows) (e Entry, err error) {
		var modified int64
		var links string
		err = rows.Scan(&e.Path, &e.Size, &modified, &e.SHA256, &e.Kind, &links)
		e.Links = unpack(links)
		e.ModTime = fromNanos(modified)
		return e, err
	})
}
