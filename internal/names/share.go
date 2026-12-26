package names

import (
	"fmt"
	"hash/maphash"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Sharing is a separate question from placement, and uses none of its rules. It is loose on
// purpose: it may hide an export that could have been shared, and must not do the reverse.

// Names are untrusted, so what one may cost is fixed: a design keeps maxWords words of each
// distinct reading of its name, and an export is compared with at most maxCompared of them.
// Whatever a limit leaves out counts as a doubt.
const (
	maxWords    = 16
	maxCompared = 2000
)

// designs holds the words of every design's name and version stems.
type designs struct {
	starting map[uint64][]*design // by each word that a reading can begin with, or 0 for any word
	least    map[string]int       // the fewest words a design certainly has, by the Key of its name
}

type design struct {
	name  string // Key
	words []word
	cut   bool // there were more words
}

// add records that the design called name has these words, unless seen says it already did:
// the versions of a design mostly read alike.
func (d *designs) add(name string, words []word, seen map[string]bool) {
	kept, cut := cutWords(words)
	id := fmt.Sprint(kept, cut, name)
	if seen[id] {
		return
	}
	seen[id] = true
	certain := 0
	for _, w := range kept {
		if !w.optional {
			certain++
		}
	}
	if least, ok := d.least[name]; !ok || certain < least {
		d.least[name] = certain
	}
	added := &design{name, slices.Clone(kept), cut} // a clone, to let go of the rest
	first, _ := firstWords(kept, cut)
	for _, text := range first {
		d.starting[text] = append(d.starting[text], added)
	}
}

// ownerOnly reports whether an export, placed on the design whose Key is chosen, could as
// well belong to another design: one with a reading that some reading of the export begins
// with, of at least as many words as chosen certainly has.
func (d *designs) ownerOnly(export, chosen string) bool {
	words, cut := cutWords(fold(export, true))
	first, anything := firstWords(words, cut)
	if anything {
		return true
	}
	compared := 0
	for _, text := range append(first, 0) {
		compared += len(d.starting[text])
	}
	if compared > maxCompared {
		return true
	}
	need := max(1, d.least[chosen])
	for _, text := range append(first, 0) {
		for _, other := range d.starting[text] {
			if other.name != chosen && other.begins(words, cut, need) {
				return true
			}
		}
	}
	return false
}

// begins reports whether an export's words begin with the design's, need or more of them,
// in any reading of both. When either was cut, it is enough that what is left agrees.
func (d *design) begins(export []word, cut bool, need int) bool {
	// most[i] is for the design's first i words: 0 if they cannot be the export's words so
	// far, else one more than the most words that were in both.
	most := [maxWords + 1]int{1}
	for i, w := range d.words {
		if w.optional {
			most[i+1] = most[i]
		}
	}
	end := &most[len(d.words)]
	if d.cut && *end > 0 {
		return true
	}
	for _, e := range export {
		before := most[0] // most[i] as it was without e
		if !e.optional {
			most[0] = 0
		}
		alive := most[0]
		for i, w := range d.words {
			now := 0
			if e.optional {
				now = most[i+1]
			}
			if before > 0 && e.same(w) {
				now = max(now, before+1)
			}
			if w.optional {
				now = max(now, most[i])
			}
			before, most[i+1] = most[i+1], now
			alive |= now
		}
		if *end > need || d.cut && *end > 0 {
			return true
		}
		if alive == 0 {
			return false
		}
	}
	return cut
}

// cutWords is the words to keep of a name, and whether there were more.
func cutWords(words []word) ([]word, bool) {
	return words[:min(len(words), maxWords)], len(words) > maxWords
}

// firstWords is every word that a reading of a name can begin with. If that could also be a
// word that was cut, anything is true, and the list ends with 0.
func firstWords(words []word, cut bool) (first []uint64, anything bool) {
	add := func(text uint64) {
		if !slices.Contains(first, text) {
			first = append(first, text)
		}
	}
	for _, w := range words {
		add(w.text)
		add(w.alt)
		if !w.optional {
			return first, false
		}
	}
	if cut {
		add(0)
	}
	return first, cut
}

// word is one run of letters or of digits in a name.
// Every reading of a name is compared: each word may be read as text or alt, and an optional
// one may be there or not. Only hashes are kept, which are small and quick to compare. Their
// seed is random, so nobody can choose two words with the same one.
type word struct {
	text     uint64
	alt      uint64 // a second reading, or text again: "bigv" before a number may be "big" and a version
	optional bool   // may be part of a version, so may be passed over
}

var seed = maphash.MakeSeed()

func newWord(text, alt string, optional bool) word {
	return word{maphash.String(seed, text), maphash.String(seed, alt), optional}
}

func (w word) same(o word) bool {
	return w.text == o.text || w.text == o.alt || w.alt == o.text || w.alt == o.alt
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
				out = append(out, newWord(t, t, true), newWord(text(i), text(i), true))
			}
		case strings.HasSuffix(t, "v") && number(i+1) && gap(i+1) == "":
			i++
			out = append(out, newWord(t, strings.TrimSuffix(t, "v"), false), newWord(text(i), text(i), true))
		default:
			out = append(out, newWord(t, t, false))
			continue
		}
		// The rest of 0_4_1, which may also be a number that is part of the name.
		for number(i+1) && (loose || gap(i+1) == "_" || gap(i+1) == ".") {
			i++
			out = append(out, newWord(text(i), text(i), true))
		}
		// The b of v4b, which is not the "v" of another version.
		if i+1 < len(at) && gap(i+1) == "" && len(text(i+1)) == 1 && (text(i+1) != "v" || !number(i+2)) {
			i++
			out = append(out, newWord(text(i), text(i), true))
		}
	}
	return out
}
