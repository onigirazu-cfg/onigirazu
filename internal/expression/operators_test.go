package expression

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJinjaOperators(t *testing.T) {
	vars := map[string]interface{}{"n": 7, "size": 5000, "d": map[string]interface{}{"k": 9}, "l": []interface{}{1}}
	cases := map[string]string{
		"7 // 2":         "3",
		"-7 // 2":        "-4",
		"7.5 // 2":       "3",
		"n // 2 + 1":     "4",
		"size // 1024":   "4",
		"(n + 1) // 3":   "2",
		"d['k'] // 2":    "4",
		"(n | int) // 2": "3",
		"'a // b'":       "a // b",
		"'x' * 3":        "xxx",
		"3 * 'ab'":       "ababab",
		"l * 2":          "[1 1]",
		"2 * 3":          "6",
		"2.5 * 2":        "5",
		"7 % 3":          "1",
		"[1, 2] + [3]":   "[1 2 3]",
	}
	for in, want := range cases {
		got, err := Eval(in, vars)
		if err != nil || fmt.Sprint(got) != want {
			t.Errorf("%s = %v, %v; want %s", in, got, err, want)
		}
	}
	if got, err := Eval("7 // 0", vars); err == nil {
		t.Errorf("7 // 0 = %v, want an error", got)
	}
}

func TestJinjaStringEscapes(t *testing.T) {
	cases := map[string]string{
		`'Foo Bar' | regex_replace('(\w+) (\w+)', '\\2 \\1')`: "Bar Foo",
		`'a1b22' | regex_findall('\d+') | length`:             "2",
		`'it\'s'`:                      "it's",
		`'a\nb' | length`:              "3",
		`"x\\y" | length`:              "3",
		"'a\nb'.splitlines() | length": "2",
	}
	for in, want := range cases {
		got, err := Eval(in, map[string]interface{}{})
		if err != nil || fmt.Sprint(got) != want {
			t.Errorf("%s = %v, %v; want %s", in, got, err, want)
		}
	}
}

