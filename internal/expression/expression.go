// Package expression evaluates the Jinja-style expressions of playbooks:
// conditions (x == "y" and r.rc == 0, x is defined, a in [..]), loop sources
// and {{ }} blocks in templates.
package expression

import (
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/checker"
	"github.com/expr-lang/expr/compiler"
	"github.com/expr-lang/expr/conf"
	"github.com/expr-lang/expr/file"
	"github.com/expr-lang/expr/parser"
	"github.com/expr-lang/expr/parser/lexer"
	"github.com/expr-lang/expr/vm"
)

var (
	// one {{ }} block around a whole expression
	wholeTemplate = regexp.MustCompile(`^\{\{\s*((?:[^{}]|\{[^{]|\}[^}])*?)\s*\}\}$`)
	// subject of an "is [not] defined" test: a name with .attr or [key] parts
	definedTest = regexp.MustCompile(`([A-Za-z_]\w*(?:\.[A-Za-z_]\w*|\[[^\]]+\])*)\s+is\s+(not\s+defined|undefined|defined)\b`)
	// Jinja filters without arguments that map onto expr builtins
	bareFilter = regexp.MustCompile(`\|\s*(` + strings.Join(filterNames, "|") + `)\b(\s*\()?`)
	// filters and tests by their fully qualified names: | ansible.builtin.to_json,
	// is ansible.builtin.version (ansible-core 2.19)
	builtinPrefix = regexp.MustCompile(`(\|\s*|\bis\s+(?:not\s+)?)ansible\.(?:builtin|legacy)\.`)
	// map(attribute='x') has a keyword argument, which expr does not
	mapAttribute = regexp.MustCompile(`\bmap\(\s*attribute\s*=\s*`)
	// keyword arguments of random/shuffle and of the secrets lookups become
	// "name", value pairs
	randomKeyword = regexp.MustCompile(`\b(seed|start|step|default|field|secret|rstrip|engine_mount_point|project_path|state_file|binary|file|key|delimiter|col|section|re|type|chars|length|split_lines|validate_certs|timeout|headers|username|password|on_missing|encoding|allow_no_value|ident|encrypt)\s*=([^=]|$)`)
	// keyword arguments of sort, combine and items2dict become a marked
	// name followed by the value (splitKwargs takes them apart)
	filterKeyword = regexp.MustCompile(`\b(attribute|reverse|case_sensitive|recursive|list_merge|key_name|value_name|wantlist|errors|indent|vault_behavior|default_flow_style|width|sort_keys|utc|fillvalue|duplicates|namespace|isbits|unit|decoration|prefix|postfix|contains|matches|startsWith|endsWith|let|nil)\s*=([^=]|$)`)
	// d.keys() and d.values() are Python methods
	dictMethod = regexp.MustCompile(`\.(keys|values)\(\)`)
	// Secret functions receive the evaluation variables before their arguments.
	secretCall = regexp.MustCompile(`\b(bitwarden|vault|secret)\s*\(`)
	// lookup() and query() get the playbook directory as their first argument
	lookupCall = regexp.MustCompile(`\b(lookup|query|q)\(`)
	jinjaWord  = regexp.MustCompile(`\b(True|False)\b`)
	jinjaWords = strings.NewReplacer("True", "true", "False", "false")
	omitWord   = regexp.MustCompile(`(^|[^.\w])omit\b`)
	quoted     = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'`)
)

// Unwrap returns the expression inside a condition that is one {{ }} block
func Unwrap(s string) (string, bool) {
	if m := wholeTemplate.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
		return m[1], true
	}
	return "", false
}

// Condition evaluates an expression as a condition
func Condition(expression string, variables map[string]interface{}) (bool, error) {
	out, err := Eval(expression, variables)
	if err != nil {
		return false, fmt.Errorf("condition %q: %w", expression, err)
	}
	return Truthy(out), nil
}

// WholeValue preserves native containers. A nil result leaves mixed text,
// Go syntax and the distinction between None and missing to the renderer.
func WholeValue(text string, vars map[string]any) (any, error) {
	v, err := DefinitionValue(text, vars)
	if err != nil || v == nil {
		return nil, err
	}
	switch v.(type) {
	case []any, map[string]any:
		return v, nil
	}
	return PyStr(v), nil
}

var goCall = regexp.MustCompile(`^\(?[a-zA-Z_]\w*\s+\.[a-zA-Z_]`)

// GoSyntax distinguishes Go field access and function calls from Jinja paths.
func GoSyntax(code string) bool {
	return strings.HasPrefix(code, ".") || strings.HasPrefix(code, "$") || goCall.MatchString(code)
}

