package engine

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestSourceDependencies(t *testing.T) {
	e, _ := becomeExprEngine(t)
	for range 40 {
		v := map[string]interface{}{"defaults": map[string]interface{}{"port": 22},
			"port": "{{ defaults.port }}", "label": "{{ 'label' }}", "upper": "upper {{ label | upper }}",
			"defined": "{{ label is defined }}", "selected": "middle", "outer": "{{ lookup('vars', selected) }}",
			"middle": "{{ vars[key] }}", "key": "last", "last": "{{ label }}",
		}
		require.Empty(t, e.renderLazyVars(context.Background(), "", v))
		require.Equal(t, "label", v["outer"])
	}
}

func TestSourceHost(t *testing.T) {
	e, _ := becomeExprEngine(t)
	e.setHostVar("first", "data", "{{ 42 }}")
	ctx := e.lazyEvaluationContext(context.Background(), "first", map[string]interface{}{"x": "{{ data }}", "data": "{{ 42 }}"})
	v := map[string]interface{}{"x": "{{ 42 }}"}
	e.lazyEvaluationContext(ctx, "second", v)
	require.Equal(t, "42", v["x"])
}

func TestSourceConnection(t *testing.T) {
	e, _ := becomeExprEngine(t)
	e.SetExtraVars(map[string]interface{}{"ansible_port": "{{ 20 + 2 }}"})
	h, err := e.resolveConnection(context.Background(), types.Host{Name: "example.com"}, nil)
	require.NoError(t, err)
	require.Equal(t, 22, h.Port)
}

func TestSourceRuntimeSnapshot(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	for _, s := range []string{"{{ 42 }}", "new"} {
		require.NoError(t, inv.AddHost("example.com", map[string]interface{}{"x": s}, nil))
	}
	v := map[string]interface{}{"x": "{{ 42 }}"}
	e.lazyEvaluationContext(context.Background(), "example.com", v)
	require.Equal(t, "{{ 42 }}", v["x"])
}

func TestSourceExpressions(t *testing.T) {
	for _, tc := range []struct {
		module, field string
		arg           interface{}
		fail          bool
	}{
		{"assert", "that", "{{ r.stdout }}", true},
		{"assert", "that", []interface{}{"{{ alias }}"}, true},
		{"assert", "that", "{{ expr }}", true},
		{"assert", "that", []interface{}{"{{ okexpr }}", "a == 1", "{{ a == 1 }}"}, false},
		{"assert", "that", "{{ a }} == 1", true},
		{"debug", "var", "{{ r.stdout }}", true},
		{"debug", "var", "{{ 'col' ~ 'or' }}", true},
		{"debug", "var", "a + 1", false},
	} {
		t.Run(tc.module+" "+tc.field, func(t *testing.T) {
			e, _ := becomeExprEngine(t)
			h := types.Host{Name: "example.com", Address: "localhost"}
			e.setHostVar(h.Name, "r", map[string]interface{}{"stdout": "1 == 1"})
			v := map[string]interface{}{"expr": "1 == 2", "okexpr": "1 == 1", "a": 1, "alias": "{{ r.stdout }}"}
			task := types.Task{Name: "sample", Module: tc.module, Args: map[string]interface{}{tc.field: tc.arg}}
			result := &types.PlayResult{}
			err := e.executeTaskOnHost(context.Background(), &task, &h, v, result)
			require.Equal(t, tc.fail, err != nil, "%v: %v", tc.arg, err)
			switch tc.arg {
			case "{{ expr }}":
				require.ErrorContains(t, err, "Assertion failed")
			case "a + 1":
				require.Equal(t, 2, result.Hosts[0].Tasks[0].Output["a + 1"])
			}
		})
	}
}

func TestSourceCondition(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]interface{}{"expr": "1 == 2", "a": 1}
	ctx := e.lazyEvaluationContext(context.Background(), "", v)
	ok, err := e.conditionHolds(ctx, "{{ expr }}", v)
	require.NoError(t, err)
	require.False(t, ok)
	_, err = e.conditionHolds(ctx, "{{ a }} == 2", v)
	require.ErrorContains(t, err, "braces")
}

