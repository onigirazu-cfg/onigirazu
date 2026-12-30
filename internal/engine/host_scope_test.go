package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestHostScope(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	const a, b, data = "a.example.com", "b.example.com", "{{ 6 * 7 }}"
	require.NoError(t, inv.AddHost(a, nil, nil))
	require.NoError(t, inv.AddHost(b, map[string]any{"added": data}, nil))
	e.setFacts(b, map[string]any{"fact": data})
	hosts, err := inv.GetHosts("all")
	require.NoError(t, err)
	e.setHostVar(b, "color", "red")
	e.setHostVar(a, "color", "blue")
	for _, task := range []types.Task{
		{Module: "debug", Args: map[string]any{"msg": "{{ fact }}"}, Register: "reg"},
		{Module: "set_fact", Args: map[string]any{"saved": "{{ fact }}"}},
	} {
		require.NoError(t, e.executeTask(t.Context(), &task, hosts[1:], nil, &types.PlayResult{}))
	}
	vars := map[string]any{"hv": "{{ color }}-h"}
	for _, key := range []string{"fact", "reg.msg", "added", "saved", "hv"} {
		path := "hostvars['" + b + "']." + key
		vars["alias"] = "{{ " + path + " }}"
		want := data
		if key == "hv" {
			want = "red-h"
		}
		task := types.Task{Module: "set_fact", Args: map[string]any{"seen": "{{ " + path + " }}|{{ alias }}"}}
		require.NoError(t, e.executeTask(t.Context(), &task, hosts[:1], vars, &types.PlayResult{}))
		require.Equal(t, want+"|"+want, e.getHostVar(a, "seen"))
	}
	for _, code := range []string{
		"hostvars | length == 2",
		"inventory_hostname in hostvars",
		"hostvars.keys() | length == 2",
		"hostvars.values() | length == 2",
		"hostvars | dict2items | length == 2",
		"hostvars['b.example.com'].hv == 'red-h'",
	} {
		check := types.Task{Module: "assert", Args: map[string]any{"that": code}}
		require.NoError(t, e.executeTask(t.Context(), &check, hosts, map[string]any{"hv": "{{ color }}-h"}, &types.PlayResult{}), code)
	}
	task := types.Task{Module: "set_fact", Vars: map[string]any{"color": "{{ hostvars[inventory_hostname].color }}-green", "group_names": []any{"expected"}, "groups": map[string]any{}}, Args: map[string]any{"seen": "{{ color }} {{ group_names | join(',') }} {{ groups.all | length }}"}}
	require.NoError(t, e.executeTask(t.Context(), &task, hosts[:1], nil, &types.PlayResult{}))
	require.Equal(t, "blue-green expected 2", e.getHostVar(a, "seen"))
	task = types.Task{
		Module: "set_fact", Register: "current", Loop: &types.Loop{Items: []any{"one", "two"}},
		Args: map[string]any{
			"color":   "{{ item }}",
			"seen":    "{{ hostvars[inventory_hostname].color }} {{ color }}",
			"visible": "{{ hostvars[inventory_hostname].item is defined }} {{ hostvars[inventory_hostname].current is defined }}",
		},
	}
	require.NoError(t, e.executeTask(t.Context(), &task, hosts[:1], nil, &types.PlayResult{}))
	require.Equal(t, "blue one", e.getHostVar(a, "seen"))
	require.Equal(t, "False False", e.getHostVar(a, "visible"))
}

func TestHostScopeMagic(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	require.NoError(t, inv.AddHost("example.com", nil, nil))
	hosts, err := inv.GetHosts("all")
	require.NoError(t, err)
	task := types.Task{Module: "set_fact", Vars: map[string]any{"inventory_hostname": "{{ alias }}", "ansible_check_mode": true, "ansible_play_hosts": []any{"extra"}}, Args: map[string]any{"seen": "{{ inventory_hostname }} {{ ansible_check_mode }} {{ ansible_play_hosts | length }}"}}
	require.NoError(t, e.executeTask(t.Context(), &task, hosts, map[string]any{"alias": "other"}, &types.PlayResult{}))
	require.Equal(t, "other False 0", e.getHostVar("example.com", "seen"))
}

