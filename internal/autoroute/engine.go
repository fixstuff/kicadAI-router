package autoroute

import (
	"fmt"
	"math"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Options steer a run. Zero values mean sensible defaults.
type Options struct {
	Pitch       float64       // lattice spacing, mm (0.1)
	ViaCost     float64       // what a via costs, in mm of track (2)
	MaxIter     int           // negotiation rounds (60)
	Polish      int           // clean-up passes after a legal result (2)
	WrongWay    float64       // cost factor for running against a layer's grain (0)
	PlaneCover  float64       // share of the board a pour must cover to be a plane (0.5)
	Planes      []string      // layers to treat as planes; nil = decide from the pours
	Grow        float64       // how fast sharing gets dearer each round (1.4)
	Cap         float64       // the dearest sharing gets (6)
	HistInc     float64       // what a node costs more after each fight over it (0.5)
	HistRad     float64       // how far around the fight that reaches, mm (0.2)
	Heur        float64       // search greed: 1 = shortest paths, more = faster (1.2)
	PlaneTracks float64       // let tracks onto plane layers at this extra cost factor; 0 = never
	PourCost    float64       // detour worth making to stay out of another net's small pour, mm; 0 = none
	MaxLength   []float64     // per net, the most track it may have, mm; 0 = any; nil = none has a limit
	Limit       time.Duration // stop improving after this long; the result is still legal
	Workers     int           // nets routed at once (one per CPU)
	Nets        []bool        // which nets to route; nil = all
	Log         func(format string, a ...any)
	FewerVias   float64    // once legal, what a signal via is worth in mm of track when tidying up; 0 = no such pass
	Record      *Recording // if set, filled with every trace laid and ripped up
}

type NetResult struct {
	Name    string
	Missing int // connections that could not be made
	Vias    int
	Length  float64
}

type Result struct {
	Tracks      []Track
	Vias        []Via
	Nets        []NetResult
	Connections int
	Missing     int
	Iterations  int
	Length      float64
	Planes      []string
	Expanded    int
	Cut         []CutPour   // small pours the routing split
	Lengths     []float64   // per net of the board, kept tracks included
	Over        []NetLength // nets longer than allowed
	Faults      []string    // rule breaches found by Check; always empty unless there is a bug
}

// path is one routed connection.
type path struct {
	nodes  []int32
	attach []*path // paths of the same net this one ends on
	stubs  []Pt    // anchor points for ends that are not on their pad
	stamps []stamp
}

type stamp struct {
	p     *probe
	at    []int32
	tiles []tileCount
}

type tileCount struct{ t, n int32 }

// term is one thing a net must reach, with the nodes that count as being there.
type term struct {
	nodes  []int32
	stub   *Pt
	plane  bool // already on the net's plane
	bounds cellBox
	copper []int // into Board.Copper
}

type netState struct {
	id     int
	terms  []term
	paths  []*path
	plane  bool
	size   float64
	missed int
	wall   *wall
	push   int // how hard it is being shortened
}

type engine struct {
	b    *Board
	g    *grid
	ws   []*searcher // one per worker
	hist []float32
	o    Options
	nets []*netState
	stop time.Time
	pre  []escape // off-grid ways out of pads, laid before routing starts

	rec     *recorder
	squeeze float64 // price of a signal via while they are being weeded out; 0 = the ordinary one

	discMu sync.RWMutex
	discs  map[int64]*[5][]int32 // radius (nm) -> node offsets: 4 step directions, point
}

type escape struct {
	tracks []Track
	node   int32 // where it hands over to the lattice
}

// Route plans copper for every selected net.
func Route(b *Board, o Options) (*Result, error) {
	if o.Pitch <= 0 {
		o.Pitch = 0.1
	}
	if o.ViaCost <= 0 {
		o.ViaCost = 2
	}
	if o.MaxIter <= 0 {
		o.MaxIter = 60
	}
	if o.PlaneCover <= 0 {
		o.PlaneCover = 0.5
	}
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	if o.Cap <= 0 {
		o.Cap = 6
	}
	if o.HistInc <= 0 {
		o.HistInc = 0.5
	}
	if o.HistRad <= 0 {
		o.HistRad = 0.2
	}
	if o.Grow <= 1 {
		o.Grow = 1.4
	}
	if o.Heur <= 0 {
		o.Heur = 1.2
	}
	if o.Nets == nil {
		o.Nets = make([]bool, len(b.Nets))
		for i := range o.Nets {
			o.Nets[i] = true
		}
	}
	start := time.Now()
	if log := o.Log; true {
		o.Log = func(f string, a ...any) { log("%6.1fs  "+f, append([]any{time.Since(start).Seconds()}, a...)...) }
	}
	if len(b.Edge) == 0 {
		return nil, fmt.Errorf("the board has no outline")
	}
	e := &engine{b: b, o: o, g: newGrid(b, o.Pitch, o.Nets, o.PlaneCover, o.Planes, o.PlaneTracks), discs: map[int64]*[5][]int32{}}
	e.g.pourCost = float32(o.PourCost / o.Pitch)
	if o.Limit > 0 {
		e.stop = start.Add(o.Limit)
	}
	if o.Record != nil {
		e.rec = &recorder{to: o.Record, ids: map[*path]int{}, live: map[int][]*path{}}
	}
	e.escapes()
	e.hist = make([]float32, e.g.nodes)
	if o.Workers <= 0 {
		o.Workers = runtime.NumCPU()
	}
	// About 20 bytes a node each; stay under 2 GB on a big board.
	o.Workers = max(1, min(o.Workers, 2<<30/(20*e.g.nodes)))
	for i := 0; i < o.Workers; i++ {
		e.ws = append(e.ws, newSearcher(e.g, e.hist))
	}
	e.buildNets()
	res := &Result{}
	for l := range e.g.signal {
		if e.g.cover[l] != nil {
			res.Planes = append(res.Planes, b.Layers[l])
		}
	}
	for _, n := range e.nets {
		res.Connections += len(n.terms) - 1
	}
	o.Log("grid %dx%dx%d at %.3f mm, %d nets, %d connections, planes %v",
		e.g.cols, e.g.rows, e.g.layers, o.Pitch, len(e.nets), res.Connections, res.Planes)

	res.Iterations = e.negotiate(1, o.MaxIter, nil)
	for _, n := range e.nets {
		if n.missed > 0 {
			o.Log("no way through for %s even with the board empty (%d of %d terminals have no usable node)",
				b.Nets[n.id].Name, func() (k int) {
					for _, t := range n.terms {
						if len(t.nodes) == 0 && !t.plane {
							k++
						}
					}
					return
				}(), len(n.terms))
		}
	}
	e.stage("making it legal")
	e.legalise()
	o.Log("legal")
	e.spare()
	for i := 0; i < o.Polish && !e.late(0); i++ {
		e.stage("polishing")
		e.polish()
	}
	e.fewerVias()
	o.Log("polished, %d nodes searched", e.expanded())
	e.spare() // polishing may have slipped a track past a neck
	e.stage("finishing")
	e.shorten()
	e.spare() // and so may shortening
	e.mend()
	e.emit(res)
	e.cutPours(res)
	e.measure(res)
	res.Faults = Check(b, res)
	res.Expanded = e.expanded()
	return res, nil
}

// --- what has to be connected -------------------------------------------------

func (e *engine) buildNets() {
	b, g := e.b, e.g
	items := make([][]int, len(b.Nets))
	for i := range b.Items {
		n := b.Items[i].Net
		if e.o.Nets[n] {
			items[n] = append(items[n], i)
		}
	}
	copper := make([][]int, len(b.Items))
	for i := range b.Copper {
		if it := b.Copper[i].Item; it >= 0 {
			copper[it] = append(copper[it], i)
		}
	}
	for n, its := range items {
		if len(its) < 2 {
			continue
		}
		// Items already touching each other are one terminal.
		root := make([]int, len(its))
		for i := range root {
			root[i] = i
		}
		var find func(int) int
		find = func(i int) int {
			if root[i] != i {
				root[i] = find(root[i])
			}
			return root[i]
		}
		boxes := make([]box, len(its))
		for i, it := range its {
			bb := box{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
			for _, c := range copper[it] {
				q := b.Copper[c].Shape.bounds()
				bb = box{math.Min(bb.x0, q.x0), math.Min(bb.y0, q.y0), math.Max(bb.x1, q.x1), math.Max(bb.y1, q.y1)}
			}
			boxes[i] = bb
		}
		for i := range its {
			for j := 0; j < i; j++ {
				if find(i) == find(j) || boxes[i].x0 > boxes[j].x1 || boxes[j].x0 > boxes[i].x1 ||
					boxes[i].y0 > boxes[j].y1 || boxes[j].y0 > boxes[i].y1 {
					continue
				}
				if e.touch(copper[its[i]], copper[its[j]]) {
					root[find(i)] = find(j)
				}
			}
		}
		groups := map[int][]int{}
		var order []int
		for i := range its {
			r := find(i)
			if groups[r] == nil {
				order = append(order, r)
			}
			groups[r] = append(groups[r], its[i])
		}
		ns := &netState{id: n, plane: g.planes[n]}
		var bb box
		for k, r := range order {
			t := e.terminal(n, groups[r], copper)
			ns.terms = append(ns.terms, t)
			p := b.Items[groups[r][0]].At
			if k == 0 {
				bb = box{p.X, p.Y, p.X, p.Y}
			}
			bb = box{math.Min(bb.x0, p.X), math.Min(bb.y0, p.Y), math.Max(bb.x1, p.X), math.Max(bb.y1, p.Y)}
		}
		if len(ns.terms) < 2 {
			continue
		}
		ns.size = bb.x1 - bb.x0 + bb.y1 - bb.y0
		if ns.plane {
			ns.size = 0
		}
		e.nets = append(e.nets, ns)
	}
	sort.SliceStable(e.nets, func(i, j int) bool { return e.nets[i].size < e.nets[j].size })
}

func (e *engine) touch(a, b []int) bool {
	for _, i := range a {
		for _, j := range b {
			x, y := &e.b.Copper[i], &e.b.Copper[j]
			if x.Layers&y.Layers != 0 && Overlap(&x.Shape, &y.Shape) {
				return true
			}
		}
	}
	return false
}

func (g *grid) usable(net, class, node int) bool {
	own := int32(net + 1)
	for _, p := range g.byClass[class][:2] {
		if p != nil && (p.fixed[node] == 0 || p.fixed[node] == own) {
			return true
		}
	}
	return false
}

func (e *engine) terminal(net int, items []int, copper [][]int) term {
	g, b := e.g, e.b
	class := b.Nets[net].Class
	var t term
	add := func(n int) { t.nodes = append(t.nodes, int32(n)) }
	for _, it := range items {
		for _, ci := range copper[it] {
			c := &b.Copper[ci]
			// Aim for the middle of the copper, not its rim: keep the nodes at
			// least 60 % as deep as the deepest.
			type cand struct {
				cell int
				d    float64
			}
			var cs []cand
			deep := 0.0
			g.over(c.Shape.bounds(), 0, func(cell int, p Pt) {
				if d := -c.Shape.dist(p); d > 1e-3 {
					cs = append(cs, cand{cell, d})
					deep = math.Max(deep, d)
				}
			})
			for _, x := range cs {
				if x.d < 0.6*deep {
					continue
				}
				for l := 0; l < g.layers; l++ {
					if c.Layers>>l&1 == 0 {
						continue
					}
					if !g.signal[l] {
						continue
					}
					if g.usable(net, class, l*g.cells+x.cell) {
						add(l*g.cells + x.cell)
					}
				}
			}
		}
	}
	if len(t.nodes) == 0 {
		// Smaller than the lattice, or walled in at its centre: start from the
		// closest usable node and tie it to the pad with a stub.
		it := &b.Items[items[0]]
		best, bestN := 0.36, -1
		g.over(box{it.At.X, it.At.Y, it.At.X, it.At.Y}, 0.4, func(cell int, p Pt) {
			d := p.dist(it.At)
			if d >= best {
				return
			}
			for l := 0; l < g.layers; l++ {
				if it.Layers>>l&1 == 1 && g.signal[l] && g.usable(net, class, l*g.cells+cell) {
					best, bestN = d, l*g.cells+cell
				}
			}
		})
		if bestN >= 0 {
			add(bestN)
			at := it.At
			t.stub = &at
		}
	}
	for _, it := range items {
		t.copper = append(t.copper, copper[it]...)
	}
	t.plane = e.reaches(&netState{id: net}, &t)
	t.bounds = nowhere
	for _, n := range t.nodes {
		c, r := n%int32(g.cells)%int32(g.cols), n%int32(g.cells)/int32(g.cols)
		t.bounds = cellBox{min(t.bounds.c0, c), min(t.bounds.r0, r), max(t.bounds.c1, c), max(t.bounds.r1, r)}
	}
	return t
}

// escapes gives pads that the lattice misses a short exact track out to a node
// that works. On a fine-pitch part the only legal centre line may fall between
// two rows of nodes; the way out along the pad is still there, just off grid.
// The stub becomes fixed copper of the pad's net, so nobody else can close it.
func (e *engine) escapes() {
	b, g := e.b, e.g
	byNet := make([][]int, len(b.Nets))
	for i := range b.Items {
		if it := &b.Items[i]; it.Pad && e.o.Nets[it.Net] {
			byNet[it.Net] = append(byNet[it.Net], i)
		}
	}
	copper := make([][]int, len(b.Items))
	for i := range b.Copper {
		if it := b.Copper[i].Item; it >= 0 {
			copper[it] = append(copper[it], i)
		}
	}
	fixed := len(b.Copper)
	for net, its := range byNet {
		if len(its) < 2 {
			continue
		}
		for _, i := range its {
			it := &b.Items[i]
			if t := e.terminal(net, []int{i}, copper); len(t.nodes) > 0 && t.stub == nil || t.plane {
				continue
			}
			pr := g.byClass[b.Nets[net].Class]
			p := pr[0]
			if pr[1] != nil {
				p = pr[1]
			}
			clear := func(l int, u, v Pt) bool {
				for _, x := range b.Edge {
					if segSegDist(u, v, x.A, x.B) < b.Rules.EdgeClear+p.half-1e-4 {
						return false
					}
				}
				for hi := range b.Holes {
					h := &b.Holes[hi]
					if h.Net != net && h.Shape.distSeg(u, v) < math.Max(b.Rules.HoleClear, h.Clear)+p.half-1e-4 {
						return false
					}
				}
				for ki := range b.Keepouts {
					k := &b.Keepouts[ki]
					if s := (Shape{Pts: k.Poly}); k.Tracks && k.Layers>>l&1 == 1 && s.distSeg(u, v) < p.half-1e-4 {
						return false
					}
				}
				bb := box{math.Min(u.X, v.X), math.Min(u.Y, v.Y), math.Max(u.X, v.X), math.Max(u.Y, v.Y)}
				for ci := range b.Copper {
					c := &b.Copper[ci]
					if c.Net == net || c.Layers>>l&1 == 0 {
						continue
					}
					need := pairClear(b, p, c) + p.half
					q := c.Shape.bounds()
					if q.x0 > bb.x1+need || bb.x0 > q.x1+need || q.y0 > bb.y1+need || bb.y0 > q.y1+need {
						continue
					}
					if c.Shape.distSeg(u, v) < need-1e-4 {
						return false
					}
				}
				return true
			}
			best := 3.0
			var stub []Track
			var stubNode int32
			for l := 0; l < g.layers; l++ {
				if it.Layers>>l&1 == 0 || !g.signal[l] {
					continue
				}
				for d := 0; d < 8; d++ {
					ux, uy := float64(dirX[d]), float64(dirY[d])
					n := math.Hypot(ux, uy)
					for r := g.pitch / 2; r < best; r += g.pitch / 2 {
						at := Pt{it.At.X + ux/n*r, it.At.Y + uy/n*r}
						if !clear(l, it.At, at) {
							break // blocked along this line; further out is no better
						}
						// The nudge settles ties the same way for every pad, so a
						// row of them steps sideways together, not into each other.
						c, rw := g.near(Pt{at.X + 1e-3, at.Y + 1e-3})
						c2, r2 := g.near(Pt{2*at.X - g.at(rw*g.cols+c).X, 2*at.Y - g.at(rw*g.cols+c).Y})
						for _, node := range [2]int{rw*g.cols + c, r2*g.cols + c2} {
							w := g.at(node)
							if r >= best || !g.usable(net, b.Nets[net].Class, l*g.cells+node) || !clear(l, at, w) {
								continue
							}
							best = r
							stubNode = int32(l*g.cells + node)
							stub = []Track{{it.At, at, 2 * p.half, l, net}}
							if at.dist(w) > 1e-6 {
								stub = append(stub, Track{at, w, 2 * p.half, l, net})
							}
						}
					}
				}
			}
			for _, t := range stub {
				b.Copper = append(b.Copper, Copper{Shape: Shape{Pts: []Pt{t.A, t.B}, R: t.Width / 2},
					Layers: 1 << t.Layer, Net: net, Item: i})
				copper[i] = append(copper[i], len(b.Copper)-1)
				for _, q := range g.probes {
					g.addCopper(b, q, &b.Copper[len(b.Copper)-1])
				}
			}
			if stub != nil {
				e.pre = append(e.pre, escape{stub, stubNode})
			}
		}
	}
	if len(e.pre) > 0 {
		e.o.Log("%d off-grid tracks laid to let fine-pitch pads out", len(b.Copper)-fixed)
	}
}

// --- copper bookkeeping ---------------------------------------------------------

func (e *engine) offsets(radius float64) *[5][]int32 {
	k := int64(math.Round(radius * 1e6))
	e.discMu.RLock()
	o := e.discs[k]
	e.discMu.RUnlock()
	if o != nil {
		return o
	}
	r := radius/e.g.pitch - 1e-5
	n := int(math.Ceil(r)) + 1
	var out [5][]int32
	for d := 0; d < 5; d++ {
		var a, b Pt
		if d < 4 {
			b = Pt{float64(dirX[d]), float64(dirY[d])}
		}
		for y := -n; y <= n; y++ {
			for x := -n; x <= n; x++ {
				if segDist(Pt{float64(x), float64(y)}, a, b) < r {
					out[d] = append(out[d], int32(y*e.g.cols+x))
				}
			}
		}
	}
	e.discMu.Lock()
	e.discs[k] = &out
	e.discMu.Unlock()
	return &out
}

func (e *engine) probesOf(net int) [3]*probe { return e.g.byClass[e.b.Nets[net].Class] }

func (g *grid) stepProbe(pr [3]*probe, net int, a, b int32) *probe {
	own := int32(net + 1)
	if pr[1] == nil {
		return pr[0]
	}
	for _, n := range [2]int32{a, b} {
		if v := pr[0].fixed[n]; v != 0 && v != own {
			return pr[1]
		}
	}
	return pr[0]
}

func dirOf(g *grid, a, b int32) int {
	for d := 0; d < 8; d++ {
		if b-a == int32(dirY[d]*g.cols+dirX[d]) {
			return d
		}
	}
	return -1
}

// makeStamps works out, once per path, every node the path's copper denies to
// every kind of probe.
func (e *engine) makeStamps(s *searcher, net int, p *path) {
	g := e.g
	pr := e.probesOf(net)
	r := e.b.Rules
	cells := int32(g.cells)
	for _, q := range g.probes {
		clr := math.Max(math.Max(q.clear, pr[0].clear), r.MinClear)
		s.markE++
		var at []int32
		put := func(base int32, offs []int32) {
			for _, o := range offs {
				n := base + o
				if s.mark[n] != s.markE {
					s.mark[n] = s.markE
					at = append(at, n)
				}
			}
		}
		if len(p.nodes) == 1 {
			continue
		}
		// Between two nodes that are both far enough from a point, a step can
		// pass a little closer to it than either. So points — vias, corners and
		// track ends — reach half a diagonal step further.
		roundOff := func(need float64) []int32 {
			return e.offsets(math.Sqrt(need*need + g.pitch*g.pitch/2))[4]
		}
		lastDir := -1
		for i := 1; i < len(p.nodes); i++ {
			a, b := p.nodes[i-1], p.nodes[i]
			la, lb := a/cells, b/cells
			if la != lb {
				v := pr[2]
				need := math.Max(clr+v.half+q.half, r.HoleClear+v.drill/2+q.half)
				if q.kind == viaProbe {
					need = math.Max(need, math.Max(r.HoleClear+q.drill/2+v.half, r.HoleToHole+q.drill/2+v.drill/2))
					put(a%cells, e.offsets(need)[4])
				} else {
					for l := int32(0); l < int32(g.layers); l++ {
						if g.signal[l] {
							put(l*cells+a%cells, roundOff(need))
						}
					}
				}
				lastDir = -1
				continue
			}
			w := g.stepProbe(pr, net, a, b)
			need := clr + w.half + q.half
			d := dirOf(g, a, b)
			from := a
			turn := d != lastDir
			lastDir = d
			if d >= 4 {
				d -= 4
				from = b
			}
			if q.kind == viaProbe {
				need = math.Max(need, r.HoleClear+q.drill/2+w.half)
				from %= cells
			}
			put(from, e.offsets(need)[d])
			if q.kind != viaProbe {
				if turn {
					put(a, roundOff(need))
				}
				if i == len(p.nodes)-1 || p.nodes[i+1]/cells != lb {
					put(b, roundOff(need))
				}
			}
		}
		p.stamps = append(p.stamps, stamp{q, at, s.tally(at)})
	}
}

func (e *engine) lay(n *netState) {
	e.note(n)
	for _, p := range n.paths {
		for _, s := range p.stamps {
			for _, i := range s.at {
				s.p.occ[i]++
			}
			for _, t := range s.tiles {
				s.p.tocc[t.t] += t.n
			}
		}
	}
}

func (e *engine) lift(n *netState) {
	for _, p := range n.paths {
		for _, s := range p.stamps {
			for _, i := range s.at {
				s.p.occ[i]--
			}
			for _, t := range s.tiles {
				s.p.tocc[t.t] -= t.n
			}
		}
	}
}

// conflicts counts the nodes of p that sit too close to other nets' copper.
// The net's own copper must be lifted. With inc > 0 those nodes also become
// permanently dearer, which is what stops two nets trading places forever.
func (e *engine) conflicts(net int, p *path, inc float32) int {
	pr := e.probesOf(net)
	cells := int32(e.g.cells)
	k := 0
	var around []int32
	if inc > 0 {
		around = e.offsets(e.o.HistRad)[4]
	}
	dearer := func(n int32) {
		for _, o := range around {
			e.hist[n+o] += inc / float32(len(around)) * 4
		}
	}
	for i := 1; i < len(p.nodes); i++ {
		a, b := p.nodes[i-1], p.nodes[i]
		if a/cells != b/cells {
			if pr[2].occ[a%cells] > 0 {
				k++
				dearer(a)
				dearer(b)
			}
			continue
		}
		q := e.g.stepProbe(pr, net, a, b)
		if q.occ[b] > 0 || q.occ[a] > 0 {
			k++
			dearer(b)
		}
	}
	return k
}

// drop removes the given paths and everything of the net hanging off them.
func drop(n *netState, bad map[*path]bool) {
	for again := true; again; {
		again = false
		for _, p := range n.paths {
			if bad[p] {
				continue
			}
			for _, q := range p.attach {
				if bad[q] {
					bad[p] = true
					again = true
				}
			}
		}
	}
	keep := n.paths[:0:0]
	for _, p := range n.paths {
		if !bad[p] {
			keep = append(keep, p)
		}
	}
	n.paths = keep
}

// --- connecting one net -----------------------------------------------------------

// group sorts a net's terminals, then its paths, into connected pieces: two of
// them are in one piece if find gives them the same number. onPlane marks the
// ones that reach the net's plane, which joins them too.
func (e *engine) group(n *netState) (find func(int) int, onPlane []bool) {
	g := e.g
	total := len(n.terms) + len(n.paths)
	root := make([]int, total)
	for i := range root {
		root[i] = i
	}
	find = func(i int) int {
		if root[i] != i {
			root[i] = find(root[i])
		}
		return root[i]
	}
	at := map[int32]int{}
	for i, t := range n.terms {
		for _, x := range t.nodes {
			at[x] = i
		}
	}
	onPlane = make([]bool, total)
	for i, t := range n.terms {
		onPlane[i] = t.plane
	}
	for k, p := range n.paths {
		i := len(n.terms) + k
		for _, x := range e.contact(p) {
			if j, ok := at[x]; ok {
				root[find(i)] = find(j)
			} else {
				at[x] = i
			}
			if n.plane && g.onPlane(x, int32(n.id+1)) {
				onPlane[i] = true
			}
		}
	}
	return find, onPlane
}

// open counts the connections a net still lacks, from the copper it has.
func (e *engine) open(n *netState) int {
	find, onPlane := e.group(n)
	pieces := map[int]bool{}
	plane := map[int]bool{}
	for i, p := range onPlane {
		if p {
			plane[find(i)] = true
		}
	}
	for i := range n.terms {
		if r := find(i); plane[r] {
			pieces[-1] = true
		} else {
			pieces[r] = true
		}
	}
	return len(pieces) - 1
}

// connect completes a net from whatever terminals and paths it has. The net's
// own copper must be lifted. It returns the number of connections it could not
// make.
func (e *engine) connect(s *searcher, n *netState, pfac float32, hard bool, limit *cellBox) int {
	g := e.g
	cells := int32(g.cells)
	pr := e.probesOf(n.id)

	// Group terminals and surviving paths into connected pieces.
	type piece struct {
		terms []int
		paths []*path
		plane bool
	}
	total := len(n.terms) + len(n.paths)
	find, onPlane := e.group(n)
	s.banEpoch++
	banVias := func(p *path) {
		r := e.b.Rules.HoleToHole + pr[2].drill
		for i := 1; i < len(p.nodes); i++ {
			if a := p.nodes[i-1]; a/cells != p.nodes[i]/cells {
				for _, o := range e.offsets(r)[4] {
					s.ban[a%cells+o] = s.banEpoch
				}
			}
		}
	}
	for _, p := range n.paths {
		banVias(p)
	}
	groups := map[int]*piece{}
	var order []*piece
	for i := 0; i < total; i++ {
		r := find(i)
		q := groups[r]
		if q == nil {
			q = &piece{}
			groups[r] = q
			order = append(order, q)
		}
		if i < len(n.terms) {
			q.terms = append(q.terms, i)
		} else {
			q.paths = append(q.paths, n.paths[i-len(n.terms)])
		}
		q.plane = q.plane || onPlane[i]
	}
	// A pad with no way out cannot be searched for, only reported.
	missed := 0
	live := order[:0]
	for _, q := range order {
		reach := q.plane || len(q.paths) > 0
		for _, t := range q.terms {
			reach = reach || len(n.terms[t].nodes) > 0
		}
		if reach {
			live = append(live, q)
		} else {
			missed++
		}
	}
	order = live
	nodesOf := func(q *piece, fn func(int32)) {
		for _, t := range q.terms {
			for _, x := range n.terms[t].nodes {
				fn(x)
			}
		}
		for _, p := range q.paths {
			for _, x := range e.contact(p) {
				fn(x)
			}
		}
	}
	boxOf := func(q *piece) cellBox {
		b := nowhere
		nodesOf(q, func(x int32) {
			c, r := x%cells%int32(g.cols), x%cells/int32(g.cols)
			b = cellBox{min(b.c0, c), min(b.r0, r), max(b.c1, c), max(b.r1, r)}
		})
		return b
	}
	merge := func(a, b *piece) {
		a.terms = append(a.terms, b.terms...)
		a.paths = append(a.paths, b.paths...)
		a.plane = a.plane || b.plane
	}

	// Everything on the plane is one piece already.
	var tree *piece
	var rest []*piece
	for _, q := range order {
		if q.plane {
			if tree == nil {
				tree = q
			} else {
				merge(tree, q)
			}
		} else {
			rest = append(rest, q)
		}
	}
	ease := n.ease()
	args := searchArgs{net: n.id, heur: float32(e.o.Heur), probes: pr, pfac: pfac * ease, ease: ease, hard: hard, limit: limit, wall: n.wall,
		apart:   (e.b.Rules.HoleToHole + pr[2].drill) / g.pitch,
		viaCost: float32(e.viaCost(n)/g.pitch) * ease, wrongWay: float32(e.o.WrongWay)}
	if n.push > 0 {
		args.heur = 1 // the shortest way, not one found fast
	}

	record := func(nodes []int32, from, to *piece) *path {
		p := &path{nodes: nodes}
		for k, x := range []int32{nodes[0], nodes[len(nodes)-1]} {
			q := []*piece{from, to}[k]
			if q == nil {
				continue
			}
			hit := false
			for _, t := range q.terms {
				for _, y := range n.terms[t].nodes {
					if x == y {
						hit = true
						if st := n.terms[t].stub; st != nil {
							p.stubs = append(p.stubs, *st, g.at(int(x%cells)))
						}
						break
					}
				}
			}
			if hit {
				continue
			}
			for _, o := range q.paths {
				for _, y := range e.contact(o) {
					if x == y {
						p.attach = append(p.attach, o)
						hit = true
						break
					}
				}
				if hit {
					break
				}
			}
		}
		e.makeStamps(s, n.id, p)
		banVias(p)
		n.paths = append(n.paths, p)
		return p
	}

	if n.plane {
		// Each piece finds its own way down to the plane, or to something of
		// this net that is already on it.
		for _, q := range rest {
			s.epoch++
			args.sources = args.sources[:0]
			nodesOf(q, func(x int32) { args.sources = append(args.sources, x) })
			if tree != nil {
				nodesOf(tree, func(x int32) { s.st[x].goal = s.epoch })
			}
			args.plane = true
			args.boxes = nil
			nodes := s.find(&args)
			if nodes == nil {
				missed++
				continue
			}
			p := record(nodes, q, tree)
			q.paths = append(q.paths, p)
			q.plane = true
			if tree == nil {
				tree = q
			} else {
				merge(tree, q)
			}
		}
		n.missed = missed
		return missed
	}

	if tree != nil {
		rest = append([]*piece{tree}, rest...)
	}
	if len(rest) == 0 {
		n.missed = missed
		return missed
	}
	tree, rest = rest[0], rest[1:]
	for len(rest) > 0 {
		s.epoch++
		args.sources = args.sources[:0]
		nodesOf(tree, func(x int32) { args.sources = append(args.sources, x) })
		tb := boxOf(tree)
		type tgt struct {
			b cellBox
			d int32
		}
		var ts []tgt
		s.guide.begin()
		for _, q := range rest {
			nodesOf(q, func(x int32) { s.st[x].goal = s.epoch; s.aim(x) })
			b := boxOf(q)
			ts = append(ts, tgt{b, max(b.c0-tb.c1, tb.c0-b.c1, 0) + max(b.r0-tb.r1, tb.r0-b.r1, 0)})
		}
		sort.Slice(ts, func(i, j int) bool { return ts[i].d < ts[j].d })
		args.boxes = args.boxes[:0]
		for i := 0; i < len(ts) && i < 8; i++ {
			args.boxes = append(args.boxes, ts[i].b)
		}
		args.guided = s.guide.spread(&args)
		nodes := s.find(&args)
		if nodes == nil {
			// The tree is walled in; try to connect the others among themselves.
			missed++
			tree, rest = rest[0], rest[1:]
			continue
		}
		end := nodes[len(nodes)-1]
		k := -1
		for i, q := range rest {
			nodesOf(q, func(x int32) {
				if x == end {
					k = i
				}
			})
			if k >= 0 {
				break
			}
		}
		q := rest[k]
		p := record(nodes, tree, q)
		tree.paths = append(tree.paths, p)
		merge(tree, q)
		rest = append(rest[:k:k], rest[k+1:]...)
	}
	n.missed = missed
	return missed
}

// contact lists the nodes another path may join: every node of the path, and
// at a via the node on every signal layer.
func (e *engine) contact(p *path) []int32 {
	cells := int32(e.g.cells)
	out := append([]int32(nil), p.nodes...)
	for i := 1; i < len(p.nodes); i++ {
		if a := p.nodes[i-1]; a/cells != p.nodes[i]/cells {
			for l := int32(0); l < int32(e.g.layers); l++ {
				if e.g.signal[l] {
					out = append(out, l*cells+a%cells)
				}
			}
		}
	}
	return out
}

// --- the whole board ----------------------------------------------------------------

// batches calls work for every net, several at a time. prepare runs alone, in
// order: it says whether the net needs work and within which cells. Nets only
// run together when those areas are apart, since they cannot see each other
// while they do. The grouping depends only on the board, so the same input
// always gives the same routes.
func (e *engine) batches(prepare func(*netState) (cellBox, bool), work func(*searcher, *netState), finish func(*netState),
	begin func(*netState), size int, together bool) {
	pending := append([]*netState(nil), e.nets...)
	gap := int32(3 / e.g.pitch)
	area := map[*netState]cellBox{}
	for len(pending) > 0 {
		var batch, later []*netState
		var taken []cellBox
		tries := 0
		for i, n := range pending {
			if len(batch) == size || tries > 80 {
				later = append(later, pending[i:]...)
				break
			}
			bx, known := area[n]
			if !known {
				var need bool
				if bx, need = prepare(n); !need {
					continue
				}
				area[n] = bx
			}
			clash := false
			for _, m := range taken {
				clash = clash || !together && bx.c0-gap <= m.c1 && m.c0-gap <= bx.c1 && bx.r0-gap <= m.r1 && m.r0-gap <= bx.r1
			}
			if clash {
				tries++
				later = append(later, n)
				continue
			}
			begin(n)
			taken = append(taken, bx)
			batch = append(batch, n)
		}
		pending = later
		var wg sync.WaitGroup
		var next atomic.Int32
		for w := 0; w < min(len(e.ws), len(batch)); w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					i := int(next.Add(1)) - 1
					if i >= len(batch) {
						return
					}
					work(e.ws[w], batch[i])
				}
			}()
		}
		wg.Wait()
		for _, n := range batch {
			finish(n)
		}
	}
}

