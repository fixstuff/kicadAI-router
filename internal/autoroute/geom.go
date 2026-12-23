// Package autoroute is a gridded, clearance-exact, negotiated-congestion PCB
// router. It knows nothing about KiCad file formats: internal/pcbfile builds a
// Board from a .kicad_pcb and writes the resulting copper back.
package autoroute

import "math"

// Pt is a position in millimetres.
type Pt struct{ X, Y float64 }

func (p Pt) dist(q Pt) float64 { return math.Hypot(p.X-q.X, p.Y-q.Y) }

// Shape is every piece of copper, hole or area the router reasons about: the
// outline Pts, grown by R. One point is a disc, two a capsule, three or more a
// filled polygon. One representation means one distance function to get right.
type Shape struct {
	Pts []Pt
	R   float64
}

type box struct{ x0, y0, x1, y1 float64 }

func (s *Shape) bounds() box {
	b := box{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	for _, p := range s.Pts {
		b.x0, b.y0 = math.Min(b.x0, p.X), math.Min(b.y0, p.Y)
		b.x1, b.y1 = math.Max(b.x1, p.X), math.Max(b.y1, p.Y)
	}
	b.x0 -= s.R
	b.y0 -= s.R
	b.x1 += s.R
	b.y1 += s.R
	return b
}

func segDist(p, a, b Pt) float64 {
	dx, dy := b.X-a.X, b.Y-a.Y
	l2 := dx*dx + dy*dy
	if l2 == 0 {
		return p.dist(a)
	}
	t := ((p.X-a.X)*dx + (p.Y-a.Y)*dy) / l2
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return math.Hypot(p.X-a.X-t*dx, p.Y-a.Y-t*dy)
}

func cross(o, a, b Pt) float64 { return (a.X-o.X)*(b.Y-o.Y) - (a.Y-o.Y)*(b.X-o.X) }

func segsCross(a, b, c, d Pt) bool {
	d1, d2 := cross(c, d, a), cross(c, d, b)
	d3, d4 := cross(a, b, c), cross(a, b, d)
	return ((d1 > 0) != (d2 > 0)) && ((d3 > 0) != (d4 > 0))
}

func segSegDist(a, b, c, d Pt) float64 {
	if segsCross(a, b, c, d) {
		return 0
	}
	return math.Min(math.Min(segDist(a, c, d), segDist(b, c, d)),
		math.Min(segDist(c, a, b), segDist(d, a, b)))
}

func insidePoly(p Pt, poly []Pt) bool {
	in := false
	for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
		a, b := poly[i], poly[j]
		if (a.Y > p.Y) != (b.Y > p.Y) && p.X < (b.X-a.X)*(p.Y-a.Y)/(b.Y-a.Y)+a.X {
			in = !in
		}
	}
	return in
}

// round is how much KiCad may swell a curve when it turns it into short
// straight lines for checking. Flat edges are exact and get no allowance, so a
// track still fits between two pads with nothing to spare.
const round = 0.001

// onCurve reports whether p, whose nearest corner is i, faces the rounded part
// there and not one of the flat edges beside it.
func (s *Shape) onCurve(i int, p Pt) bool {
	n := len(s.Pts)
	c := s.Pts[i]
	for _, q := range [2]Pt{s.Pts[(i+1)%n], s.Pts[(i+n-1)%n]} {
		if (p.X-c.X)*(q.X-c.X)+(p.Y-c.Y)*(q.Y-c.Y) > -1e-9 {
			return false
		}
	}
	return true
}

func nearestOn(p, a, b Pt) Pt {
	dx, dy := b.X-a.X, b.Y-a.Y
	l2 := dx*dx + dy*dy
	if l2 == 0 {
		return a
	}
	t := math.Max(0, math.Min(1, ((p.X-a.X)*dx+(p.Y-a.Y)*dy)/l2))
	return Pt{a.X + t*dx, a.Y + t*dy}
}

// dist is the distance from p to the shape's edge, negative inside it.
func (s *Shape) dist(p Pt) float64 {
	n := len(s.Pts)
	switch n {
	case 0:
		return math.Inf(1)
	case 1:
		return p.dist(s.Pts[0]) - s.R - round
	}
	d, bent := math.Inf(1), false
	for i, j := 0, n-1; i < n; j, i = i, i+1 {
		if e := segDist(p, s.Pts[i], s.Pts[j]); e < d {
			d, bent = e, false
		}
		if s.R > 0 && !bent && p.dist(s.Pts[i]) <= d+1e-9 {
			bent = s.onCurve(i, p)
		}
	}
	if n > 2 && insidePoly(p, s.Pts) {
		return -d - s.R
	}
	if bent {
		d -= round
	}
	return d - s.R
}

// distSeg is the distance from the segment ab to the shape's edge. A segment
// starting inside a polygon is reported as touching, which is all callers need.
func (s *Shape) distSeg(a, b Pt) float64 {
	n := len(s.Pts)
	switch n {
	case 0:
		return math.Inf(1)
	case 1:
		return segDist(s.Pts[0], a, b) - s.R - round
	}
	if n > 2 && insidePoly(a, s.Pts) {
		return -s.R
	}
	d, bent := math.Inf(1), false
	for i, j := 0, n-1; i < n; j, i = i, i+1 {
		if e := segSegDist(a, b, s.Pts[i], s.Pts[j]); e < d {
			d, bent = e, false
		}
		if s.R > 0 && !bent && segDist(s.Pts[i], a, b) <= d+1e-9 {
			bent = s.onCurve(i, nearestOn(s.Pts[i], a, b))
		}
	}
	if bent {
		d -= round
	}
	return d - s.R
}

// Overlap reports whether two shapes touch.
func Overlap(a, b *Shape) bool {
	ba, bb := a.bounds(), b.bounds()
	if ba.x0 > bb.x1 || bb.x0 > ba.x1 || ba.y0 > bb.y1 || bb.y0 > ba.y1 {
		return false
	}
	if len(a.Pts) == 0 || len(b.Pts) == 0 {
		return false
	}
	if len(a.Pts) > 2 && insidePoly(b.Pts[0], a.Pts) || len(b.Pts) > 2 && insidePoly(a.Pts[0], b.Pts) {
		return true
	}
	edges := func(s *Shape) int {
		if len(s.Pts) < 3 {
			return 1
		}
		return len(s.Pts)
	}
	at := func(s *Shape, i int) (Pt, Pt) { return s.Pts[i], s.Pts[(i+1)%len(s.Pts)] }
	for i := 0; i < edges(a); i++ {
		p, q := at(a, i)
		for j := 0; j < edges(b); j++ {
			r, t := at(b, j)
			if segSegDist(p, q, r, t) <= a.R+b.R+1e-6 {
				return true
			}
		}
	}
	return false
}
