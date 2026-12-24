package autoroute

// Class is one net class: what a track and a via of these nets look like and
// how far they keep from others.
type Class struct {
	Name     string
	Width    float64
	Clear    float64
	ViaDia   float64
	ViaDrill float64
}

type Net struct {
	Name  string
	Class int
}

// Copper is a fixed piece of copper: a pad, a kept track or via, copper art.
type Copper struct {
	Shape  Shape
	Layers uint32  // bit per copper layer index
	Net    int     // -1 = no net: keeps its distance from everything
	Clear  float64 // own clearance override; 0 = use the net classes
	Item   int     // index into Board.Items, or -1
}

// Item is something a net has to connect: a pad, or a kept track or via. A pad
// may be several pieces of copper.
type Item struct {
	Net    int
	At     Pt
	Name   string
	Pad    bool
	Ends   []Pt // extra attachment points (track ends)
	Layers uint32

	Join    Join // how a pour of its net treats this pad
	Drilled bool // plated hole, for zones that join only those
}

// Join says which pads a pour connects to.
type Join int

const (
	JoinAsZone Join = iota // pads only: whatever the zone says
	JoinAll
	JoinHoles
	JoinNone
)

// Hole is a drilled hole. Its shape keeps other holes, and other nets' copper,
// away.
type Hole struct {
	Shape Shape
	Net   int // -1 for unplated
	NPTH  bool
	Clear float64 // the pad's own clearance, when it asks for more
}

// Keepout forbids tracks and/or vias to every net.
type Keepout struct {
	Poly         []Pt
	Layers       uint32
	Tracks, Vias bool
	Pour         bool // no copper pour
}

// Zone is a copper pour of a net.
type Zone struct {
	Net      int
	Poly     []Pt
	Holes    [][]Pt // cut-outs
	Layers   uint32
	Priority int
	Clear    float64 // the pour's own clearance, when wider than the classes'
	MinWidth float64 // thinnest copper the pour may leave
	Pads     Join
}

type Rules struct {
	MinClear   float64
	MinWidth   float64
	EdgeClear  float64
	HoleClear  float64
	HoleToHole float64
	PadGap     float64 // least gap between a via's hole and a surface pad, any net
}

type Seg struct{ A, B Pt }

type Board struct {
	Layers   []string
	Power    []bool // layer declared as a power plane in the stack-up
	Nets     []Net
	Classes  []Class
	Rules    Rules
	Copper   []Copper
	Items    []Item
	Holes    []Hole
	Keepouts []Keepout
	Zones    []Zone
	Edge     []Seg
	EdgeW    float64
}

// Track and Via are the router's output.
type Track struct {
	A, B  Pt
	Width float64
	Layer int
	Net   int
}

type Via struct {
	At         Pt
	Dia, Drill float64
	Net        int
}
