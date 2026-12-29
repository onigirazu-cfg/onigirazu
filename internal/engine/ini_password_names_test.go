package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/stretchr/testify/require"
)

// A password is for the connection only, whichever name it has.
func TestIniPasswordNamesStayOutOfVariables(t *testing.T) {
	for _, tc := range []struct{ line, vars, password, become string }{
		{"node ansible_password=s3cret", "", "s3cret", ""},
		{"node ansible_ssh_pass=s3cret", "", "s3cret", ""},
		{"node ansible_ssh_pass=s3cret", "ansible_password=group", "s3cret", ""},
		{"node ansible_ssh_pass=s3cret", "ansible_become_password={{ ansible_ssh_pass }}", "s3cret", "s3cret"},
		{"node onigirazu_password=s3cret", "", "s3cret", ""},
		{"node ansible_become_pass=s3cret", "", "", "s3cret"},
		{"node ansible_sudo_pass=s3cret", "", "", "s3cret"},
		{"node ansible_ssh_pass={{token}} token=other", "", "other", ""},
		{"node", "ansible_ssh_pass=s3cret", "s3cret", ""},
	} {
		t.Run(tc.line+" "+tc.vars, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hosts.ini")
			require.NoError(t, os.WriteFile(path, []byte("[web]\n"+tc.line+"\n[web:vars]\n"+tc.vars+"\n"), 0o600))
			log := logger.New(false)
			e, _, _, _, _, _ := createTestEngine()
			e.templateEngine = template.NewEngine()
			p := parser.NewEnhancedParser(nil, log)
			inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{path})
			require.NoError(t, err)
			m := inventory.NewManager(p, log, nil)
			require.NoError(t, m.SetInventory(inv))
			hosts, err := m.GetHosts("web")
			require.NoError(t, err)
			require.Len(t, hosts, 1)
			got, err := e.resolveConnection(t.Context(), hosts[0], nil)
			require.NoError(t, err)
			require.Equal(t, []string{tc.password, tc.become}, []string{got.Password, got.BecomePassword})
			if tc.line != "node" {
				require.NotContains(t, fmt.Sprint(hosts[0].Vars), "s3cret")
			}
			vars, ok := m.AnsibleHostVars("node")
			require.True(t, ok)
			data, err := json.Marshal(vars)
			require.NoError(t, err)
			require.NotContains(t, string(data), "s3cret")
		})
	}
}

// A password in host_vars replaces the one in the inventory, whatever the names.
func TestHostVarsPasswordBeatsInventory(t *testing.T) {
	names := []string{"onigirazu_password", "ansible_password", "ansible_ssh_pass"}
	for _, ext := range []string{"ini", "yml"} {
		for _, own := range names {
			for _, file := range names {
				t.Run(ext+" "+own+" "+file, func(t *testing.T) {
					dir := t.TempDir()
					data := "[web]\nnode " + own + "=old\n"
					if ext == "yml" {
						if own == "onigirazu_password" && file != own {
							t.Skip("an ordinary variable in YAML")
						}
						data = "all: {children: {web: {hosts: {node: {" + own + ": old}}}}}\n"
					}
					require.NoError(t, os.Mkdir(filepath.Join(dir, "host_vars"), 0o700))
					require.NoError(t, os.WriteFile(filepath.Join(dir, "hosts."+ext), []byte(data), 0o600))
					require.NoError(t, os.WriteFile(filepath.Join(dir, "host_vars", "node.yml"), []byte(file+": new\n"), 0o600))
					log := logger.New(false)
					e, _, _, _, _, _ := createTestEngine()
					e.templateEngine = template.NewEngine()
					p := parser.NewEnhancedParser(nil, log)
					inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{filepath.Join(dir, "hosts."+ext)})
					require.NoError(t, err)
					m := inventory.NewManager(p, log, nil)
					require.NoError(t, m.SetInventory(inv))
					hosts, err := m.GetHosts("web")
					require.NoError(t, err)
					got, err := e.resolveConnection(t.Context(), hosts[0], nil)
					require.NoError(t, err)
					require.Equal(t, "new", got.Password)
				})
			}
		}
	}
}
