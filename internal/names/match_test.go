package names

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/unicode/norm"
)

func items(stems ...string) []Item {
	var out []Item
	for _, s := range stems {
		out = append(out, Item{ID: s, Folder: "a", Stem: s})
	}
	return out
}

// MatchExport is NewMatcher(versions).Match(e, note), for a single export.
func MatchExport(e Item, versions []Item, note bool) (Match, bool) {
	return NewMatcher(versions).Match(e, note)
}

func TestMatchExport(t *testing.T) {
	versions := items("Jar", "Jar v5", "Jar-Big", "Clip+ #2 (Bo's) v1", "Caf\u00e9 v1")
	for _, c := range []struct {
		stem      string
		note      bool
		id, loose string
	}{
		{stem: "Jar", id: "Jar"},
		{stem: "JAR V5", id: "Jar v5"},
		{stem: "Jar v5-Lid", id: "Jar v5"},
		{stem: "Jar v5 - Lid", id: "Jar v5"},
		{stem: "Jar-Big-Lid", id: "Jar-Big"}, // the longest stem wins over "Jar"
		{stem: "Jar v5.gcode", id: "Jar v5"}, // Jar v5.gcode.3mf
		{stem: "Jar v5.GCODE", id: "Jar v5"},
		{stem: "Jar v3", loose: "jar"},
		{stem: "Jar v3-Lid", loose: "jar"},
		{stem: "Jar-Big v7", id: "Jar-Big"}, // the unversioned design claims it before "Jar" does
		{stem: "Jar v5", note: true, id: "Jar v5"},
		{stem: "Jar v5-Lid", note: true},
		{stem: "Jar v3", note: true},
		{stem: "Jarred"},
		{stem: "Jarred v5-Lid"},
		{stem: "Jar v5 Lid", loose: ""},
		{stem: "Clip+ #2 (Bo's) v1-x", id: "Clip+ #2 (Bo's) v1"},
		{stem: "Clip+ #2 (Bo's) v9", loose: "clip+ #2 (bo's)"},
		{stem: "Clipp #2 (Bo's) v1"},
		{stem: "Cafe\u0301 v1", id: "Caf\u00e9 v1"},
	} {
		m, ok := MatchExport(Item{Folder: "out", Stem: c.stem}, versions, c.note)
		assert.Equal(t, c.id != "" || c.loose != "", ok, "%q matched", c.stem)
		assert.Equal(t, c.loose, m.Loose, "loose for %q", c.stem)
		id := ""
		if m.DesignStem != nil {
			id = m.DesignStem.ID
		}
		assert.Equal(t, c.id, id, "version for %q", c.stem)
	}
}

func TestMatchExportFolder(t *testing.T) {
	versions := []Item{{"1", "a", "Jar v5"}, {"2", "b", "Jar v5"}, {"3", "c", "Jar v5-Lid"}}
	for folder, want := range map[string]string{"a": "1", "b": "2", "out": "1", "c": "1"} {
		m, ok := MatchExport(Item{Folder: folder, Stem: "Jar v5"}, versions, false)
		assert.True(t, ok)
		assert.Equal(t, want, m.DesignStem.ID, "from folder %q", folder)
	}
	// As in the prototype, the longer stem elsewhere beats a shorter one in the same folder.
	m, _ := MatchExport(Item{Folder: "a", Stem: "Jar v5-Lid"}, versions, false)
	assert.Equal(t, "3", m.DesignStem.ID)
}

func TestMatchExportNameless(t *testing.T) {
	_, ok := MatchExport(Item{Stem: "-x"}, items("v1"), false)
	assert.False(t, ok, "a file named only by its version claims no other exports")
}

func TestMatchExportLoose(t *testing.T) {
	versions := items("Rack v1", "Rack-Tall v1")
	m, ok := MatchExport(Item{Stem: "Rack-Tall v7-Lid"}, versions, false)
	assert.True(t, ok)
	assert.Equal(t, Match{Loose: "rack-tall"}, m, "the longest design name wins")
}

