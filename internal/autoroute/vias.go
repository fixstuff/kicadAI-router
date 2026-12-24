package autoroute

// viaCost is what a via costs a net right now, in mm of track. Nets with a plane
// keep the ordinary price: their vias are the short way down to it, and long
// tracks between pads would be a poor exchange.
func (e *engine) viaCost(n *netState) float64 {
	if e.squeeze > 0 && !n.plane {
		return e.squeeze
	}
	return e.o.ViaCost
}

func (e *engine) vias(n *netState) (k int) {
	cells := int32(e.g.cells)
	for _, p := range n.paths {
		for i := 1; i < len(p.nodes); i++ {
			if p.nodes[i-1]/cells != p.nodes[i]/cells {
				k++
			}
		}
	}
	return
}

func (e *engine) signalVias() (k int) {
	for _, n := range e.nets {
		if !n.plane {
			k += e.vias(n)
		}
	}
	return
}

// fewerVias trades track for vias once the board is legal. First each net on its
// own, at a rising price per via; then nets may push others aside. No step is
// kept if it loses a connection.
func (e *engine) fewerVias() {
	if e.o.FewerVias <= e.o.ViaCost {
		return
	}
	was := e.signalVias()
	defer func() { e.squeeze = 0 }()
	for c := 2 * e.o.ViaCost; !e.late(0.1); c *= 2 {
		e.squeeze = min(c, e.o.FewerVias)
		e.stage("fewer vias")
		e.polish()
		if e.squeeze == e.o.FewerVias {
			break
		}
	}
	alone := e.signalVias()
	e.stage("fewer vias, pushing")
	for round := 0; round < 3 && !e.late(0.1); round++ {
		won := 0
		for _, n := range e.nets {
			if !n.plane && e.vias(n) > 0 && !e.late(0.1) && e.push(n) {
				won++
			}
		}
		if won == 0 {
			break
		}
	}
	e.o.Log("signal vias: %d, then %d net by net, then %d by pushing", was, alone, e.signalVias())
}

// push reroutes a net as if the others' copper were only expensive, then finds
// new ways for the connections it ran into. If the lot is not cheaper than
// before, or anything is left open, everything goes back.
func (e *engine) push(n *netState) bool {
	s := e.ws[0]
	type before struct {
		n      *netState
		paths  []*path
		missed int
	}
	var was []before
	save := func(m *netState) { was = append(was, before{m, append([]*path(nil), m.paths...), m.missed}) }
	undo := func() bool {
		// All off first, so that nothing is laid on something still to go.
		for _, w := range was {
			e.lift(w.n)
			w.n.paths, w.n.missed = nil, 0
			e.lay(w.n)
		}
		for _, w := range was {
			w.n.paths, w.n.missed = w.paths, w.missed
			e.lay(w.n)
		}
		return false
	}
	save(n)
	e.lift(n)
	n.paths = nil
	e.connect(s, n, 1, false, nil)
	e.lay(n)
	if n.missed > was[0].missed || e.vias(n) >= viasOf(e, was[0].paths) {
		return undo()
	}
	area := nowhere
	for _, p := range n.paths {
		area = area.with(e.boxOf(p))
	}
	m := int32(2 / e.g.pitch)
	area = cellBox{area.c0 - m, area.r0 - m, area.c1 + m, area.r1 + m}
	var hurt []*netState
	for _, o := range e.nets {
		if o == n {
			continue
		}
		near := false
		for _, p := range o.paths {
			b := e.boxOf(p)
			near = near || b.c0 <= area.c1 && area.c0 <= b.c1 && b.r0 <= area.r1 && area.r0 <= b.r1
		}
		if !near {
			continue
		}
		e.lift(o)
		bad := map[*path]bool{}
		for _, p := range o.paths {
			if e.conflicts(o.id, p, 0) > 0 {
				bad[p] = true
			}
		}
		if len(bad) > 0 {
			save(o)
			drop(o, bad)
			hurt = append(hurt, o)
		}
		e.lay(o)
		if len(hurt) > 6 {
			return undo() // too much upheaval to pay
		}
	}
	for _, o := range hurt {
		e.lift(o)
		e.connect(s, o, 0, true, nil)
		e.lay(o)
	}
	then, now := 0.0, 0.0
	for _, w := range was {
		then += e.price(w.n, w.paths)
		now += e.price(w.n, w.n.paths)
		if w.n.missed > w.missed {
			return undo()
		}
	}
	if now >= then-1e-6 {
		return undo()
	}
	// What it was free to run into it must no longer touch.
	e.lift(n)
	bad := false
	for _, p := range n.paths {
		bad = bad || e.conflicts(n.id, p, 0) > 0
	}
	e.lay(n)
	if bad {
		return undo()
	}
	return true
}

func viasOf(e *engine, ps []*path) int { return e.vias(&netState{paths: ps}) }
