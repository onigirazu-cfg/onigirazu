package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestRenderOnceLocal(t *testing.T) {
	for i, data := range []string{"{{ 6 * 7 }}", "{% if true %}x{% endif %}", "{{ lookup('pipe', 'echo INJECTED') }}"} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			e, _ := becomeExprEngine(t)
			ctx := context.Background()
			host := types.Host{Name: "example.com", Address: "localhost", Vars: map[string]interface{}{"onigirazu_connection": "local", "inv_value": "{{ p1 }}"}}
			dir := t.TempDir()
			input := filepath.Join(dir, "input")
			require.NoError(t, os.WriteFile(input, []byte(data), 0600))
			run := func(t *testing.T, task types.Task, vars map[string]interface{}) types.TaskResult {
				t.Helper()
				result := &types.PlayResult{}
				require.NoError(t, e.executeTaskOnHost(ctx, &task, &host, vars, result))
				return result.Hosts[0].Tasks[0]
			}
			run(t, types.Task{Name: "read", Module: "command", Args: map[string]interface{}{"cmd": "cat " + input}, Register: "r"}, nil)
			e.setFacts(host.Name, map[string]interface{}{"ansible_sample": data})
			vars := e.mergeRoleVariables(&types.Role{Defaults: map[string]interface{}{"role_value": "{{ p1 }}"}}, map[string]interface{}{
				"p1": "{{ r.stdout }}", "alias": "{{ inv_value }}", "from_fact": "{{ ansible_sample }}",
				"from_file": "{{ lookup('file', '" + input + "') }}",
				"nested":    []interface{}{map[string]interface{}{"field": "{{ role_value }}"}},
				"peer":      "{{ hostvars['other'].value }}", "hostvars": map[string]interface{}{"other": map[string]interface{}{"value": data}},
			})
			for _, expr := range []string{"p1", "alias", "role_value", "inv_value", "from_fact", "ansible_sample", "from_file", "nested[0].field", "peer"} {
				t.Run(expr, func(t *testing.T) {
					got := run(t, types.Task{Name: "show", Module: "debug", Args: map[string]interface{}{"msg": "{{ " + expr + " }}"}}, vars)
					require.Equal(t, data, got.Output["msg"])
				})
			}
			t.Run("conditions", func(t *testing.T) {
				e.logger.(*MockLogger).On("Retry", "conditions", host.Name, 1, 2, time.Millisecond, mock.Anything).Once()
				got := run(t, types.Task{
					Name: "conditions", Module: "debug", Register: "attempt",
					When: "p1 == r.stdout", ChangedWhen: "alias == r.stdout",
					Until:   "attempt.attempts == 2 and attempt.msg == r.stdout and role_value == r.stdout",
					Retries: 1, RetryDelay: time.Millisecond,
					Args: map[string]interface{}{"msg": "{{ alias }}"},
				}, vars)
				require.Equal(t, 2, got.Output["attempts"])
				require.True(t, got.Changed)
				require.Equal(t, data, got.Output["msg"])
			})
			t.Run("environment", func(t *testing.T) {
				got := run(t, types.Task{Name: "env", Module: "command", DelegateTo: "{{ destination }}", Vars: map[string]interface{}{"destination": "localhost"}, Environment: map[string]interface{}{"SAMPLE": "{{ alias }}"}, Args: map[string]interface{}{"cmd": "printenv SAMPLE"}}, vars)
				require.Equal(t, data, got.Output["stdout"])
			})
			t.Run("loop", func(t *testing.T) {
				task := types.Task{Name: "loop", Module: "debug", Loop: &types.Loop{Expr: "nested"}, Args: map[string]interface{}{"msg": "{{ item.field }}"}}
				result := &types.PlayResult{}
				require.NoError(t, e.runLoopOnHost(ctx, &task, &host, vars, result))
				require.Equal(t, data, result.Hosts[0].Tasks[0].Output["msg"])
			})
			for _, kind := range []string{"copy", "template", "file"} {
				t.Run(kind, func(t *testing.T) {
					dest := filepath.Join(dir, kind)
					task := types.Task{Name: kind, Module: kind, Args: map[string]interface{}{"dest": dest, "content": "{{ r.stdout }}"}}
					if kind == "copy" {
						task.Args["content"] = "{{ alias }}"
					}
					if kind == "file" {
						src := filepath.Join(dir, "source.j2")
						require.NoError(t, os.WriteFile(src, []byte("{{ alias }}"), 0600))
						task.Module = "template"
						task.Args = map[string]interface{}{"src": src, "dest": dest}
					}
					run(t, task, vars)
					got, err := os.ReadFile(dest)
					require.NoError(t, err)
					require.Equal(t, data, string(got))
				})
			}
		})
	}
}