// late reports whether the time limit is up, but for the given share of it kept
// back for later work.
func (e *engine) late(keep float64) bool {
	return !e.stop.IsZero() && time.Now().After(e.stop.Add(-time.Duration(keep*float64(e.o.Limit))))
}

func (e *engine) expanded() int {
	t := 0
	for _, w := range e.ws {
		t += w.Expanded
	}
	return t
}

// rivals finds every connection whose copper is what another one is in conflict
// with.
func (e *engine) rivals(out map[*path]bool) {
	type spot struct {
		p *probe
		n int32
	}
	spots := map[spot]bool{}
	cells := int32(e.g.cells)
	for _, n := range e.nets {
		e.lift(n)
		pr := e.probesOf(n.id)
		for _, p := range n.paths {
			for i := 1; i < len(p.nodes); i++ {
				a, b := p.nodes[i-1], p.nodes[i]
				if a/cells != b/cells {
					if pr[2].occ[a%cells] > 0 {
						spots[spot{pr[2], a % cells}] = true
					}
					continue
				}
				q := e.g.stepProbe(pr, n.id, a, b)
				for _, x := range [2]int32{a, b} {
					if q.occ[x] > 0 {
						spots[spot{q, x}] = true
					}
				}
			}
		}
		e.lay(n)
	}
	if len(spots) == 0 {
		return
	}
	for _, n := range e.nets {
		for _, p := range n.paths {
			for _, s := range p.stamps {
				for _, x := range s.at {
					if spots[spot{s.p, x}] {
						out[p] = true
					}
				}
			}
		}
	}
}