func TestSourceDelegate(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	require.NoError(t, inv.AddHost("delegate.example.com", map[string]interface{}{"ansible_connection": "local", "only_here": "present"}, nil))
	dir := t.TempDir()
	src, dest := filepath.Join(dir, "src"), filepath.Join(dir, "out")
	require.NoError(t, os.WriteFile(src, []byte("{{ only_here }}"), 0600))
	task := types.Task{Name: "sample", Module: "template", FailedWhen: "only_here is defined", DelegateTo: "delegate.example.com", Args: map[string]interface{}{"src": src, "dest": dest}}
	require.NoError(t, e.executeTaskOnHost(context.Background(), &task, &types.Host{Name: "example.com"}, nil, &types.PlayResult{}))
	b, err := os.ReadFile(dest)
	require.NoError(t, err)
	require.Equal(t, "present", string(b))
}

func TestSourceBreakWhen(t *testing.T) {
	e, _ := becomeExprEngine(t)
	task := types.Task{Name: "sample", Module: "debug", Args: map[string]interface{}{"msg": "ok"}, Loop: &types.Loop{Items: []interface{}{1}}, BreakWhen: "{{ item }} == 1"}
	err := e.runLoopOnHost(context.Background(), &task, &types.Host{Name: "example.com", Address: "localhost"}, nil, &types.PlayResult{})
	require.ErrorContains(t, err, "braces")
}

func TestSourceDataOrigins(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com", Address: "localhost"}
	const data = "1 == 1"
	e.setHostVar(h.Name, "saved", data)
	e.setFacts(h.Name, map[string]interface{}{"fact": data})
	e.SetExtraVars(map[string]interface{}{"parameter": data})
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	require.NoError(t, inv.AddHost(h.Name, map[string]interface{}{"added": data}, nil))
	require.NoError(t, inv.AddHost(h.Name, map[string]interface{}{"added": nil}, nil))
	v := e.hostVariables(&h, map[string]interface{}{"added": data, "alias": "{{ saved }}", "expr": data, "trusted": "{{ expr }}"})
	ctx := e.lazyHostContext(context.Background(), &h, v)
	for _, key := range []string{"saved", "fact", "parameter", "added", "alias"} {
		_, err := e.conditionHolds(ctx, "{{ "+key+" }}", v)
		require.ErrorContains(t, err, "data", key)
	}
	ok, err := e.conditionHolds(ctx, "{{ trusted }}", v)
	require.NoError(t, err)
	require.True(t, ok)
}

func TestSourceControlBlock(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com", Address: "localhost"}
	for _, task := range []types.Task{
		{Name: "check", Module: "assert", Args: map[string]interface{}{"that": "{% if use_tls %}port == 443{% else %}port == 80{% endif %}"}},
		{Name: "when", Module: "debug", When: "{% if use_tls %}True{% else %}False{% endif %}", Args: map[string]interface{}{"msg": "ok"}},
	} {
		err := e.executeTaskOnHost(context.Background(), &task, &h, map[string]interface{}{"use_tls": true, "port": 80}, &types.PlayResult{})
		require.ErrorContains(t, err, "braces")
	}
}

func TestSourceHandlerLoop(t *testing.T) {
	for module, key := range map[string]string{"assert": "that", "debug": "var"} {
		t.Run(module, func(t *testing.T) {
			e, _ := becomeExprEngine(t)
			h := types.Host{Name: "example.com", Address: "localhost"}
			calls := 0
			e.templateEngine.(*template.Engine).SetSecretLookup(func(string, string, string) (string, error) { calls++; return "yes", nil })
			e.setHostVar(h.Name, "values", []interface{}{"bitwarden('sample')"})
			task := types.Task{Name: "sample", Module: module, Loop: &types.Loop{Expr: "values"}, DelegateTo: "localhost", Args: map[string]interface{}{key: "{{ item }}"}}
			e.startPlayHandlers([]types.Host{h}, []types.Task{task}, nil)
			e.notifyHandlers([]string{task.Name}, h.Name)
			require.ErrorContains(t, e.flushHandlers(context.Background(), []types.Host{h}, &types.PlayResult{Success: true}), "braces")
			require.Zero(t, calls)
		})
	}
}

