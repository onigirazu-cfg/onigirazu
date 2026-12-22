package parser

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/validator"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIncludes_ExpandedEverywhere(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"site.yml": `plays:
  - name: p
    hosts: all
    tasks:
      - name: first
        debug: {msg: a}
      - include_tasks: tasks/web.yml
        when: web_enabled
        tags: [web]
    handlers:
      - include: handlers.yml
`,
		"tasks/web.yml": `- name: web task
  debug: {msg: "{{ item }}"}
  loop: [x, y]
  when: port is defined
- import_tasks: common.yml
`,
		"tasks/common.yml": `- name: nested
  debug: {msg: nested}
`,
		"handlers.yml": `- name: restart
  debug: {msg: restart}
`,
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}

	p := NewEnhancedParser(&mockTemplateEngine{}, &mockLogger{})
	pb, err := p.ParsePlaybook(context.Background(), filepath.Join(dir, "site.yml"))
	require.NoError(t, err)
	tasks := pb.Plays[0].Tasks
	require.Len(t, tasks, 3)
	assert.Equal(t, "first", tasks[0].Name)
	assert.Equal(t, "web task", tasks[1].Name)
	assert.Equal(t, "(web_enabled) and (port is defined)", tasks[1].When)
	assert.Equal(t, []string{"web"}, tasks[1].Tags)
	assert.Equal(t, "nested", tasks[2].Name, "nested include resolved relative to tasks/")
	assert.Equal(t, "web_enabled", tasks[2].When)
	require.Len(t, pb.Plays[0].Handlers, 1)
	assert.Equal(t, "restart", pb.Plays[0].Handlers[0].Name)
}

func TestIncludes_InsideRoles(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"site.yml":                    "plays:\n  - name: p\n    hosts: all\n    roles:\n      - name: web\n",
		"roles/web/tasks/main.yml":    "- include_tasks: install.yml\n",
		"roles/web/tasks/install.yml": "- name: install\n  debug: {msg: install}\n",
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	p := NewEnhancedParser(&mockTemplateEngine{}, &mockLogger{})
	pb, err := p.ParsePlaybook(context.Background(), filepath.Join(dir, "site.yml"))
	require.NoError(t, err)
	require.Len(t, pb.Plays[0].RoleObjects, 1)
	tasks := pb.Plays[0].RoleObjects[0].Tasks
	require.Len(t, tasks, 1)
	assert.Equal(t, "install", tasks[0].Name)
}

func TestIncludeRole_LoadsTheRole(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"site.yml": "plays:\n  - name: p\n    hosts: all\n    tasks:\n" +
			"      - include_role: {name: web}\n        tags: [web]\n" +
			"      - import_role: {name: web, tasks_from: extra}\n",
		"roles/web/tasks/main.yml":    "- name: main\n  template: {src: a.j2, dest: /tmp/a}\n",
		"roles/web/tasks/extra.yml":   "- include_tasks: nested.yml\n",
		"roles/web/tasks/nested.yml":  "- name: nested\n  debug: {msg: n}\n",
		"roles/web/templates/a.j2":    "x",
		"roles/web/defaults/main.yml": "port: 80\n",
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	p := NewEnhancedParser(&mockTemplateEngine{}, &mockLogger{})
	pb, err := p.ParsePlaybook(context.Background(), filepath.Join(dir, "site.yml"))
	require.NoError(t, err)
	tasks := pb.Plays[0].Tasks
	require.Len(t, tasks, 2)
	main := tasks[0].IncludedRole
	require.NotNil(t, main)
	assert.Equal(t, 80, main.Defaults["port"])
	assert.Equal(t, []string{"web"}, main.Tasks[0].Tags, "include tags reach the role's tasks")
	assert.Equal(t, filepath.Join(dir, "roles/web/templates/a.j2"), main.Tasks[0].Args["src"])
	extra := tasks[1].IncludedRole
	require.NotNil(t, extra)
	require.Len(t, extra.Tasks, 1)
	assert.Equal(t, "nested", extra.Tasks[0].Name, "tasks_from with its own includes")
}

func TestIncludeRole_ImportedTasksFindRoleFiles(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"site.yml":                 "plays:\n  - name: p\n    hosts: all\n    tasks:\n      - include_role: {name: web}\n",
		"roles/web/tasks/main.yml": "- import_tasks: sub.yml\n",
		"roles/web/tasks/sub.yml": "- template: {src: templates/b.j2, dest: /tmp/b}\n" +
			"- template: {src: b.j2, dest: /tmp/c}\n",
		"roles/web/templates/b.j2": "x",
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	p := NewEnhancedParser(&mockTemplateEngine{}, &mockLogger{})
	pb, err := p.ParsePlaybook(context.Background(), filepath.Join(dir, "site.yml"))
	require.NoError(t, err)
	role := pb.Plays[0].Tasks[0].IncludedRole
	require.NotNil(t, role)
	require.Len(t, role.Tasks, 2)
	want := filepath.Join(dir, "roles/web/templates/b.j2")
	assert.Equal(t, want, role.Tasks[0].Args["src"], "templates/ relative to the role")
	assert.Equal(t, want, role.Tasks[1].Args["src"])
}

func TestIncludes_VarsAndLoopReachTheIncludedTasks(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"site.yml": `plays:
  - name: p
    hosts: all
    tasks:
      - include_tasks: inc.yml
        vars: {x: 1, y: from_include}
      - include_tasks: inc.yml
        loop: [a, b]
        loop_control: {loop_var: x}
