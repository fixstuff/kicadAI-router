package autoroute

import (
	"math"
	"sort"
)

// A small pour on a signal layer is a supply taking the short way from one part
// to the next, laid by hand. A thin track across it splits it, and nothing
// complains, because both halves usually reach a plane through vias. So other
// nets pay to enter one, and one that ends up split anyway is put right or
// reported. Big pours are a different thing: they fill what the tracks leave.

// patchShare is the share of the board below which a net's pours on a layer
// count as patches.
const patchShare = 0.25

// patch is one body of poured copper as it was before routing.
type patch struct {
	net, layer int
	cells      []int32
	pads       [][]int32 // cells under each pad or via of the net that touches it
	box        box
}

// CutPour is a patch that routing left in more pieces than it found it.
type CutPour struct {
	Net    string   `json:"net"`
	Layer  string   `json:"layer"`
	X      float64  `json:"x"`
	Y      float64  `json:"y"`
	Pieces int      `json:"pieces"` // counting only those with a pad or via of the net
	By     []string `json:"by"`
}

// findPatches works out the patches on the signal layers.
func (g *grid) findPatches(b *Board) {
	board := (g.board.x1 - g.board.x0) * (g.board.y1 - g.board.y0)
	for l := range g.signal {
		if !g.signal[l] || g.outline[l] != nil {
			continue
		}
		zs := zonesOn(b, l)
		area := map[int]float64{}
		for _, z := range zs {
			area[z.Net] += polyArea(z.Poly)
		}
		// Big pours that every patch outranks take nothing from them.
		for len(zs) > 0 && area[zs[0].Net] >= patchShare*board {
			zs = zs[1:]
		}
		if len(zs) == 0 {
			continue
		}
		cov := g.outlineMap(b, l, zs)
		for c, v := range cov {
			if v != 0 && area[int(v-1)] >= patchShare*board {
				cov[c] = 0
			}
		}
		lab, size, owner := g.bodies(cov)
		if len(size) == 1 {
			continue
		}
		first := len(g.patches)
		for i := 1; i < len(size); i++ {
			g.patches = append(g.patches, patch{net: int(owner[i] - 1), layer: l, cells: make([]int32, 0, size[i]),
				box: box{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}})
		}
		for c, id := range lab {
			if id == 0 {
				continue
			}
			lab[c] += int32(first)
			t, p := &g.patches[lab[c]-1], g.at(c)
			t.cells = append(t.cells, int32(c))
			t.box = box{math.Min(t.box.x0, p.X), math.Min(t.box.y0, p.Y), math.Max(t.box.x1, p.X), math.Max(t.box.y1, p.Y)}
		}
		if g.patch == nil {
			g.patch = make([][]int32, g.layers)
		}
		g.patch[l] = lab
		under := make([]map[int32][]int32, len(b.Items)) // item -> patch -> cells
		for i := range b.Copper {
			c := &b.Copper[i]
			if c.Layers>>l&1 == 0 || c.Item < 0 || b.Items[c.Item].Ends != nil {
				continue
			}
			g.over(c.Shape.bounds(), 0, func(cell int, p Pt) {
				if id := lab[cell]; id != 0 && g.patches[id-1].net == c.Net && c.Shape.dist(p) <= 0 {
					if under[c.Item] == nil {
						under[c.Item] = map[int32][]int32{}
					}
					under[c.Item][id] = append(under[c.Item][id], int32(cell))
				}
			})
		}
		for _, m := range under {
			for id, cells := range m {
				g.patches[id-1].pads = append(g.patches[id-1].pads, cells)
			}
		}
	}
}

func polyArea(p []Pt) float64 {
	a := 0.0
	for i, j := 0, len(p)-1; i < len(p); j, i = i, i+1 {
		a += p[j].X*p[i].Y - p[i].X*p[j].Y
	}
	return math.Abs(a) / 2
}

