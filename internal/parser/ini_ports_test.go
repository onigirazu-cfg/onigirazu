package parser

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// the ports are those ansible-inventory of ansible-core gives (none = 22)
func TestIniPortOfRepeatedHost(t *testing.T) {
	for _, tc := range []struct {
		text string
		port int
		warn bool
	}{
		{"[a]\nweb:23\n[b]\nweb:2222\n", 23, true},
		{"[a]\nweb\n[b]\nweb:2222\n", 22, true},
		{"[a]\nweb:2222\n[b]\nweb\n", 2222, false},
		{"[a]\nweb:2222\n[b]\nweb:2222\n", 2222, false},
		{"[a]\nweb ansible_port=5\n[b]\nweb:2222\n", 5, true},
		{"[a]\nweb:2222\n[b]\nweb ansible_port=5\n", 5, false},
		{"[a]\nweb\n[b]\nweb:2222 ansible_port=5\n[c]\nweb:7\n", 5, true},
		{"[a]\nweb[1:2]:23\n[b]\nweb[1:2]:2222\n", 23, true},
		{"[a]\nweb\n[b]\nweb:22\n", 22, true},
		{"[a]\nweb ansible_port=23\n[b]\nweb:23\n", 23, false},
		{"[a]\nweb:23\n[b]\n\"web:2222\"\n", 23, true},
		{"[a]\nweb ansible_ssh_port=2222\n[b]\nweb:2222\n", 2222, false},
		{"[a]\nweb ansible_port='{{ p }}' p=2222\n[b]\nweb:22\n", 22, true},
		{"[a]\n[2001:db8::1]:23\n[b]\nops@[2001:db8::1]:2222\n", 23, true},
	} {
		log := &iniWarningLog{}
		inv, err := NewInventoryParser(log).parseIniInventory([]byte(tc.text))
		require.NoError(t, err)
		for _, h := range inv.Hosts {
			assert.Equal(t, tc.port, h.Port, tc.text)
		}
		for _, g := range inv.Groups {
			for _, h := range g.Hosts {
				assert.Equal(t, tc.port, h.Port, "%s: %s", g.Name, tc.text)
			}
		}
		assert.Equal(t, tc.warn, strings.Contains(strings.Join(log.warnings, " "), "in the name is ignored"), tc.text)
	}
}
