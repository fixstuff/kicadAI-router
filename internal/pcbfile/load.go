package pcbfile

import (
	"encoding/json"
	"fmt"
	"math"
	"math/bits"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	ar "github.com/fixstuff/kicadai-router/internal/autoroute"
)

// File is a loaded board plus what is needed to write it back.
type File struct {
	Path     string
	Src      []byte
	Board    *ar.Board
	Warnings []string
	Unfilled bool // Write dropped stale zone fills: the board needs a refill

	root     *node
	netNum   map[string]string // net name -> number, for files that number nets
	numNet   map[string]string
	numbered bool
	layerIdx map[string]int
	netIdx   map[string]int
	classOf  func(map[string]any) ar.Class
}

// Options say what existing routing to do with.
type Options struct {
	// Rip drops existing tracks and vias of these nets ("*" matches any run of
	// characters). Nil keeps everything already on the board.
	Rip []string
	// Keep protects nets from Rip.
	Keep []string
}

func matchAny(pats []string, net string) bool {
	for _, p := range pats {
		if Match(p, net) {
			return true
		}
	}
	return false
}

// ripped reports whether a wire goes. Load and Write both ask here, so that
// what the router saw is what the file ends up with.
func (f *File) ripped(opt Options, n *node) bool {
	net := f.netName(n)
	return matchAny(opt.Rip, net) && !matchAny(opt.Keep, net) && !locked(n)
}

// locked reads both spellings: (locked yes), and the bare word of KiCad 6 and 7.
func locked(n *node) bool {
	if l := n.get("locked"); l != nil {
		return l.str(0) != "no"
	}
	for _, a := range n.args() {
		if a == "locked" {
			return true
		}
	}
	return false
}

// Match is a '*'/'?' wildcard match; unlike path.Match, '/' is not special,
// because KiCad net names are full of them.
func Match(pat, s string) bool {
	if pat == s || pat == "*" {
		return true
	}
	esc := func(x string) string { return strings.ReplaceAll(x, "/", "\x01") }
	pat = strings.NewReplacer("[", `\[`, "]", `\]`).Replace(esc(pat))
	ok, _ := path.Match(pat, esc(s))
	return ok
}

func Load(file string, opt Options) (*File, error) {
	src, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	root, err := parse(src)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if root.head() != "kicad_pcb" {
		return nil, fmt.Errorf("%s is not a KiCad board", file)
	}
	f := &File{Path: file, Src: src, root: root, Board: &ar.Board{},
		netNum: map[string]string{}, numNet: map[string]string{}, layerIdx: map[string]int{}, netIdx: map[string]int{}}
	b := f.Board

	f.loadLayers()
	for _, n := range root.all("net") {
		if len(n.args()) == 2 {
			f.numbered = true
			f.netNum[n.str(1)] = n.str(0)
			f.numNet[n.str(0)] = n.str(1)
		}
	}
	if err := f.loadRules(); err != nil {
		return nil, err
	}

	for _, n := range root.list {
		switch n.head() {
		case "footprint", "module":
			f.footprint(n)
		case "gr_line", "gr_arc", "gr_circle", "gr_rect", "gr_poly", "gr_curve", "gr_text":
			f.graphic(n, xform{scale: 1}, nil)
		case "zone":
			f.zone(n, xform{scale: 1})
		case "segment", "arc", "via":
			if !f.ripped(opt, n) {
				f.wire(n, f.net(f.netName(n)))
			}
		case "table", "dimension", "barcode", "gr_text_box":
			f.boxed(n, xform{scale: 1})
		}
	}
	if len(b.Edge) == 0 {
		return nil, fmt.Errorf("%s has no board outline on Edge.Cuts", file)
	}
	return f, nil
}

func (f *File) loadLayers() {
	type cu struct {
		name string
		pwr  bool
		ord  int
	}
	var ls []cu
	for i, n := range f.root.get("layers").list {
		if !n.isList || len(n.list) < 3 {
			continue
		}
		name := n.list[1].atom
		if !strings.HasSuffix(name, ".Cu") {
			continue
		}
		o := i
		if name == "B.Cu" {
			o = 1 << 20
		}
		ls = append(ls, cu{name, n.list[2].atom == "power", o})
	}
	sort.SliceStable(ls, func(i, j int) bool { return ls[i].ord < ls[j].ord })
	for i, l := range ls {
		f.layerIdx[l.name] = i
		f.Board.Layers = append(f.Board.Layers, l.name)
		f.Board.Power = append(f.Board.Power, l.pwr)
	}
}