// DefinitionValue keeps scalar types until a rendered argument needs text.
func DefinitionValue(text string, vars map[string]any) (any, error) {
	code, whole := Unwrap(text)
	if !whole || strings.Contains(text, "{{-") || strings.Contains(text, "-}}") || GoSyntax(code) {
		return nil, nil
	}
	v, err := Reference(code, vars)
	if err == nil && v != nil && strings.TrimSpace(text) != text {
		switch v.(type) {
		case []any, map[string]any:
		default:
			return strings.Replace(text, strings.TrimSpace(text), PyStr(v), 1), nil
		}
	}
	return v, err
}

// Eval evaluates an expression; "{{ }}" around it is optional. Undefined
// names evaluate to nil.
func Eval(expression string, variables map[string]interface{}) (interface{}, error) {
	v, err := Reference(expression, variables)
	if err != nil || !HasResolver(variables) {
		return v, err
	}
	return Finalize(v)
}

// Reference evaluates a definition without consuming the selected container.
func Reference(expression string, variables map[string]interface{}) (interface{}, error) {
	expression = strings.TrimSpace(expression)
	if inner, ok := Unwrap(expression); ok {
		expression = inner
	}
	lazy := HasResolver(variables)
	program, err := compileWithFilters(expression, evaluationFilters(variables), lazy)
	if err != nil {
		return nil, err
	}
	env := map[string]interface{}{}
	if !lazy {
		for k, v := range variables {
			env[k] = v
		}
	}
	// lookup('template') renders with the task's variables
	env[lookupVars] = variables
	env[orderKey] = &mapOrder{keys: make(map[uintptr][]string)}
	return expr.Run(program, env)
}

// programs caches compiled expressions; playbooks repeat the same few
var programs sync.Map // string -> *vm.Program