func (b cellBox) with(o cellBox) cellBox {
	return cellBox{min(b.c0, o.c0), min(b.r0, o.r0), max(b.c1, o.c1), max(b.r1, o.r1)}
}

var nowhere = cellBox{math.MaxInt32, math.MaxInt32, math.MinInt32, math.MinInt32}

func (e *engine) boxOf(p *path) cellBox {
	b := nowhere
	for _, n := range p.nodes {
		cell := n % int32(e.g.cells)
		c, r := cell%int32(e.g.cols), cell/int32(e.g.cols)
		b = b.with(cellBox{c, r, c, r})
	}
	return b
}

// negotiate routes every net as if others' copper were merely expensive, then
// keeps ripping up the connections that ended too close together, each round
// dearer than the last, until nothing is in conflict. From round 2 on it starts
// with the routes there are; evict lists connections told to move although
// nothing is wrong with them.
func (e *engine) negotiate(from, to int, evict map[*path]bool) int {
	pfac := float32(0.5)
	last := len(e.nets)
	stuck := 0
	limit := float32(e.o.Cap)
	if from > 1 {
		pfac, last = limit, len(evict)
	} else {
		evict = map[*path]bool{}
	}
	for it := from; it <= to; it++ {
		redone, missing := 0, 0
		// While many nets are in dispute a few of them can move at once, unseen
		// by each other; whatever they collide on is settled next round. The
		// last few have to take turns, or two of them can dodge the same way
		// for ever.
		busy, size := last > 24, 24
		e.stage(fmt.Sprintf("round %d", it))
		if busy && it > 1 {
			size = 8
		}
		e.batches(func(n *netState) (cellBox, bool) {
			if it == 1 {
				// Nobody has any copper yet, so there is little to be blind to:
				// run in groups regardless of where the nets are.
				return cellBox{}, true
			}
			e.lift(n)
			area := nowhere
			for _, p := range n.paths {
				if evict[p] || e.conflicts(n.id, p, 0) > 0 {
					area = area.with(e.boxOf(p))
				}
			}
			e.lay(n)
			return area, area != nowhere
		}, func(s *searcher, n *netState) {
			e.connect(s, n, pfac, false, nil)
		}, func(n *netState) {
			redone++
			e.lay(n)
		}, func(n *netState) {
			if it == 1 {
				return
			}
			// Its rivals may have moved since the area was worked out, in which
			// case nothing is dropped and connect has nothing to do.
			e.lift(n)
			bad := map[*path]bool{}
			for _, p := range n.paths {
				if e.conflicts(n.id, p, float32(e.o.HistInc)) > 0 || evict[p] {
					e.fights(n.id, p)
					bad[p] = true
				}
			}
			drop(n, bad)
			e.note(n)
		}, size, busy)
		for _, n := range e.nets {
			missing += n.missed
		}
		e.o.Log("round %d: %d nets rerouted, %d impossible, %d nodes searched", it, redone, missing, e.expanded())
		clear(evict)
		if it > 3 && redone >= last {
			stuck++
		}
		if stuck == 2 {
			// Going round in circles: the ones moving have nowhere to go, and
			// the ones in their way see no reason to budge. Give them one.
			stuck = 0
			limit = min(limit*2, 200)
			e.rivals(evict)
		}
		last = redone
		if it > 1 && redone == 0 {
			return it
		}
		if e.late(0.3) {
			return it
		}
		pfac = min(pfac*float32(e.o.Grow), limit)
	}
	return to
}

