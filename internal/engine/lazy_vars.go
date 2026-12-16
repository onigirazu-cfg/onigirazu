package engine

import (
	"context"
	"fmt"
	"maps"
	"reflect"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/interfaces"
	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

type renderedKey struct{}
type hostRender struct {
	host   string
	values map[string]interface{}
}

func previousRender(ctx context.Context, host string) map[string]interface{} {
	record, _ := ctx.Value(renderedKey{}).(hostRender)
	if record.host == host {
		return record.values
	}
	return nil
}

// AdhocVariables resolves inventory definitions with the same rules as a play.
func AdhocVariables(ctx context.Context, templates interfaces.TemplateEngine, inv *inventory.Manager, host types.Host, vars, extra map[string]interface{}) context.Context {
	e := ExecutionEngine{templateEngine: templates, extraVars: extra}
	if inv != nil {
		e.inventoryMgr = inv
	}
	return e.lazyHostContext(ctx, &host, vars)
}

// Keep the inventory layer separate from definitions merged above it.
// Callers with just a flattened snapshot cannot rule out old add_host data.
type definitionLayersKey struct{}
type definitionLayers struct {
	inventory, play, task map[string]interface{}
}

func (l definitionLayers) overrides(name string, scope roleVariableScope) bool {
	_, task := l.task[name]
	_, param := scope.params[name]
	_, role := scope.vars[name]
	_, play := l.play[name]
	_, host := l.inventory[name]
	return task || param || role || (play && !host)
}

// Host defaults may come from an already resolved connection or add_host.
func (e *ExecutionEngine) lazyHostContext(ctx context.Context, host *types.Host, vars map[string]interface{}, definitions ...map[string]interface{}) context.Context {
	layers := definitionLayers{inventory: host.Vars}
	if len(definitions) > 0 {
		layers.play = definitions[0]
	}
	if len(definitions) > 1 {
		layers.task = definitions[1]
	}
	ctx = context.WithValue(ctx, definitionLayersKey{}, layers)
	if host.Address != "" || host.Name != "" {
		previous := previousRender(ctx, host.Name)
		data := map[string]interface{}{"onigirazu_host": host.Address, "onigirazu_hostname": host.Name}
		maps.Copy(data, previous)
		ctx = context.WithValue(ctx, renderedKey{}, hostRender{host.Name, data})
	}
	return e.lazyEvaluationContext(ctx, host.Name, vars)
}

// Failures retain their raw text for callers that inspect the original value.
func (e *ExecutionEngine) renderLazyVars(ctx context.Context, host string, vars map[string]interface{}) map[string]unrenderedVar {
	bad, _, _ := e.resolveLazyVars(ctx, host, vars)
	return bad
}

func (e *ExecutionEngine) resolveLazyVars(ctx context.Context, host string, vars map[string]interface{}) (map[string]unrenderedVar, map[string]interface{}, map[string]interface{}) {
	previous := previousRender(ctx, host)
	loopData, _ := ctx.Value(loopDataKey{}).(map[string]bool)
	facts, _ := e.hostFactsOf(host)
	var added map[string]interface{}
	if inv, ok := e.inventoryMgr.(interface {
		RuntimeVars(string) map[string]interface{}
	}); ok {
		added = inv.RuntimeVars(host)
	}
	layers, _ := ctx.Value(definitionLayersKey{}).(definitionLayers)
	scope, _ := vars[roleScopeKey].(roleVariableScope)
	pending := map[string]interface{}{}
	sources := map[string]interface{}{}
	e.mutex.RLock()
	for name, value := range vars {
		if notLazy[name] || loopData[name] {
			continue
		}
		if _, ok := e.extraVars[name]; ok {
			continue
		}
		if _, ok := e.hostVars[host][name]; ok {
			continue
		}
		// A running play can still hold an older snapshot after add_host
		// changes or clears this key.
		_, runtimeKey := added[name]
		if (runtimeKey && !layers.overrides(name, scope)) || reflect.DeepEqual(previous[name], value) || reflect.DeepEqual(facts[name], value) {
			continue
		}
		sources[name] = value
		if !hasTemplate(value) {
			continue
		}
		pending[name] = value
		// Neither a failed dependency nor an indirect lookup can see source text.
		delete(vars, name)
	}
	e.mutex.RUnlock()
	if len(pending) == 0 {
		return nil, previous, sources
	}

	bad := map[string]unrenderedVar{}
	rendered := maps.Clone(previous)
	if rendered == nil {
		rendered = map[string]interface{}{}
	}
	ctx = context.WithValue(ctx, unrenderedKey{}, bad)
	env := e.expressionVariables(vars)
	// Only a read of an active value closes a cycle.
	active := map[string]bool{}
	resolve := func(name string) (interface{}, bool) {
		value, ok := pending[name]
		if !ok {
			v, found := vars[name]
			return v, found
		}
		if active[name] {
			bad[name] = unrenderedVar{text: fmt.Sprint(value), err: fmt.Errorf("cyclic variable reference to %q", name)}
			return nil, false
		}
		active[name] = true
		var result interface{}
		var err error
		if text, ok := value.(string); ok && inventory.IsConnectionVar(name) {
			result, err = e.renderEvaluation(ctx, text, env)
		} else {
			var args map[string]interface{}
			args, err = e.renderEvaluationArgs(ctx, map[string]interface{}{"v": value}, env)
			result = args["v"]
		}
		delete(active, name)
		delete(pending, name)
		if _, cycle := bad[name]; cycle {
			return nil, false
		}
		if err != nil {
			bad[name] = unrenderedVar{text: fmt.Sprint(value), err: err}
			return nil, false
		}
		vars[name], env[name], rendered[name] = result, result, result
		return result, true
	}
	// varnames sees the same set of names regardless of evaluation order.
	expression.SetResolver(env, maps.Keys(sources), resolve)
	for name := range pending {
		resolve(name)
	}
	for name := range bad {
		vars[name] = sources[name]
	}
	return bad, rendered, sources
}
