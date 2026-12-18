package template

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/stretchr/testify/require"
)

func TestPlaybookLiterals(t *testing.T) {
	e := NewEngine()
	vars := map[string]any{"multi": "l1\nl2", "path": `a.b\c`}
	for _, ctx := range []context.Context{t.Context(), expression.WithScope(t.Context(), vars)} {
		env := expression.EvaluationVars(ctx, vars)
		for code, want := range map[string]string{
			`'\\' | length`: "2", `'\n' | length`: "2", "'\n' | length": "1",
			`multi.split('\n') | length`: "1", `'a.b' | regex_replace('\\.', '-')`: "a.b",
			`'ab' | regex_replace('(a)(b)', '\2\1')`: "ba", `path | replace('\\', '/')`: `a.b\c`,
			`['a','b'] | join('\n')`: `a\nb`, `'it\'s'`: `it\'s`, `"q\"q"`: `q\"q`,
			`'\x41'`: `\x41`, `'\t'`: `\t`, `'\101'`: `\101`, `'\u00e9'`: `\u00e9`, `'\U0001F600'`: `\U0001F600`, `'\N{BULLET}'`: `\N{BULLET}`,
			`'\\u00e9' | length`: "7", `['a\\b'][0] | length`: "4", `'x' if '\\' | length == 2 else 'y'`: "x",
			`{'k\\': 1} | to_json`: `{"k\\\\": 1}`,
		} {
			text := "{{ " + code + " }}"
			value, err := expression.Eval(text, env)
			require.NoError(t, err, code)
			require.Equal(t, want, expression.PyStr(value), code)
			rendered, err := e.Render(ctx, text, vars)
			require.NoError(t, err, code)
			require.Equal(t, want, rendered, code)
			args, err := e.RenderTaskArgs(ctx, map[string]any{"msg": text}, vars)
			require.NoError(t, err, code)
			require.Equal(t, want, args["msg"], code)
		}
		for code, want := range map[string]string{
			`{% set s = 'p\\q' %}{{ s | length }}`:                                 "3",
			`{% set s = '\u00e9' %}{{ s | length }}`:                               "1",
			`{% for s in ['\\'] %}{{ s | length }}{{ '\\' | length }}{% endfor %}`: "12",
			`{% if '\\' | length == 1 %}yes{% endif %}`:                            "yes",
		} {
			got, err := e.Render(ctx, code, vars)
			require.NoError(t, err)
			require.Equal(t, want, got)
		}
		_, err := e.Render(ctx, `{{ 'a\' }}`, vars)
		require.Error(t, err)
		for _, name := range []string{"v2", "sf"} {
			v, err := expression.DefinitionValue(`{{ '\\' | length }}`, env)
			require.NoError(t, err)
			got, err := e.Render(ctx, "{{ "+name+" }}", map[string]any{name: v})
			require.NoError(t, err)
			require.Equal(t, "2", got)
		}
	}
}

func TestTemplateFileLiterals(t *testing.T) {
	const source = `a {{ '\\' | length }} {{ 'x\ny' | length }} {{ 'a.b' | regex_replace('\\.', '-') }} {{ 'a\\b' }}
{% set s = 'p\\q' %}{{ s | length }} {{ s }}
{{ 'ab' | regex_replace('(a)(b)', '\\2\\1') }} {{ '\x41' }} {{ '\101' }} {{ 'it\'s' }}
{% for s in ['\\'] %}{{ s | length }}{{ '\\' | length }}{% endfor %}`
	const want = `a 1 3 a-b a\b
3 p\q
ba A A it's
11`
	path := filepath.Join(t.TempDir(), "t.j2")
	require.NoError(t, os.WriteFile(path, []byte(source), 0600))
	for _, ctx := range []context.Context{t.Context(), expression.WithScope(t.Context(), map[string]any{"n": 1})} {
		got, err := NewEngine().RenderFile(ctx, path, nil)
		require.NoError(t, err)
		require.Equal(t, want, got)
		got, err = NewEngine().Render(WithFileText(ctx), source, nil)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	got, err := expression.RenderTemplate(source, nil)
	require.NoError(t, err)
	require.Equal(t, want, got)
}
