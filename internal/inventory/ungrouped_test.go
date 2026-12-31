package inventory

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/stretchr/testify/require"
)

func loadFiles(t *testing.T, files ...[2]string) *Manager {
	t.Helper()
	dir, log := t.TempDir(), logger.New(false)
	paths := make([]string, 0, len(files))
	for _, f := range files {
		p := filepath.Join(dir, f[0])
		require.NoError(t, os.WriteFile(p, []byte(f[1]), 0o600))
		paths = append(paths, p)
	}
	p := parser.NewEnhancedParser(nil, log)
	inv, err := NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), paths)
	require.NoError(t, err)
	m := NewManager(p, log, nil)
	require.NoError(t, m.SetInventory(inv))
	return m
}

func TestUngroupedOverAllSources(t *testing.T) {
	names := func(m *Manager, pattern string) []string {
		hosts, _ := m.GetHosts(pattern)
		out := []string{}
		for _, h := range hosts {
			out = append(out, h.Name)
		}
		return out
	}
	// a host only in [all] has no group
	m := loadFiles(t, [2]string{"a.ini", "[all]\napp tier=one\ndb1\n[db]\ndb1\n"})
	require.Equal(t, []string{"app"}, names(m, "ungrouped"))
	hosts, err := m.GetHosts("ungrouped")
	require.NoError(t, err)
	require.Equal(t, "one", hosts[0].Vars["tier"])

	// a group in another file, or in the same one, takes the host out
	m = loadFiles(t, [2]string{"a.ini", "app\nother\n"}, [2]string{"b.yml", "all:\n  children:\n    web:\n      hosts:\n        app:\n"})
	require.Equal(t, []string{"other"}, names(m, "ungrouped"))
	m = loadFiles(t, [2]string{"a.ini", "[ungrouped]\napp\n[web]\napp\n"})
	require.Empty(t, names(m, "ungrouped"))

	// also when the group comes from a file in the onigirazu format
	m = loadFiles(t, [2]string{"a.yml", "all:\n  hosts:\n    app:\n"}, [2]string{"b.yml", "groups:\n  web:\n    hosts:\n      app: {address: 192.0.2.1}\n"})
	require.Empty(t, names(m, "ungrouped"))
	require.Equal(t, []string{"app"}, names(m, "web"))

	// an own group with this name in the onigirazu format stays as written
	m = loadFiles(t, [2]string{"a.yml", "groups:\n  ungrouped:\n    hosts:\n      app: {address: 192.0.2.1}\n  web:\n    hosts:\n      app: {address: 192.0.2.1}\n"})
	require.Equal(t, []string{"app"}, names(m, "ungrouped"))
}

func TestYAMLSettingWrittenBelowWins(t *testing.T) {
	const children = "      children:\n        web:\n          hosts:\n            app: {ansible_user: child}\n"
	const hosts = "      hosts:\n        app: {ansible_user: parent}\n"
	for _, head := range []string{"all:\n  children:\n    site:\n", "  site:\n"} {
		for user, body := range map[string]string{"parent": children + hosts, "child": hosts + children} {
			if head[0] == ' ' { // no all: wrapper
				body = "\n" + body
			}
			m := loadFiles(t, [2]string{"a.yml", head + body})
			got, err := m.GetHosts("app")
			require.NoError(t, err)
			require.Equal(t, user, got[0].User, head+body)
		}
	}
}

// site stands in two places with a different order of keys, and an alias
// stands for its hosts.
func TestYAMLOrderOfRepeatedAndAliasedGroups(t *testing.T) {
	m := loadFiles(t, [2]string{"a.yml", `all:
  vars:
    shared: &shared
      app: {ansible_user: last}
  children:
    one:
      children:
        site:
          hosts: {}
          children: {}
    two:
      children:
        site:
          children:
            web:
              hosts:
                app: {ansible_user: child}
          hosts: *shared
`})
	got, err := m.GetHosts("app")
	require.NoError(t, err)
	require.Equal(t, "last", got[0].User)
}

