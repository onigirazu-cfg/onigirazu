package template

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"
	"time"
	"unicode"

	"github.com/onigirazu-cfg/onigirazu/internal/vault"

	"github.com/onigirazu-cfg/onigirazu/internal/bufferpool"
	"github.com/onigirazu-cfg/onigirazu/internal/cache"
	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/plugins"
	"github.com/onigirazu-cfg/onigirazu/internal/secrets"
)

// Engine provides template rendering capabilities similar to Jinja2
type Engine struct {
	funcMap           template.FuncMap
	pluginManager     *plugins.Manager
	templateCache     *cache.TemplateCache
	secretManager     *secrets.TemplateSecretManager
	secretLookup      func(string, string, string) (string, error)
	expressionFilters map[string]func(...interface{}) (interface{}, error)
}

// NewEngine creates a new template engine
func init() {
	// lookup('template', ...) in expressions renders with this engine
	expression.RenderTemplate = func(text string, vars map[string]interface{}) (string, error) {
		ctx := context.Background()
		return NewEngine().Render(WithFileText(ctx), text, FileVariables(ctx, vars))
	}
}

func NewEngine() *Engine {
	engine := &Engine{
		funcMap: template.FuncMap{
			"default":    defaultFunc,
			"renderSlot": func(mark string) string { return mark },
			"requireDefined": func(v any) (any, error) {
				if v == nil {
					return nil, expression.ErrUndefined
				}
				return v, nil
			},
			"index":     expression.TemplateIndex,
			"operand":   expression.TemplateOperand,
			"receiver":  expression.TemplateReceiver,
			"upper":     strings.ToUpper,
			"lower":     strings.ToLower,
			"title":     toTitle,
			"trim":      strings.TrimSpace,
			"replace":   strings.ReplaceAll,
			"split":     strings.Split,
			"join":      strings.Join,
			"contains":  strings.Contains,
			"hasPrefix": strings.HasPrefix,
			"hasSuffix": strings.HasSuffix,
			"len":       lenFunc,
			"add":       addFunc,
			"sub":       subFunc,
			"mul":       mulFunc,
			"div":       divFunc,
			"mod":       modFunc,
			"eq":        eqFunc,
			"ne":        neFunc,
			"lt":        ltFunc,
			"le":        leFunc,
			"gt":        gtFunc,
			"ge":        geFunc,
			"and":       andFunc,
			"or":        orFunc,
			"not":       notFunc,
			"list":      listFunc,
			"dict":      dictFunc,
			"range":     rangeFunc,
			"toJson":    toJsonFunc,
			"fromJson":  fromJsonFunc,
		},
		// Initialize template cache with 30 minute TTL and max 1000 templates
		templateCache: cache.NewTemplateCache(30*time.Minute, 1000),
	}

	return engine
}

// NewEngineWithPlugins creates a new template engine with plugin support
func NewEngineWithPlugins(pluginManager *plugins.Manager) *Engine {
	engine := NewEngine()
	engine.pluginManager = pluginManager

	// Register built-in filter plugin
	ctx := context.Background()
	builtinFilters := plugins.NewBuiltinFiltersPlugin()
	_ = pluginManager.Register(ctx, builtinFilters)

	// Load custom filter plugins and add them to funcMap
	engine.loadFilterPlugins(ctx)

	return engine
}

// loadFilterPlugins loads all registered filter plugins into the funcMap
func (e *Engine) loadFilterPlugins(ctx context.Context) {
	if e.pluginManager == nil {
		return
	}

	// Get all filter plugins
	filterPlugins := e.pluginManager.List(plugins.PluginTypeFilter)

	for _, plugin := range filterPlugins {
		filterPlugin, ok := plugin.(plugins.FilterPlugin)
		if !ok {
			continue
		}

		// Get all filters from the plugin
		filters := filterPlugin.GetFilters()
		// the built-in plugin duplicates filters expressions already have
		toExpressions := filterPlugin.GetName() != "builtin"

		// Add each filter to funcMap
		for filterName, filterFunc := range filters {
			// Create a closure to capture the filter function
			fn := filterFunc

			call := func(args ...interface{}) (interface{}, error) {
				if len(args) == 0 {
					return fn(nil)
				}
				return fn(args[0], args[1:]...)
			}
			e.funcMap[filterName] = call
			if toExpressions {
				if e.expressionFilters == nil {
					e.expressionFilters = make(map[string]func(...interface{}) (interface{}, error))
				}
				e.expressionFilters[filterName] = call
			}
		}
	}
}

