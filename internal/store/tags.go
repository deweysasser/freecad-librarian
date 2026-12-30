package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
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
	// ErrOutOfDate means that Publish would share something else than was listed.
	ErrOutOfDate = errors.New("what others would see has just changed")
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
// is the owner agreeing to share the files that Design calls Shareable, and what their Links lead to.
func (s *Store) AddTag(ctx context.Context, account, design, tag string) error {
	return s.addTag(ctx, account, design, tag, func(*sql.Tx) error { return nil })
}

// Publish adds Public if that shares just the files listed, with just their links. Otherwise it changes nothing and gives ErrOutOfDate. For a design that is public it does nothing.
func (s *Store) Publish(ctx context.Context, account, design string, listed []File) error {
	return s.addTag(ctx, account, design, Public, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+fileColumns(`0`, `''`)+` FROM files f JOIN designs d ON d.id = f.design
			WHERE d.id = ? AND `+publishable("f")+` AND NOT `+withdrawn("f"), design)
		now, err := collect(rows, err, scanFile)
		if err != nil {
			return err
		}
		if len(now) != len(listed) || slices.ContainsFunc(now, func(f File) bool { return !slices.ContainsFunc(listed, f.Same) }) {
			return ErrOutOfDate
		}
		return nil
	})
}

// addTag asks publish before it adds Public to a design that is not public yet.
func (s *Store) addTag(ctx context.Context, account, design, tag string, publish func(*sql.Tx) error) error {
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
			if err := publish(tx); err != nil {
				return err
			}
			if err := grantAll(ctx, tx, design); err != nil {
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

// RemoveTag takes a tag off one of account's own designs. Removing one it lacks does nothing.
func (s *Store) RemoveTag(ctx context.Context, account, design, tag string) error {
	return s.changeTag(ctx, account, design, tag, func(tx *sql.Tx, tag string) error {
		if tag == Public {
			return unpublish(ctx, tx, design)
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM tags WHERE design = ? AND tag = ?`, design, tag)
		return err
	})
}

// grantAll shares what a design has now, and agrees to what that links to, and nothing else. What its owner has
// deleted is not shared, nor what shows that: see withdrawn. A deleted version is then one that others don't see, so
// what holdBack does for those holds here as well, also once the file is removed.
func grantAll(ctx context.Context, tx *sql.Tx, design string) error {
	if err := revoke(ctx, tx, design); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO agreed (design, path)
		SELECT DISTINCT d.id, l.path FROM links l JOIN files f ON f.id = l.file JOIN designs d ON d.id = f.design
		WHERE d.id = ? AND `+publishable("f")+` AND NOT `+withdrawn("f"), design); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO grants (design, sha256, kind)
		SELECT d.id, f.sha256, '' FROM files f JOIN designs d ON d.id = f.design
		WHERE d.id = ? AND `+publishable("f")+` AND NOT `+withdrawn("f")+` ON CONFLICT DO NOTHING`, design)
	return err
}

// unpublish takes Public off a design, and with it all that was shared. Nothing else may take
// it off: a design that is not public has no grants, and nothing is agreed to.
func unpublish(ctx context.Context, tx *sql.Tx, design string) error {
	if err := revoke(ctx, tx, design); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tags WHERE design = ? AND tag = ?`, design, Public); err != nil {
		return err
	}
	// Its folder was held while it was public, and is that of its current version again.
	var was, is string
	err := tx.QueryRowContext(ctx, `SELECT d.folder, coalesce((SELECT f.folder FROM files f
		WHERE f.design = d.id AND f.kind = '`+KindDesign+`' ORDER BY f.rank LIMIT 1), d.folder) FROM designs d WHERE d.id = ?`, design).Scan(&was, &is)
	if err != nil || was == is {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE designs SET folder = ? WHERE id = ?`, is, design); err != nil {
		return err
	}
	return otherFolder(ctx, tx, design)
}

func revoke(ctx context.Context, tx *sql.Tx, design string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM grants WHERE design = ?`, design); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM agreed WHERE design = ?`, design)
	return err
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
