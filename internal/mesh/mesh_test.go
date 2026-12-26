package mesh

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// encode writes the raw format, whatever the values.
func encode(t testing.TB, m *Mesh) []byte {
	t.Helper()
	b, err := binary.Append(nil, binary.LittleEndian, []uint32{uint32(len(m.Pos) / 3), uint32(len(m.Index) / 3)})
	require.NoError(t, err)
	for _, v := range []any{m.Size, m.Max, m.Index, m.Pos} {
		b, err = binary.Append(b, binary.LittleEndian, v)
		require.NoError(t, err)
	}
	return b
}

// soup is a mesh in which every triangle has vertices of its own.
func soup(corners ...[3]uint16) *Mesh {
	m := &Mesh{Size: [3]float32{20, 20, 20}, Max: 20}
	for i, c := range corners {
		m.Index = append(m.Index, uint32(i))
		m.Pos = append(m.Pos, c[:]...)
	}
	return m
}

func cube() *Mesh {
	var corners [][3]uint16
	for axis := range 3 {
		u, v := (axis+1)%3, (axis+2)%3
		for _, side := range []uint16{0, 65535} {
			at := func(a, b uint16) (p [3]uint16) {
				p[axis], p[u], p[v] = side, a, b
				return p
			}
			a, b, c, d := at(0, 0), at(65535, 0), at(65535, 65535), at(0, 65535)
			if side == 0 { // normals point outwards
				b, d = d, b
			}
			corners = append(corners, a, b, c, a, c, d)
		}
	}
	return soup(corners...)
}

func TestDecode(t *testing.T) {
	want := cube()
	got, err := Decode(encode(t, want))
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestDecodeRefuses(t *testing.T) {
	good := encode(t, cube())
	changed := func(change func(m *Mesh)) []byte {
		m := cube()
		change(m)
		return encode(t, m)
	}
	nan, inf := float32(math.NaN()), float32(math.Inf(1))
	for name, raw := range map[string][]byte{
		"empty":             nil,
		"short header":      good[:23],
		"truncated":         good[:len(good)-1],
		"trailing data":     append(good[:len(good):len(good)], 0),
		"index equal to nv": changed(func(m *Mesh) { m.Index[35] = 36 }),
		"no triangles":      changed(func(m *Mesh) { m.Index = nil }),
		"NaN size":          changed(func(m *Mesh) { m.Size[1] = nan }),
		"negative size":     changed(func(m *Mesh) { m.Size[1] = -1 }),
		"infinite size":     changed(func(m *Mesh) { m.Size[1], m.Max = inf, inf }),
		"NaN max":           changed(func(m *Mesh) { m.Max = nan }),
		"zero max":          changed(func(m *Mesh) { m.Max = 0 }),
		"max is not a size": changed(func(m *Mesh) { m.Max = 21 }),
		"too many":          encode(t, &Mesh{Size: [3]float32{1, 1, 1}, Max: 1, Index: make([]uint32, 3*4_000_001), Pos: make([]uint16, 3)}),
		// 2^32-1 of both: the length must not wrap.
		"huge counts": append([]byte{255, 255, 255, 255, 255, 255, 255, 255}, good[8:]...),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Decode(raw)
			assert.Error(t, err)
		})
	}
}

func TestDecodeAcceptsFourMillion(t *testing.T) {
	m, err := Decode(encode(t, &Mesh{Size: [3]float32{1, 1, 1}, Max: 1, Index: make([]uint32, 3*4_000_000), Pos: make([]uint16, 3)}))
	require.NoError(t, err)
	assert.Len(t, m.Index, 12_000_000)
}

func TestCubeEdges(t *testing.T) {
	m := cube()
	e := m.Edges()
	require.Len(t, e, 24)
	seen := map[[6]uint16]bool{}
	for i := 0; i < len(e); i += 2 {
		a, b := m.Pos[e[i]*3:][:3], m.Pos[e[i+1]*3:][:3]
		differ := 0
		for k := range 3 {
			if a[k] != b[k] {
				differ++
			}
		}
		assert.Equal(t, 1, differ, "a side, not a diagonal")
		if a[0]+a[1]+a[2] > b[0]+b[1]+b[2] { // 65535 is -1, which is enough to order the two ends
			a, b = b, a
		}
		seen[[6]uint16{a[0], a[1], a[2], b[0], b[1], b[2]}] = true
	}
	assert.Len(t, seen, 12)
}

func TestEdges(t *testing.T) {
	// Two triangles that share the side from o to x, the second folded up by some degrees.
	o, x, y := [3]uint16{0, 30000, 0}, [3]uint16{40000, 30000, 0}, [3]uint16{0, 0, 0}
	folded := func(degrees float64) [3]uint16 {
		s, c := math.Sincos(degrees * math.Pi / 180)
		return [3]uint16{0, 30000 + uint16(30000*c), uint16(30000 * s)}
	}
	for _, test := range []struct {
		name  string
		mesh  *Mesh
		edges int
	}{
		{"alone", soup(o, y, x), 3},
		{"flat", soup(o, y, x, o, x, folded(0)), 4},
		{"29 degrees", soup(o, y, x, o, x, folded(29)), 4},
		{"31 degrees", soup(o, y, x, o, x, folded(31)), 5},
		{"third face on a side", soup(o, y, x, o, x, folded(0), o, x, folded(90)), 7},
		{"without area", soup(o, x, x, o, o, o), 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.Len(t, test.mesh.Edges(), 2*test.edges)
		})
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(encode(f, cube()))
	f.Fuzz(func(t *testing.T, raw []byte) {
		m, err := Decode(raw)
		if err != nil {
			return
		}
		assert.Equal(t, raw, encode(t, m))
		m.Thumbnail(16)
	})
}
