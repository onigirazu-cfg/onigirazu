package inventory

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestMergeRepeatedGroup(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"a.ini": "[web]\nh1\nh2 retained=1 shared=first\n[web:children]\na\nb\n[a]\nx\n[b]\ny\n",
		"b.ini": "[web]\nh2 added=2 shared=second\nh3\n[web:children]\nb\nc\n[b]\ny\n[c]\nz\n",
	})
	a, b := filepath.Join(dir, "a.ini"), filepath.Join(dir, "b.ini")
	loader := provenanceLoader().TrackSources()
	inv, err := loader.LoadFromMultipleSources(t.Context(), []string{a, b})
	require.NoError(t, err)
	web := inv.Groups["web"]
	require.Len(t, web.Hosts, 3)
	require.Equal(t, []string{"a", "b", "c"}, web.Children)
	require.Subset(t, web.Hosts["h2"].Vars, map[string]any{"retained": 1, "added": 2, "shared": "second"})
	origins, err := EffectiveProvenance(inv, "h2", loader.Sources())
	require.NoError(t, err)
	for key, path := range map[string]string{"retained": a, "added": b, "shared": b} {
		require.Contains(t, origins, VariableProvenance{Name: key, From: "host", Source: path})
	}
	m := setupTestManager(t)
	require.NoError(t, m.SetInventory(inv))
	hosts, err := m.GetHosts("all")
	require.NoError(t, err)
	require.Len(t, hosts, 6)
	var names []string
	for _, h := range hosts {
		names = append(names, h.Name)
	}
	require.Equal(t, []string{"h1", "h2", "x", "y", "h3", "z"}, names)
}

func TestIniPriorityAndPorts(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"hosts.ini": `[alpha]
h1 ansible_user=123 ansible_password=0123
h2 ansible_port=22 ansible_password=12345 ansible_ssh_private_key_file=456
h3 ansible_port=2222
h4:2200
[2001:db8::1]:2201
[alpha:vars]
ansible_group_priority=3
ansible_port=2022
ansible_become_pass=0123
[beta]
h1
[beta:vars]
ansible_port=2023
`, "group_vars/beta.yml": "ansible_group_priority: 4\n", "group_vars/all.yml": "env: test\n"})
	p := parser.NewEnhancedParser(nil, &mockLogger{})
	loader := NewMultiSourceLoader(p, &mockLogger{}, newMockCache(), 0)
	inv, err := loader.LoadFromMultipleSources(t.Context(), []string{filepath.Join(dir, "hosts.ini")})
	require.NoError(t, err)
	m := setupTestManager(t)
	require.NoError(t, m.SetInventory(inv))
	names, err := m.GetAllHostsInGroup("all")
	require.NoError(t, err)
	require.Len(t, names, 5)
	require.Equal(t, []string{"all", "alpha", "beta"}, m.GetHostGroups("h1"))
	hosts, err := m.GetHosts("all")
	require.NoError(t, err)
	require.Len(t, hosts, 5)
	for _, h := range hosts {
		want := map[string]int{"h1": 2022, "h2": 22, "h3": 2222, "h4": 2200, "2001:db8::1": 2201}[h.Name]
		require.Equal(t, want, h.Port, h.Name)
		require.Equal(t, want, h.Vars["ansible_port"], h.Name)
		require.NotContains(t, h.Vars, "ansible_group_priority")
		require.True(t, h.BecomePassword == "0123")
		listing, ok := m.AnsibleHostVars(h.Name)
		require.True(t, ok)
		require.NotContains(t, listing, "ansible_become_pass")
		if h.Name == "h2" {
			require.Equal(t, "456", h.KeyFile)
			require.True(t, h.Password == "12345")
			require.NotContains(t, h.Vars, "ansible_password")
			require.True(t, logger.Scrub(h.Password) != h.Password)
		}
		if h.Name == "h1" {
			require.Equal(t, "123", h.User)
			require.True(t, h.Password == "0123")
			require.NotContains(t, h.Vars, "ansible_password")
		}
	}
}