// legalise removes whatever is still in conflict, worst first, and retries it
// with other nets' copper as walls. What remains is legal by construction; what
// could not be placed is reported missing rather than drawn wrong.
//
// One pass is enough: copper only ever comes off, so a connection found clear
// when its turn comes stays clear.
func (e *engine) legalise() {
	type fight struct {
		n *netState
		p *path
		k int
	}
	var fs []fight
	for _, n := range e.nets {
		e.lift(n)
		for _, p := range n.paths {
			if k := e.conflicts(n.id, p, 0); k > 0 {
				fs = append(fs, fight{n, p, k})
			}
		}
		e.lay(n)
	}
	sort.SliceStable(fs, func(i, j int) bool { return fs[i].k > fs[j].k })
	for _, f := range fs {
		e.lift(f.n)
		if e.conflicts(f.n.id, f.p, 0) > 0 {
			at := e.g.at(int(f.p.nodes[len(f.p.nodes)/2]) % e.g.cells)
			e.o.Log("  gave up on a %s connection near %.1f,%.1f", e.b.Nets[f.n.id].Name, at.X, at.Y)
			drop(f.n, map[*path]bool{f.p: true})
			f.n.missed = e.open(f.n)
		}
		e.lay(f.n)
	}
	if len(fs) > 0 {
		e.o.Log("%d connections still in conflict; retrying them one by one", len(fs))
	}
	for _, n := range e.nets {
		if n.missed > 0 && !e.late(0) {
			e.lift(n)
			e.connect(e.ws[0], n, 0, true, nil)
			e.lay(n)
		}
	}
}

