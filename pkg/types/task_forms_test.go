package types

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestTask_NotifyAsStringOrList(t *testing.T) {
	var one, many Task
	require.NoError(t, yaml.Unmarshal([]byte("name: a\ncopy: {dest: /x}\nnotify: restart app\n"), &one))
	require.NoError(t, yaml.Unmarshal([]byte("name: b\ncopy: {dest: /x}\nnotify: [a, b]\n"), &many))
	assert.Equal(t, []string{"restart app"}, one.Notify)
	assert.Equal(t, []string{"a", "b"}, many.Notify)
}

func TestRoleReference_AnsibleForms(t *testing.T) {
	var roles []RoleReference
	require.NoError(t, yaml.Unmarshal([]byte(`
- common
- role: web
  port: 8080
- name: db
  vars: {engine: pg}
`), &roles))
	require.Len(t, roles, 3)
	assert.Equal(t, "common", roles[0].Name)
	assert.Equal(t, "web", roles[1].Name)
	assert.Equal(t, 8080, roles[1].Vars["port"])
	assert.Equal(t, "db", roles[2].Name)
	assert.Equal(t, "pg", roles[2].Vars["engine"])
}

func TestPlay_HostsStringOrList(t *testing.T) {
	var s, l Play
	require.NoError(t, yaml.Unmarshal([]byte("name: a\nhosts: web\ntasks: []\n"), &s))
	require.NoError(t, yaml.Unmarshal([]byte("name: b\nhosts: [web, db]\ntasks: []\n"), &l))
	assert.Equal(t, "web", s.Hosts)
	assert.Equal(t, "web,db", l.Hosts)
}

func TestTask_WithDict(t *testing.T) {
	var lit, expr Task
	require.NoError(t, yaml.Unmarshal([]byte("name: a\ndebug: {msg: x}\nwith_dict: {b: 2, a: 1}\n"), &lit))
	require.NoError(t, yaml.Unmarshal([]byte("name: b\ndebug: {msg: x}\nwith_dict: \"{{ users }}\"\n"), &expr))
	require.NotNil(t, lit.Loop)
	assert.Equal(t, []interface{}{
		map[string]interface{}{"key": "a", "value": 1},
		map[string]interface{}{"key": "b", "value": 2},
	}, lit.Loop.Items)
	require.NotNil(t, expr.Loop)
	assert.Equal(t, "(users) | dict2items", expr.Loop.Expr)
}

func TestTask_ShortForms(t *testing.T) {
	cases := map[string]struct {
		module string
		args   map[string]interface{}
	}{
		"command: echo hi there":                      {"command", map[string]interface{}{"cmd": "echo hi there"}},
		"command: make install chdir=/src creates=/x": {"command", map[string]interface{}{"cmd": "make install", "chdir": "/src", "creates": "/x"}},
		"shell: 'echo a | tr a b'":                    {"shell", map[string]interface{}{"cmd": "echo a | tr a b"}},
		"file: path=/tmp/x state=touch":               {"file", map[string]interface{}{"path": "/tmp/x", "state": "touch"}},
		`debug: msg="hello {{ who }}"`:                {"debug", map[string]interface{}{"msg": "hello {{ who }}"}},
		"debug: msg={{ a | default('x y') }}":         {"debug", map[string]interface{}{"msg": "{{ a | default('x y') }}"}},
		"ping:":                                       {"ping", map[string]interface{}{}},
		"script: /opt/run.sh --fast now":              {"script", map[string]interface{}{"script": "/opt/run.sh", "args": "--fast now"}},
		"command: make\nargs: {chdir: /src}":          {"command", map[string]interface{}{"cmd": "make", "chdir": "/src"}},
		"copy: {dest: /x}\nargs: {mode: '0600'}":      {"copy", map[string]interface{}{"dest": "/x", "mode": "0600"}},
	}
	for src, want := range cases {
		var task Task
		require.NoError(t, yaml.Unmarshal([]byte("name: t\n"+src+"\n"), &task), src)
		assert.Equal(t, want.module, task.Module, src)
		assert.Equal(t, want.args, task.Args, src)
	}
	var bad Task
	assert.Error(t, yaml.Unmarshal([]byte("name: t\nfile: path=/x touch\n"), &bad))
}

func TestPlay_GatherFactsDefault(t *testing.T) {
	cases := map[string]bool{
		"name: a\nhosts: all\ntasks: []\n":                      true,
		"name: a\nhosts: all\ngather_facts: false\ntasks: []\n": false,
		"name: a\nhosts: all\ngather_facts: no\ntasks: []\n":    false,
		"name: a\nhosts: all\ngather_facts: yes\ntasks: []\n":   true,
	}
	for src, want := range cases {
		var p Play
		require.NoError(t, yaml.Unmarshal([]byte(src), &p), src)
		assert.Equal(t, want, p.GatherFacts, src)
	}
}