func TestHostScopeAllocation(t *testing.T) {
	measure := func(n int) uint64 {
		e, _ := becomeExprEngine(t)
		inv := inventory.NewManager(nil, e.logger, nil)
		e.inventoryMgr = inv
		for i := range n {
			require.NoError(t, inv.AddHost(fmt.Sprintf("h%d.example.com", i), nil, nil))
		}
		hosts, err := inv.GetHosts("all")
		require.NoError(t, err)
		var start, end runtime.MemStats
		runtime.ReadMemStats(&start)
		ctx := e.taskInventory(t.Context(), nil)
		for _, h := range hosts {
			v := e.hostVariables(&h, nil)
			c := e.lazyHostContext(ctx, &h, v)
			got, err := e.renderEvaluation(c, "{{ hostvars[inventory_hostname].inventory_hostname }}", v)
			require.NoError(t, err)
			require.Equal(t, h.Name, got)
		}
		runtime.ReadMemStats(&end)
		t.Log(n, end.TotalAlloc-start.TotalAlloc)
		return end.TotalAlloc - start.TotalAlloc
	}
	small := measure(256)
	require.Less(t, measure(1024), 6*small)
}

func TestHostScopeFallback(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com"}
	v := map[string]any{"alias": "{{ greeting }}", "greeting": "hello", "bad": "{{ missing }}"}
	ctx := e.lazyHostContext(t.Context(), &h, v)
	for code, want := range map[string]string{`{{ upper .alias }}`: "HELLO", `{{ index . "alias" }}`: "hello", `{% if eq .alias "hello" %}yes{% endif %}`: "yes"} {
		got, err := e.renderEvaluation(ctx, code, v)
		require.NoError(t, err, code)
		require.Equal(t, want, got)
		args, err := e.renderEvaluationArgs(ctx, map[string]any{"msg": code}, v)
		require.NoError(t, err)
		require.Equal(t, want, args["msg"])
	}
}

func TestHostScopeActions(t *testing.T) {
	for _, tc := range []struct {
		module, key string
		value       any
		fail        bool
	}{
		{"assert", "that", []any{"color == 'blue'"}, false},
		{"assert", "that", []any{false}, true},
		{"debug", "var", "labels.display-name", false},
		{"assert", "that", "{{ data }}", true},
		{"debug", "var", "{{ data }}", true},
	} {
		e, _ := becomeExprEngine(t)
		h := types.Host{Name: "example.com"}
		e.setHostVar(h.Name, "data", "color")
		task := types.Task{Module: types.DynamicAction, Args: map[string]any{"_module": "{{ sel }}", tc.key: tc.value}}
		r := &types.PlayResult{}
		err := e.executeTaskOnHost(t.Context(), &task, &h, map[string]any{"sel": tc.module, "labels": map[string]any{"display-name": "expected"}, "color": "blue"}, r)
		require.Equal(t, tc.fail, err != nil, "%v", err)
		if !tc.fail && tc.module == "debug" {
			require.Equal(t, "expected", r.Hosts[0].Tasks[0].Output["labels.display-name"])
		}
	}
}

func TestHostScopeConditions(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com", Address: "localhost"}
	file := filepath.Join(t.TempDir(), "state")
	require.NoError(t, os.WriteFile(file, []byte("old"), 0600))
	vars := map[string]any{"before": "{{ lookup('file', '" + file + "') }}", "color": "blue"}
	task := types.Task{Module: "copy", Args: map[string]any{"dest": file, "content": "{{ before }}-new"}, Vars: map[string]any{"local": "{{ before }}"}, ChangedWhen: "before == 'old'", FailedWhen: "local != 'old-new'"}
	r := &types.PlayResult{}
	require.NoError(t, e.executeTaskOnHost(t.Context(), &task, &h, vars, r))
	require.False(t, r.Hosts[0].Tasks[0].Changed)
	task = types.Task{Module: "debug", Vars: map[string]any{"color": "{{ color }}-green"}, Args: map[string]any{"msg": "{{ color }}"}}
	require.ErrorContains(t, e.executeTaskOnHost(t.Context(), &task, &h, vars, &types.PlayResult{}), "cyclic")
}

