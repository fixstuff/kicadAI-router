package autoroute

import (
	"fmt"
	"math"
	"sort"
)

// Check measures a result against the design rules from its geometry alone,
// sharing nothing with the lattice that produced it. It is the router's own
// proof-reader: anything it reports is a bug in the router.
func Check(b *Board, r *Result) []string {
	type thing struct {
		s      Shape
		layers uint32
		net    int
		class  *Class
		copper *Copper // fixed copper
		drill  float64
		own    float64 // a hole's own clearance
		box    box
		name   string
	}
	all := uint32(1<<len(b.Layers) - 1)
	var ts []thing
	add := func(t thing) { t.box = t.s.bounds(); ts = append(ts, t) }
	for _, t := range r.Tracks {
		add(thing{s: Shape{Pts: []Pt{t.A, t.B}, R: t.Width / 2}, layers: 1 << t.Layer, net: t.Net,
			class: &b.Classes[b.Nets[t.Net].Class], name: "track"})
	}
	for _, v := range r.Vias {
		add(thing{s: Shape{Pts: []Pt{v.At}, R: v.Dia / 2}, layers: all, net: v.Net,
			class: &b.Classes[b.Nets[v.Net].Class], drill: v.Drill, name: "via"})
	}
	routed := len(ts)
	for i := range b.Copper {
		c := &b.Copper[i]
		add(thing{s: c.Shape, layers: c.Layers, net: c.Net, copper: c, name: "copper"})
	}
	for i := range b.Holes {
		add(thing{s: b.Holes[i].Shape, layers: all, net: b.Holes[i].Net, own: b.Holes[i].Clear, name: "hole"})
	}
	reach := 0.5 + b.Rules.HoleClear
	for _, c := range b.Classes {
		reach = math.Max(reach, c.Clear)
	}
	for i := range b.Holes {
		reach = math.Max(reach, b.Holes[i].Clear)
	}
	for i := range b.Copper {
		reach = math.Max(reach, b.Copper[i].Clear)
	}
	order := make([]int, len(ts))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool { return ts[order[i]].box.x0 < ts[order[j]].box.x0 })

	var out []string
	fault := func(what string, x, y *thing, got, need float64) {
		net := func(t *thing) string {
			if t.net < 0 {
				return "no net"
			}
			return b.Nets[t.net].Name
		}
		out = append(out, fmt.Sprintf("%s: %s [%s] at %.3f,%.3f and %s [%s]: %.4f mm, needs %.4f",
			what, x.name, net(x), x.s.Pts[0].X, x.s.Pts[0].Y, y.name, net(y), got, need))
	}
	const slack = 2e-4 // rounding in the file, well under what KiCad reports
	for oi, i := range order {
		for _, j := range order[oi+1:] {
			if ts[j].box.x0 > ts[i].box.x1+reach {
				break
			}
			x, y := &ts[i], &ts[j]
			if i >= routed {
				x, y = y, x
			}
			if i >= routed && j >= routed || x.box.y0 > y.box.y1+reach || y.box.y0 > x.box.y1+reach {
				continue
			}
			gap := gapOf(&x.s, &y.s)
			if y.name == "hole" {
				if need := math.Max(b.Rules.HoleClear, y.own); x.net != y.net && gap < need-slack {
					fault("copper to hole", x, y, gap, need)
				}
				if x.drill > 0 && gap+x.s.R-x.drill/2 < b.Rules.HoleToHole-slack {
					fault("hole to hole", x, y, gap+x.s.R-x.drill/2, b.Rules.HoleToHole)
				}
				continue
			}
			if x.drill > 0 && y.drill > 0 {
				if d := gap + x.s.R - x.drill/2 + y.s.R - y.drill/2; d < b.Rules.HoleToHole-slack {
					fault("hole to hole", x, y, d, b.Rules.HoleToHole)
				}
			}
			if x.net == y.net || x.layers&y.layers == 0 {
				continue
			}
			need := math.Max(x.class.Clear, b.Rules.MinClear)
			if y.copper != nil {
				need = pairClear(b, &probe{clear: x.class.Clear}, y.copper)
			} else {
				need = math.Max(need, y.class.Clear)
			}
			if gap < need-slack && !(y.copper != nil && tied(b, x.net, y.copper)) {
				fault("clearance", x, y, gap, need)
			}
		}
	}
	for i := 0; i < routed; i++ {
		for k := range b.Keepouts {
			ko := &b.Keepouts[k]
			if ko.Layers&ts[i].layers == 0 || !(ts[i].drill > 0 && ko.Vias || ts[i].drill == 0 && ko.Tracks) {
				continue
			}
			if d := gapOf(&ts[i].s, &Shape{Pts: ko.Poly}); d < -slack {
				fault("keepout", &ts[i], &thing{name: "keepout", net: -1, s: Shape{Pts: ko.Poly}}, d, 0)
			}
		}
		for _, e := range b.Edge {
			if d := gapOf(&ts[i].s, &Shape{Pts: []Pt{e.A, e.B}}); d < b.Rules.EdgeClear-slack {
				fault("board edge", &ts[i], &thing{name: "edge", net: -1}, d, b.Rules.EdgeClear)
				break
			}
		}
	}
	return append(out, openNets(b, r)...)
}

