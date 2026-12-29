package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestMergeConnectionNames(t *testing.T) {
	native := func(fields string) string {
		return "hosts: [{name: app, " + fields + "}]\ngroups: {web: {hosts: {app: {}}}}\n"
	}
	source := func(name, value string) string {
		if name == "ansible_ssh_host_key_checking" {
			value = fmt.Sprint(value == "false")
		}
		if strings.HasPrefix(name, "ansible_") || strings.HasPrefix(name, "onigirazu_") {
			return "web: {hosts: {app: {" + name + ": " + value + "}}}\n"
		}
		return native(name + ": " + value)
	}
	check := func(t *testing.T, first, second string, field func(types.Host) any, want any) {
		t.Helper()
		dir := t.TempDir()
		paths := []string{filepath.Join(dir, "a.yml"), filepath.Join(dir, "b.yml")}
		require.NoError(t, os.WriteFile(paths[0], []byte(first), 0o600))
		require.NoError(t, os.WriteFile(paths[1], []byte(second), 0o600))
		log := logger.New(false)
		p := parser.NewEnhancedParser(nil, log)
		inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), paths)
		require.NoError(t, err)
		m := inventory.NewManager(p, log, nil)
		require.NoError(t, m.SetInventory(inv))
		e, _, _, _, _, _ := createTestEngine()
		e.templateEngine = template.NewEngine()
		for _, pattern := range []string{"web", "all"} {
			hosts, err := m.GetHosts(pattern)
			require.NoError(t, err)
			require.Len(t, hosts, 1)
			got, err := e.resolveConnection(t.Context(), hosts[0], nil)
			require.NoError(t, err)
			require.Equal(t, want, field(got), pattern)
		}
	}
	for _, tc := range []struct {
		names     string
		old, next any
		field     func(types.Host) any
	}{
		{"address onigirazu_host ansible_host", "192.0.2.1", "192.0.2.2", func(h types.Host) any { return h.Address }},
		{"user onigirazu_user ansible_user ansible_ssh_user", "first", "second", func(h types.Host) any { return h.User }},
		{"port onigirazu_port ansible_port ansible_ssh_port", 2201, 2202, func(h types.Host) any { return h.Port }},
		{"password onigirazu_password ansible_password ansible_ssh_pass", "first", "second", func(h types.Host) any { return h.Password }},
		{"key_file onigirazu_ssh_private_key_file ansible_ssh_private_key_file ansible_private_key_file", "/first", "/second", func(h types.Host) any { return h.KeyFile }},
		{"onigirazu_become_password ansible_become_password ansible_become_pass ansible_sudo_pass", "first", "second", func(h types.Host) any { return h.BecomePassword }},
		{"insecure_ignore_host_key onigirazu_insecure_ignore_host_key ansible_ssh_host_key_checking", true, false, func(h types.Host) any { return h.InsecureIgnoreHostKey }},
	} {
		names := strings.Fields(tc.names)
		for _, a := range names {
			for _, b := range names {
				if a != b {
					t.Run(a+"_"+b, func(t *testing.T) {
						check(t, source(a, fmt.Sprint(tc.old)), source(b, fmt.Sprint(tc.next)), tc.field, tc.next)
					})
				}
			}
		}
	}
	t.Run("group-only hosts", func(t *testing.T) {
		check(t, "groups: {web: {hosts: {app: {user: first, port: 2201}}}}", "groups: {db: {hosts: {app: {user: second}}}}",
			func(h types.Host) any { return []any{h.User, h.Port} }, []any{"second", 2201})
	})
	t.Run("bare repeat next to another group", func(t *testing.T) {
		check(t, source("ansible_user", "first, ansible_port: 2201, ansible_password: \"{{ 'first' }}\""),
			"groups:\n  web: {hosts: {app: {}}}\n  db: {hosts: {app: {user: second, port: 2202, password: second}}}\n",
			func(h types.Host) any { return []any{h.User, h.Port, h.Password} }, []any{"second", 2202, "second"})
	})
	t.Run("group value under the earlier name", func(t *testing.T) {
		for own, group := range map[string]string{"ansible_user": "onigirazu_user", "ansible_ssh_user": "ansible_user"} {
			check(t, "web: {vars: {"+group+": group}, hosts: {app: {"+group+": first}}}\n", "db: {hosts: {app: {"+own+": second}}}\n",
				func(h types.Host) any { return h.User }, "second")
		}
		check(t, "web: {vars: {onigirazu_port: 2200}, hosts: {app: {onigirazu_port: 2201}}}\n", "db: {hosts: {app: {ansible_port: 22}}}\n",
			func(h types.Host) any { return h.Port }, 22)
	})
	t.Run("explicit defaults", func(t *testing.T) {
		check(t, native("port: 2201, insecure_ignore_host_key: true"), native("port: 22, insecure_ignore_host_key: false"),
			func(h types.Host) any { return []any{h.Port, h.InsecureIgnoreHostKey} }, []any{22, false})
	})
	t.Run("template keeps other settings", func(t *testing.T) {
		check(t, source("ansible_password", "first, ansible_port: 2201, ansible_host: 192.0.2.1"), source("ansible_ssh_pass", "'{{ token }}', token: second"),
			func(h types.Host) any { return []any{h.Password, h.Port, h.Address} }, []any{"second", 2201, "192.0.2.1"})
	})
}

