package expression

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func FuzzStringLiteral(f *testing.F) {
	for _, seed := range []string{`\\`, `\n`, "\n", `\\.`, `\2\1`, `\\2\\1`, `it\'s`, `q\"q`, `\x41`, `\t`, `\101`, `\u00e9`, `\U0001F600`, `\N{BULLET}`, `\\u00e9`, `a\\b`, `k\\`, `p\\q`, `x\ny`, `\777`, `\8`, `\d`, "a\\\nb", `\x4`} {
		f.Add(seed, false)
		f.Add(seed, true)
	}
	f.Add("", false)
	f.Add("v if k else 'x'", true)
	f.Add("a\\b'c\"d", false)
	f.Add("\n\r\tβ", true)
	f.Add("{{ k }} | length // 2 ~ !=", false)
	f.Add("a\\", true)
	f.Add("|0\\", true)
	f.Fuzz(func(t *testing.T, s string, double bool) {
		programs.Clear()
		// UTF-8 up to 1024 bytes with only LF, CR and tab as controls.
		if len(s) > 1024 || !utf8.ValidString(s) {
			t.Skip()
		}
		for _, r := range s {
			if unicode.IsControl(r) && !strings.ContainsRune("\n\r\t", r) {
				t.Skip()
			}
		}
		q := "'"
		if double {
			q = "\""
		}
		raw := q + s + q
		if literalEnd(raw) == len(raw) {
			canonical := KeepBackslashes(raw)
			decoded, err := decodeLiterals(canonical)
			require.NoError(t, err)
			require.Equal(t, canonical, decoded)
			got, err := Eval(canonical, nil)
			require.NoError(t, err)
			require.Equal(t, s, got)
		}
		lit := q + strings.NewReplacer("\\", "\\\\", q, "\\"+q, "\n", "\\n", "\t", "\\t", "\r", "\\r").Replace(s) + q
		vars := map[string]any{"v": s, "k": "key"}
		for _, c := range []struct {
			expr string
			want any
		}{
			{"{'k': " + lit + " ~ v}.k", s + s}, {"dict(k=" + lit + " ~ v).k", s + s},
			{"{'k': " + lit + " if true else 'x'}.k", s}, {"{'k': v == " + lit + " ~ ''}.k", true},
			{"v ~ 'x' == " + lit + " ~ 'x'", true}, {"v != " + lit + " ~ ''", false}, {"{v: 1} == {" + lit + ": 1}", true},
			{lit, s}, {lit + " == v", true}, {lit + " ~ v", s + s}, {"[" + lit + ", v] | length", 2},
			{"{'a': " + lit + "}.a", s}, {lit + " if true else 'x'", s}, {"(" + lit + " | string)", s}, {"'x' if " + lit + " != v else " + lit, s},
		} {
			got, err := Eval(c.expr, vars)
			if err != nil || got != c.want {
				t.Errorf("%s: want %#v, got %#v (error %v)", c.expr, c.want, got, err)
			}
		}
	})
}

var (
	surrogatePair = regexp.MustCompile(`(?i)\\ud[89ab]..\\ud[c-f]..`)
	surrogate     = regexp.MustCompile(`(?i)\\ud[89a-f]..`)
)

func FuzzJSONRoundTrip(f *testing.F) {
	for _, s := range []string{"null", "true", "-42", "1.0", `{"a":[1,2.25,null,false,{}],"b":"<&>"}`, `"\\ud800\ud83d\ude00"`, `[9223372036854775807,1e-10]`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		programs.Clear()
		// Valid UTF-8 JSON up to 4096 bytes, paired surrogates and representable numbers.
		if len(data) > 4096 || !utf8.Valid(data) || !json.Valid(data) {
			t.Skip()
		}
		escapes := bytes.ReplaceAll(data, []byte(`\\`), nil)
		if surrogate.Match(surrogatePair.ReplaceAll(escapes, nil)) {
			t.Skip()
		}
		var check any
		if json.Unmarshal(data, &check) != nil {
			t.Skip()
		}
		v, err := fromJSON(string(data))
		if err != nil {
			t.Skip()
		}
		vars := map[string]any{"v": v}
		raw, err := Eval("v | to_json", vars)
		require.NoError(t, err)
		require.True(t, json.Valid([]byte(raw.(string))), "invalid JSON %q", raw)
		for _, expr := range []string{"v | to_json | from_json", "v | to_nice_json | from_json"} {
			got, err := Eval(expr, vars)
			require.NoError(t, err, expr)
			require.Equal(t, v, got, expr)
		}
	})
}

