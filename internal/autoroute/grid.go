package autoroute

import (
	"math"
	"sort"
)

// The lattice is fine (0.1 mm by default) and clearance is not implied by its
// spacing. Instead, every kind of copper the router can lay — a track of each
// net class, its necked-down version, its via — is a "probe" with its own map
// saying at which nodes its centre may sit. Fixed copper is rasterised into
// those maps with the exact distance between the two shapes and the exact
// clearance the two nets need, so different widths and clearances coexist on
// one board and a fine-pitch pad does not dictate the lattice for everything.

const (
	trackProbe = iota
	viaProbe
)

type probe struct {
	kind  int
	half  float64 // half the copper width
	drill float64 // via only
	clear float64

	// fixed holds, per node, 0 = free, -1 = blocked for all, n+1 = only net n.
	// Tracks have one entry per node; vias pierce every layer, so one per cell.
	fixed []int32
	// cut has bit d set where the step in direction d (0..3) dips under the
	// clearance between two legal nodes: a corner poking between them.
	cut []uint8
	// occ counts routed paths whose copper would be too close here.
	occ []uint16

	// The same, summed over tiles, for the coarse guide.
	tfix []int32
	tocc []int32
}

type grid struct {
	pitch      float64
	x0, y0     float64
	board      box
	cols, rows int
	cells      int // cols*rows
	layers     int
	nodes      int

	tcols, trows int

	probes []*probe
	// byClass[class] = track, neck (may be nil), via
	byClass [][3]*probe

	signal []bool    // layer may carry tracks
	dear   []float32 // extra cost factor for tracks on a layer (planes)
	cover  [][]int32 // plane layers: net+1 whose plane covers the cell
	planes []bool    // per net: has a plane layer
	// outline is the pour round fixed copper before islands are dropped.
	outline [][]int32

	patches  []patch
	patch    [][]int32 // per layer that has any: number of the patch covering the cell, from 1
	pourCost float32   // price of entering another net's patch, in nodes
}

// dirs 0..3 and their opposites 4..7.
var dirX = [8]int{1, 1, 0, -1, -1, -1, 0, 1}
var dirY = [8]int{0, 1, 1, 1, 0, -1, -1, -1}
var dirLen = [8]float32{1, math.Sqrt2, 1, math.Sqrt2, 1, math.Sqrt2, 1, math.Sqrt2}

func (g *grid) at(cell int) Pt {
	return Pt{g.x0 + float64(cell%g.cols)*g.pitch, g.y0 + float64(cell/g.cols)*g.pitch}
}

func (g *grid) near(p Pt) (int, int) {
	c := int(math.Round((p.X - g.x0) / g.pitch))
	r := int(math.Round((p.Y - g.y0) / g.pitch))
	return min(max(c, 0), g.cols-1), min(max(r, 0), g.rows-1)
}

// over calls fn for every cell whose centre may lie within reach of b.
func (g *grid) over(b box, reach float64, fn func(cell int, p Pt)) {
	c0 := max(0, int(math.Floor((b.x0-reach-g.x0)/g.pitch)))
	c1 := min(g.cols-1, int(math.Ceil((b.x1+reach-g.x0)/g.pitch)))
	r0 := max(0, int(math.Floor((b.y0-reach-g.y0)/g.pitch)))
	r1 := min(g.rows-1, int(math.Ceil((b.y1+reach-g.y0)/g.pitch)))
	for r := r0; r <= r1; r++ {
		y := g.y0 + float64(r)*g.pitch
		for c := c0; c <= c1; c++ {
			fn(r*g.cols+c, Pt{g.x0 + float64(c)*g.pitch, y})
		}
	}
}

func claim(m []int32, i int, net int) {
	switch v := m[i]; {
	case net < 0:
		m[i] = -1
	case v == 0:
		m[i] = int32(net + 1)
	case v != int32(net+1):
		m[i] = -1
	}
}

const eps = 1e-6

