package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/stretchr/testify/require"
)

// A host written in several groups of an INI file is one host.
func TestIniRepeatedHost(t *testing.T) {
	const full = "app ansible_host=192.0.2.1 ansible_user=deploy ansible_port=2201 ansible_password=secret tier=edge"
	for _, tc := range []struct {
		name, text, address, user, password string
		port                                int
		tier                                any
	}{
		{"bare later", "[web]\n" + full + "\n[db]\napp\n", "192.0.2.1", "deploy", "secret", 2201, "edge"},
		{"bare earlier", "[db]\napp\n[web]\n" + full + "\n", "192.0.2.1", "deploy", "secret", 2201, "edge"},
		{"bare with group variables", "[web]\n" + full + "\n[db]\napp # note\n[db:vars]\nansible_user=group\nansible_port=2299\n", "192.0.2.1", "deploy", "secret", 2201, "edge"},
		{"in all", "[all]\n" + full + "\n[web]\napp\n[db]\napp\n", "192.0.2.1", "deploy", "secret", 2201, "edge"},
		{"later wins", "[web]\n" + full + "\n[db]\napp ansible_user=ops tier=core\n", "192.0.2.1", "ops", "secret", 2201, "core"},
		{"user before the name, a later port in the name is ignored", "[web]\n" + full + "\n[db]\nops@app:22\n", "192.0.2.1", "ops", "secret", 2201, "edge"},
		{"open quote", "[web]\n" + full + " note=bob's\n[db]\napp ansible_user=ops # its owner\n", "192.0.2.1", "ops", "secret", 2201, "edge"},
		{"quote in the user", "[web]\n" + full + "\n[db]\no'connor@app ansible_host=192.0.2.2\n[db:vars]\nansible_host=192.0.2.9\n", "192.0.2.2", "o'connor", "secret", 2201, "edge"},
		{"setting inside a note", "[web]\n" + full + "\n[db]\napp note=\"check ansible_user=backup ansible_port=1 before\"\n", "192.0.2.1", "deploy", "secret", 2201, "edge"},
		{"address inside a note", "[web]\n" + full + "\n[db]\napp note=\"use ansible_host=192.0.2.9 here\"\n", "192.0.2.1", "deploy", "secret", 2201, "edge"},
		{"address inside a note of the first line", "[web]\napp note=\"was ansible_host=192.0.2.9 before\" tier=edge\n[db]\napp ansible_host=192.0.2.1 ansible_user=ops ansible_port=2201 ansible_password=secret\n[x]\napp\n", "192.0.2.1", "ops", "secret", 2201, "edge"},
		{"first line has them", "[web]\nops@app:2202 ansible_host=192.0.2.1\n[db]\napp ansible_password=secret\n", "192.0.2.1", "ops", "secret", 2202, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "hosts.ini")
			require.NoError(t, os.WriteFile(path, []byte(tc.text), 0o600))
			log := logger.New(false)
			p := parser.NewEnhancedParser(nil, log)
			inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{path})
			require.NoError(t, err)
			m := inventory.NewManager(p, log, nil)
			require.NoError(t, m.SetInventory(inv))
			e, _, _, _, _, _ := createTestEngine()
			e.templateEngine = template.NewEngine()
			for _, pattern := range []string{"web", "db", "all", "app"} {
				hosts, err := m.GetHosts(pattern)
				require.NoError(t, err)
				require.Len(t, hosts, 1)
				require.Equal(t, tc.tier, hosts[0].Vars["tier"], pattern)
				require.NotContains(t, hosts[0].Vars, "ansible_password", pattern)
				got, err := e.resolveConnection(t.Context(), hosts[0], nil)
				require.NoError(t, err)
				require.Equal(t, []any{tc.address, tc.user, tc.password, tc.port}, []any{got.Address, got.User, got.Password, got.Port}, pattern)
			}
		})
	}
}

func TestIniRepeatedHostTemplate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts.ini")
	require.NoError(t, os.WriteFile(path, []byte("[web]\napp ansible_user=deploy\n[db]\napp ansible_user={{login}}\n"), 0o600))
	inv, err := parser.NewEnhancedParser(nil, logger.New(false)).ParseInventory(t.Context(), path)
	require.NoError(t, err)
	for _, group := range []string{"web", "db"} {
		app := inv.Groups[group].Hosts["app"]
		require.Equal(t, "{{login}}", app.User)
		require.Equal(t, "{{login}}", app.HostLine["ansible_user"], "the replaced login must not come back")
	}
}

