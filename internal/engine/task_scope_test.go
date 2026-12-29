package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type concurrentScopePool struct{ MockExecutionPool }

func (*concurrentScopePool) Submit(f func()) { go f() }

func TestTaskScopeSnapshot(t *testing.T) {
	for _, forks := range []int{1, 2} {
		for _, serial := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d-%t", forks, serial), func(t *testing.T) {
				e, _ := becomeExprEngine(t)
				e.executionPool = &concurrentScopePool{}
				e.hostSlots = make(chan struct{}, forks)
				inv := inventory.NewManager(nil, e.logger, nil)
				e.inventoryMgr = inv
				for _, name := range []string{"a.example.com", "b.example.com"} {
					require.NoError(t, inv.AddHost(name, nil, nil))
					e.setHostVar(name, "x", "old")
				}
				hosts, err := inv.GetHosts("all")
				require.NoError(t, err)
				require.Len(t, hosts, 2)
				run := func(module string, args map[string]any, when string) {
					task := types.Task{Module: module, Args: args, Serial: serial, When: when}
					require.NoError(t, e.executeTask(t.Context(), &task, hosts, nil, &types.PlayResult{}))
				}
				run("set_fact", map[string]any{"x": "new", "seen": "{{ hostvars['" + hosts[0].Name + "'].x if inventory_hostname != '" + hosts[0].Name + "' else 'old' }}"}, "")
				require.Equal(t, "old", e.getHostVar(hosts[1].Name, "seen"))
				run("group_by", map[string]any{"key": "fresh"}, "")
				run("assert", map[string]any{"that": []any{"'fresh' in hostvars[inventory_hostname].group_names", "'fresh' in group_names"}}, "")
			})
		}
	}
}

func TestTaskScopeInclude(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "vars.yml")
	require.NoError(t, os.WriteFile(file, []byte("late: '{{ state }}'\nunused: '{{ missing }}'\n"), 0600))
	for _, args := range []map[string]any{{"file": file}, {"dir": dir}, {"file": file, "name": "box"}} {
		e, _ := becomeExprEngine(t)
		h := types.Host{Name: "example.com"}
		run := func(module string, a map[string]any) *types.PlayResult {
			r := &types.PlayResult{}
			require.NoError(t, e.executeTaskOnHost(t.Context(), &types.Task{Module: module, Args: a}, &h, nil, r))
			return r
		}
		e.setHostVar(h.Name, "state", "before")
		run("include_vars", args)
		e.setHostVar(h.Name, "state", "{{ 42 }}")
		key := "late"
		if args["name"] != nil {
			key = "box.late"
		}
		r := run("debug", map[string]any{"msg": "{{ " + key + " }}"})
		require.Equal(t, "{{ 42 }}", r.Hosts[0].Tasks[0].Output["msg"])
	}
}

