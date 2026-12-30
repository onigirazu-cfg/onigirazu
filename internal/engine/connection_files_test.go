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

// The expected settings are those ansible-core gives, except that an empty value
// leaves the setting to the groups and boss@app is our own way to give a login.
func TestHostSettingsInSeveralFiles(t *testing.T) {
	const ini = "[web]\napp ansible_host=192.0.2.1 ansible_user=deploy ansible_password=one tier=edge\n"
	const yml = "all: {children: {db: {hosts: {app: {ansible_host: 192.0.2.2, ansible_user: ops, ansible_become_password: two}}}}}\n"
	for _, tc := range []struct {
		name  string
		files []string // name, text
		want  []any    // address, user, port, password, become password
	}{
		{"a bare host", []string{"a.ini", ini, "b.ini", "[db]\napp\n"}, []any{"192.0.2.1", "deploy", 22, "one", ""}},
		{"INI, YAML", []string{"a.ini", ini, "b.yml", yml}, []any{"192.0.2.2", "ops", 22, "one", "two"}},
		{"YAML, INI", []string{"a.yml", yml, "b.ini", ini}, []any{"192.0.2.1", "deploy", 22, "one", "two"}},
		{"group variables of the later file", []string{"a.ini", ini, "b.ini", "[db]\napp\n[db:vars]\nansible_user=group\nansible_port=2201\n"}, []any{"192.0.2.1", "deploy", 2201, "one", ""}},
		{"a stronger name", []string{"a.ini", "[web]\napp ansible_ssh_user=strong\n", "b.ini", "[db]\napp ansible_user=weak\n"}, []any{"app", "strong", 22, "", ""}},
		{"a login in the name", []string{"a.yml", yml, "b.ini", "[web]\nboss@app\n"}, []any{"192.0.2.2", "boss", 22, "", "two"}},
		{"after a login in the name", []string{"a.ini", "[web]\nboss@app\n", "b.yml", yml}, []any{"192.0.2.2", "ops", 22, "", "two"}},
		{"the first port in the name", []string{"a.ini", "[web]\napp:2201\n", "b.ini", "[db]\napp:2202\n"}, []any{"app", "", 2201, "", ""}},
		{"a later port in the name", []string{"a.ini", "[web]\napp\n", "b.ini", "[db]\napp:2202\n"}, []any{"app", "", 22, "", ""}},
		{"ansible_port after a port in the name", []string{"a.ini", "[web]\napp:2201\n", "b.ini", "[db]\napp:2202 ansible_port=2203\n"}, []any{"app", "", 2203, "", ""}},
		{"an empty value", []string{"a.ini", ini, "b.ini", "[db]\napp ansible_password=''\n[db:vars]\nansible_password=group\n"}, []any{"192.0.2.1", "deploy", 22, "group", ""}},
		{"an empty user after a login in the name", []string{"a.ini", "[web]\ndeploy@app\n", "b.ini", "[db]\napp ansible_user=''\n[db:vars]\nansible_user=ops\n"}, []any{"app", "ops", 22, "", ""}},
		{"a login after an emptied name", []string{"a.ini", "[web]\napp onigirazu_user=old\n", "b.ini", "[db]\napp onigirazu_user=''\n[web]\ndeploy@app\n[web:vars]\nansible_user=ops\n"}, []any{"app", "deploy", 22, "", ""}},
		{"a null user after a login in the name", []string{"a.ini", "[web]\ndeploy@app\n", "b.yml", "all: {children: {db: {hosts: {app: {ansible_ssh_user: null}}}}}"}, []any{"app", "deploy", 22, "", ""}},
		{"a null port", []string{"a.yml", "all: {children: {web: {hosts: {app1: {ansible_port: 2201}}}}}", "b.yml", "all: {children: {db: {hosts: {'app[1:1]:2202': {ansible_port: null}}}}}"}, []any{"app1", "", 22, "", ""}},
		{"an empty port", []string{"a.ini", "[web]\napp:2201\n", "b.ini", "[db]\napp:2202 ansible_port=\n"}, []any{"app", "", 2201, "", ""}},
		{"a stronger name than the login", []string{"a.ini", "[web]\napp ansible_ssh_user=strong\n", "b.ini", "[db]\nboss@app\n[db:vars]\nonigirazu_user=group\n"}, []any{"app", "group", 22, "", ""}},
		{"a template", []string{"a.ini", ini, "b.ini", "[db]\napp login=late ansible_user=\"{{ login }}\"\n"}, []any{"192.0.2.1", "late", 22, "one", ""}},
		{"host_vars", []string{"a.ini", ini, "b.yml", yml, "host_vars/app.yml", "ansible_user: file\nansible_password: rotated\n"}, []any{"192.0.2.2", "file", 22, "rotated", "two"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(dir, "host_vars"), 0o700))
			var paths []string
			for i := 0; i < len(tc.files); i += 2 {
				path := filepath.Join(dir, tc.files[i])
				require.NoError(t, os.WriteFile(path, []byte(tc.files[i+1]), 0o600))
				if filepath.Dir(tc.files[i]) == "." {
					paths = append(paths, path)
				}
			}
			log := logger.New(false)
			e, _, _, _, _, _ := createTestEngine()
			e.templateEngine = template.NewEngine()
			p := parser.NewEnhancedParser(nil, log)
			inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), paths)
			require.NoError(t, err)
			m := inventory.NewManager(p, log, nil)
			require.NoError(t, m.SetInventory(inv))
			for _, pattern := range []string{"all", "web", "db", "app*"} {
				hosts, err := m.GetHosts(pattern)
				require.NoError(t, err)
				require.Len(t, hosts, 1, pattern)
				h, err := e.resolveConnection(t.Context(), hosts[0], nil)
				require.NoError(t, err)
				require.Equal(t, tc.want, []any{h.Address, h.User, h.Port, h.Password, h.BecomePassword}, pattern)
			}
		})
	}
}