func compileWithFilters(expression string, filters map[string]func(...interface{}) (interface{}, error), lazy bool) (*vm.Program, error) {
	names := make([]string, 0, len(filters))
	for name := range filters {
		names = append(names, name)
	}
	sort.Strings(names)
	key := fmt.Sprintf("%t:%q:%s", lazy, names, expression)
	if cached, ok := programs.Load(key); ok {
		if program, ok := cached.(*vm.Program); ok {
			return program, nil
		}
	}
	fd := &floorDivPatch{}
	options := append([]expr.Option{
		expr.Env(map[string]interface{}{}),
		expr.AllowUndefinedVariables(),
		expr.Patch(fd),
		expr.Patch(scopedFilterPatch{names: filters}),
		expr.Function("jinja_scoped_filter", callScopedFilter),
		expr.Patch(inPatch{}),
		expr.Patch(truthPatch{}),
		expr.Patch(methodPatch{}),
		expr.Patch(indexPatch{lazy: lazy}),
		expr.Patch(orderPatch{}),
		expr.Function("jinja_dict", orderedDict),
		expr.Function("jinja_ordered", orderedCall),
		expr.Function("jinja_method", callMethod),
		expr.Function("bitwarden", func(params ...interface{}) (interface{}, error) {
			variables, _ := params[0].(map[string]interface{})
			params = params[1:]
			if len(params) == 0 {
				return nil, fmt.Errorf("bitwarden(item, field) needs an item")
			}
			field := "password"
			if len(params) > 1 {
				field = fmt.Sprint(params[1])
			}
			return secretValue("bitwarden", fmt.Sprint(params[0]), field, variables)
		}),
		expr.Function("vault", func(params ...interface{}) (interface{}, error) {
			variables, _ := params[0].(map[string]interface{})
			params = params[1:]
			if len(params) == 0 {
				return nil, fmt.Errorf("vault(path, field) needs a path")
			}
			field := ""
			if len(params) > 1 {
				field = fmt.Sprint(params[1])
			}
			return secretValue("vault", fmt.Sprint(params[0]), field, variables)
		}),
		expr.Function("secret", func(params ...interface{}) (interface{}, error) {
			variables, _ := params[0].(map[string]interface{})
			params = params[1:]
			if len(params) < 3 {
				return nil, fmt.Errorf("secret(provider, item, field) needs three arguments")
			}
			return secretValue(fmt.Sprint(params[0]), fmt.Sprint(params[1]), fmt.Sprint(params[2]), variables)
		}),
		expr.Function("jinja_truthy", func(params ...interface{}) (interface{}, error) {
			return Truthy(params[0]), nil
		}, new(func(interface{}) bool)),
		expr.Function("jinja_in", func(params ...interface{}) (interface{}, error) {
			if list, ok := params[1].([]any); ok {
				for _, item := range list {
					ok, err := compareEntries(item, params[0])
					if err != nil || ok {
						return ok, err
					}
				}
				return false, nil
			}
			if lazy {
				switch reflect.ValueOf(params[1]).Kind() {
				case reflect.String:
					if _, ok := params[0].(string); !ok {
						return nil, fmt.Errorf("string membership needs a string, got %T", params[0])
					}
				case reflect.Map, reflect.Slice, reflect.Array:
				default:
					return nil, fmt.Errorf("%T is not iterable", params[1])
				}
			}
			return contains(params[1], params[0]), nil
		}),
		expr.Function("dict2items", func(params ...interface{}) (interface{}, error) {
			return Dict2Items(params[0])
		}),
		expr.Function("items2dict", func(params ...interface{}) (interface{}, error) {
			pos, kw := splitKwargs(params)
			keyName, valueName := "key", "value"
			if len(pos) > 1 {
				keyName = fmt.Sprint(pos[1])
			}
			if len(pos) > 2 {
				valueName = fmt.Sprint(pos[2])
			}
			if v, ok := kw["key_name"]; ok {
				keyName = fmt.Sprint(v)
			}
			if v, ok := kw["value_name"]; ok {
				valueName = fmt.Sprint(v)
			}
			return items2dict(pos[0], keyName, valueName)
		}),
		expr.Function("bool", func(params ...interface{}) (interface{}, error) {
			switch params[0].(type) {
			case []any, map[string]any:
				return false, nil
			}
			switch strings.ToLower(PyStr(params[0])) {
			case "true", "1", "on", "yes":
				return true, nil
			}
			return false, nil
		}),
		// + as in Jinja: numbers add, strings and lists concatenate, also
		// when a side comes out of a filter (untyped for the checker)
		expr.Function("jinja_add", func(params ...interface{}) (interface{}, error) {
			return jinjaAdd(params[0], params[1])
		}, new(func(interface{}, interface{}) interface{})),
		expr.Operator("+", "jinja_add"),
		// * repeats strings and lists; // is floor division
		expr.Function("jinja_mul", func(params ...interface{}) (interface{}, error) {
			return jinjaMul(params[0], params[1])
		}, new(func(interface{}, interface{}) interface{})),
		expr.Operator("*", "jinja_mul"),
		expr.Function("jinja_floordiv", func(params ...interface{}) (interface{}, error) {
			return jinjaFloorDiv(params[0], params[1])
		}),
		expr.Function("jinja_pow", func(params ...any) (any, error) {
			return jinjaPow(params[0], params[1])
		}, new(func(any, any) any)),
		// % formats a string (Jinja's "%s" % x) or is Python's modulo: the
		// result has the divisor's sign
		expr.Function("jinja_mod", func(params ...interface{}) (interface{}, error) {
			return jinjaMod(params[0], params[1])
		}, new(func(interface{}, interface{}) interface{})),
		expr.Operator("%", "jinja_mod"),
		expr.Function("jinja_index", func(params ...interface{}) (interface{}, error) {
			v, ok := indexValue(params[0], params[1])
			if lazy && !ok {
				return nil, &EntryError{Cause: ErrUndefined}
			}
			return readEntry(v)
		}),
	}, append(extraFilterOptions(), filterFunctions()...)...)
	if lazy {
		calls := callTargets{}
		options = append(options,
			expr.Function("jinja_variable", variableValue),
			expr.Function("jinja_edge", func(p ...any) (any, error) {
				items, err := filterItems(p[0])
				if err != nil {
					return nil, err
				}
				if len(items) == 0 {
					return nil, ErrUndefined
				}
				return readEntry(jinjaIndex(items, p[1]))
			}),
			expr.Function("jinja_equal", func(p ...any) (any, error) { return compareEntries(p[0], p[1]) }, new(func(any, any) bool)),
			expr.Function("jinja_operand", runOperand),
			expr.Function("jinja_finalize", func(p ...any) (any, error) { return Finalize(p[0]) }),
			expr.Patch(calls), expr.Patch(variablePatch{calls}))
	}
	code := translate(nestedConcat(markFloorDiv(keepUnknownEscapes(expression))))
	code, err := powersToCalls(testsToCalls(pipesToCalls(code)))
	if err != nil {
		return nil, err
	}
	code = operatorNames(notToBang(code), lazy)
	var program *vm.Program
	if lazy {
		program, err = compileOperands(code, options)
	} else {
		program, err = expr.Compile(code, options...)
	}
	if err != nil {
		return nil, err
	}
	if fd.pending != 0 {
		return nil, fmt.Errorf("invalid floor division")
	}
	programs.Store(key, program)
	return program, nil
}

