package autoroute

import "math"

// A* over the lattice, on flat arrays. Nothing here allocates per node and
// nothing compares strings: this loop runs tens of millions of times a board.

type heapItem struct {
	f float32
	n int32
}

// heap4 is a plain 4-ary min-heap; shallower than a binary one and kinder to
// the cache.
type heap4 []heapItem

func (h *heap4) push(f float32, n int32) {
	*h = append(*h, heapItem{f, n})
	a := *h
	i := len(a) - 1
	for i > 0 {
		p := (i - 1) / 4
		if a[p].f <= f {
			break
		}
		a[i] = a[p]
		i = p
	}
	a[i] = heapItem{f, n}
}

func (h *heap4) pop() heapItem {
	a := *h
	top := a[0]
	last := a[len(a)-1]
	a = a[:len(a)-1]
	*h = a
	if len(a) == 0 {
		return top
	}
	i := 0
	for {
		c := 4*i + 1
		if c >= len(a) {
			break
		}
		m := c
		for k := c + 1; k < c+4 && k < len(a); k++ {
			if a[k].f < a[m].f {
				m = k
			}
		}
		if a[m].f >= last.f {
			break
		}
		a[i] = a[m]
		i = m
	}
	a[i] = last
	return top
}

const (
	fromStart = 15
	fromVia   = 16 // fromVia+layer
)

// state is everything a search knows about a node, kept together so that
// looking at a neighbour costs one cache miss rather than four.
type state struct {
	cost float32
	seen uint32 // epoch<<1 | closed
	goal uint32 // epoch when the node is a goal
	from uint8
}

type searcher struct {
	st   []state
	g    *grid
	ban  []uint32  // cells where this net already has a hole too close
	hist []float32 // shared by every searcher; read-only while they run
	mark []uint32  // stamp de-duplication
	open heap4
	*guide

	epoch    uint32
	banEpoch uint32
	markE    uint32
	Expanded int
}

func newSearcher(g *grid, hist []float32) *searcher {
	return &searcher{g: g, st: make([]state, g.nodes),
		guide: newGuide(g),
		ban:   make([]uint32, g.cells), hist: hist, mark: make([]uint32, g.nodes)}
}

type cellBox struct{ c0, r0, c1, r1 int32 }

// onPlane reports whether a node lies in the plane of net own-1.
func (g *grid) onPlane(n, own int32) bool {
	l := n / int32(g.cells)
	return g.cover[l] != nil && g.cover[l][n-l*int32(g.cells)] == own
}

type searchArgs struct {
	net       int
	probes    [3]*probe
	sources   []int32
	boxes     []cellBox // where the goals are; empty = no guidance (planes)
	plane     bool      // reaching the net's own plane counts as arriving
	pfac      float32
	ease      float32 // how much of the history counts; 1 = all of it
	heur      float32
	guided    bool
	apart     float64  // how far apart this net's own drills must be, in nodes
	limit     *cellBox // stay inside; nil = anywhere
	hard      bool     // others' copper is a wall, not a price
	viaCost   float32
	wall      *wall   // patches this net has to go round
	wrongWay  float32 // extra cost factor for running against a layer's grain
	maxExpand int
}