func TestInvalidGroupPriority(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"a.ini":   "[web]\nh1\n[web:vars]\nansible_group_priority=5\n",
		"bad.ini": "[web]\nh1\n[web:vars]\nansible_group_priority=bad\n",
	})
	a, bad := filepath.Join(dir, "a.ini"), filepath.Join(dir, "bad.ini")
	for want, paths := range map[int][]string{1: {bad}, 5: {a, bad}} {
		log := &mockLogger{}
		loader := NewMultiSourceLoader(parser.NewEnhancedParser(nil, log), log, newMockCache(), 0)
		inv, err := loader.LoadFromMultipleSources(t.Context(), paths)
		require.NoError(t, err)
		require.Positive(t, log.warnCalls)
		m := setupTestManager(t)
		require.NoError(t, m.SetInventory(inv))
		require.Equal(t, want, m.groupPriorities["web"])
	}
}

func TestPriorityProvenance(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"hosts.ini": `[alpha]
h1
[alpha:vars]
ansible_group_priority=5
tier=alpha
[beta]
h1
[beta:vars]
ansible_group_priority=5
tier=beta
[gamma]
h1
[gamma:vars]
tier=gamma
[parent:children]
alpha
beta
gamma
[parent:vars]
ansible_group_priority=100
tier=parent
`})
	path := filepath.Join(dir, "hosts.ini")
	loader := provenanceLoader().TrackSources()
	inv, err := loader.LoadFromMultipleSources(t.Context(), []string{path})
	require.NoError(t, err)
	entries, err := EffectiveProvenance(inv, "h1", loader.Sources())
	require.NoError(t, err)
	require.Equal(t, []VariableProvenance{{Name: "tier", From: "group:beta", Source: path}}, entries)
	m := setupTestManager(t)
	require.NoError(t, m.SetInventory(inv))
	hosts, err := m.GetHosts("all")
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	require.Equal(t, "beta", hosts[0].Vars["tier"])
}

func TestInventoryGroupCycles(t *testing.T) {
	dir := t.TempDir()
	a, b := "[a:children]\nb\n[b]\nh\n", "[b:children]\na\n[a]\nh\n"
	writeFiles(t, dir, map[string]string{
		"a.ini": a, "b.ini": b, "both.ini": a + b,
		"a.yml": "a: {children: {b: {}}}\n",
		"b.yml": "b: {children: {a: {}}}\n",
	})
	for _, paths := range [][]string{
		{filepath.Join(dir, "both.ini")},
		{filepath.Join(dir, "a.ini"), filepath.Join(dir, "b.ini")},
		{filepath.Join(dir, "a.yml"), filepath.Join(dir, "b.yml")},
	} {
		_, err := provenanceLoader().LoadFromMultipleSources(t.Context(), paths)
		require.ErrorContains(t, err, "cycle")
		require.Regexp(t, "a -> b -> a|b -> a -> b", err.Error())
	}
	m := setupTestManager(t)
	m.SetLenient(true)
	require.ErrorContains(t, m.SetInventory(&types.Inventory{Groups: map[string]*types.Group{
		"loop": {Children: []string{"loop"}},
	}}), "loop -> loop")
}