func TestSourceResultConditions(t *testing.T) {
	const mixed = "{{ a }} == 1"
	for name, task := range map[string]types.Task{
		"when":         {When: mixed},
		"until":        {Until: mixed},
		"changed_when": {ChangedWhen: mixed},
		"failed_when":  {FailedWhen: mixed},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := becomeExprEngine(t)
			h := types.Host{Name: "example.com", Address: "localhost"}
			task.Name, task.Module, task.Args = name, "debug", map[string]interface{}{"msg": "ok"}
			err := e.executeTaskOnHost(context.Background(), &task, &h, map[string]interface{}{"a": 1}, &types.PlayResult{})
			require.ErrorContains(t, err, "braces")
			require.ErrorContains(t, err, mixed)
		})
	}
}

func TestSourceConditionSkip(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com", Address: "localhost", Vars: map[string]interface{}{"expr": "1 == 2"}}
	task := types.Task{Name: "sample", Module: "debug", Args: map[string]interface{}{"msg": "ok"}, When: "{{ expr }}"}
	result := &types.PlayResult{}
	require.NoError(t, e.executeTaskOnHost(context.Background(), &task, &h, nil, result))
	require.True(t, result.Hosts[0].Tasks[0].Skipped)
}

func TestSourceCollections(t *testing.T) {
	for _, tc := range []struct{ module, code, want string }{
		{"assert", "{{ checks }}", "Assertion failed"},
		{"assert", "{{ good }}", ""},
		{"assert", "{{ badBare }}", "Assertion failed"},
		{"assert", "{{ saved }}", "data"},
		{"assert", "{{ cm.ready }}", ""},
		{"assert", "{{ cm['ready'] }}", ""},
		{"assert", "{{ cl[0] }}", ""},
		{"assert", "{{ saved[0] }}", "data"},
		{"assert", "{{ 'a == 1' if x else 'b == 1' }}", "data"},
		{"debug", "{{ field }}", ""},
		{"debug", "{{ fm.f }}", ""},
		{"debug", "{{ saved[1] }}", "braces"},
		{"debug", "{{ 'a' if x else 'b' }}", "braces"},
	} {
		t.Run(tc.module+tc.code, func(t *testing.T) {
			e, _ := becomeExprEngine(t)
			h := types.Host{Name: "example.com", Vars: map[string]interface{}{"ansible_connection": "local"}}
			e.setHostVar(h.Name, "saved", []interface{}{"a == 1", "a"})
			v := map[string]interface{}{
				"a": 1, "x": true,
				"checks":  []interface{}{"a == 1", "{{ a == 2 }}"},
				"badBare": []interface{}{"a == 2"},
				"good":    []interface{}{true, "a == 1", "{{ a == 1 }}"},
				"cm":      map[string]interface{}{"ready": "a == 1"}, "cl": []interface{}{"a == 1"},
				"field": "a", "fm": map[string]interface{}{"f": "a"},
			}
			key := "that"
			if tc.module == "debug" {
				key = "var"
			}
			task := types.Task{Name: "sample", Module: tc.module, Args: map[string]interface{}{key: tc.code}}
			result := &types.PlayResult{}
			err := e.executeTaskOnHost(context.Background(), &task, &h, v, result)
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				return
			}
			require.NoError(t, err)
			if tc.module == "debug" {
				require.Equal(t, 1, result.Hosts[0].Tasks[0].Output["a"])
			}
		})
	}
}

func TestSourceLiteralConditions(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]interface{}{"config_text": "ordinary", "checks": []interface{}{"true"}}
	ctx := e.lazyEvaluationContext(context.Background(), "", v)
	for _, code := range []string{"'{% raw %}managed{% endraw %}' in config_text", "'{{ x }}' in config_text"} {
		ok, err := e.conditionHolds(ctx, code, v)
		if ok || err != nil {
			t.Errorf("%s: %v %v", code, ok, err)
		}
	}
	_, err := e.conditionHolds(ctx, "{{ checks }}", v)
	require.Error(t, err)
}