func (f *File) mask(names []string) uint32 {
	var m uint32
	n := len(f.Board.Layers)
	for _, s := range names {
		switch s {
		case "*.Cu":
			m |= 1<<n - 1
		case "F&B.Cu":
			m |= 1 | 1<<(n-1)
		case "*In.Cu", "In*.Cu":
			m |= (1<<n - 1) &^ (1 | 1<<(n-1))
		default:
			if i, ok := f.layerIdx[s]; ok {
				m |= 1 << i
			}
		}
	}
	return m
}

func layersOf(n *node) []string {
	if l := n.get("layers"); l != nil {
		return l.args()
	}
	return n.get("layer").args()
}

func (f *File) netName(n *node) string {
	x := n.get("net")
	if x == nil {
		return ""
	}
	if a := x.args(); len(a) == 2 {
		return a[1]
	}
	s := x.str(0)
	if f.numbered {
		if name, ok := f.numNet[s]; ok {
			return name
		}
	}
	return s
}

func (f *File) net(name string) int {
	if name == "" {
		return -1
	}
	if i, ok := f.netIdx[name]; ok {
		return i
	}
	i := len(f.Board.Nets)
	f.netIdx[name] = i
	f.Board.Nets = append(f.Board.Nets, ar.Net{Name: name, Class: f.classFor(name)})
	return i
}

// --- design rules -----------------------------------------------------------

type proFile struct {
	Board struct {
		DesignSettings struct {
			Rules map[string]any `json:"rules"`
		} `json:"design_settings"`
	} `json:"board"`
	NetSettings struct {
		Classes  []map[string]any `json:"classes"`
		Patterns []struct {
			Netclass string `json:"netclass"`
			Pattern  string `json:"pattern"`
		} `json:"netclass_patterns"`
		Assign map[string]any `json:"netclass_assignments"`
	} `json:"net_settings"`
}

var pro *proFile // set per Load; Load is not concurrent

func fnum(m map[string]any, k string, d float64) float64 {
	if v, ok := m[k].(float64); ok {
		return v
	}
	return d
}

func (f *File) loadRules() error {
	pro = &proFile{}
	name := strings.TrimSuffix(f.Path, ".kicad_pcb")
	raw, err := os.ReadFile(name + ".kicad_pro")
	if err != nil {
		f.Warnings = append(f.Warnings, "no .kicad_pro beside the board: using KiCad's default rules")
	} else if err := json.Unmarshal(raw, pro); err != nil {
		return fmt.Errorf("%s.kicad_pro: %w", name, err)
	}
	if _, err := os.Stat(name + ".kicad_dru"); err == nil {
		f.Warnings = append(f.Warnings, "custom rules (.kicad_dru) are not read by the router; DRC still judges them")
	}
	r := pro.Board.DesignSettings.Rules
	f.Board.Rules = ar.Rules{
		MinClear:   fnum(r, "min_clearance", 0),
		MinWidth:   fnum(r, "min_track_width", 0.1),
		EdgeClear:  fnum(r, "min_copper_edge_clearance", 0.5),
		HoleClear:  fnum(r, "min_hole_clearance", 0.25),
		HoleToHole: fnum(r, "min_hole_to_hole", 0.25),
	}
	minVia := fnum(r, "min_via_diameter", 0)
	minDrill := fnum(r, "min_through_hole_diameter", 0)
	minRing := fnum(r, "min_via_annular_width", 0)

	def := ar.Class{Name: "Default", Width: 0.2, Clear: 0.2, ViaDia: 0.6, ViaDrill: 0.3}
	get := func(m map[string]any, d ar.Class) ar.Class {
		c := ar.Class{Width: fnum(m, "track_width", d.Width), Clear: fnum(m, "clearance", d.Clear),
			ViaDia: fnum(m, "via_diameter", d.ViaDia), ViaDrill: fnum(m, "via_drill", d.ViaDrill)}
		c.Name, _ = m["name"].(string)
		c.Clear = math.Max(c.Clear, f.Board.Rules.MinClear)
		c.Width = math.Max(c.Width, f.Board.Rules.MinWidth)
		c.ViaDia = math.Max(c.ViaDia, minVia)
		c.ViaDrill = math.Max(c.ViaDrill, minDrill)
		c.ViaDia = math.Max(c.ViaDia, c.ViaDrill+2*minRing)
		return c
	}
	for _, m := range pro.NetSettings.Classes {
		if m["name"] == "Default" {
			def = get(m, def)
		}
	}
	f.Board.Classes = []ar.Class{def}
	f.classOf = func(m map[string]any) ar.Class { return get(m, def) }
	return nil
}

