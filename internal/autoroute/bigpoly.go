package autoroute

import (
	"math"
	"sort"
)

// A ground area or a keep-out can run round half the board with thousands of
// corners. Asking every cell about every one of them takes minutes on a large
// board, so the cells are taken in small squares: most squares have no edge near
// them and are wholly in or wholly out, and the rest only look at the few edges
// that pass by.

const squareCells = 16

// region is one or more closed outlines laid on the lattice. A point is in it
// when it is inside the first and in none of the rest.
type region struct {
	g      *grid
	polys  [][]Pt
	c0, r0 int // window on the lattice
	w, h   int
	in     []bool
}

// newRegion covers every cell that may lie within reach of the first outline.
func (g *grid) newRegion(polys [][]Pt, reach float64) *region {
	b := (&Shape{Pts: polys[0]}).bounds()
	z := &region{g: g, polys: polys}
	z.c0 = max(0, int(math.Floor((b.x0-reach-g.x0)/g.pitch)))
	z.r0 = max(0, int(math.Floor((b.y0-reach-g.y0)/g.pitch)))
	z.w = min(g.cols-1, int(math.Ceil((b.x1+reach-g.x0)/g.pitch))) - z.c0 + 1
	z.h = min(g.rows-1, int(math.Ceil((b.y1+reach-g.y0)/g.pitch))) - z.r0 + 1
	if z.w <= 0 || z.h <= 0 {
		z.w, z.h = 0, 0
		return z
	}
	z.in = make([]bool, z.w*z.h)
	rows := make([][]float64, z.h)
	for k, poly := range polys {
		for r := range rows {
			rows[r] = rows[r][:0]
		}
		for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
			a, b := poly[i], poly[j]
			lo := max(0, int(math.Floor((math.Min(a.Y, b.Y)-g.y0)/g.pitch))-1-z.r0)
			hi := min(z.h-1, int(math.Ceil((math.Max(a.Y, b.Y)-g.y0)/g.pitch))+1-z.r0)
			for r := lo; r <= hi; r++ {
				y := g.y0 + float64(z.r0+r)*g.pitch
				if (a.Y > y) != (b.Y > y) {
					rows[r] = append(rows[r], (b.X-a.X)*(y-a.Y)/(b.Y-a.Y)+a.X)
				}
			}
		}
		for r, xs := range rows {
			sort.Float64s(xs)
			n := 0
			for c := 0; c < z.w; c++ {
				x := g.x0 + float64(z.c0+c)*g.pitch
				for n < len(xs) && xs[n] <= x {
					n++
				}
				inside := (len(xs)-n)%2 == 1
				if i := r*z.w + c; k == 0 {
					z.in[i] = inside
				} else if inside {
					z.in[i] = false
				}
			}
		}
	}
	return z
}

// each calls fn for every cell in the window with whether it is inside and the
// edges that pass within reach of it. Edges farther away may be left out.
func (z *region) each(reach float64, fn func(c int, p Pt, in bool, edges [][2]Pt)) {
	if z.w == 0 {
		return
	}
	g := z.g
	nx, ny := (z.w-1)/squareCells+1, (z.h-1)/squareCells+1
	near := make([][][2]Pt, nx*ny)
	side := squareCells * g.pitch
	wx, wy := g.x0+float64(z.c0)*g.pitch, g.y0+float64(z.r0)*g.pitch
	for _, poly := range z.polys {
		for i, j := 0, len(poly)-1; i < len(poly); j, i = i, i+1 {
			a, b := poly[i], poly[j]
			x0 := max(0, int(math.Floor((math.Min(a.X, b.X)-reach-wx)/side)))
			x1 := min(nx-1, int(math.Floor((math.Max(a.X, b.X)+reach-wx)/side)))
			y0 := max(0, int(math.Floor((math.Min(a.Y, b.Y)-reach-wy)/side)))
			y1 := min(ny-1, int(math.Floor((math.Max(a.Y, b.Y)+reach-wy)/side)))
			for y := y0; y <= y1; y++ {
				for x := x0; x <= x1; x++ {
					mid := Pt{wx + (float64(x)+0.5)*side, wy + (float64(y)+0.5)*side}
					if segDist(mid, a, b) <= reach+side*0.7072 {
						near[y*nx+x] = append(near[y*nx+x], [2]Pt{a, b})
					}
				}
			}
		}
	}
	for r := 0; r < z.h; r++ {
		y := g.y0 + float64(z.r0+r)*g.pitch
		for c := 0; c < z.w; c++ {
			fn((z.r0+r)*g.cols+z.c0+c, Pt{g.x0 + float64(z.c0+c)*g.pitch, y}, z.in[r*z.w+c], near[r/squareCells*nx+c/squareCells])
		}
	}
}

func edgeDist(p Pt, edges [][2]Pt) float64 {
	d := math.Inf(1)
	for i := range edges {
		d = math.Min(d, segDist(p, edges[i][0], edges[i][1]))
	}
	return d
}

func (z *region) inside(cell int) bool {
	c, r := cell%z.g.cols-z.c0, cell/z.g.cols-z.r0
	return c >= 0 && r >= 0 && c < z.w && r < z.h && z.in[r*z.w+c]
}

// putArea is put for a keep-out, which has corners but no roundness.
func (g *grid) putArea(p *probe, poly []Pt, mask uint32, net int, need float64) {
	via := p.kind == viaProbe
	var ls []int
	for l := 0; l < g.layers; l++ {
		if via {
			ls = []int{0}
			break
		}
		if mask>>l&1 == 1 && g.signal[l] {
			ls = append(ls, l)
		}
	}
	if len(ls) == 0 {
		return
	}
	ring := math.Sqrt(need*need+2*g.pitch*g.pitch) + eps
	z := g.newRegion([][]Pt{poly}, ring)
	z.each(ring+2*g.pitch, func(c int, q Pt, in bool, edges [][2]Pt) {
		if !in && len(edges) == 0 {
			return
		}
		d := 0.0
		if !in {
			d = edgeDist(q, edges)
		}
		if in || d < need-eps {
			for _, l := range ls {
				claim(p.fixed, l*g.cells+c, net)
			}
			return
		}
		if via || d > ring {
			return
		}
		for k := 0; k < 4; k++ {
			e := Pt{q.X + float64(dirX[k])*g.pitch, q.Y + float64(dirY[k])*g.pitch}
			if z.inside(c+dirX[k]+dirY[k]*g.cols) || edgeDist(e, edges) < need-eps {
				continue
			}
			for i := range edges {
				if segSegDist(q, e, edges[i][0], edges[i][1]) < need-1e-4 {
					for _, l := range ls {
						p.cut[l*g.cells+c] |= 1 << k
					}
					break
				}
			}
		}
	})
}
