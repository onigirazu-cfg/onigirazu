package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/onigirazu-cfg/onigirazu/internal/winrm"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

// From inventory files to the settings the connection really uses.
func TestConnectionFromSources(t *testing.T) {
	for _, tt := range []struct {
		name, group string
		sources     []string
		check       func(*testing.T, types.Host)
	}{
		{
			"entry in all beats the top-level host", "all",
			[]string{"hosts:\n  - {name: node, address: 192.0.2.1}\ngroups:\n  all:\n    hosts:\n      node: {address: 192.0.2.2}\n"},
			func(t *testing.T, h types.Host) { require.Equal(t, "192.0.2.2", h.Address) },
		},
		{
			"numeric password over a group password", "web",
			[]string{"all: {children: {web: {vars: {ansible_password: group-example}, hosts: {node: {ansible_password: 12345}}}}}\n"},
			func(t *testing.T, h types.Host) { require.Equal(t, "12345", h.Password) },
		},
		{
			"cleared password stays cleared for WinRM", "web",
			[]string{"all: {children: {web: {vars: {ansible_password: group-example}, hosts: {node: {onigirazu_password: '', ansible_user: deploy}}}}}\n"},
			func(t *testing.T, h types.Host) {
				require.Empty(t, h.Password)
				s, err := winrm.SettingsFor(h)
				if err == nil {
					require.Empty(t, s.Password)
				}
			},
		},
		{
			"later alias replaces the native host key setting", "web",
			[]string{
				"groups:\n  web:\n    hosts:\n      node: {insecure_ignore_host_key: true}\n",
				"groups:\n  web:\n    hosts:\n      node: {onigirazu_insecure_ignore_host_key: true}\n",
			},
			func(t *testing.T, h types.Host) { require.True(t, h.InsecureIgnoreHostKey) },
		},
		{
			"null port leaves the range port", "web",
			[]string{"all: {children: {db: {hosts: {node1: {ansible_port: null}}}, web: {hosts: {'node[1:1]:2200': {}}}}}\n"},
			func(t *testing.T, h types.Host) { require.Equal(t, 2200, h.Port) },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			var paths []string
			for i, data := range tt.sources {
				paths = append(paths, filepath.Join(dir, string(rune('a'+i))+".yml"))
				require.NoError(t, os.WriteFile(paths[i], []byte(data), 0o600))
			}
			log := logger.New(false)
			p := parser.NewEnhancedParser(nil, log)
			inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), paths)
			require.NoError(t, err)
			m := inventory.NewManager(p, log, nil)
			require.NoError(t, m.SetInventory(inv))
			hosts, err := m.GetHosts(tt.group)
			require.NoError(t, err)
			require.Len(t, hosts, 1)
			e, _, _, _, _, _ := createTestEngine()
			e.templateEngine = template.NewEngine()
			got, err := e.resolveConnection(t.Context(), hosts[0], nil)
			require.NoError(t, err)
			tt.check(t, got)
		})
	}
}
