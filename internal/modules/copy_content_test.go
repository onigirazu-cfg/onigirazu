package modules

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCopyContentArg(t *testing.T) {
	for _, tc := range []struct {
		content any
		want    string
		ok      bool
	}{
		{"text", "text", true},
		{"", "", true},
		{[]any{1, "a"}, `[1, "a"]`, true},
		{map[string]any{"a": 1}, `{"a": 1}`, true},
		{nil, "", false},
	} {
		got, ok := contentArg(map[string]any{"content": tc.content})
		require.Equal(t, tc.ok, ok)
		require.Equal(t, tc.want, got)
	}
	require.NoError(t, (&CopyModule{}).Validate(map[string]any{"dest": "/tmp/o", "content": []any{1}}))
}
