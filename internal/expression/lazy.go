package expression

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"github.com/expr-lang/expr/ast"
)

const lazyKey = "__onigirazu_lazy"

type scopeKey struct{}
type scope map[string]any

func WithScope(ctx context.Context, values map[string]any) context.Context {
	return context.WithValue(ctx, scopeKey{}, scope(values))
}
func Scope(ctx context.Context) map[string]any {
	s, _ := ctx.Value(scopeKey{}).(scope)
	return s
}
func HasVariable(vars map[string]any, name string) bool {
	_, plain := vars[name]
	s, _ := vars[lazyKey].(scope)
	_, deferred := s[name]
	return plain || deferred
}
func HasResolver(vars map[string]any) bool {
	_, ok := vars[lazyKey].(scope)
	return ok
}
func EvaluationVars(ctx context.Context, vars map[string]any) map[string]any {
	s := Scope(ctx)
	if s == nil || HasResolver(vars) {
		return vars
	}
	env := make(map[string]any, len(vars)+1)
	maps.Copy(env, vars)
	env[lazyKey] = scope(s)
	return env
}

var ErrUndefined = errors.New("undefined variable")

func optional(value any, err error) (any, error) {
	if errors.Is(err, ErrUndefined) {
		return nil, nil
	}
	return value, err
}

type EntryError struct {
	Path  string
	Cause error
}

func (e *EntryError) Error() string { return fmt.Sprintf("variable %q: %v", e.Path, e.Cause) }
func (e *EntryError) Unwrap() error { return e.Cause }

// A cell belongs to one task. Reading a container stops at its immediate
// children, so aliases share both successful and failed reads.
type cell struct {
	path      string
	eval      func() (any, error)
	value     any
	expanding bool
}

func Deferred(path string, eval func() (any, error)) any { return &cell{path: path, eval: eval} }
func (c *cell) cycle() *EntryError {
	return &EntryError{c.path, fmt.Errorf("cyclic variable reference to %q", c.path)}
}
func force(v any) any {
	c, ok := v.(*cell)
	if !ok {
		return v
	}
	if c.eval != nil {
		eval := c.eval
		c.eval = nil
		c.value = c.cycle()
		value, err := eval()
		if err != nil {
			value = &EntryError{c.path, err}
		}
		// A template produces its own container, sharing the entry cells.
		switch x := value.(type) {
		case []any:
			value = slices.Clone(x)
		case map[string]any:
			value = maps.Clone(x)
		}
		c.value = value
	}
	return c.value
}

// Finalize materializes values at output boundaries and for operations
// which consume entries. Preserve the original containers for later reads.
func Finalize(value any) (any, error) {
	switch v := value.(type) {
	case *cell:
		if v.expanding {
			return nil, v.cycle()
		}
		v.expanding = true
		defer func() { v.expanding = false }()
		// The module argument format keeps scalar template results as text.
		x := force(v)
		switch x.(type) {
		case bool, int, int64, float64:
			return PyStr(x), nil
		}
		return Finalize(x)
	case *EntryError:
		return nil, v
	case map[string]any:
		out := make(map[string]any, len(v))
		for _, k := range slices.Sorted(maps.Keys(v)) {
			x, err := Finalize(v[k])
			if err != nil {
				return nil, err
			}
			if x != Omit {
				out[k] = x
			}
		}
		return out, nil
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			x, err := Finalize(item)
			if err != nil {
				return nil, err
			}
			if x != Omit {
				out = append(out, x)
			}
		}
		return out, nil
	}
	return value, nil
}

func readVariable(vars map[string]any, name string, keys ...any) (any, bool) {
	v, ok := vars[name]
	if !ok {
		s, _ := vars[lazyKey].(scope)
		v, ok = s[name]
		if !ok && name == "vars" && len(keys) > 0 && s != nil {
			return readVariable(vars, fmt.Sprint(keys[0]), keys[1:]...)
		}
	}
	return IndexPath(v, keys, ok)
}

func variableValue(args ...any) (any, error) {
	vars, _ := args[0].(map[string]any)
	v, found := readVariable(vars, fmt.Sprint(args[1]), args[2:]...)
	if !found {
		return nil, &EntryError{fmt.Sprint(args[1]), ErrUndefined}
	}
	return readEntry(v)
}

// Only the VM knows which branch is taken. Keep reads inside the program,
// and keep host-specific values out of the compiled program cache.
type callTargets map[ast.Node]bool

func (calls callTargets) Visit(node *ast.Node) {
	if call, ok := (*node).(*ast.CallNode); ok {
		calls[call.Callee] = true
	}
}

type variablePatch struct{ calls callTargets }

