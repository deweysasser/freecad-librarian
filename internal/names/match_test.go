package names

import (
	"testing"

	"github.com/stretchr/testify/assert"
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
		{stem: "Jar-Big v7", loose: "jar-big"},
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
		{versions: []string{"Jar v5", "Jar-Big v1"}, stem: "Jar v5-Big", loose: "jar-big"},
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
