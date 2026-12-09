package render

import (
	"math"
	"sort"

	"github.com/unitedrhino/go-cad/internal/drawing"
)

// The index is in native coordinates. Each layer has one clip and each
// block rejects up to 64 neighboring CAD marks with one intersection test.
type inkLayer struct {
	clip       drawing.Box2
	radius     float64
	background rgbKey
	blocks     []inkBlock
}
type inkBlock struct {
	bounds drawing.Box2
	marks  []inkMark
}
type inkMark struct {
	bounds drawing.Box2
	stroke drawing.Stroke
	fill   *placedInkPath
}
type inkContour struct {
	bounds drawing.Box2
	edges  []drawing.Stroke
}
type inkPath struct {
	bounds   drawing.Box2
	contours []inkContour
}
type placedInkPath struct {
	path      *inkPath
	transform inkTransform
}
type inkTransform struct{ x, y, ax, ay, bx, by float64 }

func (m inkTransform) point(x, y float64) (float64, float64) {
	return m.x + m.ax*x + m.bx*y, m.y + m.ay*x + m.by*y
}
func (m inkTransform) box(b drawing.Box2) drawing.Box2 {
	x, y := m.point(b.MinX, b.MinY)
	out := drawing.Box2{MinX: x, MinY: y, MaxX: x, MaxY: y}
	out.Extend(m.point(b.MaxX, b.MinY))
	out.Extend(m.point(b.MinX, b.MaxY))
	out.Extend(m.point(b.MaxX, b.MaxY))
	return out
}
func containsBox(a, b drawing.Box2) bool {
	return a.MinX <= b.MinX && a.MinY <= b.MinY && a.MaxX >= b.MaxX && a.MaxY >= b.MaxY
}

func (l *inkLayer) add(m inkMark, col rgbKey) bool {
	if _, ok := intersectBox(l.clip, m.bounds); !ok {
		return false
	}
	if col == l.background {
		return true
	}
	const size = 64
	if len(l.blocks) == 0 || len(l.blocks[len(l.blocks)-1].marks) == size {
		l.blocks = append(l.blocks, inkBlock{bounds: m.bounds, marks: make([]inkMark, 0, size)})
	}
	b := &l.blocks[len(l.blocks)-1]
	b.bounds = unionBox(b.bounds, m.bounds)
	b.marks = append(b.marks, m)
	return true
}

func strokeNormal(s drawing.Stroke, radius float64) (float64, float64) {
	dx, dy := s.X2-s.X1, s.Y2-s.Y1
	k := radius / math.Hypot(dx, dy)
	return -dy * k, dx * k
}

func (l *inkLayer) addStroke(s drawing.Stroke, col rgbKey) bool {
	if s.X1 == s.X2 && s.Y1 == s.Y2 {
		return false
	}
	nx, ny := strokeNormal(s, l.radius)
	b := drawing.Box2{MinX: min(s.X1, s.X2) - math.Abs(nx), MinY: min(s.Y1, s.Y2) - math.Abs(ny), MaxX: max(s.X1, s.X2) + math.Abs(nx), MaxY: max(s.Y1, s.Y2) + math.Abs(ny)}
	return l.add(inkMark{bounds: b, stroke: s}, col)
}

func newInkPath(rings [][]drawing.Stroke) *inkPath {
	p := &inkPath{}
	for _, ring := range rings {
		if len(ring) == 0 {
			continue
		}
		s := ring[0]
		b := drawing.Box2{MinX: s.X1, MinY: s.Y1, MaxX: s.X1, MaxY: s.Y1}
		for _, s := range ring {
			b.Extend(s.X1, s.Y1)
			b.Extend(s.X2, s.Y2)
		}
		if len(p.contours) == 0 {
			p.bounds = b
		} else {
			p.bounds = unionBox(p.bounds, b)
		}
		p.contours = append(p.contours, inkContour{bounds: b, edges: ring})
	}
	return p
}

func (l *inkLayer) recordFill(rings [][]drawing.Stroke, col rgbKey) bool {
	p := newInkPath(rings)
	return l.add(inkMark{bounds: p.bounds, fill: &placedInkPath{path: p, transform: inkTransform{ax: 1, by: 1}}}, col)
}

func (l *inkLayer) addGlyph(g *pdfGlyph, m inkTransform, col rgbKey) bool {
	if g.ink == nil {
		g.ink = glyphInkPath(g.segs)
	}
	b := m.box(g.ink.bounds)
	if _, ok := intersectBox(l.clip, b); !ok {
		return false
	}
	return l.add(inkMark{bounds: b, fill: &placedInkPath{path: g.ink, transform: m}}, col)
}