// SetPluginManager sets the plugin manager for the engine
func (e *Engine) SetPluginManager(pluginManager *plugins.Manager) {
	e.pluginManager = pluginManager
	ctx := context.Background()
	e.loadFilterPlugins(ctx)
}

// SetSecretLookup sets the resolver used by this engine's expressions.
func (e *Engine) SetSecretLookup(lookup func(string, string, string) (string, error)) {
	e.secretLookup = lookup
}

// ExpressionVariables returns transient evaluation variables with this engine's resolver.
func (e *Engine) ExpressionVariables(variables map[string]interface{}) map[string]interface{} {
	if e == nil || expression.HasResolver(variables) {
		return variables
	}
	return expression.WithFilters(expression.WithSecretLookup(variables, e.secretLookup), e.expressionFilters)
}

// SetSecretManager sets the secret manager for the engine
func (e *Engine) SetSecretManager(secretManager *secrets.TemplateSecretManager) {
	e.secretManager = secretManager

	// Add secret functions to funcMap
	if secretManager != nil {
		for name, fn := range secretManager.GetTemplateFunctions() {
			e.funcMap[name] = fn
		}
	}
}

// GetSecretManager returns the secret manager
func (e *Engine) GetSecretManager() *secrets.TemplateSecretManager {
	return e.secretManager
}

// Render renders a template string with variables
func (e *Engine) Render(ctx context.Context, templateStr string, variables map[string]interface{}) (string, error) {
	variables = expression.EvaluationVars(ctx, e.ExpressionVariables(variables))
	// no template syntax at all: most arguments; the passes below are
	// regular expressions over the whole text
	if !strings.Contains(templateStr, "{") && !strings.HasPrefix(templateStr, "#jinja2:") {
		return templateStr, nil
	}
	opts := blockOptionsFrom(ctx)
	if strings.HasPrefix(templateStr, "#jinja2:") {
		var err error
		templateStr, opts, err = blockHeader(templateStr, opts)
		if err != nil {
			return "", err
		}
	}
	// Jinja drops one newline at the end of a template, and Ansible then adds
	// what the result lacks of the newlines the template ended with: one lost
	// after a block comes back, and a value ending in a newline gets no second
	source := strings.TrimSuffix(templateStr, "\n")
	source, literals := extractLiterals(source, opts)
	renderer := blockRenderer{Engine: e, blockOptions: opts, literals: literals}
	out, err := renderer.renderBlocks(ctx, source, variables)
	if err != nil {
		return "", err
	}
	if out != "" || renderer.printed && (!opts.trim || hasTopLevelExpression(source)) {
		if missing := endNewlines(templateStr) - endNewlines(out); missing > 0 {
			out += strings.Repeat("\n", missing)
		}
	}
	return out, nil
}

func endNewlines(s string) int { return len(s) - len(strings.TrimRight(s, "\n")) }

// An empty expression still prints a value. Comments and raw blocks have
// already been replaced with placeholders, and skipped branches print nothing.
func hasTopLevelExpression(text string) bool {
	depth := 0
	for i := 0; i+1 < len(text); {
		if text[i] != '{' || (text[i+1] != '{' && text[i+1] != '%') {
			i++
			continue
		}
		statement := text[i+1] == '%'
		if !statement && depth == 0 {
			return true
		}
		end := exprBlockEnd(text, i+2)
		if end < 0 {
			break
		}
		if statement {
			fields := strings.Fields(strings.Trim(text[i+2:end-2], "+-"))
			if len(fields) > 0 {
				switch fields[0] {
				case "if", "for":
					depth++
				case "endif", "endfor":
					depth--
				}
			}
		}
		i = end
	}
	return false
}

// Loop bodies share the source literals and record whether a selected
// expression printed a value, even an empty string.
type blockRenderer struct {
	*Engine
	blockOptions
	literals []string
	printed  bool
}