func TestRenderOnceContext(t *testing.T) {
	e, _ := becomeExprEngine(t)
	const data = "{{ 6 * 7 }}"
	e.setHostVar("example.com", "source", data)
	vars := map[string]interface{}{"login": "{{ source }}", "ansible_user": "{{ login }}"}
	host := types.Host{Name: "example.com"}
	got, err := e.resolveConnection(context.Background(), host, vars)
	require.NoError(t, err)
	require.Equal(t, data, got.User)
	vars = e.hostVariables(&host, vars)
	ctx := e.lazyEvaluationContext(context.Background(), host.Name, vars)
	vars = e.mergeVariables(vars, map[string]interface{}{"ansible_user": "{{ 2 + 3 }}"})
	e.lazyEvaluationContext(ctx, host.Name, vars)
	require.Equal(t, data, vars["login"])
	require.Equal(t, "5", vars["ansible_user"])
	e.setHostVar(host.Name, "source", "updated")
	fresh := e.hostVariables(&host, map[string]interface{}{"login": "{{ source }}"})
	e.lazyEvaluationContext(context.Background(), host.Name, fresh)
	require.Equal(t, "updated", fresh["login"])
}

func TestRenderOnceDependencies(t *testing.T) {
	e, _ := becomeExprEngine(t)
	vars := map[string]interface{}{
		"broken": "{{ missing_source }}", "dependent": "prefix {{ broken }}",
		"fallback": "{{ dependent | default('safe') }}", "probe": "{{ broken is defined }}",
		"a": "{{ b }}", "b": "{{ a }}", "self": "{{ self }}",
		"key": "v0", "dynamic": "{{ vars[key] }}", "quoted": "{{ lookup('vars', 'v0') }}",
		"v50":     "end",
		"queried": "{{ query('vars', key) }}", "short": "{{ q('vars', key) }}",
		"names":          "{{ query('varnames', '^v[0-9]+$') }}",
		"indirect_alias": "{{ dynamic }}",
	}
	for i := 0; i < 50; i++ {
		vars[fmt.Sprintf("v%d", i)] = fmt.Sprintf("{{ v%d }}!", i+1)
	}
	bad := e.renderLazyVars(context.Background(), "", vars)
	for _, name := range []string{"a", "b", "self", "broken", "dependent"} {
		require.Contains(t, bad, name)
	}
	require.ErrorContains(t, bad["dependent"].err, "missing_source")
	require.Equal(t, "prefix {{ broken }}", vars["dependent"])
	require.Equal(t, "safe", vars["fallback"])
	require.Equal(t, "False", vars["probe"])
	require.Len(t, vars["names"], 51)
	for _, key := range []string{"queried", "short"} {
		require.Equal(t, []interface{}{vars["v0"]}, vars[key])
	}
	for _, name := range []string{"v0", "dynamic", "quoted", "indirect_alias"} {
		require.Equal(t, "end"+strings.Repeat("!", 50), vars[name], name)
	}
}

func TestRenderOnceBreakWhen(t *testing.T) {
	e, _ := becomeExprEngine(t)
	host := types.Host{Name: "example.com", Address: "localhost"}
	e.setHostVar(host.Name, "sample", "{{ 6 * 7 }}")
	task := types.Task{Name: "stop", Module: "debug", Args: map[string]interface{}{"msg": "{{ sample }}"}, Loop: &types.Loop{Items: []interface{}{1, 2}}, BreakWhen: "_task.result.msg == sample"}
	result := &types.PlayResult{}
	require.NoError(t, e.runLoopOnHost(context.Background(), &task, &host, nil, result))
	require.Len(t, result.Hosts[0].Tasks, 1)
}

