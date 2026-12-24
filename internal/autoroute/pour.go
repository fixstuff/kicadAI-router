package autoroute

import (
	"math"
	"sort"
)

// A zone's outline is only where copper may go. What KiCad pours is what is left
// once everything of another net has had its clearance, strips thinner than the
// zone allows are gone, and islands touching nothing are dropped. A connection
// that counts on the plane has to count on that.

// zonesOn lists a layer's pours, lowest priority first.
func zonesOn(b *Board, l int) (zs []*Zone) {
	for i := range b.Zones {
		if b.Zones[i].Layers>>l&1 == 1 {
			zs = append(zs, &b.Zones[i])
		}
	}
	sort.SliceStable(zs, func(i, j int) bool { return zs[i].Priority < zs[j].Priority })
	return
}

func classClear(b *Board, net int) float64 {
	if net < 0 {
		return b.Rules.MinClear
	}
	return math.Max(b.Classes[b.Nets[net].Class].Clear, b.Rules.MinClear)
}

// outlineMap marks each cell with net+1 of the zone it is well inside of: far
// enough in for the thinnest legal strip to be centred there.
func (g *grid) outlineMap(b *Board, l int, zs []*Zone) []int32 {
	cov := g.outlineMapOnly(b, zs)
	g.carveFixed(b, l, cov)
	return cov
}

