package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestLintTemplatedBecome(t *testing.T) {
	result := &LintResult{}
	checkSecurity(&types.Playbook{Plays: []types.Play{{Tasks: []types.Task{{
		Name: "conditional", Module: "ping", BecomeSet: true, BecomeExpr: "{{ use_sudo }}",
	}}}}}, "play.yml", result)
	if result.Errors != 0 || result.Warns != 0 || result.Infos != 1 {
		t.Fatalf("unexpected lint result: %+v", result)
	}
	if !strings.Contains(result.Issues[0].Message, "may use") {
		t.Fatalf("expected conditional escalation message, got %q", result.Issues[0].Message)
	}
}

func TestLintImportedTaskKeywords(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "site.yml")
	require.NoError(t, os.WriteFile(path, []byte("- import_playbook: play.yml\n- import_playbook: play.yml\n"), 0600))
	for _, tc := range []struct {
		task    string
		message string
	}{
		{"debug: {}, port: 80", `task "demo": port is not supported and has no effect`},
		{"debug: {}, no_logs: true", "conflicting action statements: debug, no_logs"},
	} {
		src := "- hosts: all\n  tasks: [{name: demo, " + tc.task + "}]\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, "play.yml"), []byte(src), 0600))
		result := lintFile(path, map[string]bool{"play-keyword": true}, nil)
		require.Len(t, result.Issues, 1)
		require.Contains(t, result.Issues[0].Message, tc.message)
	}
}

func TestLintRolesPath(t *testing.T) {
	dir := t.TempDir()
	tasks := filepath.Join(dir, "vendor_roles", "demo", "tasks")
	require.NoError(t, os.MkdirAll(tasks, 0700))
	for path, src := range map[string]string{
		filepath.Join(dir, "onigirazu.yml"): "roles_path: [vendor_roles]\n",
		filepath.Join(dir, "play.yml"):      "- hosts: all\n  roles: [demo]\n",
		filepath.Join(tasks, "main.yml"):    "- {debug: {msg: x}, remote_user: deploy}\n",
	} {
		require.NoError(t, os.WriteFile(path, []byte(src), 0600))
	}
	result := lintFile(filepath.Join(dir, "play.yml"), map[string]bool{"play-keyword": true}, nil)
	require.Len(t, result.Issues, 1)
}
