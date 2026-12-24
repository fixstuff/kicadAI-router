package autoroute

import (
	"fmt"
	"math"
	"math/rand"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func outline(w, h float64) []Seg {
	p := []Pt{{0, 0}, {w, 0}, {w, h}, {0, h}}
	return []Seg{{p[0], p[1]}, {p[1], p[2]}, {p[2], p[3]}, {p[3], p[0]}}
}

func newBoard(w, h float64, layers ...string) *Board {
	return &Board{Layers: layers, Power: make([]bool, len(layers)), Edge: outline(w, h),
		Classes: []Class{{"Default", 0.2, 0.2, 0.6, 0.3}, {"Power", 0.5, 0.25, 0.8, 0.4}},
		Rules:   Rules{MinWidth: 0.15, EdgeClear: 0.3, HoleClear: 0.25, HoleToHole: 0.25}}
}

func (b *Board) net(name string, class int) int {
	b.Nets = append(b.Nets, Net{name, class})
	return len(b.Nets) - 1
}

func (b *Board) pad(net int, x, y, w, h float64, layers uint32) {
	b.Items = append(b.Items, Item{Net: net, At: Pt{x, y}, Pad: true, Layers: layers})
	b.Copper = append(b.Copper, Copper{Net: net, Layers: layers, Item: len(b.Items) - 1, Shape: Shape{Pts: []Pt{
		{x - w/2, y - h/2}, {x + w/2, y - h/2}, {x + w/2, y + h/2}, {x - w/2, y + h/2}}}})
}

func route(t *testing.T, b *Board, o Options) *Result {
	t.Helper()
	r, err := Route(b, o)
	if err != nil {
		t.Fatal(err)
	}
	if r.Missing != 0 {
		t.Errorf("%d of %d connections missing", r.Missing, r.Connections)
	}
	for _, f := range r.Faults {
		t.Errorf("rule breach: %s", f)
	}
	return r
}

// A bus that has to swap its order end to end, in two net classes: impossible
// without vias and without nets making room for one another.
func crossbar(n int) *Board {
	b := newBoard(30, 20, "F.Cu", "B.Cu")
	for i := 0; i < n; i++ {
		k := b.net(string(rune('A'+i)), i%2)
		b.pad(k, 3, 3+1.6*float64(i), 1, 0.6, 1)
		b.pad(k, 27, 3+1.6*float64((i*5+3)%n), 1, 0.6, 1)
	}
	return b
}

func TestCrossbarRoutesCleanAndRepeatably(t *testing.T) {
	a := route(t, crossbar(8), Options{})
	if len(a.Vias) == 0 {
		t.Error("a crossbar cannot be planar")
	}
	for i := 0; i < 3; i++ {
		if c := route(t, crossbar(8), Options{Workers: 1 + 3*i}); !reflect.DeepEqual(a.Tracks, c.Tracks) || !reflect.DeepEqual(a.Vias, c.Vias) {
			t.Fatal("the same board gave different copper on another run")
		}
	}
}

// 0.4 mm pitch pads placed so that the only legal line out of each lies between
// lattice rows.
func TestFinePitchPadsOffTheLattice(t *testing.T) {
	b := newBoard(12, 12, "F.Cu", "B.Cu")
	for i := 0; i < 6; i++ {
		n := b.net(string(rune('a'+i)), 0)
		b.pad(n, 3, 3.05+0.4*float64(i), 1.2, 0.2, 1)
		b.pad(n, 9, 2+1.2*float64(i), 1, 0.5, 1)
	}
	b.Classes[0].Width = 0.2
	b.Rules.MinWidth = 0.2
	route(t, b, Options{})
}

func TestPlaneNetsDropToThePlane(t *testing.T) {
	b := newBoard(20, 20, "F.Cu", "In1.Cu", "In2.Cu", "B.Cu")
	gnd := b.net("GND", 0)
	sig := b.net("SIG", 0)
	for i := 0; i < 5; i++ {
		b.pad(gnd, 3+3*float64(i), 5, 0.6, 0.6, 1)
	}
	b.pad(sig, 3, 10, 0.6, 0.6, 1)
	b.pad(sig, 17, 10, 0.6, 0.6, 8)
	b.Zones = []Zone{{Net: gnd, Layers: 2, Poly: []Pt{{0.5, 0.5}, {19.5, 0.5}, {19.5, 19.5}, {0.5, 19.5}}}}
	r := route(t, b, Options{})
	if !reflect.DeepEqual(r.Planes, []string{"In1.Cu"}) {
		t.Fatalf("planes %v", r.Planes)
	}
	vias := 0
	for _, v := range r.Vias {
		if v.Net == gnd {
			vias++
		}
	}
	if vias != 5 {
		t.Errorf("%d ground vias for 5 pads", vias)
	}
	for _, k := range r.Tracks {
		if k.Layer == 1 {
			t.Error("a track cuts the plane")
		}
	}
}

func TestExistingCopperIsKeptAndJoined(t *testing.T) {
	b := newBoard(20, 10, "F.Cu", "B.Cu")
	n := b.net("N", 0)
	b.pad(n, 2, 5, 0.6, 0.6, 1)
	b.pad(n, 18, 5, 0.6, 0.6, 1)
	b.Items = append(b.Items, Item{Net: n, At: Pt{2, 5}, Ends: []Pt{{16, 5}}, Layers: 1})
	b.Copper = append(b.Copper, Copper{Shape: Shape{Pts: []Pt{{2, 5}, {16, 5}}, R: 0.1}, Layers: 1, Net: n, Item: 2})
	if r := route(t, b, Options{}); r.Length > 2.5 {
		t.Errorf("drew %.1f mm; the existing track leaves 2 to go", r.Length)
	}
}

func TestKeepoutAndEdgeAreRespected(t *testing.T) {
	b := newBoard(20, 10, "F.Cu")
	n := b.net("N", 0)
	b.pad(n, 2, 5, 0.6, 0.6, 1)
	b.pad(n, 18, 5, 0.6, 0.6, 1)
	b.Keepouts = []Keepout{{Poly: []Pt{{8, 2}, {12, 2}, {12, 10}, {8, 10}}, Layers: 1, Tracks: true}}
	k := Shape{Pts: b.Keepouts[0].Poly}
	for _, x := range route(t, b, Options{}).Tracks {
		if k.distSeg(x.A, x.B) < 0.1-1e-4 {
			t.Errorf("track %v enters the keepout", x)
		}
	}
}

func TestImpossibleIsReportedNotDrawn(t *testing.T) {
	b := newBoard(20, 10, "F.Cu")
	n, w := b.net("N", 0), b.net("W", 0)
	b.pad(n, 2, 5, 0.6, 0.6, 1)
	b.pad(n, 18, 5, 0.6, 0.6, 1)
	b.pad(w, 10, 5, 1, 10, 1)
	r, err := Route(b, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Missing != 1 || len(r.Tracks) != 0 {
		t.Errorf("missing %d, %d tracks", r.Missing, len(r.Tracks))
	}
}

// Two pads of a net with a wall of other copper between them, so each needs its
// own way down to the plane: the drills still have to keep their distance.
func TestOwnDrillsKeepApart(t *testing.T) {
	b := newBoard(20, 10, "F.Cu", "In1.Cu", "In2.Cu", "B.Cu")
	gnd, wall := b.net("GND", 0), b.net("WALL", 0)
	b.Rules.HoleToHole = 1.4
	b.pad(gnd, 9.4, 5, 0.4, 0.4, 1)
	b.pad(gnd, 10.6, 5, 0.4, 0.4, 1)
	b.pad(wall, 10, 5, 0.2, 9, 1)
	b.Zones = []Zone{{Net: gnd, Layers: 2, Poly: []Pt{{0.5, 0.5}, {19.5, 0.5}, {19.5, 9.5}, {0.5, 9.5}}}}
	if r := route(t, b, Options{}); len(r.Vias) != 2 {
		t.Errorf("%d vias, want 2", len(r.Vias))
	}
}

// Cut off before the nets have stopped fighting, the result must still be legal
// and own up to every connection it lacks.
func TestTimeLimitReportsWhatIsMissing(t *testing.T) {
	seen := 0
	for _, lim := range []time.Duration{time.Nanosecond, 20 * time.Millisecond, 200 * time.Millisecond} {
		b := crossbar(10)
		for i := 0; i < 10; i++ { // four pads a net, so that one can lose several
			b.pad(i, 11, 3+1.6*float64((i*3+1)%10), 1, 0.6, 1)
			b.pad(i, 19, 3+1.6*float64((i*7+2)%10), 1, 0.6, 2)
		}
		r, err := Route(b, Options{Limit: lim})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range r.Faults {
			t.Errorf("limit %v: %s", lim, f)
		}
		seen += r.Missing
	}
	if seen == 0 {
		t.Error("nothing was ever cut short")
	}
}

// The proof-reader has to notice each kind of breach, or its silence is worth
// nothing.
func TestCheckCatchesBreaches(t *testing.T) {
	b := newBoard(20, 20, "F.Cu", "B.Cu")
	n, m := b.net("N", 0), b.net("M", 0)
	b.pad(m, 10, 10, 1, 1, 1)
	b.Holes = []Hole{{Shape: Shape{Pts: []Pt{{15, 15}}, R: 0.5}, Net: -1, NPTH: true}}
	for name, c := range map[string]struct {
		r    Result
		want int
	}{
		"clear":       {Result{Tracks: []Track{{Pt{5, 9.2}, Pt{12, 9.2}, 0.2, 0, n}}}, 0},
		"too close":   {Result{Tracks: []Track{{Pt{5, 9.21}, Pt{12, 9.21}, 0.2, 0, n}}}, 1},
		"other layer": {Result{Tracks: []Track{{Pt{5, 10}, Pt{12, 10}, 0.2, 1, n}}}, 0},
		"own net":     {Result{Tracks: []Track{{Pt{5, 10}, Pt{12, 10}, 0.2, 0, m}}}, 0},
		"edge":        {Result{Tracks: []Track{{Pt{5, 0.39}, Pt{12, 0.39}, 0.2, 0, n}}}, 1},
		"hole":        {Result{Tracks: []Track{{Pt{15, 13}, Pt{15, 14.2}, 0.2, 1, n}}}, 1},
		"crossing": {Result{Tracks: []Track{{Pt{3, 3}, Pt{6, 6}, 0.2, 0, n},
			{Pt{3, 6}, Pt{6, 3}, 0.2, 0, m}}}, 1},
		"own drills": {Result{Vias: []Via{{Pt{5, 5}, 0.6, 0.3, n}, {Pt{5.5, 5}, 0.6, 0.3, n}}}, 1},
	} {
		if got := Check(b, &c.r); len(got) != c.want {
			t.Errorf("%s: %d faults, want %d: %v", name, len(got), c.want, got)
		}
	}
}

// The bridge of a net tie may be touched by the nets it joins and no others.
func TestCheckKnowsNetTies(t *testing.T) {
	b := newBoard(20, 10, "F.Cu")
	n, m, o := b.net("N", 0), b.net("M", 0), b.net("O", 0)
	b.pad(n, 9.5, 5, 0.5, 0.5, 1)
	b.pad(m, 10.5, 5, 0.5, 0.5, 1)
	b.Copper = append(b.Copper, Copper{Shape: Shape{Pts: []Pt{{9.5, 4.8}, {10.5, 4.8}, {10.5, 5.2}, {9.5, 5.2}}}, Layers: 1, Net: m, Item: -1})
	if f := Check(b, &Result{Tracks: []Track{{Pt{5, 5}, Pt{9.5, 5}, 0.2, 0, n}}}); len(f) != 0 {
		t.Errorf("joined net: %v", f)
	}
	if f := Check(b, &Result{Tracks: []Track{{Pt{10, 1}, Pt{10, 5}, 0.2, 0, o}}}); len(f) == 0 {
		t.Error("a stranger on the bridge went unnoticed")
	}
}

// Two nets and a gap in a wall that lets one of them through; the other has to
// take the long way round the end of it.
func gapForOne() *Board {
	b := newBoard(20, 30, "F.Cu")
	for i, name := range []string{"A", "B"} {
		n := b.net(name, 0)
		b.pad(n, 3, 14+2*float64(i), 0.6, 0.6, 1)
		b.pad(n, 17, 14+2*float64(i), 0.6, 0.6, 1)
	}
	w := b.net("WALL", 0)
	b.pad(w, 10, 8.325, 1, 12.65, 1)  // y 2 to 14.65
	b.pad(w, 10, 21.675, 1, 12.65, 1) // y 15.35 to 28
	return b
}

func TestLengthLimitDecidesWhoGoesTheShortWay(t *testing.T) {
	only := []bool{true, true, false}
	if r := route(t, gapForOne(), Options{Nets: only}); (r.Lengths[0] > 18) == (r.Lengths[1] > 18) || r.Over != nil {
		t.Fatalf("lengths %v: not the board this is about", r.Lengths)
	}
	for n := 0; n < 2; n++ {
		lim := make([]float64, 3)
		lim[n] = 18
		if r := route(t, gapForOne(), Options{Nets: only, MaxLength: lim}); len(r.Over) != 0 || r.Lengths[n] > 18 {
			t.Errorf("net %d limited: lengths %v, over %v", n, r.Lengths, r.Over)
		}
	}
}

func TestUnreachableLengthLimitIsReported(t *testing.T) {
	r := route(t, gapForOne(), Options{Nets: []bool{true, true, false}, MaxLength: []float64{10, 0, 0}})
	if len(r.Over) != 1 || r.Over[0].Net != "A" || r.Over[0].Max != 10 || r.Over[0].Length < 14 {
		t.Errorf("over %v", r.Over)
	}
}

func TestLengthCountsKeptTracks(t *testing.T) {
	b := newBoard(20, 10, "F.Cu", "B.Cu")
	n := b.net("N", 0)
	b.pad(n, 2, 5, 0.6, 0.6, 1)
	b.pad(n, 18, 5, 0.6, 0.6, 1)
	b.Items = append(b.Items, Item{Net: n, At: Pt{2, 5}, Ends: []Pt{{16, 5}}, Layers: 1})
	b.Copper = append(b.Copper, Copper{Shape: Shape{Pts: []Pt{{2, 5}, {16, 5}}, R: 0.1}, Layers: 1, Net: n, Item: 2})
	if r := route(t, b, Options{MaxLength: []float64{15}}); math.Abs(r.Lengths[0]-14-r.Length) > 1e-9 || len(r.Over) != 1 {
		t.Errorf("length %v with %v new, over %v", r.Lengths, r.Length, r.Over)
	}
}

func TestShapeDistance(t *testing.T) {
	sq := Shape{Pts: []Pt{{0, 0}, {2, 0}, {2, 2}, {0, 2}}}
	if d := sq.dist(Pt{3, 1}); math.Abs(d-1) > 1e-9 {
		t.Errorf("outside a flat edge: %v", d)
	}
	if d := sq.dist(Pt{1, 1}); math.Abs(d+1) > 1e-9 {
		t.Errorf("inside: %v", d)
	}
	// Both ends of the step are clear of the corner and the middle is not.
	if d := sq.distSeg(Pt{2, 2.1}, Pt{2.1, 2}); math.Abs(d-0.1/math.Sqrt2) > 1e-9 {
		t.Errorf("a diagonal past a corner: %v", d)
	}
	if !Overlap(&sq, &Shape{Pts: []Pt{{1, 1}}, R: 0.1}) || Overlap(&sq, &Shape{Pts: []Pt{{4, 4}}, R: 0.1}) {
		t.Error("Overlap")
	}
}

// Crowded boards of random parts, most of them too crowded to finish. Whatever
// the router draws has to be legal and whatever it claims has to be connected;
// running out of room is allowed.
func TestRandomBoardsAreNeverWrong(t *testing.T) {
	var vias, missing, conns atomic.Int64
	t.Cleanup(func() {
		t.Logf("%d connections, %d not made, %d vias", conns.Load(), missing.Load(), vias.Load())
		if vias.Load() < 200 || missing.Load() > conns.Load()/10 {
			t.Error("the boards are no longer the test they were")
		}
	})
	for seed := int64(0); seed < 40; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			res := randomBoard(t, seed)
			for _, x := range res.Faults {
				t.Error(x)
			}
			vias.Add(int64(len(res.Vias)))
			missing.Add(int64(res.Missing))
			conns.Add(int64(res.Connections))
		})
	}
}

