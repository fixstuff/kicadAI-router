package autoroute

import "math"

// Recording is the story of a run: every connection laid and ripped up, in
// order. Keeping one does not change what the router does.
type Recording struct {
	Traces []Trace
	Events []Event
}

// Trace is one connection as it was laid. Points are corners; a change of layer
// between two of them is a via.
type Trace struct {
	Net   int
	Width float64
	Pts   []TracePt
}

type TracePt struct {
	Pt
	Layer int
}

type EventKind int

const (
	EvLay   EventKind = iota // Trace went down
	EvRip                    // Trace was taken up
	EvFight                  // Net's trace is too close to another net's at At
	EvStage                  // a new stage began, named Stage
)

type Event struct {
	Kind  EventKind
	Trace int
	Net   int
	At    Pt
	Stage string
}

type recorder struct {
	to   *Recording
	ids  map[*path]int
	live map[int][]*path // by net: what the recording shows as laid
}

func (e *engine) stage(name string) {
	if e.rec != nil {
		e.rec.to.Events = append(e.rec.to.Events, Event{Kind: EvStage, Stage: name})
	}
}

// note brings the recording up to date with a net's paths. Only the goroutine
// that runs the board calls it, never the workers.
func (e *engine) note(n *netState) {
	r := e.rec
	if r == nil {
		return
	}
	now := make(map[*path]bool, len(n.paths))
	for _, p := range n.paths {
		now[p] = true
	}
	was := make(map[*path]bool, len(r.live[n.id]))
	for _, p := range r.live[n.id] {
		was[p] = true
		if !now[p] {
			r.to.Events = append(r.to.Events, Event{Kind: EvRip, Trace: r.ids[p], Net: n.id})
		}
	}
	for _, p := range n.paths {
		if was[p] {
			continue
		}
		id, known := r.ids[p]
		if !known {
			id = len(r.to.Traces)
			r.ids[p] = id
			r.to.Traces = append(r.to.Traces, e.trace(n.id, p))
		}
		r.to.Events = append(r.to.Events, Event{Kind: EvLay, Trace: id, Net: n.id})
	}
	r.live[n.id] = append([]*path(nil), n.paths...)
}

// fights records where a path is in conflict, one mark per half millimetre. The
// net's own copper must be lifted.
func (e *engine) fights(net int, p *path) {
	if e.rec == nil {
		return
	}
	pr := e.probesOf(net)
	cells := int32(e.g.cells)
	seen := map[[2]int]bool{}
	for i := 1; i < len(p.nodes); i++ {
		a, b := p.nodes[i-1], p.nodes[i]
		hit := false
		if a/cells != b/cells {
			hit = pr[2].occ[a%cells] > 0
		} else {
			q := e.g.stepProbe(pr, net, a, b)
			hit = q.occ[a] > 0 || q.occ[b] > 0
		}
		if !hit {
			continue
		}
		at := e.g.at(int(b % cells))
		k := [2]int{int(math.Floor(at.X * 2)), int(math.Floor(at.Y * 2))}
		if !seen[k] {
			seen[k] = true
			e.rec.to.Events = append(e.rec.to.Events, Event{Kind: EvFight, Trace: e.rec.ids[p], Net: net, At: at})
		}
	}
}

func (e *engine) trace(net int, p *path) Trace {
	cells := int32(e.g.cells)
	t := Trace{Net: net, Width: 2 * e.probesOf(net)[0].half}
	for i, x := range p.nodes {
		if i > 0 && i < len(p.nodes)-1 && x-p.nodes[i-1] == p.nodes[i+1]-x {
			continue // straight on
		}
		t.Pts = append(t.Pts, TracePt{e.g.at(int(x % cells)), int(x / cells)})
	}
	return t
}
