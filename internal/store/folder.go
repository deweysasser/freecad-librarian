package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
)

//go:embed folder.sql
var folderSchema string

// Folder is a folder in Bambuddy, with the path it had when the person chose it.
type Folder struct {
	ID   int    `json:"id"`
	Path string `json:"path"`
}

// SetBambuddyFolder saves an account's default folder, unless the account is disabled. It stays when
// the API key is deleted.
func (s *Store) SetBambuddyFolder(ctx context.Context, account string, f Folder) error {
	return one(s.db.ExecContext(ctx, `INSERT INTO bambuddy_folders (account, id, path)
		SELECT id, ?, ? FROM accounts WHERE id = ? AND disabled = 0
		ON CONFLICT (account) DO UPDATE SET id = excluded.id, path = excluded.path`, f.ID, f.Path, account))
}

// BambuddyFolder gives an account's default folder, or nil.
func (s *Store) BambuddyFolder(ctx context.Context, account string) (*Folder, error) {
	var f Folder
	err := s.db.QueryRowContext(ctx, `SELECT id, path FROM bambuddy_folders WHERE account = ?`, account).Scan(&f.ID, &f.Path)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// DeleteBambuddyFolder forgets an account's default folder, if there is one.
func (s *Store) DeleteBambuddyFolder(ctx context.Context, account string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM bambuddy_folders WHERE account = ?`, account)
	return err
}
