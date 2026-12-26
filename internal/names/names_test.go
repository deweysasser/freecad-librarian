package names

import (
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func version(stem string) Version {
	_, v := Split(stem)
	return v
}

func TestSplit(t *testing.T) {
	for _, c := range []struct{ stem, name, label string }{
		{"Salt Jar v5", "Salt Jar", "v5"},
		{"Lid v0_4_1", "Lid", "v0.4.1"},
		{"Balm v4b", "Balm", "v4b"},
		{"Balm V4B", "Balm", "v4B"},
		{"Rack-v4-Assembly", "Rack-Assembly", "v4"},
		{"Rackv1-Assembly", "Rack-Assembly", "v1"},
		{"Box 2", "Box 2", ""},
		{"Valve", "Valve", ""},
		{" Valve ", "Valve", ""},
		{"Lid v2xy", "Lid v2xy", ""},
		// Unlike the prototype: trailing separators are not part of a name.
		{"Hook-", "Hook", ""},
		{"Hook_ - ", "Hook", ""},
		// The prototype's regexp backs off to a shorter version that ends at a separator.
		{"Lid v4_1xy", "Lid_1xy", "v4"},
		// Only the first version counts.
		{"Lid v2 v3", "Lid v3", "v2"},
		{"v2", "", "v2"},
		{"", "", ""},
	} {
		name, v := Split(c.stem)
		assert.Equal(t, c.name, name, "name of %q", c.stem)
		assert.Equal(t, c.label, v.Label, "label of %q", c.stem)
	}
}

func TestSplitParts(t *testing.T) {
	assert.Equal(t, Version{Nums: []int{0, 4, 1}, Label: "v0.4.1"}, version("Lid v0_4_1"))
	assert.Equal(t, Version{Nums: []int{4}, Letter: 'b', Label: "v4B"}, version("Balm v4B"))
	assert.Equal(t, Version{}, version("Balm"))
}

func TestCompare(t *testing.T) {
	order := []string{"Jar", "Jar v0.4", "Jar v0.4.1", "Jar v1", "Jar v4", "Jar v4.1", "Jar v4b", "Jar v5", "Jar v10"}
	for i, a := range order {
		for j, b := range order {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			assert.Equal(t, want, Compare(version(a), version(b)), "%q against %q", a, b)
		}
	}
}

func TestHugeNumbers(t *testing.T) {
	long := strings.Repeat("9", 400)
	v := version("Jar v" + long)
	assert.Equal(t, []int{math.MaxInt}, v.Nums, "a number too big for an int is capped, not wrapped")
	assert.Equal(t, 1, Compare(v, version("Jar v5")))
	assert.Equal(t, 1, Compare(version("Jar v18446744073709551617"), version("Jar v2")))
	assert.Equal(t, "Jar v1"+strings.Repeat("0", 400), Next("Jar v"+long))
}

func TestNext(t *testing.T) {
	for stem, want := range map[string]string{
		"Salt Jar v5":       "Salt Jar v6",
		"Jar-v5":           "Jar-v6",
		"Lid v0_4_1":       "Lid v0_4_2",
		"Balm v4b":         "Balm v5",
		"Balm v4b_2":       "Balm v5b_2", // "v5_2" would be another design
		"Balm v4b_x":       "Balm v5_x",
		"Rack-v4-Assembly": "Rack-v5-Assembly",
		"Hook":             "Hook v2",
		"Hook-":            "Hook v2",
		"Hook_ - ":         "Hook v2",
		"Hook V9":          "Hook V10",
		"Hook v009":        "Hook v010",
		"Lid v1.9":         "Lid v1.10",
	} {
		assert.Equal(t, want, Next(stem), "after %q", stem)
	}
}

func TestKeyUnicode(t *testing.T) {
	composed, decomposed := "Caf\u00e9 Tray", "CAFE\u0301 tray"
	assert.Equal(t, "caf\u00e9 tray", Key(composed))
	assert.Equal(t, Key(composed), Key(decomposed))
	assert.NotEqual(t, Key("Jar\xff"), Key("Jar\xfe"), "names that are not UTF-8 stay apart")
}

func TestSeparatorStyleKeepsNameAndVersion(t *testing.T) {
	designs := map[string][]Version{}
	for _, stem := range []string{"Jar v5", "Jar-v5"} {
		name, v := Split(stem)
		designs[Key(name)] = append(designs[Key(name)], v)
	}
	assert.Len(t, designs, 1)
	assert.Len(t, designs["jar"], 2)
	assert.Zero(t, Compare(designs["jar"][0], designs["jar"][1]))
}

func FuzzNames(f *testing.F) {
	for _, s := range []string{"", "v", "v1", "Jar v4_1xy", "Jar v99999999999999999999b", "\xff v1-", "-v.1._", "Hook-", "Jar v1\t-", "v0A_00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		name, v := Split(s)
		_ = Key(name)
		nextName, next := Split(Next(s))
		assert.Equal(t, Key(name), Key(nextName), "%q is followed by %q, the same design", s, Next(s))
		if v.Label != "" && v.Nums[len(v.Nums)-1] < math.MaxInt {
			assert.Equal(t, 1, Compare(next, v), "after %q comes %q", s, Next(s))
		}
		MatchExport(Item{Stem: s}, []Item{{Stem: s}, {Stem: "Jar v1"}}, false)
	})
}
