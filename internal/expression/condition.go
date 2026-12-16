package expression

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

type definitionsKey struct{}

// WithDefinitions records original definition text separately from values.
// The map belongs to this task and never comes from expression variables.
func WithDefinitions(ctx context.Context, sources map[string]interface{}) context.Context {
	if len(sources) == 0 && ctx.Value(definitionsKey{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, definitionsKey{}, sources)
}

// ErrConditionSource distinguishes unsafe syntax from an ordinary evaluation failure.
var ErrConditionSource = errors.New("drop the braces and use a bare expression")

var variableName = regexp.MustCompile(`^[a-zA-Z_]\w*$`)

// HasControlBlock ignores Jinja delimiters inside expression literals.
func HasControlBlock(code string) bool { return indexOutsideQuotes(code, "{%") >= 0 }

// definition follows literal paths and aliases in the original source only.
func definition(ctx context.Context, path string) interface{} {
	sources, _ := ctx.Value(definitionsKey{}).(map[string]interface{})
	seen := map[string]bool{}
	for !seen[path] {
		seen[path] = true
		source, found, _ := LookupPath(path, sources)
		if !found {
			return nil
		}
		text, ok := source.(string)
		if !ok {
			return source
		}
		alias, whole := Unwrap(text)
		if !whole {
			return text
		}
		path = alias
	}
	return nil
}

// DebugName allows indirection only through a plain name in a definition.
func DebugName(ctx context.Context, code string) (string, error) {
	if path, whole := Unwrap(code); whole {
		if name, ok := definition(ctx, path).(string); ok && variableName.MatchString(name) {
			return name, nil
		}
		return "", ErrConditionSource
	}
	if indexOutsideQuotes(code, "{{") >= 0 || HasControlBlock(code) {
		return "", ErrConditionSource
	}
	return code, nil
}

// AssertionList returns the original entries, never the rendered strings.
func AssertionList(ctx context.Context, code string) ([]interface{}, bool) {
	path, whole := Unwrap(code)
	if !whole {
		return nil, false
	}
	list, ok := definition(ctx, path).([]interface{})
	return list, ok
}

// SourceCondition evaluates a single condition. Only source definitions can
// supply an expression indirectly.
func SourceCondition(ctx context.Context, code string, vars map[string]interface{}) (bool, error) {
	if HasControlBlock(code) && RenderTemplate != nil {
		text, err := RenderTemplate(code, vars)
		if err != nil {
			return false, fmt.Errorf("condition %q: %w", code, err)
		}
		return Truthy(strings.TrimSpace(text)), nil
	}
	inner, wrapped := Unwrap(code)
	if !wrapped {
		if indexOutsideQuotes(code, "{{") >= 0 {
			return false, fmt.Errorf("condition %q: %w", code, ErrConditionSource)
		}
		return Condition(code, vars)
	}
	value, err := Eval(inner, vars)
	if err != nil {
		return false, fmt.Errorf("condition %q: %w", code, err)
	}
	if isListValue(value) {
		return false, fmt.Errorf("condition %q: list data cannot supply a condition, %w", code, ErrConditionSource)
	}
	text, isText := value.(string)
	if !isText {
		return Truthy(value), nil
	}
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "yes", "no", "true", "false", "0", "1", "":
		return Truthy(text), nil
	}
	if src, ok := definition(ctx, inner).(string); ok && src == text && indexOutsideQuotes(src, "{{") < 0 && !HasControlBlock(src) {
		return Condition(src, vars)
	}
	return false, fmt.Errorf("condition %q: cannot evaluate data as an expression, %w", code, ErrConditionSource)
}

// WithTaskDefinitions accounts for the task layer and the final -e override.
func WithTaskDefinitions(ctx context.Context, task, extra map[string]interface{}) context.Context {
	sources, _ := ctx.Value(definitionsKey{}).(map[string]interface{})
	if sources == nil {
		sources = map[string]interface{}{}
	}
	for name, v := range task {
		delete(sources, name)
		if _, overridden := extra[name]; !overridden {
			sources[name] = v
		}
	}
	return WithDefinitions(ctx, sources)
}
