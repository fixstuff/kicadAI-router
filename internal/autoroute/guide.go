package autoroute

// The guide is a coarse picture of the board: tiles of tileSize x tileSize
// nodes, each with how much of it is taken. Before a search, distances to the
// goal are spread over the tiles, and the search follows them. Straight-line
// distance alone sends it into every crowded area on the way; this lets it see
// the crowd from afar.

const tileSize = 8

func (g *grid) tile(n int32) int32 {
	cells := int32(g.cells)
	l := n / cells
	cell := n - l*cells
	r := cell / int32(g.cols)
	c := cell - r*int32(g.cols)
	return (l*int32(g.trows)+r/tileSize)*int32(g.tcols) + c/tileSize
}

func (g *grid) sumTiles(p *probe) {
	p.tfix = make([]int32, g.tcols*g.trows*g.layers)
	p.tocc = make([]int32, g.tcols*g.trows*g.layers)
	for i, v := range p.fixed {
		if v != 0 {
			p.tfix[g.tile(int32(i))]++
		}
	}
}

type guide struct {
	gr    *grid
	dist  []float32
	epoch []uint32
	now   uint32
	limit float32 // every tile not reached is at least this far
	heap  heap4
	seeds []int32
	cost  []float32 // price of a tile this time round
	costE []uint32
	count []int32 // scratch for tally
}

// tally sums stamped nodes per tile, so that laying a path down does not have to
// work out the tile of every node again.
func (u *guide) tally(at []int32) []tileCount {
	var ts []int32
	for _, n := range at {
		t := u.gr.tile(n)
		if u.count[t] == 0 {
			ts = append(ts, t)
		}
		u.count[t]++
	}
	out := make([]tileCount, len(ts))
	for i, t := range ts {
		out[i] = tileCount{t, u.count[t]}
		u.count[t] = 0
	}
	return out
}

func newGuide(g *grid) *guide {
	n := g.tcols * g.trows * g.layers
	return &guide{gr: g, dist: make([]float32, n), epoch: make([]uint32, n),
		cost: make([]float32, n), costE: make([]uint32, n), count: make([]int32, n)}
}

func (u *guide) begin() {
	u.now++
	u.seeds = u.seeds[:0]
	u.heap = u.heap[:0]
}

// aim makes the tile holding a goal node a goal of the guide.
func (u *guide) aim(node int32) {
	t := u.gr.tile(node)
	if u.epoch[t] != u.now {
		u.epoch[t] = u.now
		u.dist[t] = 0
		u.seeds = append(u.seeds, t)
	}
}

// spread runs outward from the goals until every source is well covered. It
// reports whether the guide is usable.
func (u *guide) spread(a *searchArgs) bool {
	g := u.gr
	p, via := a.probes[0], a.probes[2]
	plane := int32(g.tcols * g.trows)
	area := float32(tileSize * tileSize)
	for _, t := range u.seeds {
		u.heap.push(0, t)
	}
	want := map[int32]bool{}
	for _, n := range a.sources {
		want[g.tile(n)] = true
	}
	crowd := a.pfac
	if a.hard {
		crowd = 12
	}
	// What a step costs inside a tile. Gaps get used first, so a tile has to be
	// well over half full before it hurts.
	price := func(t int32) float32 {
		if u.costE[t] == u.now {
			return u.cost[t]
		}
		u.costE[t] = u.now
		c := float32(1)
		if v := float32(p.tfix[t])/area - 0.6; v > 0 {
			c += v * 20
		}
		if v := float32(p.tocc[t])/area - 0.4; v > 0 {
			c += min(v, 1) * crowd
		}
		u.cost[t] = c
		return c
	}
	u.limit = 1e30
	for len(u.heap) > 0 {
		it := u.heap.pop()
		t := it.n
		if it.f > u.dist[t] {
			continue
		}
		if it.f > u.limit {
			break
		}
		if want[t] {
			delete(want, t)
			if len(want) == 0 {
				u.limit = it.f*1.25 + 6*tileSize
			}
		}
		l := t / plane
		k := t - l*plane
		r := k / int32(g.tcols)
		c := k - r*int32(g.tcols)
		here := price(t)
		for d := 0; d < 8; d++ {
			nc, nr := c+int32(dirX[d]), r+int32(dirY[d])
			if nc < 0 || nr < 0 || nc >= int32(g.tcols) || nr >= int32(g.trows) {
				continue
			}
			nt := l*plane + nr*int32(g.tcols) + nc
			u.reach(nt, it.f+dirLen[d]*tileSize*(here+price(nt))/2)
		}
		full := float32(via.tfix[k]+via.tocc[k]) / area
		vc := a.viaCost * (1 + max(0, full-0.7)*4)
		for m := int32(0); m < int32(g.layers); m++ {
			if m != l && g.signal[m] {
				u.reach(m*plane+k, it.f+vc)
			}
		}
	}
	if u.limit == 1e30 {
		return false // walled off at this scale; let the fine search decide
	}
	return true
}

func (u *guide) reach(t int32, d float32) {
	if u.epoch[t] == u.now && u.dist[t] <= d {
		return
	}
	u.epoch[t] = u.now
	u.dist[t] = d
	u.heap.push(d, t)
}

func (u *guide) val(t int32) float32 {
	if u.epoch[t] != u.now || u.dist[t] > u.limit {
		return u.limit
	}
	return u.dist[t]
}

// togo estimates the cost from a node to the goal, blending the four tiles
// around it so that the estimate has no steps for the search to trip over.
func (u *guide) togo(l, c, r int32) float32 {
	g := u.gr
	x, y := c-tileSize/2, r-tileSize/2
	tc, tr := max(x, 0)/tileSize, max(y, 0)/tileSize
	tc, tr = min(tc, int32(g.tcols)-2), min(tr, int32(g.trows)-2)
	fx := float32(x-tc*tileSize) / tileSize
	fy := float32(y-tr*tileSize) / tileSize
	t := (l*int32(g.trows)+tr)*int32(g.tcols) + tc
	w := int32(g.tcols)
	a := u.val(t)*(1-fx) + u.val(t+1)*fx
	b := u.val(t+w)*(1-fx) + u.val(t+w+1)*fx
	return a*(1-fy) + b*fy - tileSize
}