func TestTask_BooleanKeywords(t *testing.T) {
	var yes, no, none Task
	require.NoError(t, yaml.Unmarshal([]byte("name: a\nping:\nbecome: yes\nignore_errors: 'on'\n"), &yes))
	require.NoError(t, yaml.Unmarshal([]byte("name: b\nping:\nbecome: no\n"), &no))
	require.NoError(t, yaml.Unmarshal([]byte("name: c\nping:\n"), &none))
	assert.True(t, yes.Become && yes.BecomeSet && yes.IgnoreErrors)
	assert.True(t, !no.Become && no.BecomeSet)
	assert.False(t, none.BecomeSet)
}

func TestRoleDependency_Forms(t *testing.T) {
	var meta RoleMeta
	require.NoError(t, yaml.Unmarshal([]byte("dependencies:\n  - common\n  - role: web\n    port: 80\n"), &meta))
	require.Len(t, meta.Dependencies, 2)
	assert.Equal(t, "common", meta.Dependencies[0].Name)
	assert.Equal(t, "web", meta.Dependencies[1].Name)
	assert.Equal(t, 80, meta.Dependencies[1].Vars["port"])
}

func TestTask_LocalAction(t *testing.T) {
	var s, m Task
	require.NoError(t, yaml.Unmarshal([]byte("name: a\nlocal_action: command echo hi chdir=/tmp\n"), &s))
	require.NoError(t, yaml.Unmarshal([]byte("name: b\nlocal_action: {module: copy, dest: /tmp/x, content: y}\n"), &m))
	assert.Equal(t, "command", s.Module)
	assert.Equal(t, map[string]interface{}{"cmd": "echo hi", "chdir": "/tmp"}, s.Args)
	assert.Equal(t, "localhost", s.DelegateTo)
	assert.Equal(t, "copy", m.Module)
	assert.Equal(t, map[string]interface{}{"dest": "/tmp/x", "content": "y"}, m.Args)
	assert.Equal(t, "localhost", m.DelegateTo)
}

func TestTask_WithSequence(t *testing.T) {
	cases := map[string][]interface{}{
		"start=1 end=3":           {"1", "2", "3"},
		"start=0 end=10 stride=5": {"0", "5", "10"},
		"count=2 format=web%02d":  {"web01", "web02"},
		"start=3 end=1 stride=-1": {"3", "2", "1"},
	}
	for spec, want := range cases {
		var task Task
		require.NoError(t, yaml.Unmarshal([]byte("name: a\ndebug: {msg: x}\nwith_sequence: "+spec+"\n"), &task), spec)
		require.NotNil(t, task.Loop, spec)
		assert.Equal(t, want, task.Loop.Items, spec)
	}
}

func TestTask_KeywordForms(t *testing.T) {
	var task Task
	require.NoError(t, yaml.Unmarshal([]byte(`
name: wait
command: /bin/true
tags: setup, config
retries: "{{ n }}"
delay: "{{ d }}"
until: result.rc == 0
`), &task))
	assert.Equal(t, []string{"setup", "config"}, task.Tags)
	assert.Equal(t, "{{ n }}", task.RetriesExpr)
	assert.Equal(t, "{{ d }}", task.DelayExpr)

	var numeric Task
	require.NoError(t, yaml.Unmarshal([]byte("name: a\ncommand: /bin/true\nretries: \"5\"\ntags: one\n"), &numeric))
	assert.Equal(t, 5, numeric.Retries)
	assert.Equal(t, []string{"one"}, numeric.Tags)

	var handler Task
	require.NoError(t, yaml.Unmarshal([]byte("name: h\ncommand: /bin/true\nlisten: [web, db]\n"), &handler))
	assert.Equal(t, []string{"web", "db"}, handler.Listens)
	assert.Equal(t, "web", handler.Listen)
}

func TestTask_FullyQualifiedModules(t *testing.T) {
	var tasks []Task
	require.NoError(t, yaml.Unmarshal([]byte(`
- ansible.builtin.copy: {dest: /x, content: y}
- ansible.builtin.command: echo hi chdir=/tmp
- ansible.posix.sysctl: {name: vm.swappiness, value: 10}
- module: ansible.legacy.file
  path: /x
- local_action: ansible.builtin.command echo hi
- ansible.builtin.include_tasks: other.yml
`), &tasks))
	assert.Equal(t, "copy", tasks[0].Module)
	assert.Equal(t, "command", tasks[1].Module)
	assert.Equal(t, "echo hi", tasks[1].Args["cmd"])
	assert.Equal(t, "/tmp", tasks[1].Args["chdir"])
	assert.Equal(t, "sysctl", tasks[2].Module)
	assert.Equal(t, "file", tasks[3].Module)
	assert.Equal(t, "command", tasks[4].Module)
	assert.Equal(t, "other.yml", tasks[5].Include)
}

