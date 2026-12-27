package inventory

import (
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
	// Top-level hosts merge by name. A group keeps the last entry for a repeated host.
	require.Equal(t, "h2", inv.Hosts[1].Name)
	require.Subset(t, inv.Hosts[1].Vars, map[string]any{"retained": 1, "added": 2, "shared": "second"})
	require.Equal(t, a, loader.Sources().Hosts["h2"]["retained"])
	require.NotContains(t, web.Hosts["h2"].Vars, "retained")
	require.Subset(t, web.Hosts["h2"].Vars, map[string]any{"added": 2, "shared": "second"})
	origins, err := EffectiveProvenance(inv, "h2", loader.Sources())
	require.NoError(t, err)
	for key, path := range map[string]string{"added": b, "shared": b} {
		require.Contains(t, origins, VariableProvenance{Name: key, From: "host", Source: path})
	}
	m := setupTestManager(t)
	require.NoError(t, m.SetInventory(inv))
	hosts, err := m.GetHosts("all")
	require.NoError(t, err)
	require.Len(t, hosts, 6)
	all, err := m.GetAllHostsInGroup("all")
	require.NoError(t, err)
	require.Equal(t, []string{"h1", "h2", "h3", "x", "y", "z"}, all)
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

// A host first listed without a group keeps the variables set there.
func TestUngroupedVariablesSurviveLaterGroup(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"a.ini": "node label=blue\n", "b.ini": "[web]\nnode ansible_user=deploy\n"})
	inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), []string{dir})
	require.NoError(t, err)
	m := NewManager(nil, &mockLogger{}, newMockCache())
	require.NoError(t, m.SetInventory(inv))
	hosts, err := m.GetHosts("web")
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	require.Equal(t, "deploy", hosts[0].User)
	require.Equal(t, "blue", hosts[0].Vars["label"])
}

func TestRepeatedINIHostVariables(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"hosts.ini": "[web]\nnode ansible_user=first label=old\nnode ansible_ssh_user=second label=new\n"})
	inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), []string{dir})
	require.NoError(t, err)
	require.Len(t, inv.Hosts, 1)
	h := inv.Hosts[0]
	require.Equal(t, "first", h.User)
	require.Equal(t, "second", h.Vars["ansible_ssh_user"])
	require.Equal(t, "new", h.Vars["label"])
}

func TestAllUsesSortedGroups(t *testing.T) {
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
			require.Empty(t, h.User)
		}
	}
	all := inv.Groups["all"].Hosts
	require.Same(t, inv.Groups["db"].Hosts["node"], all["node"])
	require.Same(t, &inv.Hosts[1], all["only"])
	require.Same(t, inv.Groups["db"].Hosts["other"], all["other"])
}

func TestSourceHostFieldsAndGroupEntries(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"a.yml": "hosts:\n  - {name: node, address: 192.0.2.1, user: first, port: 2200, key_file: first, insecure_ignore_host_key: true, label: first}\ngroups:\n  web: {hosts: {node: {}}}\n",
		"b.yml": "hosts:\n  - {name: node, address: node, user: second, port: 22, key_file: second, insecure_ignore_host_key: false, label: second}\ngroups:\n  db: {hosts: {node: {}}}\n",
	})
	a, b := filepath.Join(dir, "a.yml"), filepath.Join(dir, "b.yml")
	for _, paths := range [][]string{{a, b}, {b, a}} {
		inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), paths)
		require.NoError(t, err)
		require.Len(t, inv.Hosts, 1)
		h := inv.Hosts[0]
		first, last := inv.Groups["web"].Hosts["node"], inv.Groups["db"].Hosts["node"]
		require.True(t, first.InsecureIgnoreHostKey)
		require.False(t, last.InsecureIgnoreHostKey)
		if paths[0] == b {
			first, last = last, first
		}
		require.Equal(t, last.Address, h.Address)
		require.Equal(t, last.User, h.User)
		require.Equal(t, last.Port, h.Port)
		require.Equal(t, last.Vars["label"], h.Vars["label"])
		require.Equal(t, first.KeyFile, h.KeyFile)
		require.Equal(t, first.InsecureIgnoreHostKey, h.InsecureIgnoreHostKey)
	}
}