func TestHostScopeActionLine(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	require.NoError(t, inv.AddHost("delegate.example.com", map[string]any{"ansible_connection": "local", "only_here": "present"}, nil))
	h := types.Host{Name: "example.com", Address: "localhost"}
	dir := t.TempDir()
	src, dest := filepath.Join(dir, "src"), filepath.Join(dir, "out")
	require.NoError(t, os.WriteFile(src, []byte("{{ only_here }} {{ inventory_hostname }}"), 0600))
	task := types.Task{Module: types.DynamicAction, DelegateTo: "delegate.example.com", Args: map[string]any{"_action": "{{ an }} {{ aa }}"}}
	e.setHostVar(h.Name, "aa", "src="+src+" dest="+dest)
	require.NoError(t, e.executeTaskOnHost(t.Context(), &task, &h, map[string]any{"an": "template"}, &types.PlayResult{}))
	got, err := os.ReadFile(dest)
	require.NoError(t, err)
	require.Equal(t, "present example.com", string(got))
	e.setHostVar(h.Name, "aa", "var=color")
	require.Error(t, e.executeTaskOnHost(t.Context(), &task, &h, map[string]any{"an": "debug", "color": "blue"}, &types.PlayResult{}))
}

func TestDelegatedFactActions(t *testing.T) {
	for _, tc := range []struct {
		source, module string
		delegate       bool
	}{
		{"setup: {filter: ansible_hostname}", "setup", false},
		{"gather_facts: {}", "gather_facts", true},
		{"action: {module: '{{ selector }}'}", "setup", true},
		{"action: '{{ selector }}'", "gather_facts", false},
		{"action: '{{ selector }} {{ options }}'", "setup", true},
	} {
		t.Run(tc.source, func(t *testing.T) {
			e, _ := becomeExprEngine(t)
			inv := inventory.NewManager(nil, e.logger, nil)
			e.inventoryMgr = inv
			const a, b = "a.example.com", "b.example.com"
			require.NoError(t, inv.AddHost(b, map[string]any{"ansible_connection": "local"}, nil))
			h := types.Host{Name: a, Port: 2222, Vars: map[string]any{"ansible_connection": "local"}}
			var task types.Task
			require.NoError(t, yaml.Unmarshal([]byte(fmt.Sprintf("%s\ndelegate_to: %s\ndelegate_facts: %t\nregister: result", tc.source, b, tc.delegate)), &task))
			require.NoError(t, e.executeTask(t.Context(), &task, []types.Host{h}, map[string]any{"selector": tc.module, "options": "filter=ansible_kernel"}, &types.PlayResult{}))
			owner, other := a, b
			port := h.Port
			if tc.delegate {
				owner, other = b, a
				target, err := e.delegateHost(t.Context(), b, nil)
				require.NoError(t, err)
				port = target.Port
			}
			facts, ok := e.hostFactsOf(owner)
			require.True(t, ok)
			require.Equal(t, owner, facts["onigirazu_hostname"])
			require.Equal(t, port, facts["onigirazu_port"])
			require.Contains(t, facts["ansible_facts"], "hostname")
			_, ok = e.hostFactsOf(other)
			require.False(t, ok)
			require.Nil(t, e.getHostVar(b, "result"))
			require.Nil(t, e.getHostVar(b, "ansible_facts"))
			require.NotNil(t, e.getHostVar(a, "result"))
		})
	}
}

func TestExtraMagicPrecedence(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	require.NoError(t, inv.AddHost("example.com", nil, nil))
	hosts, err := inv.GetHosts("all")
	require.NoError(t, err)
	e.limit = "all"
	e.extraVars = map[string]any{"group_names": "extra"}
	for name := range notLazy {
		e.extraVars[name] = "extra"
	}
	for _, local := range []map[string]any{nil, {"group_names": "task", "other": 1}} {
		for name := range e.extraVars {
			task := types.Task{Module: "set_fact", Vars: local, Args: map[string]any{"seen": "{{ " + name + " }}"}}
			require.NoError(t, e.executeTask(t.Context(), &task, hosts, nil, &types.PlayResult{}))
			if got := e.getHostVar("example.com", "seen"); got != "extra" {
				t.Errorf("%s with %v = %v", name, local, got)
			}
		}
	}
}