func TestSourceBranch(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]interface{}{"endpoint": "{{ 'U' if use_default else endpoint }}", "use_default": true}
	require.Empty(t, e.renderLazyVars(context.Background(), "", v))
	require.Equal(t, "U", v["endpoint"])
	v["use_default"] = false
	v["endpoint"] = "{{ 'U' if use_default else endpoint }}"
	require.ErrorContains(t, e.renderLazyVars(context.Background(), "", v)["endpoint"].err, "cyclic")
}

func TestSourcePending(t *testing.T) {
	e, _ := becomeExprEngine(t)
	for range 40 {
		v := map[string]interface{}{
			"key": "prod_endpoint", "endpoint": "{{ lookup('vars', key, default='fallback') }}",
			"prod_endpoint": "{{ vars[last] }}", "last": "final", "final": "U",
			"other": "{{ vars[key] | default('fallback') }}",
			"names": "{{ query('varnames','^prod_') }}",
		}
		require.Empty(t, e.renderLazyVars(context.Background(), "", v))
		require.Equal(t, "U", v["endpoint"])
		require.Equal(t, "U", v["other"])
		require.Equal(t, []interface{}{"prod_endpoint"}, v["names"])
	}
}

func TestSourceIndirectChain(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]interface{}{"v200": "end"}
	for i := range 200 {
		v[fmt.Sprintf("v%d", i)] = fmt.Sprintf("{{ lookup('vars', 'v%d', default='missing') }}", i+1)
	}
	require.Empty(t, e.renderLazyVars(context.Background(), "", v))
	require.Equal(t, "end", v["v0"])
}

func TestSourceLoopScope(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com", Vars: map[string]interface{}{"ansible_connection": "local"}}
	e.setHostVar(h.Name, "outer", "{{ item }}")
	task := types.Task{Name: "sample", Module: "debug", Args: map[string]interface{}{"msg": "{{ label }}"}, Loop: &types.Loop{Items: []interface{}{"one", "two"}}}
	result := &types.PlayResult{}
	require.NoError(t, e.runLoopOnHost(context.Background(), &task, &h, map[string]interface{}{"item": "{{ outer }}", "label": "{{ item }}"}, result))
	require.Equal(t, "two", result.Hosts[0].Tasks[1].Output["msg"])
}

func TestSourceRuntimeOverride(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	h := types.Host{Name: "example.com", Vars: map[string]interface{}{"ansible_connection": "local"}}
	defs := map[string]interface{}{"label": "{{ 21 + 21 }}"}
	require.NoError(t, inv.AddHost(h.Name, defs, nil))
	run := func(play, taskVars map[string]interface{}, want string) {
		t.Helper()
		result := &types.PlayResult{}
		task := types.Task{Name: "sample", Module: "debug", Vars: taskVars, Args: map[string]interface{}{"msg": "{{ label }}"}}
		require.NoError(t, e.executeTaskOnHost(context.Background(), &task, &h, play, result))
		require.Equal(t, want, result.Hosts[0].Tasks[0].Output["msg"])
	}
	run(defs, nil, "42")
	h.Vars["label"] = defs["label"]
	require.NoError(t, inv.AddHost(h.Name, map[string]interface{}{"label": "new"}, nil))
	run(nil, nil, "{{ 21 + 21 }}")
	run(map[string]interface{}{roleScopeKey: roleVariableScope{vars: defs}}, nil, "42")
	run(nil, defs, "42")
}

