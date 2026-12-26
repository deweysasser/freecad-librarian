package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"unicode"
)

// Public is the one tag with a meaning: everyone who can sign in may see the design.
const Public = "public"

// Untagged stands for having no tags, in a Query and a TagCount. No tag is empty.
const Untagged = ""

// maxTags is how many tags a design can have.
const maxTags = 50

var (
	ErrBadTag      = errors.New("a tag is 1 to 50 letters a-z, digits and - _ . : /")
	ErrTooManyTags = errors.New("a design can have at most 50 tags")
)

var tagPattern = regexp.MustCompile(`^[a-z0-9_.:/-]{1,50}$`)

// NormalTag is the form a tag is stored in: lower case.
func NormalTag(tag string) (string, error) {
	// Only A to Z have a lower case here. Unicode has other letters that turn into plain ones,
	// and "PUBL\u0130C" must not share a design.
	lower := strings.ToLower(tag)
	if strings.ContainsFunc(tag, func(r rune) bool { return r > unicode.MaxASCII }) || !tagPattern.MatchString(lower) {
		return "", ErrBadTag
	}
	return lower, nil
}

// AddTag tags one of account's own designs. Adding a tag it has does nothing. Adding Public
// is the owner agreeing to share the files that Design calls Shareable.
func (s *Store) AddTag(ctx context.Context, account, design, tag string) error {
	return s.changeTag(ctx, account, design, tag, func(tx *sql.Tx, tag string) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO tags (design, tag) VALUES (?, ?) ON CONFLICT DO NOTHING`, design, tag)
		if err != nil {
			return err
		}
		added, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if tag == Public && added > 0 {
			if err := forgive(ctx, tx, design); err != nil {
				return err
			}
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM tags WHERE design = ?`, design).Scan(&n); err != nil {
			return err
		}
		if n > maxTags {
			return ErrTooManyTags
		}
		return nil
	})
}

// forgive lets go of the past of the files that are being published with a design. The design
// is their home from now on, also for copies of them that have vanished and may return.
func forgive(ctx context.Context, tx *sql.Tx, design string) error {
	const files = ` FROM files f JOIN designs d ON d.id = f.design
		WHERE d.id = :design AND f.history_private = 1 AND ` + publishable
	const home = `(SELECT folder || '/' || key FROM designs WHERE id = :design)`
	for _, query := range []string{
		`UPDATE vanished_files SET home = ` + home + `, doubted = 0
			WHERE account = (SELECT account FROM designs WHERE id = :design) AND sha256 IN (SELECT f.sha256` + files + `)`,
		`UPDATE files SET home = ` + home + `, doubted = 0, history_private = 0 WHERE id IN (SELECT f.id` + files + `)`,
	} {
		if _, err := tx.ExecContext(ctx, query, sql.Named("design", design)); err != nil {
			return err
		}
	}
	return nil
}

// RemoveTag takes a tag off one of account's own designs. Removing one it lacks does nothing.
func (s *Store) RemoveTag(ctx context.Context, account, design, tag string) error {
	return s.changeTag(ctx, account, design, tag, func(tx *sql.Tx, tag string) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM tags WHERE design = ? AND tag = ?`, design, tag)
		return err
	})
}

func (s *Store) changeTag(ctx context.Context, account, design, tag string, change func(*sql.Tx, string) error) error {
	tag, err := NormalTag(tag)
	if err != nil {
		return err
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := mustOwn(ctx, tx, account, design); err != nil {
			return err
		}
		return change(tx, tag)
	})
}
