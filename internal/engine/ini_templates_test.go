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

// Templates on an INI host line are rendered for the connection.
func TestIniHostLineTemplates(t *testing.T) {
	for name, groupVars := range map[string]string{
		"alone":      "",
		"over group": "ansible_user=group\nansible_host=192.0.2.9\nansible_port=2209\nansible_password=group-secret\nansible_private_key_file=/keys/group\nansible_become_password=group-become\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hosts.ini")
			require.NoError(t, os.WriteFile(path, []byte(`[web]
app ansible_user="{{ login }}" ansible_host="192.0.2.{{ n }}" ansible_port="22{{ n }}" ansible_password="{{ word }}-x" ansible_private_key_file="/keys/{{ login }}" ansible_become_password="{{ word }}-y" login=deploy n=17
[web:vars]
word=secret
`+groupVars), 0o600))
			log := logger.New(false)
			p := parser.NewEnhancedParser(nil, log)
			inv, err := p.ParseInventory(t.Context(), path)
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
			for _, h := range []struct{ user, address, password, key, become string }{
				{hosts[0].User, hosts[0].Address, hosts[0].Password, hosts[0].KeyFile, hosts[0].BecomePassword},
				{got.User, got.Address, got.Password, got.KeyFile, got.BecomePassword},
			} {
				require.Equal(t, "deploy", h.user)
				require.Equal(t, "192.0.2.17", h.address)
				require.Equal(t, "secret-x", h.password)
				require.Equal(t, "/keys/deploy", h.key)
				require.Equal(t, "secret-y", h.become)
			}
			require.Equal(t, 2217, got.Port)
			require.NotContains(t, hosts[0].Vars, "ansible_password")
			require.NotContains(t, hosts[0].Vars, "ansible_become_password")
		})
	}
}

// The strongest name decides, and variables of the play are known.
func TestIniHostLineTemplateNames(t *testing.T) {
	for text, want := range map[string]types.Host{
		"[web]\napp onigirazu_port=2201\n[db]\napp ansible_port='{{ slot }}' slot=2202\n":    {Address: "app", Port: 2201},
		"[web]\napp onigirazu_host='{{ endpoint }}'\n[web:vars]\nonigirazu_host=192.0.2.9\n": {Address: "192.0.2.10", Port: 22},
		"[web]\n'{{ login }}@app'\n[web:vars]\nansible_user=group\n":                         {Address: "app", Port: 22, User: "ops"},
		"[web]\napp ansible_ssh_port='2202 '\n":                                              {Address: "app", Port: 2202},
		"[web]\napp ansible_port='{{ \"2202 \" }}'\n[web:vars]\nansible_port=2209\n":         {Address: "app", Port: 2202},
		"[web]\napp onigirazu_user='{{ ansible_user }}'\n[web:vars]\nansible_user=group\n":   {Address: "app", Port: 22, User: "group"},
		"[web]\napp onigirazu_port='2202 ' ansible_port='{{ slot }}' slot=2201\n":            {Address: "app", Port: 2202},
		"[web]\ndeploy@app ansible_host={{endpoint}}\n":                                      {Address: "192.0.2.10", Port: 22, User: "deploy"},
		"[web]\ndeploy@app ansible_user='{{ login }}'\n":                                     {Address: "app", Port: 22, User: "ops"},
	} {
		path := filepath.Join(t.TempDir(), "hosts.ini")
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
		log := logger.New(false)
		p := parser.NewEnhancedParser(nil, log)
		inv, err := p.ParseInventory(t.Context(), path)
		require.NoError(t, err)
		m := inventory.NewManager(p, log, nil)
		require.NoError(t, m.SetInventory(inv))
		hosts, err := m.GetHosts("web")
		require.NoError(t, err)
		e, _, _, _, _, _ := createTestEngine()
		e.templateEngine = template.NewEngine()
		got, err := e.resolveConnection(t.Context(), hosts[0], map[string]interface{}{"endpoint": "192.0.2.10", "login": "ops"})
		require.NoError(t, err, text)
		require.Equal(t, want, types.Host{Address: got.Address, Port: got.Port, User: got.User}, text)
	}
}