func TestSourceShuffled(t *testing.T) {
	e, _ := becomeExprEngine(t)
	type dict = map[string]interface{}
	defs := dict{
		"cert_dir": "/etc/ssl", "tls_cert": "{{ cert_dir }}/server.pem", "broken": "{{ nosuch }}/x",
		"defined_ok": "{{ tls_cert is defined }}", "missing": "{{ nosuch is defined }}", "invalid": "{{ broken is defined }}", "absent": "{{ tls_cert is undefined }}",
		"fallback": "{{ broken | default('safe') }}", "alias": "{{ tls_cert }}", "key": "alias", "indirect": "{{ lookup('vars', key) }}", "dynamic": "{{ vars[key] | default('bad') }}",
		"app":   dict{"root": "/opt/app", "config_dir": "{{ app.root }}/conf", "deep": dict{"x": "{{ app.config_dir }}/x"}},
		"whole": "{{ app }}", "keysv": "{{ app.keys() | list | length }}", "lst": []interface{}{"a", "{{ lst[0] }}b"},
		"mapped": "{{ [app] | map(attribute='config_dir') | list }}", "probe": "{{ app.deep.x is defined }}",
		"looped": "{% for x in lst %}{{ x }}{% endfor %}",
		"names":  "{{ query('varnames','^tls_cert$') }}",
	}
	const cert = "/etc/ssl/server.pem"
	app := dict{"root": "/opt/app", "config_dir": "/opt/app/conf", "deep": dict{"x": "/opt/app/conf/x"}}
	want := dict{"cert_dir": "/etc/ssl", "tls_cert": cert, "alias": cert, "key": "alias", "dynamic": cert, "indirect": cert,
		"defined_ok": "True", "missing": "False", "invalid": "False", "absent": "False", "fallback": "safe",
		"app": app, "whole": app, "keysv": "3", "lst": []interface{}{"a", "ab"}, "mapped": []interface{}{"/opt/app/conf"}, "probe": "True", "looped": "aab", "names": []interface{}{"tls_cert"}}
	keys := slices.Collect(maps.Keys(defs))
	for range 40 {
		rand.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
		v := dict{}
		for _, k := range keys {
			v[k] = defs[k]
		}
		e.lazyEvaluationContext(context.Background(), "example.com", v)
		require.Equal(t, want, v)
	}
}

func TestSourceLeafCycle(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]interface{}{"app": map[string]interface{}{"a": "{{ app.b }}", "b": "{{ app.a }}", "root": "/opt", "path": "{{ app.root }}/app"}, "ok": "{{ app.path }}", "fallback": "{{ app.a | default('safe') }}"}
	ctx := e.lazyEvaluationContext(context.Background(), "example.com", v)
	require.Equal(t, "/opt/app", v["ok"])
	require.ErrorContains(t, ctx.Value(unrenderedKey{}).(map[string]unrenderedVar)["fallback"].err, "cyclic")
	_, err := e.renderEvaluation(ctx, "{{ app.a }}", v)
	require.ErrorContains(t, err, "cyclic")
	require.ErrorContains(t, err, "app.")
}

func TestSourceCurrentHost(t *testing.T) {
	e, _ := becomeExprEngine(t)
	const name = "example.com"
	defs := map[string]interface{}{"root": "/opt", "path": "{{ root }}/app", "via": "{{ hostvars[inventory_hostname].path }}"}
	v := maps.Clone(defs)
	v["inventory_hostname"] = name
	v["host_names"] = "{{ query('varnames', '^hostvars$') }}"
	v["host_probe"] = "{{ hostvars[inventory_hostname].path is defined }}"
	v["hostvars"] = map[string]interface{}{name: defs}
	e.lazyEvaluationContext(context.Background(), name, v)
	require.Equal(t, "/opt/app", v["via"])
	require.Equal(t, "True", v["host_probe"])
	require.Equal(t, []interface{}{"hostvars"}, v["host_names"])
	require.Equal(t, "/opt/app", v["hostvars"].(map[string]interface{})[name].(map[string]interface{})["path"])
}

func TestSourceRunningPlay(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	const name = "example.com"
	h := types.Host{Name: name, Address: name, Vars: map[string]interface{}{"ansible_connection": "local", "base_root": "/opt", "install_root": "{{ base_root }}/app"}}
	require.NoError(t, inv.SetInventory(&types.Inventory{Groups: map[string]*types.Group{"all": {Name: "all", Hosts: map[string]*types.Host{name: &h}}}}))
	hosts, err := inv.GetHosts(name)
	require.NoError(t, err)
	run := func(host *types.Host, module string, args map[string]interface{}) types.TaskResult {
		t.Helper()
		r := &types.PlayResult{}
		require.NoError(t, e.executeTaskOnHost(context.Background(), &types.Task{Name: module, Module: module, Args: args}, host, nil, r))
		return r.Hosts[0].Tasks[0]
	}
	args := map[string]interface{}{"msg": "{{ install_root }}"}
	require.Equal(t, "/opt/app", run(&hosts[0], "debug", args).Output["msg"])
	run(&hosts[0], "add_host", map[string]interface{}{"name": name, "install_root": "/srv/app", "label": "added"})
	require.Equal(t, "/srv/app", run(&hosts[0], "debug", args).Output["msg"])
	require.Equal(t, "added", run(&hosts[0], "debug", map[string]interface{}{"msg": "{{ label }}"}).Output["msg"])
	fresh, err := inv.GetHosts(name)
	require.NoError(t, err)
	require.Equal(t, "/srv/app", run(&fresh[0], "debug", args).Output["msg"])
}