// newRaster lays the lattice over a board, with nothing on it yet.
func newRaster(b *Board, pitch float64) *grid {
	bb := box{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	for _, e := range b.Edge {
		for _, p := range []Pt{e.A, e.B} {
			bb.x0, bb.y0 = math.Min(bb.x0, p.X), math.Min(bb.y0, p.Y)
			bb.x1, bb.y1 = math.Max(bb.x1, p.X), math.Max(bb.y1, p.Y)
		}
	}
	reach := 0.0
	for _, c := range b.Classes {
		reach = math.Max(reach, c.Clear+math.Max(c.Width, c.ViaDia))
	}
	reach = math.Max(reach, b.Rules.HoleClear+1)
	// A blocked border wider than any stamp means no bounds checks later.
	m := math.Ceil(reach/pitch) + 2
	g := &grid{pitch: pitch, layers: len(b.Layers)}
	g.x0 = (math.Floor(bb.x0/pitch) - m) * pitch
	g.y0 = (math.Floor(bb.y0/pitch) - m) * pitch
	g.cols = int(math.Ceil((bb.x1-g.x0)/pitch)+m) + 1
	g.rows = int(math.Ceil((bb.y1-g.y0)/pitch)+m) + 1
	g.cells = g.cols * g.rows
	g.nodes = g.cells * g.layers

	g.board = bb
	return g
}

func newGrid(b *Board, pitch float64, nets []bool, planeCover float64, planes []string, planeTracks float64) *grid {
	g := newRaster(b, pitch)
	bb := g.board
	g.findPlanes(b, bb, planeCover, planes, planeTracks)
	g.findPatches(b)
	g.makeProbes(b, nets)
	g.tcols, g.trows = (g.cols+tileSize-1)/tileSize, (g.rows+tileSize-1)/tileSize
	outside := g.outside(b)
	done := make(chan bool)
	for _, p := range g.probes {
		go func() { g.fix(b, p, outside); g.sumTiles(p); done <- true }()
	}
	for range g.probes {
		<-done
	}
	return g
}

// makeProbes creates one set of probes per net class that is in use, sharing
// them between classes that are geometrically the same.
func (g *grid) makeProbes(b *Board, nets []bool) {
	g.byClass = make([][3]*probe, len(b.Classes))
	used := make([]bool, len(b.Classes))
	for i, n := range b.Nets {
		used[n.Class] = used[n.Class] || nets[i]
	}
	type key struct {
		kind    int
		w, c, h float64
	}
	seen := map[key]*probe{}
	get := func(kind int, w, clr, drill float64) *probe {
		k := key{kind, w, clr, drill}
		if seen[k] == nil {
			seen[k] = &probe{kind: kind, half: w / 2, clear: clr, drill: drill}
			g.probes = append(g.probes, seen[k])
		}
		return seen[k]
	}
	for i, c := range b.Classes {
		if !used[i] {
			continue
		}
		s := &g.byClass[i]
		s[0] = get(trackProbe, c.Width, c.Clear, 0)
		// A track wider than a fine-pitch pad has to neck down to reach it.
		if neck := math.Max(b.Rules.MinWidth, math.Min(c.Width, 0.15)); neck < c.Width-1e-6 {
			s[1] = get(trackProbe, neck, c.Clear, 0)
		}
		s[2] = get(viaProbe, c.ViaDia, c.Clear, c.ViaDrill)
	}
}

// findPlanes decides which layers are planes. Tracks stay off them, and nets
// that own one connect to it with a via. A layer declared as power is one. So is
// a buried layer poured over most of the board, but a pour alone proves little —
// people flood signal layers too — so those only count up to half the stack,
// outermost first, where a plane does the most for the signals beside it.
func (g *grid) findPlanes(b *Board, bb box, need float64, named []string, planeTracks float64) {
	type cand struct {
		l   int
		cov []int32
		zs  []*Zone
	}
	var maybe []cand
	left := g.layers / 2
	take := func(c cand) {
		g.signal[c.l] = planeTracks > 0
		g.dear[c.l] = float32(planeTracks)
		g.outline[c.l] = c.cov
		left--
		for _, z := range c.zs {
			g.planes[z.Net] = true
		}
	}
	g.signal = make([]bool, g.layers)
	g.dear = make([]float32, g.layers)
	g.outline = make([][]int32, g.layers)
	g.planes = make([]bool, len(b.Nets))
	for l := range g.signal {
		g.signal[l] = true
		forced := false
		for _, n := range named {
			forced = forced || n == b.Layers[l]
		}
		if !forced && (named != nil || !b.Power[l] && (l == 0 || l == g.layers-1)) {
			continue
		}
		var zs []*Zone
		for i := range b.Zones {
			if b.Zones[i].Layers>>l&1 == 1 {
				zs = append(zs, &b.Zones[i])
			}
		}
		if len(zs) == 0 {
			continue
		}
		outline := g.outlineMap(b, l, zonesOn(b, l))
		cov := make([]int32, g.cells)
		for _, z := range zs {
			g.over((&Shape{Pts: z.Poly}).bounds(), 0, func(c int, p Pt) {
				if cov[c] == 0 && insidePoly(p, z.Poly) {
					cov[c] = 1
				}
			})
		}
		n := 0
		for _, v := range cov {
			if v != 0 {
				n++
			}
		}
		area := (bb.x1 - bb.x0) * (bb.y1 - bb.y0) / (g.pitch * g.pitch)
		c := cand{l, outline, zs}
		if forced || b.Power[l] && float64(n) >= need*area {
			take(c)
		} else if float64(n) >= need*area {
			maybe = append(maybe, c)
		}
	}
	depth := func(c cand) int { return min(c.l, g.layers-1-c.l) }
	sort.SliceStable(maybe, func(i, j int) bool { return depth(maybe[i]) < depth(maybe[j]) })
	for _, c := range maybe {
		if left > 0 {
			take(c)
		}
	}
	g.cover = g.poured(b, g.outline, nil, nil)
}

// outside marks the cells off the board, by even-odd crossing of every edge
// segment — which needs no chaining of the outline and handles cut-outs.
func (g *grid) outside(b *Board) []bool {
	out := make([]bool, g.cells)
	var xs []float64
	for r := 0; r < g.rows; r++ {
		y := g.y0 + float64(r)*g.pitch + 1e-7
		xs = xs[:0]
		for _, e := range b.Edge {
			if (e.A.Y > y) != (e.B.Y > y) {
				xs = append(xs, e.A.X+(y-e.A.Y)/(e.B.Y-e.A.Y)*(e.B.X-e.A.X))
			}
		}
		sort.Float64s(xs)
		k := 0
		for c := 0; c < g.cols; c++ {
			x := g.x0 + float64(c)*g.pitch
			for k < len(xs) && xs[k] <= x {
				k++
			}
			out[r*g.cols+c] = k%2 == 0
		}
	}
	return out
}

// pairClear is the clearance KiCad would ask for between a probe and fixed
// copper: a pad's own override wins over the net classes.
func pairClear(b *Board, p *probe, c *Copper) float64 {
	d := p.clear
	if c.Net >= 0 {
		d = math.Max(d, b.Classes[b.Nets[c.Net].Class].Clear)
	}
	if c.Clear > 0 {
		d = c.Clear
	}
	return math.Max(d, b.Rules.MinClear)
}

// fix rasterises everything that does not move into one probe's map.
func (g *grid) fix(b *Board, p *probe, outside []bool) {
	via := p.kind == viaProbe
	if via {
		p.fixed = make([]int32, g.cells)
		p.occ = make([]uint16, g.cells)
	} else {
		p.fixed = make([]int32, g.nodes)
		p.occ = make([]uint16, g.nodes)
		p.cut = make([]uint8, g.nodes)
	}
	all := uint32(1<<g.layers - 1)
	put := func(s *Shape, mask uint32, net int, need float64) { g.put(p, s, mask, net, need) }

	for l := 0; l < g.layers; l++ {
		if via && l > 0 {
			break
		}
		for c, o := range outside {
			if o {
				p.fixed[l*g.cells+c] = -1
			}
		}
	}
	for _, e := range b.Edge {
		put(&Shape{Pts: []Pt{e.A, e.B}}, all, -1, b.Rules.EdgeClear+p.half)
	}
	for i := range b.Copper {
		g.addCopper(b, p, &b.Copper[i])
	}
	for i := range b.Holes {
		h := &b.Holes[i]
		put(&h.Shape, all, h.Net, math.Max(b.Rules.HoleClear, h.Clear)+p.half)
		if via {
			put(&h.Shape, all, -1, b.Rules.HoleToHole+p.drill/2)
		}
	}
	for i := range b.Keepouts {
		k := &b.Keepouts[i]
		if via && k.Vias || !via && k.Tracks {
			put(&Shape{Pts: k.Poly}, k.Layers, -1, p.half)
		}
	}
}

// addCopper rasterises one piece of fixed copper.
func (g *grid) addCopper(b *Board, p *probe, c *Copper) {
	via := p.kind == viaProbe
	need := pairClear(b, p, c) + p.half
	if via {
		need = math.Max(need, b.Rules.HoleClear+p.drill/2)
	}
	g.put(p, &c.Shape, c.Layers, c.Net, need)
	// No drilling into a surface pad: solder runs down the hole. Large pads
	// (thermal, connector shells) are exempt.
	if via && c.Item >= 0 && b.Items[c.Item].Pad && c.Layers != uint32(1<<g.layers-1) {
		bb := c.Shape.bounds()
		if math.Min(bb.x1-bb.x0, bb.y1-bb.y0) < 4*p.half || b.Rules.PadGap > 0 && (bb.x1-bb.x0)*(bb.y1-bb.y0) < 5 {
			g.put(p, &c.Shape, c.Layers, -1, p.drill/2+b.Rules.PadGap)
		}
	}
}

// put keeps the probe's centre at least need away from s, for every net but its
// own.
func (g *grid) put(p *probe, s *Shape, mask uint32, net int, need float64) {
	via := p.kind == viaProbe
	var ls []int
	for l := 0; l < g.layers; l++ {
		if via {
			ls = []int{0}
			break
		}
		if mask>>l&1 == 1 && g.signal[l] {
			ls = append(ls, l)
		}
	}
	if len(ls) == 0 {
		return
	}
	// A diagonal step can start this far out and still graze the shape.
	ring := math.Sqrt(need*need+2*g.pitch*g.pitch) + eps
	g.over(s.bounds(), ring, func(c int, q Pt) {
		d := s.dist(q)
		if d < need-eps {
			for _, l := range ls {
				claim(p.fixed, l*g.cells+c, net)
			}
			return
		}
		if via || d > ring {
			return
		}
		for k := 0; k < 4; k++ {
			e := Pt{q.X + float64(dirX[k])*g.pitch, q.Y + float64(dirY[k])*g.pitch}
			if s.dist(e) >= need-eps && s.distSeg(q, e) < need-1e-4 {
				for _, l := range ls {
					p.cut[l*g.cells+c] |= 1 << k
				}
			}
		}
	})
}
