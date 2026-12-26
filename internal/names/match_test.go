package names

import (
	"math/rand/v2"
	"regexp"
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

// ownerOnly is the rule written a second way: a design with a longer name than the chosen
// one also names the export.
func ownerOnly(e, chosen string, versions []Item) bool {
	stem := strings.TrimSuffix(Key(e), ".gcode")
	bare, _ := Split(stem)
	for _, v := range versions {
		n, _ := Split(v.Stem)
		if n = Key(n); len(n) <= len(chosen) {
			continue
		}
		re := regexp.MustCompile(`^` + regexp.QuoteMeta(n) + `($|[^\p{L}\p{Nd}\p{M}])`)
		if re.MatchString(stem) || re.MatchString(Key(bare)) {
			return true
		}
	}
	return false
}

// Any export of any library is on the longest design that names it, or is the owner's only.
func TestMatchExportOwnerOnlyProperty(t *testing.T) {
	parts := []string{"Jar", "-Big", "-Lid", "ger", " v1", " v5", "-v2", "_", " ", "-", ".", "(1)", "+", "2", "\u0301"}
	r := rand.New(rand.NewPCG(1, 2))
	name := func() string {
		s := "Jar"
		for range r.IntN(5) {
			s += parts[r.IntN(len(parts))]
		}
		return s
	}
	matched, only := 0, 0
	for range 20000 {
		var versions []Item
		for range 1 + r.IntN(4) {
			versions = append(versions, items(name())...)
		}
		e, note := name(), r.IntN(10) == 0
		if r.IntN(2) == 0 { // an export named after one of the versions, with more on the end
			e = versions[r.IntN(len(versions))].Stem
			for range r.IntN(3) {
				e += parts[r.IntN(len(parts))]
			}
		}
		if r.IntN(2) == 0 { // and a design that the export, less its version, is named for
			bare, _ := Split(e)
			versions = append(versions, items(bare+" v1")...)
		}
		m, ok := MatchExport(Item{Stem: e}, versions, note)
		if !ok {
			continue
		}
		chosen := m.Loose
		if m.DesignStem != nil {
			n, _ := Split(m.DesignStem.Stem)
			chosen = Key(n)
		}
		matched++
		if m.OwnerOnly {
			only++
		}
		require.Equal(t, ownerOnly(e, chosen, versions), m.OwnerOnly, "%q among %q chose %q", e, versions, chosen)
	}
	t.Logf("matched %d, owner only %d", matched, only)
	assert.Greater(t, matched, 1000)
	assert.Greater(t, only, 100)
}
