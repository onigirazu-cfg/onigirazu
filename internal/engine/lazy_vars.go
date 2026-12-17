package engine

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/interfaces"
	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

type renderedKey string
type inventoryKey struct{}

// AdhocVariables resolves inventory definitions with the same rules as a play.
func AdhocVariables(ctx context.Context, templates interfaces.TemplateEngine, inv *inventory.Manager, host types.Host, vars, extra map[string]interface{}) context.Context {
	e := ExecutionEngine{templateEngine: templates, extraVars: extra}
	if inv != nil {
		e.inventoryMgr = inv
	}
	return e.lazyHostContext(ctx, &host, vars)
}

// Keep original definitions separate from data. A task may override
// inventory, including a value supplied by add_host.
func (e *ExecutionEngine) lazyHostContext(ctx context.Context, h *types.Host, vars map[string]any, definitions ...map[string]any) context.Context {
	host := h.Name
	var play, task map[string]any
	if len(definitions) > 0 {
		play = definitions[0]
	}
	if len(definitions) > 1 {
		task = definitions[1]
	}
	previous, _ := ctx.Value(renderedKey(host)).(map[string]any)
	loopData, _ := ctx.Value(loopDataKey{}).(map[string]bool)
	facts, _ := e.hostFactsOf(host)
	var added inventory.RuntimeValues
	if inv, ok := e.inventoryMgr.(interface {
		RuntimeVars(string) inventory.RuntimeValues
	}); ok {
		added = inv.RuntimeVars(host)
	}
	scope, _ := vars[roleScopeKey].(roleVariableScope)
	pending := map[string]interface{}{}
	sources := map[string]interface{}{}
	// Refresh only the inventory layer. Historical values identify data
	// in flattened snapshots and are never assigned to a variable.
	e.mutex.RLock()
	for name, latest := range added.Latest {
		if _, present := vars[name]; !present {
			vars[name] = latest
		}
	}
	for name, value := range vars {
		_, extra := e.extraVars[name]
		if extra || notLazy[name] || loopData[name] {
			continue
		}
		stored, runtime := e.hostVars[host][name]
		_, included := stored.(includedDefinition)
		if _, local := task[name]; !local && !included {
			if runtime || reflect.DeepEqual(previous[name], value) || reflect.DeepEqual(facts[name], value) {
				continue
			}
			if (name == "onigirazu_host" && value == h.Address) || (name == "onigirazu_hostname" && value == host) {
				continue
			}
			if latest, ok := added.Latest[name]; ok {
				_, param := scope.params[name]
				_, role := scope.vars[name]
				_, defined := play[name]
				_, fromHost := h.Vars[name]
				if !param && !role && (fromHost || !defined) {
					if fromHost && (h.InventorySnapshot || ctx.Value(inventoryKey{}) != nil || !added.Contains(name, value)) {
						vars[name] = latest
						continue
					}
					if added.Contains(name, value) {
						continue
					}
				}
			}
		}
		sources[name] = value
		if hasTemplate(value) {
			pending[name] = value
			delete(vars, name)
		}
	}
	e.mutex.RUnlock()
	ctx = expression.WithDefinitions(expression.WithScope(ctx, pending), sources)
	// Inventory is shared by the task. Overlay this host only on demand.
	view, _ := ctx.Value(inventoryKey{}).(*taskInventory)
	var magic func() map[string]any
	if view != nil {
		magic = view.read
		if names, ok := vars["group_names"]; ok || host != "" {
			delete(vars, "group_names")
			pending["group_names"] = expression.Deferred("group_names", func() (any, error) {
				hosts, _ := magic()["hostvars"].(map[string]any)
				current, _ := hosts[host].(map[string]any)
				if fresh, ok := current["group_names"]; ok {
					return fresh, nil
				}
				return names, nil
			})
		}
	}
	hosts, _ := vars["hostvars"].(map[string]any)
	if hosts != nil || magic != nil {
		delete(vars, "hostvars")
		pending["hostvars"] = expression.Deferred("hostvars", func() (any, error) {
			if hosts == nil {
				hosts, _ = magic()["hostvars"].(map[string]any)
			}
			current, _ := hosts[host].(map[string]any)
			if current == nil {
				return hosts, nil
			}
			all := maps.Clone(hosts)
			local := maps.Clone(current)
			for k := range local {
				if x, ok := pending[k]; ok {
					local[k] = x
				} else if x, ok := vars[k]; ok {
					local[k] = x
				}
			}
			all[host] = local
			return all, nil
		})
	}
	if _, ok := vars["groups"]; !ok && magic != nil {
		pending["groups"] = expression.Deferred("groups", func() (any, error) { return magic()["groups"], nil })
	}
	e.bindDefinitions(ctx, expression.EvaluationVars(ctx, e.expressionVariables(vars)), pending)
	return ctx
}

