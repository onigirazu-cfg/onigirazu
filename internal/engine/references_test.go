package engine

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestContainerReferences(t *testing.T) {
	type dict = map[string]any
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com", Address: "localhost"}
	defs := dict{
		"service":       dict{"port": 8080, "url": "http://example.com:{{ service_alias.port }}"},
		"service_alias": "{{ service }}",
		"settings":      dict{"tls": true, "scheme": "{{ 'https' if 'tls' in settings else 'http' }}", "n": "{{ settings | length }}", "ks": "{{ settings.keys() | sort | join(',') }}", "no": "{{ 'zz' in settings }}"},
		"cs":            dict{"checks": []any{"port == 443"}, "bad": []any{"port == 444"}, "field": "port"}, "port": 443, "app": "{{ cs }}", "app2": "{{ app }}",
		"config": dict{"override": "{{ missing_override }}", "ok": 1}, "use_override": false, "default_path": "/opt",
		"chosen": "{{ config if true else missing }}",
	}
	const conditional = "{% if use_override %}{{ config.override }}{% else %}{{ default_path }}{% endif %}"
	cases := dict{
		"{{ service_alias.port is defined }}": "True",
		"{{ service.url }}":                   "http://example.com:8080",
		"{{ service_alias.url }}":             "http://example.com:8080",
		"{{ settings }}":                      dict{"tls": true, "scheme": "https", "n": "5", "ks": "ks,n,no,scheme,tls", "no": "False"},
		conditional:                           "/opt", "{{ chosen.ok }}": "1", "{{ chosen is defined }}": "True",
		"{{ [chosen] | map(attribute='ok') | first }}": "1",
	}
	for code, want := range cases {
		t.Run(code, func(t *testing.T) {
			v := maps.Clone(defs)
			ctx := e.lazyHostContext(t.Context(), &h, v)
			got, err := e.renderEvaluationArgs(ctx, dict{"v": code}, v)
			require.NoError(t, err)
			require.Equal(t, want, got["v"])
		})
	}
	for _, code := range []string{"app.checks", "app2.checks", "app2.checks[0]", "app.bad", "app2.field"} {
		t.Run(code, func(t *testing.T) {
			task := types.Task{Module: "assert", Args: dict{"that": "{{ " + code + " }}"}}
			if code == "app2.field" {
				task.Module = "debug"
				task.Args = dict{"var": "{{ app2.field }}"}
			}
			err := e.executeTaskOnHost(t.Context(), &task, &h, defs, &types.PlayResult{})
			if code == "app.bad" {
				require.ErrorContains(t, err, "Assertion failed")
			} else {
				require.NoError(t, err)
			}
		})
	}
	dir := t.TempDir()
	src, dest := filepath.Join(dir, "in"), filepath.Join(dir, "out")
	require.NoError(t, os.WriteFile(src, []byte(conditional), 0600))
	task := types.Task{Module: "template", Args: dict{"src": src, "dest": dest}}
	require.NoError(t, e.executeTaskOnHost(t.Context(), &task, &h, defs, &types.PlayResult{}))
	b, err := os.ReadFile(dest)
	require.NoError(t, err)
	require.Equal(t, "/opt", string(b))
}

func TestReadOnlySelectedEntries(t *testing.T) {
	e, _ := becomeExprEngine(t)
	calls := 0
	e.templateEngine.(*template.Engine).SetSecretLookup(func(string, string, string) (string, error) { calls++; return "value", nil })
	v := map[string]any{"m": map[string]any{"x": "{{ bitwarden('x') }}", "y": "{{ bitwarden('y') }}"}, "alias": "{{ m }}", "unused": "{{ bitwarden('z') }}"}
	ctx := e.lazyHostContext(t.Context(), &types.Host{Name: "example.com"}, v)
	got, err := e.renderEvaluation(ctx, "{{ alias | length }}{{ alias.x }}{{ m.x | default(unused) }}{% if false %}{{ m.y }}{% endif %}", v)
	require.NoError(t, err)
	require.Equal(t, "2valuevalue", got)
	require.Equal(t, 1, calls)
	got, err = e.renderEvaluation(t.Context(), "{{ 'present' | default(bitwarden('unused')) }}", nil)
	require.NoError(t, err)
	require.Equal(t, "present", got)
	require.Equal(t, 1, calls)
}

