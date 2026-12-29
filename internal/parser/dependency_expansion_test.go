package parser

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestDependencyExpansion(t *testing.T) {
	dir := t.TempDir()
	for path, src := range map[string]string{
		"parent/meta/main.yml":   "dependencies: [{role: child, arg: value}]",
		"parent/tasks/main.yml":  "- debug: {msg: parent}",
		"child/tasks/main.yml":   "- include_tasks: {file: nested.yml}",
		"child/tasks/nested.yml": `- debug: {msg: "{{ result.stdout }}"}`,
	} {
		file := filepath.Join(dir, "roles", path)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0755))
		require.NoError(t, os.WriteFile(file, []byte(src), 0600))
	}
	p := NewEnhancedParser(&mockTemplateEngine{}, &mockLogger{})
	book := &types.Playbook{Plays: []types.Play{{Roles: []types.RoleReference{{Name: "parent"}}}}}
	ctx := context.Background()
	require.NoError(t, p.processRoles(ctx, book, dir))
	order, err := p.roleLoader.ResolveDependencyOrder(ctx, book.Plays[0].RoleObjects[0])
	require.NoError(t, err)
	require.Equal(t, "debug", order[0].Tasks[0].Module)
	require.Equal(t, "{{ result.stdout }}", order[0].Tasks[0].Args["msg"])
	require.Equal(t, "value", order[0].Params["arg"])
}