// classFor gives a net its class the way KiCad does: every class assigned to it
// by name or by pattern counts, and each value comes from the class of highest
// priority (lowest number) that sets it.
func (f *File) classFor(net string) int {
	want := map[string]bool{}
	switch v := pro.NetSettings.Assign[net].(type) {
	case string:
		want[v] = true
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				want[s] = true
			}
		}
	}
	for _, p := range pro.NetSettings.Patterns {
		if classMatch(p.Pattern, net) {
			want[p.Netclass] = true
		}
	}
	var ms []map[string]any
	for _, m := range pro.NetSettings.Classes {
		if name, _ := m["name"].(string); name != "Default" && want[name] {
			ms = append(ms, m)
		}
	}
	if len(ms) == 0 {
		return 0
	}
	sort.SliceStable(ms, func(i, j int) bool {
		a, b := fnum(ms[i], "priority", math.MaxInt32), fnum(ms[j], "priority", math.MaxInt32)
		if a != b {
			return a < b
		}
		return ms[i]["name"].(string) < ms[j]["name"].(string)
	})
	all := map[string]any{}
	var names []string
	for _, m := range ms {
		names = append(names, m["name"].(string))
		for k, v := range m {
			if _, ok := all[k]; !ok && v != nil {
				all[k] = v
			}
		}
	}
	all["name"] = strings.Join(names, ",")
	c := f.classOf(all)
	for i := range f.Board.Classes {
		if f.Board.Classes[i] == c {
			return i
		}
	}
	f.Board.Classes = append(f.Board.Classes, c)
	return len(f.Board.Classes) - 1
}

// classMatch is KiCad's net class pattern: a wildcard or a regular expression,
// whichever fits.
func classMatch(pat, net string) bool {
	if Match(pat, net) {
		return true
	}
	re, err := regexp.Compile("^(?:" + pat + ")$")
	return err == nil && re.MatchString(net)
}

// --- geometry ---------------------------------------------------------------

// xform places footprint-local coordinates on the board. KiCad angles are
// counter-clockwise with Y pointing down.
type xform struct {
	x, y, rot, scale float64
}

func rotate(p ar.Pt, deg float64) ar.Pt {
	if deg == 0 {
		return p
	}
	s, c := math.Sincos(deg * math.Pi / 180)
	return ar.Pt{X: p.X*c + p.Y*s, Y: -p.X*s + p.Y*c}
}

func (t xform) at(x, y float64) ar.Pt {
	p := rotate(ar.Pt{X: x * t.scale, Y: y * t.scale}, t.rot)
	return ar.Pt{X: p.X + t.x, Y: p.Y + t.y}
}

func (t xform) pt(n *node) ar.Pt { return t.at(n.num(0), n.num(1)) }

func (f *File) footprint(n *node) {
	t := xform{scale: 1}
	zt := xform{scale: 1} // zones are board-absolute in the older format
	if tr := n.get("transform"); tr != nil {
		p := tr.get("translate")
		t = xform{p.num(0), p.num(1), tr.get("rotate").num(0), 1}
		zt = t
	} else if at := n.get("at"); at != nil {
		t = xform{at.num(0), at.num(1), at.num(2), 1}
	}
	ref := ""
	for _, p := range n.all("property") {
		if p.str(0) == "Reference" {
			ref = p.str(1)
		}
	}
	var fpClear float64
	if c := n.get("clearance"); c != nil {
		fpClear = c.num(0)
	}
	// Pads first: graphics are judged by which pads they touch.
	for _, c := range n.all("pad") {
		f.pad(c, n, t, ref, fpClear)
	}
	for _, c := range n.list {
		switch c.head() {
		case "fp_line", "fp_arc", "fp_circle", "fp_rect", "fp_poly", "fp_curve":
			f.graphic(c, t, n)
		case "fp_text", "property":
			// Written with the footprint's turn included or not depending on
			// the version: reserve both.
			if m := f.mask(layersOf(c)); m != 0 && !hidden(c) {
				f.text(c, m, t, 0)
				if t.rot != 0 {
					f.text(c, m, t, t.rot)
				}
			}
		case "fp_text_box", "table", "dimension", "barcode":
			f.boxed(c, t)
		case "zone":
			f.zone(c, zt)
		}
	}
}

