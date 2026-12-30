package adhoc

import (
	"context"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/modules"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestExtraVarsSetTheConnection(t *testing.T) {
	log := logger.New(false)
	m := inventory.NewManager(nil, log, nil)
	host := &types.Host{Name: "app", AnsibleHost: true, Address: "192.0.2.1", User: "deploy", Vars: map[string]interface{}{"ansible_host": "192.0.2.1", "ansible_user": "deploy"}}
	require.NoError(t, m.SetInventory(&types.Inventory{Hosts: []types.Host{*host}, Groups: map[string]*types.Group{"web": {Name: "web", Hosts: map[string]*types.Host{"app": host}}}}))
	m.ApplyHostOverrides("flag", "")
	e := NewExecutor(modules.NewRegistry(), m, log)
	summary, err := e.Execute(context.Background(), &Command{Module: "debug", Args: map[string]interface{}{"msg": "x"}}, "web",
		Options{Variables: map[string]interface{}{"ansible_user": "ops", "ansible_port": 2201, "ansible_password": "{{ secret }}", "secret": "one"}})
	require.NoError(t, err)
	require.Len(t, summary.Results, 1)
	got := summary.Results[0].Host
	require.Equal(t, []any{"192.0.2.1", "ops", 2201, "one"}, []any{got.Address, got.User, got.Port, got.Password})
}
