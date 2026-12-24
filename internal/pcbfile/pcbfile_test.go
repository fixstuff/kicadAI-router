package pcbfile

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ar "github.com/fixstuff/kicadai-router/internal/autoroute"
)

// The same part in the older and the newer footprint notation, turned 90°.
const head = `(kicad_pcb
	(version 20241229)
	(layers
		(0 "F.Cu" signal)
		(4 "In1.Cu" power)
		(2 "B.Cu" signal)
		(25 "Edge.Cuts" user)
	)
	(net 0 "")
	(net 1 "GND")
	(net 2 "/a/SIG")
	(footprint "R" (layer "F.Cu")
		PLACE
		(property "Reference" "R1")
		(pad "1" smd rect (at -1 0 90) (size 0.5 0.8) (layers "F.Cu" "F.Mask") (net 1 "GND"))
		(pad "2" thru_hole circle (at 1 0 90) (size 1 1) (drill 0.5) (layers "*.Cu") (net 2 "/a/SIG"))
	)
	(gr_rect (start 0 0) (end 20 20) (layer "Edge.Cuts"))
	(segment (start 10 9) (end 12 9) (width 0.2) (layer "F.Cu") (net 2) (uuid "x"))
	(segment (start 3 3) (end 4 3) (width 0.2) (layer "F.Cu") (net 1) (uuid "y"))
	(via (at 5 5) (size 0.6) (drill 0.3) (layers "F.Cu" "B.Cu") (net 1) (uuid "z"))
)
`