func TestRuntimeToggle(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	h := types.Host{Name: "example.com", Address: "localhost", Vars: map[string]any{"enabled": false}}
	require.NoError(t, inv.SetInventory(&types.Inventory{Groups: map[string]*types.Group{"all": {Name: "all", Hosts: map[string]*types.Host{h.Name: &h}}}}))
	hosts, err := inv.GetHosts(h.Name)
	require.NoError(t, err)
	for _, enabled := range []bool{false, true, false} {
		add := types.Task{Module: "add_host", Args: map[string]any{"name": h.Name, "enabled": enabled}}
		require.NoError(t, e.executeTask(t.Context(), &add, hosts, nil, &types.PlayResult{}))
		r := &types.PlayResult{}
		task := types.Task{Module: "debug", Args: map[string]any{"msg": "{{ enabled }} {{ pv }} {{ hostvars[inventory_hostname].enabled }}"}}
		require.NoError(t, e.executeTask(t.Context(), &task, hosts, map[string]any{"pv": "{{ enabled }}"}, r))
		w := map[bool]string{true: "True", false: "False"}[enabled]
		require.Equal(t, w+" "+w+" "+w, r.Hosts[0].Tasks[0].Output["msg"])
	}
}

func TestUnusedInventoryCost(t *testing.T) {
	e, _ := becomeExprEngine(t)
	hosts := []types.Host{{Name: "example.com", Address: "localhost"}}
	task := types.Task{Module: "debug", Args: map[string]any{"msg": "{{ pv }}"}}
	cost := func(n int) float64 {
		e.inventoryView.hosts = make([]types.Host, n)
		for i := range e.inventoryView.hosts {
			e.inventoryView.hosts[i].Name = fmt.Sprintf("h%d.example.com", i)
		}
		e.inventoryView.valid = true
		return testing.AllocsPerRun(5, func() {
			require.NoError(t, e.executeTask(t.Context(), &task, hosts, map[string]any{"pv": "{{ 42 }}"}, &types.PlayResult{}))
		})
	}
	small := cost(1)
	require.Less(t, cost(1000), small+100)
}

// Each generator returns both a definition and its value in a simple
// eager interpreter. References only point at earlier nodes.
func TestRandomReferences(t *testing.T) {
	e, _ := becomeExprEngine(t)
	r := rand.New(rand.NewPCG(42, 91))
	for range 20 {
		defs, want := map[string]any{}, map[string]any{}
		var build func(int, int) (any, any)
		build = func(i, depth int) (any, any) {
			if depth > 0 && r.IntN(2) == 0 {
				a, x := build(i, depth-1)
				b, y := build(i, depth-1)
				if r.IntN(2) == 0 {
					return []any{a, b}, []any{x, y}
				}
				return map[string]any{"a": a, "b": b}, map[string]any{"a": x, "b": y}
			}
			if i == 0 {
				return "ok", "ok"
			}
			k := fmt.Sprintf("v%d", r.IntN(i))
			switch r.IntN(7) {
			case 0:
				return "{{ " + k + " if true else missing }}", want[k]
			case 1:
				return "{{ missing | default(" + k + ") }}", want[k]
			case 2:
				return "{{ " + k + " is defined }}", "True"
			case 3:
				return "{{ 'ok' | upper }}", "OK"
			case 4:
				return "{{ missing if false else " + k + " }}", want[k]
			case 5:
				return "{{ missing is defined }}", "False"
			default:
				return "{{ " + k + " }}", want[k]
			}
		}
		for i := range 15 {
			k := fmt.Sprintf("v%d", i)
			defs[k], want[k] = build(i, 3)
		}
		keys := slices.Sorted(maps.Keys(defs))
		for range 8 {
			r.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
			v := maps.Clone(defs)
			ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
			for _, k := range keys {
				got, err := e.renderEvaluationArgs(ctx, map[string]any{"v": "{{ " + k + " }}"}, v)
				require.NoError(t, err, k)
				require.Equal(t, want[k], got["v"], k)
			}
		}
	}
}

