package autoroute

import (
	"math"
	"math/rand"
	"testing"
)

// slowMap is outlineMap's middle as it was: every cell against every edge.
func slowMap(g *grid, b *Board, zs []*Zone) []int32 {
	cov := make([]int32, g.cells)
	for _, z := range zs {
		s := Shape{Pts: z.Poly}
		own, half := int32(z.Net+1), z.MinWidth/2
		g.over(s.bounds(), z.Clear+half+0.5, func(c int, p Pt) {
			in := insidePoly(p, z.Poly)
			for _, h := range z.Holes {
				in = in && !insidePoly(p, h)
			}
			d := math.Inf(1)
			for _, poly := range append([][]Pt{z.Poly}, z.Holes...) {
				for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
					d = math.Min(d, segDist(p, poly[i], poly[j]))
				}
			}
			switch {
			case in && d >= half:
				cov[c] = own
			case cov[c] == 0 || cov[c] == own:
			case in:
				cov[c] = 0
			case d < half+math.Max(z.Clear, math.Max(classClear(b, z.Net), classClear(b, int(cov[c]-1)))):
				cov[c] = 0
			}
		})
	}
	return cov
}

func star(r *rand.Rand, x, y, lo, hi float64, n int) (p []Pt) {
	for i := 0; i < n; i++ {
		a, d := 2*math.Pi*float64(i)/float64(n), lo+r.Float64()*(hi-lo)
		p = append(p, Pt{x + d*math.Cos(a), y + d*math.Sin(a)})
	}
	return
}

func TestBigPolySameAsEveryEdge(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	differed := false
	for round := 0; round < 30; round++ {
		b := &Board{Layers: []string{"F", "B"}, Power: []bool{false, false}, Nets: []Net{{Name: "A"}, {Name: "B", Class: 1}, {Name: "C"}},
			Classes: []Class{{Width: .2, Clear: .16, ViaDia: .6, ViaDrill: .3}, {Width: .3, Clear: .7, ViaDia: .6, ViaDrill: .3}}}
		b.Edge = []Seg{{Pt{0, 0}, Pt{30, 0}}, {Pt{30, 0}, Pt{30, 20}}, {Pt{30, 20}, Pt{0, 20}}, {Pt{0, 20}, Pt{0, 0}}}
		for i := 0; i < 4; i++ {
			x, y := 4+22*r.Float64(), 4+12*r.Float64()
			z := Zone{Net: i % 3, Poly: star(r, x, y, 3, 9, 3+r.Intn(60)), Layers: 1, Priority: i, MinWidth: .25, Clear: r.Float64() * .5}
			if i&1 == 1 {
				z.Holes = [][]Pt{star(r, x, y, .5, 2.5, 3+r.Intn(20))}
			}
			b.Zones = append(b.Zones, z)
		}
		g := newRaster(b, .1)
		g.signal = []bool{true, true}
		zs := zonesOn(b, 0)
		slow := slowMap(g, b, zs)
		// Only what outlineMap does before it carves: no edge, hole or copper.
		bare := *b
		bare.Edge = nil
		fast := g.outlineMapOnly(&bare, zs)
		for c := range slow {
			if slow[c] != fast[c] {
				t.Fatalf("round %d: cell %v: every edge says %d, near edges say %d", round, g.at(c), slow[c], fast[c])
			}
			differed = differed || slow[c] != 0
		}
		poly := star(r, 15, 10, 1, 9, 3+r.Intn(80))
		for _, kind := range []int{trackProbe, viaProbe} {
			mk := func() *probe {
				return &probe{kind: kind, half: .1 + .3*float64(round%3), fixed: make([]int32, g.nodes), cut: make([]uint8, g.nodes)}
			}
			p, q := mk(), mk()
			g.put(p, &Shape{Pts: poly}, 3, -1, p.half)
			g.putArea(q, poly, 3, -1, q.half)
			for i := range p.fixed {
				if p.fixed[i] != q.fixed[i] || p.cut[i] != q.cut[i] {
					t.Fatalf("round %d kind %d: keep-out differs at %v: %d/%b, %d/%b", round, kind, g.at(i%g.cells), p.fixed[i], p.cut[i], q.fixed[i], q.cut[i])
				}
			}
		}
	}
	if !differed {
		t.Fatal("nothing was compared")
	}
}