func TestWordcountAndCenter(t *testing.T) {
	cases := map[string]string{
		"'hello world, again' | wordcount": "3",
		"'x' | center(5)":                  "  x  ",
		"'ab' | center(5)":                 "  ab ",
		"'abc' | center(6)":                " abc  ",
		"'abc' | center(2)":                "abc",
	}
	for in, want := range cases {
		got, err := Eval(in, map[string]interface{}{})
		if err != nil || fmt.Sprint(got) != want {
			t.Errorf("%s = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestSplitFilter(t *testing.T) {
	cases := map[string]string{
		"'  a  b ' | split":         "[a b]",
		"'a,b,,c' | split(',')":     "[a b  c]",
		"'a,b,c' | split(',', 1)":   "[a b,c]",
		"'a b  c' | split(none, 1)": "[a b  c]",
	}
	for in, want := range cases {
		got, err := Eval(in, map[string]interface{}{})
		if err != nil || fmt.Sprint(got) != want {
			t.Errorf("%s = %v, %v; want %s", in, got, err, want)
		}
	}
}

func TestFloorDivisionPrecedence(t *testing.T) {
	vars := map[string]any{"n": 7, "l": []any{1, 2, 3}, "jinja_fd": 1}
	for _, env := range []map[string]any{vars, EvaluationVars(WithScope(t.Context(), vars), nil)} {
		for in, want := range map[string]any{
			"8001 * 3 // 4":        6000,
			"3 * 5 // 2":           7,
			"100 / 8 // 5":         2.0,
			"1 // --1":             1,
			"17 // 2 ** 2":         4,
			"17 % 10 // 2":         3,
			"17 // 2 % 3":          2,
			"l | length // 2":      1,
			"10 // l | length":     3,
			"10 // (1 + 2) // 2":   1,
			"10//n*2":              2,
			"-7 // 2":              -4,
			"10 - 7 // 2":          7,
			"'q' ~ 9 // 2 ~ 'w'":   "q4w",
			"[9 // 2, 8 * 3 // 4]": []any{4, 6},
			"'//'":                 "//",
			`"//" ~ 9 // 2`:        "//4",
		} {
			got, err := Eval(in, env)
			require.NoError(t, err, in)
			require.EqualValues(t, want, got, "lazy=%t %s", HasResolver(env), in)
		}
		for _, in := range []string{"5 // 'x'", "5 //", "jinja_fd", "2 * jinja_fd"} {
			if got, err := Eval(in, env); err == nil {
				t.Errorf("%s = %v, want error", in, got)
			}
		}
	}
}

func TestUnclosedPostfix(t *testing.T) {
	for _, in := range []string{"x | string(3", "x is divisibleby(7", `x is equalto '\`, "x | upper("} {
		t.Run(in, func(t *testing.T) {
			if got, err := Eval(in, map[string]any{"x": 7}); err == nil {
				t.Errorf("got %v, want error", got)
			}
		})
	}
}

func TestJinjaPowersAndNestedExpressions(t *testing.T) {
	vars := map[string]any{"v": "val", "x": "yes", "y": true, "k": "key", "n": 2, "s": map[string]any{"a": 1}, "d": "other", "contains": 3, "big": uint64(1 << 63)}
	for _, env := range []map[string]any{vars, EvaluationVars(WithScope(t.Context(), vars), nil)} {
		for in, want := range map[string]any{
			"2 ** 3 ** 2":               64,
			"-1 ** 2":                   1,
			"-(1 ** 2)":                 -1,
			"2 ** -1":                   0.5,
			"- -2 ** 3":                 8,
			"3 * 2 ** 2 + 1":            13,
			"17 // 2 ** 2":              4,
			"2 ** 62":                   int(1 << 62),
			"2 ** 64":                   float64(1 << 64),
			"2 ** 62 * 4":               float64(1 << 64),
			"2 ** 62 + 2 ** 62":         float64(1 << 63),
			"true ** false":             1,
			"big ** 2":                  float64(1 << 126),
			"big ** 0 == 1":             true,
			"(-1) ** 1000000001":        -1,
			"0 ** 0":                    1,
			"contains ** n":             9,
			"[{'k': 2 ** 3}][0].k ** 2": 64,
			"'β' ~ 2 ** 3":              "β8",
			"'**'":                      "**",
			"{'k': 'a' ~ v}":            map[string]any{"k": "aval"},
			"{'k': 1 if v else 2}":      map[string]any{"k": 1},
			"[{'k': 'a' ~ v}]":          []any{map[string]any{"k": "aval"}},
			"{'a': {'k': v ~ 'b'}}.a.k": "valb",
			"{k ~ 'z': v ~ 'b', 'j': 'c' if x else 'd:e'}": map[string]any{"keyz": "valb", "j": "c"},
			"{'k': 'a' ~ v,}":                  map[string]any{"k": "aval"},
			"{}":                               map[string]any{},
			"{k: 1}":                           map[string]any{"key": 1},
			"{k: v, 'k': k}":                   map[string]any{"key": "val", "k": "key"},
			"dict(k='a' ~ v)":                  map[string]any{"k": "aval"},
			"dict(k=1 if x else 2, j='b' ~ n)": map[string]any{"k": 1, "j": "b2"},
			"dict()":                           map[string]any{},
			"s | combine({'b': 'a' ~ v})":      map[string]any{"a": 1, "b": "aval"},
			"[3,1,2] | sort(reverse=true if y else false)": []any{3, 2, 1},
			"{'k': v == 'va' ~ 'l'}.k":                     true,
			"{'k': 'a' ~ 1 * 2}.k":                         "a2",
			"{'k': not 'a' ~ 'b'}.k":                       false,
			"{'k': x is string ~ '!'}.k":                   "True!",
			"{'k': 'a' in 'b' ~ 'a'}.k":                    true,
			"{'k': 'a' ~ -1}.k":                            "a-1",
			"dict(k=v == 'va' ~ 'l').k":                    true,
			`'|0\\' != d and '|0\\' != 'q'`:                true,
			`'|0\\' | length`:                              3,
			`not 'a\\' == 'b' and false`:                   false,
			"dict(k='a' ~ 'b' + 'c').k":                    "abc",
			"dict(k='a' ~ 1e-5 == 'a' ~ 0.00001).k":        true,
			"{'k': x is not string ~ '!'}.k":               "False!",
			"{'k': not 'a' ~ 'b', 'j': n}.k":               false,
			"dict(k='a' ~ 'b' == 'ab' and true).k":         true,
			"dict(k='a' ~ 'b' not in 'xx').k":              true,
			"v == 'va' ~ 'l'":                              true,
			"v != 'va' ~ 'l'":                              false,
			"d == 'va' ~ 'l'":                              false,
			"'va' ~ 'l' == v and n == 2":                   true,
			"{'k': (v == 'va' ~ 'l')}.k":                   true,
			"[v == 'va' ~ 'l', 1][0]":                      true,
			"(v == 'va' ~ 'l') | string":                   "True",
			"'a' ~ n in ['a2']":                            true,
			"not 'a' ~ 'b'":                                false,
			"'a' ~ n * 3 ~ -1":                             "a6-1",
			"'a' ~ 'b' + 'c' ~ n":                          "abc2",
			"v is string ~ '!'":                            "True!",
			"'x' if d == 'va' ~ 'l' else 'y' ~ n":          "y2",
			"n is defined ~ v | upper":                     "TrueVAL",
		} {
			got, err := Eval(in, env)
			if assert.NoError(t, err, "lazy=%t %s", HasResolver(env), in) {
				assert.Equal(t, want, got, "lazy=%t %s", HasResolver(env), in)
			}
		}
		for _, in := range []string{"'x' ** 2", "0 ** -1", "-2 ** 0.5", "2 ** 1024", "1 + 2 ~ 3", "{nosuch: 1}", "{s: 1}", "{[1]: 1}", "** 1", "1 **", "1 ** ** 2", "(2 ** 3", "2 ** ["} {
			_, err := Eval(in, env)
			require.Error(t, err, in)
		}
		got, err := Condition(`'|0\\' != d and '|0\\' != 'q'`, env)
		require.NoError(t, err)
		require.True(t, got)
		// a path that differs used to pass: (d == v) ~ '/x' is a nonempty string
		for in, want := range map[string]bool{"d == v ~ '/x'": false, "d != v ~ '/x'": true, "'val/x' == v ~ '/x'": true, "'val/x' != v ~ '/x'": false} {
			got, err := Condition(in, env)
			require.NoError(t, err, in)
			require.Equal(t, want, got, in)
		}
	}
}
