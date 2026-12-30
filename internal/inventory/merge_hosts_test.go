package inventory

import (
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadMergedHosts(t *testing.T, ext, first, second string) (*types.Inventory, *Manager, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	a, b := "first."+ext, "second."+ext
	writeFiles(t, dir, map[string]string{a: first, b: second})
	p := parser.NewEnhancedParser(nil, &mockLogger{})
	loader := NewMultiSourceLoader(p, &mockLogger{}, newMockCache(), 0).TrackSources()
	inv, err := loader.LoadFromMultipleSources(t.Context(), []string{filepath.Join(dir, a), filepath.Join(dir, b)})
	require.NoError(t, err)
	entries, err := EffectiveProvenance(inv, "app", loader.Sources())
	require.NoError(t, err)
	files := map[string]string{}
	for _, entry := range entries {
		files[entry.Name] = filepath.Base(entry.Source)
	}
	m := setupTestManager(t)
	require.NoError(t, m.SetInventory(inv))
	return inv, m, files
}

func TestMergeGroupMembership(t *testing.T) {
	for _, tc := range []struct {
		name, ext, first, second, group string
		varsOnly, children              bool
	}{
		{"hosts", "ini", "[web]\napp", "[web]\nother", "web", false, false},
		{"ungrouped", "yml", "all: {hosts: {app: {}}}", "all: {hosts: {other: {}}}", "ungrouped", false, false},
		{"all", "ini", "[all]\napp", "[all]\nother", "all", false, false},
		{"vars", "ini", "[web]\napp", "[web:vars]\ntier=edge", "web", true, false},
		{"native vars", "yml", "groups: {web: {hosts: {app: {}}}}", "groups: {web: {vars: {tier: edge}}}", "web", true, false},
		{"children", "ini", "[web:children]\na\nb\n[a]\napp\n[b]", "[web:children]\nb\nc\n[b]\n[c]\nother", "web", false, true},
		{"parent of a later host", "ini", "[web:children]\na\n[a]\napp", "[a]\nother", "web", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inv, m, files := loadMergedHosts(t, tc.ext, tc.first, tc.second)
			hosts, err := m.GetHosts(tc.group)
			require.NoError(t, err)
			if tc.varsOnly {
				require.Len(t, hosts, 1)
				assert.Equal(t, "app", hosts[0].Name)
				assert.Equal(t, "edge", hosts[0].Vars["tier"])
				assert.Equal(t, "second."+tc.ext, files["tier"])
				return
			}
			if tc.children {
				assert.Equal(t, []string{"b", "c", "a"}, inv.Groups[tc.group].Children)
			}
			require.Len(t, hosts, 2)
			assert.ElementsMatch(t, []string{"app", "other"}, []string{hosts[0].Name, hosts[1].Name})
		})
	}
}

func TestInventoryGroupGraph(t *testing.T) {
	const web = "web: {hosts: {app: {}}}"
	const alpha = "alpha: {children: [beta]}"
	const beta = "beta: {children: [alpha], hosts: {app: {}}}"
	for _, tc := range []struct {
		name, first, second string
		cycle               bool
	}{
		{"empty", web + ", pending: ", "", false},
		{"merged empty", web, "pending: ", false},
		{"unknown child replaced", web + ", pending: {children: [missing]}", "pending: {children: []}", false},
		{"cycle", alpha + ", " + beta, "", true},
		{"merged cycle", alpha + ", beta: {}", "alpha: {}, " + beta, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			paths := []string{filepath.Join(dir, "a.yml")}
			writeFiles(t, dir, map[string]string{"a.yml": "groups: {" + tc.first + "}"})
			if tc.second != "" {
				writeFiles(t, dir, map[string]string{"b.yml": "groups: {" + tc.second + "}"})
				paths = append(paths, filepath.Join(dir, "b.yml"))
			}
			log := &mockLogger{}
			p := parser.NewEnhancedParser(nil, log)
			inv, err := NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), paths)
			require.NoError(t, err)
			m := NewManager(p, log, nil)
			err = m.SetInventory(inv)
			if !tc.cycle {
				require.NoError(t, err)
				require.NotNil(t, inv.Groups["pending"])
				assert.Empty(t, inv.Groups["pending"].Hosts)
				assert.True(t, m.IsHostInGroup("app", "web"))
				return
			}
			require.ErrorContains(t, err, "cycle")
			assert.ErrorContains(t, err, "alpha")
			assert.ErrorContains(t, err, "beta")
			m.SetLenient(true)
			before := log.warnCalls
			require.NoError(t, m.SetInventory(inv))
			assert.Greater(t, log.warnCalls, before)
			hosts, err := m.GetAllHostsInGroup("beta")
			require.NoError(t, err)
			assert.Equal(t, []string{"app"}, hosts)
		})
	}
}

