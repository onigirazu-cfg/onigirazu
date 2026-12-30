package expression

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPythonLiteralScalarKeys(t *testing.T) {
	v, ok := PythonLiteral("{2: 1, 2.5: 2, True: 3, None: 4}", true)
	require.True(t, ok)
	require.Equal(t, map[string]any{"2": 1, "2.5": 2, "true": 3, "<nil>": 4}, v)
	for _, s := range []string{"{[]: 1}", "{{}: 1}"} {
		_, ok = PythonLiteral(s, true)
		require.False(t, ok)
	}
}

func TestPythonLiteralBareTuple(t *testing.T) {
	for text, want := range map[string][]any{"80,443": {80, 443}, "'a','b'": {"a", "b"}, "5,": {5}} {
		got, ok := PythonLiteral(text, true)
		require.True(t, ok)
		require.Equal(t, want, got)
	}
	_, ok := PythonLiteral("a,b", true)
	require.False(t, ok)
}
