package store

import (
	"context"
	"database/sql"
	_ "embed"
	"time"
)

//go:embed sent.sql
var sentSchema string

// Sent is a file that an account has sent to Bambuddy, as it was when it arrived.
type Sent struct {
	Account string
	Server  string // Bambuddy's address, as IDs mean nothing elsewhere
	ID      int    // Bambuddy's
	Design  string // may be somebody else's
	File    string // name of the version's file
	Name    string
	Folder  int // 0 if in none
	Size    int64
	SHA256  string
	User    *int // Bambuddy's ID of whose key it was, 0 if it has no users, or nil if that is not known
	Time    time.Time
}

// AddSent remembers a file that has surely arrived. If there is one with that ID but other content, Bambuddy has purged
// that file and used its ID again, so it is forgotten. It is an error if there is one with the same content: see HasSent.
func (s *Store) AddSent(ctx context.Context, f Sent) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sent WHERE account = ? AND server = ? AND id = ? AND (size <> ? OR sha256 <> ?)`,
			f.Account, f.Server, f.ID, f.Size, f.SHA256); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO sent (account, server, id, design, file, name, folder, size, sha256, user, time)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, f.Account, f.Server, f.ID, f.Design, f.File, f.Name, f.Folder, f.Size, f.SHA256, f.User, f.Time.UnixNano())
		return err
	})
}

// SentOf lists what an account has sent of a design to a server, the last one first.
func (s *Store) SentOf(ctx context.Context, account, server, design string) ([]Sent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT account, server, id, design, file, name, folder, size, sha256, user, time FROM sent
		WHERE account = ? AND server = ? AND design = ? ORDER BY time DESC, id DESC`, account, server, design)
	return collect(rows, err, func(rows *sql.Rows) (f Sent, err error) {
		var at int64
		err = rows.Scan(&f.Account, &f.Server, &f.ID, &f.Design, &f.File, &f.Name, &f.Folder, &f.Size, &f.SHA256, &f.User, &at)
		f.Time = time.Unix(0, at)
		return f, err
	})
}

// HasSent tells whether a file with the account, server, ID and content of f is remembered already, of any design.
func (s *Store) HasSent(ctx context.Context, f Sent) (has bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sent WHERE account = ? AND server = ? AND id = ? AND size = ? AND sha256 = ?)`,
		f.Account, f.Server, f.ID, f.Size, f.SHA256).Scan(&has)
	return has, err
}

// ForgetSent is for a file that Bambuddy does not have any more.
func (s *Store) ForgetSent(ctx context.Context, account, server string, id int) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sent WHERE account = ? AND server = ? AND id = ?`, account, server, id)
	return err
}

// SetRemoveOlder saves whether files of older versions are ticked for removal at first, unless the account is disabled.
func (s *Store) SetRemoveOlder(ctx context.Context, account string, on bool) error {
	if !on {
		_, err := s.db.ExecContext(ctx, `DELETE FROM remove_older WHERE account = ?`, account)
		return err
	}
	return one(s.db.ExecContext(ctx, `INSERT OR REPLACE INTO remove_older SELECT id FROM accounts WHERE id = ? AND disabled = 0`, account))
}

// RemoveOlder is what SetRemoveOlder has saved, or false.
func (s *Store) RemoveOlder(ctx context.Context, account string) (on bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM remove_older WHERE account = ?)`, account).Scan(&on)
	return on, err
}