func TestReferenceBoundaries(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com", Address: "localhost"}
	defs := map[string]any{"m": map[string]any{"ok": 1, "bad": "{{ missing_source }}"}, "alias": "{{ m }}", "unused": "{{ unused }}"}
	task := types.Task{Module: "debug", Vars: defs, Args: map[string]any{"msg": "{{ alias.ok }}"}}
	t.Run("task field", func(t *testing.T) {
		require.NoError(t, e.executeTaskOnHost(t.Context(), &task, &h, nil, &types.PlayResult{}))
	})
	file := filepath.Join(t.TempDir(), "vars.yml")
	require.NoError(t, os.WriteFile(file, []byte("value: '{{ alias }}'"), 0600))
	task = types.Task{Module: "include_vars", Args: map[string]any{"file": file}}
	read := func(key string, vars map[string]any) (any, error) {
		r := &types.PlayResult{}
		err := e.executeTaskOnHost(t.Context(), &types.Task{Module: "debug", Args: map[string]any{"msg": "{{ " + key + " }}"}}, &h, vars, r)
		return r.Hosts[0].Tasks[0].Output["msg"], err
	}
	require.NoError(t, e.executeTaskOnHost(t.Context(), &task, &h, defs, &types.PlayResult{}))
	_, err := read("value", defs)
	require.ErrorContains(t, err, "m.bad")
	require.NoError(t, os.WriteFile(file, []byte("value: '{{ option.key }}'\noption: {key: '{{ alias.ok }}'}"), 0600))
	require.NoError(t, e.executeTaskOnHost(t.Context(), &task, &h, defs, &types.PlayResult{}))
	got, err := read("value", defs)
	require.NoError(t, err)
	require.Equal(t, "1", got)
	require.NoError(t, os.WriteFile(file, []byte("path: '{{ cfg.path }}'\ncfg: {path: '{{ base }}/app'}\nbase: /srv"), 0600))
	require.NoError(t, e.executeTaskOnHost(t.Context(), &task, &h, nil, &types.PlayResult{}))
	got, err = read("path", nil)
	require.NoError(t, err)
	require.Equal(t, "/srv/app", got)
}

func TestDeferredOperations(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com"}
	v := map[string]any{
		"lu": []any{"a", "{{ nosuch }}"}, "al": "{{ lu }}",
		"du":      map[string]any{"a": "{{ nosuch }}"},
		"nested":  []any{[]any{"a", "{{ nosuch }}"}, "{{ nosuch }}"},
		"invalid": []any{"{{ t | list }}", "{{ n | length }}"},
		"num":     "{{ n }}", "flag": "{{ t }}",
		"lc": []any{"{{ lc }}", 1}, "s": "aβ", "n": 5, "t": true,
	}
	ctx := e.lazyHostContext(t.Context(), &h, v)
	for code, want := range map[string]any{
		"lu == lu": "True", "lu == 80": "False", "lu != ['a']": "True", "lu == ['b',2]": "False",
		"lu in [lu]": "True", "80 in [lu]": "False", "1 in lc": "True", "du == lu": "False",
		"lu | first": "a", "lu[:1]": []any{"a"}, "(lu + lu) | length": "4",
		"lu | last | default('q')": "q", "(lu | last) is defined": "False",
		"lu | map('default','Q') | list": []any{"a", "Q"}, "lu | select('defined') | list": []any{"a"},
		"s | list": []any{"a", "β"}, "du | list": []any{"a"},
		"nested | map('default', 'Q') | first | first": "a",
		"nested | select('defined') | first | length":  "2",
		"invalid | select('defined') | list":           nil,
		"invalid | map('default','Q') | list":          nil,
		"num | list":                                   nil, "flag | list": nil, "num == 5": "True", "flag == 1": "True",
		"du == {'b':1}": "False", "du == {'a':1}": nil,
		"du.values() | list": nil, "lu | join(',')": nil,
		"lu == al": nil, "lu == ['a',2]": nil, "lu | last": nil, "lu | list | length": nil,
		"nosuch == 1": nil, "n | list": nil, "t | list": nil,
	} {
		t.Run(code, func(t *testing.T) {
			got, err := e.renderEvaluationArgs(ctx, map[string]any{"v": "{{ " + code + " }}"}, v)
			if want == nil {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, want, got["v"])
		})
	}
}