func (f *File) pad(n, fp *node, t xform, ref string, fpClear float64) {
	at, size := n.get("at"), n.get("size")
	if at == nil || size == nil {
		return
	}
	kind, shape := n.str(1), n.str(2)
	pos := t.pt(at)
	rot := at.num(2) // already includes the footprint's own rotation
	w, h := size.num(0), size.num(1)
	net := f.net(f.netName(n))
	name := ref + "." + n.str(0)
	mask := f.mask(layersOf(n))

	clr := fpClear
	if c := n.get("clearance"); c != nil {
		clr = c.num(0)
	}
	var off ar.Pt
	if d := n.get("drill"); d != nil {
		if o := d.get("offset"); o != nil {
			off = ar.Pt{X: o.num(0), Y: o.num(1)}
		}
		a := d.args()
		dw, dh := 0.0, 0.0
		if len(a) > 0 && a[0] == "oval" {
			dw = d.num(1)
			dh = dw
			if len(a) > 2 {
				dh = d.num(2)
			}
		} else {
			dw = d.num(0)
			dh = dw
		}
		if dw > 0 && dh > 0 {
			hn := net
			if kind == "np_thru_hole" {
				hn = -1
			}
			f.Board.Holes = append(f.Board.Holes, ar.Hole{
				Shape: place(slot(dw, dh), pos, rot, ar.Pt{}), Net: hn, NPTH: kind == "np_thru_hole", Clear: clr})
		}
	}
	if mask == 0 {
		return
	}
	if kind == "np_thru_hole" {
		if d := n.get("drill"); d != nil && w <= d.num(0)+1e-6 {
			return // a bare hole, no copper
		}
	}

	join := ar.JoinAsZone
	zc := n.get("zone_connect")
	if zc == nil {
		zc = fp.get("zone_connect")
	}
	if zc != nil {
		join = map[string]ar.Join{"0": ar.JoinNone, "3": ar.JoinHoles}[zc.str(0)]
		if zc.str(0) == "1" || zc.str(0) == "2" {
			join = ar.JoinAll
		}
	}
	item := -1
	if net >= 0 {
		item = len(f.Board.Items)
		f.Board.Items = append(f.Board.Items, ar.Item{Net: net, At: place(ar.Shape{Pts: []ar.Pt{{}}}, pos, rot, off).Pts[0],
			Name: name, Pad: true, Layers: mask, Join: join, Drilled: kind == "thru_hole"})
	}
	// Other layers may carry another shape; what they do not mention looks like
	// the front.
	if ps := n.get("padstack"); ps != nil {
		front := uint32(1)
		for _, l := range ps.all("layer") {
			var lm uint32
			if l.str(0) == "Inner" {
				lm = f.mask([]string{"In*.Cu"})
			} else {
				lm = f.mask([]string{l.str(0)})
			}
			sz := l.get("size")
			if lm &= mask &^ front; lm == 0 || sz == nil {
				continue
			}
			mask &^= lm
			o := off
			if x := l.get("offset"); x != nil {
				o = ar.Pt{X: x.num(0), Y: x.num(1)}
			}
			lh := sz.num(1)
			if len(sz.args()) < 2 {
				lh = sz.num(0)
			}
			lshape := l.get("shape").str(0)
			if lshape == "" {
				lshape = shape
			}
			for _, x := range padShapes(l, lshape, sz.num(0), lh) {
				f.Board.Copper = append(f.Board.Copper, ar.Copper{Shape: place(x, pos, rot, o),
					Layers: lm, Net: net, Clear: clr, Item: item})
			}
		}
	}
	for _, x := range padShapes(n, shape, w, h) {
		f.Board.Copper = append(f.Board.Copper, ar.Copper{Shape: place(x, pos, rot, off),
			Layers: mask, Net: net, Clear: clr, Item: item})
	}
}

// padShapes is the copper of a pad, or of one layer of its stack, around its
// own middle.
func padShapes(n *node, shape string, w, h float64) (out []ar.Shape) {
	add := func(s ar.Shape) { out = append(out, s) }
	switch shape {
	case "circle":
		add(ar.Shape{Pts: []ar.Pt{{}}, R: w / 2})
	case "oval":
		add(slot(w, h))
	case "roundrect":
		rr := 0.25
		if x := n.get("roundrect_rratio"); x != nil {
			rr = x.num(0)
		}
		r := math.Min(w, h) * rr
		if n.get("chamfer") != nil {
			r = 0
		}
		add(rect(w-2*r, h-2*r, r))
	case "trapezoid":
		var dx, dy float64
		if d := n.get("rect_delta"); d != nil {
			dx, dy = d.num(0)/2, d.num(1)/2
		}
		add(ar.Shape{Pts: []ar.Pt{{X: -w/2 - dy, Y: h/2 + dx}, {X: -w/2 + dy, Y: -h/2 - dx},
			{X: w/2 - dy, Y: -h/2 + dx}, {X: w/2 + dy, Y: h/2 - dx}}})
	case "custom":
		if o := n.get("options"); o != nil && o.get("anchor").str(0) == "circle" {
			add(ar.Shape{Pts: []ar.Pt{{}}, R: math.Min(w, h) / 2})
		} else {
			add(rect(w, h, 0))
		}
		if p := n.get("primitives"); p != nil {
			for _, g := range p.list[1:] {
				if g.isList {
					for _, s := range shapes(g, xform{scale: 1}, true) {
						add(s)
					}
				}
			}
		}
	default:
		add(rect(w, h, 0))
	}
	return out
}

