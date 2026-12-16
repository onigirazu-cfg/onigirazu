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
	resolve func(string) (interface{}, bool)
}

func SetResolver(vars map[string]interface{}, names iter.Seq[string], resolve func(string) (interface{}, bool)) {
	vars[lazyKey] = lazyScope{names, resolve}
}

func HasResolver(vars map[string]interface{}) bool {
	_, ok := vars[lazyKey].(lazyScope)
	return ok
}

func readVariable(vars map[string]interface{}, name string) (interface{}, bool) {
	v, ok := vars[name]
	if !ok {
		if scope, lazy := vars[lazyKey].(lazyScope); lazy {
			return scope.resolve(name)
		}
	}
	return v, ok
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
		if base, ok := call.Arguments[0].(*ast.IdentifierNode); ok && base.Value == "vars" {
			id.Value = "jinja_variable"
			call.Arguments = []ast.Node{&ast.IdentifierNode{Value: lookupVars}, &ast.StringNode{Value: base.Value}, call.Arguments[1]}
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
	v, found := readVariable(vars, fmt.Sprint(args[1]))
	// vars[key] indexes an explicit vars value when present. Otherwise
	// the key names a variable in this evaluation.
	if len(args) == 3 {
		if found {
			return jinjaIndex(v, args[2]), nil
		}
		v, _ = readVariable(vars, fmt.Sprint(args[2]))
	}
	return v, nil
}