func TestWrappedConditions(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com", Address: "localhost"}
	v := map[string]any{"d": map[string]any{"x": 1}, "s": "abc", "t": true, "n": 5}
	for _, tc := range []struct {
		that any
		when string
		fail bool
	}{
		{"{{ d }}", "", true}, {[]any{"{{ d }}"}, "", true}, {"{{ [t] }}", "", false},
		{"true", "{{ s }}", true}, {"true", "s", false}, {"true", "d", false}, {"true", "n", false},
	} {
		task := types.Task{Module: "assert", Args: map[string]any{"that": tc.that}, When: tc.when}
		err := e.executeTaskOnHost(t.Context(), &task, &h, v, &types.PlayResult{})
		require.Equal(t, tc.fail, err != nil, "%v %v %v", tc.that, tc.when, err)
	}
}

// A missing entry only matters if it precedes the first decisive result.
func TestErrorEntryOrder(t *testing.T) {
	e, _ := becomeExprEngine(t)
	r := rand.New(rand.NewPCG(13, 42))
	for range 100 {
		size := 2 + r.IntN(16)
		bad, match := r.IntN(size), r.IntN(size)
		list, other := make([]any, size), make([]any, size)
		for i := range list {
			list[i], other[i] = 0, 0
		}
		list[match] = 1
		list[bad] = "{{ missing_entry }}"
		v := map[string]any{"items": list, "other": other}
		ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
		for _, code := range []string{"1 in items", "items != other", "other != items"} {
			ok, err := e.conditionHolds(ctx, code, v)
			if bad <= match {
				require.ErrorContains(t, err, "missing_entry", code)
			} else {
				require.NoError(t, err, code)
				require.True(t, ok, code)
			}
		}
		got, err := e.renderEvaluationArgs(ctx, map[string]any{"v": "{{ items | map('default', 9) | list }}"}, v)
		require.NoError(t, err)
		list[bad] = 9
		require.Equal(t, list, got["v"])
		_, err = e.renderEvaluation(ctx, "{{ items | to_json }}", v)
		require.ErrorContains(t, err, "missing_entry")
	}
}

func TestMutualReferenceBound(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]any{
		"a": "{{ (b ~ '-' ~ (a ~ '-' ~ (b ~ '-' ~ c))) }}",
		"b": map[string]any{"root": "{{ a }}", "links": []any{"{{ c[1] and c[2] }}", "{{ a | length }}", "{{ c[1] }}"}},
		"c": []any{true, map[string]any{"root": "{{ a ~ '-' ~ a }}", "back": "{{ b }}"}, "{{ a }}"},
	}
	ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
	done := make(chan error, 1)
	go func() {
		_, err := e.renderEvaluation(ctx, "{{ c[1] == c[1] }}{{ b.links[2].back }}", v)
		done <- err
	}()
	select {
	case err := <-done:
		require.ErrorContains(t, err, "cyclic variable reference")
	case <-time.After(time.Second):
		t.Fatal("mutual references did not terminate within a second")
	}
}