// polish reroutes each net with everyone else fixed. Congestion bent routes
// around conflicts that no longer exist; this straightens them.
func (e *engine) polish() {
	clear(e.hist)
	type before struct {
		paths  []*path
		missed int
		area   cellBox
	}
	was := map[*netState]*before{}
	area := func(n *netState) cellBox {
		a := nowhere
		for _, t := range n.terms {
			a = a.with(t.bounds)
		}
		for _, p := range n.paths {
			a = a.with(e.boxOf(p))
		}
		return a
	}
	e.batches(func(n *netState) (cellBox, bool) { return area(n), true },
		func(s *searcher, n *netState) {
			// Kept inside its own area, a net cannot take room that another one
			// in the group just gave up and may want back.
			w := was[n]
			m := int32(1 / e.g.pitch)
			lim := cellBox{w.area.c0 - m, w.area.r0 - m, w.area.c1 + m, w.area.r1 + m}
			e.connect(s, n, 0, true, &lim)
		}, func(n *netState) {
			w := was[n]
			if n.missed > w.missed || n.missed == w.missed && e.price(n, n.paths) >= e.price(n, w.paths) {
				n.paths, n.missed = w.paths, w.missed
			}
			e.lay(n)
		}, func(n *netState) {
			e.lift(n)
			was[n] = &before{n.paths, n.missed, area(n)}
			n.paths = nil
		}, 24, false)
}