func TestMergeUngrouped(t *testing.T) {
	_, m, _ := loadMergedHosts(t, "yml", "all: {hosts: {app: {}}}",
		"all: {hosts: {other: {}}, children: {web: {hosts: {app: {}}}}}")
	assert.True(t, m.IsHostInGroup("app", "web"))
	assert.False(t, m.IsHostInGroup("app", "ungrouped"))
	assert.True(t, m.IsHostInGroup("other", "ungrouped"))
}

// A host kept from the earlier source must not bring back an old address or login.
func TestMergeKeptHostConnection(t *testing.T) {
	const first = "groups: {blue: {hosts: {app: {address: 192.0.2.1, user: first}}}}"
	for _, tc := range []struct{ name, second, address, user string }{
		{"not mentioned", "groups: {blue: {hosts: {other: {}}}}", "192.0.2.1", "first"},
		{"listed again", "groups: {blue: {hosts: {app: {address: 192.0.2.3}}}}", "192.0.2.3", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, m, _ := loadMergedHosts(t, "yml", first, tc.second)
			for _, group := range []string{"blue", "all"} {
				hosts, err := m.GetHosts(group)
				require.NoError(t, err)
				found := false
				for _, h := range hosts {
					if h.Name == "app" {
						found = true
						assert.Equal(t, tc.address, h.Address, group)
						assert.Equal(t, tc.user, h.User, group)
					}
				}
				assert.True(t, found, group)
			}
		})
	}
}

// The same key in different groups may stand for different machines.
func TestMergeKeepsKeysOfOtherGroups(t *testing.T) {
	_, m, _ := loadMergedHosts(t, "yml",
		"groups: {blue: {hosts: {app: {name: blue.example.com, address: 192.0.2.1}}}}",
		"groups: {blue: {hosts: {}}, green: {hosts: {app: {name: green.example.com, address: 192.0.2.2}}}}")
	for group, address := range map[string]string{"blue": "192.0.2.1", "green": "192.0.2.2"} {
		hosts, err := m.GetHosts(group)
		require.NoError(t, err)
		require.Len(t, hosts, 1)
		assert.Equal(t, group+".example.com", hosts[0].Name)
		assert.Equal(t, address, hosts[0].Address)
	}
}