func (e *blockRenderer) renderBlocks(ctx context.Context, templateStr string, variables map[string]interface{}) (string, error) {
	// lstrip_blocks: spaces and tabs before a block tag at the start of a
	// line go; {%+ keeps them
	if e.lstrip {
		templateStr = leadingBlockSpace.ReplaceAllString(templateStr, "$1")
	}
	templateStr = strings.ReplaceAll(templateStr, "{%+", "{%")
	// Jinja whitespace control: {%- / {{- strip before, -%} / -}} after
	templateStr = trimBefore.ReplaceAllString(templateStr, "$1")
	templateStr = trimAfter.ReplaceAllString(templateStr, "$1")
	templateStr, variables, err := selectBlocks(templateStr, variables, e.trim)
	if err != nil {
		return "", err
	}
	templateStr, loops, err := e.expandLoops(ctx, templateStr, variables)
	if err != nil {
		return "", err
	}
	// trim_blocks (on by default, as in Ansible's template module): no
	// newline after a block tag
	if e.trim {
		templateStr = blockTagNewline.ReplaceAllString(templateStr, "$1")
	}
	e.printed = e.printed || strings.Contains(templateStr, "{{")
	templateStr, values, exprErr := evalBlocks(ctx, templateStr, variables)
	var failure *expression.EntryError
	if errors.As(exprErr, &failure) {
		return "", exprErr
	}
	if !strings.Contains(templateStr, "{{") && !strings.Contains(templateStr, "{%") {
		return insertValues(templateStr, values, loops, e.literals), nil
	}

	// Convert Jinja2-style syntax to Go template syntax
	converted, err := e.convertJinja2Syntax(templateStr)
	if err != nil {
		return "", fmt.Errorf("failed to convert template syntax: %w", err)
	}

	// Turn source markers into actions before Go emits any bytes. Bind
	// their values only on the execution copy, never in the shared cache.
	mixed := len(values)+len(loops)+len(e.literals) > 0
	if mixed {
		converted = valueMarker.ReplaceAllStringFunc(converted, func(mark string) string {
			return "{{renderSlot " + strconv.Quote(mark) + "}}"
		})
	}
	// Get or parse template from cache
	tmpl, cached := e.templateCache.Get(ctx, converted)
	if !cached {
		tmpl, err = template.New("template").Funcs(e.funcMap).Parse(converted)
		if err != nil {
			if exprErr != nil {
				return "", exprErr
			}
			return "", fmt.Errorf("failed to parse template: %w", err)
		}
		// Publish only fully rewritten trees. Each execution supplies its own root.
		for _, t := range tmpl.Templates() {
			t.Tree = t.Tree.Copy()
			indexFields(t.Root)
		}
		_ = e.templateCache.Set(ctx, converted, tmpl)
	}

	if mixed {
		tmpl, err = tmpl.Clone()
		if err != nil {
			return "", err
		}
		tmpl.Funcs(template.FuncMap{"renderSlot": func(mark string) string {
			return insertValues(mark, values, loops, e.literals)
		}})
	}

	// Execute template using pooled buffer
	buf := bufferpool.GetBytesBuffer()
	defer bufferpool.PutBytesBuffer(buf)

	if err := tmpl.Execute(buf, expression.TemplateRoot{Vars: variables}); err != nil {
		if errors.As(err, &failure) {
			return "", err
		}
		if exprErr != nil {
			return "", exprErr
		}
		if errors.Is(err, expression.ErrUndefined) {
			return "", fmt.Errorf("%w in %q", expression.ErrUndefined, templateStr)
		}
		return "", fmt.Errorf("failed to execute template: %w", err)
	}

	return buf.String(), nil
}

// Keep offsets into the original source while hiding delimiters inside
// expressions and quoted statement arguments from the control-tag regexes.
func controlText(text string) string {
	if !strings.Contains(text, "{%") {
		return text
	}
	masked := []byte(text)
	for i := 0; i+1 < len(text); i++ {
		if text[i] != '{' || (text[i+1] != '{' && text[i+1] != '%') {
			continue
		}
		end := exprBlockEnd(text, i+2)
		if end < 0 {
			break
		}
		for j := i + 2; j < end-2; j++ {
			if masked[j] == '{' && text[j+1] == '%' || masked[j] == '}' && text[j-1] == '%' {
				masked[j] = ' '
			}
		}
		i = end - 1
	}
	return string(masked)
}