func TestTaskScopeTemplates(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com"}
	e.setHostVar(h.Name, "data", "{{ 42 }}")
	v := e.hostVariables(&h, map[string]any{"alias": "{{ data }}", "bad": "{{ 5 | list }}", "cycle": "{{ cycle }}", "missingAlias": "{{ missing | length }}", "items": []any{"{{ bad }}"}})
	ctx := e.lazyHostContext(t.Context(), &h, v)
	for code, want := range map[string]string{
		"{{ upper .alias }}":                               "{{ 42 }}",
		"{{ .alias | upper }}":                             "{{ 42 }}",
		"{{ '{% for i in [1] %}' }}":                       "{% for i in [1] %}",
		"{% if '%}' == '%}' %}yes{% endif %}":              "yes",
		"{{ (missing + 1) is defined }}":                   "False",
		"{{ (missing | length) is undefined }}":            "True",
		"Hello {{ .alias }}!":                              "Hello {{ 42 }}!",
		"{{ \"{% else %}\" }}":                             "{% else %}",
		"{# {% else %} #}{% raw %}{% endif %}{% endraw %}": "{% endif %}",
		"{{ (missing | length) | default('dd') }}":         "dd",
		"{{ (missing + 1) | default('dd') }}":              "dd",
		"{{ missingAlias is defined }}":                    "False",
	} {
		t.Run(code, func(t *testing.T) {
			got, err := e.renderEvaluation(ctx, code, v)
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
	for _, code := range []string{"bad | default('dd')", "bad is defined", "cycle is undefined", "cycle | default(1)", "items | select('defined') | list"} {
		_, err := e.renderEvaluation(ctx, "{{ "+code+" }}", v)
		require.Error(t, err, code)
	}
	for _, code := range []string{"missing", "items[8]", "obj.missing", "missing.x", "missing[1]", "data.missing", "missingAlias", "bad"} {
		r := &types.PlayResult{}
		err := e.executeTaskOnHost(t.Context(), &types.Task{Module: "debug", Args: map[string]any{"var": code}}, &h, map[string]any{"items": []any{1}, "obj": map[string]any{}, "missingAlias": "{{ missing | length }}", "bad": "{{ 5 | list }}"}, r)
		if code == "bad" {
			require.Error(t, err)
			continue
		}
		require.NoError(t, err)
		want := "null"
		if code == "missing.x" || code == "data.missing" {
			want = "VARIABLE IS NOT DEFINED!"
		}
		require.Equal(t, code+": "+want, r.Hosts[0].Tasks[0].Output["msg"])
	}
}

func TestTaskScopeManaged(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	require.NoError(t, inv.AddHost("delegate.example.com", map[string]any{"ansible_connection": "local", "only_here": "present"}, nil))
	dir := t.TempDir()
	src, dest := filepath.Join(dir, "source"), filepath.Join(dir, "out")
	require.NoError(t, os.WriteFile(src, []byte("{{ ansible_managed }} {{ only_here | default('local') }}"), 0600))
	for _, banner := range []string{"custom", "{{ label }}"} {
		vars := map[string]any{"ansible_managed": banner, "label": "custom"}
		h := types.Host{Name: "example.com", Address: "localhost"}
		task := types.Task{Module: types.DynamicAction, DelegateTo: "delegate.example.com", Args: map[string]any{"_module": "{{ mod }}", "src": src, "dest": dest}, Vars: map[string]any{"mod": "template", "unused": "{{ absent }}"}}
		require.NoError(t, e.executeTaskOnHost(t.Context(), &task, &h, vars, &types.PlayResult{}))
		got, err := os.ReadFile(dest)
		require.NoError(t, err)
		require.Equal(t, "custom present", string(got))
		ctx := e.lazyHostContext(t.Context(), &h, vars)
		text, err := e.renderEvaluation(ctx, "{{ lookup('template', '"+src+"') }}", vars)
		require.NoError(t, err)
		require.Equal(t, "custom local", text)
	}
}

func TestTaskScopeNotify(t *testing.T) {
	e, _ := becomeExprEngine(t)
	hosts := []types.Host{{Name: "example.com"}}
	e.startPlayHandlers(hosts, []types.Task{{Name: "reload", Listen: "reload service"}}, nil)
	task := types.Task{Module: "debug", Args: map[string]any{"msg": "ok"}, Notify: []string{"reload {{ alias }}"}, ChangedWhen: "true"}
	vars := map[string]any{"alias": "{{ target }}", "target": "service"}
	require.NoError(t, e.executeTask(t.Context(), &task, hosts, vars, &types.PlayResult{}))
	require.Equal(t, hosts, e.handlers.takeNotified(hosts)[0])
	require.Equal(t, "reload {{ alias }}", task.Notify[0])
}

func TestTaskScopeSharedOperand(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]any{"obj": map[string]any{"text": "ready"}}
	ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
	got, err := e.renderEvaluation(ctx, "{{ (obj.text | default('x')) or missing }}", v)
	require.NoError(t, err)
	require.Equal(t, "ready", got)
}

func TestTaskScopePlayKeywords(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	require.NoError(t, inv.AddHost("example.com", nil, nil))
	play := types.Play{Hosts: "{{ target }}", Serial: "{{ batch }}", Vars: map[string]any{"target": "{{ pattern }}", "pattern": "all", "batch": "{{ count }}", "count": 1}}
	_, err := e.executePlay(t.Context(), &play)
	require.NoError(t, err)
	require.Equal(t, []string{"example.com"}, e.playHosts)
}

func TestTaskScopeRoleCondition(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	require.NoError(t, inv.AddHost("example.com", nil, nil))
	hosts, err := inv.GetHosts("all")
	require.NoError(t, err)
	task := types.Task{Module: "include_role", When: "hostvars[inventory_hostname].inventory_hostname != inventory_hostname", IncludedRole: &types.Role{Name: "sample"}}
	require.NoError(t, e.executeTask(t.Context(), &task, hosts, nil, &types.PlayResult{}))
}

func TestTaskScopeLoopSnapshot(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	e.executionPool = &concurrentScopePool{}
	e.hostSlots = make(chan struct{}, 2)
	for _, name := range []string{"a.example.com", "b.example.com"} {
		require.NoError(t, inv.AddHost(name, nil, nil))
		e.setHostVar(name, "x", "before")
	}
	hosts, err := inv.GetHosts("all")
	require.NoError(t, err)
	task := types.Task{Module: "set_fact", Loop: &types.Loop{Items: []any{"one", "two"}}, Args: map[string]any{"x": "{{ item }}", "seen": "{{ alias }}"}, Vars: map[string]any{"alias": "{{ hostvars[peer].x }}-{{ item }}", "peer": "{{ 'a.example.com' if inventory_hostname == 'b.example.com' else 'b.example.com' }}"}}
	require.NoError(t, e.executeTask(t.Context(), &task, hosts, nil, &types.PlayResult{}))
	for _, h := range hosts {
		require.Equal(t, "before-two", e.getHostVar(h.Name, "seen"))
	}
}

func TestTaskScopeLoopPrefetch(t *testing.T) {
	e, _ := becomeExprEngine(t)
	calls := 0
	dir := t.TempDir()
	e.templateEngine.(*template.Engine).SetSecretLookup(func(string, string, string) (string, error) { calls++; return dir, nil })
	task := types.Task{Module: "file", Args: map[string]any{"path": "{{ folder }}/{{ item }}"}, Vars: map[string]any{"folder": "{{ bitwarden('sample') }}"}}
	h := types.Host{Name: "example.com", Address: "localhost"}
	probes := e.prefetchLoop(t.Context(), &task, &h, nil, []any{"one", "two"}, "item", "index")
	require.Zero(t, calls, "prefetch must leave deferred paths to the actual item")
	require.Nil(t, probes)
}

func TestTaskScopeAttempt(t *testing.T) {
	e, _ := becomeExprEngine(t)
	e.logger.(*MockLogger).On("Retry", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return().Once()
	h := types.Host{Name: "example.com"}
	e.setHostVar(h.Name, "data", "{{ 42 }}")
	vars := map[string]any{"accepted": "{{ r.msg == data and r.attempts == 2 }}", "message": "{{ _task.result.msg }}"}
	task := types.Task{Module: "debug", Args: map[string]any{"msg": "{{ data }}"}, Register: "r", Until: "accepted", Retries: 1, RetryDelay: time.Millisecond, ChangedWhen: "message == data", FailedWhen: "not accepted"}
	r := &types.PlayResult{}
	require.NoError(t, e.executeTaskOnHost(t.Context(), &task, &h, vars, r))
	require.Equal(t, 2, r.Hosts[0].Tasks[0].Output["attempts"])
	require.True(t, r.Hosts[0].Tasks[0].Changed)
	require.Equal(t, "{{ 42 }}", r.Hosts[0].Tasks[0].Output["msg"])
}

func TestLoopPrefetchPathEnvironment(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com", Address: "localhost", Vars: map[string]any{"onigirazu_connection": "local"}}
	t.Setenv("HOME", t.TempDir())
	task := types.Task{Module: "file", Args: map[string]any{"path": "~/{{ item }}"}}
	prefetch := func() bool {
		return e.prefetchLoop(t.Context(), &task, &h, nil, []any{"a", "b"}, "item", "index") != nil
	}
	require.True(t, prefetch())
	task.Environment = map[string]any{"HOME": "{{ item }}"}
	require.False(t, prefetch())
	e.playEnvironment = task.Environment
	task.Environment = nil
	require.False(t, prefetch())
	task.Args["path"] = t.TempDir() + "/{{ item }}"
	require.True(t, prefetch())
}
