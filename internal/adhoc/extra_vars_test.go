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
	host := &types.Host{Name: "app", AnsibleHost: true, Address: "192.0.2.1", User: "deploy", Vars: map[string]interface{}{
		"ansible_connection": "{{ transport }}", "transport": "local",
		"ansible_host": "192.0.2.1", "ansible_user": "deploy", "ansible_ssh_private_key_file": "/keys/app"}}
	require.NoError(t, m.SetInventory(&types.Inventory{Hosts: []types.Host{*host}, Groups: map[string]*types.Group{"web": {Name: "web", Hosts: map[string]*types.Host{"app": host}}}}))
	m.ApplyHostOverrides("flag", "")
	e := NewExecutor(modules.NewRegistry(), m, log)
	run := func(pattern string, vars map[string]interface{}) *Result {
		t.Helper()
		summary, err := e.Execute(context.Background(), &Command{Module: "debug", Args: map[string]interface{}{"msg": "x"}}, pattern, Options{Variables: vars})
		require.NoError(t, err)
		require.Len(t, summary.Results, 1)
		return summary.Results[0]
	}
	got := run("web", map[string]interface{}{"ansible_user": "ops", "ansible_port": 2201, "ansible_password": "{{ secret }}", "secret": "one", "ansible_ssh_private_key_file": ""})
	require.NoError(t, got.Error)
	require.Equal(t, []any{"192.0.2.1", "ops", 2201, "one", ""}, []any{got.Host.Address, got.Host.User, got.Host.Port, got.Host.Password, got.Host.KeyFile})

	got = run("web", map[string]interface{}{"ansible_user": "{{ inventory_hostname }}"})
	require.NoError(t, got.Error)
	require.Equal(t, "app", got.Host.User)

	require.Equal(t, "local", got.Host.Vars["ansible_connection"])
	require.Equal(t, "{{ transport }}", run("web", nil).Host.Vars["ansible_connection"])
	require.Equal(t, "flag", run("web", nil).Host.User) // nothing stays from the runs before
	require.Equal(t, "/keys/app", run("web", nil).Host.KeyFile)

	require.ErrorContains(t, run("web", map[string]interface{}{"ansible_port": "ssh"}).Error, "is not a port")
	require.ErrorContains(t, run("web", map[string]interface{}{"ansible_user": "{{ missing }}"}).Error, "ansible_user")
	require.Equal(t, "pw", run("localhost", map[string]interface{}{"ansible_become_password": "pw"}).Host.BecomePassword)
}