// After filters and tests become calls, only a completed operand can
// precede an infix operator. Expr already accepts these words after a dot.
// Emit the nil literal here so it stays distinct from a variable named nil.
func operatorNames(code string, lazy bool) string {
	tokens, err := lexer.Lex(file.NewSource(code))
	if err != nil {
		return code // let the compiler report the syntax error
	}
	src := []rune(code)
	var b strings.Builder
	last := 0
	afterValue, attribute := false, false
	for _, t := range tokens {
		binary := t.Is(lexer.Operator, "contains", "matches", "startsWith", "endsWith")
		switch {
		case attribute:
			afterValue = true
		case t.Is(lexer.Identifier, "None"):
			b.WriteString(string(src[last:t.From]))
			b.WriteString("nil")
			last, afterValue = t.To, true
		case t.Is(lexer.Identifier, "nil"), t.Is(lexer.Operator, "let"), binary && !afterValue:
			b.WriteString(string(src[last:t.From]))
			if lazy {
				b.WriteString("jinja_variable(" + lookupVars + ", " + strconv.Quote(t.Value) + ")")
			} else {
				b.WriteString(lookupVars + "[" + strconv.Quote(t.Value) + "]")
			}
			last, afterValue = t.To, true
		case afterValue && t.Is(lexer.Operator, "not"):
			// A negated infix operator, as in x not contains y.
		default:
			afterValue = t.Is(lexer.Identifier) || t.Is(lexer.String) || t.Is(lexer.Number) ||
				t.Is(lexer.Bytes) || t.Is(lexer.Bracket, ")", "]", "}")
		}
		attribute = t.Is(lexer.Operator, ".", "?.")
	}
	b.WriteString(string(src[last:]))
	return b.String()
}

// Compile guarded operands separately after all operator and variable
// patches. Only bytecode is cached. Runtime values never become source.
type operandCompiler struct {
	tree   *parser.Tree
	config *conf.Config
	err    error
}

func (c *operandCompiler) Visit(node *ast.Node) {
	call, ok := (*node).(*ast.CallNode)
	if !ok || c.err != nil {
		return
	}
	id, ok := call.Callee.(*ast.IdentifierNode)
	if !ok || id.Value != "jinja_operand" || len(call.Arguments) != 3 {
		return
	}
	if _, compiled := call.Arguments[2].(*ast.ConstantNode); compiled {
		return
	}
	sub := *c.tree
	sub.Node = call.Arguments[2]
	program, err := compiler.Compile(&sub, c.config)
	if err != nil {
		c.err = err
		return
	}
	call.Arguments[2] = &ast.ConstantNode{Value: program}
}

func compileOperands(code string, options []expr.Option) (*vm.Program, error) {
	config := conf.CreateNew()
	for _, opt := range options {
		opt(config)
	}
	config.Check()
	tree, err := checker.ParseCheck(code, config)
	if err != nil {
		return nil, err
	}
	c := operandCompiler{tree: tree, config: config}
	ast.Walk(&tree.Node, &c)
	if c.err != nil {
		return nil, c.err
	}
	return compiler.Compile(tree, config)
}

func runOperand(p ...any) (any, error) {
	if len(p) != 3 {
		return nil, fmt.Errorf("invalid operand")
	}
	program, ok := p[2].(*vm.Program)
	if !ok {
		return nil, fmt.Errorf("expected compiled operand")
	}
	v, err := expr.Run(program, map[string]any{lookupVars: p[0], orderKey: p[1]})
	if err != nil {
		return &EntryError{Cause: err}, nil
	}
	return v, nil
}

// Items turns the value of a loop expression into loop items
func Items(value interface{}) ([]interface{}, error) {
	if value == nil {
		return []interface{}{}, nil
	}
	if items, ok := value.([]interface{}); ok {
		return items, nil
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil, fmt.Errorf("loop needs a list, got %T", value)
	}
	items := make([]interface{}, rv.Len())
	for i := range items {
		items[i] = rv.Index(i).Interface()
	}
	return items, nil
}

