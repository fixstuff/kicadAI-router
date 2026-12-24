// Package replay turns the recording of a routing run into a file: plain JSON,
// or one HTML page that plays it back.
package replay

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"

	ar "github.com/fixstuff/kicadai-router/internal/autoroute"
)

//go:embed player.html
var player []byte

type area struct {
	Pts    []float64 `json:"p"` // x, y, x, y ...
	R      float64   `json:"r"` // the outline is grown by this
	Layers uint32    `json:"l"` // bit per layer
	Net    int       `json:"n"` // -1 = none
}

type trace struct {
	Net   int       `json:"n"`
	Width float64   `json:"w"`
	Pts   []float64 `json:"p"` // layer, x, y, layer, x, y ...
}

// File is what is written. An event is [0, trace] laid, [1, trace] ripped up,
// [2, trace, x, y] that trace is too close to another net's there, or
// [3, stage] a stage begins. Lengths are mm.
type File struct {
	Title       string      `json:"title"`
	Layers      []string    `json:"layers"`
	Nets        []string    `json:"nets"`
	Edge        [][]float64 `json:"edge"` // x1, y1, x2, y2
	Copper      []area      `json:"copper"`
	Traces      []trace     `json:"traces"`
	Stages      []string    `json:"stages"`
	Events      [][]float64 `json:"events"`
	Connections int         `json:"connections"`
	Missing     int         `json:"missing"`
}

func round(v float64) float64 { return math.Round(v*1e3) / 1e3 }

// Build gathers a run's data. copper is the board's own, without what the
// router adds.
func Build(title string, b *ar.Board, copper []ar.Copper, rec *ar.Recording, res *ar.Result) *File {
	f := &File{Title: title, Layers: b.Layers, Connections: res.Connections, Missing: res.Missing}
	for _, n := range b.Nets {
		f.Nets = append(f.Nets, n.Name)
	}
	for _, s := range b.Edge {
		f.Edge = append(f.Edge, []float64{round(s.A.X), round(s.A.Y), round(s.B.X), round(s.B.Y)})
	}
	for _, c := range copper {
		a := area{R: round(c.Shape.R), Layers: c.Layers, Net: c.Net}
		for _, p := range c.Shape.Pts {
			a.Pts = append(a.Pts, round(p.X), round(p.Y))
		}
		f.Copper = append(f.Copper, a)
	}
	for _, t := range rec.Traces {
		o := trace{Net: t.Net, Width: round(t.Width)}
		for _, p := range t.Pts {
			o.Pts = append(o.Pts, float64(p.Layer), round(p.X), round(p.Y))
		}
		f.Traces = append(f.Traces, o)
	}
	for _, e := range rec.Events {
		switch e.Kind {
		case ar.EvLay, ar.EvRip:
			f.Events = append(f.Events, []float64{float64(e.Kind), float64(e.Trace)})
		case ar.EvFight:
			f.Events = append(f.Events, []float64{2, float64(e.Trace), round(e.At.X), round(e.At.Y)})
		case ar.EvStage:
			f.Events = append(f.Events, []float64{3, float64(len(f.Stages))})
			f.Stages = append(f.Stages, e.Stage)
		}
	}
	return f
}

// Write saves the data as a page that plays it, or as JSON if the name says so.
func (f *File) Write(name string) error {
	data, err := json.Marshal(f) // escapes <, so no net name can end the script
	if err != nil {
		return err
	}
	if !strings.HasSuffix(strings.ToLower(name), ".json") {
		mark := []byte("/*DATA*/null")
		if bytes.Count(player, mark) != 1 {
			return fmt.Errorf("the replay page has no place for its data")
		}
		data = bytes.Replace(player, mark, data, 1)
	}
	return os.WriteFile(name, data, 0o644)
}
