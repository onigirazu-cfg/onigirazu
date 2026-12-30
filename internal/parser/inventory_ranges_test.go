package parser

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInventoryRanges(t *testing.T) {
	for _, tc := range []struct{ pattern, want string }{
		{"web[1:3]", "web1 web2 web3"},
		{"web[01:03].example.com", "web01.example.com web02.example.com web03.example.com"},
		{"web[09:11]", "web09 web10 web11"},
		{"web[1:9:3]", "web1 web4 web7"},
		{"web[:3]", "web0 web1 web2 web3"},
		{"web[1:03]", "web1 web2 web3"},
		{"web[0:2]", "web0 web1 web2"},
		{"web[0:10:5]", "web0 web5 web10"},
		{"db-[a:c]", "db-a db-b db-c"},
		{"web[a:c:2]", "weba webc"},
		{"web[z:B]", "webz webA webB"},
		{"r[1:2]n[1:2]", "r1n1 r1n2 r2n1 r2n2"},
		{"192.0.2.[1:3]", "192.0.2.1 192.0.2.2 192.0.2.3"},
		{"2001:db8::[1:3]", "2001:db8::1 2001:db8::2 2001:db8::3"},
	} {
		t.Run(tc.pattern, func(t *testing.T) {
			log := &iniWarningLog{}
			p := NewInventoryParser(log)
			inv, err := p.autoDetectAndParse([]byte(tc.pattern), "hosts")
			require.NoError(t, err)
			var names []string
			for _, h := range inv.Hosts {
				names = append(names, h.Name)
				require.Equal(t, 22, h.Port)
			}
			require.Equal(t, strings.Fields(tc.want), names)
			require.Empty(t, log.warnings)
		})
	}
}

func TestRangeAmongPlainHosts(t *testing.T) {
	log := &iniWarningLog{}
	p := NewInventoryParser(log)
	inv, err := p.autoDetectAndParse([]byte("first\nweb[1:2]:2222\nlast\n"), "hosts")
	require.NoError(t, err)
	require.Len(t, inv.Hosts, 4)
	require.Equal(t, "web1", inv.Hosts[1].Name)
	require.Equal(t, "web2", inv.Hosts[2].Name)
	require.Equal(t, 2222, inv.Hosts[1].Port)
	require.Equal(t, 2222, inv.Hosts[2].Port)
	require.Empty(t, log.warnings)
}

func TestInvalidInventoryRanges(t *testing.T) {
	for _, pattern := range []string{"[A:c]", "[1:]", "[001:3]", "[1:3:0]", "[a:3]", "[aa:ac]", "[1-3]", "[1]", "[1:3", "[1:2][a]", "[0:100000]", "[1:500][1:201]"} {
		log := &iniWarningLog{}
		p := NewInventoryParser(log)
		inv, err := p.parseIniInventory([]byte("[web]\nnode" + pattern + " label=private"))
		require.NoError(t, err)
		require.Len(t, inv.Hosts, 1, pattern)
		require.Equal(t, "node"+pattern, inv.Hosts[0].Name)
		require.NotContains(t, inv.Hosts[0].HostLine, "ansible_port")
		require.Equal(t, "private", inv.Hosts[0].Vars["label"])
		require.Len(t, log.warnings, 1, pattern)
		require.Contains(t, log.warnings[0], "line 2")
		require.Contains(t, log.warnings[0], "range")
		require.NotContains(t, log.warnings[0], "node")
		require.NotContains(t, log.warnings[0], "private")
	}
	names, err := expandHostRange("r[1:500]n[1:200]")
	require.NoError(t, err)
	require.Len(t, names, 100000)
}

// Brackets that are no range change nothing.
func TestBracketsWithoutRange(t *testing.T) {
	log := &iniWarningLog{}
	p := NewInventoryParser(log)
	inv, err := p.parseIniInventory([]byte("[web]\n192.0.2.10#rack[3:1]\nweb[1:2]#old[a]\n[2001:db8::1]:2222 x=1\n"))
	require.NoError(t, err)
	var names []string
	for _, h := range inv.Hosts {
		names = append(names, h.Name)
	}
	require.Equal(t, []string{"192.0.2.10", "web1", "web2", "2001:db8::1"}, names)
	require.Equal(t, 2222, inv.Hosts[3].Port)
	require.Empty(t, log.warnings)

	inv, err = p.autoDetectAndParse([]byte("192.0.2.10:2201\n192.0.2.10:2202\nweb.example.com#[rack]\n"), "hosts")
	require.NoError(t, err)
	require.Equal(t, 2201, inv.Hosts[0].Port, "still a simple list")

	inv, err = p.parseYamlInventory([]byte("z: {hosts: {'[2001:db8::1]:2222': {}, common: {role: z}}}\na: {hosts: {common: {role: a}}}\n"))
	require.NoError(t, err)
	require.Equal(t, "a", inv.Groups["a"].Hosts["common"].Vars["role"], "the group written below wins")
}

