package types

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWritePaths(t *testing.T) {
	for _, tt := range []struct {
		module string
		args   map[string]any
		want   []string
	}{
		{"ansible.builtin.lineinfile", map[string]any{"destfile": "/x"}, []string{"/x"}},
		{"file", map[string]any{"name": "/x", "path": "/y"}, []string{"/y"}},
		{"mount", map[string]any{"name": "/x"}, []string{"/x"}},
		{"mount", map[string]any{"path": "none", "fstype": "swap"}, nil},
		{"file", map[string]any{"path": []any{"", "/x", nil, 1, "/y"}}, []string{"/x", "1", "/y"}},
		{"file", map[string]any{"path": 1}, []string{"1"}},
		{"stat", map[string]any{"path": "/x"}, nil},
		{"archive", map[string]any{"path": "/x,/y", "dest": "/z"}, []string{"/z"}},
		{"archive", map[string]any{"path": "/x,/y", "remove": " OFF "}, nil},
		{"archive", map[string]any{"path": "/x,,/y", "remove": "unknown", "dest": "/z"}, []string{"/z", "/x", "/y"}},
		{"archive", map[string]any{"path": []string{"/x,/y", "", "/z"}, "remove": true}, []string{"/x,/y", "/z"}},
		{"mysql_db", map[string]any{"target": "/x", "state": "import"}, nil},
		{"postgresql_db", map[string]any{"target": "/x"}, nil},
		{"mysql_db", map[string]any{"target": "/x", "state": "dump"}, []string{"/x"}},
		{"postgresql_db", map[string]any{"target": "/x", "state": "dump"}, []string{"/x"}},
		{"user", map[string]any{"home": "/x", "create_home": "0"}, nil},
		{"user", map[string]any{"home": "/x", "create_home": false, "move_home": " Yes "}, []string{"/x"}},
		{"user", map[string]any{"home": "/x"}, []string{"/x"}},
		{"systemd", map[string]any{"path": "/x"}, nil},
		{"systemd", map[string]any{"path": "/x", "state": "present", "content": ""}, nil},
		{"systemd", map[string]any{"path": "/x", "content": "unit"}, []string{"/x"}},
		{"systemd", map[string]any{"path": "/x", "state": "absent"}, []string{"/x"}},
		{"config", map[string]any{"path": "/x"}, []string{"/x"}},
		{"config", map[string]any{"path": "/x", "action": "set"}, []string{"/x"}},
		{"config", map[string]any{"path": "/x", "action": "merge"}, []string{"/x"}},
		{"config", map[string]any{"path": "/x", "action": "delete"}, []string{"/x"}},
		{"config", map[string]any{"path": "/x", "action": "restore", "backup_path": "/y"}, []string{"/x"}},
		{"config", map[string]any{"path": "/x", "action": "backup"}, []string{"/x"}},
		{"config", map[string]any{"path": "/x", "action": "get"}, nil},
		{"config", map[string]any{"path": "/x", "action": "validate"}, nil},
		{"copy", map[string]any{"dest": "/x", "src": "files/y"}, []string{"/x", "/x/y"}},
		{"copy", map[string]any{"dest": "/x/", "src": "files/"}, []string{"/x/"}},
		{"copy", map[string]any{"dest": "/x"}, []string{"/x"}},
		{"template", map[string]any{"dest": "/x", "src": "files/y"}, []string{"/x"}},
		{"yum_repository", map[string]any{"reposdir": "/x", "name": "n"}, []string{"/x", "/x/n.repo"}},
		{"yum_repository", map[string]any{"reposdir": "/x", "name": "n", "file": "f"}, []string{"/x", "/x/f.repo"}},
		{"yum_repository", map[string]any{"name": "n"}, nil},
		{"yum_repository", map[string]any{"reposdir": "/x", "name": "n", "file": ""}, []string{"/x", "/x/.repo"}},
		{"yum_repository", map[string]any{"name": "../../x"}, []string{"/etc/yum.repos.d", "/x.repo"}},
		{"yum_repository", map[string]any{"reposdir": "", "name": "n"}, []string{"/", "/n.repo"}},
		{"tempfile", map[string]any{"path": "/x", "prefix": "../y/"}, []string{"/x", "/y/X"}},
		{"tempfile", map[string]any{"prefix": "y"}, nil},
		{"deb822_repository", map[string]any{"name": "n"}, nil},
		{"deb822_repository", map[string]any{"name": "../../../x"}, []string{"/x.sources", "/x.asc"}},
		{"mount", map[string]any{"path": "none", "state": "mounted"}, []string{"none"}},
	} {
		before := maps.Clone(tt.args)
		assert.Equal(t, tt.want, WritePaths(tt.module, tt.args), "%s %v", tt.module, before)
		assert.Equal(t, before, tt.args)
	}
}