// tied reports whether c is a part's own copper that already touches a pad of
// the net, as the bridge of a net tie does: the design joins them there, not
// the router.
func tied(b *Board, net int, c *Copper) bool {
	if c.Item >= 0 {
		return false
	}
	for i := range b.Copper {
		p := &b.Copper[i]
		if p.Net == net && p.Item >= 0 && b.Items[p.Item].Pad && p.Layers&c.Layers != 0 && Overlap(&p.Shape, &c.Shape) {
			return true
		}
	}
	return false
}

// openNets reports nets in more pieces than the router owned up to.
func openNets(b *Board, r *Result) []string {
	type part struct {
		s      Shape
		layers uint32
		box    box
		item   int
	}
	all := uint32(1<<len(b.Layers) - 1)
	parts := make([][]part, len(b.Nets))
	add := func(n int, p part) {
		p.box = p.s.bounds()
		parts[n] = append(parts[n], p)
	}
	for _, c := range b.Copper {
		if c.Net >= 0 && c.Item >= 0 {
			add(c.Net, part{s: c.Shape, layers: c.Layers, item: c.Item})
		}
	}
	for _, t := range r.Tracks {
		add(t.Net, part{s: Shape{Pts: []Pt{t.A, t.B}, R: t.Width / 2}, layers: 1 << t.Layer, item: -1})
	}
	for _, v := range r.Vias {
		add(v.Net, part{s: Shape{Pts: []Pt{v.At}, R: v.Dia / 2}, layers: all, item: -1})
	}
	// Planes count as poured, not as drawn.
	g := newRaster(b, 0.1)
	outlines := make([][]int32, len(b.Layers))
	for l, name := range b.Layers {
		for _, p := range r.Planes {
			if p == name {
				outlines[l] = g.outlineMap(b, l, zonesOn(b, l))
			}
		}
	}
	pour := g.poured(b, outlines, laid(r.Tracks, r.Vias, len(b.Layers)), r.Vias)
	onPour := func(p *part, net int) (hit bool) {
		for l, m := range pour {
			if m != nil && p.layers>>l&1 == 1 {
				g.over(p.box, 0, func(c int, at Pt) {
					hit = hit || m[c] == int32(net+1) && p.s.dist(at) <= 0
				})
			}
		}
		return
	}
	var out []string
	for _, nr := range r.Nets {
		var ps []part
		net := -1
		for n := range b.Nets {
			if b.Nets[n].Name == nr.Name {
				ps, net = parts[n], n
			}
		}
		root := make([]int, len(ps))
		for i := range root {
			root[i] = i
		}
		var find func(int) int
		find = func(i int) int {
			for root[i] != i {
				root[i] = root[root[i]]
				i = root[i]
			}
			return i
		}
		first := map[int]int{}
		plane := -1
		for i := range ps {
			if onPour(&ps[i], net) {
				if plane < 0 {
					plane = i
				}
				root[find(i)] = find(plane)
			}
			if it := ps[i].item; it >= 0 {
				if j, ok := first[it]; ok {
					root[find(i)] = find(j)
				} else {
					first[it] = i
				}
			}
			for j := 0; j < i; j++ {
				x, y := &ps[i], &ps[j]
				if x.layers&y.layers != 0 && x.box.x0 <= y.box.x1 && y.box.x0 <= x.box.x1 &&
					x.box.y0 <= y.box.y1 && y.box.y0 <= x.box.y1 && find(i) != find(j) && Overlap(&x.s, &y.s) {
					root[find(i)] = find(j)
				}
			}
		}
		pieces := map[int]bool{}
		for i := range ps {
			if ps[i].item >= 0 {
				pieces[find(i)] = true
			}
		}
		if len(pieces)-1 > nr.Missing {
			out = append(out, fmt.Sprintf("open net: %s is in %d pieces, the router reported %d missing", nr.Name, len(pieces), nr.Missing))
		}
	}
	return out
}

// gapOf is the exact distance between two shapes, zero or less where they
// overlap. One of them must be a disc or a capsule.
func gapOf(a, b *Shape) float64 {
	if len(a.Pts) > 2 {
		a, b = b, a
	}
	p, q := a.Pts[0], a.Pts[len(a.Pts)-1]
	if len(b.Pts) > 2 && (insidePoly(p, b.Pts) || insidePoly(q, b.Pts)) {
		return -a.R - b.R - 1e-3
	}
	d := math.Inf(1)
	for i := range b.Pts {
		d = math.Min(d, segSegDist(p, q, b.Pts[i], b.Pts[(i+1)%len(b.Pts)]))
	}
	return d - a.R - b.R
}
