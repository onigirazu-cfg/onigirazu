package engine

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"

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

// Host defaults may come from an already resolved connection or add_host.
func (e *ExecutionEngine) lazyHostContext(ctx context.Context, host *types.Host, vars map[string]interface{}) context.Context {
	if host.Address != "" || host.Name != "" {
		previous := previousRender(ctx, host.Name)
		data := map[string]interface{}{"onigirazu_host": host.Address, "onigirazu_hostname": host.Name}
		maps.Copy(data, previous)
		ctx = context.WithValue(ctx, renderedKey{}, hostRender{host.Name, data})
	}
	return e.lazyEvaluationContext(ctx, host.Name, vars)
}

var dynamicReference = regexp.MustCompile(`\b(?:vars\s*\[|(?:lookup|query|q)\s*\(\s*['"](?:ansible\.(?:builtin|legacy)\.)?(?:vars|varnames)['"])`)

// Scan the source only.
func lazyReferences(value interface{}, visit func(string)) bool {
	dynamic := false
	switch v := value.(type) {
	case string:
		for _, block := range evaluationTemplate.FindAllStringSubmatch(v, -1) {
			code := block[1] + block[2]
			expressionNames(code, func(name, _ string) { visit(name) })
			dynamic = dynamic || dynamicReference.MatchString(code)
		}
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
	bad, _, _ := e.resolveLazyVars(ctx, host, vars)
	return bad
}

func (e *ExecutionEngine) resolveLazyVars(ctx context.Context, host string, vars map[string]interface{}) (map[string]unrenderedVar, map[string]interface{}, map[string]string) {
	previous := previousRender(ctx, host)
	loopData, _ := ctx.Value(loopDataKey{}).(map[string]bool)
	facts, _ := e.hostFactsOf(host)
	var added map[string]interface{}
	if inv, ok := e.inventoryMgr.(interface {
		RuntimeVars(string) map[string]interface{}
	}); ok {
		added = inv.RuntimeVars(host)
	}
	pending := map[string]interface{}{}
	sources := map[string]string{}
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
		if runtimeKey || reflect.DeepEqual(previous[name], value) || reflect.DeepEqual(facts[name], value) {
			continue
		}
		if source, ok := value.(string); ok {
			sources[name] = source
		}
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
				bad[key] = unrenderedVar{text: fmt.Sprint(pending[key]), err: fmt.Errorf("cyclic variable reference to %q", strings.Join(stack[start:], " -> "))}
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
	// Retry failures from their original definitions while other names
	// become available. Successes never enter a later pass.
	order := slices.Concat(early, late)
	for {
		var retry []string
		progress := false
		for _, name := range order {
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
				retry = append(retry, name)
				bad[name] = unrenderedVar{text: fmt.Sprint(value), err: err}
				continue
			}
			progress = true
			vars[name] = result
			rendered[name] = result
		}
		if !progress || len(retry) == 0 {
			break
		}
		order = retry
		for _, name := range retry {
			delete(bad, name)
		}
	}
	for name := range bad {
		vars[name] = pending[name]
	}
	return bad, rendered, sources
}