`,
		"inc.yml": `- name: included
  debug: {msg: "{{ x }} {{ y }}"}
  vars: {y: own, z: own}
`,
	}
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	p := NewEnhancedParser(&mockTemplateEngine{}, &mockLogger{})
	pb, err := p.ParsePlaybook(context.Background(), filepath.Join(dir, "site.yml"))
	require.NoError(t, err)
	tasks := pb.Plays[0].Tasks
	require.Len(t, tasks, 2)
	assert.Equal(t, map[string]interface{}{"x": 1, "y": "from_include", "z": "own"}, tasks[0].Vars)
	require.NotNil(t, tasks[1].Loop)
	assert.Equal(t, "x", tasks[1].Loop.Variable)
	assert.Equal(t, []interface{}{"a", "b"}, tasks[1].Loop.Items)
}

func TestIncludes_BecomeInheritance(t *testing.T) {
	for _, keyword := range []string{"include_tasks", "import_tasks"} {
		for _, tc := range []struct {
			name     string
			parent   string
			included string
			become   bool
			expr     string
			user     string
			method   string
		}{
			{name: "template", parent: `"{{ use_sudo }}"`, included: "- debug: {msg: inherited}\n", expr: "{{ use_sudo }}", user: "admin", method: "su"},
			{name: "true", parent: "true", included: "- debug: {msg: inherited}\n", become: true, user: "admin", method: "su"},
			{name: "false", parent: "false", included: "- debug: {msg: inherited}\n", user: "admin", method: "su"},
			{name: "child_false", parent: `"{{ use_sudo }}"`, included: "- debug: {msg: own}\n  become: false\n"},
			{name: "nested_template", parent: `"{{ outer }}"`, included: "- include_tasks: nested.yml\n  become: \"{{ inner }}\"\n  become_user: nested\n  become_method: sudo\n", expr: "{{ inner }}", user: "nested", method: "sudo"},
			{name: "block", parent: `"{{ use_sudo }}"`, included: "- block:\n    - debug: {msg: inherited}\n", expr: "{{ use_sudo }}", user: "admin", method: "su"},
		} {
			t.Run(keyword+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				files := map[string]string{
					"site.yml":   fmt.Sprintf("plays:\n  - hosts: all\n    tasks:\n      - %s: inc.yml\n        become: %s\n        become_user: admin\n        become_method: su\n", keyword, tc.parent),
					"inc.yml":    tc.included,
					"nested.yml": "- debug: {msg: nested}\n",
				}
				for name, content := range files {
					require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
				}
				p := NewEnhancedParser(&mockTemplateEngine{}, &mockLogger{})
				pb, err := p.ParsePlaybook(context.Background(), filepath.Join(dir, "site.yml"))
				require.NoError(t, err)
				require.Len(t, pb.Plays[0].Tasks, 1)
				task := pb.Plays[0].Tasks[0]
				assert.True(t, task.BecomeSet)
				assert.Equal(t, tc.become, task.Become)
				assert.Equal(t, tc.expr, task.BecomeExpr)
				assert.Equal(t, tc.user, task.BecomeUser)
				assert.Equal(t, tc.method, task.BecomeMethod)
				if tc.name == "block" {
					require.Len(t, task.Block, 1)
					assert.False(t, task.Block[0].BecomeSet, "the block applies become to its child at runtime")
				}
			})
		}
	}
}

func TestSkippedTemplateIncludes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "site.yml")
	require.NoError(t, os.WriteFile(path, []byte(`- hosts: localhost
  gather_facts: false
  tasks:
    - include_role: {name: "{{ rr }}"}
      when: false
    - include_tasks: "{{ inc }}.yml"
      when: false
`), 0600))
	p := NewEnhancedParser(&mockTemplateEngine{}, &mockLogger{})
	p.SetModuleSyntaxValidator(validator.NewModuleSyntaxValidator([]string{"include_role"}))
	pb, err := p.ParsePlaybook(context.Background(), path)
	require.NoError(t, err)
	require.Len(t, pb.Plays[0].Tasks, 2)
}
