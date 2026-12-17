package expression

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Expected values from Python 3: re.sub(r'(?P<n>a)(b)', repl, 'ab').
func TestRegexReplaceReplacementLikePython(t *testing.T) {
	for repl, want := range map[string]string{
		`R\\1`:        `R\1`,
		`\2\1`:        "ba",
		`$1`:          "$1",
		`${1}`:        "${1}",
		`\g<1>-\g<n>`: "a-a",
		`a\.b`:        `a\.b`,
		`\n|\t`:       "\n|\t",
		`\0`:          "\x00",
		`\101`:        "A",
		`x\\`:         `x\`,
		`\\\\`:        `\\`,
		`\g<01>`:      "a",
		`\g<2>`:       "b",
		`\0441`:       "$1",
		`a\$1`:        `a\$1`,
		`é\é`:         `é\é`,
	} {
		got, err := Eval(`'ab' | regex_replace('(?P<n>a)(b)', r)`, map[string]any{"r": repl})
		require.NoError(t, err, repl)
		require.Equal(t, want, got, repl)
	}
	for _, repl := range []string{`\q`, `\`, `\g1`, `\g<>`, `\g<x>`, `\3`, `\g<-1>`} {
		_, err := Eval(`'ab' | regex_replace('(a)(b)', r)`, map[string]any{"r": repl})
		require.Error(t, err, repl)
	}
}

// Measured on ansible-core 2.21.6: to_nice_json(a, indent, sort_keys) and
// to_nice_yaml(a, indent) take their options by position too.
func TestNiceSerializersPositionalOptions(t *testing.T) {
	d := `{'b': 1, 'a': {'z': 2, 'c': 3}}`
	for in, want := range map[string]string{
		d + ` | to_nice_json(2, false)`:      "{\n  \"b\": 1,\n  \"a\": {\n    \"z\": 2,\n    \"c\": 3\n  }\n}",
		d + ` | to_nice_yaml(2)`:             "a:\n  c: 3\n  z: 2\nb: 1\n",
		`{'b': 1, 'a': 2} | to_nice_json(2)`: "{\n  \"a\": 2,\n  \"b\": 1\n}",
	} {
		got, err := Eval(in, nil)
		require.NoError(t, err, in)
		require.Equal(t, want, got, in)
	}
	_, err := Eval(d+` | to_nice_json(2, indent=2)`, nil)
	require.Error(t, err)
}