// trespass is the extra price, in nodes, of the step from a to b for entering
// other nets' patches: a fixed sum at the edge, so that a narrow neck is no
// cheaper to cross than the middle, and double for every step inside.
func (g *grid) trespass(net int, a, b int32) (cost float32) {
	cells := int32(g.cells)
	la, lb := a/cells, b/cells
	ca, cb := a-la*cells, b-lb*cells
	foreign := func(l, c int32) int32 {
		if g.patch[l] != nil {
			if k := g.patch[l][c]; k != 0 && g.patches[k-1].net != net {
				return k
			}
		}
		return 0
	}
	if la != lb { // the barrel goes through every layer
		for l := range g.patch {
			if int32(l) != la && foreign(int32(l), ca) != 0 {
				cost += g.pourCost
			}
		}
		return
	}
	if k := foreign(lb, cb); k != 0 {
		cost = 1
		if d := cb - ca; d != 1 && d != -1 && d != int32(g.cols) && d != -int32(g.cols) {
			cost = math.Sqrt2
		}
		if g.patch[la][ca] != k {
			cost += g.pourCost
		}
	}
	return
}

// wall keeps one net from taking any copper off chosen patches.
type wall struct {
	track []uint32 // per cell, a bit for each layer its tracks may not be on
	via   []bool
}

func (w *wall) blocks(cells, a, b int32) bool {
	if a/cells != b/cells {
		return w.via[a%cells]
	}
	return w.track[b%cells]>>(b/cells)&1 == 1
}

// walled returns the net's wall with one more patch in it.
func (e *engine) walled(n *netState, t *patch) *wall {
	w := &wall{make([]uint32, e.g.cells), make([]bool, e.g.cells)}
	if n.wall != nil {
		copy(w.track, n.wall.track)
		copy(w.via, n.wall.via)
	}
	pr := e.probesOf(n.id)
	clr, hole := 0.0, 0.0
	for _, z := range zonesOn(e.b, t.layer) {
		if z.Net == t.net {
			clr = math.Max(clr, z.keepsOff(e.b, classClear(e.b, n.id), false))
			hole = math.Max(hole, z.keepsOff(e.b, e.b.Rules.HoleClear, true))
		}
	}
	// A step can pass a little closer to a point than either of its ends.
	reach := func(d float64) []int32 { return e.offsets(math.Sqrt(d*d + e.g.pitch*e.g.pitch/2))[4] }
	track := reach(clr + pr[0].half)
	via := reach(math.Max(clr+pr[2].half, hole+pr[2].drill/2))
	for _, c := range t.cells {
		for _, o := range track {
			w.track[c+o] |= 1 << t.layer
		}
		for _, o := range via {
			w.via[c+o] = true
		}
	}
	return w
}

type cut struct {
	patch, pieces int
	at            Pt
	by            []int // nets
}

// cuts compares every patch, poured round the given tracks and vias, with what
// it was. Pads that no longer touch any of it count as pieces of their own.
func (g *grid) cuts(b *Board, tracks []Track, vias []Via) (out []cut) {
	if len(g.patches) == 0 {
		return nil
	}
	copper := laid(tracks, vias, g.layers)
	m := make([]int32, g.cells)
	for i := range g.patches {
		t := &g.patches[i]
		if len(t.pads) < 2 {
			continue
		}
		var near []int // into copper
		for k := range copper {
			// Far more than any clearance; carve does the exact work.
			if q := copper[k].Shape.bounds(); copper[k].Net != t.net && copper[k].Layers>>t.layer&1 == 1 &&
				q.x0 < t.box.x1+5 && q.x1 > t.box.x0-5 && q.y0 < t.box.y1+5 && q.y1 > t.box.y0-5 {
				near = append(near, k)
			}
		}
		// pour fills m with the patch less what the nets chosen take from it.
		pour := func(use func(net int) bool) (lost []int32) {
			for _, c := range t.cells {
				m[c] = int32(t.net + 1)
			}
			for _, k := range near {
				if c := &copper[k]; use(c.Net) {
					g.carveRouted(b, t.layer, m, c)
					if v := k - len(tracks); v >= 0 {
						g.carveDrill(b, t.layer, m, &vias[v])
					}
				}
			}
			for _, c := range t.cells {
				if m[c] == 0 {
					lost = append(lost, c)
				}
			}
			return
		}
		pour(func(int) bool { return true })
		n := g.pieces(m, t)
		if n > 1 {
			var nets, all []int
			seen := map[int]bool{}
			var at []int32
			for _, k := range near {
				if x := copper[k].Net; !seen[x] {
					seen[x] = true
					if lost := pour(func(n int) bool { return n == x }); len(lost) > 0 {
						all = append(all, x)
						if at == nil {
							at = lost
						}
						pour(func(n int) bool { return n != x })
						if g.pieces(m, t) < n {
							if len(nets) == 0 {
								at = lost
							}
							nets = append(nets, x)
						}
					}
				}
			}
			if nets == nil {
				nets = all // only together do they cut it
			}
			out = append(out, cut{i, n, g.at(int(at[len(at)/2])), nets})
		}
		for _, c := range t.cells {
			m[c] = 0
		}
	}
	return
}

