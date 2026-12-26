package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"
)

// Account is a person who may sign in. Issuer and Subject say who; Name is only for show.
type Account struct {
	ID, Issuer, Subject, Name string
	Dir                       string // under the library; no two accounts share one
	ReadOnly, Disabled        bool
	LastSignIn                time.Time
}

// CreateAccount adds an account and gives it an ID.
func (s *Store) CreateAccount(ctx context.Context, a Account) (Account, error) {
	a.ID = rand.Text()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO accounts (id, issuer, subject, name, dir, read_only, disabled, last_sign_in)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ID, a.Issuer, a.Subject, a.Name, a.Dir, a.ReadOnly, a.Disabled, nanos(a.LastSignIn))
	if err != nil {
		return Account{}, err
	}
	return a, nil
}

// Account finds an account by its ID, disabled or not.
func (s *Store) Account(ctx context.Context, id string) (Account, error) {
	a := Account{ID: id}
	var signIn int64
	err := s.db.QueryRowContext(ctx, `
		SELECT issuer, subject, name, dir, read_only, disabled, last_sign_in FROM accounts WHERE id = ?`, id).
		Scan(&a.Issuer, &a.Subject, &a.Name, &a.Dir, &a.ReadOnly, &a.Disabled, &signIn)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	if err != nil {
		return Account{}, err
	}
	a.LastSignIn = fromNanos(signIn)
	return a, nil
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
