package engine

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
)

// conditionHolds evaluates a when/until/changed_when/failed_when condition
// against the host's variables. A bare expression and one {{ }} block are
// evaluated as expressions; control blocks are rendered as templates
// and the result read as a boolean.
func (e *ExecutionEngine) conditionHolds(ctx context.Context, condition string, variables map[string]interface{}) (bool, error) {
	condition = strings.TrimSpace(condition)
	if condition == "" {
		return true, nil
	}
	if !expression.HasControlBlock(condition) {
		holds, err := expression.SourceCondition(ctx, condition, e.expressionVariables(variables))
		return holds, enrichExpressionError(ctx, condition, variables, err)
	}
	rendered, err := e.renderEvaluation(ctx, condition, variables)
	if err != nil {
		return false, fmt.Errorf("condition %q: %w", condition, err)
	}
	return expression.Truthy(strings.TrimSpace(rendered)), nil
}

// expressionVariables adds per-run services to a transient evaluation map.
func (e *ExecutionEngine) expressionVariables(vars map[string]interface{}) map[string]interface{} {
	if engine, ok := e.templateEngine.(interface {
		ExpressionVariables(map[string]interface{}) map[string]interface{}
	}); ok {
		return engine.ExpressionVariables(vars)
	}
	return maps.Clone(vars)
}