// pieces counts the separate pieces of a patch that hold a pad each, m being
// what is left of it.
func (g *grid) pieces(m []int32, t *patch) int {
	lab, size, _ := g.bodies(m)
	root := make([]int32, len(size))
	for i := range root {
		root[i] = int32(i)
	}
	find := func(i int32) int32 {
		for root[i] != i {
			i = root[i]
		}
		return i
	}
	n := 0
	var held []int32
	for _, pad := range t.pads {
		body := int32(0)
		for _, c := range pad {
			if id := lab[c]; id == 0 {
			} else if body == 0 {
				body = id
			} else {
				root[find(id)] = find(body) // the pad itself joins them
			}
		}
		if body == 0 {
			n++
		} else {
			held = append(held, body)
		}
	}
	seen := map[int32]bool{}
	for _, h := range held {
		seen[find(h)] = true
	}
	return n + len(seen)
}

// spare tries to undo each cut: the nets that make it are routed again with the
// patch as a wall, moving others if they must. If that costs a connection, takes
// nets further over their length limit, or does not help, everything goes back to how it was.
func (e *engine) spare() {
	look := func() []cut {
		var now Result
		e.emit(&now)
		return e.g.cuts(e.b, now.Tracks, now.Vias)
	}
	// How many pieces too many there are.
	weigh := func(cs []cut) (k int) {
		for _, c := range cs {
			k += c.pieces - 1
		}
		return
	}
	if len(e.g.patches) == 0 || e.g.pourCost == 0 {
		return
	}
	cs := look()
	tried := map[int]bool{}
	for i := 0; i < len(cs) && !e.late(0.1); i++ {
		c := cs[i]
		if tried[c.patch] {
			continue
		}
		tried[c.patch] = true
		t := &e.g.patches[c.patch]
		type before struct {
			paths  []*path
			missed int
			wall   *wall
		}
		was := make([]before, len(e.nets))
		missing := 0
		_, long := e.excess()
		evict := map[*path]bool{}
		for k, n := range e.nets {
			was[k] = before{append([]*path(nil), n.paths...), n.missed, n.wall}
			missing += e.open(n)
			for _, x := range c.by {
				if x != n.id {
					continue
				}
				n.wall = e.walled(n, t)
				for _, p := range n.paths {
					for j := 1; j < len(p.nodes); j++ {
						if n.wall.blocks(int32(e.g.cells), p.nodes[j-1], p.nodes[j]) {
							evict[p] = true
						}
					}
				}
			}
		}
		e.negotiate(2, 20, evict)
		e.legalise()
		now, left := look(), 0
		for _, n := range e.nets {
			left += e.open(n)
		}
		_, longer := e.excess()
		if left <= missing && longer <= long+1e-3 && weigh(now) < weigh(cs) {
			e.o.Log("the %s pour on %s is whole again", e.b.Nets[t.net].Name, e.b.Layers[t.layer])
			cs, i = now, -1
			continue
		}
		e.o.Log("no way to keep the %s pour on %s whole", e.b.Nets[t.net].Name, e.b.Layers[t.layer])
		for k, n := range e.nets {
			e.lift(n)
			n.paths, n.missed, n.wall = was[k].paths, was[k].missed, was[k].wall
			e.lay(n)
		}
	}
}

// cutPours is what is left to report.
func (e *engine) cutPours(res *Result) {
	for _, c := range e.g.cuts(e.b, res.Tracks, res.Vias) {
		t := &e.g.patches[c.patch]
		r := CutPour{Net: e.b.Nets[t.net].Name, Layer: e.b.Layers[t.layer], X: c.at.X, Y: c.at.Y, Pieces: c.pieces}
		for _, n := range c.by {
			r.By = append(r.By, e.b.Nets[n].Name)
		}
		sort.Strings(r.By)
		res.Cut = append(res.Cut, r)
	}
}