// translate rewrites the Jinja parts of a condition into expr syntax.
// String literals are left alone.
func translate(condition string) string {
	// inline if has the lowest precedence, then ~ (string concatenation)
	if value, cond, otherwise, ok := inlineIf(condition); ok {
		return "jinja_truthy(" + translate(cond) + ") ? (" + translate(value) + ") : (" + translate(otherwise) + ")"
	}
	if parts := splitTop(condition, "~"); len(parts) > 1 {
		for i, part := range parts {
			parts[i] = translate(part)
		}
		return "jinja_concat(" + strings.Join(parts, ", ") + ")"
	}
	var b strings.Builder
	last := 0
	for _, loc := range quoted.FindAllStringIndex(condition, -1) {
		b.WriteString(translateCode(condition[last:loc[0]]))
		b.WriteString(condition[loc[0]:loc[1]])
		last = loc[1]
	}
	b.WriteString(translateCode(condition[last:]))
	return b.String()
}

// numeric attributes: item.0 is item[0] in Jinja; expr reads ".0" as a number
var numericAttr = regexp.MustCompile(`([A-Za-z_]\w*|[\])])\.(\d+)\b`)

func translateCode(code string) string {
	for numericAttr.MatchString(code) {
		code = numericAttr.ReplaceAllString(code, "${1}[$2]")
	}
	code = definedTest.ReplaceAllStringFunc(code, func(m string) string {
		parts := definedTest.FindStringSubmatch(m)
		// optional chaining: a missing parent is "not defined", not an error
		subject := strings.ReplaceAll(parts[1], ".", "?.")
		// a variable that holds None is defined; the subject itself is the
		// answer for paths LookupPath cannot walk
		if staticPath.MatchString(parts[1]) {
			subject = "None" // walked by name, not evaluated: a[5] past the end is undefined
		}
		test := "jinja_defined(" + lookupVars + ", " + strconv.Quote(parts[1]) + ", " + subject + ")"
		if parts[2] == "defined" {
			return test
		}
		return "(!" + test + ")"
	})
	code = bareFilter.ReplaceAllStringFunc(code, func(m string) string {
		parts := bareFilter.FindStringSubmatch(m)
		if parts[2] != "" { // already called with arguments
			return m
		}
		name := map[string]string{"length": "len", "count": "len"}[parts[1]]
		if name == "" {
			name = parts[1]
		}
		return "| " + name + "()"
	})
	code = builtinPrefix.ReplaceAllString(code, "$1")
	code = mapAttribute.ReplaceAllString(code, "map_attribute(")
	code = randomKeyword.ReplaceAllString(code, `"$1", $2`)
	code = filterKeyword.ReplaceAllString(code, `"`+kwPrefix+`$1", $2`)
	code = dictMethod.ReplaceAllString(code, " | $1()")
	code = secretCall.ReplaceAllString(code, "${1}("+lookupVars+", ")
	code = lookupCall.ReplaceAllStringFunc(code, func(m string) string {
		if strings.HasPrefix(m, "lookup") {
			return "jinja_lookup(playbook_dir, " + lookupVars + ", "
		}
		return "jinja_query(playbook_dir, " + lookupVars + ", "
	})
	return jinjaWordsIn(code)
}

// Omit is the value of Ansible's omit: a module argument that renders to it
// is left out
const Omit = "__omit_place_holder__onigirazu"

// jinjaWordsIn replaces True/False only as whole words, and omit with
// its placeholder
func jinjaWordsIn(code string) string {
	code = omitWord.ReplaceAllString(code, `${1}"`+Omit+`"`)
	return jinjaWord.ReplaceAllStringFunc(code, jinjaWords.Replace)
}

// Truthy follows Jinja: empty, zero, false and missing values are false
func Truthy(v interface{}) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "", "false", "no", "0", "none", "<no value>":
			return false
		}
		return true
	case int:
		return t != 0
	case int64:
		return t != 0
	case float64:
		return t != 0
	case []interface{}:
		return len(t) > 0
	case map[string]interface{}:
		return len(t) > 0
	}
	return true
}

// truthPatch gives and/or/not Jinja's truthiness: "" , 0, [] and none are
// false, and the operators return an operand, not a bool ("x or 'default'").
// Both stay lazy: "u is defined and u.y" never touches u.y of an undefined u.
type truthPatch struct{}

func truthy(n ast.Node) ast.Node {
	return &ast.CallNode{Callee: &ast.IdentifierNode{Value: "jinja_truthy"}, Arguments: []ast.Node{n}}
}

