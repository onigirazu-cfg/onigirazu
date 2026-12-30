package security

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func writePolicy(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "security-policy.json")
	require.NoError(t, os.WriteFile(path, []byte(body), 0600))
	return path
}

func TestDefaultPolicyAllowsEverything(t *testing.T) {
	v := NewSecurityValidator(DefaultSecurityConfig())
	tasks := []types.Task{
		{Module: "apt", Args: map[string]interface{}{"name": "nginx"}},
		{Module: "template", Args: map[string]interface{}{"dest": "/etc/nginx/nginx.conf"}},
		{Module: "shell", Args: map[string]interface{}{"cmd": "cd /srv && ls | wc -l; rm -rf /var/cache/app"}},
		{Module: "user", Args: map[string]interface{}{"name": "root"}},
		{Module: "script", Retries: 10, Timeout: 2 * time.Hour},
	}
	for _, task := range tasks {
		result := v.ValidateTask(task)
		assert.True(t, result.Valid, "%s: %v", task.Module, result.Error())
	}
}

func TestLoadPolicyFile(t *testing.T) {
	path := writePolicy(t, `{
  "_comment": "ignored",
  "allowed_modules": ["copy"],
  "allowed_directories": ["/srv"],
  "max_timeout": "10m",
  "strict": true
}`)
	cfg, err := LoadPolicyFile(path)
	require.NoError(t, err)
	assert.Equal(t, []string{"copy"}, cfg.AllowedModules)
	assert.Equal(t, 10*time.Minute, cfg.MaxTimeout)
	assert.True(t, cfg.Strict)
	assert.Empty(t, cfg.BlockedCommands, "unset keys keep permissive defaults")

	v := NewSecurityValidator(cfg)
	assert.False(t, v.ValidateTask(types.Task{Module: "apt"}).Valid)
	assert.False(t, v.ValidateTask(types.Task{Module: "copy", Args: map[string]interface{}{"dest": "/etc/x"}}).Valid)
	assert.True(t, v.ValidateTask(types.Task{Module: "copy", Args: map[string]interface{}{"dest": "/srv/x"}}).Valid)
}

func TestLoadPolicyFile_Errors(t *testing.T) {
	_, err := LoadPolicyFile(writePolicy(t, `{"allowed_modules": ["copy"],}`))
	assert.Error(t, err, "invalid JSON")

	_, err = LoadPolicyFile(writePolicy(t, `{"allowed_module": ["copy"]}`))
	assert.ErrorContains(t, err, "allowed_module")

	_, err = LoadPolicyFile(writePolicy(t, `{"max_timeout": "soon"}`))
	assert.Error(t, err)
}

func TestLoadPolicy_Resolution(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("HOME", dir)
	t.Setenv(PolicyEnvVar, "")

	cfg, source, err := LoadPolicy("")
	require.NoError(t, err)
	assert.Empty(t, source)
	assert.Empty(t, cfg.AllowedModules)

	require.NoError(t, os.WriteFile("security-policy.json", []byte(`{"allowed_modules": ["file"]}`), 0600))
	cfg, source, err = LoadPolicy("")
	require.NoError(t, err)
	assert.Equal(t, "security-policy.json", source)
	assert.Equal(t, []string{"file"}, cfg.AllowedModules)

	envPath := writePolicy(t, `{"allowed_modules": ["copy"]}`)
	t.Setenv(PolicyEnvVar, envPath)
	cfg, source, err = LoadPolicy("")
	require.NoError(t, err)
	assert.Equal(t, envPath, source)
	assert.Equal(t, []string{"copy"}, cfg.AllowedModules)

	_, _, err = LoadPolicy(filepath.Join(dir, "missing.json"))
	assert.Error(t, err, "an explicit path must exist")
}

