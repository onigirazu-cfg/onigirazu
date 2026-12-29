package inventory

import (
	"path/filepath"
	"testing"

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
				assert.Equal(t, []string{"a", "b", "c"}, inv.Groups[tc.group].Children)
			}
			require.Len(t, hosts, 2)
			assert.ElementsMatch(t, []string{"app", "other"}, []string{hosts[0].Name, hosts[1].Name})
		})
	}
}

func TestMergeHostSettings(t *testing.T) {
	const ini = "[alpha]\napp ansible_host=192.0.2.1 ansible_port=2202 ansible_user=deploy ansible_password=dummy ansible_ssh_private_key_file=key keep=old shared=old\n[alpha:vars]\nansible_port=2222\nansible_user=group"
	const yaml = `all:
  children:
    alpha:
      hosts:
        app: {ansible_host: 192.0.2.1, ansible_port: 2202, ansible_user: deploy, ansible_password: dummy, ansible_ssh_private_key_file: key, keep: old, shared: old}
`
	for _, tc := range []struct {
		name, ext, first, second, user string
		port                           int
		cross                          bool
	}{
		{"bare ini", "ini", ini, "[alpha]\napp", "deploy", 2202, false},
		{"bare yaml", "yml", yaml, "all: {children: {alpha: {hosts: {app: {}}}}}", "deploy", 2202, false},
		{"user", "ini", ini, "[alpha]\napp ansible_user=ops", "ops", 2202, false},
		{"port ini", "ini", ini, "[alpha]\napp:22", "deploy", 22, false},
		{"port yaml", "yml", yaml, "all: {children: {alpha: {hosts: {app: {ansible_port: 22}}}}}", "deploy", 22, false},
		{"groups ini", "ini", ini, "[zeta]\napp ansible_user=ops shared=new", "ops", 2202, true},
		{"groups yaml", "yml", yaml, "all: {children: {zeta: {hosts: {app: {ansible_user: ops, shared: new}}}}}", "ops", 2202, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inv, m, files := loadMergedHosts(t, tc.ext, tc.first, tc.second)
			require.Len(t, inv.Hosts, 1)
			check := func(h types.Host) {
				assert.Equal(t, "192.0.2.1", h.Address)
				assert.Equal(t, tc.port, h.Port)
				assert.Equal(t, tc.user, h.User)
				assert.Equal(t, "dummy", h.Password)
				assert.Equal(t, "key", h.KeyFile)
				assert.Equal(t, "old", h.Vars["keep"])
				if tc.cross {
					assert.Equal(t, "new", h.Vars["shared"])
				}
			}
			check(inv.Hosts[0])
			groups := []string{"alpha", "all"}
			if tc.cross {
				groups = append(groups, "zeta")
				assert.Equal(t, "second."+tc.ext, files["shared"])
			}
			for _, group := range groups {
				hosts, err := m.GetHosts(group)
				require.NoError(t, err)
				require.Len(t, hosts, 1)
				check(hosts[0])
			}
			assert.Equal(t, "first."+tc.ext, files["keep"])
			if tc.user == "ops" {
				assert.Equal(t, "first."+tc.ext, files["ansible_port"])
				assert.Equal(t, "second."+tc.ext, files["ansible_user"])
			}
		})
	}
}

func TestMergedHostMapsAreIndependent(t *testing.T) {
	for _, tc := range []struct{ ext, first, second string }{
		{"ini", "[alpha]\napp ansible_user=deploy keep=old", "[zeta]\napp ansible_user=ops shared=new"},
		{"yml", "all: {children: {alpha: {hosts: {app: {ansible_password: dummy, keep: old}}}}}", "all: {children: {zeta: {hosts: {app: {ansible_password: changed, shared: new}}}}}"},
	} {
		t.Run(tc.ext, func(t *testing.T) {
			inv, _, _ := loadMergedHosts(t, tc.ext, tc.first, tc.second)
			alpha := inv.Groups["alpha"].Hosts["app"]
			alpha.Vars["keep"] = "modified"
			if tc.ext == "ini" {
				delete(alpha.HostLine, "ansible_user")
			} else {
				delete(alpha.ConnectionSecrets, "ansible_password")
			}
			for _, h := range []*types.Host{&inv.Hosts[0], inv.Groups["zeta"].Hosts["app"]} {
				assert.Equal(t, "old", h.Vars["keep"])
				if tc.ext == "ini" {
					assert.Equal(t, "ops", h.HostLine["ansible_user"])
				} else {
					assert.Equal(t, "changed", h.ConnectionSecrets["ansible_password"])
					assert.Equal(t, "changed", h.Password)
				}
			}
		})
	}
}

func TestMergeHostAliasSources(t *testing.T) {
	inv, _, files := loadMergedHosts(t, "yml",
		"web: {hosts: {app: {ansible_user: first, keep: old}}}",
		"web: {hosts: {app: {ansible_ssh_user: '{{ login }}', login: second}}}")
	require.Len(t, inv.Hosts, 1)
	assert.Empty(t, inv.Hosts[0].User)
	assert.NotContains(t, inv.Hosts[0].Vars, "ansible_user")
	assert.NotContains(t, files, "ansible_user")
	assert.Equal(t, "second.yml", files["ansible_ssh_user"])
	assert.Equal(t, "first.yml", files["keep"])
}

func TestMergeExplicitDefaults(t *testing.T) {
	for _, tc := range []struct{ ext, first, second string }{
		{"json", `{"hosts":[{"name":"app","port":2201,"insecure_ignore_host_key":true}]}`,
			`{"hosts":[{"name":"app","port":22,"insecure_ignore_host_key":false}]}`},
		{"toml", "[hosts.app]\nport = 2201\ninsecure_ignore_host_key = true", "[hosts.app]\nport = 22\ninsecure_ignore_host_key = false"},
	} {
		t.Run(tc.ext, func(t *testing.T) {
			inv, _, _ := loadMergedHosts(t, tc.ext, tc.first, tc.second)
			require.Len(t, inv.Hosts, 1)
			assert.Equal(t, 22, inv.Hosts[0].Port)
			assert.False(t, inv.Hosts[0].InsecureIgnoreHostKey)
		})
	}
}
