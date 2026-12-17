package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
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
