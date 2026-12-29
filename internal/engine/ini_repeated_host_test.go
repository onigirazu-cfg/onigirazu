package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/stretchr/testify/require"
)

// A host written in several groups of an INI file is one host.
func TestIniRepeatedHost(t *testing.T) {
	const full = "app ansible_host=192.0.2.1 ansible_user=deploy ansible_port=2201 ansible_password=secret tier=edge"
	for _, tc := range []struct {
		name, text, address, user, password string
		port                                int
		tier                                any
	}{
		{"bare later", "[web]\n" + full + "\n[db]\napp\n", "192.0.2.1", "deploy", "secret", 2201, "edge"},
		{"bare earlier", "[db]\napp\n[web]\n" + full + "\n", "192.0.2.1", "deploy", "secret", 2201, "edge"},
		{"bare with group variables", "[web]\n" + full + "\n[db]\napp # note\n[db:vars]\nansible_user=group\nansible_port=2299\n", "192.0.2.1", "deploy", "secret", 2201, "edge"},
		{"in all", "[all]\n" + full + "\n[web]\napp\n[db]\napp\n", "192.0.2.1", "deploy", "secret", 2201, "edge"},
		{"later wins", "[web]\n" + full + "\n[db]\napp ansible_user=ops tier=core\n", "192.0.2.1", "ops", "secret", 2201, "core"},
		{"user and port before the name", "[web]\n" + full + "\n[db]\nops@app:22\n", "192.0.2.1", "ops", "secret", 22, "edge"},
		{"open quote", "[web]\n" + full + " note=bob's\n[db]\napp ansible_user=ops # its owner\n", "192.0.2.1", "ops", "secret", 2201, "edge"},
		{"quote in the user", "[web]\n" + full + "\n[db]\no'connor@app ansible_host=192.0.2.2\n[db:vars]\nansible_host=192.0.2.9\n", "192.0.2.2", "o'connor", "secret", 2201, "edge"},
		{"first line has them", "[web]\nops@app:2202 ansible_host=192.0.2.1\n[db]\napp ansible_password=secret\n", "192.0.2.1", "ops", "secret", 2202, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hosts.ini")
			require.NoError(t, os.WriteFile(path, []byte(tc.text), 0o600))
			log := logger.New(false)
			p := parser.NewEnhancedParser(nil, log)
			inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{path})
			require.NoError(t, err)
			m := inventory.NewManager(p, log, nil)
			require.NoError(t, m.SetInventory(inv))
			e, _, _, _, _, _ := createTestEngine()
			e.templateEngine = template.NewEngine()
			for _, pattern := range []string{"web", "db", "all", "app"} {
				hosts, err := m.GetHosts(pattern)
				require.NoError(t, err)
				require.Len(t, hosts, 1)
				require.Equal(t, tc.tier, hosts[0].Vars["tier"], pattern)
				require.NotContains(t, hosts[0].Vars, "ansible_password", pattern)
				got, err := e.resolveConnection(t.Context(), hosts[0], nil)
				require.NoError(t, err)
				require.Equal(t, []any{tc.address, tc.user, tc.password, tc.port}, []any{got.Address, got.User, got.Password, got.Port}, pattern)
			}
		})
	}
}

func TestIniRepeatedHostTemplate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts.ini")
	require.NoError(t, os.WriteFile(path, []byte("[web]\napp ansible_user=deploy\n[db]\napp ansible_user={{login}}\n"), 0o600))
	inv, err := parser.NewEnhancedParser(nil, logger.New(false)).ParseInventory(t.Context(), path)
	require.NoError(t, err)
	for _, group := range []string{"web", "db"} {
		app := inv.Groups[group].Hosts["app"]
		require.Equal(t, "{{login}}", app.User)
		require.NotContains(t, app.HostLine, "ansible_user", "the replaced login must not come back")
	}
}

func TestIniIPv6HostsStayApart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts.ini")
	require.NoError(t, os.WriteFile(path, []byte("[east]\n2001:db8::1 ansible_host=2001:db8::1\n[west]\n2001:db8::2 ansible_host=2001:db8::2\n"), 0o600))
	inv, err := parser.NewEnhancedParser(nil, logger.New(false)).ParseInventory(t.Context(), path)
	require.NoError(t, err)
	for group, address := range map[string]string{"east": "2001:db8::1", "west": "2001:db8::2"} {
		require.Len(t, inv.Groups[group].Hosts, 1)
		for _, host := range inv.Groups[group].Hosts {
			require.Equal(t, address, host.Address)
		}
	}
}
