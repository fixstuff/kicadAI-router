package pcbfile

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ar "github.com/fixstuff/kicadai-router/internal/autoroute"
)

// Boards that each once made the router draw a fault, or claim a connection
// that was not there, without noticing. The expected copper was judged by KiCad.
func open(t *testing.T, name string, opt Options) *File {
	t.Helper()
	f, err := Load(filepath.Join("testdata", name+".kicad_pcb"), opt)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func run(t *testing.T, name string, missing int) (*File, *ar.Result) {
	t.Helper()
	f := open(t, name, Options{})
	r, err := ar.Route(f.Board, ar.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Missing != missing {
		t.Errorf("%d missing, want %d", r.Missing, missing)
	}
	for _, x := range r.Faults {
		t.Error(x)
	}
	return f, r
}

// inBox is the length of new track running through a rectangle on a layer.
func inBox(r *ar.Result, layer int, x0, y0, x1, y1 float64) (n int) {
	for _, k := range r.Tracks {
		for i := 0.0; k.Layer == layer && i <= 100; i++ {
			x, y := k.A.X+(k.B.X-k.A.X)*i/100, k.A.Y+(k.B.Y-k.A.Y)*i/100
			if x > x0 && x < x1 && y > y0 && y < y1 {
				n++
			}
		}
	}
	return
}

func TestCopperTheLoaderMissed(t *testing.T) {
	if _, r := run(t, "footprint_text", 0); inBox(r, 0, 14.4, 5.6, 15.6, 14.4) > 0 {
		t.Error("track through footprint text")
	}
	if _, r := run(t, "text_box", 0); inBox(r, 0, 14, 6, 16, 14) > 0 {
		t.Error("track through a text box")
	}
	run(t, "trapezoid", 0)
	f, _ := run(t, "padstack", 0)
	big := 0
	for _, c := range f.Board.Copper {
		if len(c.Shape.Pts) == 4 && math.Abs(c.Shape.Pts[0].X-c.Shape.Pts[2].X) == 3 {
			big++
			if c.Layers != 1<<(len(f.Board.Layers)-1) {
				t.Errorf("the 3 mm square is on layers %b", c.Layers)
			}
		}
	}
	if big != 1 {
		t.Errorf("%d big pads, want 1", big)
	}
}

func TestTrapezoidLeansTheWayKiCadDrawsIt(t *testing.T) {
	n, _ := parse([]byte(`(pad (rect_delta 0.4 0))`))
	// Corner order: bottom left, top left, top right, bottom right.
	p := padShapes(n, "trapezoid", 2, 1)[0].Pts
	if p[0].Y != 0.7 || p[1].Y != -0.7 || p[2].Y != -0.3 || p[0].X != -1 || p[3].X != 1 {
		t.Errorf("%v", p)
	}
}

func TestPlanesCountAsPoured(t *testing.T) {
	for _, n := range []string{"plane_pads_not_joined", "plane_pour_keepout", "plane_split_by_track"} {
		t.Run(n, func(t *testing.T) {
			if _, r := run(t, n, 0); r.Length == 0 {
				t.Error("nothing was drawn, so nothing is connected")
			}
		})
	}
}

func TestZoneCutOutsAreNotCopper(t *testing.T) {
	f := &File{Board: &ar.Board{Layers: []string{"F.Cu"}, Classes: make([]ar.Class, 1)}, layerIdx: map[string]int{"F.Cu": 0}, netIdx: map[string]int{}}
	pro = &proFile{}
	n, _ := parse([]byte(`(zone (net "G") (layer "F.Cu") (connect_pads thru_hole_only (clearance 0.3)) (min_thickness 0.25)
		(polygon (pts (xy 0 0) (xy 9 0) (xy 9 9) (xy 0 9))) (polygon (pts (xy 3 3) (xy 6 3) (xy 6 6) (xy 3 6))))`))
	f.zone(n, xform{scale: 1})
	if z := f.Board.Zones; len(z) != 1 || len(z[0].Holes) != 1 || z[0].Clear != 0.3 || z[0].MinWidth != 0.25 || z[0].Pads != ar.JoinHoles {
		t.Errorf("%+v", z)
	}
}

func TestBlindViasStopShort(t *testing.T) {
	f, _ := run(t, "blind_via", 0)
	for _, it := range f.Board.Items {
		if it.Name == "via" && it.Layers != 3 {
			t.Errorf("a via from F.Cu to In1.Cu is on layers %b", it.Layers)
		}
	}
}

func TestEscapesRespectHolesAndKeepouts(t *testing.T) {
	run(t, "escape_past_holes", 3) // KiCad agrees that 3 stay open
	run(t, "escape_past_keepout", 3)
}

func TestOldArcsAreOutline(t *testing.T) {
	f, _ := run(t, "v5_arc", 0)
	near := 0
	for _, e := range f.Board.Edge {
		if math.Abs(math.Hypot(e.A.X-15, e.A.Y-10)-2) < 1e-6 {
			near++
		}
	}
	if near < 64 {
		t.Errorf("%d edge pieces on the round cut-out", near)
	}
}

func TestClassesResolveLikeKiCad(t *testing.T) {
	for _, n := range []string{"class_regex", "class_merge"} {
		f, _ := run(t, n, 0)
		hv := 0
		for _, x := range f.Board.Nets {
			if f.Board.Classes[x.Class].Clear == 1 {
				hv++
			}
		}
		if hv == 0 {
			t.Errorf("%s: no net has the 1 mm clearance", n)
		}
	}
}

func TestViaKeepsItsRing(t *testing.T) {
	f := open(t, "annular_ring", Options{})
	if c := f.Board.Classes[0]; c.ViaDia < c.ViaDrill+0.2-1e-9 {
		t.Errorf("%+v", c)
	}
}

func TestWhatRipLeavesAlone(t *testing.T) {
	for _, c := range []struct {
		name string
		opt  Options
		want int
	}{
		{"skip", Options{Rip: []string{"*"}, Keep: []string{"B"}}, 1},
		{"skip", Options{Rip: []string{"*"}}, 0},
		{"locked_v7", Options{Rip: []string{"*"}}, 2},
	} {
		f := open(t, c.name, c.opt)
		out := filepath.Join(t.TempDir(), "o.kicad_pcb")
		if err := f.Write(out, c.opt, nil, nil); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(out)
		if got := strings.Count(string(raw), "(segment"); got < c.want || c.want == 0 && got > 0 {
			t.Errorf("%s %v: %d segments left, want %d", c.name, c.opt, got, c.want)
		}
	}
}

func TestStaleFillsAreDropped(t *testing.T) {
	src := strings.Replace(head, "(segment", `(zone (net 1) (net_name "GND") (layer "F.Cu") (fill yes)
		(polygon (pts (xy 1 1) (xy 9 1) (xy 9 9)))
		(filled_polygon (layer "F.Cu") (pts (xy 1 1) (xy 9 1) (xy 9 9))))
	(segment`, 1)
	p := filepath.Join(t.TempDir(), "b.kicad_pcb")
	os.WriteFile(p, []byte(strings.Replace(src, "PLACE", "(at 10 10)", 1)), 0o600)
	f, err := Load(p, Options{})
	if err != nil {
		t.Fatal(err)
	}
	write := func(k []ar.Track) string {
		if err := f.Write(p, Options{}, k, nil); err != nil {
			t.Fatal(err)
		}
		raw, _ := os.ReadFile(p)
		return string(raw)
	}
	if s := write(nil); !strings.Contains(s, "filled_polygon") || f.Unfilled {
		t.Error("nothing changed, so the fill was still good")
	}
	if s := write([]ar.Track{{A: ar.Pt{X: 2, Y: 2}, B: ar.Pt{X: 3, Y: 2}, Width: 0.2, Net: 1}}); strings.Contains(s, "filled_polygon") ||
		!strings.Contains(s, "(polygon") || !f.Unfilled {
		t.Error("a fill poured round other tracks was kept, or the zone lost")
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Errorf("permissions became %v", st.Mode())
	}
}