func TestStaticMetaEndHost(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com"}
	e.startPlayHandlers([]types.Host{h}, nil, nil)
	task := types.Task{Module: "meta", Args: map[string]any{"free_form": "end_host"}, BecomeSet: true, BecomeExpr: "{{ missing }}"}
	require.NoError(t, e.executeTaskOnHost(t.Context(), &task, &h, nil, &types.PlayResult{}))
	require.True(t, e.hostEnded(h.Name))
}

func TestDebugEscapedKey(t *testing.T) {
	e, _ := becomeExprEngine(t)
	const path = `settings["C:\\Temp"]`
	task := types.Task{Module: "debug", Args: map[string]any{"var": path}}
	vars := map[string]any{"settings": map[string]any{`C:\Temp`: "ok"}}
	r := &types.PlayResult{}
	require.NoError(t, e.executeTaskOnHost(t.Context(), &task, &types.Host{Name: "example.com"}, vars, r))
	require.Equal(t, "ok", r.Hosts[0].Tasks[0].Output[path])
}

func TestFallbackLazyEntries(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]any{"settings": map[string]any{"good": "ok", "bad": "{{ missing_sibling }}"}, "target": "greeting", "greeting": "{{ suffix }}", "suffix": "hello"}
	v["services"], v["idx"] = []any{"{{ suffix }}", "{{ missing_service }}"}, 0
	v["enabled"] = "{{ suffix }}"
	v["broken"] = "{{ missing_top }}"
	v["other"] = map[string]any{"bad": "{{ missing_other }}"}
	ctx := e.lazyHostContext(t.Context(), &types.Host{Name: "example.com"}, v)
	read := false
	expression.Scope(ctx)["unused"] = expression.Deferred("unused", func() (any, error) {
		read = true
		return "{{ suffix }}", nil
	})
	got, err := e.renderEvaluation(ctx, "{{ greeting }}", v)
	require.NoError(t, err)
	require.Equal(t, "hello", got)
	require.False(t, read)
	for code, want := range map[string]string{
		"{{ index .services .idx }}":      "hello",
		"{{ index . `greeting` }}":        "hello",
		"{% if .enabled %}yes{% endif %}": "yes",
		"{{ .settings.good }}":            "ok",
		"{{ index . .target }}":           "hello",
		"{{ upper .settings.good }}":      "OK",
		`{{ index .settings "good" }}`:    "ok",
		`{{ index . "unused" }}`:          "{{ suffix }}",
	} {
		got, err := e.renderEvaluation(ctx, code, v)
		if err != nil || got != want {
			t.Errorf("%s = %q, %v", code, got, err)
		}
	}
	for code, cause := range map[string]string{
		"{{ .settings.bad }}":                  "missing_sibling",
		`{{ index . "broken" }}`:               "missing_top",
		"{{ index .services 1 }}":              "missing_service",
		"{% if .settings.bad %}yes{% endif %}": "missing_sibling",
	} {
		_, err := e.renderEvaluation(ctx, code, v)
		require.ErrorContains(t, err, cause)
		require.NotContains(t, err.Error(), "missing_other")
	}
}

func TestIndirectDebugPaths(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com"}
	task := types.Task{Module: "debug", Args: map[string]any{"var": "{{ debug_key }}"}}
	vars := map[string]any{"settings": map[string]any{"foo": []any{"ok"}}}
	vars["services"], vars["idx"] = []any{"ok"}, 0
	for _, path := range []string{"settings.foo", "settings['foo'][0]", "services[ idx ]"} {
		vars["debug_key"] = path
		r := &types.PlayResult{}
		require.NoError(t, e.executeTaskOnHost(t.Context(), &task, &h, vars, r))
		want := any("ok")
		if path == "settings.foo" {
			want = []any{"ok"}
		}
		require.Equal(t, want, r.Hosts[0].Tasks[0].Output[path])
	}
	e.setHostVar(h.Name, "debug_key", "settings.foo")
	require.Error(t, e.executeTaskOnHost(t.Context(), &task, &h, vars, &types.PlayResult{}))
}

