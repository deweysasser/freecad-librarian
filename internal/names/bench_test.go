package names

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// shape is a library of any size, with as many exports. Names are cut at 255 bytes, the most
// a file system allows.
type shape struct {
	name           string
	design, export func(i int) string
}

func numbered(format string) func(int) string {
	return func(i int) string {
		s := fmt.Sprintf(format, i)
		return s[:min(len(s), 255)]
	}
}

// group is a word that a thousand names in a row share.
func group(i int) string { return "g" + string(rune('a'+i/1000%26)) }

var (
	as    = strings.Repeat(" a", 115)
	ones  = strings.Repeat("_1", 112)
	mixed = strings.Repeat("a1", 125)
)

var shapes = []shape{
	{"Typical", // twenty kinds of thing
		func(i int) string { return fmt.Sprintf("%s Tray %d Holder v%d", group(i), i/3, i%3+1) },
		func(i int) string { return fmt.Sprintf("%s Tray %d Holder v%d-Lid", group(i), i/3, i%3+1) }},
	{"WordsEnd", numbered("a" + as + " z%d"), numbered("a-a" + as + " (%d)")},
	{"WordsStart", numbered("z%d" + as), numbered("z%d-a" + as)},
	{"VersionsEnd", numbered("a v1" + ones + " z%d"), numbered("a-v1" + ones + " (%d)")},
	{"VersionsStart", numbered("a v1_%d" + ones), numbered("a-v1" + ones + "_%d")},
	{"MixedStart", numbered("z%d_" + mixed), numbered("z%d-" + mixed)},
	{"MixedEnd", numbered("z_" + mixed[:240] + "z%d"), numbered("z-" + mixed[:240] + "y%d")},
	{"AllOptional", numbered("v %d" + ones), numbered("v-%d" + ones)},
	{"AllOptionalDistinct", // every number is another first word to look up
		func(i int) string { return "v " + distinct(i, 16) },
		func(i int) string { return "v " + distinct(i, 16) + "-x" }},
	{"TwoReadings", // the name without its version has other words than the stem
		func(i int) string { return "v " + distinct(i, 9) + " v1 " + distinct(i+1<<20, 6) },
		func(i int) string { return "v " + distinct(i, 9) + " v2 " + distinct(i+1<<20, 6) }},
	{"Compared", // as many as may be compared, each to its last word and in vain
		func(i int) string { return group(i*10/19) + " v 1" + ones[:22] + fmt.Sprintf("_%d zz", i) },
		func(i int) string { return group(i*10/19) + "-v 1" + ones[:22] + " yy" }},
}

func distinct(i, n int) string {
	var s []string
	for k := range n {
		s = append(s, fmt.Sprint(10_000_000_000+i*100+k))
	}
	return strings.Join(s, "_")
}

// library has n designs of a shape, and short ones for its exports to be placed on.
func (s shape) library(n int) []Item {
	versions := []Item{{Stem: "a"}, {Stem: "v"}, {Stem: "z"}}
	for i := range 26 {
		versions = append(versions, Item{Stem: group(i * 1000)})
	}
	for i := range n {
		versions = append(versions, Item{Stem: s.design(i)})
	}
	return versions
}

// held is how much memory the Matcher of a library keeps.
func held(versions []Item) (*Matcher, uint64) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	m := NewMatcher(versions)
	runtime.GC()
	runtime.ReadMemStats(&after)
	return m, after.HeapAlloc - min(before.HeapAlloc, after.HeapAlloc)
}

// 20000 exports against 20000 designs: go test -run XXX -bench . -benchtime 1x.
func BenchmarkMatch(b *testing.B) {
	for _, s := range shapes {
		b.Run(s.name, func(b *testing.B) {
			versions, only := s.library(20000), 0
			var bytes uint64
			for b.Loop() {
				var m *Matcher
				m, bytes = held(versions)
				only = 0
				for i := range 20000 {
					if got, _ := m.Match(Item{Stem: s.export(i)}, false); got.OwnerOnly {
						only++
					}
				}
			}
			b.ReportMetric(float64(bytes)/1e6, "MB-held")
			b.ReportMetric(float64(only), "owner-only")
		})
	}
}

// No name makes a design cost more than a fixed amount of memory.
func TestMatcherMemory(t *testing.T) {
	for _, s := range shapes {
		m, bytes := held(s.library(2000))
		assert.Less(t, bytes/2000, uint64(3000), "bytes for each design of shape %s", s.name)
		runtime.KeepAlive(m)
	}
}