func TestPolicy_HostsPortsAndFileTypes(t *testing.T) {
	v := NewSecurityValidator(SecurityConfig{AllowedHosts: []string{"10.0.0.*"}, AllowedPorts: []int{22}, AllowedFileTypes: []string{".conf"}})
	assert.NoError(t, v.ValidateHostAccess(types.Host{Name: "web", Address: "10.0.0.5", Port: 22}))
	assert.Error(t, v.ValidateHostAccess(types.Host{Name: "db", Address: "192.168.1.5"}))
	assert.Error(t, v.ValidateHostAccess(types.Host{Name: "web", Address: "10.0.0.5", Port: 2222}))

	assert.True(t, v.ValidateTask(types.Task{Module: "template", Args: map[string]interface{}{"dest": "/etc/app.conf"}}).Valid)
	assert.False(t, v.ValidateTask(types.Task{Module: "template", Args: map[string]interface{}{"dest": "/etc/app.sh"}}).Valid)
}

func TestLoadPolicyFile_RejectsUnsupportedKeys(t *testing.T) {
	_, err := LoadPolicyFile(writePolicy(t, `{"audit_enabled": true}`))
	assert.ErrorContains(t, err, "audit_enabled")
}

func TestPolicyWritePaths(t *testing.T) {
	v := NewSecurityValidator(SecurityConfig{AllowedDirectories: []string{"/srv/"}, BlockedDirectories: []string{"/srv/private/"}})
	for module, key := range map[string]string{
		"file": "path", "copy": "dest", "template": "dest", "lineinfile": "path",
		"blockinfile": "path", "replace": "path", "ini_file": "path", "get_url": "dest",
		"git": "dest", "subversion": "dest", "assemble": "dest", "unarchive": "dest",
		"archive": "dest", "tempfile": "path", "known_hosts": "path", "mount": "path",
		"sysctl": "sysctl_file", "yum_repository": "reposdir", "apt_key": "keyring",
		"systemd": "path", "config": "path", "pip": "virtualenv", "user": "home",
		"mysql_db": "target", "postgresql_db": "target",
	} {
		t.Run(module, func(t *testing.T) {
			args := map[string]any{}
			switch module {
			case "mysql_db", "postgresql_db":
				args["state"] = "dump"
			case "systemd":
				args["content"] = "unit"
			}
			check := func(path string) ValidationResult {
				args[key] = path
				return v.ValidateTask(types.Task{Module: module, Args: args})
			}
			assert.Contains(t, check("/srv/private/x").Error(), "blocked directory")
			assert.Contains(t, check("/srv-other/x").Error(), "not in allowed directories")
			assert.True(t, check("/srv/x").Valid)
		})
	}
	for module, key := range map[string]string{"stat": "path", "slurp": "src", "find": "paths", "fetch": "src"} {
		assert.True(t, v.ValidateTask(types.Task{Module: module, Args: map[string]any{key: "/srv/private/x"}}).Valid, module)
	}
}