func TestPlayAndRoleTagsAsString(t *testing.T) {
	var play Play
	require.NoError(t, yaml.Unmarshal([]byte("name: p\nhosts: all\ntags: a, b\nroles:\n  - {role: web, tags: web}\ntasks: []\n"), &play))
	assert.Equal(t, []string{"a", "b"}, play.Tags)
	require.Len(t, play.Roles, 1)
	assert.Equal(t, []string{"web"}, play.Roles[0].Tags)
}

func TestShortFormEscapes(t *testing.T) {
	args, err := ShortFormArgs("copy", `content="a\nb\tc" dest=/x regexp='^\s+x'`)
	require.NoError(t, err)
	assert.Equal(t, "a\nb\tc", args["content"])
	assert.Equal(t, `^\s+x`, args["regexp"])
	cmd, err := ShortFormArgs("shell", `printf 'a\n' > /tmp/x`)
	require.NoError(t, err)
	assert.Equal(t, `printf 'a\n' > /tmp/x`, cmd["cmd"])
}

func TestTaskActionConflicts(t *testing.T) {
	for _, action := range []string{
		"debug: {msg: ok}", "command: echo x", "ping:", "action: ping", "local_action: ping",
		"action: {module: ping}", "local_action: {module: ping}",
		"include: a", "include_tasks: a", "import_tasks: a", "include_role: {name: a}",
		"import_role: {name: a}", "meta: flush_handlers", "block: []",
	} {
		var task Task
		err := yaml.Unmarshal([]byte("name: demo\n"+action+"\nxwhen: false\n"), &task)
		key, _, _ := strings.Cut(action, ":")
		require.ErrorContains(t, err, `line 1: task "demo": conflicting action statements: `+key+", xwhen")
	}
	for range 50 {
		var task Task
		err := yaml.Unmarshal([]byte("debug: {}\ncopy: {}"), &task)
		require.ErrorContains(t, err, "conflicting action statements: copy, debug")
		require.NoError(t, yaml.Unmarshal([]byte("name: demo\ncopy: {}\nmodule_defaults: {copy: {mode: '0644'}}"), &task))
		require.Equal(t, "copy", task.Module)
		require.Equal(t, []string{`task "demo": module_defaults is not supported and has no effect`}, task.Warnings)
	}
}

func TestBlockKeywords(t *testing.T) {
	for _, key := range strings.Fields("register loop loop_control with_items with_fileglob until retries delay changed_when failed_when async poll") {
		var task Task
		err := yaml.Unmarshal([]byte("block: []\n"+key+": value"), &task)
		require.ErrorContains(t, err, "'"+key+"' is not a valid attribute for a block")
	}
}

func TestTaskKeywords(t *testing.T) {
	for _, key := range strings.Fields("any_errors_fatal become_exe become_flags connection debugger diff module_defaults port remote_user") {
		var task Task
		require.NoError(t, yaml.Unmarshal([]byte("name: demo\nping:\n"+key+": hidden"), &task))
		require.Equal(t, "ping", task.Module)
		require.Equal(t, []string{`task "demo": ` + key + " is not supported and has no effect"}, task.Warnings)
	}
	var unnamed, silent Task
	require.NoError(t, yaml.Unmarshal([]byte("ping:\nnotify: []"), &silent))
	require.NotNil(t, silent.Notify)
	require.NoError(t, yaml.Unmarshal([]byte("ping:\nport: 80"), &unnamed))
	require.Equal(t, []string{`task "ping": port is not supported and has no effect`}, unnamed.Warnings)
	for _, src := range []string{"module: uri\nport: 80", "module: {type: uri, port: 80}", "module: uri\nargs: {port: 80}"} {
		var task Task
		require.NoError(t, yaml.Unmarshal([]byte(src), &task))
		require.Equal(t, 80, task.Args["port"])
		require.Empty(t, task.Warnings)
	}
	var task Task
	require.NoError(t, yaml.Unmarshal([]byte("<<: &defaults {debugger: never, collections: [demo], module_defaults: {}, port: null}\ncommand: echo x\nwith_items: [a]"), &task))
	require.Empty(t, task.Warnings)
	require.Equal(t, "command", task.Module)
	require.NotNil(t, task.Loop)
}
