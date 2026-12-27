package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

//go:embed auth.sql
var authSchema string

// idle is how long tokens work after their owner's last sign-in.
const idle = 90 * 24 * time.Hour

// ahead is how far in the future a sign-in may seem to be, as a clock may have been set back. One
// further ahead was made while the clock was wrong, and would count for too long.
const ahead = 5 * time.Minute

// ErrDirTaken means that another account has the folder.
var ErrDirTaken = errors.New("another account has this folder")

// CheckDir refuses a folder for an account unless it is one plain name.
func CheckDir(dir string) error {
	odd := func(r rune) bool { return r == '/' || r == '\\' || !unicode.IsPrint(r) }
	if !filepath.IsLocal(dir) || strings.HasPrefix(dir, ".") || !utf8.ValidString(dir) || strings.ContainsFunc(dir, odd) {
		return errors.New("an account's folder must be a plain name directly in the library, not starting with a dot")
	}
	return nil
}

// DirKey is the same for two folders that some file system may take for one.
func DirKey(dir string) string {
	return norm.NFKC.String(cases.Fold().String(norm.NFKC.String(dir)))
}

// dirFree refuses a folder that an account other than the one with this ID has.
func dirFree(ctx context.Context, tx *sql.Tx, dir, id string) error {
	if err := CheckDir(dir); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT dir FROM accounts WHERE id <> ?`, id)
	dirs, err := collect(rows, err, scanString)
	if err != nil {
		return err
	}
	for _, d := range dirs {
		if DirKey(d) == DirKey(dir) {
			return ErrDirTaken
		}
	}
	return nil
}

const accountColumns = `a.id, a.issuer, a.subject, a.name, a.dir, a.read_only, a.disabled, a.last_sign_in`

// scanAccount reads accountColumns, and then more.
func scanAccount(row *sql.Row, more ...any) (a Account, err error) {
	var signIn int64
	err = row.Scan(append([]any{&a.ID, &a.Issuer, &a.Subject, &a.Name, &a.Dir, &a.ReadOnly, &a.Disabled, &signIn}, more...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	if err != nil {
		return Account{}, err
	}
	a.LastSignIn = fromNanos(signIn)
	return a, nil
}

// AccountBySubject finds the account of a person, disabled or not.
func (s *Store) AccountBySubject(ctx context.Context, issuer, subject string) (Account, error) {
	return scanAccount(s.db.QueryRowContext(ctx,
		`SELECT `+accountColumns+` FROM accounts a WHERE a.issuer = ? AND a.subject = ?`, issuer, subject))
}

// Link gives a person a folder.
type Link struct {
	Issuer, Subject, Dir string
	ReadOnly             bool
}

// LinkError says which of the links is refused, and why.
type LinkError struct {
	Entry  int    // from 0
	Holder string // with ErrDirTaken: the issuer of the account that has the folder and no link
	Err    error
}

func (e *LinkError) Error() string { return fmt.Sprintf("link %d: %v", e.Entry+1, e.Err) }
func (e *LinkError) Unwrap() error { return e.Err }

// LinkAccounts gives people's accounts these folders, all or, with a LinkError, none. Only the
// outcome must have no folder twice, so accounts may swap theirs. A person without an account
// changes nothing, but no one else may have their folder.
func (s *Store) LinkAccounts(ctx context.Context, links []Link) error {
	type person struct{ issuer, subject string }
	people, dirs := map[person]bool{}, map[string]int{}
	for i, l := range links {
		if err := CheckDir(l.Dir); err != nil {
			return &LinkError{Entry: i, Err: err}
		}
		if _, twice := dirs[DirKey(l.Dir)]; twice {
			return &LinkError{Entry: i, Err: ErrDirTaken}
		}
		people[person{l.Issuer, l.Subject}], dirs[DirKey(l.Dir)] = true, i
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT issuer, subject, dir FROM accounts ORDER BY dir`)
		accounts, err := collect(rows, err, func(rows *sql.Rows) (l Link, err error) {
			err = rows.Scan(&l.Issuer, &l.Subject, &l.Dir)
			return l, err
		})
		if err != nil {
			return err
		}
		for _, a := range accounts {
			if people[person{a.Issuer, a.Subject}] {
				continue
			}
			if i, taken := dirs[DirKey(a.Dir)]; taken {
				return &LinkError{Entry: i, Holder: a.Issuer, Err: ErrDirTaken}
			}
		}
		// First out of each other's way, to names that no folder has.
		for _, l := range links {
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET dir = '/' || id WHERE issuer = ? AND subject = ?`, l.Issuer, l.Subject); err != nil {
				return err
			}
		}
		for _, l := range links {
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET dir = ?, read_only = ? WHERE issuer = ? AND subject = ?`,
				l.Dir, l.ReadOnly, l.Issuer, l.Subject); err != nil {
				return err
			}
		}
		return nil
	})
}

// EmptyIndex empties an account's index, unless it is no longer as Entries gave it, or check fails.
// Nothing can write to the database while check runs.
func (s *Store) EmptyIndex(ctx context.Context, account string, had []Entry, check func() error) error {
	had = slices.Clone(had)
	for i := range had {
		had[i].TextUnknown = true // Entries leaves the text out
	}
	groups, places, err := arrange(ctx, nil, nil)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		is, err := indexOf(ctx, tx, account)
		if err != nil {
			return err
		}
		if !same(is, had) {
			return errors.New("the index has changed in the meantime")
		}
		if err := check(); err != nil {
			return err
		}
		return replace(ctx, tx, s.Now(), account, nil, nil, groups, places)
	})
}

