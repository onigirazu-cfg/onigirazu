package inventory

import (
	"testing"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

// A host with entries in several groups must not depend on map order.
func TestSameHostEntryEveryTime(t *testing.T) {
	for range 50 {
		m := setupTestManager(t)
		require.NoError(t, m.SetInventory(&types.Inventory{Groups: map[string]*types.Group{
			"all": {Name: "all", Hosts: map[string]*types.Host{"node": {Name: "node"}}},
			"web": {Name: "web", Hosts: map[string]*types.Host{"node": {Name: "node", User: "web"}}},
			"db":  {Name: "db", Hosts: map[string]*types.Host{"node": {Name: "node", User: "db"}}},
		}}))
		for _, pattern := range []string{"all", "no*"} {
			hosts, err := m.GetHosts(pattern)
			require.NoError(t, err)
			require.Len(t, hosts, 1)
			require.Equal(t, "db", hosts[0].User)
		}
		vars, ok := m.AnsibleHostVars("node")
		require.True(t, ok)
		require.Equal(t, "db", vars["ansible_user"])
	}
}