func slot(w, h float64) ar.Shape {
	r := math.Min(w, h) / 2
	if w > h+1e-9 {
		return ar.Shape{Pts: []ar.Pt{{X: -(w/2 - r)}, {X: w/2 - r}}, R: r}
	} else if h > w+1e-9 {
		return ar.Shape{Pts: []ar.Pt{{Y: -(h/2 - r)}, {Y: h/2 - r}}, R: r}
	}
	return ar.Shape{Pts: []ar.Pt{{}}, R: r}
}

func rect(w, h, r float64) ar.Shape {
	switch {
	case w < 1e-6 && h < 1e-6:
		return ar.Shape{Pts: []ar.Pt{{}}, R: r}
	case w < 1e-6:
		return ar.Shape{Pts: []ar.Pt{{Y: -h / 2}, {Y: h / 2}}, R: r}
	case h < 1e-6:
		return ar.Shape{Pts: []ar.Pt{{X: -w / 2}, {X: w / 2}}, R: r}
	}
	return ar.Shape{Pts: []ar.Pt{{X: -w / 2, Y: -h / 2}, {X: w / 2, Y: -h / 2},
		{X: w / 2, Y: h / 2}, {X: -w / 2, Y: h / 2}}, R: r}
}

func place(s ar.Shape, at ar.Pt, rot float64, off ar.Pt) ar.Shape {
	out := ar.Shape{R: s.R, Pts: make([]ar.Pt, len(s.Pts))}
	for i, p := range s.Pts {
		q := rotate(ar.Pt{X: p.X + off.X, Y: p.Y + off.Y}, rot)
		out.Pts[i] = ar.Pt{X: q.X + at.X, Y: q.Y + at.Y}
	}
	return out
}

// arcPts samples the arc through three points.
func arcPts(a, m, b ar.Pt) []ar.Pt {
	d := 2 * (a.X*(m.Y-b.Y) + m.X*(b.Y-a.Y) + b.X*(a.Y-m.Y))
	if math.Abs(d) < 1e-9 {
		return []ar.Pt{a, b}
	}
	a2, m2, b2 := a.X*a.X+a.Y*a.Y, m.X*m.X+m.Y*m.Y, b.X*b.X+b.Y*b.Y
	c := ar.Pt{X: (a2*(m.Y-b.Y) + m2*(b.Y-a.Y) + b2*(a.Y-m.Y)) / d,
		Y: (a2*(b.X-m.X) + m2*(a.X-b.X) + b2*(m.X-a.X)) / d}
	r := math.Hypot(a.X-c.X, a.Y-c.Y)
	t0 := math.Atan2(a.Y-c.Y, a.X-c.X)
	tm := math.Atan2(m.Y-c.Y, m.X-c.X) - t0
	t1 := math.Atan2(b.Y-c.Y, b.X-c.X) - t0
	norm := func(v float64) float64 { return math.Mod(v+4*math.Pi, 2*math.Pi) }
	sweep := norm(t1)
	if norm(tm) > sweep {
		sweep -= 2 * math.Pi
	}
	n := int(math.Ceil(math.Abs(sweep) * math.Sqrt(r/0.008))) // chord error ~1 µm
	n = max(4, min(n, 128))
	out := make([]ar.Pt, n+1)
	for i := range out {
		s, co := math.Sincos(t0 + sweep*float64(i)/float64(n))
		out[i] = ar.Pt{X: c.X + r*co, Y: c.Y + r*s}
	}
	out[0], out[n] = a, b
	return out
}

func polyPts(n *node, t xform) []ar.Pt {
	var out []ar.Pt
	p := n.get("pts")
	if p == nil {
		return nil
	}
	for _, c := range p.list[1:] {
		switch c.head() {
		case "xy":
			out = append(out, t.pt(c))
		case "arc":
			out = append(out, arcPts(t.pt(c.get("start")), t.pt(c.get("mid")), t.pt(c.get("end")))...)
		}
	}
	return out
}