func TestLaterSourceDecidesAllAndUngrouped(t *testing.T) {
	load := func(first, second, pattern string) []types.Host {
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{"a.ini": first, "b.ini": second})
		inv, err := NewMultiSourceLoader(parser.NewEnhancedParser(nil, &mockLogger{}), &mockLogger{}, newMockCache(), 0).
			LoadFromMultipleSources(t.Context(), []string{filepath.Join(dir, "a.ini"), filepath.Join(dir, "b.ini")})
		require.NoError(t, err)
		m := NewManager(nil, &mockLogger{}, newMockCache())
		require.NoError(t, m.SetInventory(inv))
		hosts, err := m.GetHosts(pattern)
		require.NoError(t, err)
		return hosts
	}
	hosts := load("[all]\nnode ansible_host=192.0.2.1\n", "[all:vars]\nx=1\n[web]\nnode ansible_host=192.0.2.2\n", "all")
	require.Len(t, hosts, 1)
	require.Equal(t, "192.0.2.2", hosts[0].Address)
	hosts = load("[all]\nnode ansible_host=192.0.2.1 label=x\n", "[web]\nnode ansible_host=192.0.2.2\n", "all")
	require.Len(t, hosts, 1)
	require.Equal(t, "192.0.2.2", hosts[0].Address)
	require.Equal(t, "x", hosts[0].Vars["label"])
	for _, first := range []string{"alpha", "zeta", "admin"} {
		hosts = load("["+first+"]\nnode ansible_host=192.0.2.1 label=x\n", "[beta]\nnode ansible_host=192.0.2.2\n", "all")
		require.Len(t, hosts, 1)
		require.Equal(t, "192.0.2.2", hosts[0].Address, first)
		require.Equal(t, "x", hosts[0].Vars["label"])
	}
	hosts = load("node ansible_user=deploy\n", "[all]\nnode\n[web]\nnode label=x\n", "all")
	require.Equal(t, "deploy", hosts[0].User)
	hosts = load("[a]\nnode ansible_user=deploy\n[b]\nnode ansible_port=2201\n", "[web]\nnode\n", "all")
	require.Equal(t, "deploy", hosts[0].User)
	require.Equal(t, 2201, hosts[0].Port)
	hosts = load("node ansible_user=deploy\n", "[web]\nnode ansible_user=node\n", "web")
	require.Equal(t, "node", hosts[0].User)
	hosts = load("node ansible_host=192.0.2.1 ansible_port=2201\n[ungrouped:vars]\nzone=none\n", "[web]\nnode ansible_user=deploy\n", "web")
	require.Equal(t, "192.0.2.1", hosts[0].Address)
	require.Equal(t, 2201, hosts[0].Port)
	require.Equal(t, "deploy", hosts[0].User)
	require.NotContains(t, hosts[0].Vars, "zone")
	require.Equal(t, []string{"web"}, hosts[0].Vars["group_names"])
	hosts = load("[web]\nnode ansible_host=192.0.2.1\n", "node ansible_host=192.0.2.2\n", "web")
	require.Equal(t, "192.0.2.2", hosts[0].Address)
	hosts = load("node label=x\n", "other\n[web]\nnode\n", "ungrouped")
	require.Len(t, hosts, 1)
	require.Equal(t, "other", hosts[0].Name)
}

func TestHostKeyCheckComesFromLaterGroup(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"a.yml": "groups:\n  ungrouped:\n    hosts:\n      node: {insecure_ignore_host_key: true, user: deploy}\n",
		"b.yml": "groups:\n  web:\n    hosts:\n      node: {insecure_ignore_host_key: false}\n",
	})
	inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), []string{dir})
	require.NoError(t, err)
	h := inv.Groups["web"].Hosts["node"]
	require.False(t, h.InsecureIgnoreHostKey)
	require.Equal(t, "deploy", h.User)
}

func TestNullHostAndSecretsSurviveMerge(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"a.yml": "groups:\n  all:\n    hosts:\n      node: null\n",
		"b.yml": "groups:\n  web:\n    hosts:\n      node: {address: 192.0.2.2}\n",
	})
	inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), []string{dir})
	require.NoError(t, err)
	require.Equal(t, "192.0.2.2", inv.Groups["all"].Hosts["node"].Address)

	dir = t.TempDir()
	writeFiles(t, dir, map[string]string{
		"a.yml": "all:\n  hosts:\n    node: {ansible_password: example}\n",
		"b.yml": "web:\n  hosts:\n    node: {label: x}\n",
	})
	inv, err = NewMultiSourceLoader(parser.NewEnhancedParser(nil, &mockLogger{}), &mockLogger{}, newMockCache(), 0).LoadFromMultipleSources(t.Context(), []string{dir})
	require.NoError(t, err)
	h := inv.Groups["web"].Hosts["node"]
	require.Equal(t, "example", h.Password)
	require.Equal(t, "example", h.ConnectionSecrets["ansible_password"])
	require.NotContains(t, h.Vars, "ansible_password")
}

func TestNativeUngroupedEntries(t *testing.T) {
	load := func(files map[string]string) *types.Host {
		dir := t.TempDir()
		writeFiles(t, dir, files)
		inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), []string{dir})
		require.NoError(t, err)
		return inv.Groups["web"].Hosts["node"]
	}
	h := load(map[string]string{
		"a.yml": "groups:\n  ungrouped:\n    hosts:\n      node: {address: 192.0.2.1}\n",
		"b.yml": "groups:\n  web:\n    hosts:\n      node: {address: node}\n",
	})
	require.Equal(t, "node", h.Address)
	h = load(map[string]string{
		"a.yml": "groups:\n  ungrouped:\n    hosts:\n      node: {label: x}\n  web:\n    hosts:\n      node: {user: deploy}\n",
	})
	require.Equal(t, "x", h.Vars["label"])
	require.Equal(t, "deploy", h.User)
}
