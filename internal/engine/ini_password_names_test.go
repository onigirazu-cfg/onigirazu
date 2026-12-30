package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/stretchr/testify/require"
)

// Passwords stay out of JSON listings and logs, whichever name they have and
// wherever they are set, and still reach the connection.
func TestPasswordsStayOutOfOutput(t *testing.T) {
	ssh := []string{"ansible_password", "ansible_ssh_pass", "ansible_ssh_password", "onigirazu_password", "password"}
	sudo := []string{"ansible_become_password", "ansible_become_pass", "ansible_sudo_pass", "onigirazu_become_password"}
	for i, name := range slices.Concat(ssh, sudo, []string{"routeros_api_password", "onigirazu_ssh_pass", "onigirazu_become_pass"}) {
		for _, place := range []string{"line", "group", "host_vars", "group_vars"} {
			t.Run(name+" "+place, func(t *testing.T) {
				secret := "s3cret-" + name + "-" + place
				dir := t.TempDir()
				write := func(file, data string) {
					require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, file)), 0o700))
					require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte(data), 0o600))
				}
				line, group := "node", ""
				switch place {
				case "line":
					line += " " + name + "=" + secret
				case "group":
					group = "[web:vars]\n" + name + "=" + secret + "\n"
				case "host_vars":
					write("host_vars/node.yml", name+": "+secret+"\n")
				case "group_vars":
					write("group_vars/web.yml", name+": "+secret+"\n")
				}
				write("hosts.ini", "[web]\n"+line+"\n"+group)
				log := logger.New(false)
				p := parser.NewEnhancedParser(nil, log)
				inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{filepath.Join(dir, "hosts.ini")})
				require.NoError(t, err)
				m := inventory.NewManager(p, log, nil)
				require.NoError(t, m.SetInventory(inv))
				require.NotContains(t, logger.Scrub("value "+secret), secret)

				vars, ok := m.AnsibleHostVars("node")
				require.True(t, ok)
				for _, listing := range []any{vars, m.AnsibleList()} {
					data, err := json.Marshal(listing)
					require.NoError(t, err)
					require.NotContains(t, string(data), secret)
				}

				e, _, _, _, _, _ := createTestEngine()
				e.templateEngine = template.NewEngine()
				hosts, err := m.GetHosts("web")
				require.NoError(t, err)
				require.Len(t, hosts, 1)
				got, err := e.resolveConnection(t.Context(), hosts[0], nil)
				require.NoError(t, err)
				if i < len(ssh) {
					require.Equal(t, secret, got.Password)
				} else if i < len(ssh)+len(sudo) {
					require.Equal(t, secret, got.BecomePassword)
				}
			})
		}
	}
}
