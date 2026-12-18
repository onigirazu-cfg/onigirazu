package template

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Recorded with ansible-core 2.21: template module, v = "k\n", w = "k\n\n\n".
func TestTrailingNewlines(t *testing.T) {
	vars := map[string]interface{}{"v": "k\n", "w": "k\n\n\n"}
	for _, c := range []struct{ in, want string }{
		{"a{# c #}\n", "a\n"},
		{"a{% if true %}b{% endif %}\n", "ab\n"},
		{"{# c #}\n", ""},
		{"x\n{# c #}\n", "x\n"},
		{"x\n\n{# c #}\n\n", "x\n\n"},
		{"a{% if true %}b{% endif %}\n\n", "ab\n\n"},
		{"a{# c -#}\n", "a\n"},
		{"{% if false %}b{% endif %}\n", ""},
		{"{% for i in [1,2] %}{{ i }}{% endfor %}\n", "12\n"},
		{"a{% if true %}b{% endif -%}\n\n", "ab\n\n"},
		{"x{% if false %}\ny\n{% endif %}\n", "x\n"},
		{"{% set x = '' %}{{ x }}\n", "\n"},
		{"{# c #}{{ '' }}\n", "\n"},
		{"{# {{ a }} #}\n", ""},
		{"{% if false %}{{ v }}{% endif %}{{ '' }}\n", "\n"},
		{"{{ '' }}\n", "\n"},
		{"a{{ '\\n' }}{% if true %}{% endif %}\n", "a\n"},
		{"{{ v }}\n", "k\n"},
		{"{{ v }}", "k\n"},
		{"a\n{{ v }}\n", "a\nk\n"},
		{"{{ v }}\n\n", "k\n\n"},
		{"{{ w }}\n", "k\n\n\n"},
		{"{% if false %}{{ v }}{% endif %}\n", ""},
		{"\n", "\n"},
		{"{{ '' }}{% if true %}{% endif %}\n", "\n"},
		{"{% for i in [1] %}\n{{ i }}\n{% endfor %}", "1\n"},
		{"a\n\n{{ '' }}\n", "a\n\n"},
	} {
		got, err := NewEngine().Render(WithFileText(context.Background()), c.in, vars)
		require.NoError(t, err, "%q", c.in)
		assert.Equal(t, c.want, got, "%q", c.in)
	}
}

func TestArgumentNewlines(t *testing.T) {
	vars := map[string]any{"v": "k\n", "xs": []any{"a"}}
	for input, want := range map[string]any{
		"x\n":        "x\n",
		"{{ v }}\n":  "k\n",
		"{{ xs }}":   vars["xs"],
		"{{ xs }}\n": "['a']\n",
		" {{ xs }}":  " ['a']",
		"{{ 42 }}\n": "42\n",
	} {
		got, err := NewEngine().RenderTaskArgs(context.Background(), map[string]any{"content": input}, vars)
		require.NoError(t, err)
		assert.Equal(t, want, got["content"], input)
	}
}