var (
	trimBefore = regexp.MustCompile(`\s*(\{[%{])-`)
	trimAfter  = regexp.MustCompile(`-([%}]\})\s*`)
)

var (
	blockTagNewline   = regexp.MustCompile(`(\{%[^%]*%\})\n`)
	leadingBlockSpace = regexp.MustCompile(`(?m)^[ \t]+(\{%[^+])`)
)

type blockOptionsKey struct{}

type blockOptions struct{ trim, lstrip bool }

// WithBlockOptions sets trim_blocks and lstrip_blocks for Render
func WithBlockOptions(ctx context.Context, trim, lstrip bool) context.Context {
	return context.WithValue(ctx, blockOptionsKey{}, blockOptions{trim: trim, lstrip: lstrip})
}

func blockOptionsFrom(ctx context.Context) blockOptions {
	if opts, ok := ctx.Value(blockOptionsKey{}).(blockOptions); ok {
		return opts
	}
	return blockOptions{trim: true}
}

// replaceExprBlocks calls fn for every {{ }} block of text and puts in what
// it returns. Quoted strings and braces inside a block do not end it, so
// {{ '{{' }} and {{ {'a': {'b': 1}} }} are one block each.
func replaceExprBlocks(text string, fn func(block string) string) string {
	var b strings.Builder
	for {
		start := strings.Index(text, "{{")
		if start < 0 {
			b.WriteString(text)
			return b.String()
		}
		end := exprBlockEnd(text, start+2)
		if end < 0 {
			b.WriteString(text)
			return b.String()
		}
		b.WriteString(text[:start])
		b.WriteString(fn(text[start:end]))
		text = text[end:]
	}
}

// exprBlockEnd is the index just past the }} or %} that closes a block whose
// content starts at from, or -1
func exprBlockEnd(text string, from int) int {
	depth := 0
	var quote byte
	for i := from; i < len(text); i++ {
		c := text[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '{':
			depth++
		case c == '}' && depth > 0:
			depth--
		case (c == '}' && text[from-1] == '{' || c == '%' && text[from-1] == '%') && i+1 < len(text) && text[i+1] == '}':
			return i + 2
		}
	}
	return -1
}

// Route .a.b through the same runtime lookup as index . "a" "b".
// Only executed branches read their entries, even inside a range or with.
func indexFields(node parse.Node) {
	switch n := node.(type) {
	case *parse.ListNode:
		if n != nil {
			for _, child := range n.Nodes {
				indexFields(child)
			}
		}
	case *parse.IfNode:
		indexFields(&n.BranchNode)
	case *parse.RangeNode:
		indexFields(&n.BranchNode)
	case *parse.WithNode:
		indexFields(&n.BranchNode)
	case *parse.BranchNode:
		indexFields(n.Pipe)
		indexFields(n.List)
		indexFields(n.ElseList)
	case *parse.ActionNode:
		indexFields(n.Pipe)
		// Check only printed values, before Go turns nil into "<no value>".
		// Literal text and assignments must pass through unchanged.
		if len(n.Pipe.Decl) == 0 {
			n.Pipe.Cmds = append(n.Pipe.Cmds, &parse.CommandNode{
				NodeType: parse.NodeCommand, Pos: n.Pos,
				Args: []parse.Node{parse.NewIdentifier("requireDefined").SetPos(n.Pos)},
			})
		}
	case *parse.ChainNode:
		indexFields(n.Node)
	case *parse.TemplateNode:
		if n.Pipe != nil {
			indexFields(n.Pipe)
		}
	case *parse.PipeNode:
		for _, cmd := range n.Cmds {
			id, _ := cmd.Args[0].(*parse.IdentifierNode)
			for i := len(cmd.Args) - 1; i >= 0; i-- {
				arg := cmd.Args[i]
				base := arg
				var fields []string
				switch x := arg.(type) {
				case *parse.FieldNode:
					base, fields = &parse.DotNode{NodeType: parse.NodeDot}, x.Ident
				case *parse.VariableNode:
					if x.Ident[0] != "$" {
						continue
					}
					fields, x.Ident = x.Ident[1:], x.Ident[:1]
				case *parse.DotNode:
				default:
					indexFields(arg)
					continue
				}
				path := []parse.Node{base}
				for _, key := range fields {
					path = append(path, &parse.StringNode{NodeType: parse.NodeString, Text: key, Quoted: strconv.Quote(key)})
				}
				if i == 1 && id != nil && id.Ident == "index" {
					cmd.Args = slices.Replace(cmd.Args, i, i+1, path...)
					continue
				}
				// With no keys, index unwraps a bare dot or dollar.
				fn := "index"
				if i > 0 && id != nil && (id.Ident == "len" || id.Ident == "index") {
					fn = "operand"
				} else if slices.ContainsFunc(fields, ast.IsExported) {
					fn = "receiver"
				}
				args := append([]parse.Node{parse.NewIdentifier(fn).SetPos(arg.Position())}, path...)
				cmd.Args[i] = &parse.PipeNode{NodeType: parse.NodePipe, Pos: arg.Position(), Cmds: []*parse.CommandNode{{NodeType: parse.NodeCommand, Args: args}}}
				if fn == "receiver" {
					cmd.Args[i] = &parse.ChainNode{NodeType: parse.NodeChain, Pos: arg.Position(), Node: cmd.Args[i], Field: fields}
				}
			}
		}
	}
}