// find returns the node path from a source to a goal, or nil.
func (s *searcher) find(a *searchArgs) []int32 {
	g := s.g
	own := int32(a.net + 1)
	trk, neck, via := a.probes[0], a.probes[1], a.probes[2]
	ep := s.epoch << 1
	s.open = s.open[:0]
	cols := int32(g.cols)
	cells := int32(g.cells)

	h := func(n int32) float32 {
		if len(a.boxes) == 0 {
			return 0
		}
		cell := n % cells
		c, r := cell%cols, cell/cols
		best := float32(math.MaxFloat32)
		for i := range a.boxes {
			b := &a.boxes[i]
			dx, dy := max(b.c0-c, c-b.c1, 0), max(b.r0-r, r-b.r1, 0)
			if dx < dy {
				dx, dy = dy, dx
			}
			if d := float32(dx) + 0.41421*float32(dy); d < best {
				best = d
			}
		}
		best *= a.heur
		if a.guided {
			if d := s.togo(n/cells, c, r); d > best {
				best = d
			}
		}
		return best
	}
	for _, n := range a.sources {
		s.st[n].seen = ep
		s.st[n].cost = 0
		s.st[n].from = fromStart
		s.open.push(h(n), n)
	}
	// state of a node for this net: 0 blocked, 1 full width, 2 necked
	fit := func(n int32) uint8 {
		if v := trk.fixed[n]; v == 0 || v == own {
			return 1
		}
		if neck != nil {
			if v := neck.fixed[n]; v == 0 || v == own {
				return 2
			}
		}
		return 0
	}
	pour := g.pourCost > 0 && g.patch != nil
	var step [8]int32
	for d := range step {
		step[d] = int32(dirY[d])*cols + int32(dirX[d])
	}

	for len(s.open) > 0 {
		cur := s.open.pop().n
		if s.st[cur].seen&1 == 1 {
			continue
		}
		s.st[cur].seen = ep | 1
		s.Expanded++
		if s.st[cur].goal == s.epoch || a.plane && g.onPlane(cur, own) {
			return s.trace(cur)
		}
		if a.maxExpand > 0 && s.Expanded > a.maxExpand {
			return nil
		}
		layer := cur / cells
		cell := cur - layer*cells
		base := s.st[cur].cost
		if a.limit != nil {
			if c, r := cell%cols, cell/cols; c < a.limit.c0 || c > a.limit.c1 || r < a.limit.r0 || r > a.limit.r1 {
				continue
			}
		}
		from := s.st[cur].from

		if g.signal[layer] {
			curFit := fit(cur)
			for d := 0; d < 8; d++ {
				var bend float32
				if from < 8 {
					t := (d - int(from) + 8) & 7
					if t > 4 {
						t = 8 - t
					}
					if t > 2 {
						continue // no acute corners
					}
					bend = float32(t) * 0.35
				}
				nx := cur + step[d]
				if s.st[nx].seen == ep|1 {
					continue
				}
				ft := fit(nx)
				if ft == 0 || a.wall != nil && a.wall.blocks(cells, cur, nx) {
					continue
				}
				pr := trk
				if (ft == 2 || curFit == 2) && neck != nil {
					pr = neck
				}
				if d < 4 {
					if pr.cut[cur]>>d&1 == 1 {
						continue
					}
				} else if pr.cut[nx]>>(d-4)&1 == 1 {
					continue
				}
				c := dirLen[d]
				o := pr.occ[nx]
				if a.hard || from == fromStart || pr != trk || curFit == 2 {
					// The node may have been entered at another width, through a
					// via, or not at all: it has to be clear at this one too.
					o = max(o, pr.occ[cur])
				}
				if o != 0 {
					if a.hard {
						continue
					}
					c *= 1 + a.pfac*float32(min(o, 8))
				}
				c *= 1 + a.ease*s.hist[nx]
				if pr != trk {
					c *= 3
				}
				c *= 1 + g.dear[layer]
				if a.wrongWay != 0 && (d&3 == 0) != (layer&1 == 0) && d&1 == 0 {
					c *= 1 + a.wrongWay
				}
				if pour && g.patch[layer] != nil {
					c += g.trespass(a.net, cur, nx)
				}
				s.relax(nx, base+c+bend, uint8(d), ep, h)
			}
		}

		// Through via: legal where its barrel clears everything on every layer.
		if from >= fromVia {
			continue
		}
		if v := via.fixed[cell]; v != 0 && v != own {
			continue
		}
		if s.ban[cell] == s.banEpoch || a.wall != nil && a.wall.via[cell] {
			continue
		}
		if s.drilledNear(cur, a.apart) {
			continue
		}
		c := a.viaCost
		if o := via.occ[cell]; o != 0 {
			if a.hard {
				continue
			}
			c *= 1 + a.pfac*float32(min(o, 8))
		}
		c *= 1 + a.ease*s.hist[cur]
		for l := int32(0); l < int32(g.layers); l++ {
			if l == layer || !g.signal[l] && !(a.plane && g.onPlane(l*cells+cell, own)) {
				continue
			}
			nx := l*cells + cell
			if s.st[nx].seen == ep|1 {
				continue
			}
			d := c
			if pour {
				d += g.trespass(a.net, cur, nx)
			}
			s.relax(nx, base+d, uint8(fromVia+layer), ep, h)
		}
	}
	return nil
}

// drilledNear reports whether the path leading to n already has a via closer
// than r nodes: drills need room between them even on the same net.
func (s *searcher) drilledNear(n int32, r float64) bool {
	g := s.g
	cells, cols := int32(g.cells), int32(g.cols)
	at := n % cells
	for i := 0; float64(i) < r+1; i++ {
		f := s.st[n].from
		if f == fromStart {
			return false
		}
		if f < fromVia {
			n -= int32(dirY[f]*g.cols + dirX[f])
			continue
		}
		c := n % cells
		if math.Hypot(float64(c%cols-at%cols), float64(c/cols-at/cols)) < r-1e-5 {
			return true
		}
		n = int32(f-fromVia)*cells + c
	}
	return false
}

func (s *searcher) relax(n int32, c float32, from uint8, ep uint32, h func(int32) float32) {
	if s.st[n].seen == ep && s.st[n].cost <= c {
		return
	}
	s.st[n].seen = ep
	s.st[n].cost = c
	s.st[n].from = from
	s.open.push(c+h(n), n)
}

func (s *searcher) trace(n int32) []int32 {
	g := s.g
	path := []int32{n}
	for s.st[n].from != fromStart {
		f := s.st[n].from
		if f >= fromVia {
			n = int32(f-fromVia)*int32(g.cells) + n%int32(g.cells)
		} else {
			n -= int32(dirY[f]*g.cols + dirX[f])
		}
		path = append(path, n)
	}
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	return path
}
