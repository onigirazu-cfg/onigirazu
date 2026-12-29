package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// Names of one connection setting next to other definitions of the host.
func TestConnectionNamesOfOneHost(t *testing.T) {
	yaml := func(group, password string) string {
		return "all: {children: {" + group + ": {hosts: {app: {onigirazu_password: " + password + "}}}}}\n"
	}
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  types.Host
		vars  map[string]any // as tasks see them
	}{
		{"text in quotes", map[string]string{"a.ini": "[web]\napp ansible_host=192.0.2.1 note=\"use ansible_ssh_host=192.0.2.9 here\"\n"},
			types.Host{Address: "192.0.2.1", Port: 22}, nil},
		{"plain group names", map[string]string{"a.ini": "[web]\ndeploy@app:2222 ansible_host=192.0.2.1\n[web:vars]\nuser=backup\nport=2200\naddress=192.0.2.9\n"},
			types.Host{Address: "192.0.2.1", User: "deploy", Port: 2222}, nil},
		{"login by name in a later file", map[string]string{"a.ini": "[web]\ndeploy@app\n", "b.ini": "[db]\napp ansible_ssh_user=ops\n"},
			types.Host{Address: "app", User: "ops", Port: 22}, nil},
		{"weaker name on the line", map[string]string{"a.ini": "[web]\napp ansible_ssh_user=primary ansible_user=backup\n[web:vars]\nansible_user=group\n"},
			types.Host{Address: "app", User: "primary", Port: 22}, map[string]any{"ansible_user": "backup", "ansible_ssh_user": "primary"}},
		{"login in host_vars", map[string]string{"a.ini": "[web]\ndeploy@app\n[web:vars]\nansible_user=group\n", "host_vars/app.yml": "ansible_user: ops\n"},
			types.Host{Address: "app", User: "ops", Port: 22}, nil},
		{"stronger group login over host_vars", map[string]string{"a.ini": "[web]\ndeploy@app\n[web:vars]\nansible_ssh_user=group\n", "host_vars/app.yml": "ansible_user: ops\n"},
			types.Host{Address: "app", User: "group", Port: 22}, nil},
		{"password in a later file", map[string]string{"a.yml": yaml("web", "original"), "b.yml": yaml("db", "rotated")},
			types.Host{Address: "app", Password: "rotated"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, text := range tc.files {
				require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
			}
			paths, err := filepath.Glob(filepath.Join(dir, "*.*"))
			require.NoError(t, err)
			log := logger.New(false)
			p := parser.NewEnhancedParser(nil, log)
			inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), paths)
			require.NoError(t, err)
			m := inventory.NewManager(p, log, nil)
			require.NoError(t, m.SetInventory(inv))
			hosts, err := m.GetHosts("web")
			require.NoError(t, err)
			require.Len(t, hosts, 1)
			e, _, _, _, _, _ := createTestEngine()
			e.templateEngine = template.NewEngine()
			got, err := e.resolveConnection(t.Context(), hosts[0], nil)
			require.NoError(t, err)
			if tc.want.Port == 0 {
				tc.want.Port = got.Port
			}
			for _, h := range []types.Host{hosts[0], got} {
				require.Equal(t, tc.want, types.Host{Address: h.Address, User: h.User, Password: h.Password, Port: h.Port})
			}
			for name, value := range tc.vars {
				require.Equal(t, value, e.hostVariables(&hosts[0], nil)[name], name)
			}
		})
	}
}

// set_fact ansible_user changes the login of the next play, also of deploy@app
// in a group with a default.
func TestLoginFactOverHostName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.ini")
	require.NoError(t, os.WriteFile(path, []byte("[web]\ndeploy@app\n[web:vars]\nansible_user=group\n"), 0o600))
	log := logger.New(false)
	p := parser.NewEnhancedParser(nil, log)
	inv, err := p.ParseInventory(t.Context(), path)
	require.NoError(t, err)
	m := inventory.NewManager(p, log, nil)
	require.NoError(t, m.SetInventory(inv))
	hosts, err := m.GetHosts("web")
	require.NoError(t, err)
	e, _, _, _, _, _ := createTestEngine()
	for _, tc := range []struct {
		vars map[string]any
		want string
	}{{nil, "deploy"}, {map[string]any{"ansible_user": "ops"}, "ops"}} {
		h := hosts[0]
		h.Vars = map[string]any{}
		for k, v := range hosts[0].Vars {
			h.Vars[k] = v
		}
		for k, v := range tc.vars {
			h.Vars[k] = v
		}
		got, err := e.resolveConnection(t.Context(), h, nil)
		require.NoError(t, err)
		require.Equal(t, tc.want, got.User)
	}
}
