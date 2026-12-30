package modules

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPathArgs(t *testing.T) {
	r := NewRegistry()
	for m, keys := range pathArgs {
		_, err := r.GetModule(m)
		require.NoError(t, err)
		for _, k := range keys {
			assert.Contains(t, slices.Concat(ModuleArgs[m], AcceptedArgs[m]), k, m)
		}
	}
}

func TestExpandPath(t *testing.T) {
	v := pathValues{}
	for k, s := range map[string]string{"$HOME": "/home/t", "~t": "/home/t", "~root": "/root", "$A": "$HOME/z", "$B": "~", "$C": "a b;$(id)", "$D": "", "$U": "t", "$NL": "q\n"} {
		v[k] = &s
	}
	for path, want := range map[string]string{
		"~": "/home/t", "~/": "/home/t/", "~t": "/home/t", "~root/x": "/root/x", "~nosuch/x": "~nosuch/x",
		"$A/k": "$HOME/z/k", "$B/k": "/home/t/k", "${C}/k": "a b;$(id)/k", "$D/k": "/k", "~$U/k": "/home/t/k", "~${U}": "/home/t",
		"${X-Y}/k": "${X-Y}/k", "$UID/k": "$UID/k", "$1/k": "$1/k", "$$": "$$", "${HOME": "${HOME", "$U/${a/$U": "t/${a/$U", `\$HOME/k`: `\/home/t/k`,
		"x/~/$U": "x/~/t", "~/$U": "/home/t/t", "$NL/k": "q\n/k", "~/a/../b": "/home/t/a/../b", "~+/k": "~+/k", "~;id/k": "~;id/k",
	} {
		assert.Equal(t, want, v.expandUser(v.expandVars(path)), path)
	}
	v["~"] = new("/fallback///")
	v["$HOME"] = nil
	assert.Equal(t, "/fallback/x", v.expandUser("~/x"))
	v["$HOME"] = new("")
	assert.Equal(t, "/", v.expandUser("~"))
	assert.Equal(t, "/x", v.expandUser("~/x"))
}

func pathTestHost() types.Host {
	return types.Host{Name: "example.com", Address: "localhost", Vars: map[string]interface{}{"onigirazu_connection": "local"}}
}

func TestRegistryPathArgs(t *testing.T) {
	r, host := NewRegistry(), pathTestHost()
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	env := map[string]any{"HOME": dir, "BASE": dir}
	run := func(module string, args map[string]any) types.TaskResult {
		t.Helper()
		res, err := r.ExecuteTask(t.Context(), &types.Task{Module: module, Args: args, Environment: env}, host, nil)
		require.NoError(t, err)
		require.True(t, res.Success, res.Error)
		return res
	}
	args := map[string]any{"path": "~/a", "state": "directory"}
	res := run("file", args)
	require.Equal(t, dir+"/a", res.Before["path"])
	require.Len(t, res.Resources, 1)
	assert.Equal(t, dir+"/a", res.Resources[0].ID)
	assert.Equal(t, "~/a", args["path"])
	require.NoError(t, os.Mkdir(dir+"/b,c", 0755))
	for _, d := range []string{"a", "b,c"} {
		require.NoError(t, os.WriteFile(dir+"/"+d+"/marker", []byte("data"), 0600))
	}
	env["OTHER"] = dir + "/b,c"
	for _, paths := range []any{" ~/a, $OTHER ", []any{"~/a", "$OTHER"}, []string{"~/a", "$OTHER"}} {
		res = run("find", map[string]any{"paths": paths})
		assert.Equal(t, 2, res.Output["matched"])
		switch v := paths.(type) {
		case []any:
			assert.Equal(t, "~/a", v[0])
		case []string:
			assert.Equal(t, "~/a", v[0])
		}
	}
	assert.False(t, run("command", map[string]any{"cmd": "false", "creates": "${BASE}/a/mar*"}).Changed)
	args = map[string]any{"src": "$BASE/a/marker", "dest": dir + "/out"}
	res, _ = r.ExecuteTask(t.Context(), &types.Task{Module: "copy", Args: args, Environment: env}, host, nil)
	require.Contains(t, res.Error, "$BASE/a/marker")
	args["remote_src"] = true
	run("copy", args)
	assert.FileExists(t, dir+"/out")
}

func TestPathLookup(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	t.Setenv("NL", "q\n\n")
	t.Setenv("INDIRECT", "~root")
	t.Setenv("EMPTY_PATH_VAR", "")
	root, err := user.Lookup("root")
	require.NoError(t, err)
	bad := "${x'; touch " + marker + "; echo '}"
	paths := []string{"$NL/k", "$EMPTY_PATH_VAR/k", "$INDIRECT/k", "~;touch " + marker, bad, "$1", "${-u}", "${a=b}"}
	require.NoError(t, expandPaths(t.Context(), pathTestHost(), paths))
	assert.Equal(t, []string{"q\n\n/k", "/k", root.HomeDir + "/k", "~;touch " + marker, bad, "$1", "${-u}", "${a=b}"}, paths)
	assert.NoFileExists(t, marker)
}

