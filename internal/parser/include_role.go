package parser

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// loadIncludedRole loads the role of an include_role/import_role task:
// name, and tasks_from for another file than tasks/main.yml. Its tasks get
// the task's tags, so --tags selects them with the include.
func (p *EnhancedParser) loadIncludedRole(ctx context.Context, task *types.Task, depth int) error {
	name, _ := task.Args["name"].(string)
	if name == "" {
		return fmt.Errorf("%s: argument 'name' is required", task.Module)
	}
	from, _ := task.Args["tasks_from"].(string)
	loaded, err := p.roleLoader.loadRole(ctx, types.RoleReference{Name: name}, from != "")
	if err != nil {
		return fmt.Errorf("%s %s: %w", task.Module, name, err)
	}
	role := *loaded // the cached role stays as it is
	if from != "" {
		if filepath.Ext(from) == "" {
			from += ".yml"
		}
		path := filepath.Join(role.Path, "tasks", from)
		if role.Tasks, err = p.loadIncludedTasks(ctx, path); err != nil {
			return fmt.Errorf("%s %s: %w", task.Module, name, err)
		}
	}
	expanded, err := p.expandRole(ctx, &role, depth+1, from != "")
	if err != nil {
		return err
	}
	role = *expanded
	if apply, ok := task.Args["apply"].(map[string]any); ok {
		role.Environment = apply["environment"]
	}
	if len(task.Tags) > 0 {
		tasks := make([]types.Task, len(role.Tasks))
		for i, t := range role.Tasks {
			t.Tags = append(append([]string{}, task.Tags...), t.Tags...)
			tasks[i] = t
		}
		role.Tasks = tasks
	}
	task.IncludedRole = &role
	if task.Name == "" || task.NameGenerated || strings.HasSuffix(task.Name, " task") {
		task.Name = task.Module + " " + name
	}
	return nil
}

// Expand each invocation on a copy. The engine has a separate loader, so
// keep the expanded dependencies alongside the role that requested them.
func (p *EnhancedParser) expandRole(ctx context.Context, role *types.Role, depth int, alternateTasks bool) (*types.Role, error) {
	order, err := p.roleLoader.ResolveDependencyOrder(ctx, role)
	if err != nil {
		return nil, err
	}
	for i, raw := range order {
		r := *raw
		if raw != role || !alternateTasks {
			p.collectTaskWarnings(filepath.Join(r.Path, "tasks", "main.yml"), r.Tasks)
		}
		p.collectTaskWarnings(filepath.Join(r.Path, "handlers", "main.yml"), r.Handlers)
		for _, part := range []struct {
			list *[]types.Task
			dir  string
		}{{&r.Tasks, "tasks"}, {&r.Handlers, "handlers"}, {&r.PreTasks, "tasks"}, {&r.PostTasks, "tasks"}} {
			*part.list, err = p.expandIncludes(ctx, *part.list, filepath.Join(r.Path, part.dir), depth)
			if err != nil {
				return nil, fmt.Errorf("role %s: %w", r.Name, err)
			}
			resolveRoleFiles(*part.list, r.Path)
		}
		order[i] = &r
	}
	main := order[len(order)-1]
	main.Dependencies = order[:len(order)-1]
	return main, nil
}
