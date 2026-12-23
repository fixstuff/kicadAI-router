package pcbfile

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	ar "github.com/fixstuff/kicadai-router/internal/autoroute"
)

func mm(v float64) string {
	return strconv.FormatFloat(float64(int64(v*1e6+sign(v)*0.5))/1e6, 'f', -1, 64)
}

func sign(v float64) float64 {
	if v < 0 {
		return -1
	}
	return 1
}

func uuid() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// Write saves the board to out with the ripped wires removed and the new
// copper added. If that changes any copper, stored zone fills go too: they were
// poured round the old tracks and would short the new ones until the next
// refill. Every other byte of the file is preserved.
func (f *File) Write(out string, opt Options, tracks []ar.Track, vias []ar.Via) error {
	var buf bytes.Buffer
	pos := 0
	cut := func(n *node) {
		buf.Write(bytes.TrimRight(f.Src[pos:n.start], " \t\r\n"))
		pos = n.end
	}
	changed := len(tracks)+len(vias) > 0
	for _, n := range f.root.list {
		changed = changed || (n.head() == "segment" || n.head() == "arc" || n.head() == "via") && f.ripped(opt, n)
	}
	unfill := func(z *node) {
		for _, c := range z.list {
			if changed && (c.head() == "filled_polygon" || c.head() == "fill_segments") {
				cut(c)
				f.Unfilled = true
			}
		}
	}
	for _, n := range f.root.list {
		switch n.head() {
		case "segment", "arc", "via":
			if f.ripped(opt, n) {
				cut(n)
			}
		case "zone":
			unfill(n)
		case "footprint", "module":
			for _, z := range n.all("zone") {
				unfill(z)
			}
		}
	}
	end := f.root.end - 1
	buf.Write(bytes.TrimRight(f.Src[pos:end], " \t\r\n"))
	netRef := func(i int) string {
		name := f.Board.Nets[i].Name
		if f.numbered {
			return f.netNum[name]
		}
		return strconv.Quote(name)
	}
	for _, t := range tracks {
		fmt.Fprintf(&buf, "\n\t(segment\n\t\t(start %s %s)\n\t\t(end %s %s)\n\t\t(width %s)\n\t\t(layer %q)\n\t\t(net %s)\n\t\t(uuid %q)\n\t)",
			mm(t.A.X), mm(t.A.Y), mm(t.B.X), mm(t.B.Y), mm(t.Width), f.Board.Layers[t.Layer], netRef(t.Net), uuid())
	}
	for _, v := range vias {
		fmt.Fprintf(&buf, "\n\t(via\n\t\t(at %s %s)\n\t\t(size %s)\n\t\t(drill %s)\n\t\t(layers \"F.Cu\" \"B.Cu\")\n\t\t(net %s)\n\t\t(uuid %q)\n\t)",
			mm(v.At.X), mm(v.At.Y), mm(v.Dia), mm(v.Drill), netRef(v.Net), uuid())
	}
	buf.WriteString("\n)\n")
	if st, err := os.Stat(out); err == nil && !st.Mode().IsRegular() {
		return os.WriteFile(out, buf.Bytes(), 0o644) // /dev/stdout and the like
	}
	// Through a temporary file, so that a failure cannot leave half a board where
	// a whole one was.
	tmp, err := os.CreateTemp(filepath.Dir(out), ".autoroute-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	mode := os.FileMode(0o644)
	if st, err := os.Stat(out); err == nil {
		mode = st.Mode().Perm()
	}
	_, err = tmp.Write(buf.Bytes())
	for _, e := range []error{tmp.Chmod(mode), tmp.Close()} {
		if err == nil {
			err = e
		}
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), out)
}