func TestDynamicBatchActions(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	hosts := []types.Host{{Name: "a.example.com"}, {Name: "b.example.com"}}
	task := types.Task{Module: types.DynamicAction, Args: map[string]any{"_module": "{{ selector }}", "name": "new-{{ inventory_hostname }}"}, Register: "created", Serial: true}
	require.NoError(t, e.executeTask(t.Context(), &task, hosts, map[string]any{"selector": "add_host"}, &types.PlayResult{}))
	all, err := inv.GetHosts("all")
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, "new-a.example.com", all[0].Name)
	require.Equal(t, e.getHostVar(hosts[0].Name, "created"), e.getHostVar(hosts[1].Name, "created"))

	// A different action on the second host must keep its own result.
	hosts[1].Vars = map[string]any{"selector": "set_fact"}
	require.NoError(t, e.executeTask(t.Context(), &task, hosts, map[string]any{"selector": "add_host"}, &types.PlayResult{}))
	require.Contains(t, e.getHostVar(hosts[1].Name, "created"), "onigirazu_facts")
	task.Loop = &types.Loop{Items: []any{"one", "two"}}
	require.NoError(t, e.executeTask(t.Context(), &task, hosts, map[string]any{"selector": "add_host"}, &types.PlayResult{}))
	got := e.getHostVar(hosts[1].Name, "created").(map[string]any)["results"].([]any)
	require.Len(t, got, 2)
	require.Contains(t, got[0], "onigirazu_facts")
	hosts[1].Vars = nil
	require.NoError(t, e.executeTask(t.Context(), &task, hosts, map[string]any{"selector": "add_host"}, &types.PlayResult{}))
	require.Equal(t, e.getHostVar(hosts[0].Name, "created"), e.getHostVar(hosts[1].Name, "created"))
}

func TestDynamicMetaFlush(t *testing.T) {
	e, _ := becomeExprEngine(t)
	hosts := []types.Host{{Name: "example.com"}}
	handler := types.Task{Name: "save", Module: types.DynamicAction, Args: map[string]any{"_module": "{{ selector }}", "ran": true}}
	e.startPlayHandlers(hosts, []types.Task{handler}, map[string]any{"selector": "set_fact"})
	e.notifyHandlers([]string{"save"}, hosts[0].Name)
	task := types.Task{Module: types.DynamicAction, Args: map[string]any{"_action": "{{ selector }} flush_handlers"}}
	require.NoError(t, e.executeTask(t.Context(), &task, hosts, map[string]any{"selector": "meta"}, &types.PlayResult{}))
	require.Equal(t, true, e.getHostVar(hosts[0].Name, "ran"))
}

func TestImplicitLocalhostScope(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	require.NoError(t, inv.SetInventory(&types.Inventory{Groups: map[string]*types.Group{
		"all": {Name: "all", Hosts: map[string]*types.Host{"example.com": {Name: "example.com"}},
			Vars: map[string]any{"ansible_host": "192.0.2.9", "ansible_port": 2222, "ansible_connection": "ssh",
				"ansible_user": "{{ login_of_other_hosts }}"}},
	}, LocalhostVars: map[string]any{"ansible_become_password": "localhost-example-secret"}}))
	require.NotContains(t, logger.Scrub("localhost-example-secret"), "example")
	local, err := inv.GetHosts("localhost")
	require.NoError(t, err)
	h, err := e.resolveConnection(t.Context(), local[0], nil)
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1", h.Address)
	require.Equal(t, 22, h.Port)
	require.Equal(t, "local", h.Vars["onigirazu_connection"])
	forced, err := AdhocConnection(t.Context(), e.templateEngine, inv, local[0], map[string]any{"ansible_connection": "ssh"})
	require.NoError(t, err)
	require.Equal(t, "local", forced.Vars["ansible_connection"])
	save := types.Task{Module: "set_fact", Args: map[string]any{"saved": "earlier"}}
	require.NoError(t, e.executeTask(t.Context(), &save, local, nil, &types.PlayResult{}))
	hosts, err := inv.GetHosts("all")
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	for _, code := range []string{
		"hostvars['localhost'] is defined",
		"hostvars['localhost'].saved == 'earlier'",
		"hostvars['localhost'].ansible_connection == 'local'",
		"hostvars['localhost'].group_names == []",
		"'localhost' not in hostvars.keys()",
		"'localhost' not in groups.all",
	} {
		task := types.Task{Module: "assert", Args: map[string]any{"that": code}}
		require.NoError(t, e.executeTask(t.Context(), &task, hosts, nil, &types.PlayResult{}), code)
	}
}