// evalBlocks evaluates {{ }} blocks as Jinja expressions (comparisons,
// filters, nested attributes) and swaps them for placeholders, so their
// output is never parsed as a template. Blocks the evaluator cannot handle,
// such as Go template syntax ({{ .var }}, {{ add .a 1 }}) or undefined
// names, stay for the Go template path. For loops are expanded before this.
func evalBlocks(ctx context.Context, text string, variables map[string]interface{}) (string, []string, error) {
	if !strings.Contains(text, "{{") && !strings.Contains(text, "{%") {
		return text, nil, nil
	}
	var firstErr error
	var values []string
	out := replaceExprBlocks(text, func(block string) string {
		inner := strings.TrimSpace(block[2 : len(block)-2])
		if inner == "" || expression.GoSyntax(inner) || ((inner == "end" || inner == "else") && !expression.HasVariable(variables, inner)) {
			return block
		}
		// A top-level inline if is decided here, once, so a None branch can
		// be told from an undefined one without evaluating the condition again.
		if ctx.Value(fileTextKey{}) == nil {
			inner = expression.KeepBackslashes(inner)
		}
		chosen, err := chooseBranch(inner, variables)
		var value interface{}
		if err == nil {
			value, err = expression.Eval(chosen, variables)
		}
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("%s: %w", inner, err)
		}
		if err == nil && value == nil && definedNone(chosen, variables) {
			// Ansible prints a defined None as nothing
			values = append(values, "")
			return fmt.Sprintf("\x00%d\x00", len(values)-1)
		}
		if err != nil || value == nil {
			return block
		}
		values = append(values, formatValue(value))
		return fmt.Sprintf("\x00%d\x00", len(values)-1)
	})
	return out, values, firstErr
}

// chooseBranch returns the branch a top-level "a if cond else b" selects,
// evaluating cond exactly once; any other expression is returned unchanged.
// Outer parentheses around the whole expression are dropped first.
func chooseBranch(expr string, variables map[string]interface{}) (string, error) {
	stripped := strings.TrimSpace(expr)
	for {
		inner, ok := wrappedInParens(stripped)
		if !ok {
			break
		}
		stripped = strings.TrimSpace(inner)
	}
	then, cond, otherwise, ok := expression.InlineIf(stripped)
	if !ok {
		return expr, nil
	}
	holds, err := expression.Condition(cond, variables)
	if err != nil {
		return "", err
	}
	if holds {
		return chooseBranch(strings.TrimSpace(then), variables)
	}
	return chooseBranch(strings.TrimSpace(otherwise), variables)
}

// definedNone reports whether expr is None itself or a variable that exists
// and holds None, as opposed to an undefined name, which stays an error
func definedNone(expr string, variables map[string]interface{}) bool {
	expr = strings.TrimSpace(expr)
	if inner, ok := wrappedInParens(expr); ok {
		return definedNone(inner, variables)
	}
	if expr == "None" || expr == "none" || expr == "null" {
		return true
	}
	v, found, _ := expression.LookupPath(expr, variables)
	return found && v == nil
}

