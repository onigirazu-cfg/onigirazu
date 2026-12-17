package engine

import (
	"context"
	"fmt"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
)

func inheritEnvironment(outer, inner any) any {
	if outer == nil {
		return inner
	}
	if inner == nil {
		return outer
	}
	// A dynamic key or omit can change which outer values survive.
	a, outerMap := outer.(map[string]any)
	b, innerMap := inner.(map[string]any)
	if outerMap && innerMap {
		for _, layer := range []map[string]any{a, b} {
			for k, v := range layer {
				if hasTemplate(k) || hasTemplate(v) {
					return []any{outer, inner}
				}
			}
		}
		return mergeMaps(a, b)
	}
	return []any{outer, inner}
}

// Only keys written in the task definition are templates. A whole
// expression can return host data, including literal template syntax.
func (e *ExecutionEngine) resolveEnvironment(ctx context.Context, source any, vars map[string]any) (map[string]any, error) {
	e.mutex.RLock()
	play := e.playEnvironment
	e.mutex.RUnlock()
	if play == nil && source == nil {
		return nil, nil
	}
	out := map[string]any{}
	var add func(any) error
	add = func(raw any) error {
		switch v := raw.(type) {
		case nil:
			return nil
		case []any:
			for _, item := range v {
				if err := add(item); err != nil {
					return err
				}
			}
			return nil
		case map[string]any:
			keyed := make(map[string]any, len(v))
			for k, x := range v {
				key, err := e.renderEvaluation(ctx, k, vars)
				if err != nil {
					return err
				}
				keyed[key] = x
			}
			raw = keyed
		}
		rendered, err := e.renderEvaluationArgs(ctx, map[string]any{"environment": raw}, vars)
		if err != nil {
			return err
		}
		switch values := rendered["environment"].(type) {
		case map[string]any:
			for k, x := range values {
				if x != expression.Omit {
					out[k] = expression.PyStr(x)
				}
			}
		case map[string]string:
			for k, x := range values {
				if x != expression.Omit {
					out[k] = x
				}
			}
		default:
			e.logger.Warn("environment must be a mapping, ignoring non-mapping value")
		}
		return nil
	}
	if err := add([]any{play, source}); err != nil {
		return nil, fmt.Errorf("environment: %w", err)
	}
	return out, nil
}