func TestMergeConnectionAliases(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"literal.yml": `all:
  hosts:
    node:
      onigirazu_host: 192.0.2.1
      ansible_ssh_user: deploy
      ansible_ssh_port: 2200
      ansible_private_key_file: key
      onigirazu_password: example
      ansible_sudo_pass: example
`,
		"template.yml": `all:
  hosts:
    node:
      ansible_host: "{{ target }}"
      ansible_user: "{{ login }}"
      ansible_port: "{{ number }}"
      ansible_ssh_private_key_file: "{{ path }}"
      ansible_ssh_pass: "{{ login_value }}"
      ansible_become_password: "{{ become_value }}"
`,
		"ssh.ini":  "[web]\nnode ansible_ssh_host=node ansible_ssh_password=example ansible_host_key_checking=False\n",
		"omit.ini": "[web]\nnode\n",
		"name.ini": "[web]\nnode ansible_host=node\n",
	})
	load := func(paths ...string) types.Host {
		t.Helper()
		for i := range paths {
			if paths[i] != "node," {
				paths[i] = filepath.Join(dir, paths[i])
			}
		}
		loader := NewMultiSourceLoader(parser.NewEnhancedParser(nil, &mockLogger{}), &mockLogger{}, newMockCache(), 0)
		inv, err := loader.LoadFromMultipleSources(t.Context(), paths)
		require.NoError(t, err)
		return inv.Hosts[0]
	}
	h := load("literal.yml", "template.yml", "omit.ini")
	require.Equal(t, "node", h.Address)
	require.Empty(t, h.User)
	require.Empty(t, h.KeyFile)
	require.Equal(t, 0, h.Vars["_original_port"])
	require.True(t, h.Password == "" && h.BecomePassword == "" && len(h.ConnectionSecrets) == 0)
	for _, key := range []string{"onigirazu_host", "ansible_ssh_user", "ansible_ssh_port", "ansible_private_key_file", "onigirazu_password", "ansible_sudo_pass"} {
		require.NotContains(t, h.Vars, key)
	}
	for _, key := range []string{"ansible_host", "ansible_user", "ansible_port", "ansible_ssh_private_key_file", "ansible_ssh_pass", "ansible_become_password"} {
		require.Contains(t, h.Vars, key)
	}
	h = load("template.yml", "literal.yml", "omit.ini")
	require.Equal(t, "192.0.2.1", h.Address)
	require.Equal(t, "deploy", h.User)
	require.Equal(t, 2200, h.Port)
	require.Equal(t, "key", h.KeyFile)
	require.True(t, h.Password == "example" && h.BecomePassword == "example" && len(h.ConnectionSecrets) == 2)
	for _, key := range []string{"ansible_host", "ansible_user", "ansible_port", "ansible_ssh_private_key_file", "ansible_ssh_pass", "ansible_become_password", "onigirazu_password"} {
		require.NotContains(t, h.Vars, key)
	}
	h = load("template.yml", "ssh.ini")
	require.Equal(t, "node", h.Address)
	require.True(t, h.InsecureIgnoreHostKey)
	require.True(t, h.Password == "example" && len(h.ConnectionSecrets) == 1)
	require.NotContains(t, h.Vars, "ansible_ssh_pass")
	require.NotContains(t, h.Vars, "ansible_ssh_password")
	require.Equal(t, "node", load("literal.yml", "name.ini").Address)
	require.Equal(t, 2200, load("literal.yml", "node,").Port)
}

func TestMergeExplicitNativeFields(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"a.yml": "hosts:\n  - {name: node, address: 192.0.2.1, insecure_ignore_host_key: true}\n",
		"b.yml": "hosts:\n  - {name: node, address: node, insecure_ignore_host_key: false}\n",
		"c.yml": "hosts:\n  - {name: node}\n",
	})
	a, b, c := filepath.Join(dir, "a.yml"), filepath.Join(dir, "b.yml"), filepath.Join(dir, "c.yml")
	for _, paths := range [][]string{{a, b, c}, {b, a, c}} {
		inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), paths)
		require.NoError(t, err)
		require.Equal(t, paths[1] == a, inv.Hosts[0].InsecureIgnoreHostKey)
		require.Equal(t, map[string]string{a: "192.0.2.1", b: "node"}[paths[1]], inv.Hosts[0].Address)
	}
}

func TestNumericGroupPriority(t *testing.T) {
	for _, value := range []any{float64(1000000), float32(1000000), int64(1000000), uint32(1000000), "1000000", 5.5} {
		n, err := groupPriority("web", &types.Group{Vars: map[string]any{"ansible_group_priority": value}})
		if value == 5.5 {
			require.Error(t, err)
		} else {
			require.NoError(t, err)
			require.Equal(t, 1000000, n)
		}
	}
}