// wrappedInParens returns the inside of "( ... )" when the outer pair
// encloses the whole expression, not "(a) if (b)"
func wrappedInParens(expr string) (string, bool) {
	if len(expr) < 2 || expr[0] != '(' || expr[len(expr)-1] != ')' {
		return "", false
	}
	depth, quote := 0, byte(0)
	for i := 0; i < len(expr); i++ {
		c := expr[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 && i != len(expr)-1 {
				return "", false
			}
		}
	}
	return expr[1 : len(expr)-1], depth == 0
}

// Replace in one pass so inserted bytes are never scanned for markers.
var valueMarker = regexp.MustCompile("\x00[0-9]+\x00|\x01[0-9]+\x01|\x02[0-9]+\x02")

func insertValues(text string, values, loops, literals []string) string {
	if len(values)+len(loops)+len(literals) == 0 {
		return text
	}
	return valueMarker.ReplaceAllStringFunc(text, func(mark string) string {
		group := [3][]string{values, loops, literals}[mark[0]]
		i, err := strconv.Atoi(mark[1 : len(mark)-1])
		if err != nil || i >= len(group) {
			return mark
		}
		return group[i]
	})
}

// formatValue prints scalars as Go does and lists and maps as JSON
func formatValue(value interface{}) string {
	return expression.PyStr(value)
}

// RenderFile renders a template file with variables
func (e *Engine) RenderFile(ctx context.Context, filePath string, variables map[string]interface{}) (string, error) {
	content, err := os.ReadFile(filePath) // #nosec G304 -- filePath is validated by security validator
	if err != nil {
		return "", fmt.Errorf("failed to read template file %s: %w", filePath, err)
	}
	if vault.IsEncrypted(content) {
		if content, err = vault.Open(content); err != nil {
			return "", fmt.Errorf("%s: %w", filePath, err)
		}
	}

	return e.Render(WithFileText(ctx), string(content), FileVariables(ctx, variables))
}

// FileVariables supplies the same header to template files and lookups.
func FileVariables(ctx context.Context, vars map[string]any) map[string]any {
	_, bound := expression.Scope(ctx)["ansible_managed"]
	if bound || expression.HasVariable(vars, "ansible_managed") {
		return vars
	}
	out := make(map[string]any, len(vars))
	maps.Copy(out, vars)
	out["ansible_managed"] = "Ansible managed"
	return out
}

// ValidateTemplate validates template syntax
func (e *Engine) ValidateTemplate(templateStr string) error {
	templateStr, _ = extractLiterals(templateStr, blockOptions{trim: true})
	converted, err := e.convertJinja2Syntax(templateStr)
	if err != nil {
		return fmt.Errorf("failed to convert template syntax: %w", err)
	}

	_, err = template.New("validation").Funcs(e.funcMap).Parse(converted)
	if err != nil {
		return fmt.Errorf("invalid template syntax: %w", err)
	}

	return nil
}

// RenderTaskArgs renders template variables in task arguments
func (e *Engine) RenderTaskArgs(ctx context.Context, args map[string]interface{}, variables map[string]interface{}) (map[string]interface{}, error) {
	variables = expression.EvaluationVars(ctx, e.ExpressionVariables(variables))
	value, err := e.renderValue(ctx, args, variables)
	result, _ := value.(map[string]any)
	return result, err
}

func (e *Engine) renderValue(ctx context.Context, value any, variables map[string]any) (any, error) {
	switch v := value.(type) {
	case string:
		if x, err := expression.WholeValue(v, variables); x != nil {
			return expression.Finalize(x)
		} else if errors.As(err, new(*expression.EntryError)) {
			return nil, err
		}
		return e.Render(ctx, v, variables)
	case map[string]interface{}:
		result := make(map[string]interface{})
		for _, k := range slices.Sorted(maps.Keys(v)) {
			renderedVal, err := e.renderValue(ctx, v[k], variables)
			if err != nil {
				return nil, fmt.Errorf("failed to render arg %s: %w", k, err)
			}
			// omit drops the key, in nested options too
			if renderedVal == expression.Omit {
				continue
			}
			result[k] = renderedVal
		}
		return result, nil
	case []interface{}:
		result := make([]interface{}, 0, len(v))
		for _, val := range v {
			renderedVal, err := e.renderValue(ctx, val, variables)
			if err != nil {
				return nil, err
			}
			if renderedVal == expression.Omit {
				continue
			}
			result = append(result, renderedVal)
		}
		return result, nil
	default:
		return value, nil
	}
}