var longDigits = regexp.MustCompile(`[0-9]{5}`)

var (
	nonDecimal = regexp.MustCompile(`(?i)0[xob]|[0-9]\.?[e_]`)
	digits     = regexp.MustCompile(`[0-9]+`)
)

func largeProduct(text string) bool {
	stars := strings.Count(text, "*")
	if stars == 0 {
		return false
	}
	if nonDecimal.MatchString(text) || strings.Contains(text, "**") && (stars > 2 || strings.ContainsAny(text, "|(")) {
		return true
	}
	product := 1
	for range stars {
		product *= 3
		if product > 1e6 {
			return true
		}
	}
	for _, lit := range digits.FindAllString(text, -1) {
		n, _ := strconv.Atoi(lit)
		product *= max(2, n)
		if product > 1e6 {
			return true
		}
	}
	return false
}

func FuzzEvalNoPanic(f *testing.F) {
	for _, s := range []string{"", "{{ a + 1 }}", "m.key | default('x')", "xs[0] if ok else n", "[('", "s | upper", "3.5 // f", "missing is defined", "a ** 2", "-2 ** -1", "2 **", "s<s*70*7*700*7*700<0<0"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		programs.Clear()
		// Up to 512 bytes, excluding external operations and oversized arithmetic.
		if len(text) > 512 || longDigits.MatchString(text) || largeProduct(text) {
			t.Skip()
		}
		lower := strings.ToLower(text)
		for _, word := range []string{"lookup", "query", "q(", "bitwarden", "vault", "secret", "pipe", "url", "file", "env", "pass" + "word", "sops", "pause", ".."} {
			if strings.Contains(lower, word) {
				t.Skip()
			}
		}
		timer := time.AfterFunc(10*time.Second, func() { panic("Eval exceeded 10 seconds") })
		defer timer.Stop()
		_, _ = Eval(text, map[string]any{"a": 3, "s": "abc", "ok": true, "n": nil, "f": 1.5, "xs": []any{1, "two"}, "m": map[string]any{"key": 42}})
	})
}

type fuzzExpr struct {
	op                string
	value             any
	left, right, cond *fuzzExpr
}

var precedence = map[string]int{
	"if": 1, "or": 2, "and": 3, "not": 4,
	"==": 5, "!=": 5, "<": 5, "<=": 5, ">": 5, ">=": 5,
	"+": 6, "-": 6, "*": 7, "//": 7, "%": 7, "**": 8, "neg": 9,
}

func (e *fuzzExpr) render(minPrec int) string {
	p := precedence[e.op]
	var s string
	switch e.op {
	case "if":
		s = e.left.render(p+1) + " if " + e.cond.render(p+1) + " else " + e.right.render(p)
	case "not":
		s = "not " + e.left.render(p)
	case "neg":
		s = "-" + e.left.render(p)
	default:
		if p == 0 {
			return e.op
		}
		// Comparisons chain in Python. Group either operand at the same precedence.
		left, right := p, p+1
		if p == 5 {
			left++
		}
		if e.op == "and" || e.op == "or" {
			right = p
		}
		s = e.left.render(left) + " " + e.op + " " + e.right.render(right)
	}
	if p < minPrec {
		return "(" + s + ")"
	}
	return s
}

func (e *fuzzExpr) eval(t *testing.T) any {
	if e.left == nil {
		return e.value
	}
	if e.op == "if" {
		if e.cond.eval(t).(bool) {
			return e.left.eval(t)
		}
		return e.right.eval(t)
	}
	a := e.left.eval(t)
	switch e.op {
	case "and":
		return a.(bool) && e.right.eval(t).(bool)
	case "or":
		return a.(bool) || e.right.eval(t).(bool)
	case "not":
		return !a.(bool)
	case "neg":
		return -a.(int)
	}
	b := e.right.eval(t)
	x, y := a.(int), b.(int)
	var n int
	switch e.op {
	case "==":
		return x == y
	case "!=":
		return x != y
	case "<":
		return x < y
	case "<=":
		return x <= y
	case ">":
		return x > y
	case ">=":
		return x >= y
	case "+":
		n = x + y
	case "-":
		n = x - y
	case "*":
		n = x * y
	case "**":
		if y < 0 {
			t.Skip()
		}
		if x >= -1 && x <= 1 && y > 0 {
			y = 2 - y%2
		}
		n = 1
		for range y {
			n *= x
			if n < -1e9 || n > 1e9 {
				t.Skip()
			}
		}
	case "//", "%":
		if y == 0 {
			t.Skip()
		}
		q, r := x/y, x%y
		if r != 0 && (r < 0) != (y < 0) {
			q--
			r += y
		}
		n = q
		if e.op == "%" {
			n = r
		}
	default:
		panic(e.op)
	}
	if n < -1e9 || n > 1e9 {
		t.Skip()
	}
	return n
}

