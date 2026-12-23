// Package pcbfile reads a .kicad_pcb into the router's board model and splices
// routed copper back in, touching nothing else in the file.
package pcbfile

import (
	"fmt"
	"strconv"
)

// node is one s-expression. Start/End are byte offsets into the source, so a
// list can be cut out of the file without reformatting its neighbours.
type node struct {
	atom       string
	list       []*node
	isList     bool
	start, end int
}

func parse(src []byte) (*node, error) {
	var stack []*node
	i := 0
	for i < len(src) {
		switch c := src[i]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '(':
			stack = append(stack, &node{isList: true, start: i})
			i++
		case c == ')':
			if len(stack) == 0 {
				return nil, fmt.Errorf("unbalanced ')' at byte %d", i)
			}
			n := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			i++
			n.end = i
			if len(stack) == 0 {
				return n, nil
			}
			p := stack[len(stack)-1]
			p.list = append(p.list, n)
		default:
			s := i
			var a string
			if c == '"' {
				buf := []byte{}
				i++
				for i < len(src) && src[i] != '"' {
					if src[i] == '\\' && i+1 < len(src) {
						i++
						switch src[i] {
						case 'n':
							buf = append(buf, '\n')
						case 't':
							buf = append(buf, '\t')
						default:
							buf = append(buf, src[i])
						}
					} else {
						buf = append(buf, src[i])
					}
					i++
				}
				i++
				a = string(buf)
			} else {
				for i < len(src) && src[i] != ' ' && src[i] != '\t' && src[i] != '\n' &&
					src[i] != '\r' && src[i] != '(' && src[i] != ')' {
					i++
				}
				a = string(src[s:i])
			}
			if len(stack) == 0 {
				return nil, fmt.Errorf("text outside the top-level list at byte %d", s)
			}
			p := stack[len(stack)-1]
			p.list = append(p.list, &node{atom: a, start: s, end: i})
		}
	}
	return nil, fmt.Errorf("file ends inside a list")
}

func (n *node) head() string {
	if n.isList && len(n.list) > 0 && !n.list[0].isList {
		return n.list[0].atom
	}
	return ""
}

func (n *node) get(name string) *node {
	if n == nil {
		return nil
	}
	for _, c := range n.list {
		if c.isList && c.head() == name {
			return c
		}
	}
	return nil
}

func (n *node) all(name string) []*node {
	var out []*node
	for _, c := range n.list {
		if c.isList && c.head() == name {
			out = append(out, c)
		}
	}
	return out
}

// str returns the i-th argument after the head, or "".
func (n *node) str(i int) string {
	if n == nil || i+1 >= len(n.list) || n.list[i+1].isList {
		return ""
	}
	return n.list[i+1].atom
}

func (n *node) num(i int) float64 {
	v, _ := strconv.ParseFloat(n.str(i), 64)
	return v
}

func (n *node) args() []string {
	if n == nil {
		return nil
	}
	var out []string
	for _, c := range n.list[1:] {
		if !c.isList {
			out = append(out, c.atom)
		}
	}
	return out
}