// Ansible gives such a range no hosts and reads on.
func TestReversedInventoryRange(t *testing.T) {
	for _, text := range []string{
		"[web]\nnode[3:1]\nr[2:1]n[1:2]\nlast\n",
		"web:\n  hosts:\n    \"node[3:1]\":\n    \"r[2:1]n[1:2]\":\n    last:\n",
	} {
		log := &iniWarningLog{}
		inv, err := NewInventoryParser(log).autoDetectAndParse([]byte(text), "hosts")
		require.NoError(t, err)
		require.Len(t, inv.Hosts, 1, text)
		require.Equal(t, "last", inv.Hosts[0].Name)
		require.Len(t, log.warnings, 2, "%v", log.warnings)
	}
}

func TestIniRangeLines(t *testing.T) {
	p := NewInventoryParser(&iniWarningLog{})
	for _, tc := range []struct{ lines, x string }{
		{"web[1:3] x=1\nweb2 x=2 y=3", "2"},
		{"web2 x=2 y=3\nweb[1:3] x=1", "1"},
	} {
		inv, err := p.autoDetectAndParse([]byte(tc.lines), "hosts")
		require.NoError(t, err)
		hosts := inv.Groups["ungrouped"].Hosts
		require.Len(t, hosts, 3)
		require.Equal(t, tc.x, fmt.Sprint(hosts["web2"].Vars["x"]))
		require.Equal(t, 3, hosts["web2"].Vars["y"])
	}
	inv, err := p.parseIniInventory([]byte(`[web]
"deploy@web[1:2]:2222" label="rack [1:2]"
[web:children]
db[1:2]
[web:vars]
region=zone[1:2]`))
	require.NoError(t, err)
	g := inv.Groups["web"]
	require.Equal(t, []string{"db[1:2]"}, g.Children)
	require.Equal(t, "zone[1:2]", g.Vars["region"])
	for _, name := range []string{"web1", "web2"} {
		h := g.Hosts[name]
		require.NotNil(t, h)
		require.Equal(t, "deploy", h.User)
		require.Equal(t, 2222, h.HostLine["ansible_port"])
		require.Equal(t, "rack [1:2]", h.Vars["label"])
	}
}

func TestAnsibleYAMLRangeOrder(t *testing.T) {
	p := NewInventoryParser(&iniWarningLog{})
	for _, root := range []string{"all", "web"} {
		inv, err := p.parseYamlInventory([]byte(root + `:
  hosts:
    z:
    "web[1:2]:2222":
      labels: [{zone: east}]
    web2: {ansible_port: 2202}
    "db[a:b]:2222": {ansible_port: 2203}
    "2001:db8::[1:2]":
    "a:2204":
`))
		require.NoError(t, err)
		var names []string
		for _, h := range inv.Hosts {
			names = append(names, h.Name)
		}
		require.Equal(t, strings.Fields("z web1 web2 dba dbb 2001:db8::1 2001:db8::2 a:2204"), names)
		require.Equal(t, 2222, inv.Hosts[1].Port)
		require.Equal(t, 2202, inv.Hosts[2].Port)
		require.Equal(t, 2203, inv.Hosts[3].Port)
		labels := func(i int) map[string]interface{} {
			return inv.Hosts[i].Vars["labels"].([]interface{})[0].(map[string]interface{})
		}
		labels(1)["zone"] = "west"
		require.Equal(t, "east", labels(2)["zone"])
	}
	inv, err := p.parseAnsibleTree(map[string]interface{}{"hosts": map[string]interface{}{"web[1:2]": nil}})
	require.NoError(t, err)
	require.Equal(t, "web[1:2]", inv.Hosts[0].Name)
}