// convertJinja2Syntax converts Jinja2-style syntax to Go template syntax
func (e *Engine) convertJinja2Syntax(input string) (string, error) {
	// First, handle arithmetic and comparison expressions: {{ var + 1 }}, {{ var - 2 }}, etc.
	exprRegex := regexp.MustCompile(`\{\{\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*([\+\-\*/%]|==|!=|<=|>=|<|>)\s*([^\}]+)\}\}`)
	result := exprRegex.ReplaceAllStringFunc(input, func(match string) string {
		// Extract expression parts
		matches := exprRegex.FindStringSubmatch(match)
		if len(matches) >= 4 {
			varName := strings.TrimSpace(matches[1])
			operator := strings.TrimSpace(matches[2])
			operand := strings.TrimSpace(matches[3])

			// Map operators to function names
			opMap := map[string]string{
				"+":  "add",
				"-":  "sub",
				"*":  "mul",
				"/":  "div",
				"%":  "mod",
				"==": "eq",
				"!=": "ne",
				"<":  "lt",
				"<=": "le",
				">":  "gt",
				">=": "ge",
			}

			funcName := opMap[operator]
			if funcName == "" {
				return match
			}

			// Check if operand is a number or variable
			operandPrefix := "."
			if _, err := strconv.Atoi(operand); err == nil {
				operandPrefix = ""
			}

			return "{{ " + funcName + " ." + varName + " " + operandPrefix + operand + " }}"
		}
		return match
	})

	control := regexp.MustCompile(`\{\{-?\s*(if|with|range|block|define)\s`).MatchString(result)
	// Convert {{ variable }} to {{ .variable }}
	varRegex := regexp.MustCompile(`\{\{\s*([a-zA-Z_][a-zA-Z0-9_]*(?:\.[a-zA-Z_][a-zA-Z0-9_]*)*)\s*\}\}`)
	result = varRegex.ReplaceAllStringFunc(result, func(match string) string {
		// Extract variable name
		varName := strings.Trim(match, "{} ")

		// Preserve Go control actions for the fallback parser.
		if varName == "end" || (varName == "else" && control) {
			return match
		}

		// Add dot prefix for variable access
		return "{{ ." + varName + " }}"
	})

	// Convert {% if condition %} to {{ if condition }}
	ifRegex := regexp.MustCompile(`\{%\s*if\s+(.+?)\s*%\}`)
	result = ifRegex.ReplaceAllString(result, "{{ if $1 }}")

	// Convert {% else %} to {{ else }}
	result = strings.ReplaceAll(result, "{% else %}", "{{ else }}")

	// Convert {% elif condition %} to {{ else if condition }}
	elifRegex := regexp.MustCompile(`\{%\s*elif\s+(.+?)\s*%\}`)
	result = elifRegex.ReplaceAllString(result, "{{ else if $1 }}")

	// Convert {% endif %} to {{ end }}
	result = strings.ReplaceAll(result, "{% endif %}", "{{ end }}")

	// Convert {% for item in items %} to {{ range .items }}
	forRegex := regexp.MustCompile(`\{%\s*for\s+(\w+)\s+in\s+(\w+)\s*%\}`)
	result = forRegex.ReplaceAllString(result, "{{ range .$2 }}")

	// Convert {% endfor %} to {{ end }}
	result = strings.ReplaceAll(result, "{% endfor %}", "{{ end }}")

	return result, nil
}

// Template function implementations

func defaultFunc(value, defaultValue interface{}) interface{} {
	if value == nil || value == "" {
		return defaultValue
	}
	return value
}

// toTitle converts string to title case (first letter of each word capitalized)
func toTitle(s string) string {
	if s == "" {
		return s
	}

	words := strings.Fields(s)
	for i, word := range words {
		if len(word) > 0 {
			runes := []rune(word)
			runes[0] = unicode.ToUpper(runes[0])
			words[i] = string(runes)
		}
	}
	return strings.Join(words, " ")
}