func TestExpressionOperands(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com"}
	defs := map[string]any{
		"empty": "", "zero": "{{ 0 }}", "d": map[string]any{"x": "{{ false }}"},
		"bad": "{{ missing }}", "n": 5,
	}
	result := types.TaskResult{Output: map[string]any{"stdout": "", "text": "{{ 6 * 7 }}"}}
	ctx, v := e.resultScope(t.Context(), &h, &types.Task{Register: "r"}, defs, result)
	for code, want := range map[string]string{
		"'' | default('yes', true)":                         "yes",
		"empty | default('yes', true)":                      "yes",
		"zero | default('yes', true)":                       "yes",
		"d.x | default('yes', true)":                        "yes",
		"r.stdout | default('yes', true)":                   "yes",
		"zero | default('yes', false)":                      "0",
		"'no' | default('yes', true)":                       "no",
		"true | ternary(r.text, missing)":                   "{{ 6 * 7 }}",
		"none | ternary(bad, missing, 'other')":             "other",
		"[missing, [bad, n]] | last | last":                 "5",
		"(n, missing)[0]":                                   "5",
		"n in (n, bad)":                                     "True",
		"{'x': missing, 'y': n}.keys() | length":            "2",
		"[bad | upper] | map('default','md') | first":       "md",
		"[missing, n][:1] == {}":                            "False",
		"[{'x': bad}] | selectattr('x','defined') | length": "0",
		"5 | trim":                       "5",
		"n | upper":                      "5",
		"true | replace('T','t')":        "true",
		"false | int":                    "0",
		"bad | type_debug":               "UndefinedMarker",
		"(n | list) | type_debug":        "CapturedExceptionMarker",
		"[n | list, true] | last":        "True",
		"[bad] is iterable":              "True",
		"{'x': bad, 'y': n}.get('y', 0)": "5",
	} {
		t.Run(code, func(t *testing.T) {
			got, err := e.renderEvaluation(ctx, "{{ "+code+" }}", v)
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
	_, err := e.renderEvaluation(ctx, "{{ d.nokey }}", v)
	require.ErrorContains(t, err, `variable "d.nokey"`)
	_, err = e.renderEvaluation(ctx, "{{ d[r.text] }}", v)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "{{ 6 * 7 }}")
	_, err = e.conditionHolds(ctx, "[r.stdout_lines[1]]", v)
	require.Error(t, err)
	for _, code := range []string{"[bad] | first", "true | ternary(bad, n)", "['', d.x] | map(attribute='k1') | list", "d.get('x', missing)", "[missing] | join"} {
		_, err := e.renderEvaluation(ctx, "{{ "+code+" }}", v)
		require.Error(t, err, code)
	}
}

func TestFallbackReadOrder(t *testing.T) {
	e, _ := becomeExprEngine(t)
	for _, order := range []string{"012", "021", "102", "120", "201", "210"} {
		v := map[string]any{
			"name": "example.com", "banner": "{{ upper .name }}",
			"alias": "{{ banner }}", "other": "{{ alias }}",
			"nested": []any{map[string]any{"copy": "{{ other }}"}},
		}
		ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
		for _, i := range order + "3" {
			name := []string{"banner", "alias", "other", "nested[0].copy"}[i-'0']
			got, err := e.renderEvaluation(ctx, "{{ "+name+" }}", v)
			if err != nil || got != "EXAMPLE.COM" {
				t.Errorf("order %s reading %s: got %q, %v", order, name, got, err)
			}
		}
	}
}

func TestOperatorNameReferences(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]any{"contains": "example.com", "banner": "Contains: {{ contains }}", "matches": "{{ banner }}"}
	ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
	got, err := e.renderEvaluation(ctx, "{{ matches }}", v)
	require.NoError(t, err)
	require.Equal(t, "Contains: example.com", got)
}

func TestFallbackKeepsContainers(t *testing.T) {
	e, _ := becomeExprEngine(t)
	for _, read := range []string{"items[0]", "map.k[0]", "alias[0]", "items | first", "joined"} {
		v := map[string]any{
			"name": "example.com", "banner": "{{ upper .name }}",
			"items": "{{ [banner] }}", "map": "{{ {'k': [banner]} }}",
			"alias": "{{ items }}", "joined": "{{ [banner] | join('') }}",
		}
		ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
		got, err := e.renderEvaluation(ctx, "{{ banner }} {{ "+read+" }}", v)
		require.NoError(t, err, read)
		require.Equal(t, "EXAMPLE.COM EXAMPLE.COM", got, read)
	}
}

func TestNestedFallbackWorkIsBounded(t *testing.T) {
	e, _ := becomeExprEngine(t)
	file := filepath.Join(t.TempDir(), "value.j2")
	require.NoError(t, os.WriteFile(file, []byte("{{ .name }}"), 0o600))
	v := map[string]any{"name": "example.com", "banner": "{{ upper .name }}"}
	for i := range 22 {
		v[fmt.Sprintf("v%02d", i)] = fmt.Sprintf("{{ [banner, lookup('template', %q)] }}", file)
	}
	ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
	done := make(chan string, 1)
	go func() {
		got, err := e.renderEvaluation(ctx, "{{ banner }} {{ v03[0] }} {{ v21[1] }}", v)
		done <- fmt.Sprint(got, err)
	}()
	select {
	case got := <-done:
		require.Equal(t, "EXAMPLE.COM EXAMPLE.COM example.com<nil>", got)
	case <-time.After(5 * time.Second):
		t.Fatal("nested fallbacks repeat their work")
	}
}

func TestFallbackReadsEntrySpoiledByNestedFallback(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]any{"name": "example.com", "alias": "{{ banner }}", "banner": "{{ upper .name }}", "other": "{{ banner }}", "last": "{{ [other] }}"}
	ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
	got, err := e.renderEvaluation(ctx, "{{ lower .other }} {{ index .last 0 }}", v)
	require.NoError(t, err)
	require.Equal(t, "example.com EXAMPLE.COM", got)
}

