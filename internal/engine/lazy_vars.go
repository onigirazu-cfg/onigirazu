package engine

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"regexp"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

type renderedKey struct{}

// Host defaults may come from an already resolved connection or add_host.
func (e *ExecutionEngine) lazyHostContext(ctx context.Context, host *types.Host, vars map[string]interface{}) context.Context {
	if hasTemplate(host.Address) || hasTemplate(host.Name) {
		previous, _ := ctx.Value(renderedKey{}).(map[string]interface{})
		data := map[string]interface{}{"onigirazu_host": host.Address, "onigirazu_hostname": host.Name}
		maps.Copy(data, previous)
		ctx = context.WithValue(ctx, renderedKey{}, data)
	}
	return e.lazyEvaluationContext(ctx, host.Name, vars)
}

var lazyIdentifier = regexp.MustCompile(`[a-zA-Z_][a-zA-Z_0-9]*`)
var dynamicReference = regexp.MustCompile(`\b(?:vars\s*\[|(?:lookup|query|q)\s*\(\s*['"](?:ansible\.(?:builtin|legacy)\.)?(?:vars|varnames)['"])`)

// Scan the source only. Quoted identifiers can name variables too.
func lazyReferences(value interface{}, visit func(string)) bool {
	dynamic := false
	switch v := value.(type) {
	case string:
		for _, name := range lazyIdentifier.FindAllString(v, -1) {
			visit(name)
		}
		return dynamicReference.MatchString(v)
	case []interface{}:
		for _, x := range v {
			dynamic = lazyReferences(x, visit) || dynamic
		}
	case map[string]interface{}:
		for _, x := range v {
			dynamic = lazyReferences(x, visit) || dynamic
		}
	}
	return dynamic
}

// Failures retain their raw text for callers that inspect the original value.
func (e *ExecutionEngine) renderLazyVars(ctx context.Context, host string, vars map[string]interface{}) map[string]unrenderedVar {
	bad, _ := e.resolveLazyVars(ctx, host, vars)
	return bad
}

func (e *ExecutionEngine) resolveLazyVars(ctx context.Context, host string, vars map[string]interface{}) (map[string]unrenderedVar, map[string]interface{}) {
	previous, _ := ctx.Value(renderedKey{}).(map[string]interface{})
	loopData, _ := ctx.Value(loopDataKey{}).(map[string]bool)
	facts, _ := e.hostFactsOf(host)
	var added map[string]interface{}
	if inv, ok := e.inventoryMgr.(interface {
		RuntimeVars(string) map[string]interface{}
	}); ok {
		added = inv.RuntimeVars(host)
	}
	pending := map[string]interface{}{}
	e.mutex.RLock()
	for name, value := range vars {
		if notLazy[name] || loopData[name] {
			continue
		}
		if _, ok := e.extraVars[name]; ok {
			continue
		}
		if _, ok := e.hostVars[host][name]; ok || !hasTemplate(value) {
			continue
		}
		if reflect.DeepEqual(previous[name], value) || reflect.DeepEqual(facts[name], value) || reflect.DeepEqual(added[name], value) {
			continue
		}
		pending[name] = value
		// Neither a failed dependency nor an indirect lookup can see source text.
		delete(vars, name)
	}
	e.mutex.RUnlock()
	if len(pending) == 0 {
		return nil, nil
	}

	bad := map[string]unrenderedVar{}
	visiting := map[string]int{}
	var stack, early, late []string
	dynamic := map[string]bool{}
	var visit func(string)
	visit = func(name string) {
		value, ok := pending[name]
		if !ok {
			return
		}
		if start, active := visiting[name]; active {
			for _, key := range stack[start:] {
				bad[key] = unrenderedVar{text: fmt.Sprint(pending[key]), err: fmt.Errorf("cyclic variable reference to %q", name)}
			}
			return
		}
		if _, done := dynamic[name]; done {
			return
		}
		visiting[name] = len(stack)
		stack = append(stack, name)
		deferRender := false
		indirect := lazyReferences(value, func(dep string) {
			visit(dep)
			deferRender = deferRender || dynamic[dep]
		})
		stack = stack[:len(stack)-1]
		delete(visiting, name)
		// An alias of an indirect lookup also belongs in the second group.
		dynamic[name] = indirect || deferRender
		if dynamic[name] {
			late = append(late, name)
		} else {
			early = append(early, name)
		}
	}
	for name := range pending {
		visit(name)
	}

	rendered := maps.Clone(previous)
	if rendered == nil {
		rendered = map[string]interface{}{}
	}
	ctx = context.WithValue(ctx, unrenderedKey{}, bad)
	for _, name := range append(early, late...) {
		if _, cycle := bad[name]; cycle {
			continue
		}
		value := pending[name]
		env := vars
		if _, defined := vars["vars"]; dynamic[name] && !defined {
			env = maps.Clone(vars)
			env["vars"] = maps.Clone(vars)
		}
		var result interface{}
		var err error
		if text, ok := value.(string); ok && inventory.IsConnectionVar(name) {
			result, err = e.renderEvaluation(ctx, text, env)
		} else {
			var args map[string]interface{}
			args, err = e.renderEvaluationArgs(ctx, map[string]interface{}{"v": value}, env)
			result = args["v"]
		}
		if err != nil {
			bad[name] = unrenderedVar{text: fmt.Sprint(value), err: err}
			continue
		}
		vars[name] = result
		rendered[name] = result
	}
	for name := range bad {
		vars[name] = pending[name]
	}
	return bad, rendered
}
