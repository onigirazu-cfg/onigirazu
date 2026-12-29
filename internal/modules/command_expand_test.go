package modules

import (
	"os"
	"os/exec"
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

	r, err := NewCommandModule().Execute(t.Context(), pathTestHost(), map[string]any{"command": "true", "expand_argument_vars": "flase"})
	require.NoError(t, err)
	assert.Contains(t, r.Error, "must be a boolean")
	assert.NotContains(t, ModuleArgs["shell"], "expand_argument_vars")
}

// The task's own PATH does not decide whether variables can be read.
func TestCommandExpandsWithBarePath(t *testing.T) {
	sh, err := exec.LookPath("sh")
	require.NoError(t, err)
	echo, err := exec.LookPath("echo")
	require.NoError(t, err)
	bin := t.TempDir()
	require.NoError(t, os.Symlink(sh, bin+"/sh"))
	require.NoError(t, os.WriteFile(bin+"/printenv", []byte("#!/bin/sh\necho wrong\n"), 0o700)) // #nosec G306 -- a program
	home := t.TempDir()
	t.Setenv("HOME", home)
	host := pathTestHost()
	host.Environment = map[string]string{"PATH": bin}
	r, err := NewCommandModule().Execute(t.Context(), host, map[string]any{"command": echo + " $HOME ~root"})
	require.NoError(t, err)
	require.Empty(t, r.Error)
	assert.True(t, strings.HasPrefix(r.Output["stdout"].(string), home+" /"), r.Output["stdout"])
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

func TestCommandExpandsExplicitPWD(t *testing.T) {
	host := pathTestHost()
	host.Environment = map[string]string{"PWD": "/explicit"}
	r, err := NewCommandModule().Execute(t.Context(), host, map[string]any{"command": "echo $PWD"})
	require.NoError(t, err)
	assert.Equal(t, "/explicit", r.Output["stdout"])
}

func TestNeedsPathLookup(t *testing.T) {
	for word, want := range map[string]bool{"end$": false, "a$.b": false, "a~": false, "$A": true, "${A}": true, "~": true} {
		assert.Equal(t, want, needsPathLookup(word), word)
	}
}

// A container is not removed for a command that cannot be used.
func TestDockerContainerChecksCommandFirst(t *testing.T) {
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(bin+"/docker", []byte("#!/bin/sh\ntouch "+bin+"/called\n"), 0o700)) // #nosec G306 -- a program
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	_, err := NewDockerContainerModule().Execute(t.Context(), pathTestHost(), map[string]any{"name": "c", "image": "i", "recreate": true, "command": `secret\`})
	require.ErrorContains(t, err, "invalid command")
	assert.NotContains(t, err.Error(), "secret")
	assert.NoFileExists(t, bin+"/called")
	// other states do not use the command
	_, err = NewDockerContainerModule().Execute(t.Context(), pathTestHost(), map[string]any{"name": "c", "state": "stopped", "command": `secret\`})
	assert.FileExists(t, bin+"/called")
	if err != nil {
		assert.NotContains(t, err.Error(), "invalid command")
	}
}