func (truthPatch) Visit(node *ast.Node) {
	switch n := (*node).(type) {
	case *ast.CallNode:
		// Coalescing evaluates the fallback only when the first argument is empty.
		if id, ok := n.Callee.(*ast.IdentifierNode); ok && id.Value == "default" && len(n.Arguments) >= 2 {
			fallback := n.Arguments[1]
			n.Arguments[1] = &ast.NilNode{}
			ast.Patch(node, &ast.BinaryNode{Operator: "??", Left: n, Right: fallback})
		}
	case *ast.BinaryNode:
		switch n.Operator {
		case "and", "&&":
			ast.Patch(node, &ast.ConditionalNode{Cond: truthy(n.Left), Exp1: n.Right, Exp2: n.Left})
		case "or", "||":
			ast.Patch(node, &ast.ConditionalNode{Cond: truthy(n.Left), Exp1: n.Left, Exp2: n.Right})
		}
	case *ast.UnaryNode:
		if n.Operator == "not" || n.Operator == "!" {
			ast.Patch(node, &ast.UnaryNode{Operator: "!", Node: truthy(n.Node)})
		}
	}
}

// inPatch sends every "in" through jinja_in, which also tests substrings
type inPatch struct{}

func (inPatch) Visit(node *ast.Node) {
	if b, ok := (*node).(*ast.BinaryNode); ok && b.Operator == "in" {
		ast.Patch(node, &ast.CallNode{
			Callee:    &ast.IdentifierNode{Value: "jinja_in"},
			Arguments: []ast.Node{b.Left, b.Right},
		})
	}
}

// contains is Jinja's "needle in haystack": substring, list item or map key
func contains(haystack, needle interface{}) bool {
	switch h := haystack.(type) {
	case nil:
		return false
	case string:
		n, ok := needle.(string)
		return ok && strings.Contains(h, n)
	case map[string]interface{}:
		_, ok := h[fmt.Sprint(needle)]
		return ok
	}
	rv := reflect.ValueOf(haystack)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		for i := 0; i < rv.Len(); i++ {
			if equal(rv.Index(i).Interface(), needle) {
				return true
			}
		}
	case reflect.Map:
		return rv.MapIndex(reflect.ValueOf(needle)).IsValid()
	}
	return false
}

// equal compares loosely like expr's ==: numbers by value
func equal(a, b interface{}) bool {
	if fa, ok := number(a); ok {
		fb, ok := number(b)
		return ok && fa == fb
	}
	return reflect.DeepEqual(a, b)
}

func number(v interface{}) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}

// Dict2Items turns a map into a list of {key, value} maps sorted by key
func Dict2Items(value interface{}) ([]interface{}, error) {
	pairs, err := dictPairs(value)
	items := make([]interface{}, len(pairs))
	for i, pair := range pairs {
		items[i] = pair
	}
	return items, err
}

func dictPairs(value interface{}) ([]map[string]interface{}, error) {
	if value == nil {
		return nil, nil
	}
	m, ok := value.(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("dict2items needs a dictionary, got %T", value)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([]map[string]interface{}, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, map[string]interface{}{"key": k, "value": m[k]})
	}
	return pairs, nil
}

func items2dict(value interface{}, keyName, valueName string) (map[string]interface{}, error) {
	items, err := Items(value)
	if err != nil {
		return nil, fmt.Errorf("items2dict: %w", err)
	}
	out := make(map[string]interface{}, len(items))
	for _, item := range items {
		item, err = readEntry(item)
		if err != nil {
			return nil, err
		}
		m, ok := item.(map[string]interface{})
		if !ok {
			return nil, fmt.Errorf("items2dict needs a list of {key, value}, got %T", item)
		}
		key, err := readEntry(m[keyName])
		if err != nil {
			return nil, err
		}
		value, err := readEntry(m[valueName])
		if err != nil {
			return nil, err
		}
		out[fmt.Sprint(key)] = value
	}
	return out, nil
}

// InlineIf splits Jinja's "a if cond else b" at the top level; without else,
// b is ""
func InlineIf(code string) (string, string, string, bool) { return inlineIf(code) }

// inlineIf splits Jinja's "a if cond else b"; without else, b is ""
func inlineIf(code string) (string, string, string, bool) {
	if !strings.Contains(code, "if") {
		return "", "", "", false
	}
	space := func(c byte) bool { return strings.IndexByte(" \t\r\n", c) >= 0 }
	split, end, otherwise := -1, len(code), `""`
	for i := range topLevel(code) {
		if i == 0 || !space(code[i-1]) {
			continue
		}
		if i+2 < len(code) && code[i:i+2] == "if" && space(code[i+2]) {
			split = i
		} else if i+4 < len(code) && code[i:i+4] == "else" && space(code[i+4]) {
			end, otherwise = i, strings.TrimSpace(code[i+4:])
			break
		}
	}
	if split < 0 {
		return "", "", "", false
	}
	return strings.TrimSpace(code[:split]), strings.TrimSpace(code[split+2 : end]), otherwise, true
}