func (e *engine) price(n *netState, ps []*path) float64 {
	c := 0.0
	cells := int32(e.g.cells)
	for _, p := range ps {
		last := -1
		for i := 1; i < len(p.nodes); i++ {
			a, b := p.nodes[i-1], p.nodes[i]
			if e.g.pourCost > 0 && e.g.patch != nil {
				c += float64(e.g.trespass(n.id, a, b)) * e.g.pitch
			}
			if a/cells != b/cells {
				c += e.viaCost(n) * float64(n.ease())
				last = -1
				continue
			}
			d := dirOf(e.g, a, b)
			c += float64(dirLen[d]) * e.g.pitch
			if last >= 0 && d != last {
				c += 0.35 * e.g.pitch
			}
			last = d
		}
	}
	return c
}

// --- output ---------------------------------------------------------------------------

func (e *engine) emit(res *Result) {
	g := e.g
	cells := int32(g.cells)
	// An escape nothing continues from would be a loose end.
	used := map[int32]bool{}
	for _, n := range e.nets {
		for _, p := range n.paths {
			for _, x := range p.nodes {
				used[x] = true
			}
		}
	}
	for _, s := range e.pre {
		on := used[s.node]
		for x := range used {
			if on {
				break
			}
			for _, t := range s.tracks {
				on = on || int(x)/g.cells == t.Layer && segDist(g.at(int(x)%g.cells), t.A, t.B) < t.Width/2
			}
		}
		if on {
			res.Tracks = append(res.Tracks, s.tracks...)
		}
	}
	for _, n := range e.nets {
		pr := e.probesOf(n.id)
		cl := e.b.Classes[e.b.Nets[n.id].Class]
		nr := NetResult{Name: e.b.Nets[n.id].Name, Missing: e.open(n)}
		for _, p := range n.paths {
			for i := 0; i+1 < len(p.stubs); i += 2 {
				w := pr[0]
				if pr[1] != nil {
					w = pr[1]
				}
				if p.stubs[i].dist(p.stubs[i+1]) > 1e-6 {
					l := int(p.nodes[0] / cells)
					if g.at(int(p.nodes[0]%cells)).dist(p.stubs[i+1]) > 1e-6 {
						l = int(p.nodes[len(p.nodes)-1] / cells)
					}
					res.Tracks = append(res.Tracks, Track{p.stubs[i], p.stubs[i+1], 2 * w.half, l, n.id})
				}
			}
		}
		e.draw(n, pr, cl, res, &nr)
		res.Nets = append(res.Nets, nr)
		res.Missing += nr.Missing
		res.Length += nr.Length
	}
}