// outlineMapOnly weighs the zones against each other and nothing else.
func (g *grid) outlineMapOnly(b *Board, zs []*Zone) []int32 {
	cov := make([]int32, g.cells)
	for _, z := range zs {
		own, half := int32(z.Net+1), z.MinWidth/2
		reach := z.Clear // farther than this from an edge, the exact distance does not matter
		for _, c := range b.Classes {
			reach = math.Max(reach, c.Clear)
		}
		reach = math.Max(reach, b.Rules.MinClear) + half + g.pitch
		g.newRegion(append([][]Pt{z.Poly}, z.Holes...), z.Clear+half+0.5).each(reach, func(c int, p Pt, in bool, edges [][2]Pt) {
			if !in && (cov[c] == 0 || len(edges) == 0) {
				return
			}
			d := edgeDist(p, edges) // to the nearest edge, outer or cut-out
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

// carveFixed takes away what keep-outs, the board's edge, holes and fixed copper
// do not leave.
func (g *grid) carveFixed(b *Board, l int, cov []int32) {
	for i := range b.Keepouts {
		if k := &b.Keepouts[i]; k.Pour && k.Layers>>l&1 == 1 {
			g.carve(b, l, cov, &Shape{Pts: k.Poly}, -1, 0, true)
		}
	}
	for c, o := range g.outside(b) {
		if o {
			cov[c] = 0
		}
	}
	for _, e := range b.Edge {
		g.carve(b, l, cov, &Shape{Pts: []Pt{e.A, e.B}}, -1, b.Rules.EdgeClear, true)
	}
	for i := range b.Holes {
		h := &b.Holes[i]
		g.carve(b, l, cov, &h.Shape, h.Net, math.Max(b.Rules.HoleClear, h.Clear), true)
	}
	for i := range b.Copper {
		c := &b.Copper[i]
		if c.Layers>>l&1 == 0 {
			continue
		}
		net := c.Net
		if net >= 0 && c.Item >= 0 && b.Items[c.Item].Pad && !joins(b, zonesOn(b, l), &b.Items[c.Item]) {
			net = -1 // the pour goes round this pad although it is the same net
		}
		g.carve(b, l, cov, &c.Shape, net, math.Max(c.Clear, classClear(b, c.Net)), false)
	}
}

func joins(b *Board, zs []*Zone, it *Item) bool {
	how := it.Join
	if how == JoinAsZone {
		how = JoinAll
		for _, z := range zs {
			if z.Net == it.Net && z.Pads != JoinAsZone {
				how = z.Pads
			}
		}
	}
	return how == JoinAll || how == JoinHoles && it.Drilled
}

// keepsOff is how far the middle of the thinnest strip of this pour stays from
// copper, or from an edge or hole (exact), that asks for clr.
func (z *Zone) keepsOff(b *Board, clr float64, exact bool) float64 {
	if !exact {
		clr = math.Max(clr, math.Max(z.Clear, classClear(b, z.Net)))
	}
	return clr + z.MinWidth/2
}

// carve clears the pour of other nets around a shape. exact skips the zones' own
// clearance, which does not apply to edges and holes.
func (g *grid) carve(b *Board, l int, cov []int32, s *Shape, net int, clr float64, exact bool) {
	var need map[int32]float64
	reach := 0.0
	for i := range b.Zones {
		z := &b.Zones[i]
		if z.Layers>>l&1 == 0 || z.Net == net {
			continue
		}
		if need == nil {
			need = map[int32]float64{}
		}
		k := int32(z.Net + 1)
		need[k] = math.Max(need[k], z.keepsOff(b, clr, exact))
		reach = math.Max(reach, need[k])
	}
	if need == nil {
		return
	}
	g.over(s.bounds(), reach, func(c int, p Pt) {
		if v := cov[c]; v != 0 && v != int32(net+1) && s.dist(p) < need[v]-eps {
			cov[c] = 0
		}
	})
}

// bodies numbers the connected areas of a map from 1. size and owner are per
// number.
func (g *grid) bodies(m []int32) (lab []int32, size []int, owner []int32) {
	lab, size, owner = make([]int32, len(m)), []int{0}, []int32{0}
	var stack []int
	for c, v := range m {
		if v == 0 || lab[c] != 0 {
			continue
		}
		id := int32(len(size))
		size, owner = append(size, 0), append(owner, v)
		lab[c] = id
		stack = append(stack[:0], c)
		for len(stack) > 0 {
			x := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			size[id]++
			for _, y := range [4]int{x - 1, x + 1, x - g.cols, x + g.cols} {
				if y >= 0 && y < len(m) && m[y] == v && lab[y] == 0 {
					lab[y] = id
					stack = append(stack, y)
				}
			}
		}
	}
	return
}

// settle turns outline maps, already carved for all copper, into the pour that
// counts: for each net the largest body of copper, over all its plane layers as
// tied together by the given shapes. Cells of anything smaller are cleared.
func (g *grid) settle(maps [][]int32, ties []Copper) {
	var root []int32 // body number -> representative; 0 unused
	root = append(root, 0)
	size := []int{0}
	owner := []int32{0}
	var find func(int32) int32
	find = func(i int32) int32 {
		for root[i] != i {
			root[i] = root[root[i]]
			i = root[i]
		}
		return i
	}
	label := make([][]int32, len(maps))
	for l, m := range maps {
		if m == nil {
			continue
		}
		lab, sz, own := g.bodies(m)
		label[l] = lab
		base := int32(len(root) - 1)
		for c := range lab {
			if lab[c] != 0 {
				lab[c] += base
			}
		}
		for i := 1; i < len(sz); i++ {
			root, size, owner = append(root, base+int32(i)), append(size, sz[i]), append(owner, own[i])
		}
	}
	first := map[int]int32{} // per item: pieces of one pad are one tie
	for i := range ties {
		t := &ties[i]
		own, body := int32(t.Net+1), int32(0)
		if t.Item >= 0 {
			body = first[t.Item]
		}
		for l, lab := range label {
			if lab == nil || t.Layers>>l&1 == 0 {
				continue
			}
			g.over(t.Shape.bounds(), 0, func(c int, p Pt) {
				if maps[l][c] != own || lab[c] == 0 || t.Shape.dist(p) > 0 {
					return
				}
				if body == 0 {
					body = lab[c]
				} else if a, b := find(body), find(lab[c]); a != b {
					root[a] = b
				}
			})
		}
		if t.Item >= 0 && body != 0 {
			first[t.Item] = body
		}
	}
	total := make([]int, len(root))
	for i := 1; i < len(root); i++ {
		total[find(int32(i))] += size[i]
	}
	best := map[int32]int32{}
	for i := 1; i < len(root); i++ {
		if r := find(int32(i)); int(r) == i {
			if b, ok := best[owner[i]]; !ok || total[i] > total[b] {
				best[owner[i]] = r
			}
		}
	}
	for l, lab := range label {
		for c, id := range lab {
			if id != 0 && find(id) != best[owner[id]] {
				maps[l][c] = 0
			}
		}
	}
}

// laid is the result so far as copper, to judge pours with.
func laid(tracks []Track, vias []Via, layers int) (out []Copper) {
	for _, t := range tracks {
		out = append(out, Copper{Shape: Shape{Pts: []Pt{t.A, t.B}, R: t.Width / 2}, Layers: 1 << t.Layer, Net: t.Net, Item: -1})
	}
	for _, v := range vias {
		out = append(out, Copper{Shape: Shape{Pts: []Pt{v.At}, R: v.Dia / 2}, Layers: 1<<layers - 1, Net: v.Net, Item: -1})
	}
	return
}

func (g *grid) carveRouted(b *Board, l int, m []int32, c *Copper) {
	g.carve(b, l, m, &c.Shape, c.Net, classClear(b, c.Net), false)
}

func (g *grid) carveDrill(b *Board, l int, m []int32, v *Via) {
	g.carve(b, l, m, &Shape{Pts: []Pt{v.At}, R: v.Drill / 2}, v.Net, b.Rules.HoleClear, true)
}

// poured is the pour on the plane layers with all of the given copper in place.
func (g *grid) poured(b *Board, outlines [][]int32, extra []Copper, vias []Via) [][]int32 {
	maps := make([][]int32, len(outlines))
	for l, o := range outlines {
		if o == nil {
			continue
		}
		maps[l] = append([]int32(nil), o...)
		for i := range extra {
			if c := &extra[i]; c.Layers>>l&1 == 1 {
				g.carveRouted(b, l, maps[l], c)
			}
		}
		for i := range vias {
			g.carveDrill(b, l, maps[l], &vias[i])
		}
	}
	ties := append([]Copper(nil), extra...)
	for _, c := range b.Copper {
		if c.Net >= 0 {
			ties = append(ties, c)
		}
	}
	g.settle(maps, ties)
	return maps
}
