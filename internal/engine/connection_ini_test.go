package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

// What an INI host line says wins over the variables of its groups.
func TestIniHostLineBeatsGroupVars(t *testing.T) {
	group := "[web:vars]\nlogin=templated\nansible_host=192.0.2.9\nansible_user=group\nansible_port=2201\nansible_password=group-pass\nansible_become_password=group-become\nansible_ssh_private_key_file=/group\n"
	fromGroup := types.Host{Address: "192.0.2.9", User: "group", Port: 2201, Password: "group-pass", BecomePassword: "group-become", KeyFile: "/group"}
	for line, change := range map[string]func(*types.Host){
		"node":                                   func(*types.Host) {},
		"node ansible_host=192.0.2.1":            func(h *types.Host) { h.Address = "192.0.2.1" },
		"node ansible_user=own":                  func(h *types.Host) { h.User = "own" },
		"node onigirazu_user=own":                func(h *types.Host) { h.User = "own" },
		"node ansible_user={{login}}":            func(h *types.Host) { h.User = "templated" },
		"node ansible_port=2202":                 func(h *types.Host) { h.Port = 2202 },
		"node ansible_port=22":                   func(h *types.Host) { h.Port = 22 },
		"own@node:2202":                          func(h *types.Host) { h.User, h.Port = "own", 2202 },
		"node ansible_password=own":              func(h *types.Host) { h.Password = "own" },
		"node ansible_become_password=own":       func(h *types.Host) { h.BecomePassword = "own" },
		"node ansible_ssh_private_key_file=/own": func(h *types.Host) { h.KeyFile = "/own" },
	} {
		path := filepath.Join(t.TempDir(), "hosts.ini")
		require.NoError(t, os.WriteFile(path, []byte("[web]\n"+line+"\n"+group), 0o600))
		log := logger.New(false)
		e, _, _, _, _, _ := createTestEngine()
		e.templateEngine = template.NewEngine()
		p := parser.NewEnhancedParser(nil, log)
		inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{path})
		require.NoError(t, err)
		m := inventory.NewManager(p, log, nil)
		require.NoError(t, m.SetInventory(inv))
		for _, pattern := range []string{"web", "all"} {
			hosts, err := m.GetHosts(pattern)
			require.NoError(t, err)
			require.Len(t, hosts, 1)
			got, err := e.resolveConnection(t.Context(), hosts[0], nil)
			require.NoError(t, err)
			want := fromGroup
			change(&want)
			require.Equal(t, want, types.Host{Address: got.Address, User: got.User, Port: got.Port, Password: got.Password, BecomePassword: got.BecomePassword, KeyFile: got.KeyFile}, "%s, hosts: %s", line, pattern)
		}
	}
}
