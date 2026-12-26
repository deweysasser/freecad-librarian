// Package mesh reads the preview meshes that the converter makes, and draws them.
package mesh

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

const (
	headerSize   = 24
	maxTriangles = 6_000_000
)

// Mesh is a preview. A vertex is at Pos/65535*Max mm, from the lowest corner of the design's outline.
type Mesh struct {
	Size  [3]float32 // mm
	Max   float32    // the largest of Size, or 1 if that is 0
	Index []uint32   // three vertices for each triangle
	Pos   []uint16   // x, y and z for each vertex
}

// Decode reads what the converter sent: the numbers of vertices and triangles as uint32, Size and Max as
// float32, then Index and Pos, all little-endian. It trusts none of it. The result does not refer to raw.
func Decode(raw []byte) (*Mesh, error) {
	if len(raw) < headerSize {
		return nil, errors.New("mesh is shorter than its header")
	}
	u32 := binary.LittleEndian.Uint32
	nv, nt := u32(raw), u32(raw[4:])
	if nt == 0 || nt > maxTriangles {
		return nil, fmt.Errorf("mesh has %d triangles, not 1 to %d", nt, maxTriangles)
	}
	if want := headerSize + 12*uint64(nt) + 6*uint64(nv); uint64(len(raw)) != want {
		return nil, fmt.Errorf("mesh has %d bytes, not %d", len(raw), want)
	}

	m := &Mesh{Max: math.Float32frombits(u32(raw[20:]))}
	for i := range m.Size {
		v := math.Float32frombits(u32(raw[8+4*i:]))
		if !(v >= 0 && v <= math.MaxFloat32) { // NaN is neither
			return nil, fmt.Errorf("mesh size %v is not a length", v)
		}
		m.Size[i] = v
	}
	largest := max(m.Size[0], m.Size[1], m.Size[2])
	if largest == 0 {
		largest = 1
	}
	if m.Max != largest {
		return nil, fmt.Errorf("mesh says its largest size is %v, not %v", m.Max, largest)
	}

	raw = raw[headerSize:]
	m.Index = make([]uint32, 3*nt)
	for i := range m.Index {
		v := u32(raw[4*i:])
		if v >= nv {
			return nil, fmt.Errorf("mesh refers to vertex %d of %d", v, nv)
		}
		m.Index[i] = v
	}
	raw = raw[4*len(m.Index):]
	m.Pos = make([]uint16, 3*nv)
	for i := range m.Pos {
		m.Pos[i] = binary.LittleEndian.Uint16(raw[2*i:])
	}
	return m, nil
}
