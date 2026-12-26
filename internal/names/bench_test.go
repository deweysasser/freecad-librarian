package names

import (
	"fmt"
	"strings"
	"testing"
)

// Each runs 20000 exports against 20000 designs: go test -bench . -benchtime 1x.
func benchmarkMatch(b *testing.B, design, export func(i int) string) {
	const n = 20000
	versions, exports := []Item{{ID: "short", Stem: "a"}}, []Item{}
	for i := range n {
		versions = append(versions, Item{ID: fmt.Sprint(i), Stem: design(i)})
		exports = append(exports, Item{Stem: export(i)})
	}
	for b.Loop() {
		m := NewMatcher(versions)
		for _, e := range exports {
			m.Match(e, false)
		}
	}
}

// Long names of many short words, alike until the end, so that none can be ruled out early.
func BenchmarkHostileWords(b *testing.B) {
	long := "a" + strings.Repeat(" a", 115)
	benchmarkMatch(b,
		func(i int) string { return fmt.Sprintf("%s z%d", long, i) },
		func(i int) string { return fmt.Sprintf("a-%s (%d)", long[2:], i) })
}

// The same with every other word a number that may be part of a version.
func BenchmarkHostileVersions(b *testing.B) {
	long := "a v1" + strings.Repeat("_1", 112)
	benchmarkMatch(b,
		func(i int) string { return fmt.Sprintf("%s z%d", long, i) },
		func(i int) string { return fmt.Sprintf("a-%s (%d)", long[2:], i) })
}

func BenchmarkTypical(b *testing.B) {
	benchmarkMatch(b,
		func(i int) string { return fmt.Sprintf("Tray %d Holder v%d", i/3, i%3+1) },
		func(i int) string { return fmt.Sprintf("Tray %d Holder v%d-Lid", i/3, i%3+1) })
}