// Groups next to all: are not skipped.
func TestYAMLGroupsNextToAll(t *testing.T) {
	m := loadFiles(t, [2]string{"a.yml", `all:
  hosts:
    app:
  vars: {tier: one}
web:
  hosts:
    app:
    other:
  vars: {role: web}
note: text
`})
	for _, pattern := range []string{"web", "all"} {
		hosts, err := m.GetHosts(pattern)
		require.NoError(t, err)
		require.Len(t, hosts, 2, pattern)
		for _, h := range hosts {
			vars, ok := m.AnsibleHostVars(h.Name)
			require.True(t, ok)
			require.Equal(t, []any{"one", "web"}, []any{vars["tier"], vars["role"]}, h.Name)
		}
	}
}

func TestYAMLNumberAmongKeys(t *testing.T) {
	m := loadFiles(t, [2]string{"a.yml", "all:\n  1: note\n  hosts:\n    app: {2: x, tier: one}\n    101:\nweb:\n  hosts:\n    other:\n"})
	hosts, err := m.GetHosts("all")
	require.NoError(t, err)
	require.Len(t, hosts, 3)
	hosts, err = m.GetHosts("app")
	require.NoError(t, err)
	require.Equal(t, "one", hosts[0].Vars["tier"])
}

func TestYAMLTopGroupThatIsAChild(t *testing.T) {
	m := loadFiles(t, [2]string{"a.yml", "all:\n  children:\n    site:\n      children:\n        web:\n  vars: {x: 1}\nweb:\n  hosts:\n    app:\ndb:\n  hosts:\n    db1:\n"})
	require.Equal(t, []string{"site", "db"}, m.inventory.Groups["all"].Children)
	hosts, err := m.GetHosts("site")
	require.NoError(t, err)
	require.Len(t, hosts, 1)
}

func TestGroupedByEntryName(t *testing.T) {
	for _, key := range []string{"app", "alias"} {
		m := loadFiles(t, [2]string{"a.ini", "app\n"},
			[2]string{"b.yml", "groups: {web: {hosts: {" + key + ": {name: app}}}}"})
		require.False(t, m.IsHostInGroup("app", "ungrouped"))
	}
}

func TestAnsibleGroupsWithoutHosts(t *testing.T) {
	for _, tc := range []struct{ groups, group string }{
		{"web: {vars: {tier: edge}}", "web"},
		{"site: {children: {web: {}}}", "site"},
		{"all: {}\npending:", "pending"},
	} {
		m := loadFiles(t, [2]string{"a.yml", tc.groups}, [2]string{"b.ini", "[web]\napp\n"})
		require.Contains(t, m.inventory.Groups, tc.group)
		switch tc.group {
		case "site":
			require.True(t, m.IsHostInGroup("app", "site"))
		case "web":
			require.Equal(t, "edge", m.inventory.Groups["web"].Vars["tier"])
		}
	}
}

func TestAnsibleGroupsNeedAHost(t *testing.T) {
	dir, log := t.TempDir(), logger.New(false)
	writeFiles(t, dir, map[string]string{"a.yml": "web: {vars: {tier: edge}}", "empty.ini": "[empty]\n"})
	p := parser.NewEnhancedParser(nil, log)
	loader := NewMultiSourceLoader(p, log, newMockCache(), 0)
	_, err := loader.LoadFromMultipleSources(t.Context(), []string{dir})
	require.ErrorContains(t, err, "no valid hosts found in Ansible inventory")
	err = NewManager(p, log, newMockCache()).LoadInventory(t.Context(), filepath.Join(dir, "a.yml"))
	require.ErrorContains(t, err, "no valid hosts found in Ansible inventory")
	_, err = loader.LoadFromMultipleSources(t.Context(), []string{filepath.Join(dir, "empty.ini")})
	require.NoError(t, err)
}
