package engine

import (
	"context"
	"maps"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
)

// conditionHolds evaluates a when/until/changed_when/failed_when condition
// against the host's variables. A bare expression and one {{ }} block are
// evaluated as expressions.
func (e *ExecutionEngine) conditionHolds(ctx context.Context, condition string, variables map[string]interface{}) (bool, error) {
	condition = strings.TrimSpace(condition)
	if condition == "" {
		return true, nil
	}
	holds, err := expression.SourceCondition(ctx, condition, e.expressionVariables(variables))
	return holds, enrichExpressionError(ctx, condition, variables, err)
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
