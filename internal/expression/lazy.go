package expression

import (
	"fmt"
	"iter"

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
	return v, nil
}