func FuzzOperators(f *testing.F) {
	for _, seed := range [][]byte{
		{0, 8, 8, 0, 2, 0, 3, 0, 2, 4},
		{0, 1, 0, 3, 4, 0, 2, 0, 5},
		{0, 4, 6, 0, 7, 0, 2},
		{0, 5, 0, 7, 6, 0, 3},
		{1, 9, 7, 2, 0, 11, 0, 4, 0, 1},
		{0, 7, 0, 10, 3, 0, 11, 0, 0, 0, 9},
		{1, 8, 1, 0, 1, 0, 1, 10, 0, 0},
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, program []byte) {
		programs.Clear()
		// Skip negative exponents, division by zero and evaluated values outside ±1e9.
		vars := map[string]any{"x": 7, "y": -3}
		next := func(n int) int {
			if len(program) == 0 {
				return 0
			}
			b := program[0]
			program = program[1:]
			return int(b) % n
		}
		intOps := []string{"", "+", "-", "*", "//", "%", "neg", "if", "**"}
		boolOps := []string{"", "==", "!=", "<", "<=", ">", ">=", "and", "or", "not", "if"}
		remaining := 24
		var build func(bool, int, int) *fuzzExpr
		build = func(boolean bool, depth, reserved int) *fuzzExpr {
			remaining--
			ops := intOps
			if boolean {
				ops = boolOps
			}
			op := ops[next(len(ops))]
			children := 2
			switch op {
			case "neg", "not":
				children = 1
			case "if":
				children = 3
			}
			if op == "" || depth == 6 || remaining-reserved < children {
				if boolean {
					v := next(2) == 1
					return &fuzzExpr{op: strconv.FormatBool(v), value: v}
				}
				n := next(12)
				if n < 10 {
					return &fuzzExpr{op: strconv.Itoa(n), value: n}
				}
				name := []string{"x", "y"}[n-10]
				return &fuzzExpr{op: name, value: vars[name]}
			}
			childBool := boolean && precedence[op] != 5
			e := &fuzzExpr{op: op}
			e.left = build(childBool, depth+1, reserved+children-1)
			if children == 3 {
				e.cond = build(true, depth+1, reserved+1)
			}
			if children >= 2 {
				e.right = build(childBool, depth+1, reserved)
			}
			return e
		}
		tree := build(next(2) == 1, 1, 0)
		want := tree.eval(t)
		expr := tree.render(0)
		switch next(6) {
		case 1:
			expr = "{'k': " + expr + "}.k"
		case 2:
			expr = "[{'k': " + expr + "}][0].k"
		case 3:
			expr = "{'a': {'k': " + expr + "}}.a.k"
		case 4:
			expr = "dict(k=" + expr + ").k"
		case 5:
			expr = "'a' ~ " + tree.render(precedence["*"]) + " == 'a" + PyStr(want) + "'"
			want = true
		}
		got, err := Eval(expr, vars)
		require.NoError(t, err, expr)
		if n, ok := want.(int); ok {
			switch v := got.(type) {
			case int64:
				require.Equal(t, int64(n), v, expr)
				return
			case float64:
				require.Equal(t, float64(n), v, expr)
				return
			}
		}
		require.Equal(t, want, got, expr)
	})
}

func FuzzSortedSerialization(f *testing.F) {
	f.Add(1, 2)
	f.Add(0, -1)
	f.Fuzz(func(t *testing.T, a, b int) {
		programs.Clear()
		x, y := strconv.Itoa(a), strconv.Itoa(b)
		for _, filter := range []string{"to_json", "to_nice_json", "to_yaml", "to_nice_yaml"} {
			suffix := " | " + filter + "(sort_keys=true)"
			got, err := Eval("{'k': "+x+", 'j': {'z': "+y+", 'b': 2}}"+suffix, nil)
			require.NoError(t, err)
			want, err := Eval("{'j': {'b': 2, 'z': "+y+"}, 'k': "+x+"}"+suffix, nil)
			require.NoError(t, err)
			require.Equal(t, want, got)
		}
	})
}
