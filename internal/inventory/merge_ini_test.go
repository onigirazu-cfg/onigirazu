package inventory

import (
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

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
	for want, paths := range map[int][]string{1: {bad}, 5: {a}} {
		log := &mockLogger{}
		loader := NewMultiSourceLoader(parser.NewEnhancedParser(nil, log), log, newMockCache(), 0)
		inv, err := loader.LoadFromMultipleSources(t.Context(), paths)
		require.NoError(t, err)
		m := NewManager(nil, log, newMockCache())
		require.NoError(t, m.SetInventory(inv))
		require.Equal(t, want == 1, log.warnCalls > 0)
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
	writeFiles(t, dir, map[string]string{"both.ini": "[a:children]\nb\n[b]\nh\n[b:children]\na\n[a]\nh\n"})
	inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), []string{filepath.Join(dir, "both.ini")})
	require.NoError(t, err)
	m := setupTestManager(t)
	require.ErrorContains(t, m.SetInventory(inv), "a -> b -> a")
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
	require.Empty(t, h.User)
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
	require.Len(t, hosts, 2)
	for _, h := range hosts {
		if h.Name == "node" {
			require.Empty(t, h.User)
		}
	}
	all := inv.Groups["all"].Hosts
	require.Same(t, inv.Groups["db"].Hosts["node"], all["node"])
	require.NotContains(t, all, "only", "a top-level host is in no group")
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

// Merging sources is unchanged: a later INI group replaces its children.
func TestLaterIniGroupReplacesChildren(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"a.ini": "[north:children]\nsouth\n[south]\nnode\n", "b.ini": "[north]\nnode\n[south:children]\nnorth\n"})
	inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), []string{dir})
	require.NoError(t, err)
	require.Empty(t, inv.Groups["north"].Children)
	require.Equal(t, []string{"north"}, inv.Groups["south"].Children)
}

// A later source must not write into another group's entry of the same host.
func TestIniGroupEntriesStaySeparate(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"a.ini": "[lab]\nnode\n[prod]\nnode insecure_ignore_host_key=false\n",
		"b.ini": "[lab]\nnode insecure_ignore_host_key=true\n",
	})
	inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), []string{dir})
	require.NoError(t, err)
	require.Equal(t, "false", inv.Groups["prod"].Hosts["node"].Vars["insecure_ignore_host_key"])
}

func TestVarsNextToAllKeepEarlierHosts(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"a.yml": "all: {children: {web: {hosts: {node: {}}}}}\n",
		"b.yml": "all: {hosts: {control: {}}}\nweb: {vars: {tier: staging}}\n",
	})
	inv, err := provenanceLoader().LoadFromMultipleSources(t.Context(), []string{dir})
	require.NoError(t, err)
	require.Contains(t, inv.Groups["web"].Hosts, "node")
	require.Equal(t, "staging", inv.Groups["web"].Vars["tier"])
}
