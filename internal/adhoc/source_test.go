package adhoc

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/modules"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestSourceInventory(t *testing.T) {
	e := NewExecutor(modules.NewRegistry(), nil, nil)
	dest := filepath.Join(t.TempDir(), "out")
	h := types.Host{Name: "example.com", Address: "localhost", Vars: map[string]interface{}{"x": "{{ y }}", "y": "{{ 42 }}"}}
	r := e.executeOnHost(context.Background(), &types.Task{Module: "template", Args: map[string]interface{}{"content": "{{ x }}", "dest": dest}}, h, Options{})
	require.NoError(t, r.Error)
	b, err := os.ReadFile(dest)
	require.NoError(t, err)
	require.Equal(t, "42", string(b))
}

func TestSourceAdhocExpressions(t *testing.T) {
	e := NewExecutor(modules.NewRegistry(), nil, nil)
	h := types.Host{Name: "example.com", Address: "localhost", Vars: map[string]interface{}{"expr": "1 == 1"}}
	for module, key := range map[string]string{"assert": "that", "debug": "var"} {
		task := types.Task{Module: module, Args: map[string]interface{}{key: "{{ expr }}"}}
		r := e.executeOnHost(context.Background(), &task, h, Options{Variables: map[string]interface{}{"expr": "1 == 1"}})
		require.NoError(t, r.Error)
		require.True(t, r.Result.Failed)
	}
}

func TestSourceRuntimeInventory(t *testing.T) {
	inv := inventory.NewManager(nil, nil, nil)
	const data = "{{ 42 }}"
	require.NoError(t, inv.AddHost("example.com", map[string]interface{}{"x": data}, nil))
	e := NewExecutor(modules.NewRegistry(), inv, nil)
	h := types.Host{Name: "example.com", Address: "localhost", Vars: map[string]interface{}{"x": data}}
	task := types.Task{Module: "debug", Args: map[string]interface{}{"msg": "{{ x }}"}}
	r := e.executeOnHost(context.Background(), &task, h, Options{})
	require.NoError(t, r.Error)
	require.Equal(t, data, r.Result.Output["msg"])
}
