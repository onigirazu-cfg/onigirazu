package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/modules"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/security"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

// The policy applies to where a path leads on the host, not to its spelling.
func TestSecurityPolicySeesExpandedPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	e, _ := becomeExprEngine(t)
	e.moduleRegistry = modules.NewRegistry()
	e.SetSecurityPolicy(security.SecurityConfig{BlockedDirectories: []string{home + "/blocked"}})
	play := filepath.Join(t.TempDir(), "play.yml")
	require.NoError(t, os.WriteFile(play, []byte(`- hosts: all
  gather_facts: false
  tasks:
    - file: {path: "~/open", state: directory}
    - file: {path: "~/blocked", state: directory}
      ignore_errors: true
    - file: {path: "~/blocked", state: directory}
      failed_when: false
      retries: 3
      ignore_errors: true
    - copy: {dest: "$HOME/{{ item }}/x", content: x}
      loop: [blocked, open]
      ignore_errors: true
`), 0600))
	playbook, err := parser.NewEnhancedParser(e.templateEngine, e.logger).ParsePlaybook(context.Background(), play)
	require.NoError(t, err)
	host := types.Host{Name: "h", Address: "localhost", Vars: map[string]interface{}{"onigirazu_connection": "local"}}
	result, err := e.executePlayOn(context.Background(), &playbook.Plays[0], []types.Host{host})
	require.NoError(t, err)
	for _, task := range result.Hosts[0].Tasks[1:3] {
		require.True(t, task.Failed)
		require.Contains(t, task.Error, "blocked directory")
	}
	require.NoDirExists(t, home+"/blocked")
	require.FileExists(t, home+"/open/x")
}

func TestPolicyProtectsLocalFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	blocked := home + "/blocked"
	require.NoError(t, os.Mkdir(blocked, 0700))
	file := blocked + "/x"
	const original = "[app]\nkey=old\n"
	require.NoError(t, os.WriteFile(file, []byte(original), 0600))
	e, _ := becomeExprEngine(t)
	e.SetSecurityPolicy(security.SecurityConfig{BlockedDirectories: []string{blocked}, BlockedCommands: []string{"rm -rf"}})
	host := types.Host{Name: "h", Address: "localhost", Vars: map[string]any{"onigirazu_connection": "local"}}
	check := func(task types.Task) {
		t.Helper()
		task.IgnoreErrors = true
		result, err := e.executePlayOn(t.Context(), &types.Play{Tasks: []types.Task{task}}, []types.Host{host})
		require.NoError(t, err)
		require.Len(t, result.Hosts[0].Tasks, 1)
		got := result.Hosts[0].Tasks[0]
		require.True(t, got.Failed, task.Module)
		require.Contains(t, got.Error, "security validation failed", task.Module)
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

func TestPolicyLineinfileLoop(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	require.NoError(t, os.WriteFile(home+"/blocked", []byte("old\n"), 0600))
	e, _ := becomeExprEngine(t)
	e.SetSecurityPolicy(security.SecurityConfig{BlockedDirectories: []string{home + "/blocked"}})
	host := types.Host{Name: "h", Address: "localhost", Vars: map[string]any{"onigirazu_connection": "local"}}
	task := types.Task{Module: "lineinfile", Args: map[string]any{"path": "~/{{ item }}", "line": "new", "create": true},
		Loop: &types.Loop{Items: []any{"one", "blocked", "two"}}, IgnoreErrors: true}
	// The mixed batch must capture exactly the two allowed paths.
	prefetch := func(items []any) *modules.LoopProbes {
		return e.prefetchLoop(e.withPathPolicy(t.Context()), &task, &host, nil, items, "item", "index")
	}
	allowed := prefetch([]any{"one", "two"})
	require.NotNil(t, allowed)
	require.Equal(t, allowed, prefetch(task.Loop.Items))

	result, err := e.executePlayOn(t.Context(), &types.Play{Tasks: []types.Task{task}}, []types.Host{host})
	require.NoError(t, err)
	require.Len(t, result.Hosts[0].Tasks, 3)
	require.True(t, result.Hosts[0].Tasks[1].Failed)
	require.Contains(t, result.Hosts[0].Tasks[1].Error, "security validation failed")
	require.FileExists(t, home+"/one")
	require.FileExists(t, home+"/two")
	data, err := os.ReadFile(home + "/blocked")
	require.NoError(t, err)
	require.Equal(t, "old\n", string(data))
}
