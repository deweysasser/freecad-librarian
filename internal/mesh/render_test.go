package mesh

import (
	"image"
	"image/color"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// drawn is the smallest rectangle around everything that is not transparent.
func drawn(m *image.NRGBA) image.Rectangle {
	var r image.Rectangle
	for y := range m.Rect.Dy() {
		for x := range m.Rect.Dx() {
			if m.NRGBAAt(x, y).A > 0 {
				r = r.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return r
}

func TestCubeThumbnail(t *testing.T) {
	m := cube().Thumbnail(400)
	require.Equal(t, image.Rect(0, 0, 400, 400), m.Rect)

	r := drawn(m)
	assert.InDelta(t, 360, max(r.Dx(), r.Dy()), 2)
	assert.InDelta(t, 400, r.Min.X+r.Max.X, 2, "centred")
	assert.InDelta(t, 400, r.Min.Y+r.Max.Y, 2, "centred")
	for _, p := range []image.Point{{0, 0}, {399, 0}, {0, 399}, {399, 399}} {
		assert.Zero(t, m.NRGBAAt(p.X, p.Y), "corner %v", p)
	}

	count := map[color.NRGBA]int{}
	for y := range 400 {
		for x := range 400 {
			count[m.NRGBAAt(x, y)]++
		}
	}
	delete(count, color.NRGBA{})
	faces := 0
	for c, n := range count {
		if n > 5000 {
			faces++
			assert.EqualValues(t, 255, c.A)
			assert.Greater(t, c.R, uint8(60), "a face, not a line")
		}
	}
	assert.Equal(t, 3, faces, "shades")
	assert.Greater(t, count[color.NRGBA{33, 43, 51, 255}], 300, "line pixels that are fully covered")
}

// The camera looks at the corner where x and z are largest and y is smallest. The opposite corner is
// behind the cube, just as far from the middle of the picture.
func TestHiddenLinesStayHidden(t *testing.T) {
	m := cube().Thumbnail(400)
	assert.Less(t, m.NRGBAAt(227, 175).R, uint8(60), "nearest corner")
	assert.Greater(t, m.NRGBAAt(172, 224).R, uint8(60), "farthest corner")
}

func TestThumbnailOfDegenerateMeshes(t *testing.T) {
	p := [3]uint16{100, 100, 100}
	for name, m := range map[string]*Mesh{
		"a point": soup(p, p, p),
		"a line":  soup(p, p, [3]uint16{65535, 100, 100}),
	} {
		t.Run(name, func(t *testing.T) {
			assert.True(t, drawn(m.Thumbnail(400)).Empty())
		})
	}
}

// A mesh comes from a converter that nothing trusts: it must not keep the server busy for as long as it likes.
func TestThumbnailEndsWhenEveryTriangleFillsTheFrame(t *testing.T) {
	m := cube()
	for len(m.Index) < 3*1_000_000 {
		m.Index = append(m.Index, m.Index[:36]...)
	}
	const limit = 1 << 22
	c := m.draw(400, limit)
	assert.GreaterOrEqual(t, c.work, limit)
	assert.LessOrEqual(t, c.work, limit+c.size+1, "it stops within a row")
	r := drawn(c.scaledDown())
	assert.InDelta(t, 360, math.Max(float64(r.Dx()), float64(r.Dy())), 2)
}