// draw turns a net's paths into tracks and vias. The paths are first laid over
// each other as a graph, so copper two of them share is drawn once and an end
// that leads nowhere is trimmed off.
func (e *engine) draw(n *netState, pr [3]*probe, cl Class, res *Result, nr *NetResult) {
	g := e.g
	cells := int32(g.cells)
	type edge struct{ a, b int32 }
	next := map[int32][]int32{}
	has := map[edge]bool{}
	link := func(a, b int32) {
		if !has[edge{a, b}] {
			has[edge{a, b}], has[edge{b, a}] = true, true
			next[a] = append(next[a], b)
			next[b] = append(next[b], a)
		}
	}
	anchor := map[int32]bool{}
	for _, t := range n.terms {
		for _, x := range t.nodes {
			anchor[x] = true
		}
	}
	var nodes []int32 // in path order, to keep the output repeatable
	for _, p := range n.paths {
		nodes = append(nodes, p.nodes...)
		for i := 1; i < len(p.nodes); i++ {
			link(p.nodes[i-1], p.nodes[i])
		}
	}
	// A via joins every layer: tie together whatever arrives at its cell. Only
	// once every path is in, or a later arrival would look like a loose end.
	for _, p := range n.paths {
		for i := 1; i < len(p.nodes); i++ {
			if a := p.nodes[i-1]; a/cells != p.nodes[i]/cells {
				for l := int32(0); l < int32(g.layers); l++ {
					if x := l*cells + a%cells; x != a && len(next[x]) > 0 {
						link(a, x)
					}
				}
			}
		}
	}
	for _, x := range nodes {
		for len(next[x]) == 1 && !anchor[x] && !(n.plane && g.onPlane(x, int32(n.id+1))) {
			y := next[x][0]
			next[x] = nil
			delete(has, edge{x, y})
			delete(has, edge{y, x})
			for i, z := range next[y] {
				if z == x {
					next[y] = append(next[y][:i:i], next[y][i+1:]...)
					break
				}
			}
			x = y
		}
	}
	drilled := map[int32]bool{}
	done := map[edge]bool{}
	for _, x := range nodes {
		for _, y := range next[x] {
			if done[edge{x, y}] {
				continue
			}
			if x/cells != y/cells {
				if c := x % cells; !drilled[c] {
					drilled[c] = true
					res.Vias = append(res.Vias, Via{g.at(int(c)), cl.ViaDia, cl.ViaDrill, n.id})
					nr.Vias++
				}
				continue
			}
			// Stretch the segment both ways as far as it runs straight.
			w := g.stepProbe(pr, n.id, x, y)
			ends := [2]int32{y, x}
			done[edge{x, y}], done[edge{y, x}] = true, true
			for k, step := range [2]int32{y - x, x - y} {
				for {
					a, b := ends[k], ends[k]+step
					// Break where something joins: KiCad calls an end that
					// lands mid-track loose.
					if len(next[a]) != 2 || !has[edge{a, b}] || done[edge{a, b}] || g.stepProbe(pr, n.id, a, b) != w {
						break
					}
					done[edge{a, b}], done[edge{b, a}] = true, true
					ends[k] = b
				}
			}
			t := Track{g.at(int(ends[1] % cells)), g.at(int(ends[0] % cells)), 2 * w.half, int(x / cells), n.id}
			res.Tracks = append(res.Tracks, t)
			nr.Length += t.A.dist(t.B)
		}
	}
}