// outline returns a graphic as polylines, with whether each is closed.
func outline(n *node, t xform) (lines [][]ar.Pt, closed bool) {
	h := n.head()
	kind := h[strings.IndexByte(h, '_')+1:]
	switch kind {
	case "line":
		return [][]ar.Pt{{t.pt(n.get("start")), t.pt(n.get("end"))}}, false
	case "arc":
		if n.get("mid") == nil { // before KiCad 6: centre, one end, sweep
			c, e, sw := n.get("start"), n.get("end"), n.get("angle").num(0)
			var p []ar.Pt
			for i := 0; i <= 64; i++ {
				q := rotate(ar.Pt{X: e.num(0) - c.num(0), Y: e.num(1) - c.num(1)}, -sw*float64(i)/64)
				p = append(p, t.at(c.num(0)+q.X, c.num(1)+q.Y))
			}
			return [][]ar.Pt{p}, false
		}
		return [][]ar.Pt{arcPts(t.pt(n.get("start")), t.pt(n.get("mid")), t.pt(n.get("end")))}, false
	case "rect":
		a, b := n.get("start"), n.get("end")
		return [][]ar.Pt{{t.pt(a), t.at(b.num(0), a.num(1)), t.pt(b), t.at(a.num(0), b.num(1))}}, true
	case "circle":
		c, e := t.pt(n.get("center")), t.pt(n.get("end"))
		opp := ar.Pt{X: 2*c.X - e.X, Y: 2*c.Y - e.Y}
		q1 := ar.Pt{X: c.X - (e.Y - c.Y), Y: c.Y + (e.X - c.X)}
		q2 := ar.Pt{X: c.X + (e.Y - c.Y), Y: c.Y - (e.X - c.X)}
		p := append(arcPts(e, q1, opp), arcPts(opp, q2, e)[1:]...)
		return [][]ar.Pt{p[:len(p)-1]}, true
	case "poly":
		return [][]ar.Pt{polyPts(n, t)}, true
	case "curve":
		p := polyPts(n, t)
		if len(p) != 4 {
			return [][]ar.Pt{p}, false
		}
		var out []ar.Pt
		for i := 0; i <= 32; i++ {
			u := float64(i) / 32
			v := 1 - u
			a, b, c, d := v*v*v, 3*v*v*u, 3*v*u*u, u*u*u
			out = append(out, ar.Pt{X: a*p[0].X + b*p[1].X + c*p[2].X + d*p[3].X,
				Y: a*p[0].Y + b*p[1].Y + c*p[2].Y + d*p[3].Y})
		}
		return [][]ar.Pt{out}, false
	}
	return nil, false
}

func lineWidth(n *node) float64 {
	if s := n.get("stroke"); s != nil {
		return s.get("width").num(0)
	}
	return n.get("width").num(0)
}

func filled(n *node) bool {
	x := n.get("fill")
	if x == nil {
		return n.head() == "gr_poly" || n.head() == "fp_poly"
	}
	v := x.str(0)
	return v == "yes" || v == "solid"
}

// shapes turns a graphic into copper shapes. Pad primitives are always solid
// when they are polygons.
func shapes(n *node, t xform, primitive bool) []ar.Shape {
	lines, closed := outline(n, t)
	w := lineWidth(n)
	var out []ar.Shape
	for _, l := range lines {
		if closed && len(l) >= 3 && (filled(n) || (primitive && n.head() == "gr_poly")) {
			if n.head() == "gr_circle" || n.head() == "fp_circle" {
				c, e := t.pt(n.get("center")), t.pt(n.get("end"))
				out = append(out, ar.Shape{Pts: []ar.Pt{c}, R: math.Hypot(c.X-e.X, c.Y-e.Y) + w/2})
				continue
			}
			out = append(out, ar.Shape{Pts: l, R: w / 2})
			continue
		}
		for i := 1; i < len(l); i++ {
			out = append(out, ar.Shape{Pts: []ar.Pt{l[i-1], l[i]}, R: w / 2})
		}
		if closed && len(l) >= 3 {
			out = append(out, ar.Shape{Pts: []ar.Pt{l[len(l)-1], l[0]}, R: w / 2})
		}
	}
	return out
}

func (f *File) graphic(n *node, t xform, fp *node) {
	ls := layersOf(n)
	for _, l := range ls {
		if l == "Edge.Cuts" {
			lines, closed := outline(n, t)
			for _, p := range lines {
				for i := 1; i < len(p); i++ {
					f.Board.Edge = append(f.Board.Edge, ar.Seg{A: p[i-1], B: p[i]})
				}
				if closed && len(p) > 2 {
					f.Board.Edge = append(f.Board.Edge, ar.Seg{A: p[len(p)-1], B: p[0]})
				}
			}
			return
		}
	}
	for _, l := range ls {
		if l == "F.Mask" || l == "B.Mask" {
			f.maskOpening(n, t, l)
		}
	}
	m := f.mask(ls)
	if m == 0 {
		return
	}
	net := f.net(f.netName(n))
	if n.head() == "gr_text" {
		f.text(n, m, t, 0)
		return
	}
	for _, s := range shapes(n, t, false) {
		// Copper art inside a footprint (net ties, printed antennas) touches its
		// own pads on purpose; as net-less copper it must not seal them in, so
		// it is given the net of the pad it touches.
		if net < 0 && fp != nil {
			net = f.touching(s, m)
		}
		f.Board.Copper = append(f.Board.Copper, ar.Copper{Shape: s, Layers: m, Net: net, Item: -1})
	}
}

