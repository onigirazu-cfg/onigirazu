package expression

import (
	"context"
	"fmt"
	"iter"
	"maps"

	"github.com/expr-lang/expr/ast"
)

const lazyKey = "__onigirazu_lazy"

// The resolver belongs to one host evaluation. Cached programs only contain
// names, never the resolver or the values it returns.
type lazyScope struct {
	names   iter.Seq[string]
	resolve func(string, []interface{}) (interface{}, bool)
}

func SetResolver(vars map[string]interface{}, names iter.Seq[string], resolve func(string, []interface{}) (interface{}, bool)) {
	vars[lazyKey] = lazyScope{names, resolve}
}

func HasResolver(vars map[string]interface{}) bool {
	_, ok := vars[lazyKey].(lazyScope)
	return ok
}

func readVariable(vars map[string]interface{}, name string, keys ...interface{}) (interface{}, bool) {
	v, ok := vars[name]
	if !ok {
		if scope, lazy := vars[lazyKey].(lazyScope); lazy {
			if name == "vars" && len(keys) > 0 {
				if explicit, found := scope.resolve(name, nil); found {
					return IndexPath(explicit, keys, true)
				}
				return readVariable(vars, fmt.Sprint(keys[0]), keys[1:]...)
			}
			return scope.resolve(name, keys)
		}
	}
	return IndexPath(v, keys, ok)
}

type failedEntriesKey struct{}

// WithFailedEntries keeps incomplete containers out of the ordinary data map.
func WithFailedEntries(ctx context.Context, partial map[string]interface{}) context.Context {
	if len(partial) == 0 && ctx.Value(failedEntriesKey{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, failedEntriesKey{}, partial)
}

func FailedEntries(ctx context.Context) map[string]interface{} {
	partial, _ := ctx.Value(failedEntriesKey{}).(map[string]interface{})
	return partial
}

// EvaluationVars exposes incomplete definitions only to path-aware reads.
func EvaluationVars(ctx context.Context, vars map[string]interface{}) map[string]interface{} {
	partial := FailedEntries(ctx)
	if len(partial) == 0 || HasResolver(vars) {
		return vars
	}
	env := make(map[string]interface{}, len(vars)+1)
	maps.Copy(env, vars)
	SetResolver(env, maps.Keys(partial), func(name string, keys []interface{}) (interface{}, bool) {
		v, ok := partial[name]
		return IndexPath(v, keys, ok)
	})
	return env
}

// Record call targets before rewriting identifiers. A variable can have
// the same name as a builtin, for example "last" in vars[last].
type callTargets map[ast.Node]bool

func (calls callTargets) Visit(node *ast.Node) {
	call, ok := (*node).(*ast.CallNode)
	if !ok {
		return
	}
	calls[call.Callee] = true
	if id, ok := call.Callee.(*ast.IdentifierNode); ok && id.Value == "jinja_index" && len(call.Arguments) == 2 {
		// Keep the full path together so reading a sibling never forces
		// evaluation of its parent container.
		switch base := call.Arguments[0].(type) {
		case *ast.IdentifierNode:
			id.Value = "jinja_variable"
			call.Arguments = []ast.Node{&ast.IdentifierNode{Value: lookupVars}, &ast.StringNode{Value: base.Value}, call.Arguments[1]}
		case *ast.CallNode:
			if fn, ok := base.Callee.(*ast.IdentifierNode); ok && fn.Value == "jinja_variable" {
				id.Value = fn.Value
				base.Arguments = append(base.Arguments, call.Arguments[1])
				call.Arguments = base.Arguments
			}
		}
	}
}

// Resolve reads only when the VM reaches them, after short-circuiting.
type variablePatch struct{ calls callTargets }

func (p variablePatch) Visit(node *ast.Node) {
	patchRead(*node)
	id, ok := (*node).(*ast.IdentifierNode)
	if !ok || id.Value == "jinja_variable" || id.Value == lookupVars || id.Value == orderKey || p.calls[id] {
		return
	}
	ast.Patch(node, &ast.CallNode{
		Callee:    &ast.IdentifierNode{Value: "jinja_variable"},
		Arguments: []ast.Node{&ast.IdentifierNode{Value: lookupVars}, &ast.StringNode{Value: id.Value}},
	})
}

func variableValue(args ...interface{}) (interface{}, error) {
	vars, _ := args[0].(map[string]interface{})
	v, _ := readVariable(vars, fmt.Sprint(args[1]), args[2:]...)
	return v, EntryFailure(v)
}

func variableShape(args ...interface{}) (interface{}, error) {
	vars, _ := args[0].(map[string]interface{})
	v, _ := readVariable(vars, fmt.Sprint(args[1]), args[2:]...)
	if failure, failed := v.(*EntryError); failed {
		return nil, failure
	}
	return v, nil
}

func variableProbe(args ...interface{}) (interface{}, error) {
	v, err := variableShape(args...)
	if err != nil {
		return nil, nil
	}
	return v, EntryFailure(v)
}

// EntryError occupies the original key or index until a read needs its value.
type EntryError struct {
	Path  string
	Cause error
}

func (e *EntryError) Error() string { return fmt.Sprintf("variable %q: %v", e.Path, e.Cause) }
func (e *EntryError) Unwrap() error { return e.Cause }

func EntryFailure(value interface{}) error {
	switch v := value.(type) {
	case *EntryError:
		return v
	case []interface{}:
		for _, x := range v {
			if err := EntryFailure(x); err != nil {
				return err
			}
		}
	case map[string]interface{}:
		for _, x := range v {
			if err := EntryFailure(x); err != nil {
				return err
			}
		}
	}
	return nil
}

// Shape queries and undefined probes only affect their direct operand.
// In particular, length after a filter must still check the filter input.
func patchRead(node ast.Node) {
	var arg ast.Node
	reader := "jinja_shape"
	switch n := node.(type) {
	case *ast.BuiltinNode:
		if n.Name != "len" || len(n.Arguments) != 1 {
			return
		}
		arg = n.Arguments[0]
	case *ast.CallNode:
		id, ok := n.Callee.(*ast.IdentifierNode)
		if !ok || len(n.Arguments) == 0 {
			return
		}
		switch id.Value {
		case "default", "jinja_defined":
			arg = n.Arguments[len(n.Arguments)-1]
			if id.Value == "default" {
				arg = n.Arguments[0]
			}
			if chain, ok := arg.(*ast.ChainNode); ok {
				arg = chain.Node
			}
			reader = "jinja_probe"
		case "keys", "len":
			arg = n.Arguments[0]
		case "jinja_is":
			if len(n.Arguments) < 2 {
				return
			}
			test, ok := n.Arguments[1].(*ast.StringNode)
			if !ok || (test.Value != "sequence" && test.Value != "mapping") {
				return
			}
			arg = n.Arguments[0]
		case "jinja_in":
			if len(n.Arguments) == 2 {
				arg = n.Arguments[1]
			}
		}
	}
	if call, ok := arg.(*ast.CallNode); ok {
		if id, ok := call.Callee.(*ast.IdentifierNode); ok && id.Value == "jinja_variable" {
			id.Value = reader
		}
	}
}
