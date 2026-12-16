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
