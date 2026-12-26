// Package names groups files into designs and versions by their names alone. A name is a
// file's name without its extension, its "stem". Every input is untrusted.
package names

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Version is the version a file name carries. The zero Version is a name without one.
type Version struct {
	Nums   []int  // 0, 4, 1 for v0_4_1; a number too big for an int is capped
	Letter byte   // 'b' for v4b, in lower case
	Label  string // "v0.4.1", "" if none
}

// marker finds the first version in a name. It takes the separators before the version with
// it, but not the one that must follow.
var marker = regexp.MustCompile(`[ _-]*[vV]([0-9]+(?:[_.][0-9]+)*)([A-Za-z]?)(?:$|[ _-])`)

// Split takes the version out of a stem: "Salt Jar v5" is version 5 of "Salt Jar". A name
// without a version loses any trailing separators, so "Hook-" and "Hook v2" are one design.
func Split(stem string) (name string, v Version) {
	stem, m := find(stem)
	if m == nil {
		return stem, v
	}
	digits, letter := stem[m[2]:m[3]], stem[m[4]:m[5]]
	for _, d := range strings.FieldsFunc(digits, func(r rune) bool { return r == '_' || r == '.' }) {
		n, _ := strconv.Atoi(d) // out of range gives the largest int
		v.Nums = append(v.Nums, n)
	}
	if letter != "" {
		v.Letter = byte(unicode.ToLower(rune(letter[0])))
	}
	v.Label = "v" + strings.ReplaceAll(digits, "_", ".") + letter
	return strings.TrimSpace(stem[:m[0]] + stem[m[5]:]), v
}

// find trims a stem and locates its version. Without one, trailing separators go too, which
// can bring a version to the end of the stem, where it counts.
func find(stem string) (string, []int) {
	stem = strings.TrimSpace(stem)
	if m := marker.FindStringSubmatchIndex(stem); m != nil {
		return stem, m
	}
	stem = strings.TrimRightFunc(stem, func(r rune) bool { return r == '-' || r == '_' || unicode.IsSpace(r) })
	return stem, marker.FindStringSubmatchIndex(stem)
}

// Compare orders versions, oldest first. No version sorts first, and level with v0.
func Compare(a, b Version) int {
	return slices.Compare(a.parts(), b.parts())
}

// parts is the prototype's ordering key: the numbers, then the letter as one more of them.
func (v Version) parts() []int {
	p := slices.Clone(v.Nums)
	if p == nil {
		p = []int{0}
	}
	if v.Letter != 0 {
		p = append(p, int(v.Letter))
	}
	return p
}

// Key is what makes two names the same design: NFC and lower case. A name that is not UTF-8
// is left alone, since changing its case would merge names that differ.
func Key(name string) string {
	if !utf8.ValidString(name) {
		return name
	}
	return norm.NFC.String(strings.ToLower(norm.NFC.String(name)))
}

// Next is the stem for the version after this one, written the same way.
func Next(stem string) string {
	stem, m := find(stem)
	if m == nil {
		return stem + " v2"
	}
	last := m[2] + strings.LastIndexAny(stem[m[2]:m[3]], "_.") + 1
	rest := stem[m[5]:]
	// The letter is dropped, unless digits after a "_" would then join the version.
	if len(rest) > 1 && rest[0] == '_' && rest[1] >= '0' && rest[1] <= '9' {
		rest = stem[m[4]:]
	}
	return stem[:last] + increment(stem[last:m[3]]) + rest
}

// increment adds one to a string of digits of any length, keeping leading zeros.
func increment(digits string) string {
	d := []byte(digits)
	for i := len(d) - 1; i >= 0; i-- {
		if d[i] != '9' {
			d[i]++
			return string(d)
		}
		d[i] = '0'
	}
	return "1" + string(d)
}
