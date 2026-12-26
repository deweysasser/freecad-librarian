package names

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Sharing is a separate question from placement, and uses none of its rules. It is loose on
// purpose: it may hide an export that could have been shared, and must not do the reverse.

// designs holds the words of every design's name and version stems as a trie, so that an
// export is compared with all of them at once, and only as far as some reading still fits.
type designs struct {
	root  node
	least map[string]int // the fewest words a design certainly has, by the Key of its name
}

type node struct {
	next     map[string][]*node // children by each reading of their word
	optional []*node            // children whose word may be left out
	child    map[word]*node
	names    []string // Keys of up to two designs whose words end here: enough to find another
}

// add records that the design called name has these words.
func (d *designs) add(name string, words []word) {
	certain := 0
	at := &d.root
	for _, w := range words {
		if !w.optional {
			certain++
		}
		to := at.child[w]
		if to == nil {
			to = &node{}
			if at.child == nil {
				at.child, at.next = map[word]*node{}, map[string][]*node{}
			}
			at.child[w] = to
			at.next[w.text] = append(at.next[w.text], to)
			if w.alt != "" && w.alt != w.text {
				at.next[w.alt] = append(at.next[w.alt], to)
			}
			if w.optional {
				at.optional = append(at.optional, to)
			}
		}
		at = to
	}
	if len(at.names) < 2 && !slices.Contains(at.names, name) {
		at.names = append(at.names, name)
	}
	if least, ok := d.least[name]; !ok || certain < least {
		d.least[name] = certain
	}
}

// ownerOnly reports whether an export, placed on the design whose Key is chosen, could as
// well belong to another design: one with a reading that some reading of the export begins
// with, of at least as many words as chosen certainly has.
func (d *designs) ownerOnly(export, chosen string) bool {
	need := max(1, d.least[chosen])
	found := false
	// reached maps each node a reading has led to onto the most words it took to get there,
	// counted only up to need.
	reached, next := map[*node]int{}, map[*node]int{}
	var reach func(n *node, count int)
	reach = func(n *node, count int) {
		if found {
			return
		}
		count = min(count, need) // more makes no difference, and would be walked again
		if had, ok := next[n]; ok && had >= count {
			return
		}
		next[n] = count
		if count >= need && slices.ContainsFunc(n.names, func(name string) bool { return name != chosen }) {
			found = true
			return
		}
		for _, o := range n.optional {
			reach(o, count)
		}
	}
	reach(&d.root, 0)
	for _, w := range fold(export, true) {
		reached, next = next, reached
		clear(next)
		for n, count := range reached {
			if w.optional {
				reach(n, count)
			}
			for _, to := range n.next[w.text] {
				reach(to, count+1)
			}
			if w.alt != "" && w.alt != w.text {
				for _, to := range n.next[w.alt] {
					reach(to, count+1)
				}
			}
		}
		if found || len(next) == 0 {
			break
		}
	}
	return found
}

// word is one run of letters or of digits in a name.
// Every reading of a name is compared: each word may be read as text or alt, and an optional
// one may be there or not.
type word struct {
	text     string
	alt      string // a second reading: "bigv" before a number may be "big" and a version
	optional bool   // may be part of a version, so may be passed over
}

var run = regexp.MustCompile(`\p{L}+|\p{Nd}+`)

// fold reduces a name to its words, without case, accents or separators. A "v" with its
// number straight after it is a version, and is left out. Whatever could be read either way
// is optional. An export (loose) may have any number after its version as part of it; in a
// design's name only one joined by "_" or "." is, so that "Nut-v4-2U" does not claim "Nut".
func fold(name string, loose bool) []word {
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
			if gap(i) != "" { // "Type V (1)" may be words, not a version
				out = append(out, word{text: t, optional: true}, word{text: text(i), optional: true})
			}
		case strings.HasSuffix(t, "v") && number(i+1) && gap(i+1) == "":
			i++
			out = append(out, word{text: t, alt: strings.TrimSuffix(t, "v")}, word{text: text(i), optional: true})
		default:
			out = append(out, word{text: t})
			continue
		}
		// The rest of 0_4_1, which may also be a number that is part of the name.
		for number(i+1) && (loose || gap(i+1) == "_" || gap(i+1) == ".") {
			i++
			out = append(out, word{text: text(i), optional: true})
		}
		// The b of v4b, which is not the "v" of another version.
		if i+1 < len(at) && gap(i+1) == "" && len(text(i+1)) == 1 && (text(i+1) != "v" || !number(i+2)) {
			i++
			out = append(out, word{text: text(i), optional: true})
		}
	}
	return out
}