// Where the later source or another group has an entry of the host, a kept one
// changes nothing.
func TestMergeKeptHostComesLast(t *testing.T) {
	for _, tc := range []struct {
		name, ext string
		sources   []string
		want      map[string]string // group: address
	}{
		{"moved", "yml", []string{"groups: {blue: {hosts: {app: {address: 192.0.2.1}}}}", "groups: {blue: {hosts: {other: {}}}, green: {hosts: {app: {address: 192.0.2.2}}}}"},
			map[string]string{"blue": "192.0.2.1", "green": "192.0.2.2", "all": "192.0.2.2", "app": "192.0.2.2"}},
		{"later update", "yml", []string{"groups: {alpha: {hosts: {app: {address: 192.0.2.1}}}, beta: {hosts: {app: {address: 192.0.2.2}}}}", "groups: {alpha: {hosts: {other: {}}}}", "groups: {beta: {hosts: {app: {address: 192.0.2.3}}}}"},
			map[string]string{"alpha": "192.0.2.1", "beta": "192.0.2.3", "all": "192.0.2.3"}},
		{"variables", "yml", []string{"groups: {beta: {hosts: {app: {vars: {ansible_host: 192.0.2.1}}}}, gamma: {hosts: {app: {port: 2222}}}, zeta: {hosts: {app: {vars: {ansible_host: 192.0.2.2}}}}, zz: {hosts: {app: {vars: {ansible_host: 192.0.2.3}}}}}", "groups: {zz: {hosts: {}}}"},
			map[string]string{"gamma": "192.0.2.2", "zz": "192.0.2.3"}},
		{"children", "ini", []string{"[parent:children]\nalpha\n[alpha]\napp ansible_host=192.0.2.1\n", "[parent:children]\nbeta\n[beta]\napp ansible_host=192.0.2.2\n"},
			map[string]string{"parent": "192.0.2.2"}},
		{"parent", "yml", []string{"groups: {parent: {children: [kid], hosts: {app: {address: 192.0.2.1}}}, kid: {}}", "groups: {parent: {hosts: {other: {}}}, kid: {hosts: {app: {address: 192.0.2.2}}}}"},
			map[string]string{"parent": "192.0.2.2"}},
		{"kept child", "ini", []string{"[alpha:children]\nzeta\n[zeta]\napp ansible_host=192.0.2.1\n", "[alpha:children]\nempty\n[empty]\n[beta]\napp ansible_host=192.0.2.2\n"},
			map[string]string{"all": "192.0.2.2", "alpha": "192.0.2.2"}},
		{"bare in a kept child", "yml", []string{"groups: {root: {children: [middle, zeta]}, middle: {children: [bare]}, bare: {hosts: {app: }}, alpha: {hosts: {app: {address: 192.0.2.1}}}, zeta: {}}", "groups: {zeta: {hosts: {app: {address: 192.0.2.2}}}}", "groups: {middle: {children: []}}"},
			map[string]string{"root": "192.0.2.2", "middle": "192.0.2.1"}},
		{"listed again", "yml", []string{"groups: {parent: {hosts: {app: }}, alpha: {hosts: {app: {address: 192.0.2.1}}}}", "groups: {parent: {hosts: {}}}", "groups: {parent: {hosts: {app: }, children: [zeta]}, zeta: {hosts: {app: {address: 192.0.2.2}}}}"},
			map[string]string{"parent": "192.0.2.1"}},
		{"bare in a child", "yml", []string{"groups: {parent: {children: [kid], hosts: {app: {address: 192.0.2.1}}}, kid: {}}", "groups: {parent: {hosts: {other: {}}}, kid: {hosts: {app: }}}"},
			map[string]string{"parent": "192.0.2.1", "kid": "192.0.2.1"}},
		{"ungrouped", "ini", []string{"app ansible_host=192.0.2.1\n", "[zeta]\napp ansible_host=192.0.2.2\n"},
			map[string]string{"all": "192.0.2.2", "zeta": "192.0.2.2"}},
		{"without settings", "yml", []string{"groups: {blue: {hosts: {app: }}, green: {hosts: {app: {address: 192.0.2.2}}}}", "groups: {blue: {hosts: {other: {}}}}"},
			map[string]string{"blue": "192.0.2.2", "all": "192.0.2.2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			var paths []string
			for i, source := range tc.sources {
				name := string(rune('a'+i)) + "." + tc.ext
				writeFiles(t, dir, map[string]string{name: source})
				paths = append(paths, filepath.Join(dir, name))
			}
			log := &mockLogger{}
			p := parser.NewEnhancedParser(nil, log)
			loader := NewMultiSourceLoader(p, log, nil, 0)
			inv, err := loader.LoadFromMultipleSources(t.Context(), paths)
			require.NoError(t, err)
			m := NewManager(p, log, nil)
			require.NoError(t, m.SetInventory(inv))
			for pattern, address := range tc.want {
				hosts, err := m.GetHosts(pattern)
				require.NoError(t, err)
				found := false
				for _, h := range hosts {
					if h.Name == "app" {
						found = true
						assert.Equal(t, address, h.Address, pattern)
					}
				}
				assert.True(t, found, pattern)
			}
		})
	}
}