func randomBoard(t *testing.T, seed int64) *Result {
	r := rand.New(rand.NewSource(seed))
	f := func(lo, hi float64) float64 { return lo + r.Float64()*(hi-lo) }
	layers := [][]string{{"F.Cu", "B.Cu"}, {"F.Cu", "In1.Cu", "In2.Cu", "B.Cu"}}[seed%2]
	b := newBoard(24, 20, layers...)
	b.Classes = []Class{{"a", f(0.12, 0.25), f(0.1, 0.25), f(0.45, 0.7), 0.3}, {"b", f(0.3, 0.7), f(0.15, 0.35), f(0.6, 0.9), 0.35}}
	b.Rules.HoleToHole = []float64{0.25, 0.7}[seed/2%2]
	all := uint32(1<<len(layers) - 1)
	for i := 0; i < 22; i++ {
		b.net(string(rune('A'+i)), i%4/3)
	}
	if len(layers) == 4 {
		b.Zones = []Zone{{Net: 0, Layers: 2, Poly: []Pt{{0.5, 0.5}, {23.5, 0.5}, {23.5, 19.5}, {0.5, 19.5}}}}
	}
	for c := 0; c < 11; c++ {
		for w := 0; w < 9; w++ {
			if r.Float64() < 0.25 {
				continue
			}
			n := r.Intn(len(b.Nets))
			at := Pt{1.7 + 2.05*float64(c) + f(-0.2, 0.2), 1.7 + 2.05*float64(w) + f(-0.2, 0.2)}
			mask := []uint32{1, 1 << (len(layers) - 1), all}[r.Intn(3)]
			var s Shape
			switch r.Intn(3) {
			case 0:
				s = Shape{Pts: []Pt{at}, R: f(0.3, 0.6)}
			case 1:
				sn, cs := math.Sincos(f(0, math.Pi))
				s = Shape{Pts: []Pt{{at.X - 0.35*cs, at.Y - 0.35*sn}, {at.X + 0.35*cs, at.Y + 0.35*sn}}, R: f(0.2, 0.35)}
			default:
				sn, cs := math.Sincos(f(0, math.Pi))
				for _, q := range []Pt{{-0.5, -0.3}, {0.5, -0.3}, {0.5, 0.3}, {-0.5, 0.3}} {
					s.Pts = append(s.Pts, Pt{at.X + q.X*cs - q.Y*sn, at.Y + q.X*sn + q.Y*cs})
				}
			}
			b.Items = append(b.Items, Item{Net: n, At: at, Pad: true, Layers: mask})
			b.Copper = append(b.Copper, Copper{Shape: s, Layers: mask, Net: n, Item: len(b.Items) - 1})
			if mask == all {
				b.Holes = append(b.Holes, Hole{Shape: Shape{Pts: []Pt{at}, R: 0.15}, Net: n})
			}
		}
	}
	// Few rounds on some, so that giving up cleanly is tested as well.
	res, err := Route(b, Options{MaxIter: 3 + int(seed%5)*6, Workers: 1 + int(seed%3)})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// A supply pour across the straight way from one signal pad to the other,
// reaching from y0 to y1 on a board 20 mm high. Route only the signal: the
// supply has its pour.
func pourInTheWay(y0, y1 float64, layers ...string) (b *Board, patch Shape) {
	b = newBoard(30, 20, layers...)
	pwr, sig := b.net("PWR", 0), b.net("SIG", 0)
	b.pad(pwr, 15, 4, 1, 1, 1)
	b.pad(pwr, 15, 16, 1, 1, 1)
	b.pad(sig, 3, 10, 0.6, 0.6, 1)
	b.pad(sig, 27, 10, 0.6, 0.6, 1)
	b.Zones = []Zone{{Net: pwr, Layers: 1, Poly: poly(13, y0, 17, y1), Priority: 1, MinWidth: 0.2}}
	return b, Shape{Pts: poly(13.2, y0+0.2, 16.8, y1-0.2)} // nibbling at the rim is no harm
}

func crossing(r *Result, net int, s Shape) (n int) {
	for _, k := range r.Tracks {
		if k.Net == net && k.Layer == 0 && s.distSeg(k.A, k.B) <= 0 {
			n++
		}
	}
	return
}

var only = []bool{false, true}

func TestPourWithAWayRoundIsNotCut(t *testing.T) {
	for _, layers := range [][]string{{"F.Cu"}, {"F.Cu", "B.Cu"}} {
		b, patch := pourInTheWay(2, 18, layers...)
		if r := route(t, b, Options{Nets: only}); crossing(r, 1, patch) == 0 || len(r.Cut) != 1 || !reflect.DeepEqual(r.Cut[0].By, []string{"SIG"}) {
			t.Fatalf("%v: with pours free to cut, cut %+v: not the board this is about", layers, r.Cut)
		}
		b, patch = pourInTheWay(2, 18, layers...)
		if r := route(t, b, Options{Nets: only, PourCost: 5}); crossing(r, 1, patch) != 0 || len(r.Cut) != 0 {
			t.Errorf("%v: the pour is crossed; cut %+v", layers, r.Cut)
		}
	}
}

// The price is too low to matter here, so it takes the repair afterwards.
func TestCutPourIsPutRight(t *testing.T) {
	b, patch := pourInTheWay(2, 18, "F.Cu")
	if r := route(t, b, Options{Nets: only, PourCost: 1e-3}); crossing(r, 1, patch) != 0 || len(r.Cut) != 0 {
		t.Errorf("the pour is crossed; cut %+v", r.Cut)
	}
}

func TestPourWithNoWayRoundIsReported(t *testing.T) {
	b, _ := pourInTheWay(0, 20, "F.Cu")
	r := route(t, b, Options{Nets: only, PourCost: 5}) // the signal still has to arrive
	if len(r.Cut) != 1 || r.Cut[0].Net != "PWR" || r.Cut[0].Layer != "F.Cu" || r.Cut[0].Pieces != 2 || !reflect.DeepEqual(r.Cut[0].By, []string{"SIG"}) {
		t.Errorf("cut %+v", r.Cut)
	}
}

// Ground flooded over the whole board is there to fill what the tracks leave.
func TestBoardWidePourIsFreeToCut(t *testing.T) {
	b, _ := pourInTheWay(0, 20, "F.Cu")
	b.Zones[0].Poly = poly(0, 0, 30, 20)
	if r := route(t, b, Options{Nets: only, PourCost: 5}); len(r.Cut) != 0 || r.Length > 25 {
		t.Errorf("%.1f mm, cut %+v", r.Length, r.Cut)
	}
}

func poly(x0, y0, x1, y1 float64) []Pt { return []Pt{{x0, y0}, {x1, y0}, {x1, y1}, {x0, y1}} }

// What counts as plane is worked out from the board alone here, since Check uses
// the same code and would share its mistakes.
func TestPourLeavesOutWhatKiCadWould(t *testing.T) {
	b := newBoard(20, 10, "F.Cu", "In1.Cu", "B.Cu")
	gnd, sig := b.net("GND", 0), b.net("SIG", 0)
	b.Zones = []Zone{{Net: gnd, Layers: 2, Poly: poly(0, 0, 20, 10), Holes: [][]Pt{poly(2, 2, 4, 4)}, MinWidth: 0.25}}
	b.Keepouts = []Keepout{{Poly: poly(6, 2, 8, 4), Layers: 2, Pour: true}}
	// A foreign ring with an island of ground left inside.
	for _, k := range [][2]Pt{{{12, 3}, {16, 3}}, {{16, 3}, {16, 7}}, {{16, 7}, {12, 7}}, {{12, 7}, {12, 3}}} {
		b.Copper = append(b.Copper, Copper{Shape: Shape{Pts: k[:], R: 0.1}, Layers: 2, Net: sig, Item: -1})
	}
	g := newRaster(b, 0.1)
	m := g.poured(b, [][]int32{nil, g.outlineMap(b, 1, zonesOn(b, 1)), nil}, nil, nil)[1]
	for _, c := range []struct {
		what string
		at   Pt
		want bool
	}{{"open plane", Pt{10, 5}, true}, {"cut-out", Pt{3, 3}, false}, {"pour keepout", Pt{7, 3}, false}, {"foreign track", Pt{14, 3}, false},
		{"beside a track", Pt{14, 2.65}, false}, {"clear of the track", Pt{14, 2.5}, true}, {"island", Pt{14, 5}, false}, {"board edge", Pt{10, 0.2}, false}} {
		x, y := g.near(c.at)
		if got := m[y*g.cols+x] != 0; got != c.want {
			t.Errorf("%s: poured %v", c.what, got)
		}
	}
}

// A signal whose only way is across the neck of a plane cuts it in two; the
// halves then have to be joined by track.
func TestPlaneCutByRoutingIsRejoined(t *testing.T) {
	b := newBoard(20, 10, "F.Cu", "In1.Cu", "B.Cu")
	gnd, sig := b.net("GND", 0), b.net("SIG", 0)
	b.pad(gnd, 3, 2, 0.6, 0.6, 1)
	b.pad(gnd, 17, 2, 0.6, 0.6, 1)
	b.pad(sig, 10, 1, 0.6, 0.6, 1)
	b.pad(sig, 10, 9, 0.6, 0.6, 1)
	b.Keepouts = []Keepout{{Poly: poly(0, 4.4, 20, 5.6), Layers: 5, Tracks: true}}
	b.Zones = []Zone{{Net: gnd, Layers: 2, MinWidth: 0.2, Poly: []Pt{{0.5, 0.5}, {8, 0.5}, {8, 4.5}, {12, 4.5}, {12, 0.5}, {19.5, 0.5},
		{19.5, 9.5}, {12, 9.5}, {12, 5.5}, {8, 5.5}, {8, 9.5}, {0.5, 9.5}}}}
	r := route(t, b, Options{PlaneTracks: 1})
	cut, joined := 0.0, 0.0
	for _, k := range r.Tracks {
		if k.Net == sig && k.Layer == 1 {
			cut += k.A.dist(k.B)
		}
		if k.Net == gnd {
			joined += k.A.dist(k.B)
		}
	}
	if len(r.Planes) != 1 || cut == 0 {
		t.Fatalf("planes %v, %.1f mm across the neck: not the board this is about", r.Planes, cut)
	}
	if joined < 5 {
		t.Errorf("only %.1f mm of ground track", joined)
	}
}

// With a pad gap, no hole may come near a surface pad, its own net's included.
func TestPadGapKeepsHolesOffPads(t *testing.T) {
	nearest := func(gap float64) float64 {
		b := crossbar(8)
		b.Rules.PadGap = gap
		r, d := route(t, b, Options{}), math.Inf(1)
		if len(r.Vias) == 0 {
			t.Fatal("no vias to judge")
		}
		for _, v := range r.Vias {
			for i := range b.Copper {
				d = math.Min(d, b.Copper[i].Shape.dist(v.At)-v.Drill/2)
			}
		}
		return d
	}
	if d := nearest(0.35); d < 0.35-1e-6 {
		t.Errorf("a hole is %.3f mm from a pad, want 0.35", d)
	}
	if d := nearest(0); d >= 0.35 {
		t.Errorf("without the rule the nearest hole is %.3f mm away, so this board proves nothing", d)
	}
}
