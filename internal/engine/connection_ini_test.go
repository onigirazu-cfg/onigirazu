package engine

import (
	"os"
	"path/filepath"
	"strings"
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
	group := "[web:vars]\nlogin=templated\nslot=2\nansible_host=192.0.2.9\nansible_user=group\nansible_port=2201\nansible_password=group-pass\nansible_become_password=group-become\nansible_ssh_private_key_file=/group\n"
	fromGroup := types.Host{Address: "192.0.2.9", User: "group", Port: 2201, Password: "group-pass", BecomePassword: "group-become", KeyFile: "/group"}
	for line, change := range map[string]func(*types.Host){
		"node":                                           func(*types.Host) {},
		"node ansible_host=192.0.2.1":                    func(h *types.Host) { h.Address = "192.0.2.1" },
		"node ansible_user=own":                          func(h *types.Host) { h.User = "own" },
		"node onigirazu_user=own":                        func(h *types.Host) { h.User = "own" },
		"node ansible_user={{login}}":                    func(h *types.Host) { h.User = "templated" },
		"node ansible_user='own'":                        func(h *types.Host) { h.User = "own" },
		"node # ansible_user=own":                        func(*types.Host) {},
		"node ansible_port=220{{slot}}":                  func(h *types.Host) { h.Port = 2202 },
		"node label=\"No #1\" ansible_user=own":          func(h *types.Host) { h.User = "own" },
		"node label=\"19\\\" rack #2\" ansible_user=own": func(h *types.Host) { h.User = "own" },
		"node note=\"for #42 ansible_port=2202 ansible_user=own later\"": func(*types.Host) {},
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
			for name, value := range hosts[0].Vars {
				require.False(t, strings.Contains(name, "pass") && value == "own", "%s: %s among the variables", line, name)
			}
			got, err := e.resolveConnection(t.Context(), hosts[0], nil)
			require.NoError(t, err)
			want := fromGroup
			change(&want)
			require.Equal(t, want, types.Host{Address: got.Address, User: got.User, Port: got.Port, Password: got.Password, BecomePassword: got.BecomePassword, KeyFile: got.KeyFile}, "%s, hosts: %s", line, pattern)
		}
	}
}

// Files in host_vars win over the host line, and another file's entry of the
// host in another group does not change it.
func TestIniHostLineAndOtherSources(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "host_vars"), 0o700))
	for name, data := range map[string]string{
		"a.ini":              "[web]\nnode ansible_user=own ansible_port=2202 ansible_password=line-pass\nboss@brace:2203 ansible_password=pa{ss\n[web:vars]\nansible_user=group\nansible_port=2201\nansible_password=group-pass\n",
		"b.ini":              "[other]\nbrace ansible_user=other ansible_port=2204\n",
		"host_vars/node.yml": "ansible_ssh_port: 2205\nansible_user: rescue\nansible_password: rotated\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600))
	}
	log := logger.New(false)
	e, _, _, _, _, _ := createTestEngine()
	e.templateEngine = template.NewEngine()
	p := parser.NewEnhancedParser(nil, log)
	inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{filepath.Join(dir, "a.ini"), filepath.Join(dir, "b.ini")})
	require.NoError(t, err)
	m := inventory.NewManager(p, log, nil)
	require.NoError(t, m.SetInventory(inv))
	hosts, err := m.GetHosts("web")
	require.NoError(t, err)
	got := map[string]types.Host{}
	for _, h := range hosts {
		r, err := e.resolveConnection(t.Context(), h, nil)
		require.NoError(t, err)
		got[r.Name] = types.Host{User: r.User, Password: r.Password, Port: r.Port}
	}
	require.Equal(t, types.Host{User: "rescue", Password: "rotated", Port: 2205}, got["node"])
	require.Equal(t, types.Host{User: "other", Password: "pa{ss", Port: 2204}, got["brace"])
}

