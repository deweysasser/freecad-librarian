package mesh

import (
	"image"
	"image/color"
	"math"
)

// The default view of prototype/viewer.js, with its light and colours.
const (
	yaw      = -.62
	pitch    = .5
	fill     = .9   // of the frame
	lineBias = .003 // how much nearer than its faces a line is, where 1 is the design's largest size
	samples  = 2    // each way, for each pixel
)

var (
	lineColor = shade(.13, .17, .2)
	light1    = unit([3]float64{-.35, .65, .65})
	light2    = unit([3]float64{.8, -.1, .5})
)

// maxWork is how many rows and samples one drawing may fill. Real designs need less than a hundredth of
// it. A mesh in which millions of triangles fill the frame would take most of an hour.
const maxWork = 1 << 30

// canvas has a colour and a depth for each sample. x goes right, y down, and z towards the viewer.
type canvas struct {
	size  int
	color []color.RGBA
	depth []float32
	work  int
	limit int // for work
}

// Thumbnail draws the mesh as the viewer first shows it, px wide and high, on a transparent background.
func (m *Mesh) Thumbnail(px int) *image.NRGBA { return m.draw(px, maxWork).scaledDown() }

func (m *Mesh) draw(px, limit int) *canvas {
	size := px * samples
	c := &canvas{size: size, limit: limit, color: make([]color.RGBA, size*size), depth: make([]float32, size*size)}
	for i := range c.depth {
		c.depth[i] = float32(math.Inf(-1))
	}

	view := m.view()
	var hx, hy float64 // half the width and height of the outline
	for i := range len(m.Pos) / 3 {
		e := view(uint32(i))
		hx, hy = max(hx, math.Abs(e[0])), max(hy, math.Abs(e[1]))
	}
	half := float64(size) / 2
	scale := fill * min(half/orOne(hx), half/orOne(hy))
	screen := func(e [3]float64) [3]float64 {
		return [3]float64{half + e[0]*scale, half - e[1]*scale, e[2]}
	}

	for t := 0; t < len(m.Index); t += 3 {
		p, q, r := view(m.Index[t]), view(m.Index[t+1]), view(m.Index[t+2])
		c.triangle(screen(p), screen(q), screen(r), lit(unit(cross(sub(q, p), sub(r, p)))))
	}
	lines := m.Edges()
	for i := 0; i < len(lines); i += 2 {
		c.line(screen(view(lines[i])), screen(view(lines[i+1])))
	}
	return c
}

// view gives the place of a vertex as the camera sees it: x right, y up, z towards the viewer. The middle of
// the design is at 0, and its largest size is 1.
func (m *Mesh) view() func(i uint32) [3]float64 {
	b, a := math.Sincos(yaw)
	s, c := math.Sincos(pitch)
	var mid [3]float64
	for k, v := range m.Size {
		mid[k] = float64(v) / float64(m.Max) / 2
	}
	return func(i uint32) [3]float64 {
		p := m.Pos[3*i:][:3]
		x, y, z := float64(p[0])/65535-mid[0], float64(p[1])/65535-mid[1], float64(p[2])/65535-mid[2]
		return [3]float64{a*x - b*y, s*b*x + s*a*y + c*z, -c*b*x - c*a*y + s*z}
	}
}

func orOne(v float64) float64 {
	if v == 0 {
		return 1
	}
	return v
}

// lit is the colour of a face. Both its sides are lit alike.
func lit(n [3]float64) color.RGBA {
	if n[2] < 0 {
		n = [3]float64{-n[0], -n[1], -n[2]}
	}
	l := 1.12 * (.42 + .5*max(0, dot(n, light1)) + .16*max(0, dot(n, light2)))
	return shade(.62*l, .72*l, .79*l)
}

func shade(r, g, b float64) color.RGBA {
	to8 := func(v float64) uint8 { return uint8(math.Round(255 * min(v, 1))) }
	return color.RGBA{to8(r), to8(g), to8(b), 255}
}

// line is one pixel wide.
func (c *canvas) line(a, b [3]float64) {
	dx, dy := b[0]-a[0], b[1]-a[1]
	l := math.Hypot(dx, dy)
	if l == 0 {
		return
	}
	dx, dy = dx/l*samples/2, dy/l*samples/2
	beside := func(p [3]float64, side float64) [3]float64 {
		return [3]float64{p[0] - side*dy, p[1] + side*dx, p[2] + lineBias}
	}
	c.triangle(beside(a, 1), beside(a, -1), beside(b, 1), lineColor)
	c.triangle(beside(b, 1), beside(b, -1), beside(a, -1), lineColor)
}

// triangle fills the samples whose middle is inside p, q, r and that nothing nearer has filled.
func (c *canvas) triangle(p, q, r [3]float64, col color.RGBA) {
	area := (q[0]-p[0])*(r[1]-p[1]) - (q[1]-p[1])*(r[0]-p[0])
	if area == 0 {
		return
	}
	// Depth is a plane over the picture.
	zx := ((q[2]-p[2])*(r[1]-p[1]) - (r[2]-p[2])*(q[1]-p[1])) / area
	zy := ((r[2]-p[2])*(q[0]-p[0]) - (q[2]-p[2])*(r[0]-p[0])) / area

	lowest, highest := min(p[2], q[2], r[2]), max(p[2], q[2], r[2]) // rounding tilts the plane of a sliver

	last := float64(c.size - 1)
	top := max(0, math.Ceil(min(p[1], q[1], r[1])-.5))
	bottom := min(last, math.Floor(max(p[1], q[1], r[1])-.5))
	for y := top; y <= bottom && c.work < c.limit; y++ {
		// Where the row crosses the sides.
		from, to := math.Inf(1), math.Inf(-1)
		for _, s := range [3][2]*[3]float64{{&p, &q}, {&q, &r}, {&r, &p}} {
			a, b := s[0], s[1]
			if a[1] == b[1] || y+.5 < min(a[1], b[1]) || y+.5 > max(a[1], b[1]) {
				continue
			}
			x := a[0] + (y+.5-a[1])/(b[1]-a[1])*(b[0]-a[0])
			from, to = min(from, x), max(to, x)
		}
		left, right := int(max(0, math.Ceil(from-.5))), int(min(last, math.Floor(to-.5)))
		c.work += 1 + max(0, right-left+1)
		z := p[2] + zx*(float64(left)+.5-p[0]) + zy*(y+.5-p[1])
		row := int(y) * c.size
		for x := left; x <= right; x++ {
			if d := float32(min(max(z, lowest), highest)); d > c.depth[row+x] {
				c.depth[row+x], c.color[row+x] = d, col
			}
			z += zx
		}
	}
}

func (c *canvas) scaledDown() *image.NRGBA {
	px := c.size / samples
	out := image.NewNRGBA(image.Rect(0, 0, px, px))
	for y := range px {
		for x := range px {
			var r, g, b, n int // of the samples that are drawn
			for i := range samples * samples {
				s := c.color[(y*samples+i/samples)*c.size+x*samples+i%samples]
				if s.A > 0 {
					r, g, b, n = r+int(s.R), g+int(s.G), b+int(s.B), n+1
				}
			}
			if n > 0 {
				mean := func(v int) uint8 { return uint8((v + n/2) / n) }
				out.SetNRGBA(x, y, color.NRGBA{mean(r), mean(g), mean(b), uint8(255 * n / (samples * samples))})
			}
		}
	}
	return out
}