// mend looks at the planes as they will really be poured round everything laid,
// and joins up by track whatever the pour turns out not to reach.
func (e *engine) mend() {
	planes := false
	for _, o := range e.g.outline {
		planes = planes || o != nil
	}
	for round := 0; planes && round < 5; round++ {
		var now Result
		e.emit(&now)
		pour := e.g.poured(e.b, e.g.outline, laid(now.Tracks, now.Vias, e.g.layers), now.Vias)
		// Only ever shrink what is trusted, so that this ends.
		for l := range pour {
			for c := range pour[l] {
				if pour[l][c] != e.g.cover[l][c] {
					pour[l][c] = 0
				}
			}
		}
		old := e.g.cover
		var hurt []*netState
		for _, n := range e.nets {
			if !n.plane {
				continue
			}
			e.g.cover = old
			_, was := e.group(n)
			e.g.cover = pour
			for i := range n.terms {
				n.terms[i].plane = n.terms[i].plane && e.reaches(n, &n.terms[i])
			}
			_, is := e.group(n)
			lost := map[*path]bool{}
			bad := false
			for i := range was {
				if was[i] && !is[i] {
					bad = true
					if k := i - len(n.terms); k >= 0 {
						lost[n.paths[k]] = true
					}
				}
			}
			if bad {
				e.lift(n)
				drop(n, lost)
				e.lay(n)
				hurt = append(hurt, n)
			}
		}
		if len(hurt) == 0 {
			return
		}
		left := 0
		for _, n := range hurt {
			e.lift(n)
			if round < 4 {
				e.connect(e.ws[0], n, 0, true, nil)
			}
			e.lay(n)
			left += e.open(n)
		}
		e.o.Log("the pour is cut up around %d nets; rejoined by track, %d connections left open", len(hurt), left)
	}
}

// reaches reports whether a terminal's own copper meets the pour that counts.
func (e *engine) reaches(n *netState, t *term) bool {
	g := e.g
	for _, ci := range t.copper {
		c := &e.b.Copper[ci]
		hit := false
		g.over(c.Shape.bounds(), 0, func(cell int, p Pt) {
			for l := 0; l < g.layers && !hit; l++ {
				hit = c.Layers>>l&1 == 1 && g.onPlane(int32(l*g.cells+cell), int32(n.id+1)) && c.Shape.dist(p) <= 0
			}
		})
		if hit {
			return true
		}
	}
	return false
}
