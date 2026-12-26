// Package store keeps accounts, the index of their designs, and tags in SQLite. It decides
// who may see what: every read of a design or file for a person goes through view.go.
package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite" // the "sqlite" driver
)

// ErrNotFound means there is no such thing, or that the asker may not know there is.
var ErrNotFound = errors.New("not found")

// keep is how long a vanished design's tags wait for it to return.
const keep = 90 * 24 * time.Hour

//go:embed schema.sql
var schema string

// migrations bring a database up to date. The database's user_version counts those it has.
// Only ever add to the end.
var migrations = []string{schema, authSchema}

// Store is the database. It is safe for concurrent use.
type Store struct {
	Now func() time.Time // the clock; a test may replace it before using the store

	db       *sql.DB
	arranged sync.Map // accounts whose files this process has matched to designs
}

// Open opens the database at path, and creates or updates it as needed.
func Open(path string) (*Store, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// SQLite would let everyone read a new file. Its companion files copy this one's mode.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: url.Values{
		"_pragma": {"busy_timeout(10000)", "journal_mode(WAL)", "foreign_keys(1)"},
		"_txlock": {"immediate"}, // so that a write waits its turn instead of failing halfway
	}.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	s := &Store{Now: time.Now, db: db}
	if err := s.write(context.Background(), migrate); err != nil {
		return nil, errors.Join(fmt.Errorf("open database: %w", err), db.Close())
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func migrate(tx *sql.Tx) error {
	var have int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&have); err != nil {
		return err
	}
	if have > len(migrations) {
		return fmt.Errorf("it has version %d, and this program knows only %d", have, len(migrations))
	}
	for _, m := range migrations[have:] {
		if _, err := tx.Exec(m); err != nil {
			return err
		}
	}
	_, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, len(migrations)))
	return err
}

// write runs f in a transaction, which is undone if f fails.
func (s *Store) write(ctx context.Context, f func(*sql.Tx) error) error {
	return s.tx(ctx, nil, f)
}

// read runs f on one unchanging state of the database.
func (s *Store) read(ctx context.Context, f func(*sql.Tx) error) error {
	return s.tx(ctx, &sql.TxOptions{ReadOnly: true}, f)
}

func (s *Store) tx(ctx context.Context, o *sql.TxOptions, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, o)
	if err != nil {
		return err
	}
	defer tx.Rollback() // does nothing after Commit
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// collect reads every row with scan.
func collect[T any](rows *sql.Rows, err error, scan func(*sql.Rows) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func scanString(rows *sql.Rows) (v string, err error) {
	err = rows.Scan(&v)
	return v, err
}