// add_host copies the entry in use, and a kept host does not take the address
// that another group's variables give it.
func TestMergeKeptHostAtRuntime(t *testing.T) {
	for range 20 {
		_, m, _ := loadMergedHosts(t, "yml",
			"groups: {blue: {hosts: {app: {address: 192.0.2.1, user: first}}}}",
			"groups: {blue: {hosts: {}}, green: {hosts: {app: {user: second, vars: {onigirazu_host: 192.0.2.2}}}}}")
		hosts, err := m.GetHosts("blue")
		require.NoError(t, err)
		require.Len(t, hosts, 1)
		assert.Equal(t, "first", hosts[0].User)
		assert.NotContains(t, hosts[0].Vars, "onigirazu_host")
		require.NoError(t, m.AddHost("app", nil, []string{"stage", "blue"}))
		for group, user := range map[string]string{"stage": "second", "blue": "second"} {
			hosts, err := m.GetHosts(group)
			require.NoError(t, err)
			require.Len(t, hosts, 1)
			assert.Equal(t, user, hosts[0].User, group)
		}
	}
}

func TestJoinedHostSources(t *testing.T) {
	inv, _, files := loadMergedHosts(t, "ini",
		"[web]\napp ansible_user=ops tier=edge zone=a\n",
		"[db]\napp zone=b ansible_port=2201\n[db:vars]\nansible_user=group\nansible_port=22\n")
	assert.Equal(t, "first.ini", files["tier"])
	assert.Equal(t, "second.ini", files["zone"])
	assert.Equal(t, "first.ini", files["ansible_user"])
	assert.Equal(t, "second.ini", files["ansible_port"])
	for _, group := range []string{"web", "db"} {
		vars := inv.Groups[group].Hosts["app"].Vars
		assert.Equal(t, []any{"edge", "b"}, []any{vars["tier"], vars["zone"]}, "%s: %v", group, vars)
	}
}

// a range of Ansible YAML gives a port only to the hosts it lists first
func TestYamlRangePortOfKnownHost(t *testing.T) {
	inv, _, _ := loadMergedHosts(t, "yml",
		`all: {children: {web: {hosts: {app: {}, "s[1:2]:2201": {}}}, zed: {hosts: {"s[1:2]:2202": {}}}}}`,
		`all: {children: {web: {hosts: {"s[1:3]:2203": {}}}}}`)
	ports := map[string]int{}
	for _, h := range inv.Hosts {
		ports[h.Name] = h.Port
	}
	assert.Equal(t, map[string]int{"app": 0, "s1": 2201, "s2": 2201, "s3": 2203}, ports)
}

func TestJoinedHostSourceOfWeakerName(t *testing.T) {
	for range 20 {
		_, _, files := loadMergedHosts(t, "ini",
			"[web]\napp onigirazu_ssh_private_key_file=/keys/first\n",
			"[db]\napp ansible_ssh_private_key_file=/keys/second\n[db:vars]\nansible_private_key_file=/keys/group\n")
		require.Equal(t, "second.ini", files["ansible_private_key_file"])
	}
}