func callNode(name string, args ...ast.Node) *ast.CallNode {
	return &ast.CallNode{Callee: &ast.IdentifierNode{Value: name}, Arguments: args}
}
func consume(n ast.Node) ast.Node {
	switch n.(type) {
	case *ast.SliceNode, *ast.CallNode, *ast.ArrayNode, *ast.ConditionalNode, *ast.ChainNode, *ast.BinaryNode, *ast.BuiltinNode:
		return callNode("jinja_finalize", n)
	}
	return n
}
func (p variablePatch) Visit(node *ast.Node) {
	var args []ast.Node
	switch n := (*node).(type) {
	case *ast.IdentifierNode:
		// Short-circuit expressions can share subtrees already patched below.
		switch n.Value {
		case lookupVars, orderKey, "jinja_variable", "jinja_finalize", "jinja_probe", "jinja_optional", "jinja_equal", "jinja_index":
			return
		case "none":
			ast.Patch(node, &ast.NilNode{})
			return
		}
		if !p.calls[n] {
			ast.Patch(node, callNode("jinja_variable", &ast.IdentifierNode{Value: lookupVars}, &ast.StringNode{Value: n.Value}))
		}
		return
	case *ast.BinaryNode:
		switch n.Operator {
		case "==", "!=":
			var comparison ast.Node = callNode("jinja_equal", n.Left, n.Right)
			if n.Operator == "!=" {
				comparison = &ast.UnaryNode{Operator: "!", Node: comparison}
			}
			ast.Patch(node, comparison)
		case "??", "+":
		default:
			n.Left, n.Right = consume(n.Left), consume(n.Right)
		}
		return
	case *ast.BuiltinNode:
		switch n.Name {
		case "first", "last":
			i := 0
			if n.Name == "last" {
				i = -1
			}
			if len(n.Arguments) == 1 {
				ast.Patch(node, callNode("jinja_index", n.Arguments[0], &ast.IntegerNode{Value: i}))
			}
			return
		case "len", "keys":
			return
		}
		args = n.Arguments
	case *ast.CallNode:
		id, ok := n.Callee.(*ast.IdentifierNode)
		if !ok {
			return
		}
		args = n.Arguments
		switch id.Value {
		case "jinja_index":
			if base, ok := args[0].(*ast.CallNode); ok {
				if fn, ok := base.Callee.(*ast.IdentifierNode); ok && fn.Value == "jinja_variable" {
					ast.Patch(node, callNode(fn.Value, append(base.Arguments, args[1])...))
				}
			}
			return
		case "jinja_add", "jinja_variable", "jinja_finalize", "jinja_probe", "jinja_optional", "jinja_truthy", "jinja_dict", "jinja_in", "jinja_equal":
			return
		case "jinja_lookup", "jinja_query":
			// The playbook directory is optional.
			args[0] = probe(args[0])
		case "jinja_is":
			if len(args) > 1 {
				if test, ok := args[1].(*ast.StringNode); ok {
					switch test.Value {
					case "sequence", "mapping":
						return
					case "defined", "undefined", "success", "succeeded", "successful":
						args[0] = probe(args[0])
						return
					}
				}
			}
		case "jinja_defined":
			args[len(args)-1] = probe(args[len(args)-1])
			return
		case "default":
			if len(args) > 0 {
				args[0] = probe(args[0])
			}
			return
		}
		if shallowInput(id.Value) && len(args) > 0 {
			args = args[1:]
		}
	}
	for i, arg := range args {
		args[i] = consume(arg)
	}
}

// These operations decide for themselves which entries to read.
func shallowInput(name string) bool {
	switch name {
	case "len", "keys", "bool", "first", "last", "list", "default", "map", "map_attribute", "select", "reject", "selectattr", "rejectattr":
		return true
	}
	return false
}

// A probe catches undefined at the boundary of its entire operand. A
// plain name or literal path needs only a single optional variable read.
func probe(arg ast.Node) ast.Node {
	if _, nilValue := arg.(*ast.NilNode); nilValue {
		return arg
	}
	if read, ok := arg.(*ast.CallNode); ok {
		if fn, ok := read.Callee.(*ast.IdentifierNode); ok {
			switch fn.Value {
			case "jinja_probe", "jinja_optional":
				return arg
			case "jinja_variable":
				if len(read.Arguments) == 2 {
					return callNode("jinja_probe", read.Arguments...)
				}
			}
		}
	}
	return callNode("jinja_optional", &ast.IdentifierNode{Value: lookupVars}, &ast.IdentifierNode{Value: orderKey}, arg)
}

func readEntry(v any) (any, error) {
	v = force(v)
	if err, failed := v.(*EntryError); failed {
		return nil, err
	}
	return v, nil
}

// Compare one pair at a time. Remember pairs to bound work for shared
// subtrees and detect distinct recursive containers.
func compareEntries(a, b any) (bool, error) {
	type pair struct {
		left, right uintptr
		size        int
	}
	seen := map[pair]bool{}
	var compare func(any, any) (bool, error)
	compare = func(a, b any) (bool, error) {
		a, err := readEntry(a)
		if err != nil {
			return false, err
		}
		b, err = readEntry(b)
		if err != nil {
			return false, err
		}
		switch a.(type) {
		case []any, map[string]any:
		default:
			return equal(comparisonScalar(a), comparisonScalar(b)), nil
		}
		x, y := reflect.ValueOf(a), reflect.ValueOf(b)
		if x.Type() != reflect.TypeOf(b) || x.Len() != y.Len() {
			return false, nil
		}
		if x.Pointer() == y.Pointer() {
			return true, nil
		}
		key := pair{x.Pointer(), y.Pointer(), x.Len()}
		if done, ok := seen[key]; ok {
			if !done {
				return false, fmt.Errorf("cyclic container comparison")
			}
			return true, nil
		}
		seen[key] = false
		switch left := a.(type) {
		case []any:
			right, _ := b.([]any)
			for i, v := range left {
				if ok, err := compare(v, right[i]); !ok || err != nil {
					return ok, err
				}
			}
		case map[string]any:
			right, _ := b.(map[string]any)
			for _, k := range slices.Sorted(maps.Keys(left)) {
				v, ok := right[k]
				if !ok {
					return false, nil
				}
				if ok, err := compare(left[k], v); !ok || err != nil {
					return ok, err
				}
			}
		}
		seen[key] = true
		return true, nil
	}
	return compare(a, b)
}

// Python booleans compare numerically with zero and one.
func comparisonScalar(v any) any {
	if b, ok := v.(bool); ok {
		if b {
			return 1
		}
		return 0
	}
	return v
}