// A design may be public while its neighbour is private, so a stem match gives way to a
// longer design that the export is named for.
func TestMatchExportBetterHome(t *testing.T) {
	for _, c := range []struct {
		versions  []string
		stem      string
		id, loose string
	}{
		{versions: []string{"Jar", "Jar-Big v1"}, stem: "Jar-Big v7", loose: "jar-big"},
		{versions: []string{"Jar", "Jar-Big v1"}, stem: "Jar-Big v7-Lid", loose: "jar-big"},
		{versions: []string{"Jar", "Jar-Big v1"}, stem: "Jar-Big", loose: "jar-big"},
		{versions: []string{"Jar", "Jar-Big v1"}, stem: "Jar-Big-Lid", loose: "jar-big"},
		{versions: []string{"Jar", "Jar-Big", "Jar-Big-Tall v1"}, stem: "Jar-Big-Tall v7", loose: "jar-big-tall"},
		// The version itself exists, or no longer design does.
		{versions: []string{"Jar", "Jar-Big v7"}, stem: "Jar-Big v7-Lid", id: "Jar-Big v7"},
		{versions: []string{"Jar", "Jar-Big v1"}, stem: "Jar-Bigger v7", id: "Jar"},
		{versions: []string{"Jar v5", "Jar-Big v1"}, stem: "Jar v5-Lid", id: "Jar v5"},
		{versions: []string{"Jar"}, stem: "Jar-Big v7", id: "Jar"},
	} {
		m, ok := MatchExport(Item{Folder: "a", Stem: c.stem}, items(c.versions...), false)
		assert.True(t, ok, "%q among %q", c.stem, c.versions)
		assert.Equal(t, c.loose, m.Loose, "loose for %q among %q", c.stem, c.versions)
		id := ""
		if m.DesignStem != nil {
			id = m.DesignStem.ID
		}
		assert.Equal(t, c.id, id, "version for %q among %q", c.stem, c.versions)
	}
}

func TestMatchExportLongerDesignNamesIt(t *testing.T) {
	stems := []string{
		"Jar-Big v1 Lid", "Jar-Big v1_Lid", "Jar-Big v1 (1)", "Jar-Big v1(1)", "Jar-Big_PLA.gcode",
		"Jar-Big (1)", "Jar-Big.v1", "Jar-Big v7.1mm", "Jar-Big v7+Lid",
	}
	versioned := map[string]bool{"Jar-Big v1 Lid": true, "Jar-Big v1_Lid": true, "Jar-Big v1 (1)": true, "Jar-Big v1(1)": true}
	for _, stem := range stems {
		m, ok := MatchExport(Item{Stem: stem}, items("Jar", "Jar-Big v1"), false)
		assert.True(t, ok, stem)
		if versioned[stem] {
			if assert.NotNil(t, m.DesignStem, stem) {
				assert.Equal(t, "Jar-Big v1", m.DesignStem.ID, stem)
			}
		} else {
			assert.Equal(t, Match{Loose: "jar-big"}, m, stem)
		}
		assert.False(t, m.OwnerOnly, stem)

		m, ok = MatchExport(Item{Stem: stem}, items("Jar", "Jar-Big"), false)
		assert.True(t, ok, stem)
		if assert.NotNil(t, m.DesignStem, stem) {
			assert.Equal(t, "Jar-Big", m.DesignStem.ID, stem)
		}
	}
}