// maskOpening keeps copper out from under a drawn gap in the solder mask, where
// it would be exposed. Openings over pads are there for the pads.
func (f *File) maskOpening(n *node, t xform, layer string) {
	if strings.HasSuffix(n.head(), "_text") {
		return
	}
	m := uint32(1)
	if layer == "B.Mask" {
		m = 1 << (len(f.Board.Layers) - 1)
	}
	for _, s := range shapes(n, t, false) {
		if f.touching(s, m) < 0 {
			f.Board.Copper = append(f.Board.Copper, ar.Copper{Shape: s, Layers: m, Net: -1, Clear: 0.01, Item: -1})
		}
	}
}

func (f *File) touching(s ar.Shape, m uint32) int {
	for i := len(f.Board.Copper) - 1; i >= 0 && i > len(f.Board.Copper)-200; i-- {
		c := &f.Board.Copper[i]
		if c.Net >= 0 && c.Layers&m != 0 && ar.Overlap(&c.Shape, &s) {
			return c.Net
		}
	}
	return -1
}

func hidden(n *node) bool {
	for _, x := range []*node{n, n.get("effects")} {
		if h := x.get("hide"); h != nil && h.str(0) != "no" {
			return true
		}
		for _, a := range x.args() {
			if x != n && a == "hide" {
				return true
			}
		}
	}
	a := n.args()
	return len(a) > 2 && a[len(a)-1] == "hide" // (fp_text user "x" hide)
}

// boxed reserves the whole extent of things on copper that are not modelled in
// detail: text boxes, tables, dimensions, bar codes.
func (f *File) boxed(n *node, t xform) {
	m := f.mask(layersOf(n))
	if m == 0 {
		return
	}
	x0, y0, x1, y1 := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	var walk func(n *node, grow float64)
	walk = func(n *node, grow float64) {
		for _, c := range n.list {
			if !c.isList {
				continue
			}
			switch c.head() {
			case "start", "end", "at", "xy":
				p := t.pt(c)
				x0, y0 = math.Min(x0, p.X-grow), math.Min(y0, p.Y-grow)
				x1, y1 = math.Max(x1, p.X+grow), math.Max(y1, p.Y+grow)
			case "size", "margins", "uuid", "net":
			case "gr_text":
				size := c.get("effects").get("font").get("size")
				walk(c, size.num(0)*float64(len([]rune(c.str(0)))+1))
			default:
				walk(c, grow)
			}
		}
	}
	grow := 0.5
	if n.head() == "barcode" { // placed by its middle, so allow for its full size
		grow += math.Hypot(n.get("size").num(0), n.get("size").num(1))
	}
	walk(n, grow)
	if x0 > x1 {
		return
	}
	f.Warnings = append(f.Warnings, fmt.Sprintf("a %s on copper is kept clear as a box from %.1f,%.1f to %.1f,%.1f",
		n.head(), x0, y0, x1, y1))
	f.Board.Copper = append(f.Board.Copper, ar.Copper{Layers: m, Net: -1, Item: -1,
		Shape: ar.Shape{Pts: []ar.Pt{{X: x0, Y: y0}, {X: x1, Y: y0}, {X: x1, Y: y1}, {X: x0, Y: y1}}}})
}

// text reserves the bounding box of copper lettering: its strokes are not
// modelled, and a box errs on the safe side.
func (f *File) text(n *node, m uint32, t xform, turn float64) {
	at := n.get("at")
	font := n.get("effects").get("font")
	h, w := font.get("size").num(0), font.get("size").num(1)
	str := n.str(0)
	if n.head() != "gr_text" { // (fp_text user "x"), (property "Name" "x")
		str = n.str(1)
	}
	lines := strings.Split(str, "\n")
	cols := 0
	for _, l := range lines {
		cols = max(cols, len([]rune(l)))
	}
	thick := font.get("thickness").num(0)
	tw, th := w*float64(cols)*1.15+thick, h*1.6*float64(len(lines))+thick
	x, y := -tw/2, -th/2
	if j := n.get("effects").get("justify"); j != nil {
		mir := false
		for _, a := range j.args() {
			mir = mir || a == "mirror"
		}
		for _, a := range j.args() {
			switch a {
			case "left":
				x = 0
				if mir {
					x = -tw
				}
			case "right":
				x = -tw
				if mir {
					x = 0
				}
			case "top":
				y = 0
			case "bottom":
				y = -th
			}
		}
	}
	grow := 0.0
	for _, a := range n.get("layer").args() {
		if a == "knockout" {
			grow = 0.5 * math.Max(h, w) // the box the letters are cut out of
		}
	}
	s := rect(tw+2*grow, th+2*grow, 0)
	f.Board.Copper = append(f.Board.Copper, ar.Copper{Layers: m, Net: -1, Item: -1,
		Shape: place(s, t.pt(at), at.num(2)+turn, ar.Pt{X: x + tw/2, Y: y + th/2})})
}