func load(t *testing.T, place, pro string, opt Options) *File {
	t.Helper()
	p := filepath.Join(t.TempDir(), "b.kicad_pcb")
	os.WriteFile(p, []byte(strings.Replace(head, "PLACE", place, 1)), 0o644)
	if pro != "" {
		os.WriteFile(strings.TrimSuffix(p, "pcb")+"pro", []byte(pro), 0o644)
	}
	f, err := Load(p, opt)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestBothFootprintNotations(t *testing.T) {
	for _, place := range []string{`(at 10 10 90)`, `(transform (translate 10 10) (rotate 90) (scale 1 1))`} {
		f := load(t, place, "", Options{})
		if len(f.Board.Items) != 5 || len(f.Board.Layers) != 3 || f.Board.Layers[2] != "B.Cu" || !f.Board.Power[1] {
			t.Fatalf("%s: items %d layers %v", place, len(f.Board.Items), f.Board.Layers)
		}
		// Counter-clockwise with Y down: a pad on the left ends up below.
		a, b := f.Board.Items[0], f.Board.Items[1]
		if math.Hypot(a.At.X-10, a.At.Y-11) > 1e-9 || math.Hypot(b.At.X-10, b.At.Y-9) > 1e-9 {
			t.Errorf("%s: pads at %v %v", place, a.At, b.At)
		}
		if a.Layers != 1 || b.Layers != 7 || len(f.Board.Holes) != 2 {
			t.Errorf("%s: layers %b %b, %d holes", place, a.Layers, b.Layers, len(f.Board.Holes))
		}
	}
}

func TestNetClasses(t *testing.T) {
	f := load(t, `(at 10 10)`, `{"board":{"design_settings":{"rules":{"min_clearance":0.18}}},"net_settings":{
		"classes":[{"name":"Default","clearance":0.1,"track_width":0.25},{"name":"Fast","track_width":0.4},{"name":"Gnd","clearance":0.3}],
		"netclass_patterns":[{"netclass":"Fast","pattern":"/a/*"}],"netclass_assignments":{"GND":["Gnd"]}}}`, Options{})
	want := map[string]ar.Class{
		"GND":    {Name: "Gnd", Width: 0.25, Clear: 0.3, ViaDia: 0.6, ViaDrill: 0.3},
		"/a/SIG": {Name: "Fast", Width: 0.4, Clear: 0.18, ViaDia: 0.6, ViaDrill: 0.3},
	}
	for _, n := range f.Board.Nets {
		if c := f.Board.Classes[n.Class]; c != want[n.Name] {
			t.Errorf("%s: %+v, want %+v", n.Name, c, want[n.Name])
		}
	}
}

func TestLengthLimits(t *testing.T) {
	pro := `{"net_settings":{"classes":[{"name":"Default"},{"name":"Fast","track_width":0.4}],"netclass_patterns":[{"netclass":"Fast","pattern":"/a/*"}]}}`
	for _, c := range []struct {
		dru, cli string
		sig, gnd float64
		note     string // what a warning has to say
	}{
		{"", "", 0, 0, ""},
		{"", "/a/*=20", 20, 0, ""},
		{`(rule "r" (constraint length (max 12.5mm)) (condition "A.NetName == '/A/sig'"))`, "", 12.5, 0, ""},
		{`(rule r (condition "A.NetClass == 'Fa*'") (constraint length (min 1mm) (max 1in)))`, "", 25.4, 0, "not the minimum"},
		{`(rule r (condition "A.hasNetclass('Fast')") (constraint length (max 500mil)))`, "", 12.7, 0, ""},
		{"(rule all (constraint length (max 30mm)))\n# (rule x (constraint length (max 1mm)))\n(rule r (condition \"A.NetName == 'GND'\") (constraint length (max 9mm)))", "", 30, 9, ""},
		{`(rule r (constraint length (max 30mm)))`, "G?D=7", 30, 7, ""},
		{`(rule r (condition "A.NetName == 'GND' && A.Layer == 'F.Cu'") (constraint length (max 9mm)))`, "", 0, 0, "condition not understood"},
		{`(rule r (layer inner) (constraint length (max 9mm)))`, "", 0, 0, "by layer"},
		{`(rule r (constraint length (min 9mm)))`, "", 0, 0, "no maximum"},
		{`(rule r (constraint clearance (min 1mm)))`, "", 0, 0, "other than length"},
		{`(rule r (constraint length`, "", 0, 0, "no custom rules read"},
		{"", "nosuch=3", 0, 0, "no net fits"},
	} {
		p := filepath.Join(t.TempDir(), "b.kicad_pcb")
		os.WriteFile(p, []byte(strings.Replace(head, "PLACE", "(at 10 10)", 1)), 0o644)
		os.WriteFile(strings.TrimSuffix(p, "pcb")+"pro", []byte(pro), 0o644)
		if c.dru != "" {
			os.WriteFile(strings.TrimSuffix(p, "pcb")+"dru", []byte("(version 1)\n"+c.dru), 0o644)
		}
		f, err := Load(p, Options{})
		if err != nil {
			t.Fatal(err)
		}
		var extra []Limit
		if c.cli != "" {
			l, err := ParseLimit(c.cli)
			if err != nil {
				t.Fatal(err)
			}
			extra = append(extra, l)
		}
		got := map[string]float64{}
		for i, v := range f.MaxLengths(extra) {
			got[f.Board.Nets[i].Name] = v
		}
		if math.Abs(got["/a/SIG"]-c.sig) > 1e-9 || math.Abs(got["GND"]-c.gnd) > 1e-9 {
			t.Errorf("%s %s: %v", c.dru, c.cli, got)
		}
		if w := strings.Join(f.Warnings, "; "); !strings.Contains(w, c.note) || c.note == "" && w != "" {
			t.Errorf("%s: warnings %q, want %q", c.dru, w, c.note)
		}
	}
	for _, s := range []string{"", "x", "x=", "=3", "x=-3", "x=0", "x=3furlongs"} {
		if _, err := ParseLimit(s); err == nil {
			t.Errorf("%q was taken for a limit", s)
		}
	}
}

func TestWriteTouchesOnlyWhatItShould(t *testing.T) {
	opt := Options{Rip: []string{"/a/*"}}
	f := load(t, `(at 10 10)`, "", opt)
	out := filepath.Join(t.TempDir(), "o.kicad_pcb")
	if err := f.Write(out, opt, []ar.Track{{A: ar.Pt{X: 1.5, Y: 2}, B: ar.Pt{X: -3, Y: 2.123456}, Width: 0.2, Layer: 2, Net: 0}}, nil); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(out)
	s := string(raw)
	for _, k := range []string{`(uuid "y")`, `(uuid "z")`, `(end -3 2.123456)`, `(layer "B.Cu")`, `(property "Reference" "R1")`} {
		if !strings.Contains(s, k) {
			t.Errorf("%s is missing", k)
		}
	}
	if strings.Contains(s, `(uuid "x")`) {
		t.Error("the ripped track is still there")
	}
	g, err := Load(out, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Board.Items) != 5 {
		t.Errorf("%d items after a round trip", len(g.Board.Items))
	}
}