func TestMatchExportOwnerOnly(t *testing.T) {
	for _, c := range []struct {
		versions []string
		stem, id string
		note     bool
		only     bool
	}{
		{versions: []string{"Jar v5", "Jar-Lid v1"}, stem: "Jar v5-Lid", id: "Jar v5", only: true},
		{versions: []string{"Jar v5", "Jar-Big v1"}, stem: "Jar v5-Big", id: "Jar v5", only: true},
		{versions: []string{"Jar v5", "Jar-Big v1"}, stem: "Jar v5-Lid", id: "Jar v5"},
		{versions: []string{"Jar", "Jar-Big v1"}, stem: "Jar-Bigger v7", id: "Jar"},
		{versions: []string{"Jar v5", "Jar v1 v5"}, stem: "Jar v5", id: "Jar v5", note: true, only: true},
	} {
		m, ok := MatchExport(Item{Stem: c.stem}, items(c.versions...), c.note)
		assert.True(t, ok, "%q among %q", c.stem, c.versions)
		if assert.NotNil(t, m.DesignStem, "%q among %q", c.stem, c.versions) {
			assert.Equal(t, c.id, m.DesignStem.ID, "%q among %q", c.stem, c.versions)
		}
		assert.Equal(t, c.only, m.OwnerOnly, "%q among %q", c.stem, c.versions)
	}
}

// The names from both review findings, and the other cases sharing turns on.
func TestMatchExportShared(t *testing.T) {
	for _, c := range []struct {
		versions  []string
		stem      string
		id, loose string
		only      bool
	}{
		{versions: []string{"Jar", "Jar-Bigv1"}, stem: "Jar-Bigv1(1)", id: "Jar", only: true},
		{versions: []string{"Jar", "Jar-Bigv1"}, stem: "Jar-Bigv7(1)", id: "Jar", only: true},
		{versions: []string{"Jar v5", "Jar Lid v1"}, stem: "Jar v5 Lid", id: "Jar v5", only: true},
		{versions: []string{"Jar v5", "Jar_Lid v1"}, stem: "Jar v5_Lid", id: "Jar v5", only: true},
		{versions: []string{"Jar", "Jar Big v1"}, stem: "Jar-Big", id: "Jar", only: true},
		{versions: []string{"Jar", "Jar-Big v1"}, stem: "Jar - Big v7", id: "Jar", only: true},
		{versions: []string{"Box v3", "Box Lid v1"}, stem: "Box-Lid", loose: "box", only: true},
		{versions: []string{"Jar v5", "Jar-Big Lid v1"}, stem: "Jar v5-Big_Lid", id: "Jar v5", only: true},
		{versions: []string{"Caf\u00e9", "Cafe-Big"}, stem: "Caf\u00e9-Big", id: "Caf\u00e9", only: true},
		{versions: []string{"Jar v1 v5", "Jar v5"}, stem: "Jar v5", id: "Jar v5", only: true},
		{versions: []string{"Box v2", "Box 10"}, stem: "Box v2 10", id: "Box v2", only: true},
		{versions: []string{"Rev", "Re"}, stem: "Rev2", loose: "re", only: true},
		{versions: []string{"v2", "Jar"}, stem: "v2-Jar", id: "v2", only: true},
		// A number set off from the version is part of the name: "Nut-2U" claims nothing of "Nut".
		{versions: []string{"Nut-v3", "Nut-v4-2U"}, stem: "Nut-v3-Body", id: "Nut-v3"},
		// "v2.1" is another version than "v2", not "v2" and more.
		{versions: []string{"Spikes-v2", "Spikes-small v1"}, stem: "Spikes-v2.1-small", loose: "spikes-small"},
		// What could be a version could be words, on either side.
		{versions: []string{"Jar", "Jar Rev2"}, stem: "Jar-Rev-2", id: "Jar", only: true},
		{versions: []string{"Jar", "Jar Rev 2"}, stem: "Jar-Rev2", id: "Jar", only: true},
		{versions: []string{"Jar", "Jar v4_10 Lid"}, stem: "Jar-10-Lid", id: "Jar", only: true},
		{versions: []string{"Jar", "Jar Lid"}, stem: "Jar-v4-10-Lid", id: "Jar", only: true},
		{versions: []string{"Jar", "Jar 10 Lid"}, stem: "Jar-v4 10-Lid", id: "Jar", only: true},
		{versions: []string{"Stand", "Stand Type V"}, stem: "Stand-Type-V (1)", id: "Stand", only: true},
		{versions: []string{"Clamp", "Clamp_V"}, stem: "Clamp-V (2)", id: "Clamp", only: true},
		// The chosen design counts the fewest words it certainly has, over all its readings.
		{versions: []string{"v12_4_1.Rev", "Rev"}, stem: "v12_4_1.Rev", id: "v12_4_1.Rev", only: true},
		{versions: []string{"V 2 Jar", "Jar"}, stem: "V 2 Jar", id: "V 2 Jar", only: true},
		// The "v" of a second version is not the letter suffix of the first.
		{versions: []string{"Box", "v5.2-Box-Rev 2-Lid"}, stem: "Box-Rev2v1b-Lid", id: "Box", only: true},
		// A version is not part of a name: "Box 2" does not claim version 2 of "Box".
		{versions: []string{"Box v2", "Box 2"}, stem: "Box v2", id: "Box v2"},
		{versions: []string{"Jar", "Jar-Big"}, stem: "Jar-Big", id: "Jar-Big"},
		{versions: []string{"Jar v5", "Jar-Big v1"}, stem: "Jar v5b-Lid", loose: "jar"},
	} {
		m, ok := MatchExport(Item{Stem: c.stem}, items(c.versions...), false)
		assert.True(t, ok, "%q among %q", c.stem, c.versions)
		id := ""
		if m.DesignStem != nil {
			id = m.DesignStem.ID
		}
		assert.Equal(t, c.id, id, "%q among %q", c.stem, c.versions)
		assert.Equal(t, c.loose, m.Loose, "%q among %q", c.stem, c.versions)
		assert.Equal(t, c.only, m.OwnerOnly, "%q among %q", c.stem, c.versions)
	}
}

