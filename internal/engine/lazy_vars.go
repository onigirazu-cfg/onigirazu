package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"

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
	var added inventory.RuntimeValues
	if inv, ok := e.inventoryMgr.(interface {
		RuntimeVars(string) inventory.RuntimeValues
	}); ok {
		added = inv.RuntimeVars(host)
	}
	layers, layered := ctx.Value(definitionLayersKey{}).(definitionLayers)
	scope, _ := vars[roleScopeKey].(roleVariableScope)
	pending := map[string]interface{}{}
	sources := map[string]interface{}{}
	// A running play retains its original inventory snapshot. Refresh
	// definitions from add_host without reinterpreting older runtime data.
	e.mutex.RLock()
	if layered {
		for name, v := range added.Latest {
			if _, present := vars[name]; !present && !layers.overrides(name, scope) {
				vars[name] = v
			}
		}
	}
	for name, value := range vars {
		if notLazy[name] || loopData[name] {
			continue
		}
		if _, ok := e.extraVars[name]; ok {
			continue
		}
		_, task := layers.task[name]
		if _, ok := e.hostVars[host][name]; ok && !task {
			continue
		}
		if !task && (reflect.DeepEqual(previous[name], value) || reflect.DeepEqual(facts[name], value)) {
			continue
		}
		if latest, ok := added.Latest[name]; ok && !layers.overrides(name, scope) {
			if added.Contains(name, value) {
				continue
			}
			if old, ok := layers.inventory[name]; ok && reflect.DeepEqual(old, value) {
				vars[name] = latest
				continue
			}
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
	// Only scalar leaves are active or cached. A path can descend into
	// a container without forcing any of its siblings.
	active := map[string]bool{}
	cache := map[string]interface{}{}
	failedLeaf := func(path string) (interface{}, bool) {
		if cause, ok := errors.AsType[*expression.EntryError](bad[path].err); ok {
			return cause, true
		}
		if strings.ContainsAny(path, ".[") {
			return &expression.EntryError{Path: path, Cause: bad[path].err}, true
		}
		return nil, false
	}
	leaf := func(path string, value interface{}, keys []interface{}) (interface{}, bool) {
		if !hasTemplate(value) {
			return expression.IndexPath(value, keys, true)
		}
		if result, ok := cache[path]; ok {
			return expression.IndexPath(result, keys, true)
		}
		if active[path] {
			bad[path] = unrenderedVar{text: fmt.Sprint(value), err: fmt.Errorf("cyclic variable reference to %q", path)}
		}
		if _, failed := bad[path]; failed {
			return failedLeaf(path)
		}
		active[path] = true
		var result interface{}
		var err error
		if inventory.IsConnectionVar(path) {
			result, err = e.renderEvaluation(ctx, fmt.Sprint(value), env)
		} else if alias, ok := containerAlias(value, env); ok {
			result = alias
		} else {
			var args map[string]interface{}
			args, err = e.renderEvaluationArgs(ctx, map[string]interface{}{"v": value}, env)
			var ok bool
			if result, ok = args["v"]; !ok {
				result = expression.Omit
			}
		}
		delete(active, path)
		if _, cycle := bad[path]; cycle {
			return failedLeaf(path)
		}
		if err != nil {
			bad[path] = unrenderedVar{text: fmt.Sprint(value), err: err}
			return failedLeaf(path)
		}
		cache[path] = result
		return expression.IndexPath(result, keys, true)
	}
	resolve := func(name string, keys []interface{}) (interface{}, bool) {
		if value, ok := pending[name]; ok {
			return walkDefinition(name, value, keys, leaf)
		}
		v, ok := vars[name]
		return expression.IndexPath(v, keys, ok)
	}
	hosts, _ := vars["hostvars"].(map[string]interface{})
	current, _ := hosts[host].(map[string]interface{})
	if current != nil {
		delete(env, "hostvars")
		hosts = maps.Clone(hosts)
	}
	hostSnapshot := func() map[string]interface{} {
		snapshot := make(map[string]interface{}, len(current))
		for k := range current {
			if v, ok := resolve(k, nil); ok {
				snapshot[k] = v
			}
		}
		return snapshot
	}
	// Include every name removed from the evaluation map in varnames.
	names := func(yield func(string) bool) {
		if current != nil && !yield("hostvars") {
			return
		}
		maps.Keys(pending)(yield)
	}
	expression.SetResolver(env, names, func(name string, keys []interface{}) (interface{}, bool) {
		if name == "hostvars" && current != nil {
			if len(keys) > 0 && keys[0] == host {
				if len(keys) > 1 {
					return resolve(fmt.Sprint(keys[1]), keys[2:])
				}
				return hostSnapshot(), true
			}
			if len(keys) == 0 {
				all := maps.Clone(hosts)
				all[host] = hostSnapshot()
				return all, true
			}
		}
		return resolve(name, keys)
	})
	for name := range pending {
		if result, ok := resolve(name, nil); ok {
			vars[name], rendered[name] = result, result
		} else if _, failed := bad[name]; failed {
			vars[name] = sources[name]
		}
	}
	if current != nil {
		hosts[host] = hostSnapshot()
		vars["hostvars"] = hosts
	}
	return bad, rendered, sources
}

// A plain alias preserves the container for later reads of individual entries.
func containerAlias(value interface{}, env map[string]interface{}) (interface{}, bool) {
	text, _ := value.(string)
	code, whole := expression.Unwrap(text)
	if !whole {
		return nil, false
	}
	v, _, _ := expression.LookupPath(code, env)
	switch v.(type) {
	case []interface{}, map[string]interface{}:
		return v, true
	}
	return nil, false
}

// Quote keys that would otherwise collide with a nested path.
func fieldPath(parent, key string) string {
	if strings.ContainsAny(key, ".[]") {
		return fmt.Sprintf("%s[%q]", parent, key)
	}
	return parent + "." + key
}

// walkDefinition follows requested keys first. Keep failures at their original
// positions so siblings and shape queries remain available.
func walkDefinition(path string, value interface{}, keys []interface{}, leaf func(string, interface{}, []interface{}) (interface{}, bool)) (interface{}, bool) {
	switch v := value.(type) {
	case map[string]interface{}:
		if len(keys) > 0 {
			k := fmt.Sprint(keys[0])
			child, ok := v[k]
			if !ok {
				return nil, false
			}
			return walkDefinition(fieldPath(path, k), child, keys[1:], leaf)
		}
		out := make(map[string]interface{}, len(v))
		for k, child := range v {
			x, _ := walkDefinition(fieldPath(path, k), child, nil, leaf)
			if x != expression.Omit {
				out[k] = x
			}
		}
		return out, true
	case []interface{}:
		if len(keys) > 0 {
			i, ok := keys[0].(int)
			if i < 0 {
				i += len(v)
			}
			if !ok || i < 0 || i >= len(v) {
				return nil, false
			}
			return walkDefinition(fmt.Sprintf("%s[%d]", path, i), v[i], keys[1:], leaf)
		}
		out := make([]interface{}, 0, len(v))
		for i, child := range v {
			x, _ := walkDefinition(fmt.Sprintf("%s[%d]", path, i), child, nil, leaf)
			if x != expression.Omit {
				out = append(out, x)
			}
		}
		return out, true
	}
	return leaf(path, value, keys)
}
