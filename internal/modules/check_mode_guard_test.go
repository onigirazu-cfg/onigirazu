package modules

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestCheckModeLooksAtANumericGuard(t *testing.T) {
	check := true
	r, err := NewRegistry().ExecuteTask(t.Context(), &types.Task{Name: "c", Module: "command", CheckMode: &check,
		Args: map[string]any{"cmd": "true", "creates": 123}}, types.Host{Name: "h", Vars: map[string]any{"ansible_connection": "local"}}, nil)
	require.NoError(t, err)
	assert.False(t, r.Skipped)
	assert.True(t, r.Changed)
}
