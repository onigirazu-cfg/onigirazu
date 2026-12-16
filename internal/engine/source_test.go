package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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
	task := types.Task{Name: "sample", Module: "assert", Args: map[string]interface{}{"that": "{% if a %}true{% else %}false{% endif %}"}}
	require.NoError(t, e.executeTaskOnHost(context.Background(), &task, &h, map[string]interface{}{"a": true}, &types.PlayResult{}))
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