var (
	dictCall   = regexp.MustCompile(`\bdict\s*$`)
	keywordArg = regexp.MustCompile(`^\s*([a-zA-Z_]\w*)\s*=`)
	plainKey   = regexp.MustCompile(`^(?:` + quoted.String() + `|[a-zA-Z_]\w*|[0-9]+(?:\.[0-9]+)?)$`)
)

// Rewrite nested groups before splitting their arguments or entries.
func nestedConcat(code string) string {
	if !strings.ContainsAny(code, "~,{") && !strings.Contains(code, "if") && !strings.Contains(code, "dict") {
		return code
	}
	var b strings.Builder
	last := 0
	var quote byte
	for i := 0; i < len(code); i++ {
		c := code[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '(' || c == '[' || c == '{':
			end := closingBracket(code, i)
			if end < 0 {
				return b.String() + code[last:]
			}
			pieces := splitTop(nestedConcat(code[i+1:end]), ",")
			open, closeBracket := c, code[end]
			prefix := strings.TrimSpace(code[:i])
			call := c == '(' && prefix != "" && isIdentByte(prefix[len(prefix)-1]) && prefix != "in" && !strings.HasSuffix(prefix, " in")
			if c == '(' && !call && len(pieces) > 1 {
				open, closeBracket = '[', ']'
			}
			before := i
			if call {
				if loc := dictCall.FindStringIndex(code[last:i]); loc != nil {
					start := last + loc[0]
					prev := strings.TrimSpace(code[:start])
					if !strings.HasSuffix(prev, ".") && !strings.HasSuffix(prev, "|") && dictArguments(pieces) {
						before = start
						open, closeBracket = '{', '}'
					}
				}
			}
			for k, piece := range pieces {
				if c == '{' {
					pieces[k] = dictEntry(piece)
					continue
				}
				if call {
					if name, value, ok := keywordValue(piece); ok {
						key := name + "="
						if open == '{' {
							key = strconv.Quote(name) + ": "
						}
						pieces[k] = key + bracketPiece(value, true)
						continue
					}
				}
				pieces[k] = bracketPiece(piece, false)
			}
			b.WriteString(code[last:before])
			b.WriteByte(open)
			b.WriteString(strings.Join(pieces, ","))
			b.WriteByte(closeBracket)
			i, last = end, end+1
		}
	}
	b.WriteString(code[last:])
	return b.String()
}

func keywordValue(piece string) (string, string, bool) {
	m := keywordArg.FindStringSubmatch(piece)
	if len(m) != 2 || strings.HasPrefix(piece[len(m[0]):], "=") {
		return "", "", false
	}
	return m[1], piece[len(m[0]):], true
}

func dictArguments(pieces []string) bool {
	for i, piece := range pieces {
		if _, _, ok := keywordValue(piece); !ok {
			return i == len(pieces)-1 && strings.TrimSpace(piece) == ""
		}
	}
	return true
}

func dictEntry(piece string) string {
	for i := range topLevel(piece) {
		if piece[i] == ':' {
			key := strings.TrimSpace(bracketPiece(piece[:i], true))
			if !plainKey.MatchString(key) {
				key = "(" + key + ")"
			}
			return key + ":" + bracketPiece(piece[i+1:], true)
		}
	}
	return piece
}

func bracketPiece(piece string, strict bool) string {
	if value, cond, otherwise, ok := inlineIf(piece); ok {
		return "jinja_truthy(" + bracketPiece(cond, strict) + ") ? (" + bracketPiece(value, strict) + ") : (" + bracketPiece(otherwise, strict) + ")"
	}
	if strict && strings.Contains(piece, "~") {
		return concatPrecedence(piece)
	}
	return concatRun(piece)
}

func concatRun(piece string) string {
	if parts := splitTop(piece, "~"); len(parts) > 1 {
		return "jinja_concat(" + strings.Join(parts, ", ") + ")"
	}
	return piece
}

