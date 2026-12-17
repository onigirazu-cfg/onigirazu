package expression

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

type definitionsKey struct{}

// WithDefinitions records original definition text separately from values.
// The map belongs to this task and never comes from expression variables.
func WithDefinitions(ctx context.Context, sources map[string]interface{}) context.Context {
	return context.WithValue(ctx, definitionsKey{}, sources)
}

// ErrConditionSource distinguishes unsafe syntax from an ordinary evaluation failure.
var ErrConditionSource = errors.New("drop the braces and use a bare expression")

// HasControlBlock ignores Jinja delimiters inside expression literals.
func HasControlBlock(code string) bool { return indexOutsideQuotes(code, "{%") >= 0 }

// definition follows literal paths and aliases in the original source only.
func definition(ctx context.Context, path string) interface{} {
	sources, _ := ctx.Value(definitionsKey{}).(map[string]interface{})
	active := map[string]bool{}
	var follow func(string) any
	follow = func(path string) any {
		keys := literalKeys(path)
		if active[path] || len(keys) == 0 {
			return nil
		}
		active[path] = true
		defer delete(active, path)
		var v any = sources
		for _, key := range keys {
			v, _ = indexValue(v, key)
			if text, ok := v.(string); ok {
				if alias, whole := Unwrap(text); whole {
					v = follow(alias)
				}
			}
		}
		return v
	}
	return follow(path)
}

// DebugName allows indirection only through a path in a definition.
func DebugName(ctx context.Context, code string) (string, error) {
	if path, whole := Unwrap(code); whole {
		if name, ok := definition(ctx, path).(string); ok && debugPath.MatchString(name) {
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
	return sourceCondition(ctx, code, vars, false)
}

// Assertion accepts a computed list of booleans without parsing its data as code.
func Assertion(ctx context.Context, code string, vars map[string]any) (bool, error) {
	return sourceCondition(ctx, code, vars, true)
}

func sourceCondition(ctx context.Context, code string, vars map[string]any, assertion bool) (bool, error) {
	// Strip comments from the source only. Never render and reparse data.
	if strings.Contains(code, "{#") {
		var out strings.Builder
		for {
			start := indexOutsideQuotes(code, "{#")
			if start < 0 {
				break
			}
			before := code[:start]
			comment, rest, ok := strings.Cut(code[start+2:], "#}")
			if !ok {
				return false, fmt.Errorf("missing end of Jinja comment")
			}
			if strings.HasPrefix(comment, "-") {
				before = strings.TrimRight(before, " \t\r\n")
			}
			if strings.HasSuffix(comment, "-") {
				rest = strings.TrimLeft(rest, " \t\r\n")
			}
			out.WriteString(before)
			code = rest
		}
		code = strings.TrimSpace(out.String() + code)
	}
	vars = EvaluationVars(ctx, vars)
	if HasControlBlock(code) {
		return false, fmt.Errorf("condition %q: %w", code, ErrConditionSource)
	}
	inner, wrapped := Unwrap(code)
	if !wrapped {
		if indexOutsideQuotes(code, "{{") >= 0 {
			return false, fmt.Errorf("condition %q: %w", code, ErrConditionSource)
		}
		return Condition(code, vars)
	}
	value, err := Eval(KeepBackslashes(inner), vars)
	if err != nil {
		return false, fmt.Errorf("condition %q: %w", code, err)
	}
	if _, ok := value.(map[string]any); ok {
		return false, fmt.Errorf("condition %q: a mapping cannot supply a condition, %w", code, ErrConditionSource)
	}
	if list, ok := value.([]any); assertion && ok {
		for _, item := range list {
			b, ok := item.(bool)
			if !ok {
				return false, fmt.Errorf("condition %q: expected boolean list data, %w", code, ErrConditionSource)
			}
			if !b {
				return false, nil
			}
		}
		return true, nil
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
		if _, found, known := LookupPath(src, vars); known && !found {
			return false, fmt.Errorf("condition %q: undefined variable %q", code, src)
		}
		return Condition(src, vars)
	}
	return false, fmt.Errorf("condition %q: cannot evaluate data as an expression, %w", code, ErrConditionSource)
}
