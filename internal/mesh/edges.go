package mesh

import (
	"iter"
	"math"
	"slices"
)

// Edges finds the lines to draw: where two faces meet at more than 30 degrees, or a face has no neighbour.
// They are pairs of vertices. The rules are those of edges() in prototype/viewer.js.
func (m *Mesh) Edges() []uint32 {
	same := m.weld()
	// The sides of all triangles, by their lower vertex. The value holds the other vertex and the triangle.
	start, sides := group(len(same), func(yield func(uint32, uint64) bool) {
		for t := range len(m.Index) / 3 {
			if m.normal(t) == [3]float64{} {
				continue
			}
			for k := range 3 {
				a, b := same[m.Index[3*t+k]], same[m.Index[3*t+(k+1)%3]]
				if !yield(min(a, b), uint64(max(a, b))<<32|uint64(t)) {
					return
				}
			}
		}
	})

	var out []uint32
	for a := range same {
		s := sides[start[a]:start[a+1]]
		for len(s) > 0 {
			b := s[0] >> 32
			if len(s) > 1 && s[1]>>32 == b {
				n, o := m.normal(int(uint32(s[0]))), m.normal(int(uint32(s[1])))
				s = s[2:]
				if dot(n, o) >= .866 {
					continue
				}
			} else {
				s = s[1:]
			}
			out = append(out, uint32(a), uint32(b))
		}
	}
	return out
}

// weld gives for each vertex the first one in the same place: faces do not share vertices.
func (m *Mesh) weld() []uint32 {
	_, order := group(1<<16, func(yield func(uint32, uint64) bool) {
		for i := range len(m.Pos) / 3 {
			p := m.Pos[3*i:]
			if !yield(uint32(p[0]), uint64(p[1])<<48|uint64(p[2])<<32|uint64(i)) {
				return
			}
		}
	})
	same := make([]uint32, len(order))
	var first uint32
	for k, v := range order {
		i := uint32(v)
		if k == 0 || [3]uint16(m.Pos[3*i:]) != [3]uint16(m.Pos[3*first:]) {
			first = i
		}
		same[i] = first
	}
	return same
}

// group sorts values by their key, which is less than keys, and then by themselves. Those of key k are
// values[start[k]:start[k+1]]. It takes far less time and memory than a map of millions of entries.
func group(keys int, items iter.Seq2[uint32, uint64]) (start []uint32, values []uint64) {
	start = make([]uint32, keys+2)
	n := 0
	for k := range items {
		start[k+2]++
		n++
	}
	for k := range keys {
		start[k+2] += start[k+1]
	}
	values = make([]uint64, n)
	for k, v := range items { // moves start[k+1] from the beginning of k to its end
		values[start[k+1]] = v
		start[k+1]++
	}
	for k := range keys {
		slices.Sort(values[start[k]:start[k+1]])
	}
	return start, values
}

// normal of a triangle, of length 1, or 0 if it has no area.
func (m *Mesh) normal(t int) [3]float64 {
	var p [3][3]float64
	for k := range p {
		for j, v := range m.Pos[3*m.Index[3*t+k]:][:3] {
			p[k][j] = float64(v)
		}
	}
	return unit(cross(sub(p[1], p[0]), sub(p[2], p[0])))
}

func sub(a, b [3]float64) [3]float64 {
	return [3]float64{a[0] - b[0], a[1] - b[1], a[2] - b[2]}
}

func cross(a, b [3]float64) [3]float64 {
	return [3]float64{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
}

func dot(a, b [3]float64) float64 {
	return a[0]*b[0] + a[1]*b[1] + a[2]*b[2]
}

// unit gives a the length 1, unless it is 0.
func unit(a [3]float64) [3]float64 {
	l := math.Sqrt(dot(a, a))
	if l == 0 {
		return a
	}
	return [3]float64{a[0] / l, a[1] / l, a[2] / l}
}
