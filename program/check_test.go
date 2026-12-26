package program

import (
	"encoding/binary"
	"testing"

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