// A long name of many numbers must not take long to compare.
func TestMatchExportManyNumbers(t *testing.T) {
	long := "Jar v" + strings.Repeat("1_", 120) + "x"
	_, ok := MatchExport(Item{Stem: "Jar-" + long}, items("Jar", "Jar "+strings.Repeat("1 ", 60)), false)
	assert.True(t, ok)
}

// The promise: an export placed on a design it did not come from is the owner's only. The
// test knows which design it built each export from. The one exception, which names cannot
// settle: a part's suffix that completes the name of a longer design puts the export there.
func TestMatchExportNeverSharesAnother(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	words := func() []string {
		out := []string{pick("Jar", "Box", "Rev", "Caf\u00e9", "Cr\u00e8me")}
		for range r.IntN(3) {
			out = append(out, pick("Big", "Lid", "left", "Caf\u00e9", "Cr\u00e8me", "Jar", "Rev", "Rev2", "M", "V"))
		}
		return out
	}
	plain := strings.NewReplacer("\u00e9", "e", "\u00e8", "e")
	// spell writes a name's words with any separators, accents and perhaps a version, which
	// ends in one of the given ways.
	spell := func(words []string, ends ...string) string {
		at := -1
		if r.IntN(3) > 0 {
			at = r.IntN(len(words) + 1)
			if rev := slices.Index(words, "Rev2"); rev >= 0 && r.IntN(2) == 0 {
				at = rev + 1 // "Rev2v1b" has two that could be the version
			}
		}
		version := "v" + pick("1", "5", "12") + pick(ends...)
		out := ""
		for i := 0; i <= len(words); i++ {
			if i == at {
				if out != "" {
					out += pick("", " ", "_", "-", " - ", ".")
				}
				out += version
			}
			if i < len(words) {
				if out != "" {
					out += pick(" ", "_", "-", " - ", ".")
				}
				word := words[i]
				if word == "Rev2" {
					word = pick("Rev2", "Rev 2", "Rev-2")
				}
				out += pick(word, plain.Replace(word), norm.NFD.String(word))
			}
		}
		return out
	}

	ends := []string{"", "", "b", ".2", "_4_1"}
	// In a design's name these would be numbers that are part of it.
	exportEnds := append([]string{"-4-1", " 4 1"}, ends...)
	matched, elsewhere, only, parts := 0, 0, 0, 0
	for range 200000 {
		var designs [][]string
		for range 2 + r.IntN(3) {
			d := words()
			if len(designs) > 0 && r.IntN(2) == 0 { // a neighbour of an earlier one
				d = append(slices.Clone(designs[r.IntN(len(designs))]), pick("Big", "Lid", "left", "V", "Rev2"))
			}
			designs = append(designs, d)
		}
		var versions []Item
		for _, d := range designs {
			versions = append(versions, Item{ID: strconv.Itoa(len(versions)), Stem: spell(d, ends...)})
		}
		from := r.IntN(len(designs))
		e := spell(designs[from], exportEnds...)
		if r.IntN(2) == 0 { // often spelled just as the version was
			e = versions[from].Stem
		}
		part := pick("", "", "", "-Lid", "-left")
		e += part + pick("", "", " (1)", "(2)")
		m, ok := MatchExport(Item{Stem: e}, versions, false)
		if !ok {
			continue
		}
		matched++
		if m.OwnerOnly {
			only++
		}
		on := m.Loose
		if m.DesignStem != nil {
			n, _ := Split(m.DesignStem.Stem)
			on = Key(n)
		}
		if source, _ := Split(versions[from].Stem); Key(source) != on {
			elsewhere++
			longer := slices.ContainsFunc(versions, func(v Item) bool {
				n, _ := Split(v.Stem)
				i, _ := strconv.Atoi(v.ID)
				return Key(n) == on && len(designs[i]) > len(designs[from])
			})
			if part != "" && longer && !m.OwnerOnly {
				parts++
				continue
			}
			require.True(t, m.OwnerOnly, "%q from %q among %q is shared with %q", e, versions[from].Stem, versions, on)
		}
	}
	t.Logf("matched %d, placed elsewhere %d, owner only %d, parts shown on a longer design %d", matched, elsewhere, only, parts)
	assert.Greater(t, elsewhere, 1000)
	assert.Less(t, only, matched)
}