// Flatten font curves once per glyph at a tolerance of 1/1024 em. The PDF
// retains the original Béziers; geometry queries reuse these small contours.
func glyphInkPath(segs []pdfSeg) *inkPath {
	type point = [2]float64
	var rings [][]drawing.Stroke
	var edges []drawing.Stroke
	var pen, start point
	line := func(p point) {
		if pen != p {
			edges = append(edges, drawing.Stroke{X1: pen[0], Y1: pen[1], X2: p[0], Y2: p[1]})
		}
		pen = p
	}
	closeRing := func() {
		if len(edges) > 0 {
			line(start)
			rings = append(rings, edges)
			edges = nil
		}
	}
	mid := func(a, b point) point { return point{(a[0] + b[0]) / 2, (a[1] + b[1]) / 2} }
	var curve func(a, b, c, d point, depth int)
	curve = func(a, b, c, d point, depth int) {
		// Bound deviation using the second differences of the control polygon.
		flat := max(math.Abs(a[0]-2*b[0]+c[0]), math.Abs(a[1]-2*b[1]+c[1]), math.Abs(b[0]-2*c[0]+d[0]), math.Abs(b[1]-2*c[1]+d[1]))
		if flat <= 1.0/1024 || depth == 8 {
			line(d)
			return
		}
		ab, bc, cd := mid(a, b), mid(b, c), mid(c, d)
		abc, bcd := mid(ab, bc), mid(bc, cd)
		half := mid(abc, bcd)
		curve(a, ab, abc, half, depth+1)
		curve(half, bcd, cd, d, depth+1)
	}
	for _, s := range segs {
		switch s.op {
		case pdfSegMoveTo:
			closeRing()
			pen, start = s.p[0], s.p[0]
		case pdfSegLineTo:
			line(s.p[0])
		case pdfSegQuadTo:
			a, q, d := pen, s.p[0], s.p[1]
			curve(a, point{(a[0] + 2*q[0]) / 3, (a[1] + 2*q[1]) / 3}, point{(d[0] + 2*q[0]) / 3, (d[1] + 2*q[1]) / 3}, d, 0)
		case pdfSegCubeTo:
			curve(pen, s.p[0], s.p[1], s.p[2], 0)
		}
	}
	closeRing()
	return newInkPath(rings)
}

// InkBounds returns the tight extent of visible drawing paths in a native
// region. The boolean is false for a blank region. Line width and solid/glyph
// interiors participate. Glyph curves are measured to within 1/1024 em.
func (p *Page) InkBounds(region [4]float64) ([4]float64, bool) {
	var found bool
	var bounds drawing.Box2
	p.visitInk(region, func(b drawing.Box2) {
		if !found {
			found = true
			bounds = b
		} else {
			bounds = unionBox(bounds, b)
		}
	})
	return boxArray(bounds), found
}

// BlankBands returns the sorted maximal empty X and Y intervals inside the
// intersection of region and the viewport. Both axes use native coordinates.
func (p *Page) BlankBands(region [4]float64) (x, y [][2]float64) {
	if !validRect(region) {
		return nil, nil
	}
	b, ok := intersectBox(p.viewport, arrayBox(region))
	if !ok {
		return nil, nil
	}
	p.visitInk(boxArray(b), func(b drawing.Box2) {
		x = append(x, [2]float64{b.MinX, b.MaxX})
		y = append(y, [2]float64{b.MinY, b.MaxY})
	})
	return gaps(x, b.MinX, b.MaxX), gaps(y, b.MinY, b.MaxY)
}

func gaps(spans [][2]float64, lo, hi float64) [][2]float64 {
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
	var out [][2]float64
	for _, s := range spans {
		if s[0] > lo {
			out = append(out, [2]float64{lo, s[0]})
		}
		lo = max(lo, s[1])
	}
	if lo < hi {
		out = append(out, [2]float64{lo, hi})
	}
	return out
}

