package names

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func items(stems ...string) []Item {
	var out []Item
	for _, s := range stems {
		out = append(out, Item{ID: s, Folder: "a", Stem: s})
	}
	return out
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
// test knows which design it built each export from.
func TestMatchExportNeverSharesAnother(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	pick := func(s ...string) string { return s[r.IntN(len(s))] }
	words := func() []string {
		out := []string{pick("Jar", "Box", "Rev", "Caf\u00e9")}
		for range r.IntN(3) {
			out = append(out, pick("Big", "Lid", "Caf\u00e9", "Jar", "Rev", "M"))
		}
		return out
	}
	// spell writes a name's words with any separators, accents and perhaps a version.
	spell := func(words []string) string {
		at := -1
		if r.IntN(3) > 0 {
			at = r.IntN(len(words) + 1)
		}
		version := "v" + pick("1", "5", "12") + pick("", "", "b", ".2", "_4_1")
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
				out += pick(words[i], strings.ReplaceAll(words[i], "\u00e9", "e"), strings.ReplaceAll(words[i], "\u00e9", "e\u0301"))
			}
		}
		return out
	}

	matched, elsewhere, only := 0, 0, 0
	for range 100000 {
		var designs [][]string
		for range 2 + r.IntN(3) {
			d := words()
			if len(designs) > 0 && r.IntN(2) == 0 { // a neighbour of an earlier one
				d = append(slices.Clone(designs[r.IntN(len(designs))]), pick("Big", "Lid"))
			}
			designs = append(designs, d)
		}
		var versions []Item
		for _, d := range designs {
			versions = append(versions, items(spell(d))...)
		}
		from := r.IntN(len(designs))
		e := spell(designs[from])
		if r.IntN(2) == 0 { // often spelled just as the version was
			e = versions[from].Stem
		}
		e += pick("", "", " (1)", "(2)")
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
			require.True(t, m.OwnerOnly, "%q from %q among %q is shared with %q", e, versions[from].Stem, versions, on)
		}
	}
	t.Logf("matched %d, placed elsewhere %d, owner only %d", matched, elsewhere, only)
	assert.Greater(t, elsewhere, 1000)
	assert.Less(t, only, matched)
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