// Each attempt has a new result. Bind aliases against that result before
// reading them, keeping the register, _task and loop items literal.
func (e *ExecutionEngine) resultScope(ctx context.Context, h *types.Host, task *types.Task, variables map[string]any, result types.TaskResult) (context.Context, map[string]any) {
	vars := e.mergeVariables(e.hostVariables(h, variables), task.Vars, e.extraVars)
	loop, _ := ctx.Value(loopDataKey{}).(map[string]bool)
	data := map[string]bool{"_task": true}
	maps.Copy(data, loop)
	value := registeredValue(result)
	vars["_task"] = map[string]any{"result": value}
	if task.Register != "" {
		data[task.Register] = true
		vars[task.Register] = value
	}
	ctx = context.WithValue(ctx, loopDataKey{}, data)
	return e.lazyHostContext(ctx, h, vars, variables, task.Vars), vars
}

// Bind all names before reading any entry, including in an included file.
func (e *ExecutionEngine) bindDefinitions(ctx context.Context, env, pending map[string]any) {
	var bind func(string, any) any
	bind = func(path string, value any) any {
		switch v := value.(type) {
		case map[string]any:
			out := make(map[string]any, len(v))
			for k, x := range v {
				out[k] = bind(fieldPath(path, k), x)
			}
			return out
		case []any:
			out := make([]any, len(v))
			for i, x := range v {
				out[i] = bind(fmt.Sprintf("%s[%d]", path, i), x)
			}
			return out
		case string:
			if hasTemplate(v) {
				return expression.Deferred(path, func() (any, error) {
					if !inventory.IsConnectionVar(path) {
						if x, err := expression.DefinitionValue(v, env); x != nil || err != nil {
							return x, err
						}
					}
					return e.templateEngine.Render(ctx, v, env)
				})
			}
		}
		return value
	}
	for name, v := range pending {
		pending[name] = bind(name, v)
	}
}

// Quote keys that would otherwise collide with a nested path.
func fieldPath(parent, key string) string {
	if strings.ContainsAny(key, ".[]") {
		return fmt.Sprintf("%s[%q]", parent, key)
	}
	return parent + "." + key
}

// Snapshot callers need a plain map, while tasks retain the lazy scope.
func (e *ExecutionEngine) lazyEvaluationContext(ctx context.Context, host string, vars map[string]any) context.Context {
	ctx = e.lazyHostContext(ctx, &types.Host{Name: host}, vars)
	bad := map[string]unrenderedVar{}
	previous, _ := ctx.Value(renderedKey(host)).(map[string]any)
	rendered := e.mergeVariables(previous)
	pending := expression.Scope(ctx)
	for _, name := range slices.Sorted(maps.Keys(pending)) {
		v, err := expression.Finalize(pending[name])
		if err != nil {
			bad[name] = unrenderedVar{err: err}
			continue
		}
		vars[name], rendered[name] = v, v
	}
	ctx = context.WithValue(ctx, renderedKey(host), rendered)
	return context.WithValue(ctx, unrenderedKey{}, bad)
}

func (e *ExecutionEngine) renderLazyVars(ctx context.Context, host string, vars map[string]any) map[string]unrenderedVar {
	original := maps.Clone(vars)
	ctx = e.lazyEvaluationContext(ctx, host, vars)
	bad, _ := ctx.Value(unrenderedKey{}).(map[string]unrenderedVar)
	for name := range bad {
		vars[name] = original[name]
	}
	return bad
}
