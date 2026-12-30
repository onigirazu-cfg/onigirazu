package inventory

import (
	"testing"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestGetHostsPatterns(t *testing.T) {
	m := createTestManager()
	hosts := []types.Host{{Name: "web3"}, {Name: "web1"}, {Name: "db1"}}
	require.NoError(t, m.SetInventory(&types.Inventory{Hosts: hosts, Groups: map[string]*types.Group{
		"web": {Name: "web", Hosts: map[string]*types.Host{"web1": &hosts[1], "web3": &hosts[0]}},
		"db":  {Name: "db", Hosts: map[string]*types.Host{"web3": &hosts[0], "db1": &hosts[2]}},
	}}))
	for pattern, want := range map[string][]string{
		"web:&db":       {"web3"},
		"!web3":         {"web1", "db1"},
		"web[0]":        {"web3"},
		"web:localhost": {"web3", "web1", "localhost"},
	} {
		got, err := m.GetHosts(pattern)
		require.NoError(t, err)
		var names []string
		for _, h := range got {
			names = append(names, h.Name)
			if h.Name == "localhost" {
				require.Equal(t, "local", h.Vars["onigirazu_connection"])
			}
		}
		require.Equal(t, want, names, pattern)
	}
	got, err := m.GetHosts("web:!~[")
	require.ErrorContains(t, err, "~[")
	require.Empty(t, got)
}

func TestExplicitLocalhostInPattern(t *testing.T) {
	m := createTestManager()
	require.NoError(t, m.SetInventory(&types.Inventory{Groups: map[string]*types.Group{
		"db": {Name: "db", Hosts: map[string]*types.Host{"control": {Name: "localhost", Address: "192.0.2.1"}}},
	}}))
	for pattern, address := range map[string]string{"localhost": "192.0.2.1", "missing:localhost": "192.0.2.1", "db:missing": "192.0.2.1"} {
		hosts, err := m.GetHosts(pattern)
		require.NoError(t, err)
		require.Len(t, hosts, 1)
		require.Equal(t, address, hosts[0].Address, pattern)
	}
}

func TestPatternKeepsTheEntryOfItsGroup(t *testing.T) {
	m := createTestManager()
	require.NoError(t, m.SetInventory(&types.Inventory{Groups: map[string]*types.Group{
		"blue":  {Name: "blue", Hosts: map[string]*types.Host{"app": {Name: "app", Address: "192.0.2.1"}}},
		"green": {Name: "green", Hosts: map[string]*types.Host{"app": {Name: "app", Address: "192.0.2.2"}}},
	}}))
	for pattern, address := range map[string]string{
		"green": "192.0.2.2", "green:!missing": "192.0.2.2", "all,green": "192.0.2.1", "green,all": "192.0.2.2", "blue:&green": "192.0.2.1", "app:missing": "192.0.2.1",
	} {
		hosts, err := m.GetHosts(pattern)
		require.NoError(t, err)
		require.Len(t, hosts, 1)
		require.Equal(t, address, hosts[0].Address, pattern)
	}
}

func TestLocalhostVariables(t *testing.T) {
	for _, tc := range []struct {
		group, address, user, connection string
		port                             int
	}{
		{"web", "192.0.2.9", "deploy", "ssh", 2222},
		{"all", "192.0.2.9", "deploy", "ssh", 2222},
		{"implicit", "127.0.0.1", "root", "local", 22},
	} {
		t.Run(tc.group, func(t *testing.T) {
			m := createTestManager()
			groups := map[string]*types.Group{
				"all": {Name: "all", Hosts: map[string]*types.Host{}, Vars: map[string]any{
					"shared": true, "ansible_connection": "ssh", "ansible_host": "192.0.2.8", "ansible_port": 2222,
				}},
				"web": {Name: "web", Hosts: map[string]*types.Host{}, Vars: map[string]any{"site": "example.com"}},
			}
			if g := groups[tc.group]; g != nil {
				g.Hosts["localhost"] = &types.Host{Name: "localhost", Vars: map[string]any{
					"ansible_host": "192.0.2.9", "ansible_user": "deploy",
				}}
			}
			require.NoError(t, m.SetInventory(&types.Inventory{Groups: groups}))
			for _, pattern := range []string{"localhost", "web:localhost"} {
				hosts, err := m.GetHosts(pattern)
				require.NoError(t, err)
				require.Len(t, hosts, 1, pattern)
				h := hosts[0]
				require.Equal(t, tc.address, h.Address)
				require.Equal(t, tc.port, h.Port)
				require.Equal(t, tc.user, h.User)
				require.Equal(t, tc.connection, h.Vars["ansible_connection"])
				require.Equal(t, true, h.Vars["shared"])
				if tc.group == "web" {
					require.Equal(t, "example.com", h.Vars["site"])
				}
			}
			for pattern, selected := range map[string]bool{
				"all": tc.group != "implicit", "*": tc.group != "implicit",
				"web:&localhost": tc.group == "web", "web:!localhost": false, "all:!localhost": false,
			} {
				hosts, err := m.GetHosts(pattern)
				require.NoError(t, err)
				require.Equal(t, selected, len(hosts) > 0, pattern)
			}
		})
	}
}
