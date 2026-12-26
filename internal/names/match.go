package names

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Item is a file to match: an export or note, or a version of a design.
type Item struct{ ID, Folder, Stem string }

// Match says what an export belongs to: one version, or, when no version will do, a design.
type Match struct {
	DesignStem *Item  // the version the export was made from
	Loose      string // Key of the design, with no version to attach to
	OwnerOnly  bool   // another design is also a plausible home: only the owner may see this
}

// candidate is a version of a design, with its stem and design name as Keys, and the words of
// each for ownerOnly.
type candidate struct {
	item                 Item
	stem, name           string
	versioned            bool
	stemWords, nameWords []string
}

// Matcher matches exports against one library's versions, having read each version's name
// once. It does not change after NewMatcher, so it may be used from several goroutines.
type Matcher struct{ all []candidate }

// NewMatcher prepares to match against versions.
func NewMatcher(versions []Item) *Matcher {
	all := make([]candidate, len(versions))
	for i, item := range versions {
		name, v := Split(item.Stem)
		c := candidate{item: item, stem: Key(item.Stem), name: Key(name), versioned: v.Label != ""}
		c.stemWords, c.nameWords = definite(fold(c.stem)), definite(fold(c.name))
		all[i] = c
	}
	return &Matcher{all}
}

// MatchExport is NewMatcher(versions).Match(e, note), for a single export.
func MatchExport(e Item, versions []Item, note bool) (Match, bool) {
	return NewMatcher(versions).Match(e, note)
}

// Match finds what an export or note belongs to among the library's versions. The
// placement is a best guess, since names alone cannot always tell; OwnerOnly, decided apart
// by ownerOnly, is what keeps a wrong guess from showing a private file, as designs are
// shared one by one.
//
// The export belongs to the version with the longest stem it starts with, followed by nothing
// or a "-": "Salt Jar v5-Lid" is from "Salt Jar v5". Failing that, it is Loose on the design its
// name without the version starts with. A note must match a stem exactly. Among versions
// with the same stem, the first in the export's own folder wins, else the first.
//
// Two things override that guess. A design names an export when the export, with or without
// its version, starts with the design's name and goes no further into the same word. When a
// design with a longer name names it than the one chosen above, the export goes to a version
// it starts with, if that version's stem carries a version or is the longer design's, and
// else is Loose on the longer design. And a version's stem that the export starts with beats
// a design that is named only once the export's version is removed.
func (matcher *Matcher) Match(e Item, note bool) (Match, bool) {
	all := matcher.all
	stem := strings.TrimSuffix(Key(e.Stem), ".gcode") // "x.gcode.3mf" arrives as "x.gcode"
	bare, _ := Split(stem)

	loose := "" // the design the export is Loose on if no stem matches
	owner := "" // the longest design that names the export
	for _, c := range all {
		name := c.name
		if len(name) > len(loose) && (bare == name || startsWith(bare, name)) {
			loose = name
		}
		if len(name) > len(owner) && (extends(stem, name) || extends(bare, name)) {
			owner = name
		}
	}
	// longest picks the accepted version with the longest stem.
	longest := func(accept func(candidate) bool) *candidate {
		var best *candidate
		for i := range all {
			c := &all[i]
			if !accept(*c) {
				continue
			}
			if best == nil || len(c.stem) > len(best.stem) ||
				len(c.stem) == len(best.stem) && best.item.Folder != e.Folder && c.item.Folder == e.Folder {
				best = c
			}
		}
		return best
	}
	on := func(c *candidate) (Match, bool) {
		item := c.item
		return Match{DesignStem: &item, OwnerOnly: ownerOnly(stem, c.name, all)}, true
	}

	found := longest(func(c candidate) bool { return stem == c.stem || !note && startsWith(stem, c.stem) })
	if note {
		if found == nil {
			return Match{}, false
		}
		return on(found)
	}
	chosen := loose
	if found != nil {
		chosen = found.name
	} else if loose == "" {
		return Match{}, false
	}
	if len(owner) > len(chosen) {
		chosen = owner
		if c := longest(func(c candidate) bool { return (c.versioned || c.name == owner) && extends(stem, c.stem) }); c != nil {
			return on(c)
		}
	} else if found != nil {
		return on(found)
	}
	if !extends(stem, chosen) { // named only once the version is removed
		if c := longest(func(c candidate) bool { return c.versioned && extends(stem, c.stem) && !continues(stem[len(c.stem):]) }); c != nil {
			return on(c)
		}
	}
	return Match{Loose: chosen, OwnerOnly: ownerOnly(stem, chosen, all)}, true
}

// startsWith reports whether s is prefix, then "-" and anything, with spaces allowed between.
func startsWith(s, prefix string) bool {
	rest, ok := strings.CutPrefix(s, prefix)
	return ok && strings.HasPrefix(strings.TrimLeftFunc(rest, unicode.IsSpace), "-")
}

// continues reports whether what follows a version is more of its number, as in "v2.1".
func continues(rest string) bool {
	return len(rest) > 1 && (rest[0] == '.' || rest[0] == '_') && rest[1] >= '0' && rest[1] <= '9'
}

// extends reports whether s is prefix, or goes on from it with something other than more of
// the same word: "jar-big_pla" extends "jar-big", and "jar-bigger" does not.
func extends(s, prefix string) bool {
	rest, ok := strings.CutPrefix(s, prefix)
	if !ok || prefix == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
}
