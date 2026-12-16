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
func WithDefinitions(ctx context.Context, sources map[string]string) context.Context {
	if len(sources) == 0 && ctx.Value(definitionsKey{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, definitionsKey{}, sources)
}

// ErrConditionSource distinguishes unsafe syntax from an ordinary evaluation failure.
var ErrConditionSource = errors.New("drop the braces and use a bare expression")

var variableName = regexp.MustCompile(`^[a-zA-Z_]\w*$`)

// SourceCondition follows only direct aliases of a source definition. A
// computed string, even one equal to a definition, is never program text.
func SourceCondition(ctx context.Context, code string, vars map[string]interface{}) (bool, error) {
	if strings.Contains(code, "{%") && RenderTemplate != nil {
		text, err := RenderTemplate(code, vars)
		if err != nil {
			return false, fmt.Errorf("condition %q: %w", code, err)
		}
		return Truthy(strings.TrimSpace(text)), nil
	}
	inner, wrapped := Unwrap(code)
	if !wrapped {
		if strings.Contains(code, "{{") {
			return false, fmt.Errorf("condition %q: %w", code, ErrConditionSource)
		}
		return Condition(code, vars)
	}
	value, err := Eval(inner, vars)
	if err != nil {
		return false, fmt.Errorf("condition %q: %w", code, err)
	}
	text, isText := value.(string)
	if !isText {
		return Truthy(value), nil
	}
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "yes", "no", "true", "false", "0", "1", "":
		return Truthy(text), nil
	}
	sources, _ := ctx.Value(definitionsKey{}).(map[string]string)
	for depth := 0; depth < len(sources) && variableName.MatchString(inner); depth++ {
		src, ok := sources[inner]
		if !ok {
			break
		}
		if alias, whole := Unwrap(src); whole {
			inner = alias
			continue
		}
		if src == text && !strings.Contains(src, "{{") && !strings.Contains(src, "{%") {
			return Condition(src, vars)
		}
		break
	}
	return false, fmt.Errorf("condition %q: cannot evaluate data as an expression, %w", code, ErrConditionSource)
}

// WithTaskDefinitions accounts for the task layer and the final -e override.
func WithTaskDefinitions(ctx context.Context, task, extra map[string]interface{}) context.Context {
	sources, _ := ctx.Value(definitionsKey{}).(map[string]string)
	if sources == nil {
		sources = map[string]string{}
	}
	for name, v := range task {
		delete(sources, name)
		if _, overridden := extra[name]; !overridden {
			if text, ok := v.(string); ok {
				sources[name] = text
			}
		}
	}
	return WithDefinitions(ctx, sources)
}
