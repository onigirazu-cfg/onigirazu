package expression_test

import (
	"strings"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/stretchr/testify/require"
)

func TestOperatorNames(t *testing.T) {
	engine := template.NewEngine()
	for _, name := range []string{"contains", "matches", "startsWith", "endsWith", "let", "nil"} {
		for _, mode := range []string{"plain", "deferred"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				value := func(s string) any {
					if mode == "plain" {
						return s
					}
					return expression.Deferred(name, func() (any, error) { return s, nil })
				}
				vars := map[string]any{name: value("example.com"), "x": map[string]any{name: value("attr")}}
				if mode == "deferred" {
					vars = expression.EvaluationVars(expression.WithScope(t.Context(), vars), nil)
				}
				vars = expression.WithFilters(vars, map[string]func(...any) (any, error){
					"capture": func(args ...any) (any, error) { return args, nil },
				})
				for code, want := range map[string]any{
					"{{ WORD }}":                          "example.com",
					"x.WORD":                              "attr",
					"WORD | upper":                        "EXAMPLE.COM",
					"'example.com' | replace(WORD, 'ok')": "ok",
					"0 | capture(WORD=WORD)":              []any{0, "__kw__" + name, "example.com"},
					"[{'example': {'com': 'ok'}}] | map(attribute=WORD) | first": "ok",
					"WORD is contains('example')":                                true,
					"WORD is string":                                             true,
					"'example.com' is equalto WORD":                              true,
					"WORD | default('bad')":                                      "example.com",
					"missing | default(WORD)":                                    "example.com",
					"WORD is defined and x.WORD is defined":                      true,
					"not false and WORD == 'example.com'":                        true,
					"x.WORD | default('bad')":                                    "attr",
					"WORD if true else None":                                     "example.com",
					"'WORD'":                                                     name,
					"None is none":                                               true,
				} {
					code = strings.ReplaceAll(code, "WORD", name)
					got, err := expression.Eval(code, vars)
					if err != nil {
						t.Errorf("%s: %v", code, err)
					} else {
						require.Equal(t, want, got, code)
					}
				}
				got, err := engine.Render(t.Context(), strings.ReplaceAll("{% for WORD in [WORD] %}{{ WORD }}{% endfor %}", "WORD", name), vars)
				require.NoError(t, err)
				require.Equal(t, "example.com", got)
				if name != "let" && name != "nil" {
					ok, err := expression.Condition(name+" "+name+" "+name, vars)
					require.NoError(t, err)
					require.True(t, ok)
					ok, err = expression.Condition("'example.com' "+name+" 'bad'", vars)
					require.NoError(t, err)
					require.False(t, ok)
				}
			})
		}
	}
}