func TestRenderOnceAddHost(t *testing.T) {
	e, _ := becomeExprEngine(t)
	inv := inventory.NewManager(nil, e.logger, nil)
	e.inventoryMgr = inv
	const data = "{{ 6 * 7 }}"
	host := types.Host{Name: "example.com", Address: "localhost"}
	e.setHostVar(host.Name, "sample", data)
	task := types.Task{Name: "add", Module: "add_host", Args: map[string]interface{}{"name": "new.example.com", "ansible_user": "{{ sample }}", "custom": "{{ sample }}"}}
	ctx := context.Background()
	require.NoError(t, e.executeTaskOnHost(ctx, &task, &host, nil, &types.PlayResult{}))
	hosts, err := inv.GetHosts("new.example.com")
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	require.Equal(t, data, hosts[0].User)
	vars := e.hostVariables(&hosts[0], nil)
	e.lazyEvaluationContext(ctx, hosts[0].Name, vars)
	require.Equal(t, data, vars["custom"])
}

func TestRenderOnceLookupCount(t *testing.T) {
	e, _ := becomeExprEngine(t)
	calls := 0
	e.templateEngine.(*template.Engine).SetSecretLookup(func(string, string, string) (string, error) { calls++; return "{{ 6 * 7 }}", nil })
	vars := map[string]interface{}{"value": "{{ bitwarden('sample') }}"}
	require.Empty(t, e.renderLazyVars(context.Background(), "", vars))
	require.Equal(t, 1, calls)
	require.Equal(t, "{{ 6 * 7 }}", vars["value"])
}

func TestRenderOnceFailedInventoryInFile(t *testing.T) {
	e, _ := becomeExprEngine(t)
	host := types.Host{Name: "example.com", Address: "localhost", Vars: map[string]interface{}{"broken": "{{ missing_source }}"}}
	dir := t.TempDir()
	src, dest := filepath.Join(dir, "src"), filepath.Join(dir, "dest")
	require.NoError(t, os.WriteFile(src, []byte("{{ broken | default('safe') }}"), 0600))
	task := types.Task{Name: "file", Module: "template", Args: map[string]interface{}{"src": src, "dest": dest}}
	require.NoError(t, e.executeTaskOnHost(context.Background(), &task, &host, nil, &types.PlayResult{}))
	got, err := os.ReadFile(dest)
	require.NoError(t, err)
	require.Equal(t, "safe", string(got))
}

func TestRenderOnceLimit(t *testing.T) {
	e, _ := becomeExprEngine(t)
	const data = "{{ 6 * 7 }}"
	e.SetLimit(data)
	host := types.Host{Name: "example.com", Address: "localhost"}
	vars := e.hostVariables(&host, nil)
	e.lazyEvaluationContext(context.Background(), host.Name, vars)
	require.Equal(t, data, vars["ansible_limit"])
}

func TestRenderOnceLookupFailure(t *testing.T) {
	for _, source := range []string{"{{ lookup('vars', 'broken') }}", "{{ vars['broken'] }}", "{{ query('vars', key) }}"} {
		t.Run(source, func(t *testing.T) {
			e, _ := becomeExprEngine(t)
			vars := map[string]interface{}{"broken": "{{ missing_source }}", "key": "broken", "alias": source}
			bad := e.renderLazyVars(context.Background(), "", vars)
			require.ErrorContains(t, bad["alias"].err, "missing_source")
			require.Equal(t, source, vars["alias"])
		})
	}
}

func TestRenderOnceUnrelatedFailure(t *testing.T) {
	e, _ := becomeExprEngine(t)
	host := types.Host{Name: "example.com", Address: "localhost"}
	const data = "{{ missing_source }}"
	e.setHostVar(host.Name, "sample", data)
	vars := map[string]interface{}{"broken": data, "alias": "{{ sample }}"}
	result := &types.PlayResult{}
	task := types.Task{Name: "unrelated", Module: "debug", Args: map[string]interface{}{"msg": "{{ alias }}"}}
	require.NoError(t, e.executeTaskOnHost(context.Background(), &task, &host, vars, result))
	require.Equal(t, data, result.Hosts[0].Tasks[0].Output["msg"])
}