// A group's sudo password template sees the winning SSH password.
func TestIniHostLinePasswordInGroupTemplate(t *testing.T) {
	for alias, want := range map[string][]string{"ansible_password": {"group", "group"}, "ansible_ssh_password": {"own", "group"}} {
		path := filepath.Join(t.TempDir(), "hosts.ini")
		require.NoError(t, os.WriteFile(path, []byte("[web]\nnode "+alias+"=own\n[web:vars]\nansible_ssh_pass=group\nansible_become_password={{ansible_ssh_pass}}\n"), 0o600))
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
		got, err := e.resolveConnection(t.Context(), hosts[0], nil)
		require.NoError(t, err)
		require.Equal(t, want, []string{got.Password, got.BecomePassword})
		// ad hoc commands use the fields of the inventory host as they are
		require.Equal(t, want, []string{hosts[0].Password, hosts[0].BecomePassword})
	}
}

func TestIniHostLineVariablesAndTheirOrigin(t *testing.T) {
	t.Setenv("HOME", "/home/me")
	path := filepath.Join(t.TempDir(), "hosts.ini")
	require.NoError(t, os.WriteFile(path, []byte("[web]\nnode ansible_port=2202 ansible_password=own onigirazu_ssh_private_key_file=~/key # ansible_user=old\n[web:vars]\nansible_port=2201\nansible_user=group\nansible_password=group\nansible_ssh_private_key_file=/group\n"), 0o600))
	log := logger.New(false)
	p := parser.NewEnhancedParser(nil, log)
	loader := inventory.NewMultiSourceLoader(p, log, nil, 0)
	loader.TrackSources()
	inv, err := loader.LoadFromMultipleSources(t.Context(), []string{path})
	require.NoError(t, err)
	m := inventory.NewManager(p, log, nil)
	require.NoError(t, m.SetInventory(inv))
	hosts, err := m.GetHosts("web")
	require.NoError(t, err)
	vars := hosts[0].Vars
	require.Equal(t, []interface{}{"2202", "group", "/home/me/key", nil}, []interface{}{vars["ansible_port"], vars["ansible_user"], vars["ansible_ssh_private_key_file"], vars["ansible_password"]})
	entries, err := inventory.EffectiveProvenance(inv, "node", loader.Sources())
	require.NoError(t, err)
	from := map[string]string{}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name, "group_") {
			continue
		}
		from[entry.Name] = entry.From
		require.Equal(t, path, entry.Source, entry.Name)
	}
	require.Equal(t, map[string]string{"ansible_port": "host", "ansible_user": "group:web", "ansible_ssh_private_key_file": "host"}, from)
}

// "{#" in a password is not a comment, whatever source it comes from.
func TestPasswordWithCommentMarker(t *testing.T) {
	const pass, become = "a{#b#}c", "{#x"
	for name, data := range map[string]string{
		"hosts.yml":  "all:\n  hosts:\n    node: {ansible_password: '" + pass + "', ansible_become_password: '" + become + "'}\n",
		"group.yml":  "all:\n  vars: {ansible_password: '" + pass + "', ansible_become_password: '" + become + "'}\n  hosts:\n    node: {}\n",
		"native.yml": "all:\n  hosts:\n    node: {onigirazu_password: '" + pass + "', onigirazu_become_password: '" + become + "'}\n",
	} {
		path := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
		log := logger.New(false)
		e, _, _, _, _, _ := createTestEngine()
		e.templateEngine = template.NewEngine()
		p := parser.NewEnhancedParser(nil, log)
		inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{path})
		require.NoError(t, err)
		m := inventory.NewManager(p, log, nil)
		require.NoError(t, m.SetInventory(inv))
		hosts, err := m.GetHosts("all")
		require.NoError(t, err)
		got, err := e.resolveConnection(t.Context(), hosts[0], nil)
		require.NoError(t, err, name)
		require.Equal(t, []string{pass, become}, []string{got.Password, got.BecomePassword}, name)
		e.extraVars = map[string]interface{}{"ansible_password": "-e{#b#}", "onigirazu_password": "-e{#b#}"}
		got, err = e.resolveConnection(t.Context(), hosts[0], nil)
		require.NoError(t, err, name)
		require.Equal(t, "-e{#b#}", got.Password, name)
		// other settings render comments
		e.extraVars = map[string]interface{}{"ansible_port": "2222{# alternate port #}"}
		got, err = e.resolveConnection(t.Context(), hosts[0], nil)
		require.NoError(t, err, name)
		require.Equal(t, 2222, got.Port, name)
	}
}