func TestFallbackChains(t *testing.T) {
	e, _ := becomeExprEngine(t)
	vars := map[string]any{
		"base_name": "example.com", "a": "{{ upper .base_name }}",
		"b": "{{ lower .a }}", "c": "{{ upper .b }}",
	}
	render := func(order string) {
		v := maps.Clone(vars)
		ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
		for _, k := range order {
			got, err := e.renderEvaluation(ctx, fmt.Sprintf("{{ upper .%c }}", k), v)
			require.NoError(t, err, order)
			require.Equal(t, "EXAMPLE.COM", got, order)
		}
	}
	render("c")
	vars["d"], vars["e"] = "{{ lower .c }}", "{{ upper .d }}"
	var visit func(string, string)
	visit = func(prefix, rest string) {
		if rest == "" {
			render(prefix)
		}
		for i, k := range rest {
			visit(prefix+string(k), rest[:i]+rest[i+1:])
		}
	}
	visit("", "abcde")
}

func TestFallbackScopeSize(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]any{"count_format": "%d", "scope_size": "{{ printf .count_format (len .) }}"}
	ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
	got, err := e.renderEvaluation(ctx, "{{ .scope_size }}", v)
	require.NoError(t, err)
	require.Equal(t, "2", got)
}

func TestFallbackCycle(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]any{"a": "{{ upper .b }}", "b": "{{ lower .a }}"}
	ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
	_, err := e.renderEvaluation(ctx, "{{ .a }}", v)
	require.ErrorContains(t, err, "cyclic variable reference")
}

func TestFallbackScalarAndIndex(t *testing.T) {
	e, _ := becomeExprEngine(t)
	for _, idx := range []any{1, "{{ 1 }}"} {
		v := map[string]any{"port": "{{ 8080 }}", "n": 3, "services": []any{"a", "b"}, "idx": idx}
		ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
		got, err := e.renderEvaluation(ctx, "{{ upper .port }} {{ add .n 2 }} {{ index .services .idx }}", v)
		require.NoError(t, err)
		require.Equal(t, "8080 5 b", got)
	}
}

func TestFallbackRelatedScopeSize(t *testing.T) {
	e, _ := becomeExprEngine(t)
	v := map[string]any{"count_format": "%d", "scope_size": "{{ printf .count_format (len .) }}", "related": "{{ upper .scope_size }}"}
	ctx := e.lazyHostContext(t.Context(), &types.Host{}, v)
	got, err := e.renderEvaluation(ctx, "{{ .scope_size }} / {{ .related }}", v)
	require.NoError(t, err)
	require.Equal(t, "3 / 3", got)
}