// SignedIn records that a person has signed in just now, and what they are called. It gives
// ErrNotFound for a disabled account.
func (s *Store) SignedIn(ctx context.Context, account, name string) error {
	return one(s.db.ExecContext(ctx, `UPDATE accounts SET name = ?, last_sign_in = ? WHERE id = ? AND disabled = 0`,
		name, nanos(s.Now()), account))
}

// one gives ErrNotFound if a statement changed nothing.
func one(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return ErrNotFound
}

// SetDisabled disables an account, which ends all its sessions and tokens for good, or enables
// it again.
func (s *Store) SetDisabled(ctx context.Context, account string, disabled bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := one(tx.ExecContext(ctx, `UPDATE accounts SET disabled = ? WHERE id = ?`, disabled, account)); err != nil || !disabled {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE account = ?`, account); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM tokens WHERE account = ?`, account)
		return err
	})
}

// AddSession starts a session, unless the account is disabled. key is the SHA-256 of its secret.
func (s *Store) AddSession(ctx context.Context, account string, key [32]byte, ends time.Time) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE ends <= ?`, nanos(s.Now())); err != nil {
			return err
		}
		return one(tx.ExecContext(ctx, `INSERT INTO sessions (key, account, ends)
			SELECT ?, id, ? FROM accounts WHERE id = ? AND disabled = 0`, key[:], nanos(ends), account))
	})
}

// SessionAccount is whose session this is, if it has not ended.
func (s *Store) SessionAccount(ctx context.Context, key [32]byte) (Account, error) {
	return scanAccount(s.db.QueryRowContext(ctx, `SELECT `+accountColumns+`
		FROM sessions s JOIN accounts a ON a.id = s.account
		WHERE s.key = ? AND s.ends > ? AND a.last_sign_in <= ? AND a.disabled = 0`,
		key[:], nanos(s.Now()), nanos(s.Now().Add(ahead))))
}

// EndSession ends a session, if there is one.
func (s *Store) EndSession(ctx context.Context, key [32]byte) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE key = ?`, key[:])
	return err
}

// Token is what may be shown of a token.
type Token struct {
	ID, Name               string
	Write                  bool
	Created, Expires, Used time.Time // Expires and Used may be zero
}

// AddToken adds a token, unless the account is disabled, and gives it an ID. key is the SHA-256
// of its secret.
func (s *Store) AddToken(ctx context.Context, account string, key [32]byte, t Token) (Token, error) {
	t.ID, t.Created, t.Used = rand.Text(), fromNanos(nanos(s.Now())), time.Time{}
	err := one(s.db.ExecContext(ctx, `INSERT INTO tokens (id, account, key, name, write, created, expires, used)
		SELECT ?, id, ?, ?, ?, ?, ?, 0 FROM accounts WHERE id = ? AND disabled = 0`,
		t.ID, key[:], t.Name, t.Write, nanos(t.Created), nanos(t.Expires), account))
	if err != nil {
		return Token{}, err
	}
	return t, nil
}

// Tokens lists an account's tokens, the newest first, also those that no longer work.
func (s *Store) Tokens(ctx context.Context, account string) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, write, created, expires, used FROM tokens
		WHERE account = ? ORDER BY created DESC, id`, account)
	return collect(rows, err, func(rows *sql.Rows) (t Token, err error) {
		var created, expires, used int64
		err = rows.Scan(&t.ID, &t.Name, &t.Write, &created, &expires, &used)
		t.Created, t.Expires, t.Used = fromNanos(created), fromNanos(expires), fromNanos(used)
		return t, err
	})
}

// DeleteToken deletes a token of this account.
func (s *Store) DeleteToken(ctx context.Context, account, id string) error {
	return one(s.db.ExecContext(ctx, `DELETE FROM tokens WHERE account = ? AND id = ?`, account, id))
}

// TokenAccount is whose token this is and what it may do, if it works: it has not expired, and
// its owner has signed in lately.
func (s *Store) TokenAccount(ctx context.Context, key [32]byte) (Account, Token, error) {
	var t Token
	var used int64
	now := s.Now()
	a, err := scanAccount(s.db.QueryRowContext(ctx, `SELECT `+accountColumns+`, t.id, t.name, t.write, t.used
		FROM tokens t JOIN accounts a ON a.id = t.account
		WHERE t.key = ? AND (t.expires = 0 OR t.expires > ?) AND a.last_sign_in > ? AND a.last_sign_in <= ? AND a.disabled = 0`,
		key[:], nanos(now), nanos(now.Add(-idle)), nanos(now.Add(ahead))), &t.ID, &t.Name, &t.Write, &used)
	if err != nil {
		return Account{}, Token{}, err
	}
	t.Used = fromNanos(used)
	return a, t, nil
}

// TokenUsed records that a token was used just now.
func (s *Store) TokenUsed(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tokens SET used = ? WHERE id = ?`, nanos(s.Now()), id)
	return err
}