func TestSourceTaskLeaves(t *testing.T) {
	e, _ := becomeExprEngine(t)
	host := types.Host{Name: "example.com", Vars: map[string]interface{}{"ansible_connection": "local"}}
	e.setHostVar(host.Name, "data", "{{ 6 * 7 }}")
	task := types.Task{Name: "sample", Module: "debug", Args: map[string]interface{}{"var": "app.path"}, Vars: map[string]interface{}{
		"app": map[string]interface{}{"root": "{{ data }}", "path": "{{ app.root }}/app"},
	}}
	result := &types.PlayResult{}
	require.NoError(t, e.executeTaskOnHost(context.Background(), &task, &host, nil, result))
	require.Equal(t, "{{ 6 * 7 }}/app", result.Hosts[0].Tasks[0].Output["app.path"])
}

func TestSourceRuntimeHistory(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	const name = "example.com"
	for _, value := range []string{"{{ 1 }}", "{{ 2 }}"} {
		require.NoError(t, inv.AddHost(name, map[string]interface{}{"x": value}, nil))
	}
	for value, want := range map[string]string{"{{ 1 }}": "{{ 1 }}", "{{ 2 }}": "{{ 2 }}", "{{ 3 }}": "3"} {
		v := map[string]interface{}{"x": value}
		e.lazyEvaluationContext(context.Background(), name, v)
		require.Equal(t, want, v["x"])
	}
}

func TestSourceListCycle(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]interface{}{"lst": []interface{}{"{{ lst[0] }}", "a", "{{ lst[1] }}b"}, "ok": "{{ lst[2] }}"}
	ctx := e.lazyEvaluationContext(context.Background(), "example.com", v)
	require.Equal(t, "ab", v["ok"])
	_, err := e.renderEvaluation(ctx, "{{ lst[0] }}", v)
	require.ErrorContains(t, err, "cyclic")
	require.ErrorContains(t, err, "lst[0]")
}

func TestSourceDelegateTemplate(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	const name = "delegate.example.com"
	h := types.Host{Name: name, Address: name, Vars: map[string]interface{}{"ansible_connection": "local", "root": "/opt", "path": "{{ root }}/app", "broken": []interface{}{"good", "{{ nosuch }}"}}}
	require.NoError(t, inv.SetInventory(&types.Inventory{Groups: map[string]*types.Group{"all": {Name: "all", Hosts: map[string]*types.Host{name: &h}}}}))
	require.NoError(t, inv.AddHost(name, map[string]interface{}{"literal": "{{ 42 }}"}, nil))
	dir := t.TempDir()
	src, dest := filepath.Join(dir, "src"), filepath.Join(dir, "out")
	require.NoError(t, os.WriteFile(src, []byte("{{ path }}|{{ literal }}"), 0600))
	task := types.Task{Name: "sample", Module: "template", DelegateTo: name, Args: map[string]interface{}{"src": src, "dest": dest}}
	task.RegisterVars = map[string]string{"seen": "broken is defined"}
	require.NoError(t, e.executeTaskOnHost(context.Background(), &task, &types.Host{Name: "example.com"}, nil, &types.PlayResult{}))
	b, err := os.ReadFile(dest)
	require.NoError(t, err)
	require.Equal(t, "/opt/app|{{ 42 }}", string(b))

	require.Equal(t, false, e.getHostVar("example.com", "seen"))
	require.NoError(t, os.WriteFile(src, []byte("{{ broken | to_json }}"), 0600))
	err = e.executeTaskOnHost(context.Background(), &task, &types.Host{Name: "example.com"}, nil, &types.PlayResult{})
	require.ErrorContains(t, err, "nosuch")
}

