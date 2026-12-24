package autoroute

import "math"

// A net's length is that of all its tracks, on every layer, kept ones included;
// vias count as nothing. A net with a limit on it is routed like any other
// first. If it comes out too long it is taken up again, and each time it fails
// it is pushed harder: vias and other nets' copper worry it less, so that the
// others make way.

const maxPush = 4

// ease scales what a pushed net pays for sharing, history and vias.
func (n *netState) ease() float32 { return [maxPush + 1]float32{1, 0.4, 0.2, 0.1, 0.05}[n.push] }

// NetLength is the length of one net's tracks against its limit.
type NetLength struct {
	Net    string  `json:"net"`
	Length float64 `json:"length"`
	Max    float64 `json:"max"`
}

// lengths sums the tracks of each net, kept and new.
func lengths(b *Board, tracks []Track) []float64 {
	sum := make([]float64, len(b.Nets))
	for i := range b.Copper {
		c := &b.Copper[i]
		if c.Item >= 0 && b.Items[c.Item].Ends != nil { // a track, not a pad or via
			for k := 1; k < len(c.Shape.Pts); k++ {
				sum[c.Net] += c.Shape.Pts[k-1].dist(c.Shape.Pts[k])
			}
		}
	}
	for _, t := range tracks {
		sum[t.Net] += t.A.dist(t.B)
	}
	return sum
}

// excess is how far each net that can still be helped is over its limit. A net
// that is not connected yet has no length to speak of and counts double.
func (e *engine) excess() (over map[*netState]float64, total float64) {
	if e.o.MaxLength == nil {
		return
	}
	var now Result
	e.emit(&now)
	sum := lengths(e.b, now.Tracks)
	over = map[*netState]float64{}
	for _, n := range e.nets {
		if lim := e.o.MaxLength[n.id]; lim > 0 {
			d := math.Max(0, sum[n.id]-lim)
			if e.open(n) > 0 {
				d += 2 * lim
			}
			if d > 1e-6 {
				over[n] = d
				total += d
			}
		}
	}
	return
}

// shorten reroutes the nets that are over their limit, together and then one by
// one, for as long as it helps and nothing is lost by it.
func (e *engine) shorten() {
	if e.o.MaxLength == nil {
		return
	}
	over, total := e.excess()
	if len(over) == 0 {
		return
	}
	e.o.Log("%d nets over their length limit, by %.1f mm in all", len(over), total)
	type before struct {
		paths        []*path
		missed, push int
	}
	try := func(pick func(*netState) bool) bool {
		was := make([]before, len(e.nets))
		evict := map[*path]bool{}
		missing := 0
		for i, n := range e.nets {
			was[i] = before{append([]*path(nil), n.paths...), n.missed, n.push}
			missing += e.open(n)
			if n.push == 0 && e.o.MaxLength[n.id] > 0 {
				n.push = 1 // those within their limit must not give way too easily
			}
			if over[n] > 0 && pick(n) && n.push < maxPush {
				n.push++
				for _, p := range n.paths {
					evict[p] = true
				}
			}
		}
		if len(evict) == 0 {
			return false
		}
		e.negotiate(2, e.o.MaxIter, evict)
		e.legalise()
		if !e.late(0) {
			e.polish()
		}
		left := 0
		for _, n := range e.nets {
			left += e.open(n)
		}
		o, t := e.excess()
		if left <= missing && t < total-1e-3 {
			over, total = o, t
			e.o.Log("%d nets over their length limit, by %.1f mm in all", len(over), total)
			return true
		}
		for i, n := range e.nets {
			e.lift(n)
			n.paths, n.missed = was[i].paths, was[i].missed // but pushed harder next time
			e.lay(n)
		}
		return false
	}
	for i := 0; i < maxPush && len(over) > 0 && !e.late(0.1); i++ {
		try(func(*netState) bool { return true })
	}
	for _, n := range e.nets {
		if over[n] == 0 {
			continue
		}
		for n.push = 0; n.push < maxPush && over[n] > 0 && !e.late(0.1); {
			try(func(m *netState) bool { return m == n })
		}
	}
}

// measure fills in the lengths of a finished result.
func (e *engine) measure(res *Result) {
	res.Lengths = lengths(e.b, res.Tracks)
	for i, n := range e.b.Nets {
		if e.o.MaxLength != nil && e.o.MaxLength[i] > 0 && res.Lengths[i] > e.o.MaxLength[i]+1e-6 {
			res.Over = append(res.Over, NetLength{n.Name, res.Lengths[i], e.o.MaxLength[i]})
		}
	}
}
