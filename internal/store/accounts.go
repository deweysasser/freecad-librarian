package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"time"
)

// Account is a person who may sign in. Issuer and Subject say who; Name is only for show.
type Account struct {
	ID, Issuer, Subject, Name string
	Dir                       string // a plain name in the library; no two accounts share one
	ReadOnly, Disabled        bool
	LastSignIn                time.Time
}

// CreateAccount adds an account and gives it an ID. Its folder must be a plain name, and not
// another account's, also when case and Unicode forms are ignored.
func (s *Store) CreateAccount(ctx context.Context, a Account) (Account, error) {
	a.ID = rand.Text()
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := dirFree(ctx, tx, a.Dir, a.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO accounts (id, issuer, subject, name, dir, read_only, disabled, last_sign_in)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			a.ID, a.Issuer, a.Subject, a.Name, a.Dir, a.ReadOnly, a.Disabled, nanos(a.LastSignIn))
		return err
	})
	if err != nil {
		return Account{}, err
	}
	return a, nil
}

// Account finds an account by its ID, disabled or not.
func (s *Store) Account(ctx context.Context, id string) (Account, error) {
	return scanAccount(s.db.QueryRowContext(ctx, `SELECT `+accountColumns+` FROM accounts a WHERE a.id = ?`, id))
}

func nanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func fromNanos(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}