func TestNativeGroupInAnotherFile(t *testing.T) {
	for _, tc := range []struct{ ext, hosts, groups string }{
		{"yml", "hosts: [{name: app, address: 192.0.2.1, vars: {tier: edge}}]", "groups: {web: {hosts: {app: {}}}}"},
		{"json", `{"hosts":[{"name":"app","address":"192.0.2.1","vars":{"tier":"edge"}}]}`, `{"groups":{"web":{"hosts":{"app":null}}}}`},
		{"toml", "[hosts.app]\naddress = '192.0.2.1'\n[hosts.app.vars]\ntier = 'edge'", "[groups.web]\nhosts = ['app']"},
	} {
		t.Run(tc.ext, func(t *testing.T) {
			for _, order := range [][3]string{{tc.hosts, tc.groups, "first"}, {tc.groups, tc.hosts, "second"}} {
				inv, m, files := loadMergedHosts(t, tc.ext, order[0], order[1])
				hosts, err := m.GetHosts("web")
				require.NoError(t, err)
				require.Len(t, hosts, 1)
				require.Equal(t, "192.0.2.1", hosts[0].Address)
				require.Equal(t, "edge", hosts[0].Vars["tier"])
				require.Equal(t, order[2]+"."+tc.ext, files["tier"])
				inv.Groups["web"].Hosts["app"].Vars["tier"] = "changed"
				require.Equal(t, "edge", inv.Hosts[0].Vars["tier"])
			}
		})
	}
}

func TestUndefinedTOMLHost(t *testing.T) {
	m := loadFiles(t, [2]string{"web.toml", "[groups.web]\nhosts = ['app']"})
	hosts, err := m.GetHosts("web")
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	require.Equal(t, "app", hosts[0].Address)
}

func TestNativeGroupSettingsStayLocal(t *testing.T) {
	for _, entry := range []string{"user: deploy", "port: 2201", "vars: {tier: local}"} {
		m := loadFiles(t, [2]string{"a.yml", "hosts: [{name: app, address: 192.0.2.1}]"},
			[2]string{"b.yml", "groups: {web: {hosts: {app: {" + entry + "}}}}"})
		require.Equal(t, "app", m.inventory.Groups["web"].Hosts["app"].Address, entry)
	}
}

func TestKeptTOMLHost(t *testing.T) {
	inv, _, files := loadMergedHosts(t, "toml", "[groups.web]\nhosts = ['app']",
		"[hosts.app]\naddress = '192.0.2.1'\nvars = {tier = 'edge'}\n[groups.web]\nhosts = ['other']")
	entry := inv.Groups["web"].Hosts["app"]
	require.NotNil(t, entry)
	require.True(t, entry.Kept)
	require.Equal(t, "192.0.2.1", entry.Address)
	require.Equal(t, "second.toml", files["tier"])
}

func TestBareEntryKeepsTheDefinition(t *testing.T) {
	native := [2]string{"a.yml", "groups: {web: {hosts: {app: {name: edge.example.com, address: 192.0.2.1, vars: {tier: edge}}}}}"}
	name := [2]string{"b.toml", "[groups.web]\nhosts = ['app']"}
	for _, files := range [][][2]string{{native, name}, {name, native}} {
		hosts, err := loadFiles(t, files...).GetHosts("web")
		require.NoError(t, err)
		require.Len(t, hosts, 1)
		require.Equal(t, "192.0.2.1", hosts[0].Address)
		require.Equal(t, "edge", hosts[0].Vars["tier"])
	}
	// the settings of the INI files are still joined
	m := loadFiles(t, [2]string{"a.ini", "[web]\napp:2201\n"}, [2]string{"b.ini", "[web]\napp:2202 ansible_user=deploy\n"},
		[2]string{"c.toml", "[groups.extra]\nhosts = ['app']"})
	for _, group := range []string{"web", "extra"} {
		hosts, err := m.GetHosts(group)
		require.NoError(t, err)
		require.Len(t, hosts, 1)
		require.Equal(t, 2201, hosts[0].Port, group)
		require.Equal(t, "deploy", hosts[0].User, group)
	}
	m = loadFiles(t, [2]string{"a.yml", "hosts: [{name: app, port: 2201}]"}, [2]string{"b.yml", "groups: {web: {hosts: {app: {port: 22}}}}"})
	hosts, err := m.GetHosts("web")
	require.NoError(t, err)
	require.Equal(t, 22, hosts[0].Port, "a port of its own")
}

