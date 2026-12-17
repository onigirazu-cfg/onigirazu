package expression

import (
	"fmt"
	"math"
	"strings"

	"github.com/expr-lang/expr/ast"
)

// jinjaMul is Jinja's *: a string or list times a number repeats it,
// numbers multiply (ints stay ints)
func jinjaMul(a, b interface{}) (interface{}, error) {
	if n, ok := asInt(b); ok {
		switch x := a.(type) {
		case string:
			return strings.Repeat(x, max(n, 0)), nil
		case []interface{}:
			out := []interface{}{}
			for i := 0; i < n; i++ {
				out = append(out, x...)
			}
			return out, nil
		}
	}
	if _, ok := b.(string); ok {
		if _, isNum := asInt(a); isNum {
			return jinjaMul(b, a)
		}
	}
	if ai, ok := asInt(a); ok {
		if bi, ok := asInt(b); ok {
			return ai * bi, nil
		}
	}
	if af, ok := number(a); ok {
		if bf, ok := number(b); ok {
			return af * bf, nil
		}
	}
	return nil, fmt.Errorf("cannot multiply %T and %T", a, b)
}

// jinjaFloorDiv is Jinja's //: rounds toward minus infinity, ints stay ints
func jinjaFloorDiv(a, b interface{}) (interface{}, error) {
	if ai, ok := asInt(a); ok {
		if bi, ok := asInt(b); ok {
			if bi == 0 {
				return nil, fmt.Errorf("integer division by zero")
			}
			q := ai / bi
			if (ai%bi != 0) && ((ai < 0) != (bi < 0)) {
				q--
			}
			return q, nil
		}
	}
	af, ok1 := number(a)
	bf, ok2 := number(b)
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("cannot divide %T by %T", a, b)
	}
	if bf == 0 {
		return nil, fmt.Errorf("float floor division by zero")
	}
	return math.Floor(af / bf), nil
}

// Give // the parser's multiplication precedence without starting a comment.
func markFloorDiv(s string) string {
	var b strings.Builder
	for {
		i := indexOutsideQuotes(s, "//")
		if i < 0 {
			if b.Len() == 0 {
				return s
			}
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		b.WriteString(" * jinja_fd * ")
		s = s[i+2:]
	}
}

type floorDivPatch struct{ pending int }

func (p *floorDivPatch) Visit(node *ast.Node) {
	switch n := (*node).(type) {
	case *ast.IdentifierNode:
		if n.Value == "jinja_fd" {
			p.pending++
		}
	case *ast.BinaryNode:
		left, ok := n.Left.(*ast.BinaryNode)
		if n.Operator != "*" || !ok || left.Operator != "*" {
			return
		}
		if id, ok := left.Right.(*ast.IdentifierNode); ok && id.Value == "jinja_fd" {
			p.pending--
			ast.Patch(node, callNode("jinja_floordiv", left.Left, n.Right))
		}
	}
}

func indexOutsideQuotes(s, sub string) int {
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case strings.HasPrefix(s[i:], sub):
			return i
		}
	}
	return -1
}

// keepUnknownEscapes doubles a backslash inside a string literal unless it
// starts \\ \' \" \n \t or \r: Jinja keeps '\d' and '\2' as written (regex
// patterns and group references), expr would reject them. Raw newlines in a
// literal become \n.
func keepUnknownEscapes(s string) string {
	var b strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == 0:
			if c == '\'' || c == '"' {
				quote = c
			}
		case c == '\\' && i+1 < len(s):
			if strings.IndexByte("\\'\"ntr", s[i+1]) >= 0 {
				b.WriteByte(c)
				b.WriteByte(s[i+1])
				i++
				continue
			}
			b.WriteString(`\\`)
			continue
		case c == quote:
			quote = 0
		case c == '\n':
			// a raw newline inside a literal (from YAML "\n"): Jinja takes it
			b.WriteString(`\n`)
			continue
		case c == '\r':
			b.WriteString(`\r`)
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}