func lenFunc(value interface{}) int {
	switch v := value.(type) {
	case string:
		return len(v)
	case []interface{}:
		return len(v)
	case map[string]interface{}:
		return len(v)
	default:
		return 0
	}
}

func addFunc(a, b interface{}) interface{} {
	switch va := a.(type) {
	case int:
		if vb, ok := b.(int); ok {
			return va + vb
		}
	case float64:
		if vb, ok := b.(float64); ok {
			return va + vb
		}
	case string:
		if vb, ok := b.(string); ok {
			return va + vb
		}
	}
	return nil
}

func subFunc(a, b interface{}) interface{} {
	switch va := a.(type) {
	case int:
		if vb, ok := b.(int); ok {
			return va - vb
		}
	case float64:
		if vb, ok := b.(float64); ok {
			return va - vb
		}
	}
	return nil
}

func mulFunc(a, b interface{}) interface{} {
	switch va := a.(type) {
	case int:
		if vb, ok := b.(int); ok {
			return va * vb
		}
	case float64:
		if vb, ok := b.(float64); ok {
			return va * vb
		}
	}
	return nil
}

func divFunc(a, b interface{}) interface{} {
	switch va := a.(type) {
	case int:
		if vb, ok := b.(int); ok && vb != 0 {
			return va / vb
		}
	case float64:
		if vb, ok := b.(float64); ok && vb != 0 {
			return va / vb
		}
	}
	return nil
}

func modFunc(a, b interface{}) interface{} {
	switch va := a.(type) {
	case int:
		if vb, ok := b.(int); ok && vb != 0 {
			return va % vb
		}
	}
	return nil
}

func eqFunc(a, b interface{}) bool {
	return a == b
}

func neFunc(a, b interface{}) bool {
	return a != b
}

func ltFunc(a, b interface{}) bool {
	switch va := a.(type) {
	case int:
		if vb, ok := b.(int); ok {
			return va < vb
		}
	case float64:
		if vb, ok := b.(float64); ok {
			return va < vb
		}
	case string:
		if vb, ok := b.(string); ok {
			return va < vb
		}
	}
	return false
}

func leFunc(a, b interface{}) bool {
	return ltFunc(a, b) || eqFunc(a, b)
}

func gtFunc(a, b interface{}) bool {
	return !leFunc(a, b)
}

func geFunc(a, b interface{}) bool {
	return !ltFunc(a, b)
}

func andFunc(a, b interface{}) bool {
	return toBool(a) && toBool(b)
}

func orFunc(a, b interface{}) bool {
	return toBool(a) || toBool(b)
}

func notFunc(a interface{}) bool {
	return !toBool(a)
}

func toBool(value interface{}) bool {
	switch v := value.(type) {
	case bool:
		return v
	case int:
		return v != 0
	case float64:
		return v != 0
	case string:
		return v != ""
	case nil:
		return false
	default:
		return true
	}
}

func listFunc(items ...interface{}) []interface{} {
	return items
}

func dictFunc(pairs ...interface{}) map[string]interface{} {
	result := make(map[string]interface{})
	for i := 0; i < len(pairs)-1; i += 2 {
		if key, ok := pairs[i].(string); ok {
			result[key] = pairs[i+1]
		}
	}
	return result
}

func rangeFunc(start, end int) []int {
	result := make([]int, 0, end-start)
	for i := start; i < end; i++ {
		result = append(result, i)
	}
	return result
}

func toJsonFunc(value interface{}) string {
	// This would need proper JSON marshaling
	return fmt.Sprintf("%v", value)
}

func fromJsonFunc(jsonStr string) interface{} {
	// This would need proper JSON unmarshaling
	return jsonStr
}

// GetCacheStats returns template cache statistics
func (e *Engine) GetCacheStats() cache.TemplateCacheStats {
	return e.templateCache.Stats()
}

// ClearCache clears the template cache
func (e *Engine) ClearCache(ctx context.Context) error {
	return e.templateCache.Clear(ctx)
}

// Close closes the template engine and cleans up resources
func (e *Engine) Close() error {
	if e.templateCache != nil {
		return e.templateCache.Close()
	}
	return nil
}