func TestTOMLNamesWithoutDefinition(t *testing.T) {
	dir, log := t.TempDir(), logger.New(false)
	writeFiles(t, dir, map[string]string{"a.toml": "[groups.web]\nhosts = ['app']", "b.toml": "[groups.web]\nhosts = ['other']",
		"host_vars/app.yml": "tier: edge\n"})
	p := parser.NewEnhancedParser(nil, log)
	inv, err := NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{filepath.Join(dir, "a.toml"), filepath.Join(dir, "b.toml")})
	require.NoError(t, err)
	m := NewManager(p, log, nil)
	require.NoError(t, m.SetInventory(inv))
	hosts, err := m.GetHosts("web")
	require.NoError(t, err)
	require.Len(t, hosts, 2)
	for _, h := range hosts {
		require.Equal(t, h.Name, h.Address)
		if h.Name == "app" {
			require.Equal(t, "edge", h.Vars["tier"])
		}
	}
}

func TestBareEntryRegressions(t *testing.T) {
	for name, tc := range map[string]struct {
		files   [][2]string
		group   string
		address string
		port    int
	}{
		"port of the group": {[][2]string{{"a.yml", "groups: {web: {hosts: {app: {}}, vars: {port: 2201}}}"}}, "web", "app", 2201},
		"entry of another group before the list": {[][2]string{{"a.yml", "groups: {web: {hosts: {app: null}}}"},
			{"b.yml", "hosts: [{name: app, address: 192.0.2.1}]\ngroups: {backend: {hosts: {app: {address: 192.0.2.2}}}}"}}, "web", "192.0.2.2", 22},
		"INI entry stays": {[][2]string{{"a.ini", "[web]\napp ansible_host=192.0.2.1\n"}, {"b.yml", "hosts: [{name: app, address: 192.0.2.2}]"},
			{"c.toml", "[groups.web]\nhosts = ['app']"}}, "web", "192.0.2.1", 22},
		"entry under another key": {[][2]string{{"a.yml", "groups: {z: {hosts: {alias: {name: app, address: 192.0.2.1}}}}"},
			{"b.toml", "[groups.a]\nhosts = ['app']"}}, "all", "192.0.2.1", 22},
		"later file defines the host again": {[][2]string{{"a.yml", "groups: {web: {hosts: {app: {address: 192.0.2.1, port: 2201}}}}"},
			{"b.yml", "hosts: [{name: app}]\ngroups: {web: {hosts: {app: {}}, vars: {address: 192.0.2.2, port: 2222}}}"}}, "web", "192.0.2.2", 2222},
		"later file lists another member": {[][2]string{{"a.yml", "groups: {web: {hosts: {app: null}}, backend: {hosts: {app: {address: 192.0.2.2}}}}"},
			{"b.yml", "hosts: [{name: app, address: 192.0.2.1}]\ngroups: {web: {hosts: {other: {}}}}"}}, "web:&backend", "192.0.2.2", 22},
		"same name under another key":       {[][2]string{{"a.yml", "groups: {web: {hosts: {app: {}}}, vpn: {hosts: {private: {name: app, address: 192.0.2.3}}}}"}}, "web", "app", 22},
		"port of the group for a TOML host": {[][2]string{{"a.toml", "[hosts.app]"}, {"b.yml", "groups: {web: {hosts: {app: {}}, vars: {port: 2201}}}"}}, "web", "app", 2201},
		"later file has only the address":   {[][2]string{{"a.yml", "groups: {web: {hosts: {app: {address: 192.0.2.1}}}}"}, {"b.yml", "hosts: [{address: app}]\ngroups: {web: {hosts: {app: {}}}}"}}, "web", "app", 22},
		"later file defines the host in another group": {[][2]string{{"a.yml", "groups: {web: {hosts: {app: {address: 192.0.2.1}}}}"},
			{"b.yml", "groups: {web: {hosts: {app: null}}, backend: {hosts: {app: {address: 192.0.2.2}}}}"}}, "web", "192.0.2.2", 22},
		"variables of a parent in a later file": {[][2]string{{"a.yml", "groups: {site: {children: [web]}, web: {hosts: {app: {}}}, settings: {hosts: {app: {vars: {ansible_host: 192.0.2.1}}}}}"},
			{"b.yml", "site: {vars: {region: east}}"}}, "site", "192.0.2.1", 22},
		"group variables in a later file": {[][2]string{{"a.yml", "groups: {site: {children: [web], hosts: {app: {address: 192.0.2.1}}}, web: {hosts: {app: {address: 192.0.2.2}}}}"},
			{"b.yml", "site: {vars: {tier: edge}}"}}, "site", "192.0.2.1", 22},
	} {
		t.Run(name, func(t *testing.T) {
			hosts, err := loadFiles(t, tc.files...).GetHosts(tc.group)
			require.NoError(t, err)
			require.Len(t, hosts, 1)
			require.Equal(t, tc.address, hosts[0].Address)
			require.Equal(t, tc.port, hosts[0].Port)
		})
	}
}