func TestIniIPv6HostsStayApart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts.ini")
	require.NoError(t, os.WriteFile(path, []byte("[east]\n2001:db8::1 ansible_host=2001:db8::1\n[west]\n2001:db8::2 ansible_host=2001:db8::2\n"), 0o600))
	inv, err := parser.NewEnhancedParser(nil, logger.New(false)).ParseInventory(t.Context(), path)
	require.NoError(t, err)
	for group, address := range map[string]string{"east": "2001:db8::1", "west": "2001:db8::2"} {
		require.Len(t, inv.Groups[group].Hosts, 1)
		for _, host := range inv.Groups[group].Hosts {
			require.Equal(t, address, host.Address)
		}
	}
}

// A value of a later file wins in every group of the host.
func TestIniRepeatedHostLaterFile(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for name, text := range map[string]string{
		"a.ini": "[alpha]\napp tier=one ansible_ssh_user=deploy\n[zulu]\napp\n",
		"b.ini": "[middle]\napp tier=two ansible_ssh_user=ops\n",
		"c.ini": "[target]\napp tier=three\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600))
	}
	for _, name := range []string{"a.ini", "b.ini", "c.ini"} {
		paths = append(paths, filepath.Join(dir, name))
	}
	log := logger.New(false)
	p := parser.NewEnhancedParser(nil, log)
	inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), paths)
	require.NoError(t, err)
	m := inventory.NewManager(p, log, nil)
	require.NoError(t, m.SetInventory(inv))
	e, _, _, _, _, _ := createTestEngine()
	e.templateEngine = template.NewEngine()
	for _, pattern := range []string{"all", "alpha", "zulu", "middle", "target"} {
		hosts, err := m.GetHosts(pattern)
		require.NoError(t, err)
		require.Len(t, hosts, 1)
		require.Equal(t, "three", hosts[0].Vars["tier"], pattern)
		got, err := e.resolveConnection(t.Context(), hosts[0], nil)
		require.NoError(t, err)
		require.Equal(t, "ops", got.User, pattern)
	}
}

