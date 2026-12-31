package parser

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func parseHere(t *testing.T, files map[string]string) (*types.Playbook, error) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	return NewEnhancedParser(&mockTemplateEngine{}, &mockLogger{}).ParsePlaybook(t.Context(), filepath.Join(dir, "p.yml"))
}

func TestHealthCheckIsReadLikeOtherTasks(t *testing.T) {
	play := "- hosts: all\n  tasks: [{command: 'true'}]\n  health_check: "
	for _, bad := range []string{"[{}]", "[{name: x}]"} {
		_, err := parseHere(t, map[string]string{"p.yml": play + bad + "\n"})
		assert.ErrorContains(t, err, "health_check[0]", bad)
	}
	pb, err := parseHere(t, map[string]string{
		"p.yml": play + "[{include_tasks: c.yml}]\n",
		"c.yml": "- command: a\n- command: b\n",
	})
	require.NoError(t, err)
	assert.Len(t, pb.Plays[0].HealthCheck, 2)
}

func TestTasksFromDoesNotNeedMain(t *testing.T) {
	files := map[string]string{
		"p.yml":                   "- hosts: all\n  tasks: [{import_role: {name: r, tasks_from: other}}]\n",
		"roles/r/tasks/main.yml":  "- {name: broken, x: [}\n",
		"roles/r/tasks/other.yml": "- command: a\n",
	}
	pb, err := parseHere(t, files)
	require.NoError(t, err)
	assert.Len(t, pb.Plays[0].Tasks[0].IncludedRole.Tasks, 1)

	files["p.yml"] = "- hosts: all\n  tasks: [{import_role: {name: r, tasks_from: other}}, {import_role: {name: r}}]\n"
	_, err = parseHere(t, files)
	assert.ErrorContains(t, err, "error parsing tasks")
}

func TestRetriesValues(t *testing.T) {
	for value, want := range map[string]int{"3": 3, "2.0": 2, "'2'": 2, "'2.0'": 2, "null": 0, "-1": -1} {
		pb, err := parseHere(t, map[string]string{"p.yml": "- hosts: all\n  tasks: [{command: a, retries: " + value + "}]\n"})
		require.NoError(t, err, value)
		assert.Equal(t, want, pb.Plays[0].Tasks[0].Retries, value)
	}
	for _, bad := range []string{"abc", "true", "[1]", ".inf", ".nan", "inf"} {
		_, err := parseHere(t, map[string]string{"p.yml": "- hosts: all\n  tasks: [{command: a, retries: " + bad + "}]\n"})
		assert.ErrorContains(t, err, "is not a number", bad)
	}
}

func TestImportedPlayUsesItsOwnRole(t *testing.T) {
	pb, err := parseHere(t, map[string]string{
		"p.yml":                      "- import_playbook: sub/c.yml\n- hosts: all\n  tasks: [{import_role: {name: r}}]\n",
		"sub/c.yml":                  "- hosts: all\n  tasks: [{import_role: {name: r}}]\n",
		"roles/r/tasks/main.yml":     "- command: a\n",
		"sub/roles/r/tasks/main.yml": "- command: a\n- command: b\n",
	})
	require.NoError(t, err)
	assert.Len(t, pb.Plays[0].Tasks[0].IncludedRole.Tasks, 2)
	assert.Len(t, pb.Plays[1].Tasks[0].IncludedRole.Tasks, 1)
}
