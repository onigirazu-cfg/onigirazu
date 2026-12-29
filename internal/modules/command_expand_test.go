package modules

import (
	"strings"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandExpandsWords(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATHEXP_TWO", "two words;$HOME")
	run := func(args map[string]any) types.TaskResult {
		r, err := NewCommandModule().Execute(t.Context(), pathTestHost(), args)
		require.NoError(t, err)
		require.Empty(t, r.Error)
		return r
	}
	line := `printf '%s|' ~/a '$HOME' \$HOME "${PATHEXP_TWO}" $PATHEXP_NONE b~ $(id) $OWN`
	r := run(map[string]any{"command": line, "environment": map[string]any{"OWN": "own"}})
	assert.Equal(t, home+"/a|"+home+"|"+home+"|two words;$HOME|$PATHEXP_NONE|b~|$(id)|own|", r.Output["stdout"])
	assert.Equal(t, line, r.Output["cmd"])
	r = run(map[string]any{"command": "echo ~ $HOME", "expand_argument_vars": "no"})
	assert.Equal(t, "~ $HOME", r.Output["stdout"])
	r = run(map[string]any{"command": "echo '~' '$HOME'", "shell": true})
	assert.Equal(t, "~ $HOME", r.Output["stdout"])
}

func TestCommandPolicySeesExpandedWords(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATHEXP_BAD", "forbidden")
	ctx := WithPathCheck(t.Context(), func(task types.Task) error {
		if s, _ := task.Args["command"].(string); strings.Contains(s, "forbidden") {
			return assert.AnError
		}
		return nil
	})
	task := &types.Task{Module: "command", Args: map[string]any{"cmd": "touch " + dir + "/$PATHEXP_BAD"}}
	_, err := NewRegistry().ExecuteTask(ctx, task, pathTestHost(), nil)
	require.ErrorAs(t, err, &PathCheckError{})
	assert.NoFileExists(t, dir+"/forbidden")
}
