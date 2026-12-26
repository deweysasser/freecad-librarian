package names

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Sharing is a separate question from placement, and uses none of its rules. It is loose on
// purpose: it may hide an export that could have been shared, and must not do the reverse.

// ownerOnly reports whether an export, placed on the design whose Key is chosen, could as
// well belong to another design: one whose words the export begins with, at least as many as
// chosen has. A design's words are read from its name and from each version's stem, since
// Split can leave part of a version in a name.
func ownerOnly(export, chosen string, versions []candidate) bool {
	e := fold(export)
	least := len(definite(fold(chosen)))
	for _, v := range versions {
		if v.name == chosen {
			least = min(least, len(definite(fold(v.stem))))
		}
	}
	for _, v := range versions {
		if v.name == chosen {
			continue
		}
		for _, s := range []string{v.name, v.stem} {
			if d := definite(fold(s)); len(d) > 0 && len(d) >= least && begins(e, d) {
				return true
			}
		}
	}
	return false
}

// word is one run of letters or of digits in a name.
type word struct {
	text     string
	alt      string // a second reading: "bigv" before a number may be "big" and a version
	optional bool   // may be part of a version, so may be passed over
}

var run = regexp.MustCompile(`\p{L}+|\p{Nd}+`)

// fold reduces a name to its words, without case, accents, separators or versions. A version
// is a "v" and the number after it; what may or may not be more of it is marked optional.
func fold(name string) []word {
	s := strings.Map(func(r rune) rune {
		if unicode.IsMark(r) {
			return -1
		}
		return r
	}, norm.NFD.String(strings.ToLower(name)))

	at := run.FindAllStringIndex(s, -1)
	text := func(i int) string { return s[at[i][0]:at[i][1]] }
	gap := func(i int) string { return s[at[i-1][1]:at[i][0]] }
	number := func(i int) bool {
		return i < len(at) && strings.IndexFunc(text(i), unicode.IsDigit) == 0
	}

	var out []word
	for i := 0; i < len(at); i++ {
		t := text(i)
		switch {
		case t == "v" && number(i+1):
			i++
		case strings.HasSuffix(t, "v") && number(i+1) && gap(i+1) == "":
			i++
			out = append(out, word{text: t, alt: strings.TrimSuffix(t, "v")}, word{text: text(i), optional: true})
		default:
			out = append(out, word{text: t})
			continue
		}
		// The rest of 0_4_1, which may also be a number that is part of the name.
		for number(i+1) && (gap(i+1) == "_" || gap(i+1) == ".") {
			i++
			out = append(out, word{text: text(i), optional: true})
		}
		if i+1 < len(at) && gap(i+1) == "" && len(text(i+1)) == 1 { // the b of v4b
			i++
			out = append(out, word{text: text(i), optional: true})
		}
	}
	return out
}

// definite is the words a name certainly has, read as carrying a version where it may.
func definite(words []word) []string {
	var out []string
	for _, w := range words {
		switch {
		case w.optional:
		case w.alt != "":
			out = append(out, w.alt)
		default:
			out = append(out, w.text)
		}
	}
	return out
}

// begins reports whether some reading of e starts with the words d.
func begins(e []word, d []string) bool {
	reached := make([]bool, len(d)+1) // reached[n]: the first n words of d have been read
	reached[0] = true
	for _, w := range e {
		for n := len(d); n >= 0; n-- {
			reached[n] = reached[n] && w.optional ||
				n > 0 && reached[n-1] && (w.text == d[n-1] || w.alt != "" && w.alt == d[n-1])
		}
		if reached[len(d)] {
			return true
		}
	}
	return len(d) == 0
}