func TestLaterPortBeatsTheGroup(t *testing.T) {
	for _, files := range [][][2]string{
		{{"a.toml", "[hosts.app]"}, {"b.toml", "[hosts.app]\nport = 2222\n[groups.web]\nhosts = ['app']\n[groups.web.vars]\nport = 2201"}},
		{{"a.yml", "hosts: [{name: app}]"}, {"b.yml", "hosts: [{name: app, port: 2222}]\ngroups: {all: {vars: {port: 2201}}}"}},
	} {
		hosts, err := loadFiles(t, files...).GetHosts("app")
		require.NoError(t, err)
		require.Len(t, hosts, 1)
		require.Equal(t, 2222, hosts[0].Port)
	}
}

func TestGroupPortDefaults(t *testing.T) {
	for _, tt := range []struct {
		file, content string
		want          int
	}{
		{"a.ini", "[web]\nexample.com\n[web:vars]\nport=2201\n", 22},
		{"a.ini", "[web]\nexample.com\n[web:vars]\nansible_port=2201\n", 2201},
		{"a.ini", "[web]\nexample.com:22\n[web:vars]\nansible_port=2201\n", 22},
		{"a.yml", "groups: {web: {hosts: {example.com: {}}, vars: {port: 2201}}}", 2201},
		{"a.yml", "groups: {web: {hosts: {example.com: {port: 22}}, vars: {port: 2201}}}", 22},
	} {
		hosts, err := loadFiles(t, [2]string{tt.file, tt.content}).GetHosts("web")
		require.NoError(t, err)
		require.Equal(t, tt.want, hosts[0].Port, tt.content)
	}
}

func TestJoinedExplicitPort(t *testing.T) {
	for _, files := range [][][2]string{
		{{"a.ini", "[web]\nexample.com:22\n"}, {"b.ini", "[web]\nexample.com\n"}},
		{{"a.yml", "hosts: [{name: example.com, port: 22}]"}, {"b.ini", "[web]\nexample.com\n"}},
		{{"a.toml", "[hosts.'example.com']\nport = 22"}, {"b.toml", "[hosts.'example.com']"}},
		{{"a.yml", "hosts: [{name: example.com, port: 22}]"}, {"b.yml", "hosts: [{name: example.com}]"}},
	} {
		hosts, err := loadFiles(t, files...).GetHosts("all")
		require.NoError(t, err)
		require.Equal(t, 22, hosts[0].Port)
		require.Equal(t, 22, hosts[0].Vars["_original_port"], files)
	}
	hosts, err := loadFiles(t, [2]string{"a.ini", "[web]\nexample.com\n"}, [2]string{"b.yml", "all: {children: {web: {hosts: {example.com: {}}, vars: {port: 2201}}}}"}).GetHosts("web")
	require.NoError(t, err)
	require.Equal(t, 2201, hosts[0].Port)
}
