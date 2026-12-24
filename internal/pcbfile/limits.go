package pcbfile

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Limit is the most track the nets it names may have.
type Limit struct {
	Pattern string
	Class   bool // the pattern names a net class, not a net
	Max     float64
}

// ParseLimit reads PATTERN=MM.
func ParseLimit(s string) (Limit, error) {
	i := strings.LastIndex(s, "=")
	if i > 0 {
		if v, ok := millimetres(s[i+1:]); ok && v > 0 {
			return Limit{Pattern: s[:i], Max: v}, nil
		}
	}
	return Limit{}, fmt.Errorf("a length limit is written PATTERN=MM, such as 'RAM_D*=20'; got %q", s)
}

var quantity = regexp.MustCompile(`^([0-9]*\.?[0-9]+)(mm|um|mil|in|)$`)

func millimetres(s string) (float64, bool) {
	m := quantity.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(m[1], 64)
	return v * map[string]float64{"": 1, "mm": 1, "um": 1e-3, "mil": 0.0254, "in": 25.4}[m[2]], err == nil
}

var condition = regexp.MustCompile(`^\(*\s*(?:A\.(NetName|NetClass)\s*==\s*'([^']*)'|A\.(hasNetclass)\(\s*'([^']*)'\s*\))\s*\)*$`)

// loadLimits takes the maximum lengths from the custom rules beside the board.
func (f *File) loadLimits(name string) {
	raw, err := os.ReadFile(name)
	if err != nil {
		return
	}
	warn := func(format string, a ...any) { f.Warnings = append(f.Warnings, fmt.Sprintf(format, a...)) }
	var text strings.Builder // the rules without comments, as one list
	for _, l := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			text.WriteString(l + "\n")
		}
	}
	root, err := parse([]byte("(rules " + text.String() + ")"))
	if err != nil {
		warn(".kicad_dru: %v; no custom rules read", err)
		return
	}
	other := 0
	for _, r := range root.all("rule") {
		var length *node
		for _, c := range r.all("constraint") {
			if c.str(0) == "length" {
				length = c
			} else {
				other++
			}
		}
		if length == nil {
			continue
		}
		skip := func(why string) { warn("custom rule %q ignored: %s", r.str(0), why) }
		l := Limit{Pattern: "*"}
		ok := false
		if l.Max, ok = millimetres(length.get("max").str(0)); !ok || l.Max <= 0 {
			skip("no maximum length the router can read")
			continue
		}
		if r.get("layer") != nil {
			skip("the router cannot limit length by layer")
			continue
		}
		if r.get("severity").str(0) == "ignore" {
			continue
		}
		if c := r.get("condition"); c != nil {
			m := condition.FindStringSubmatch(strings.TrimSpace(c.str(0)))
			if m == nil {
				skip("condition not understood: " + c.str(0))
				continue
			}
			l.Class = m[1] != "NetName"
			l.Pattern = m[2] + m[4]
		}
		if length.get("min") != nil {
			warn("custom rule %q: only the maximum length is kept to, not the minimum", r.str(0))
		}
		f.Limits = append(f.Limits, l)
	}
	if other > 0 {
		warn("%d custom rules about something other than length (.kicad_dru) are not read by the router; DRC still judges them", other)
	}
}

// MaxLengths gives each net its limit in mm, 0 for none. The last limit that
// fits a net counts, as with KiCad's custom rules, and extra ones come after
// those of the board. nil means there are none at all.
func (f *File) MaxLengths(extra []Limit) []float64 {
	var out []float64
	for _, l := range append(append([]Limit(nil), f.Limits...), extra...) {
		hit := false
		for i, n := range f.Board.Nets {
			names := []string{n.Name}
			pat := l.Pattern
			if l.Class {
				names = strings.Split(f.Board.Classes[n.Class].Name, ",")
			}
			for _, s := range names {
				// KiCad does not tell upper case from lower in its rules.
				if Match(strings.ToLower(pat), strings.ToLower(s)) {
					if out == nil {
						out = make([]float64, len(f.Board.Nets))
					}
					out[i], hit = l.Max, true
				}
			}
		}
		if !hit {
			f.Warnings = append(f.Warnings, fmt.Sprintf("no net fits the length limit %s=%g", l.Pattern, l.Max))
		}
	}
	return out
}