func TestPathLookupLoop(t *testing.T) {
	ctx := WithPathLookups(context.Background())
	cache := ctx.Value(pathLookupsKey{}).(*pathLookups)
	calls := 0
	cache.lookup = func(ctx context.Context, h types.Host, keys []string) (pathValues, error) {
		calls++
		return lookupPaths(ctx, h, keys)
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	host, r := pathTestHost(), NewRegistry()
	run := func(module string, args map[string]any) {
		t.Helper()
		res, err := r.ExecuteTask(ctx, &types.Task{Module: module, Args: args}, host, nil)
		require.NoError(t, err)
		require.True(t, res.Success, res.Error)
	}
	run("stat", map[string]any{"path": dir})
	assert.Zero(t, calls)
	lp := PrefetchLoop(ctx, host, &types.Task{Module: "file"}, []string{"~/one", "$HOME/two"}, false)
	require.NotNil(t, lp)
	ctx = WithLoopProbes(ctx, lp)
	for _, p := range []string{"~/one", "$HOME/two"} {
		_, ok := loopProbe(ctx, dir+"/"+filepath.Base(p))
		assert.True(t, ok)
		run("file", map[string]any{"path": p, "state": "absent"})
	}
	assert.Equal(t, 1, calls)
	run("command", map[string]any{"cmd": "true"})
	run("stat", map[string]any{"path": "~"})
	assert.Equal(t, 2, calls)
}

func TestKnownHostsPath(t *testing.T) {
	dir := t.TempDir()
	marker := dir + "/ran"
	r := NewRegistry()
	task := &types.Task{Module: "known_hosts", Args: map[string]any{"name": "example.com", "key": "example.com ssh-ed25519 AAAA"}, Environment: map[string]any{"HOME": dir + "/user's files"}}
	res, err := r.ExecuteTask(t.Context(), task, pathTestHost(), nil)
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	assert.FileExists(t, dir+"/user's files/.ssh/known_hosts")
	assert.NotContains(t, task.Args, "path")
	task.Args["path"] = dir + "/keys; touch " + marker + "; #"
	res, err = r.ExecuteTask(t.Context(), task, pathTestHost(), nil)
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	assert.FileExists(t, task.Args["path"].(string))
	assert.NoFileExists(t, marker)
}

func TestPathLookupEnvironment(t *testing.T) {
	ctx := WithPathLookups(t.Context())
	h := pathTestHost()
	for _, home := range []string{"/one", "/two", "/one"} {
		h.Environment = map[string]string{"HOME": home}
		args := map[string]any{"dest": "~/a,b", "path": "~/a,$HOME/b ", "exclude_path": []string{"$HOME/c"}}
		expanded, err := expandPathArgs(ctx, h, "archive", args)
		require.NoError(t, err)
		assert.True(t, expanded)
		assert.Equal(t, home+"/a,b", args["dest"])
		assert.Equal(t, []any{home + "/a", home + "/b "}, args["path"])
		assert.Equal(t, []any{home + "/c"}, args["exclude_path"])
	}
}

func TestPrefetchLoopLeavesRefusedPaths(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	ctx := WithPathCheck(WithPathLookups(t.Context()), func(task types.Task) error {
		if task.Args["dest"] == dir+"/secret" {
			return assert.AnError
		}
		return nil
	})
	lp := PrefetchLoop(ctx, pathTestHost(), &types.Task{Module: "copy"}, []string{"~/one", "~/secret", "~/two"}, false)
	require.NotNil(t, lp)
	ctx = WithLoopProbes(ctx, lp)
	_, ok := loopProbe(ctx, dir+"/one")
	assert.True(t, ok)
	_, ok = loopProbe(ctx, dir+"/secret")
	assert.False(t, ok)
}

// An ad hoc run validates the arguments before they are expanded.
func TestAptKeyAcceptsPathToExpand(t *testing.T) {
	for keyring, ok := range map[string]bool{"~/k.gpg": true, "$DIR/k.gpg": true, "/k.gpg": true, "k.gpg": false} {
		err := (&AptKeyModule{}).Validate(map[string]any{"url": "https://example.com/k", "keyring": keyring})
		assert.Equal(t, ok, err == nil, "%s: %v", keyring, err)
	}
}

func TestPathArgsClassified(t *testing.T) {
	// Read-only arguments and aliases of write arguments.
	other := map[string][]string{
		"file": {"dest", "name", "src"}, "copy": {"src"}, "stat": {"path"},
		"replace": {"dest", "name"}, "ini_file": {"dest"},
		"find": {"paths", "path"}, "slurp": {"src", "path"}, "fetch": {"src"},
		"wait_for": {"path"}, "subversion": {"executable"}, "assemble": {"src"},
		"unarchive": {"creates", "src"}, "archive": {"exclude_path"},
		"command": {"chdir", "creates", "removes"}, "shell": {"chdir", "creates", "removes"},
		"expect": {"chdir", "creates", "removes"}, "pip": {"virtualenv_command", "executable"},
		"user": {"shell"}, "apt_key": {"file"}, "mount": {"src"}, "flatpak": {"executable"},
		"docker_compose": {"project_src", "project_dir", "file", "files", "env_files"},
		"docker_image":   {"path"},
	}
	for module, keys := range pathArgs {
		for _, key := range keys {
			if !slices.Contains(other[module], key) {
				args := map[string]any{key: "/x", "remove": true, "state": "dump"}
				assert.Contains(t, types.WritePaths(module, args), "/x", "%s.%s", module, key)
			}
		}
	}
}
