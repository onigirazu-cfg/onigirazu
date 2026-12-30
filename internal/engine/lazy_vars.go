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
	return NewAdhocEngine(templates, inv, extra).lazyHostContext(ctx, &host, vars)
}

// AdhocConnection resolves the connection settings of a host as a play does.
func AdhocConnection(ctx context.Context, templates interfaces.TemplateEngine, inv *inventory.Manager, host types.Host, extra map[string]interface{}) (types.Host, error) {
	return NewAdhocEngine(templates, inv, extra).resolveConnection(ctx, host, extra)
}

// NewAdhocEngine resolves variables and connections outside a play.
func NewAdhocEngine(templates interfaces.TemplateEngine, inv *inventory.Manager, extra map[string]interface{}) *ExecutionEngine {
	e := &ExecutionEngine{templateEngine: templates, extraVars: extra}
	if inv != nil {
		e.inventoryMgr = inv
	}
	return e
}

// Keep original definitions separate from data. A task may override
// inventory, including a value supplied by add_host.
func (e *ExecutionEngine) lazyHostContext(ctx context.Context, h *types.Host, vars map[string]any, definitions ...map[string]any) context.Context {
	return e.lazyVariables(ctx, h, vars, false, false, definitions...)
}

func (e *ExecutionEngine) lazyVariables(ctx context.Context, h *types.Host, vars map[string]any, connection, fixedType bool, definitions ...map[string]any) context.Context {
	host := h.Name
	var play, task, params map[string]any
	if len(definitions) > 0 {
		play = definitions[0]
	}
	if len(definitions) > 1 {
		task = definitions[1]
	}
	if len(definitions) > 2 {
		params = definitions[2]
	}
	previous, _ := ctx.Value(renderedKey(host)).(map[string]any)
	loopData, _ := ctx.Value(loopDataKey{}).(map[string]any)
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
	// Run metadata wins over task definitions. inventory_hostname and
	// group_names belong to the inventory layer and can be overridden.
	if len(task) > 0 {
		e.addMagicVars(vars)
	}
	for name, latest := range added.Latest {
		if _, present := vars[name]; !present {
			vars[name] = latest
		}
	}
	for name, value := range vars {
		// Undo keeps the target's literal type in other connection templates.
		if fixedType && (name == "onigirazu_connection" || name == "ansible_connection") {
			if raw, ok := h.Vars[name]; ok {
				vars[name] = raw
			} else {
				delete(vars, name)
			}
			continue
		}
		_, extra := e.extraVars[name]
		_, local := task[name]
		if extra {
			// Only connection resolution treats controller overrides as definitions.
			if connection && !e.jobData[name] && connectionTemplate(name, value) {
				pending[name] = value
				delete(vars, name)
			}
			continue
		}
		if data, ok := loopData[name]; ok {
			if !connection && len(definitions) > 1 {
				vars[name] = data
			}
			continue
		}
		if notLazy[name] && !(local && name == "inventory_hostname") {
			continue
		}
		stored, runtime := e.hostVars[host][name]
		// Include and role arguments outrank set_fact, which in turn
		// outranks task and block vars. Only the arguments are source.
		if param, ok := params[name]; ok {
			value, vars[name], local = param, param, true
		} else if param, ok := scope.params[name]; ok && !connection {
			value, vars[name], local = param, param, true
		} else if _, fact := e.setFactKeys[host][name]; local && fact {
			vars[name] = stored
			continue
		}
		_, included := stored.(includedDefinition)
		if !local && !included {
			if runtime || reflect.DeepEqual(previous[name], value) || reflect.DeepEqual(facts[name], value) {
				continue
			}
			// the default of tasks, a connection has none
			if (!connection && name == "onigirazu_host" && value == h.Address) || (name == "onigirazu_hostname" && value == host) {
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
		if hasTemplate(value) && (!connection || connectionTemplate(name, value)) {
			pending[name] = value
			delete(vars, name)
		}
	}
	e.mutex.RUnlock()
	needsBinding := len(pending) > 0
	ctx = expression.WithDefinitions(expression.WithScope(ctx, pending), sources)
	if view, ok := ctx.Value(inventoryKey{}).(*taskInventory); ok {
		if _, extra := e.extraVars["hostvars"]; !extra {
			delete(vars, "hostvars")
			pending["hostvars"] = e.hostMap(ctx, view)
		}
		if _, extra := e.extraVars["groups"]; !extra {
			delete(vars, "groups")
			pending["groups"] = expression.Deferred("groups", func() (any, error) { view.capture(); return view.groups, nil })
		}
		_, extra := e.extraVars["group_names"]
		if _, local := task["group_names"]; !local && !extra {
			names := vars["group_names"]
			delete(vars, "group_names")
			pending["group_names"] = expression.Deferred("group_names", func() (any, error) {
				view.capture()
				if h := view.hosts[host]; h != nil {
					return h.Vars["group_names"], nil
				}
				return names, nil
			})
		}
	}
	if needsBinding {
		e.bindDefinitions(ctx, expression.EvaluationVars(ctx, e.expressionVariables(vars)), pending)
	}
	return ctx
}

// Each attempt has a new result. Bind aliases against that result before
// reading them, keeping the register, _task and loop items literal.
func (e *ExecutionEngine) resultScope(ctx context.Context, h *types.Host, task *types.Task, variables map[string]any, result types.TaskResult) (context.Context, map[string]any) {
	vars := e.mergeVariables(e.hostVariables(h, variables), task.Vars, e.extraVars)
	loop, _ := ctx.Value(loopDataKey{}).(map[string]any)
	data := map[string]any{}
	maps.Copy(data, loop)
	value := registeredValue(result)
	vars["_task"] = map[string]any{"result": value}
	data["_task"] = vars["_task"]
	if task.Register != "" {
		data[task.Register] = value
		vars[task.Register] = value
	}
	ctx = context.WithValue(ctx, loopDataKey{}, data)
	return e.lazyHostContext(ctx, h, vars, variables, task.Vars, task.IncludeParams), vars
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
	// Plain snapshots can already contain the current inventory entry.
	// Give its definitions their own scope before evaluating the outer map.
	if hosts, ok := vars["hostvars"].(map[string]any); ok {
		if current, ok := hosts[host].(map[string]any); ok {
			local := maps.Clone(current)
			local["inventory_hostname"] = host
			all := maps.Clone(hosts)
			all[host] = local
			local["hostvars"] = all
			inner := e.lazyHostContext(ctx, &types.Host{Name: host}, local)
			maps.Copy(local, expression.Scope(inner))
			delete(local, "hostvars")
			vars["hostvars"] = all
		}
	}
	ctx = e.lazyHostContext(ctx, &types.Host{Name: host}, vars)
	if hosts, ok := vars["hostvars"].(map[string]any); ok {
		delete(vars, "hostvars")
		expression.Scope(ctx)["hostvars"] = hosts
	}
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
