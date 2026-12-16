package adhoc

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/modules"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestRenderOnceInlineTemplate(t *testing.T) {
	e := NewExecutor(modules.NewRegistry(), nil, nil)
	dest := filepath.Join(t.TempDir(), "out")
	task := &types.Task{Module: "template", Args: map[string]interface{}{"content": "{{ sample }}", "dest": dest}}
	const data = "{{ 6 * 7 }}"
	host := types.Host{Name: "example.com", Address: "localhost"}
	result := e.executeOnHost(context.Background(), task, host, Options{Variables: map[string]interface{}{"sample": data}})
	require.NoError(t, result.Error)
	got, err := os.ReadFile(dest)
	require.NoError(t, err)
	require.Equal(t, data, string(got))
}
