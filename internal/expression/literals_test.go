package expression

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLiteralModes(t *testing.T) {
	vars := map[string]any{"n": 1}
	for _, env := range []map[string]any{vars, EvaluationVars(WithScope(t.Context(), vars), nil)} {
		for code, want := range map[string]string{
			`'\\' | length`: "1", `'\u00e9' | length`: "1", `'\x41\101\U0001F600'`: "AA😀", `'\777'`: "ǿ",
			`'\d\8\N{BULLET}'`: `\d\8\N{BULLET}`, "'a\\\nb'": "ab", `'\a\b\f\v\t\r\n\1\12'`: "\a\b\f\v\t\r\n\x01\n",
			`'ab' | regex_replace('(a)(b)', '\2\1')`: "\x02\x01",
		} {
			got, err := Eval(code, env)
			require.NoError(t, err)
			require.Equal(t, want, PyStr(got), code)
		}
		for _, code := range []string{`'\x4'`, `'\u12'`, `'\U0000000'`, `'\U00110000'`, `{{ 'a\' }}`} {
			_, err := Eval(code, env)
			require.Error(t, err, code)
		}
	}
}

func TestSerializationOrder(t *testing.T) {
	const d = `{'k': 'a', 'j': {'z': 1, 'b': 2}} | `
	const simple = `{'k': 'a', 'j': 1} | `
	vars := map[string]any{"stored": map[string]any{"z": 1, "a": 2}}
	for _, env := range []map[string]any{vars, EvaluationVars(WithScope(t.Context(), vars), nil)} {
		for code, want := range map[string]string{
			simple + "to_json(indent=0)":                                    "{\n\"k\": \"a\",\n\"j\": 1\n}",
			d + "to_yaml(sort_keys=false)":                                  "k: a\nj:\n    z: 1\n    b: 2\n",
			simple + "to_json":                                              `{"k": "a", "j": 1}`,
			simple + "to_json(sort_keys=True)":                              `{"j": 1, "k": "a"}`,
			d + "to_nice_json":                                              "{\n    \"j\": {\n        \"b\": 2,\n        \"z\": 1\n    },\n    \"k\": \"a\"\n}",
			d + "to_nice_json(sort_keys=False)":                             "{\n    \"k\": \"a\",\n    \"j\": {\n        \"z\": 1,\n        \"b\": 2\n    }\n}",
			`{'b': 1, 'a': 2} | to_nice_json(indent=2, sort_keys=false)`:    "{\n  \"b\": 1,\n  \"a\": 2\n}",
			`{'k': 'a', 'j': [1, {'z': 0, 'a': 1}]} | to_json(indent=2)`:    "{\n  \"k\": \"a\",\n  \"j\": [\n    1,\n    {\n      \"z\": 0,\n      \"a\": 1\n    }\n  ]\n}",
			d + "to_nice_yaml":                                              "j:\n    b: 2\n    z: 1\nk: a\n",
			d + "to_nice_yaml(sort_keys=false)":                             "k: a\nj:\n    z: 1\n    b: 2\n",
			d + "to_yaml(sort_keys=false, indent=2)":                        "k: a\nj:\n  z: 1\n  b: 2\n",
			`{'k': 1} | combine({'b': 2, 'a': {'z': 1, 'c': 2}}) | to_json`: `{"k": 1, "b": 2, "a": {"z": 1, "c": 2}}`,
			`[{'k': 'a', 'j': 1}] | to_json`:                                `[{"k": "a", "j": 1}]`,
			simple + "dict2items | items2dict | to_json":                    `{"k": "a", "j": 1}`,
			`dict(k='a', j=1) | to_json`:                                    `{"k": "a", "j": 1}`,
			`{'k': 'a', 'j': 1}.keys() | list`:                              `['k', 'j']`,
			"stored | to_json(sort_keys=false)":                             `{"a": 2, "z": 1}`,
		} {
			got, err := Eval(code, env)
			if err != nil || PyStr(got) != want {
				t.Errorf("lazy=%v %s got %q (%v), want %q", HasResolver(env), code, got, err, want)
			}
		}
		for _, name := range []string{"to_json", "to_nice_json", "to_yaml", "to_nice_yaml"} {
			_, err := Eval(d+name+"(sort_keys='true')", env)
			require.ErrorContains(t, err, name)
		}
	}
}

func TestLiteralConditions(t *testing.T) {
	for _, ctx := range []context.Context{t.Context(), WithScope(t.Context(), map[string]any{"n": 1})} {
		for _, code := range []string{`'\\' | length == 1`, `{{ '\\' | length == 2 }}`, `'\u00e9' | length == 1`, `'\x41' == 'A' and '\101' == 'A'`} {
			ok, err := SourceCondition(ctx, code, nil)
			require.NoError(t, err)
			require.True(t, ok)
			ok, err = Assertion(ctx, code, nil)
			require.NoError(t, err)
			require.True(t, ok)
		}
		env := EvaluationVars(ctx, nil)
		got, err := DebugValue(`'\\' | length`, env)
		require.NoError(t, err)
		require.Equal(t, 1, got)
		loop, err := Eval(`{{ ['a\\b'] }}`, env)
		require.NoError(t, err)
		require.Equal(t, []any{`a\\b`}, loop)
	}
}
