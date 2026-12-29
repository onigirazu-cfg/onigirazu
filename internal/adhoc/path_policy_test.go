package adhoc

import (
	"context"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/modules"
	"github.com/onigirazu-cfg/onigirazu/internal/security"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestSecurityPolicySeesExpandedPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	e := NewExecutor(modules.NewRegistry(), nil, nil)
	e.SetSecurityPolicy(security.SecurityConfig{BlockedDirectories: []string{home + "/blocked"}})
	host := types.Host{Name: "h", Address: "localhost", Vars: map[string]interface{}{"onigirazu_connection": "local"}}
	run := func(path string, arg ...string) *Result {
		return e.executeOnHost(context.Background(), &types.Task{Module: "file", Args: map[string]interface{}{append(arg, "path")[0]: path, "state": "directory"}}, host, Options{})
	}
	require.ErrorContains(t, run("$HOME/blocked").Error, "blocked directory")
	require.ErrorContains(t, run("~/blocked", "dest").Error, "blocked directory")
	require.ErrorContains(t, run(home+"/blocked", "name").Error, "blocked directory")
	require.NoDirExists(t, home+"/blocked")
	require.NoError(t, run("~/open").Error)
	require.DirExists(t, home+"/open")
}