// claims is the sharing rule read out as it stands: in some reading of both, d is a
// beginning of e, with need words or more, n of which were matched already. The map
// holds the questions already answered with no, as long names ask them over and over.
func claims(e, d []word, n, need int, no map[[3]int]bool) bool {
	if len(d) == 0 {
		return n >= need
	}
	question := [3]int{len(e), len(d), n}
	if no[question] {
		return false
	}
	yes := d[0].optional && claims(e, d[1:], n, need, no) ||
		len(e) > 0 && e[0].optional && claims(e[1:], d, n, need, no) ||
		len(e) > 0 && e[0].same(d[0]) && claims(e[1:], d[1:], n+1, need, no)
	no[question] = !yes
	return yes
}

// Sharing answers as the plain rule does, and hides more only when a limit was met.
func TestOwnerOnlyAgainstRule(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	parts := []string{"a", "b", "av", "v", "1", "2", "v1", "v2", "av1", "b2", "v1b", "v1_2", "v1-2", "v 1"}
	seps := []string{" ", "-", "_", ".", ""}
	name := func(length int) string {
		s := ""
		for i := range 1 + r.IntN(length) {
			if i > 0 {
				s += seps[r.IntN(len(seps))]
			}
			s += parts[r.IntN(len(parts))]
		}
		return s
	}
	hidden, shared, doubt := 0, 0, 0
	for i := range 30000 {
		length := 5
		if i%4 == 0 {
			length = 14 // often too many words to keep
		}
		first := name(length)
		var stems []string
		for range 2 + r.IntN(4) {
			s := name(length)
			if r.IntN(2) == 0 { // agreeing for longer
				s = first + seps[r.IntN(len(seps))] + s
			}
			stems = append(stems, s)
		}
		export := first + seps[r.IntN(len(seps))] + name(length)
		m := NewMatcher(items(stems...))
		design := func(stem string) string { n, _ := Split(stem); return Key(n) }
		chosen := design(stems[0])

		e := fold(Key(export), true)
		cut := len(e) > maxWords
		need := len(e) + 1000
		type reading struct {
			name  string
			words []word
		}
		var readings []reading
		for _, s := range stems {
			for _, spelled := range []string{design(s), Key(s)} {
				words := fold(spelled, false)
				cut = cut || len(words) > maxWords
				readings = append(readings, reading{design(s), words})
				if design(s) == chosen {
					certain := 0
					for _, w := range words {
						if !w.optional {
							certain++
						}
					}
					need = min(need, certain)
				}
			}
		}
		want := slices.ContainsFunc(readings, func(d reading) bool {
			return d.name != chosen && claims(e, d.words, 0, max(1, need), map[[3]int]bool{})
		})
		got := m.shared.ownerOnly(Key(export), chosen)
		switch {
		case got && !want:
			require.True(t, cut, "%q on %q among %q is hidden for no reason", export, chosen, stems)
			doubt++
		case got:
			hidden++
		default:
			require.False(t, want, "%q on %q among %q is shared", export, chosen, stems)
			shared++
		}
	}
	t.Logf("hidden %d, shared %d, hidden only for a limit %d", hidden, shared, doubt)
	for _, n := range []int{hidden, shared, doubt} {
		assert.Greater(t, n, 500)
	}
}

