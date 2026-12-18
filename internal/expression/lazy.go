package expression

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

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
	env := make(map[string]any, len(vars))
	maps.Copy(env, vars)
	env[lazyKey] = scope(s)
	return env
}

var errCycle = errors.New("cyclic variable reference")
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

func (e *EntryError) Error() string {
	if e.Path == "" {
		return e.Cause.Error()
	}
	return fmt.Sprintf("variable %q: %v", e.Path, e.Cause)
}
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
	return &EntryError{c.path, fmt.Errorf("%w to %q", errCycle, c.path)}
}

// IndexedMap lets a path read a single entry without enumerating the map.
// Whole-map operations get a normal dictionary with deferred entries.
type IndexedMap struct {
	Lookup  func(string) (any, bool)
	Entries func() map[string]any
}

func force(v any) any {
	if m, ok := v.(*IndexedMap); ok {
		return m.Entries()
	}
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
func Finalize(value any) (any, error) { return (*mapOrder)(nil).finalize(value) }

func (o *mapOrder) finalize(value any) (any, error) {
	switch v := value.(type) {
	case *IndexedMap:
		return o.finalize(v.Entries())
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
		return o.finalize(x)
	case *EntryError:
		return nil, v
	case map[string]any:
		out := make(map[string]any, len(v))
		for _, k := range slices.Sorted(maps.Keys(v)) {
			x, err := o.finalize(v[k])
			if err != nil {
				return nil, err
			}
			if x != Omit {
				out[k] = x
			}
		}
		o.copyOrder(v, out)
		return out, nil
	case []any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			x, err := o.finalize(item)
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

// TemplateRoot keeps the evaluation scope private until a Go template reads it.
type TemplateRoot struct{ Vars map[string]any }

func (root TemplateRoot) values(shallow bool) map[string]any {
	pending, _ := root.Vars[lazyKey].(scope)
	all := make(map[string]any, len(pending)+len(root.Vars))
	maps.Copy(all, pending)
	maps.Copy(all, root.Vars)
	delete(all, lazyKey)
	delete(all, secretLookupKey)
	delete(all, scopedFiltersKey)
	if shallow {
		return all
	}
	for _, name := range slices.Sorted(maps.Keys(all)) {
		v, err := Finalize(all[name])
		if err != nil || v == Omit {
			delete(all, name)
		} else {
			all[name] = v
		}
	}
	return all
}

// TemplateIndex uses Go's byte and non-negative sequence indexes even on
// paths rooted in deferred variables.
func TemplateIndex(value any, keys ...any) (any, error) {
	if root, ok := value.(TemplateRoot); ok && len(keys) == 0 {
		return root.values(false), nil
	}
	v, err := templateLookup(value, keys)
	if err != nil {
		return nil, err
	}
	return Finalize(v)
}

// TemplateOperand leaves entries untouched for len and preserves numeric index keys.
func TemplateOperand(value any, keys ...any) (any, error) {
	if root, ok := value.(TemplateRoot); ok && len(keys) == 0 {
		return root.values(true), nil
	}
	v, err := templateLookup(value, keys)
	if err != nil {
		return nil, err
	}
	return readEntry(v)
}

// TemplateReceiver keeps just the selected map entries so text/template
// can follow the same chain and invoke methods on the first Go receiver.
func TemplateReceiver(value any, keys ...string) (any, error) {
	if len(keys) == 0 {
		return Finalize(value)
	}
	if _, ok := value.(*cell); ok {
		value = force(value)
	}
	switch value.(type) {
	case TemplateRoot, *IndexedMap, map[string]any:
		entry, err := templateLookup(value, []any{keys[0]})
		if err != nil {
			return nil, err
		}
		child, err := TemplateReceiver(entry, keys[1:]...)
		return map[string]any{keys[0]: child}, err
	default:
		return readEntry(value)
	}
}

func templateLookup(value any, keys []any) (any, error) {
	if root, ok := value.(TemplateRoot); ok && len(keys) > 0 {
		name, ok := keys[0].(string)
		if !ok || name == lazyKey || name == secretLookupKey || name == scopedFiltersKey {
			return nil, nil
		}
		value, keys, ok = variablePath(root.Vars, name, keys[1:])
		if !ok {
			return nil, nil
		}
	}
	for _, key := range keys {
		if _, ok := value.(*cell); ok {
			value = force(value)
		}
		if m, ok := value.(*IndexedMap); ok {
			name, ok := key.(string)
			if !ok {
				return nil, fmt.Errorf("cannot index %T with %T", value, key)
			}
			value, _ = m.Lookup(name)
			continue
		}
		v, err := readEntry(value)
		if err != nil || v == nil {
			return nil, err
		}
		rv, k := reflect.Indirect(reflect.ValueOf(v)), reflect.ValueOf(key)
		switch rv.Kind() {
		case reflect.Array, reflect.Slice, reflect.String:
			if !k.CanInt() && !k.CanUint() {
				return nil, fmt.Errorf("cannot index slice/array with type %T", key)
			}
			i := int(k.Convert(reflect.TypeFor[int]()).Int())
			if i < 0 || i >= rv.Len() {
				return nil, fmt.Errorf("index out of range: %d", i)
			}
			value = rv.Index(i).Interface()
		case reflect.Map:
			target := rv.Type().Key()
			if (k.CanInt() || k.CanUint()) && target.Kind() >= reflect.Int && target.Kind() <= reflect.Uintptr {
				k = k.Convert(target)
			}
			if !k.IsValid() || !k.Type().AssignableTo(target) {
				return nil, fmt.Errorf("cannot index %T with %T", v, key)
			}
			entry := rv.MapIndex(k)
			if !entry.IsValid() {
				return nil, nil
			}
			value = entry.Interface()
		case reflect.Struct:
			field := rv.FieldByName(fmt.Sprint(key))
			if !field.IsValid() || !field.CanInterface() {
				return nil, fmt.Errorf("can't evaluate field %v in type %T", key, v)
			}
			value = field.Interface()
		default:
			return nil, fmt.Errorf("can't index item of type %T", v)
		}
	}
	return value, nil
}

func readVariable(vars map[string]any, name string, keys ...any) (any, bool) {
	v, keys, ok := variablePath(vars, name, keys)
	return IndexPath(v, keys, ok)
}

func variablePath(vars map[string]any, name string, keys []any) (any, []any, bool) {
	v, ok := vars[name]
	if !ok {
		s, _ := vars[lazyKey].(scope)
		v, ok = s[name]
		if !ok && name == "vars" && len(keys) > 0 && s != nil {
			return variablePath(vars, fmt.Sprint(keys[0]), keys[1:])
		}
	}
	return v, keys, ok
}

func variableValue(args ...any) (any, error) {
	vars, _ := args[0].(map[string]any)
	path, _ := args[1].(string)
	name := path
	if len(args) > 2 {
		if i := strings.IndexAny(path, ".["); i >= 0 {
			name = path[:i]
		}
	}
	v, found := readVariable(vars, name, args[2:]...)
	if !found {
		return nil, &EntryError{path, ErrUndefined}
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
		return callNode("jinja_finalize", &ast.IdentifierNode{Value: orderKey}, n)
	}
	return n
}
func (p variablePatch) Visit(node *ast.Node) {
	var args []ast.Node
	switch n := (*node).(type) {
	case *ast.IdentifierNode:
		// Short-circuit expressions can share subtrees already patched below.
		switch n.Value {
		case lookupVars, orderKey, "jinja_variable", "jinja_finalize", "jinja_operand", "jinja_edge", "jinja_equal", "jinja_index":
			return
		case "none":
			ast.Patch(node, &ast.NilNode{})
			return
		}
		if !p.calls[n] {
			ast.Patch(node, callNode("jinja_variable", &ast.IdentifierNode{Value: lookupVars}, &ast.StringNode{Value: n.Value}))
		}
		return
	case *ast.ArrayNode:
		for i, arg := range n.Nodes {
			n.Nodes[i] = operand(arg)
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
				ast.Patch(node, callNode("jinja_edge", n.Arguments[0], &ast.IntegerNode{Value: i}))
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
					// Describe the path from source. A computed key may contain host data.
					path := literalArg(base.Arguments, 1)
					switch key := args[1].(type) {
					case *ast.StringNode:
						path += "." + key.Value
					case *ast.IntegerNode:
						path += fmt.Sprintf("[%d]", key.Value)
					default:
						path += "[...]"
					}
					steps := append(slices.Clone(base.Arguments), args[1])
					steps[1] = &ast.StringNode{Value: path}
					ast.Patch(node, callNode(fn.Value, steps...))
				}
			}
			return
		case "jinja_add", "jinja_variable", "jinja_finalize", "jinja_operand", "jinja_edge", "jinja_truthy", "jinja_in", "jinja_equal":
			return
		case "jinja_dict":
			for i := 2; i < len(args); i += 2 {
				args[i] = operand(args[i])
			}
			return
		case "jinja_ordered":
			switch literalArg(args, 1) {
			case "dict2items", "keys":
				return
			case "items2dict":
				args = args[3:]
			case "jinja_method":
				if literalArg(args, 3) == "get" {
					args = args[4:]
				}
			}
		case "jinja_lookup", "jinja_query":
			// The playbook directory is optional. A vars lookup can
			// return a container without traversing its default.
			args[0] = operand(args[0])
			if literalArg(args, 2) == "vars" {
				return
			}
			args = args[1:]
		case "jinja_is":
			switch literalArg(args, 1) {
			case "sequence", "mapping", "iterable", "string", "number", "none", "sameas", "boolean", "integer", "float":
				return
			case "defined", "undefined", "success", "succeeded", "successful":
				args[0] = operand(args[0])
				return
			}
		case "jinja_defined":
			args[len(args)-1] = operand(args[len(args)-1])
			return
		case "default", "type_debug":
			if len(args) > 0 {
				args[0] = operand(args[0])
			}
		case "select", "reject":
			switch literalArg(args, 1) {
			case "equalto", "eq", "==":
				return
			}
		case "ternary":
			for i := 1; i < len(args); i++ {
				args[i] = operand(args[i])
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

func literalArg(args []ast.Node, i int) string {
	if i < len(args) {
		if s, ok := args[i].(*ast.StringNode); ok {
			return s.Value
		}
	}
	return ""
}

// These operations decide for themselves which entries to read.
func shallowInput(name string) bool {
	switch name {
	case "len", "keys", "items2dict", "unique", "type_debug", "bool", "first", "last", "list", "default", "map", "map_attribute", "select", "reject", "selectattr", "rejectattr":
		return true
	}
	return false
}

// A literal entry or a selectively read argument can fail before the
// operation sees it. Catch the whole operand, including nested VM operators.
// Strict arguments can raise directly, without a separate program.
func operand(arg ast.Node) ast.Node {
	switch n := arg.(type) {
	case *ast.NilNode, *ast.StringNode, *ast.IntegerNode, *ast.FloatNode, *ast.BoolNode:
		return arg
	case *ast.CallNode:
		if id, ok := n.Callee.(*ast.IdentifierNode); ok && id.Value == "jinja_operand" {
			return arg
		}
	}
	return callNode("jinja_operand", &ast.IdentifierNode{Value: lookupVars}, &ast.IdentifierNode{Value: orderKey}, arg)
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
