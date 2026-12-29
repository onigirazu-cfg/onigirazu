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
		{"mentioned", "groups: {blue: {hosts: {other: {}}}, green: {hosts: {app: {vars: {tier: edge}}}}}", "192.0.2.1", "first"},
		{"moved", "groups: {blue: {hosts: {other: {}}}, green: {hosts: {app: {address: 192.0.2.2, user: second}}}}", "192.0.2.2", "second"},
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

// The entry that hosts: all already used stays in use.
func TestMergeKeptHostFollowsRemainingEntry(t *testing.T) {
	_, m, _ := loadMergedHosts(t, "yml",
		"groups: {alpha: {hosts: {app: {user: old}}}, beta: {hosts: {app: {address: 192.0.2.1, user: used}}}}",
		"groups: {alpha: {hosts: {other: {}}}, gamma: {hosts: {app: {user: later}}}}")
	for group, user := range map[string]string{"alpha": "used", "beta": "used", "gamma": "later"} {
		hosts, err := m.GetHosts(group)
		require.NoError(t, err)
		for _, h := range hosts {
			if h.Name == "app" {
				assert.Equal(t, user, h.User, group)
			}
		}
	}
	hosts, err := m.GetHosts("all")
	require.NoError(t, err)
	for _, h := range hosts {
		if h.Name == "app" {
			assert.Equal(t, "192.0.2.1", h.Address)
			assert.Equal(t, "used", h.User)
		}
	}
}