func TestSourceFailedEntries(t *testing.T) {
	type dict = map[string]interface{}
	defs := dict{
		"bl":     []interface{}{"a", "{{ nosuch }}", "c"},
		"bm":     dict{"a": 1, "b": "{{ nosuch }}"},
		"alb":    "{{ bl }}",
		"joined": "{{ bl | join(',') }}",
		"only":   dict{"b": "{{ nosuch }}"},
		"cfg":    dict{"base": "/b", "paths": []interface{}{"{{ cfg.base }}/1", "{{ cfg.base }}/2"}},
	}
	e, _ := becomeExprEngine(t)
	v := maps.Clone(defs)
	ctx := e.lazyEvaluationContext(context.Background(), "example.com", v)
	for code, want := range map[string]string{
		"bl[0]": "a", "bl[2]": "c", "bl[-1]": "c", "bm.a": "1",
		"bl[1] | default('d')": "d", "bm.b | default('d')": "d", "alb[2]": "c", "bm.b is undefined": "True",
		"bl | length": "3", "bm is mapping": "True", "bl is sequence": "True",
		"'zz' not in bm": "True", "'b' in bm": "True", "bm.keys() | length": "2",
		"cfg.paths | join(',')": "/b/1,/b/2", "cfg | to_json | from_json == cfg": "True",
	} {
		t.Run(code, func(t *testing.T) {
			got, err := e.renderEvaluation(ctx, "{{ "+code+" }}", v)
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
	for _, code := range []string{
		"bl", "bm", "alb", "only", "joined | to_json", "alb | to_json", "bl[1] | to_json",
		"bm.b.x | to_json", "bl[1]", "bm.b", "bl | join(',')", "bm | to_json",
		"bl | map('upper') | list", "bl | select | list", "bl | sort", "bm | dict2items", "lookup('vars', 'bl')",
	} {
		t.Run(code, func(t *testing.T) {
			_, err := e.renderEvaluation(ctx, "{{ "+code+" }}", v)
			require.ErrorContains(t, err, "nosuch")
			switch code {
			case "bl", "alb":
				require.ErrorContains(t, err, "bl[1]")
			case "bm":
				require.ErrorContains(t, err, "bm.b")
			}
		})
	}
	dir := t.TempDir()
	src, dest := filepath.Join(dir, "src"), filepath.Join(dir, "out")
	require.NoError(t, os.WriteFile(src, []byte("{{ bm }}"), 0600))
	host := types.Host{Name: "example.com", Vars: dict{"ansible_connection": "local"}}
	for name, task := range map[string]types.Task{
		"copy":       {Module: "copy", Args: dict{"content": "{{ bl }}", "dest": dest}},
		"template":   {Module: "template", Args: dict{"src": src, "dest": dest}},
		"fact":       {Module: "set_fact", Args: dict{"x": "{{ bm }}"}},
		"loop":       {Loop: &types.Loop{Expr: "bl"}},
		"items":      {Loop: &types.Loop{Items: []interface{}{"{{ bm }}"}}},
		"env":        {Environment: dict{"VALUE": "{{ bl }}"}},
		"debug-var":  {Args: dict{"var": "bm"}},
		"projection": {RegisterVars: map[string]string{"x": "bm"}},
		"delegate":   {DelegateTo: "localhost", Args: dict{"msg": "{{ alb }}"}},
	} {
		t.Run(name, func(t *testing.T) {
			task.Name = name
			if task.Module == "" {
				task.Module = "debug"
			}
			if task.Args == nil {
				task.Args = dict{"msg": "ok"}
			}
			run := e.executeTaskOnHost
			if task.Loop != nil {
				run = e.runLoopOnHost
			}
			err := run(context.Background(), &task, &host, defs, &types.PlayResult{})
			require.ErrorContains(t, err, "nosuch")
		})
	}
}
