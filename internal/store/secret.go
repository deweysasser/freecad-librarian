package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	_ "embed"
	"encoding/base64"
	"errors"
	"strings"
)

//go:embed secret.sql
var secretSchema string

// ErrSealed means that a secret can't be read, because it was sealed with another key.
var ErrSealed = errors.New("the saved secret can't be read, as LIBRARIAN_KEY is not the one it was saved with")

// Sealer encrypts secrets for the database, so that a copy of that alone tells none.
type Sealer struct{ aead cipher.AEAD }

// NewSealer takes 32 bytes in base64.
func NewSealer(key string) (*Sealer, error) {
	k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil || len(k) != 32 {
		return nil, errors.New("it must be 32 bytes in base64, as 'openssl rand -base64 32' prints")
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead}, nil
}

// purpose binds a sealed key to its account and use: it can't be opened as anything else.
func purpose(account string) []byte { return []byte("Bambuddy key of " + account) }

// SetBambuddyKey saves an account's API key for Bambuddy in place of the one before, unless the
// account is disabled.
func (s *Store) SetBambuddyKey(ctx context.Context, k *Sealer, account, key string) error {
	sealed := k.aead.Seal(nil, nil, []byte(key), purpose(account))
	return one(s.db.ExecContext(ctx, `INSERT INTO bambuddy_keys (account, sealed)
		SELECT id, ? FROM accounts WHERE id = ? AND disabled = 0
		ON CONFLICT (account) DO UPDATE SET sealed = excluded.sealed`, sealed, account))
}

// BambuddyKey gives an account's API key. It is ErrNotFound if there is none, or ErrSealed.
func (s *Store) BambuddyKey(ctx context.Context, k *Sealer, account string) (string, error) {
	var sealed []byte
	err := s.db.QueryRowContext(ctx, `SELECT sealed FROM bambuddy_keys WHERE account = ?`, account).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	key, err := k.aead.Open(nil, nil, sealed, purpose(account))
	if err != nil {
		return "", ErrSealed
	}
	return string(key), nil
}

// DeleteBambuddyKey forgets an account's API key, if there is one.
func (s *Store) DeleteBambuddyKey(ctx context.Context, account string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM bambuddy_keys WHERE account = ?`, account)
	return err
}
