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
		"db": {Name: "db", Hosts: map[string]*types.Host{"localhost": {Name: "localhost", Address: "192.0.2.1"}}},
	}}))
	for pattern, address := range map[string]string{"missing:localhost": "127.0.0.1", "db:missing": "192.0.2.1"} {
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
