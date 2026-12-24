// Command autoroute routes a .kicad_pcb file. It needs no running KiCad:
//
//	autoroute -rip '*' -o routed.kicad_pcb board.kicad_pcb
//
// Net classes and minimums come from the .kicad_pro beside the board. Existing
// tracks are kept, and connected to, unless -rip names their nets.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime/pprof"
	"sort"
	"strings"
	"time"

	ar "github.com/fixstuff/kicadai-router/internal/autoroute"
	"github.com/fixstuff/kicadai-router/internal/pcbfile"
	"github.com/fixstuff/kicadai-router/internal/replay"
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

func main() {
	var rip, skip, planes, maxLen list
	out := flag.String("o", "", "output board (required unless -n)")
	dry := flag.Bool("n", false, "plan only, write nothing")
	pitch := flag.Float64("pitch", 0, "lattice spacing in mm (default 0.1)")
	viaCost := flag.Float64("via-cost", 0, "cost of a via in mm of track (default 2)")
	fewer := flag.Float64("fewer-vias", 0, "once everything is connected, reroute to lose signal vias, each worth this many mm of track (0 = no such pass)")
	iters := flag.Int("iters", 0, "negotiation rounds (default 60)")
	polish := flag.Int("polish", 2, "clean-up passes")
	wrong := flag.Float64("grain", 0, "extra cost for running against a layer's direction")
	heur := flag.Float64("greed", 0, "search greed: 1 = shortest paths, more = faster (default 1.2)")
	grow := flag.Float64("grow", 0, "how fast sharing gets dearer each round (default 1.4)")
	pcap := flag.Float64("cap", 0, "the dearest sharing gets (default 6)")
	hinc := flag.Float64("hist", 0, "history added per fight (default 0.5)")
	hrad := flag.Float64("hist-radius", 0, "how far that reaches in mm (default 0.2)")
	ptracks := flag.Float64("plane-tracks", 0, "allow tracks on plane layers at this extra cost factor (default: never)")
	pourCost := flag.Float64("pour-cost", 5, "how much detour in mm is worth it to stay out of another net's small pour on a signal layer; 0 = none")
	width := flag.Float64("width", 0, "override the default class's track width")
	clear := flag.Float64("clear", 0, "override the default class's clearance")
	viaSize := flag.String("via", "", "override every class's via, as diameter/drill")
	padGap := flag.Float64("pad-gap", 0, "least gap in mm between a via's hole and any surface pad, so solder cannot run down the hole; pads of 5 mm² and more are exempt")
	limit := flag.Duration("limit", 0, "stop improving after this long, such as 90s; the result is still legal")
	workers := flag.Int("j", 0, "nets routed at once (default: one per CPU)")
	stripOnly := flag.Bool("strip", false, "only remove the -rip nets' copper")
	asJSON := flag.Bool("json", false, "print a JSON summary")
	quiet := flag.Bool("q", false, "no progress output")
	replayTo := flag.String("replay", "", "save a replay of the run to this .html page, or the plain data to a .json file")
	prof := flag.String("cpuprofile", "", "write a CPU profile")
	flag.Var(&rip, "rip", "rip up existing copper of nets matching this pattern (repeatable, * = all)")
	flag.Var(&planes, "plane", "layer to treat as a plane (repeatable; default: decide from the pours)")
	flag.Var(&skip, "skip", "leave nets matching this pattern alone (repeatable)")
	flag.Var(&maxLen, "max-length", "most track a net may have, as PATTERN=MM, such as 'RAM_D*=20' (repeatable; the last that fits a net counts)")
	flag.Parse()
	if flag.NArg() != 1 || (*out == "" && !*dry) {
		flag.Usage()
		os.Exit(2)
	}
	if *prof != "" {
		w, err := os.Create(*prof)
		check(err)
		check(pprof.StartCPUProfile(w))
		defer pprof.StopCPUProfile()
	}
	var limits []pcbfile.Limit
	for _, s := range maxLen {
		l, err := pcbfile.ParseLimit(s)
		check(err)
		limits = append(limits, l)
	}
	opt := pcbfile.Options{Rip: rip, Keep: skip}
	f, err := pcbfile.Load(flag.Arg(0), opt)
	check(err)
	maxLength := f.MaxLengths(limits)
	for _, w := range f.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", w)
	}
	if *stripOnly {
		check(f.Write(*out, opt, nil, nil))
		return
	}
	if *width > 0 {
		f.Board.Classes[0].Width = *width
	}
	if *clear > 0 {
		f.Board.Classes[0].Clear = *clear
	}
	f.Board.Rules.PadGap = *padGap
	if *viaSize != "" {
		var d, h float64
		if _, err := fmt.Sscanf(*viaSize, "%f/%f", &d, &h); err != nil {
			check(fmt.Errorf("-via wants diameter/drill, such as 0.45/0.2"))
		}
		for i := range f.Board.Classes {
			f.Board.Classes[i].ViaDia, f.Board.Classes[i].ViaDrill = d, h
		}
	}
	nets := make([]bool, len(f.Board.Nets))
	for i, n := range f.Board.Nets {
		nets[i] = true
		for _, p := range skip {
			if pcbfile.Match(p, n.Name) {
				nets[i] = false
			}
		}
	}
	logf := func(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) }
	if *quiet {
		logf = nil
	}
	var rec *ar.Recording
	own := len(f.Board.Copper) // the router adds to it
	if *replayTo != "" {
		rec = &ar.Recording{}
	}
	start := time.Now()
	res, err := ar.Route(f.Board, ar.Options{Pitch: *pitch, ViaCost: *viaCost, MaxIter: *iters,
		Polish: *polish, WrongWay: *wrong, PlaneTracks: *ptracks, PourCost: *pourCost, MaxLength: maxLength, Limit: *limit, Heur: *heur, Cap: *pcap, HistInc: *hinc, HistRad: *hrad, Grow: *grow, Workers: *workers, Planes: planes, Nets: nets, Log: logf, Record: rec, FewerVias: *fewer})
	check(err)
	secs := time.Since(start).Seconds()
	if rec != nil {
		title := strings.TrimSuffix(filepath.Base(flag.Arg(0)), ".kicad_pcb")
		check(replay.Build(title, f.Board, f.Board.Copper[:own], rec, res).Write(*replayTo))
	}
	for i, w := range res.Faults {
		if i == 20 {
			fmt.Fprintf(os.Stderr, "... and %d more\n", len(res.Faults)-i)
			break
		}
		fmt.Fprintln(os.Stderr, "RULE BREACH:", w)
	}
	for _, c := range res.Cut {
		fmt.Fprintf(os.Stderr, "warning: the %s pour on %s is cut into %d pieces near %.1f,%.1f by %s\n",
			c.Net, c.Layer, c.Pieces, c.X, c.Y, strings.Join(c.By, ", "))
	}
	for _, n := range res.Over {
		fmt.Fprintf(os.Stderr, "warning: %s is %.2f mm long, over its limit of %g mm\n", n.Net, n.Length, n.Max)
	}
	if !*dry {
		check(f.Write(*out, opt, res.Tracks, res.Vias))
		if f.Unfilled {
			fmt.Fprintln(os.Stderr, "note: zones are left unfilled; refill them in KiCad (press B) before plotting or checking")
		}
	}
	if len(res.Faults) > 0 {
		defer os.Exit(3)
	}
	if *asJSON {
		long := map[string]float64{}
		for i, l := range res.Lengths {
			if l > 0 {
				long[f.Board.Nets[i].Name] = math.Round(l*1e3) / 1e3
			}
		}
		json.NewEncoder(os.Stdout).Encode(map[string]any{"seconds": secs, "connections": res.Connections,
			"missing": res.Missing, "faults": len(res.Faults), "vias": len(res.Vias), "length": res.Length, "iterations": res.Iterations,
			"expanded": res.Expanded, "planes": res.Planes, "cut_pours": append([]ar.CutPour{}, res.Cut...),
			"net_lengths": long, "over_length": append([]ar.NetLength{}, res.Over...)})
		return
	}
	fmt.Printf("%d of %d connections routed, %d vias, %.0f mm, %.1f s\n",
		res.Connections-res.Missing, res.Connections, len(res.Vias), res.Length, secs)
	sort.Slice(res.Nets, func(i, j int) bool { return res.Nets[i].Missing > res.Nets[j].Missing })
	for _, n := range res.Nets {
		if n.Missing > 0 {
			fmt.Printf("  %s: %d missing\n", n.Name, n.Missing)
		}
	}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "autoroute:", err)
		os.Exit(1)
	}
}