func TestGroupUsesFinalSharedHost(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"a.ini": "[web]\nnode ansible_host=192.0.2.1\n",
		"b.yml": "groups:\n  web:\n    hosts:\n      node: {label: local}\n",
		"c.ini": "[db]\nnode ansible_host=192.0.2.2\n",
	})
	inv, err := provenanceLoader().TrackSources().LoadFromMultipleSources(t.Context(), []string{dir})
	require.NoError(t, err)
	web := inv.Groups["web"].Hosts["node"]
	require.Equal(t, "192.0.2.2", web.Address)
	require.Equal(t, "local", web.Vars["label"])
	require.NotContains(t, inv.Groups["db"].Hosts["node"].Vars, "label")
	manager := setupTestManager(t)
	require.NoError(t, manager.SetInventory(inv))
	hosts, err := manager.GetHosts("web")
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	require.Equal(t, "192.0.2.2", hosts[0].Address)
	require.Equal(t, "192.0.2.2", hosts[0].Vars["ansible_host"])
}

func TestSharedHostWithoutVars(t *testing.T) {
	p := &mockParser{parseInventoryFunc: func(_ context.Context, path string) (*types.Inventory, error) {
		h := types.Host{Name: "node", Address: "192.0.2.1"}
		if path == "db," {
			h.Address = "192.0.2.2"
		}
		return &types.Inventory{Hosts: []types.Host{h}, Groups: map[string]*types.Group{
			path: {Hosts: map[string]*types.Host{"node": &h}},
		}}, nil
	}}
	loader := NewMultiSourceLoader(p, &mockLogger{}, newMockCache(), 0)
	inv, err := loader.LoadFromMultipleSources(t.Context(), []string{"web,", "db,"})
	require.NoError(t, err)
	require.Equal(t, "192.0.2.2", inv.Groups["web,"].Hosts["node"].Address)
}

func TestUngroupedAfterMerge(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"a.ini": "node\nother\n", "b.ini": "[web]\nnode\n"})
	inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), []string{dir})
	require.NoError(t, err)
	require.NotContains(t, inv.Groups["ungrouped"].Hosts, "node")
	require.Contains(t, inv.Groups["ungrouped"].Hosts, "other")
}

func TestAddressOnlySharedHost(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"hosts.yml": "hosts:\n  - address: node\ngroups:\n  web:\n    hosts:\n      node: {user: deploy, port: 2202}\n"})
	inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), []string{dir})
	require.NoError(t, err)
	h := inv.Groups["web"].Hosts["node"]
	require.Equal(t, "deploy", h.User)
	require.Equal(t, 2202, h.Port)
}

func TestRepeatedINIHostAliases(t *testing.T) {
	dir := t.TempDir()
	first, second := "node ansible_user=first\n", "node ansible_ssh_user=second\n"
	writeFiles(t, dir, map[string]string{"one.ini": first + second, "a.ini": first, "b.ini": second})
	for _, paths := range [][]string{{filepath.Join(dir, "one.ini")}, {filepath.Join(dir, "a.ini"), filepath.Join(dir, "b.ini")}} {
		inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), paths)
		require.NoError(t, err)
		require.Equal(t, "second", inv.Hosts[0].User)
		require.NotContains(t, inv.Hosts[0].Vars, "ansible_user")
	}
}

func TestAllPrefersSharedThenSortedGroups(t *testing.T) {
	inv := &types.Inventory{Hosts: []types.Host{{Name: "node", User: "shared"}, {Name: "only"}}, Groups: map[string]*types.Group{
		"all": {Name: "all"},
		"web": {Name: "web", Hosts: map[string]*types.Host{"node": {Name: "node"}, "other": {Name: "other"}}},
		"db":  {Name: "db", Hosts: map[string]*types.Host{"node": {Name: "node"}, "other": {Name: "other"}}},
	}}
	m := setupTestManager(t)
	require.NoError(t, m.SetInventory(inv))
	hosts, err := m.GetHosts("all")
	require.NoError(t, err)
	require.Len(t, hosts, 3)
	for _, h := range hosts {
		if h.Name == "node" {
			require.Equal(t, "shared", h.User)
		}
	}
	all := inv.Groups["all"].Hosts
	require.Same(t, &inv.Hosts[0], all["node"])
	require.Same(t, &inv.Hosts[1], all["only"])
	require.Same(t, inv.Groups["db"].Hosts["other"], all["other"])
}
