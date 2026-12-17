package expression

import (
	"fmt"
	"math"
	"strings"

	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/file"
	"github.com/expr-lang/expr/parser/lexer"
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
			if product, ok := intProduct(ai, bi); ok {
				return product, nil
			}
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

func intProduct(a, b int) (int, bool) {
	p := a * b
	// MinInt / -1 overflows too, so division cannot detect that case.
	if a == -1 {
		return p, b != math.MinInt
	}
	return p, a == 0 || p/a == b
}

func jinjaPow(a, b any) (any, error) {
	a, b = comparisonScalar(a), comparisonScalar(b)
	// YAML reads whole numbers above MaxInt64 as uint64
	for _, v := range []*any{&a, &b} {
		if u, ok := (*v).(uint64); ok {
			*v = float64(u)
		}
	}
	if x, ok := asInt(a); ok {
		if y, ok := asInt(b); ok && y >= 0 {
			if y == 0 || x == 1 {
				return 1, nil
			}
			if x == 0 {
				return 0, nil
			}
			if x == -1 {
				return 1 - 2*(y%2), nil
			}
			n := 1
			for ; y > 0; y-- {
				n, ok = intProduct(n, x)
				if !ok {
					break
				}
			}
			if ok {
				return n, nil
			}
		}
	}
	x, ok1 := number(a)
	y, ok2 := number(b)
	if !ok1 || !ok2 {
		return nil, fmt.Errorf("cannot raise %T to the power of %T", a, b)
	}
	if x == 0 && y < 0 {
		return nil, fmt.Errorf("cannot raise zero to a negative power")
	}
	if x < 0 && y != math.Trunc(y) {
		return nil, fmt.Errorf("negative base with fractional exponent")
	}
	n := math.Pow(x, y)
	if math.IsInf(n, 0) && !math.IsInf(x, 0) && !math.IsInf(y, 0) {
		return nil, fmt.Errorf("result too large")
	}
	return n, nil
}

func primaryToken(t lexer.Token) bool {
	return t.Is(lexer.Identifier) || t.Is(lexer.Number) || t.Is(lexer.String) || t.Is(lexer.Bytes) ||
		t.Is(lexer.Operator, "contains", "matches", "startsWith", "endsWith", "let")
}

// Record insertions at token boundaries so long left-associative chains
// and nested groups are written only once.
func powersToCalls(code string) (string, error) {
	if !strings.Contains(code, "**") {
		return code, nil
	}
	tokens, err := lexer.Lex(file.NewSource(code))
	if err != nil {
		return code, nil
	}
	opens, closes := make([]int, len(tokens)), make([]int, len(tokens))
	i := 0
	current := func() lexer.Token { return tokens[i] }
	atEnd := func() bool { return current().Is(lexer.EOF) || current().Is(lexer.Bracket, ")", "]", "}") }
	var sequence func()
	group := func() {
		i++
		sequence()
		if current().Is(lexer.Bracket, ")", "]", "}") {
			i++
		}
	}
	operand := func() bool {
		for current().Is(lexer.Operator, "-", "+", "!") {
			i++
		}
		t := current()
		switch {
		case primaryToken(t):
			i++
		case t.Is(lexer.Bracket, "(", "[", "{"):
			group()
		default:
			return false
		}
		for {
			switch {
			case current().Is(lexer.Operator, ".", "?."):
				optional := current().Value == "?."
				i++
				if optional && current().Is(lexer.Bracket, "[") {
					group()
				} else if !current().Is(lexer.EOF) && !current().Is(lexer.Operator, "**") {
					i++
				} else {
					return false
				}
			case current().Is(lexer.Bracket, "(", "["):
				group()
			default:
				return true
			}
		}
	}
	chain := func() bool {
		start := i
		if !operand() {
			return false
		}
		for current().Is(lexer.Operator, "**") {
			i++
			if !operand() {
				err = fmt.Errorf("invalid power")
				return false
			}
			opens[start]++
			closes[i-1]++
		}
		return true
	}
	sequence = func() {
		afterValue := false
		for err == nil && !atEnd() {
			if !afterValue && chain() {
				afterValue = true
				continue
			}
			if current().Is(lexer.Operator, "**") {
				err = fmt.Errorf("invalid power")
				return
			}
			if !atEnd() {
				i++
			}
			afterValue = false
		}
	}
	sequence()
	if err != nil || !current().Is(lexer.EOF) {
		return "", fmt.Errorf("invalid power")
	}
	src := []rune(code)
	var out strings.Builder
	last := 0
	for j, t := range tokens {
		if t.Is(lexer.EOF) {
			break
		}
		out.WriteString(string(src[last:t.From]))
		out.WriteString(strings.Repeat("jinja_pow(", opens[j]))
		if t.Is(lexer.Operator, "**") {
			out.WriteString(", ")
		} else {
			out.WriteString(string(src[t.From:t.To]))
		}
		out.WriteString(strings.Repeat(")", closes[j]))
		last = t.To
	}
	out.WriteString(string(src[last:]))
	return out.String(), nil
}