func TestIniConnectionAliases(t *testing.T) {
	for _, tc := range []struct {
		line, group, user string
		port              int
	}{
		{"app:2222 ansible_user=a", "ansible_ssh_user=b", "b", 2201},
		{"app ansible_ssh_user=a", "ansible_user=b", "a", 2201},
		{"app onigirazu_user=a", "ansible_ssh_user=b", "a", 2201},
		{"deploy@app", "onigirazu_user=b", "deploy", 2201},
		{"deploy@app ansible_user=a", "tier=x", "a", 2201},
		{"deploy@app ansible_user=a", "ansible_ssh_user=b", "b", 2201},
		{"deploy@app ansible_ssh_user=a", "ansible_user=b", "a", 2201},
		{"app ansible_ssh_user=b\n[db]\ndeploy@app ansible_user=a\n[all:vars]\nz=1", "tier=x", "b", 2201},
		{"app\n[db]\ndeploy@app ansible_user=a", "tier=x", "a", 2201},
		{"app ansible_ssh_user=a\n[db]\ndeploy@app", "tier=x", "a", 2201},
		{"app ansible_user=a\n[db]\ndeploy@app", "tier=x", "deploy", 2201},
	} {
		path := filepath.Join(t.TempDir(), "hosts.ini")
		require.NoError(t, os.WriteFile(path, []byte("[web]\n"+tc.line+"\n[web:vars]\n"+tc.group+"\nansible_ssh_port=2201\n"), 0600))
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
		got, err := e.resolveConnection(t.Context(), hosts[0], nil)
		require.NoError(t, err)
		for _, h := range []types.Host{hosts[0], got} {
			require.Equal(t, tc.user, h.User, tc.line)
			require.Equal(t, tc.port, h.Port, tc.line)
		}
		e.extraVars = map[string]any{"ansible_user": "cli"}
		got, err = e.resolveConnection(t.Context(), hosts[0], nil)
		require.NoError(t, err)
		require.Equal(t, "cli", got.User)
	}
}

func TestIniProxyCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts.ini")
	const args = `-o ProxyCommand="ssh -W %h:%p bastion.example.com"`
	require.NoError(t, os.WriteFile(path, []byte("[web]\napp ansible_ssh_common_args='"+args+"'\n"), 0o600))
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
	got, err := e.resolveConnection(t.Context(), hosts[0], nil)
	require.NoError(t, err)
	require.Equal(t, args, got.SSHArgs)
}

func TestIniRangeGroupConnections(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts.ini")
	require.NoError(t, os.WriteFile(path, []byte(`[web]
web[1:3]
[web:vars]
ansible_user=deploy
[remote]
web[1:3]
[remote:vars]
ansible_port=2222
`), 0o600))
	log := logger.New(false)
	p := parser.NewEnhancedParser(nil, log)
	inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{path})
	require.NoError(t, err)
	m := inventory.NewManager(p, log, nil)
	require.NoError(t, m.SetInventory(inv))
	e, _, _, _, _, _ := createTestEngine()
	e.templateEngine = template.NewEngine()
	for _, group := range []string{"web", "remote"} {
		hosts, err := m.GetHosts(group)
		require.NoError(t, err)
		var names []string
		for _, h := range hosts {
			names = append(names, h.Name)
			got, err := e.resolveConnection(t.Context(), h, nil)
			require.NoError(t, err)
			require.Equal(t, "deploy", got.User)
			require.Equal(t, 2222, got.Port)
		}
		require.ElementsMatch(t, []string{"web1", "web2", "web3"}, names)
	}
}
