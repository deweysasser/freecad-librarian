package program

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/deweysasser/freecad-librarian/internal/convert"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSameSize(t *testing.T) {
	want := [3]float64{10, 50, 1000}
	for _, c := range []struct {
		name string
		got  [3]float64
		same bool
	}{
		{"equal", want, true},
		{"0.1 mm on a small side", [3]float64{10.09, 49.91, 1000}, true},
		{"more than 0.1 mm on a small side", [3]float64{10.11, 50, 1000}, false},
		{"0.1 % on a large side", [3]float64{10, 50, 999.1}, true},
		{"more than 0.1 % on a large side", [3]float64{10, 50, 1001.1}, false},
		{"turned", [3]float64{50, 10, 1000}, false},
	} {
		assert.Equal(t, c.same, sameSize(c.got, want), c.name)
	}
}

func TestMeshSize(t *testing.T) {
	// One triangle, 1 x 2 x 0 mm.
	b, err := binary.Append(nil, binary.LittleEndian, struct {
		Vertices, Triangles uint32
		Size                [3]float32
		Max                 float32
		Index               [3]uint32
		Position            [9]uint16
	}{3, 1, [3]float32{1, 2, 0}, 2, [3]uint32{0, 1, 2}, [9]uint16{}})
	require.NoError(t, err)
	size, err := meshSize(b)
	require.NoError(t, err)
	assert.Equal(t, [3]float64{1, 2, 0}, size)

	_, err = meshSize(b[:len(b)-1])
	assert.Error(t, err)
	_, err = meshSize(nil)
	assert.Error(t, err)
}

// box is the raw mesh of nothing, with the given size.
func box(t *testing.T, x, y, z float32) []byte {
	t.Helper()
	b, err := binary.Append(make([]byte, 8), binary.LittleEndian, []float32{x, y, z, max(x, y, z)}) // 0 vertices, 0 triangles
	require.NoError(t, err)
	return b
}

func TestReport(t *testing.T) {
	baseline := map[string][3]float64{}
	for i := range 10 {
		baseline[fmt.Sprint("known", i)] = [3]float64{10, 20, 30}
	}
	good := convert.Reply{Data: box(t, 10, 20, 30)}
	failed := convert.Reply{Reason: "failed"}
	// designs returns the ten of the baseline, the first few with another reply.
	designs := func(n int, instead convert.Reply) []checked {
		var out []checked
		for i := range 10 {
			d := checked{hash: fmt.Sprint("known", i), reply: good}
			if i < n {
				d.reply = instead
			}
			out = append(out, d)
		}
		return out
	}
	for _, c := range []struct {
		name    string
		designs []checked
		pass    bool
	}{
		{"all good", designs(0, failed), true},
		{"6 failed", designs(6, failed), true},
		{"7 failed", designs(7, failed), false},
		{"7 timed out", designs(7, convert.Reply{Reason: "timeout"}), false},
		{"7 empty", designs(7, convert.Reply{Reason: "empty"}), false},
		{"7 with a bad mesh", designs(7, convert.Reply{Data: []byte("junk")}), false},
		{"1 with another size", designs(1, convert.Reply{Data: box(t, 10, 20, 31)}), false},
		{"6 not in the library", designs(0, failed)[6:], true},
		{"7 not in the library", designs(0, failed)[7:], false},
		{"3 failed and 4 not in the library", designs(3, failed)[:6], false},
		{"others may fail", append(designs(0, failed), slices.Repeat([]checked{{hash: "other", reply: failed}}, 9)...), true},
		{"others may have any size", append(designs(0, failed), checked{hash: "other", reply: convert.Reply{Data: box(t, 1, 1, 1)}}), true},
		{"empty library", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			results := make(chan checked, len(c.designs))
			for _, d := range c.designs {
				results <- d
			}
			close(results)
			err := report(results, baseline, time.Now())
			assert.Equal(t, c.pass, err == nil)
		})
	}
}

// Without a baseline it only tells whether the converter works at all, as someone's designs may be broken.
func TestReportWithoutBaseline(t *testing.T) {
	good, failed := checked{reply: convert.Reply{Data: box(t, 1, 2, 3)}}, checked{reply: convert.Reply{Reason: "failed"}}
	for name, c := range map[string]struct {
		designs []checked
		pass    bool
	}{
		"one works":     {[]checked{failed, good, failed}, true},
		"one is empty":  {[]checked{failed, {reply: convert.Reply{Reason: "empty"}}}, true},
		"all fail":      {[]checked{failed, failed}, false},
		"bad mesh":      {[]checked{{reply: convert.Reply{Data: []byte("junk")}}}, false},
		"empty library": {nil, false},
	} {
		results := make(chan checked, len(c.designs))
		for _, d := range c.designs {
			results <- d
		}
		close(results)
		assert.Equal(t, c.pass, report(results, nil, time.Now()) == nil, name)
	}
}

// A file that is no design counts as failed, and the others are still checked.
func TestCheckConverterWithAFileThatIsNoDesign(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Junk.FCStd"), []byte("x"), 0o644))
	var good bytes.Buffer
	z := zip.NewWriter(&good)
	w, err := z.Create("Document.xml")
	require.NoError(t, err)
	_, _ = w.Write([]byte("<Document/>"))
	require.NoError(t, z.Close())
	c := CheckConverter{Library: dir, Exec: os.Args[0], Jobs: 1}
	t.Setenv(asConverter, "1")
	assert.ErrorContains(t, c.Run(t.Context()), "did not convert anything")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Lid.FCStd"), good.Bytes(), 0o644))
	assert.NoError(t, c.Run(t.Context()))
}
