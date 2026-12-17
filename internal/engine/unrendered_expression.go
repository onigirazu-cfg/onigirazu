package engine

import (
	"context"
	"fmt"
	"regexp"
)

// Keep rendering failures local to the host/task evaluation, including the
// result conditions evaluated after the module has run.
type unrenderedKey struct{}

var safeUnrenderedUse = regexp.MustCompile(`^\s*(?:is\s+(?:not\s+)?(?:defined|undefined)\b|\|\s*(?:ansible\.(?:builtin|legacy)\.)?(?:default|d)\s*\()`)
var expressionToken = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|(?:[.|]|\bis\s+(?:not\s+)?)\s*\w+|\b\w+\b`)
var evaluationTemplate = regexp.MustCompile(`(?s)\{\{(.*?)\}\}|\{%(.*?)%\}`)

// Snapshot diagnostics for callers inspecting source without running it.
// Live tasks get the original error directly from the requested cell.
func checkUnrenderedExpression(ctx context.Context, code string, vars map[string]any) error {
	bad, _ := ctx.Value(unrenderedKey{}).(map[string]unrenderedVar)
	for _, pos := range expressionToken.FindAllStringIndex(code, -1) {
		name := code[pos[0]:pos[1]]
		if u, ok := bad[name]; ok && !safeUnrenderedUse.MatchString(code[pos[1]:]) {
			if _, present := vars[name]; !present {
				return fmt.Errorf("variable %q: %w", name, u.err)
			}
		}
	}
	return nil
}

func checkUnrenderedTemplates(ctx context.Context, text string, vars map[string]any) error {
	for _, m := range evaluationTemplate.FindAllStringSubmatch(text, -1) {
		if err := checkUnrenderedExpression(ctx, m[1]+m[2], vars); err != nil {
			return err
		}
	}
	return nil
}

func (e *ExecutionEngine) renderEvaluation(ctx context.Context, text string, vars map[string]any) (string, error) {
	return e.templateEngine.Render(ctx, text, vars)
}

func (e *ExecutionEngine) renderEvaluationArgs(ctx context.Context, args, vars map[string]any) (map[string]any, error) {
	return e.templateEngine.RenderTaskArgs(ctx, args, vars)
}
