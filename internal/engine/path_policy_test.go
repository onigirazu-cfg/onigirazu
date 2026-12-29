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
