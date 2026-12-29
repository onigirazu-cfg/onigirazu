package template

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBlockOptions(t *testing.T) {
	e := NewEngine()
	tmpl := "a\n  {% if x %}\nb\n  {% endif %}\nc\n"
	vars := map[string]interface{}{"x": true}

	out, err := e.Render(context.Background(), tmpl, vars)
	require.NoError(t, err)
	assert.Equal(t, "a\n  b\n  c\n", out) // trim_blocks only (default)

	out, err = e.Render(WithBlockOptions(context.Background(), true, true), tmpl, vars)
	require.NoError(t, err)
	assert.Equal(t, "a\nb\nc\n", out)

	out, err = e.Render(WithBlockOptions(context.Background(), false, false), tmpl, vars)
	require.NoError(t, err)
	assert.Equal(t, "a\n  \nb\n  \nc\n", out)
}

func TestBlockOptionsLoop(t *testing.T) {
	e := NewEngine()
	tmpl := "list:\n  {% for i in items %}\n- {{ i }}\n  {% endfor %}\nend\n"
	vars := map[string]interface{}{"items": []interface{}{"a", "b"}}
	out, err := e.Render(WithBlockOptions(context.Background(), true, true), tmpl, vars)
	require.NoError(t, err)
	assert.Equal(t, "list:\n- a\n- b\nend\n", out)
}

func TestJinjaComments(t *testing.T) {
	e := NewEngine()
	for in, want := range map[string]string{
		"#jinja2: lstrip_blocks: True\n{# a #}\n  {# b #}\nz":          "z",
		"#jinja2: lstrip_blocks: True\n  {#+ a #}\nz":                  "  z",
		"{% for i in [1,2] %}{% raw %}{# x #}{% endraw %}{% endfor %}": "{# x #}{# x #}",
		"x\n  {# ind #}\ny\n":                                    "x\n  y\n",
		"#jinja2: lstrip_blocks: True\nx\n  {# ind #}\ny\n":      "x\ny\n",
		"#jinja2: trim_blocks: False\n{# c #}\ny\n":              "\ny\n",
		"a {#- l -#} b\n":                                        "ab\n",
		"{% raw %}{# keep #}{% endraw %}\nz\n":                   "{# keep #}z\n",
		"{{ \"{# str #}\" }}\n":                                  "{# str #}\n",
		"{# undefined {{ nope }}\n{% if %} #}ok\n":               "ok\n",
		"a{##}b\n{#+ p +#}\nc\n":                                 "ab\n\nc\n",
		"{% for i in [1,2] %}\n{# c #}\n{{ i }}\n{% endfor %}\n": "1\n2\n",
		"#{# c #}\n{# one #} {# two #}\nq\n":                     "# q\n",
		"{# no expr #}end\n":                                     "end\n",
	} {
		got, err := e.Render(context.Background(), in, nil)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
	}
}

func TestUnclosedComment(t *testing.T) {
	const cmd = "echo ${#array[@]}"
	args, err := NewEngine().RenderTaskArgs(t.Context(), map[string]any{"cmd": cmd}, nil)
	require.NoError(t, err)
	require.Equal(t, cmd, args["cmd"])
	out, err := NewEngine().Render(t.Context(), "echo ${#v} {{ x }} {#", map[string]any{"x": "ok"})
	require.NoError(t, err)
	require.Equal(t, "echo ${#v} ok {#", out)
}

func TestLiteralIndentation(t *testing.T) {
	e := NewEngine()
	for _, tc := range []struct {
		lstrip   bool
		in, want string
	}{
		{true, "a{# c #}\n  {% if true %}b{% endif %}", "ab"},
		{true, "a{# c #}\n  {%+ if true %}b{% endif %}", "a  b"},
		{true, "a{# c #}  {% if true %}b{% endif %}", "a  b"},
		{true, "{% raw %}\na\n  {% endraw %}\nz\n", "\na\nz\n"},
		{false, "{% raw %}\na\n  {% endraw %}\nz\n", "\na\n  z\n"},
	} {
		got, err := e.Render(WithBlockOptions(context.Background(), true, tc.lstrip), tc.in, nil)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got, tc.in)
	}
}

func TestEmptyBlockValueNewline(t *testing.T) {
	for _, src := range []string{`{% if true %}{{ "" }}{% endif %}`, `{% for x in [""] %}{{ x }}{% endfor %}`} {
		got, err := NewEngine().Render(WithBlockOptions(t.Context(), false, false), src+"\n", nil)
		require.NoError(t, err)
		assert.Equal(t, "\n", got)
		got, err = NewEngine().Render(t.Context(), src+"\n", nil)
		require.NoError(t, err)
		assert.Empty(t, got)
	}
}

func TestCommentValueBytes(t *testing.T) {
	const value = "\x020\x02"
	got, err := NewEngine().Render(t.Context(), "{{ value }}{# c #}", map[string]any{"value": value})
	require.NoError(t, err)
	require.Equal(t, value, got)
}

func TestMalformedInlineHeader(t *testing.T) {
	_, err := NewEngine().RenderTaskArgs(t.Context(), map[string]any{"content": "#jinja2: broken\nbody"}, nil)
	require.Error(t, err)
}

func TestRawNoValueGoTemplate(t *testing.T) {
	const src = "{% raw %}<no value>{% endraw %}{{ .x }}"
	got, err := NewEngine().Render(t.Context(), src, map[string]any{"x": "value"})
	require.NoError(t, err)
	require.Equal(t, "<no value>value", got)
	_, err = NewEngine().Render(t.Context(), src, nil)
	require.Error(t, err)
}

func TestMixedMarkerBytes(t *testing.T) {
	e := NewEngine()
	const src = "{{ msg }}{% for i in [1] %}L{% endfor %}{# c #}{{ .v }}\n"
	for _, value := range []string{"\x000\x00", "\x010\x01", "\x020\x02"} {
		got, err := e.Render(t.Context(), src, map[string]any{"msg": value, "v": value})
		require.NoError(t, err)
		require.Equal(t, value+"L"+value+"\n", got)
	}
}