func TestPolicyDirectories(t *testing.T) {
	valid := func(cfg SecurityConfig, path string) bool {
		return NewSecurityValidator(cfg).ValidateTask(types.Task{Module: "file", Args: map[string]any{"path": path}}).Valid
	}
	allowed := SecurityConfig{AllowedDirectories: []string{"/srv/"}}
	assert.True(t, valid(allowed, "/srv"))
	assert.False(t, valid(allowed, "/srv-other"))
	assert.True(t, valid(SecurityConfig{AllowedDirectories: []string{"/"}}, "/any/x"))
	assert.False(t, valid(SecurityConfig{AllowedDirectories: []string{""}}, "/any/x"))
	assert.False(t, valid(SecurityConfig{BlockedDirectories: []string{""}}, "/any/x"))
	blocked := SecurityConfig{BlockedDirectories: []string{"/etc/sudoers", "/boot/", "/etc/shadow"}}
	for _, path := range []string{"/etc/sudoers.d/x", "/boot", "/boot-other"} {
		assert.False(t, valid(blocked, path), path)
	}
	for _, cfg := range []SecurityConfig{allowed, blocked} {
		v := NewSecurityValidator(cfg)
		assert.Contains(t, v.ValidateTask(types.Task{Module: "file", Args: map[string]any{"path": "local/x"}}).Error(), "must be absolute")
	}
	for _, path := range []string{"~/x", "$DIR/x"} {
		assert.True(t, valid(blocked, path), "checked again once expanded")
		assert.False(t, valid(allowed, path), "must be written in full")
	}
	assert.False(t, valid(blocked, "$NOPE/../etc/shadow"))
	assert.False(t, valid(blocked, "a$-b"), "nothing to expand, so no second check")
	assert.True(t, NewSecurityValidator(SecurityConfig{BlockedCommands: []string{"rm -rf"}}).ValidateExpandedTask(
		types.Task{Module: "command", Args: map[string]any{"command": `echo r"m" -rf`}}).Valid, "expanded words are literal")
	for _, task := range []types.Task{
		{Module: "file", Args: map[string]any{"path": "$NOPE/x"}},
		{Module: "file", Args: map[string]any{"path": "~nobody-here/x"}},
	} {
		assert.False(t, NewSecurityValidator(blocked).ValidateExpandedTask(task).Valid, "still relative on the host")
	}
	assert.False(t, NewSecurityValidator(blocked).ValidateTask(types.Task{Module: "config", Args: map[string]any{"path": "~/x"}}).Valid,
		"config expands nothing")
	assert.True(t, NewSecurityValidator(blocked).ValidateTask(types.Task{Module: "archive",
		Args: map[string]any{"path": "/srv/x", "dest": "/etc/s[1].tgz", "remove": true}}).Valid, "dest is no pattern")
	for glob, ok := range map[string]bool{"/etc/shado*": false, "/etc/*": false, "/srv/.?/etc/x": false, "/srv/.*": false, "/srv/..*/etc/x": false, "/srv/a/.?/../../b": false, "/srv/*.log": true, "/srv/.cache*": true} {
		assert.Equal(t, ok, NewSecurityValidator(blocked).ValidateTask(types.Task{Module: "archive",
			Args: map[string]any{"path": glob, "dest": "/srv/a.tgz", "remove": true}}).Valid, glob)
	}
	v := NewSecurityValidator(blocked)
	assert.True(t, v.ValidatePlaybook(types.Playbook{FilePath: "play.yml"}).Valid)
	assert.True(t, v.ValidateFile("local/x", "read").Valid)
	r := v.ValidateTask(types.Task{Module: "copy", Args: map[string]any{"src": "files/shadow", "dest": "/etc"}})
	require.Len(t, r.Violations, 1)
	assert.Equal(t, "invalid_dest_path", r.Violations[0].Rule)
}

func TestPolicyCommandWords(t *testing.T) {
	v := NewSecurityValidator(SecurityConfig{BlockedCommands: []string{"rm -rf"}})
	for _, module := range []string{"command", "shell"} {
		check := func(cmd string) ValidationResult {
			return v.ValidateTask(types.Task{Module: module, Args: map[string]any{"cmd": cmd}})
		}
		for _, cmd := range []string{`r"m" -rf`, `r\m -rf`, "rm  -rf", "rm -rf", "rm -rf '"} {
			r := check(cmd)
			require.Len(t, r.Violations, 1, "%s %s", module, cmd)
			assert.Equal(t, "blocked_command", r.Violations[0].Rule)
		}
		assert.True(t, check(`echo "hello world"`).Valid)
		assert.False(t, check(`r"m" -rf '`).Valid)
		assert.Equal(t, module == "shell", check("echo rm\n-rf").Valid, "lines of a script are separate commands")
	}
	shell := types.Task{Module: "shell", Args: map[string]any{"cmd": "echo 'it\nis' ok\nr\"m\" \\\n-rf /x"}}
	assert.False(t, v.ValidateTask(shell).Valid)
	for _, cmd := range []string{`r"m" -rf / # don't`, "# don't\nr\"m\" -rf /", "echo 'a\nb'; r\"m\" -rf /", "echo 'a\nb' &&\nr\"m\" -rf /"} {
		assert.False(t, v.ValidateTask(types.Task{Module: "shell", Args: map[string]any{"cmd": cmd}}).Valid, cmd)
	}
}
