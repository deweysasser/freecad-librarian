package names

import (
	"strings"
	"unicode"
)

// Item is a file to match: an export or note, or a version of a design.
type Item struct{ ID, Folder, Stem string }

// Match says what an export belongs to: one version, or, when no version will do, a design.
type Match struct {
	DesignStem *Item  // the version the export was made from
	Loose      string // Key of the design, with no version to attach to
}

// MatchExport finds what an export or note belongs to among one library's versions. The
// export belongs to the version with the longest stem it starts with, followed by nothing or
// a "-": "Salt Jar v5-Lid" is from "Salt Jar v5". Among versions with that stem, the first in
// the export's own folder wins, else the first. A note must match a stem exactly.
//
// That version is passed over, for Loose, when the export without its version is named for a
// design with a longer name: "Jar-Big v7" is Jar-Big's even if only an unversioned "Jar" has a
// matching stem. Designs are shared one by one, so a wrong owner could show a private file.
func MatchExport(e Item, versions []Item, note bool) (Match, bool) {
	stem := strings.TrimSuffix(Key(e.Stem), ".gcode") // "x.gcode.3mf" arrives as "x.gcode"

	var best *Item
	bestLen := -1
	for i := range versions {
		v := &versions[i]
		s := Key(v.Stem)
		if !(stem == s || !note && startsWith(stem, s)) {
			continue
		}
		if len(s) > bestLen || len(s) == bestLen && best.Folder != e.Folder && v.Folder == e.Folder {
			best, bestLen = v, len(s)
		}
	}
	if note {
		if best == nil {
			return Match{}, false
		}
		found := *best
		return Match{DesignStem: &found}, true
	}

	// The longest design that the export is named for, whatever its version.
	name, _ := Split(stem)
	loose := ""
	for _, v := range versions {
		n, _ := Split(v.Stem)
		if n = Key(n); len(n) > len(loose) && (name == n || startsWith(name, n)) {
			loose = n
		}
	}
	if best != nil {
		if n, _ := Split(best.Stem); len(loose) <= len(Key(n)) {
			found := *best
			return Match{DesignStem: &found}, true
		}
	}
	return Match{Loose: loose}, loose != ""
}

// startsWith reports whether s is prefix, then "-" and anything, with spaces allowed between.
func startsWith(s, prefix string) bool {
	rest, ok := strings.CutPrefix(s, prefix)
	return ok && strings.HasPrefix(strings.TrimLeftFunc(rest, unicode.IsSpace), "-")
}
