package modules

import (
	"context"
	"maps"

	"github.com/onigirazu-cfg/onigirazu/internal/interfaces"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func expressionArgument(module string) string {
	switch types.ShortModuleName(module) {
	case "assert":
		return "that"
	case "debug":
		return "var"
	}
	return ""
}

// RenderAction resolves a mapping's selector before interpreting literal
// argument source. A rendered action line is already data and runs once.
func RenderAction(ctx context.Context, t interfaces.TemplateEngine, task *types.Task, vars map[string]any) (*types.Task, error) {
	if task.Module == types.DynamicAction {
		copyTask := *task
		if _, line := task.Args["_action"]; line {
			args, err := t.RenderTaskArgs(ctx, task.Args, vars)
			if err != nil {
				return nil, err
			}
			copyTask.Args = args
			return resolveDynamicAction(&copyTask)
		}
		selector, err := t.RenderTaskArgs(ctx, map[string]any{"_module": task.Args["_module"]}, vars)
		if err != nil {
			return nil, err
		}
		copyTask.Args = maps.Clone(task.Args)
		copyTask.Args["_module"] = selector["_module"]
		task, err = resolveDynamicAction(&copyTask)
		if err != nil {
			return nil, err
		}
	}
	args, err := RenderArguments(ctx, t, task, vars)
	if err != nil {
		return nil, err
	}
	rendered := *task
	rendered.Args = args
	return &rendered, nil
}

// RenderArguments leaves expression arguments in source form for the module.
func RenderArguments(ctx context.Context, t interfaces.TemplateEngine, task *types.Task, vars map[string]interface{}) (map[string]interface{}, error) {
	key := expressionArgument(task.Module)
	source, ok := task.Args[key]
	if key == "" || !ok {
		return t.RenderTaskArgs(ctx, task.Args, vars)
	}
	args := maps.Clone(task.Args)
	delete(args, key)
	rendered, err := t.RenderTaskArgs(ctx, args, vars)
	if err == nil {
		if rendered == nil {
			rendered = map[string]interface{}{}
		}
		rendered[key] = source
	}
	return rendered, err
}
