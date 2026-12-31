package adhoc

import (
	"context"
	"os"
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

func TestPolicyProtectsLocalFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	blocked := home + "/blocked"
	require.NoError(t, os.Mkdir(blocked, 0700))
	file := blocked + "/x"
	const original = "[app]\nkey=old\n"
	require.NoError(t, os.WriteFile(file, []byte(original), 0600))
	e := NewExecutor(modules.NewRegistry(), nil, nil)
	e.SetSecurityPolicy(security.SecurityConfig{BlockedDirectories: []string{blocked}, BlockedCommands: []string{"rm -rf"}})
	host := types.Host{Name: "h", Address: "localhost", Vars: map[string]any{"onigirazu_connection": "local"}}
	check := func(task types.Task) {
		t.Helper()
		result := e.executeOnHost(t.Context(), &task, host, Options{})
		require.ErrorContains(t, result.Error, "security validation failed", task.Module)
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		require.Equal(t, original, string(data))
	}
	for _, path := range []string{file, "$HOME/blocked/x", "~/blocked/x"} {
		check(types.Task{Module: "lineinfile", Args: map[string]any{"path": path, "line": "new"}})
		check(types.Task{Module: "blockinfile", Args: map[string]any{"path": path, "block": "new"}})
		check(types.Task{Module: "replace", Args: map[string]any{"path": path, "regexp": "old", "replace": "new"}})
		check(types.Task{Module: "ini_file", Args: map[string]any{"path": path, "section": "app", "option": "key", "value": "new"}})
	}
	check(types.Task{Module: "command", Args: map[string]any{"cmd": `r"m" -rf "` + file + `"`}})
}