// In map entries and keyword values, ~ binds between addition and
// multiplication. Lex it as a comma to distinguish signs from subtraction.
func concatPrecedence(piece string) string {
	tokens, err := lexer.Lex(file.NewSource(strings.ReplaceAll(piece, "~", ",")))
	if err != nil {
		return piece
	}
	src := []rune(piece)
	var b strings.Builder
	depth, last := 0, 0
	var prev lexer.Token
	for _, t := range tokens {
		switch {
		case t.Is(lexer.Bracket, "(", "[", "{"):
			depth++
		case t.Is(lexer.Bracket, ")", "]", "}"):
			depth--
		case depth == 0 && !prev.Is(lexer.Operator, ".", "?."):
			afterValue := primaryToken(prev) || prev.Is(lexer.Bracket, ")", "]", "}")
			if t.Is(lexer.Operator, "==", "!=", "<", ">", "<=", ">=", "in", "and", "or") ||
				t.Is(lexer.Operator, "not") && !prev.Is(lexer.Identifier, "is") ||
				afterValue && t.Is(lexer.Operator, "+", "-") {
				b.WriteString(concatRun(string(src[last:t.From])))
				b.WriteString(" " + t.Value + " ")
				last = t.To
			}
		}
		prev = t
	}
	b.WriteString(concatRun(string(src[last:])))
	return b.String()
}

// closingBracket is the index of the bracket that closes the one at open,
// or -1
func closingBracket(code string, open int) int {
	depth := 0
	var quote byte
	for i := open; i < len(code); i++ {
		c := code[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func topLevel(code string) func(func(int) bool) {
	return func(yield func(int) bool) {
		depth := 0
		var quote byte
		for i := 0; i < len(code); i++ {
			c := code[i]
			switch {
			case quote != 0:
				if c == '\\' {
					i++
				} else if c == quote {
					quote = 0
				}
			case c == '"' || c == '\'':
				quote = c
			case c == '(' || c == '[' || c == '{':
				depth++
			case c == ')' || c == ']' || c == '}':
				depth--
			case depth == 0 && !yield(i):
				return
			}
		}
	}
}

// splitTop splits code at sep outside quotes and brackets
func splitTop(code, sep string) []string {
	var parts []string
	start := 0
	for i := range topLevel(code) {
		if strings.HasPrefix(code[i:], sep) {
			parts = append(parts, code[start:i])
			start = i + len(sep)
		}
	}
	return append(parts, code[start:])
}

// jinjaIndex is container[key], or nil when the key or index is missing
func jinjaIndex(container, key interface{}) interface{} {
	v, _ := indexValue(container, key)
	return v
}

func indexValue(container, key interface{}) (interface{}, bool) {
	switch c := container.(type) {
	case map[string]interface{}:
		v, ok := c[fmt.Sprint(key)]
		return v, ok
	case nil:
		return nil, false
	}
	rv := reflect.ValueOf(container)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array, reflect.String:
		i, ok := key.(int)
		if !ok {
			return nil, false
		}
		if i < 0 {
			i += rv.Len()
		}
		if i < 0 || i >= rv.Len() {
			return nil, false
		}
		if rv.Kind() == reflect.String {
			return string(rv.String()[i]), true
		}
		return rv.Index(i).Interface(), true
	case reflect.Map:
		if key == nil || !reflect.TypeOf(key).AssignableTo(rv.Type().Key()) {
			return nil, false
		}
		v := rv.MapIndex(reflect.ValueOf(key))
		if !v.IsValid() {
			return nil, false
		}
		return v.Interface(), true
	}
	return nil, false
}

// jinjaAdd is Jinja's +
func jinjaAdd(a, b interface{}) (interface{}, error) {
	switch x := a.(type) {
	case string:
		if y, ok := b.(string); ok {
			return x + y, nil
		}
	case []interface{}:
		if y, err := Items(b); err == nil {
			return append(append([]interface{}{}, x...), y...), nil
		}
	}
	if ai, ok := asInt(a); ok {
		if bi, ok := asInt(b); ok {
			if sum := ai + bi; (bi >= 0 && sum >= ai) || (bi < 0 && sum < ai) {
				return sum, nil
			}
		}
	}
	if af, ok := number(a); ok {
		if bf, ok := number(b); ok {
			return af + bf, nil
		}
	}
	return nil, fmt.Errorf("cannot add %T and %T", a, b)
}

func asInt(v interface{}) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case int32:
		return int(n), true
	}
	return 0, false
}

// indexPatch sends x[i] with a computed index through jinja_index: strings
// index to characters, negative indexes count from the end, a missing item
// is undefined (nil) instead of an error
type indexPatch struct{ lazy bool }

func (p indexPatch) Visit(node *ast.Node) {
	m, ok := (*node).(*ast.MemberNode)
	if !ok {
		return
	}
	if _, isName := m.Property.(*ast.StringNode); isName && !p.lazy {
		return
	}
	ast.Patch(node, &ast.CallNode{
		Callee:    &ast.IdentifierNode{Value: "jinja_index"},
		Arguments: []ast.Node{m.Node, m.Property},
	})
}