// Past a limit, the answer is that the export may be another's.
func TestOwnerOnlyLimits(t *testing.T) {
	ones := strings.Repeat("_1", 20)
	for name, c := range map[string]struct {
		versions []string
		stem     string
		only     bool
	}{
		"a cut design may go on as the export does":   {[]string{"Jar", "Jar v 1" + ones + " Lid"}, "Jar-1", true},
		"a cut design may begin with any word":        {[]string{"Jar", "v 1" + ones + " Jar"}, "Jar", true},
		"a cut export may go on as the design does":   {[]string{"v2", "Jar Lid"}, "v2-1" + ones + "-Jar-Lid", true},
		"a cut export that differs before that":       {[]string{"Jar", "Jar Lid"}, "Jar-Big" + strings.Repeat(" a", 20), false},
		"a cut design counts for more than its words": {[]string{"Jar" + strings.Repeat(" a", 15), "Jar v 1 " + strings.Repeat(" a", 17)}, "Jar" + strings.Repeat(" a", 15) + "-a-a-a", true},
	} {
		m, ok := MatchExport(Item{Stem: c.stem}, items(c.versions...), false)
		assert.True(t, ok, name)
		assert.Equal(t, c.only, m.OwnerOnly, name)
	}

	var many []string
	for i := range maxCompared - 1 {
		many = append(many, "Jar Lid "+strconv.Itoa(i))
	}
	m, _ := MatchExport(Item{Stem: "Jar-Big"}, items(append(many, "Jar")...), false)
	assert.False(t, m.OwnerOnly, "as many designs as may be compared")
	m, _ = MatchExport(Item{Stem: "Jar-Big"}, items(append(many, "Jar", "Jar Lid")...), false)
	assert.True(t, m.OwnerOnly, "one more")
}

// One Matcher, asked many things, answers each as a fresh match would.
func TestMatcher(t *testing.T) {
	parts := []string{"Jar", "-Big", " Lid", "_", " v1", "v5b", ".2", "-", " (1)", "Caf\u00e9"}
	r := rand.New(rand.NewPCG(3, 4))
	name := func() string {
		s := parts[r.IntN(len(parts))]
		for range r.IntN(4) {
			s += parts[r.IntN(len(parts))]
		}
		return s
	}
	for range 200 {
		var versions []Item
		for i := range 1 + r.IntN(5) {
			versions = append(versions, Item{ID: strconv.Itoa(i), Folder: []string{"a", "b"}[r.IntN(2)], Stem: name()})
		}
		m := NewMatcher(versions)
		for range 50 {
			e, note := Item{Folder: "a", Stem: name()}, r.IntN(5) == 0
			want, wantOK := MatchExport(e, versions, note)
			got, ok := m.Match(e, note)
			require.Equal(t, wantOK, ok, "%q among %q", e.Stem, versions)
			require.Equal(t, want, got, "%q among %q", e.Stem, versions)
		}
	}
}
