package parser

import (
	"os"
	"path/filepath"
	"regexp"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// roleFileDirs is where a role's tasks find their sources, as in Ansible:
// template in templates/, copy, script and unarchive in files/
// wholePathTemplate: a src that starts with a *_path / *_dir variable
var wholePathTemplate = regexp.MustCompile(`^\s*\{\{\s*[A-Za-z_]*(_path|_dir)\b`)

var roleFileDirs = map[string]string{"template": "templates", "copy": "files", "script": "files", "unarchive": "files", "include_vars": "vars"}

// resolveRoleFiles makes the relative sources of a role's tasks point into
// the role: roles/x/templates/src or roles/x/files/src, else roles/x/src.
// A templated source cannot be checked and goes to the role's directory for
// its module.
func resolveRoleFiles(tasks []types.Task, rolePath string) {
	// absolute, so a module that resolves relative paths against the
	// playbook directory leaves them alone
	if abs, err := filepath.Abs(rolePath); err == nil {
		rolePath = abs
	}
	for i := range tasks {
		t := &tasks[i]
		resolveRoleFiles(t.Block, rolePath)
		resolveRoleFiles(t.Rescue, rolePath)
		resolveRoleFiles(t.Always, rolePath)

		dir, ok := roleFileDirs[t.Module]
		if !ok || t.Args == nil {
			continue
		}
		if remote, _ := t.Args["remote_src"].(bool); remote {
			continue
		}
		key := "src"
		switch t.Module {
		case "script":
			key = "script"
		case "include_vars":
			key = "file"
		}
		src, ok := t.Args[key].(string)
		if !ok || src == "" || filepath.IsAbs(src) {
			continue
		}
		if expression.HasTemplate(src) {
			// "{{ role_path }}/files/x" or "{{ playbook_dir }}/…" is a whole
			// path, rendered later as it is; "{{ name }}.j2" is a file of the role
			if wholePathTemplate.MatchString(src) {
				continue
			}
			// rendered later: an absolute result is used as it is, a
			// relative one is looked up in the role's directory
			t.Args["_role_dir"] = filepath.Join(rolePath, dir)
			continue
		}
		for _, candidate := range []string{filepath.Join(rolePath, dir, src), filepath.Join(rolePath, src)} {
			if _, err := os.Stat(candidate); err == nil {
				t.Args[key] = candidate
				break
			}
		}
	}
}

// resolvePlayFiles makes the relative sources of an imported play's tasks
// absolute: dir/src, else dir/files/src or dir/templates/src (by module)
func resolvePlayFiles(tasks []types.Task, dir string) {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	for i := range tasks {
		t := &tasks[i]
		resolvePlayFiles(t.Block, dir)
		resolvePlayFiles(t.Rescue, dir)
		resolvePlayFiles(t.Always, dir)
		sub, ok := roleFileDirs[t.Module]
		if !ok || t.Args == nil {
			continue
		}
		if remote, _ := t.Args["remote_src"].(bool); remote {
			continue
		}
		key := "src"
		switch t.Module {
		case "script":
			key = "script"
		case "include_vars":
			key = "file"
		}
		src, ok := t.Args[key].(string)
		if !ok || src == "" || filepath.IsAbs(src) || expression.HasTemplate(src) {
			continue
		}
		for _, candidate := range []string{filepath.Join(dir, src), filepath.Join(dir, sub, src)} {
			if _, err := os.Stat(candidate); err == nil {
				t.Args[key] = candidate
				break
			}
		}
	}
}