func TestIniSourcesAndSingleLines(t *testing.T) {
	for _, tc := range []struct {
		name, pattern string
		files         [][2]string
		tier          any
		user          string
	}{
		{"IPv6 names", "beta", [][2]string{
			{"a.ini", "[alpha]\n2001:db8::1 ansible_host=2001:db8::1 tier=one\n[beta]\n2001:db8::2 ansible_host=2001:db8::2 tier=two\n"},
			{"b.ini", "[alpha]\n2001:db8::1 ansible_host=2001:db8::1 tier=three\n"},
		}, "two", ""},
		{"IPv4 host with the cut name of an IPv6 one", "beta", [][2]string{
			{"a.ini", "[alpha]\n2001:db8::1 ansible_host=2001:db8::1 tier=one\n[beta]\n2001:db8::2 ansible_host=2001:db8::2 tier=two\n"},
			{"b.ini", "[v4]\n2001 ansible_host=192.0.2.1 tier=three\n"},
		}, "two", ""},
		{"IPv6 address of a named host", "zulu", [][2]string{
			{"a.ini", "[alpha]\napp tier=one\n[zulu]\napp\n"},
			{"b.ini", "[middle]\napp ansible_host=2001:db8::1 tier=two\n"},
		}, "two", ""},
		{"native parent and child after INI", "target", [][2]string{
			{"a.ini", "[seed]\napp tier=base\n[target]\napp\n"},
			{"b.yml", "groups:\n  zulu:\n    children: [middle]\n    hosts:\n      app:\n        vars: {tier: parent}\n  middle:\n    hosts:\n      app:\n        vars: {tier: child}\n"},
		}, "child", ""},
		{"quoted user on a further line", "zulu", [][2]string{
			{"a.ini", "[alpha]\napp\n[zulu]\ndeploy@app ansible_user=\"deploy\"\n[zulu:vars]\nansible_user=fallback\n"},
		}, nil, "deploy"},
		{"bracketed IPv6", "west", [][2]string{
			{"a.ini", "[east]\n[2001:db8::1]:2201 tier=east\n[west]\nops@[2001:db8::2]:2201 tier=west\n"},
			{"b.ini", "[east]\n[2001:db8::1]:2201 tier=updated\n"},
		}, "west", "ops"},
		{"another machine under the same key", "blue", [][2]string{
			{"a.ini", "[blue]\napp ansible_host=192.0.2.1 ansible_ssh_user=deploy tier=blue\n"},
			{"b.yml", "groups:\n  green:\n    hosts:\n      app:\n        name: green.example.com\n        address: 192.0.2.2\n        vars: {ansible_ssh_user: backup, tier: green}\n"},
		}, "blue", "deploy"},
		{"hierarchy in the earlier file", "target", [][2]string{
			{"a.ini", "[target]\napp tier=child\n[zulu:children]\nalpha\n[alpha]\n"},
			{"b.yml", "groups:\n  alpha:\n    hosts:\n      app:\n        vars: {tier: child}\n  zulu:\n    hosts:\n      app:\n        vars: {tier: parent}\n"},
		}, "child", ""},
		{"own name, same machine", "web", [][2]string{
			{"a.ini", "[web]\napp ansible_host=192.0.2.10 tier=canary\n"},
			{"b.yml", "groups:\n  monitored:\n    hosts:\n      app:\n        name: app.example.com\n        address: 192.0.2.10\n        vars: {tier: stable}\n"},
		}, "stable", ""},
		{"apostrophe before a setting", "monitored", [][2]string{
			{"a.ini", "[web]\napp note=worker's ansible_user=deploy label=\"production\"\n[monitored]\napp\n"},
		}, nil, "deploy"},
		{"siblings with a parent in the earlier file", "target", [][2]string{
			{"a.ini", "[target]\napp tier=base\n[zulu:children]\nalpha\nbeta\n[alpha]\n[beta]\n"},
			{"b.yml", "groups:\n  alpha:\n    hosts:\n      app:\n        vars: {tier: canary}\n  beta:\n    hosts:\n      app:\n        vars: {tier: stable}\n"},
		}, "stable", ""},
		{"deeper native group wins over a later name", "target", [][2]string{
			{"a.ini", "[target]\napp tier=base\n"},
			{"b.yml", "groups:\n  alpha:\n    children: [beta]\n  beta:\n    hosts:\n      app:\n        vars: {tier: deep}\n  zulu:\n    hosts:\n      app:\n        vars: {tier: top}\n"},
		}, "deep", ""},
		{"native YAML after INI", "zulu", [][2]string{
			{"a.ini", "[alpha]\napp tier=production\n[zulu]\napp\n"},
			{"b.yml", "groups:\n  middle:\n    hosts:\n      app:\n        vars: {tier: staging}\n"},
		}, "staging", ""},
		{"quoted user on one line", "web", [][2]string{
			{"a.ini", "[web]\ndeploy@app ansible_user=\"deploy\"\n[web:vars]\nansible_user=fallback\n"},
		}, nil, "deploy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			var paths []string
			for _, file := range tc.files {
				paths = append(paths, filepath.Join(dir, file[0]))
				require.NoError(t, os.WriteFile(paths[len(paths)-1], []byte(file[1]), 0o600))
			}
			log := logger.New(false)
			p := parser.NewEnhancedParser(nil, log)
			inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), paths)
			require.NoError(t, err)
			m := inventory.NewManager(p, log, nil)
			require.NoError(t, m.SetInventory(inv))
			hosts, err := m.GetHosts(tc.pattern)
			require.NoError(t, err)
			require.Len(t, hosts, 1)
			require.Equal(t, tc.tier, hosts[0].Vars["tier"])
			e, _, _, _, _, _ := createTestEngine()
			e.templateEngine = template.NewEngine()
			got, err := e.resolveConnection(t.Context(), hosts[0], nil)
			require.NoError(t, err)
			require.Equal(t, tc.user, got.User)
		})
	}
}

func TestIniIPv6Names(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hosts.ini")
	require.NoError(t, os.WriteFile(path, []byte("[a]\n2001:db8::1 tier=one\n[b]\nops@[2001:db8::2]:2201\n[c]\n2001:db8::1\n"), 0o600))
	inv, err := parser.NewEnhancedParser(nil, logger.New(false)).ParseInventory(t.Context(), path)
	require.NoError(t, err)
	one, two := inv.Groups["c"].Hosts["2001:db8::1"], inv.Groups["b"].Hosts["2001:db8::2"]
	require.NotNil(t, one)
	require.NotNil(t, two)
	require.Equal(t, []any{"2001:db8::1", 22, "one"}, []any{one.Address, one.Port, one.Vars["tier"]})
	require.Equal(t, []any{"2001:db8::2", 2201, "ops"}, []any{two.Address, two.Port, two.User})
}