// The replaced password must not reach tasks, and host_vars still win.
func TestMergedPasswordsAndOverrides(t *testing.T) {
	for _, tc := range []struct{ a, b, hostVars, user, password, address string }{
		{"web: {hosts: {app: {ansible_ssh_pass: \"{{ 'old' }}\"}}}", "web: {hosts: {app: {ansible_password: secret}}}", "", "", "secret", "app"},
		{"web: {hosts: {app: {ansible_password: '{{ pw }}'}}}", "db: {hosts: {app: {ansible_ssh_pass: secret}}}", "", "", "secret", "app"},
		{"[web]\napp ansible_host=192.0.2.10 ansible_user=deploy ansible_password=old\n[web:vars]\nonigirazu_host=192.0.2.99\nonigirazu_user=group\nonigirazu_password=group\n",
			"db: {hosts: {app: {ansible_host: 192.0.2.11, ansible_ssh_user: ops, ansible_ssh_pass: secret}}}", "", "ops", "secret", "192.0.2.11"},
		{"web: {hosts: {app: {onigirazu_user: first, ansible_password: first}}}", "web: {hosts: {app: {ansible_ssh_user: second, ansible_password: '{{ token }}', token: other}}}",
			"ansible_ssh_user: rescue\nansible_password: override\n", "rescue", "override", "app"},
	} {
		dir := t.TempDir()
		first := filepath.Join(dir, "a.yml")
		if strings.HasPrefix(tc.a, "[") {
			first = filepath.Join(dir, "a.ini")
		}
		second := filepath.Join(dir, "b.yml")
		require.NoError(t, os.WriteFile(first, []byte(tc.a), 0o600))
		require.NoError(t, os.WriteFile(second, []byte(tc.b), 0o600))
		if tc.hostVars != "" {
			require.NoError(t, os.Mkdir(filepath.Join(dir, "host_vars"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "host_vars", "app.yml"), []byte(tc.hostVars), 0o600))
		}
		log := logger.New(false)
		p := parser.NewEnhancedParser(nil, log)
		inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{first, second})
		require.NoError(t, err)
		m := inventory.NewManager(p, log, nil)
		require.NoError(t, m.SetInventory(inv))
		e, _, _, _, _, _ := createTestEngine()
		e.templateEngine = template.NewEngine()
		for _, pattern := range []string{"web", "all"} {
			hosts, err := m.GetHosts(pattern)
			require.NoError(t, err)
			require.Len(t, hosts, 1)
			require.NotContains(t, fmt.Sprint(hosts[0].Vars), "secret", tc.b)
			got, err := e.resolveConnection(t.Context(), hosts[0], nil)
			require.NoError(t, err)
			require.Equal(t, []string{tc.user, tc.password, tc.address}, []string{got.User, got.Password, got.Address}, "%s, %s", tc.b, pattern)
		}
	}
}