func (p *Page) visitInk(region [4]float64, visit func(drawing.Box2)) {
	if !validRect(region) {
		return
	}
	for i := range p.ink {
		l := &p.ink[i]
		box, ok := intersectBox(l.clip, arrayBox(region))
		if !ok {
			continue
		}
		for _, b := range l.blocks {
			if _, ok := intersectBox(b.bounds, box); !ok {
				continue
			}
			for _, m := range b.marks {
				if _, ok := intersectBox(m.bounds, box); !ok {
					continue
				}
				if m.fill != nil {
					m.fill.visit(box, visit)
					continue
				}
				if containsBox(box, m.bounds) {
					visit(m.bounds)
					continue
				}
				s := m.stroke
				nx, ny := strokeNormal(s, l.radius)
				corners := [4][2]float64{{s.X1 + nx, s.Y1 + ny}, {s.X2 + nx, s.Y2 + ny}, {s.X2 - nx, s.Y2 - ny}, {s.X1 - nx, s.Y1 - ny}}
				// A stroke is a convex butt-capped rectangle. Intersection vertices
				// are its clipped edges plus query corners lying inside the rectangle.
				var clipped drawing.Box2
				found := false
				add := func(b drawing.Box2) {
					if !found {
						clipped = b
						found = true
					} else {
						clipped = unionBox(clipped, b)
					}
				}
				for i, a := range corners {
					b := corners[(i+1)%4]
					visitEdge(a[0], a[1], b[0], b[1], box, add)
				}
				dx, dy := s.X2-s.X1, s.Y2-s.Y1
				for _, x := range [2]float64{box.MinX, box.MaxX} {
					for _, y := range [2]float64{box.MinY, box.MaxY} {
						along := (x-s.X1)*dx + (y-s.Y1)*dy
						across := (x-s.X1)*nx + (y-s.Y1)*ny
						if along >= 0 && along <= dx*dx+dy*dy && math.Abs(across) <= l.radius*l.radius {
							add(drawing.Box2{MinX: x, MinY: y, MaxX: x, MaxY: y})
						}
					}
				}
				if found {
					visit(clipped)
				}
			}
		}
	}
}

// Liang-Barsky clips an edge before its axis projections are measured.
func visitEdge(x, y, ex, ey float64, b drawing.Box2, visit func(drawing.Box2)) {
	dx, dy := ex-x, ey-y
	lo, hi := 0.0, 1.0
	for _, v := range [4][2]float64{{-dx, x - b.MinX}, {dx, b.MaxX - x}, {-dy, y - b.MinY}, {dy, b.MaxY - y}} {
		if v[0] == 0 {
			if v[1] < 0 {
				return
			}
			continue
		}
		t := v[1] / v[0]
		if v[0] < 0 {
			lo = max(lo, t)
		} else {
			hi = min(hi, t)
		}
		if hi < lo {
			return
		}
	}
	x1, x2 := x+lo*dx, x+hi*dx
	y1, y2 := y+lo*dy, y+hi*dy
	visit(drawing.Box2{MinX: max(b.MinX, min(x1, x2)), MinY: max(b.MinY, min(y1, y2)), MaxX: min(b.MaxX, max(x1, x2)), MaxY: min(b.MaxY, max(y1, y2))})
}

type windingEvent struct {
	at    float64
	delta int
}

// Every occupied projection reaches a contour edge or the region boundary.
// Scan the latter with the PDF nonzero winding rule so that holes stay blank.
func (p *placedInkPath) visit(b drawing.Box2, visit func(drawing.Box2)) {
	m := p.transform
	var cuts [4][]windingEvent
	for _, c := range p.path.contours {
		bounds := m.box(c.bounds)
		if _, ok := intersectBox(bounds, b); !ok {
			continue
		}
		if containsBox(b, bounds) && m.ay == 0 && m.bx == 0 {
			visit(bounds)
			continue
		}
		for _, e := range c.edges {
			x, y := m.point(e.X1, e.Y1)
			ex, ey := m.point(e.X2, e.Y2)
			visitEdge(x, y, ex, ey, b, visit)
			for i, axis := range [4]float64{b.MinY, b.MaxY, b.MinX, b.MaxX} {
				a, f, u, v := y, ey, x, ex
				if i >= 2 {
					a, f, u, v = x, ex, y, ey
				}
				delta := 1
				if a > f {
					a, f, u, v = f, a, v, u
					delta = -1
				}
				if axis >= a && axis < f {
					cuts[i] = append(cuts[i], windingEvent{at: u + (v-u)*(axis-a)/(f-a), delta: delta})
				}
			}
		}
	}
	for i, events := range cuts {
		sort.Slice(events, func(i, j int) bool { return events[i].at < events[j].at })
		winding := 0
		var start float64
		for _, e := range events {
			if winding == 0 {
				start = e.at
			}
			winding += e.delta
			if winding != 0 || e.at <= start {
				continue
			}
			if i < 2 {
				lo, hi := max(start, b.MinX), min(e.at, b.MaxX)
				y := b.MinY
				if i == 1 {
					y = b.MaxY
				}
				if hi > lo {
					visit(drawing.Box2{MinX: lo, MaxX: hi, MinY: y, MaxY: y})
				}
			} else {
				lo, hi := max(start, b.MinY), min(e.at, b.MaxY)
				x := b.MinX
				if i == 3 {
					x = b.MaxX
				}
				if hi > lo {
					visit(drawing.Box2{MinX: x, MaxX: x, MinY: lo, MaxY: hi})
				}
			}
		}
	}
}
