package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSourceMCP(t *testing.T) {
	v := map[string]interface{}{"message": "one two", "flag": true}
	d := (&mcpOptions{}).optionsFrom(map[string]interface{}{"extra_vars": v})
	require.Len(t, d.extraVars, 1)
	got, err := parseExtraVars(d.extraVars)
	require.NoError(t, err)
	require.Equal(t, v, got)
}

func TestSourceListen(t *testing.T) {
	d := newDispatcher(&ListenConfig{Rules: []ListenRule{{Source: "events", Playbook: "site.yml", ExtraVars: map[string]string{"message": "{{ event.text }}"}}}}, runListenJob)
	jobs, err := d.match("events", map[string]interface{}{"text": "a\u2003b"}, nil)
	require.NoError(t, err)
	require.Contains(t, jobs[0].applyArgs(), extraVarsArg(map[string]string{"message": "a\u2003b"}))
}

func TestSourceExtra(t *testing.T) {
	v, err := parseExtraVars([]string{"ansible_port={{ 20 + 2 }}"})
	require.NoError(t, err)
	require.Equal(t, "{{ 20 + 2 }}", v["ansible_port"])
}

func TestSourceMCPApply(t *testing.T) {
	dir := t.TempDir()
	inv, pb, dest := filepath.Join(dir, "hosts.yml"), filepath.Join(dir, "site.yml"), filepath.Join(dir, "out")
	require.NoError(t, os.WriteFile(inv, []byte("all:\n  hosts:\n    example.com:\n      ansible_connection: local\n"), 0600))
	require.NoError(t, os.WriteFile(pb, []byte(`- hosts: all
  gather_facts: false
  tasks:
    - copy:
        dest: `+dest+`
        content: "{{ onigirazu_host }}|{{ message }}"
`), 0600))
	o := mcpOptions{allowApply: true, inventory: inv}
	for _, tool := range o.tools() {
		if tool.Name != "apply" {
			continue
		}
		const data = "{{ 6 * 7 }}"
		_, err := tool.run(map[string]interface{}{"playbook": pb, "extra_vars": map[string]interface{}{"ansible_host": data, "message": "one two"}})
		require.NoError(t, err)
		got, err := os.ReadFile(dest)
		require.NoError(t, err)
		require.Equal(t, data+"|one two", string(got))
		return
	}
	t.Fatal("missing apply tool")
}