func (f *File) zone(n *node, t xform) {
	m := f.mask(layersOf(n))
	if m == 0 {
		return
	}
	k := n.get("keepout")
	name := f.netName(n)
	if nn := n.get("net_name"); nn != nil {
		name = nn.str(0)
	}
	if k == nil && (name == "" || n.get("attr").get("teardrop") != nil) {
		return
	}
	// The first polygon is the outline, the rest are cut-outs in it.
	var outer []ar.Pt
	var holes [][]ar.Pt
	for _, pn := range n.all("polygon") {
		if p := polyPts(pn, t); len(p) >= 3 {
			if outer == nil {
				outer = p
			} else {
				holes = append(holes, p)
			}
		}
	}
	if outer == nil {
		return
	}
	if k != nil {
		no := func(what string) bool { return k.get(what).str(0) == "not_allowed" }
		f.Board.Keepouts = append(f.Board.Keepouts, ar.Keepout{Poly: outer, Layers: m,
			Tracks: no("tracks"), Vias: no("vias"), Pour: no("copperpour")})
		return
	}
	z := ar.Zone{Net: f.net(name), Poly: outer, Holes: holes, Layers: m, Priority: int(n.get("priority").num(0)),
		MinWidth: n.get("min_thickness").num(0)}
	if c := n.get("connect_pads"); c != nil {
		z.Clear = c.get("clearance").num(0)
		switch c.str(0) {
		case "no":
			z.Pads = ar.JoinNone
		case "thru_hole_only":
			z.Pads = ar.JoinHoles
		}
	}
	f.Board.Zones = append(f.Board.Zones, z)
}

func (f *File) wire(n *node, net int) {
	b := f.Board
	id := -1
	if net >= 0 {
		id = len(b.Items)
	}
	if n.head() == "via" {
		at := ar.Pt{X: n.get("at").num(0), Y: n.get("at").num(1)}
		span := uint32(1<<len(b.Layers) - 1)
		if m := f.mask(layersOf(n)); m != 0 { // blind and buried ones stop short
			lo, hi := bits.TrailingZeros32(m), bits.Len32(m)-1
			span = (1<<(hi+1) - 1) &^ (1<<lo - 1)
		}
		if net >= 0 {
			b.Items = append(b.Items, ar.Item{Net: net, At: at, Name: "via", Layers: span})
		}
		add := func(m uint32, d float64) {
			if m != 0 {
				b.Copper = append(b.Copper, ar.Copper{Shape: ar.Shape{Pts: []ar.Pt{at}, R: d / 2}, Layers: m, Net: net, Item: id})
			}
		}
		rest := span
		if ps := n.get("padstack"); ps != nil {
			for _, l := range ps.all("layer") {
				name := l.str(0)
				if name == "Inner" {
					name = "In*.Cu"
				}
				if m := f.mask([]string{name}) & rest &^ 1; m != 0 && l.get("size") != nil {
					rest &^= m
					add(m, l.get("size").num(0))
				}
			}
		}
		add(rest, n.get("size").num(0))
		b.Holes = append(b.Holes, ar.Hole{Shape: ar.Shape{Pts: []ar.Pt{at}, R: n.get("drill").num(0) / 2}, Net: net})
		return
	}
	m := f.mask(layersOf(n))
	id0 := xform{scale: 1}
	p := []ar.Pt{id0.pt(n.get("start")), id0.pt(n.get("end"))}
	if n.head() == "arc" {
		p = arcPts(p[0], id0.pt(n.get("mid")), p[1])
	}
	if net >= 0 {
		b.Items = append(b.Items, ar.Item{Net: net, At: p[0], Ends: []ar.Pt{p[len(p)-1]}, Name: "track", Layers: m})
	}
	for i := 1; i < len(p); i++ {
		b.Copper = append(b.Copper, ar.Copper{Shape: ar.Shape{Pts: []ar.Pt{p[i-1], p[i]}, R: n.get("width").num(0) / 2},
			Layers: m, Net: net, Item: id})
	}
}
