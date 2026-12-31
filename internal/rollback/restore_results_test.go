package rollback

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/internal/managed"
	"github.com/onigirazu-cfg/onigirazu/internal/modules"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestRestoreResults(t *testing.T) {
	registry := newMockModuleRegistry()
	var calls []string
	record := func(name string) *mockModule {
		return &mockModule{name: name, executeFunc: func(_ context.Context, host types.Host, args map[string]interface{}) (types.TaskResult, error) {
			calls = append(calls, name+" "+host.Name+" "+args["dest"].(string))
			return types.TaskResult{Success: true}, nil
		}}
	}
	registry.RegisterModule("copy", record("copy"))
	ex := NewRollbackExecutor(nil, registry, &mockLogger{})

	file := func(host, dest, content string) types.TaskResult {
		return types.TaskResult{Host: host, TaskName: "write " + dest, Module: "copy", Changed: true,
			Before: map[string]interface{}{"kind": "file", "path": dest, "content": content, "mode": "0644"}}
	}
	results := []types.TaskResult{
		file("web1", "/etc/a", "old a"),
		{Host: "web1", TaskName: "unchanged", Module: "copy"},
		file("web1", "/etc/b", "old b"),
		{Host: "web1", TaskName: "restart", Module: "command", Changed: true},
	}
	rep := ex.RestoreResults(context.Background(), results)
	assert.Equal(t, 2, rep.Undone)
	assert.Equal(t, []string{"copy web1 /etc/b", "copy web1 /etc/a"}, calls) // newest first
	assert.Equal(t, []string{"web1: restart (command)"}, rep.Irreversible)
	assert.Empty(t, rep.Failed)
}

func TestRestoreTarget(t *testing.T) {
	dir := t.TempDir()
	sm := NewSnapshotManager(dir)
	registry := newMockModuleRegistry()
	var got []string
	registry.RegisterModule("copy", &mockModule{name: "copy", executeFunc: func(_ context.Context, h types.Host, _ map[string]any) (types.TaskResult, error) {
		got = append(got, h.Name, h.ConnectionType(), h.Address)
		return types.TaskResult{Success: true}, nil
	}})
	vars := map[string]any{"ansible_connection": "local"}
	ex := NewRollbackExecutor(sm, registry, &mockLogger{}).WithHosts(func(saved ResourceSnapshot) (types.Host, error) {
		require.Equal(t, "local", saved.Connection)
		return types.Host{Name: saved.Host, Vars: vars, Address: "192.0.2.11"}, nil
	})
	task := types.TaskResult{Host: "app", Module: "copy", Changed: true, Delegate: "delegate",
		Target: &types.Host{Name: "delegate", Address: "192.0.2.10", Password: "private-value", Vars: map[string]any{"ansible_connection": "local"}},
		Before: map[string]any{"kind": "file", "path": "/a", "content": "old"}}
	require.Equal(t, 1, ex.RestoreResults(t.Context(), []types.TaskResult{task}).Undone)
	ok, err := ex.Undo(t.Context(), task)
	require.NoError(t, err)
	require.True(t, ok)
	snap, err := sm.CreateSnapshot("play", "")
	require.NoError(t, err)
	r, ok := ResourceFromResult(task, task.Host, 1)
	require.True(t, ok)
	sm.AddResourceSnapshot(snap, r)
	require.NoError(t, sm.SaveSnapshot(snap))
	data, err := os.ReadFile(filepath.Join(dir, "snapshot_"+snap.ID+".json"))
	require.NoError(t, err)
	require.NotContains(t, string(data), "private-value")
	require.NotContains(t, string(data), "192.0.2.10")
	result, err := ex.Rollback(t.Context(), snap.ID)
	require.NoError(t, err)
	require.True(t, result.Success)
	ok, err = ex.Undo(t.Context(), managed.UndoResult(&managed.Record{Host: "app", Connection: "local", Type: "file", Before: task.Before}))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []string{"delegate", "local", "192.0.2.10", "delegate", "local", "192.0.2.10", "delegate", "local", "192.0.2.11", "app", "local", "192.0.2.11"}, got)
	require.Equal(t, map[string]any{"ansible_connection": "local"}, vars)
}

func TestRestoreRealPath(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	dir := root + "/it's here"
	require.NoError(t, os.Mkdir(dir, 0o700))
	real, current := dir+"/a/f", dir+"/current/f"
	require.NoError(t, os.Mkdir(dir+"/a", 0o700))
	require.NoError(t, os.Mkdir(dir+"/b", 0o700))
	require.NoError(t, os.Symlink(dir+"/b", dir+"/current"))
	require.NoError(t, os.WriteFile(current, []byte("other"), 0o600))
	before := map[string]any{"path": current, "real_path": real, "content": "old", "kind": "file"}
	task := types.TaskResult{Host: "app", Target: &types.Host{Name: "app", Vars: map[string]any{"ansible_connection": "local"}}, Before: before}
	ex := NewRollbackExecutor(nil, modules.NewRegistry(), &mockLogger{})
	undo := func(kind string) {
		before["kind"] = kind
		ok, err := ex.Undo(t.Context(), task)
		require.NoError(t, err)
		require.True(t, ok)
	}
	undo("file")
	data, err := os.ReadFile(real)
	require.NoError(t, err)
	assert.Equal(t, "old", string(data))
	undo("absent")
	assert.NoFileExists(t, real)
	undo("directory")
	assert.DirExists(t, real)
	undo("absent")
	require.NoError(t, os.Remove(dir+"/a"))
	undo("absent")
	before["kind"] = "file"
	_, err = ex.Undo(t.Context(), task)
	var kept *KeptError
	require.ErrorAs(t, err, &kept)
	assert.Contains(t, kept.Reason, "parent")
	assert.True(t, kept.Irreversible)
	assert.NoDirExists(t, dir+"/a")
	require.NoError(t, os.Symlink(dir+"/b", dir+"/a"))
	for _, kind := range []string{"file", "absent"} {
		before["kind"] = kind
		_, err = ex.Undo(t.Context(), task)
		require.ErrorAs(t, err, &kept)
		assert.True(t, kept.Irreversible)
		assert.Equal(t, dir+"/a leads to another directory now, left alone", kept.Reason)
	}
	data, err = os.ReadFile(current)
	require.NoError(t, err)
	assert.Equal(t, "other", string(data))
	r, _ := ResourceFromResult(task, task.Host, 1)
	assert.Equal(t, current, r.Identifier)
}

func TestRestoreParentResults(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	name := dir + "/missing/sub/f"
	host := &types.Host{Name: "app", Vars: map[string]any{"ansible_connection": "local"}}
	restore := types.TaskResult{Changed: true, Target: host, Before: map[string]any{"path": "/current/f", "real_path": name, "kind": "file", "content": "old"}}
	remove := types.TaskResult{Changed: true, Target: host, Before: map[string]any{"path": name, "real_path": name, "kind": "absent", "_keep_nonempty_dir": true}}
	ex := NewRollbackExecutor(nil, modules.NewRegistry(), &mockLogger{})
	rep := ex.RestoreResults(t.Context(), []types.TaskResult{remove, restore})
	assert.Len(t, rep.Irreversible, 1)
	assert.Empty(t, rep.Failed)
	assert.Equal(t, 1, rep.Undone)
	assert.Empty(t, rep.NotUndone)

	require.NoError(t, os.MkdirAll(name, 0o700))
	require.NoError(t, os.WriteFile(name+"/child", nil, 0o600))
	rep = ex.RestoreResults(t.Context(), []types.TaskResult{remove})
	assert.Len(t, rep.Failed, 1)
	assert.Empty(t, rep.Irreversible)
	assert.Equal(t, []int{0}, rep.NotUndone)

	if os.Geteuid() != 0 {
		require.NoError(t, os.Chmod(dir+"/missing", 0))
		rep = ex.RestoreResults(t.Context(), []types.TaskResult{remove, restore})
		require.NoError(t, os.Chmod(dir+"/missing", 0o700))
		assert.Len(t, rep.Failed, 2)
		assert.Empty(t, rep.Irreversible)
		assert.Equal(t, []int{1, 0}, rep.NotUndone)
	}
}

func TestRestoreParentBecome(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	require.NoError(t, os.WriteFile(dir+"/doas", []byte(`#!/bin/sh
[ "$1" = -u ] && [ "$2" = operator ] || exit 1
echo moved
`), 0o700))
	host := &types.Host{Name: "app", Vars: map[string]any{"ansible_connection": "local"}}
	task := types.TaskResult{Target: host, Before: map[string]any{"path": dir + "/f", "real_path": dir + "/f", "kind": "absent",
		"_become": true, "_become_method": "doas", "_become_user": "operator"}}
	ex := NewRollbackExecutor(nil, modules.NewRegistry(), &mockLogger{})
	_, err = ex.Undo(t.Context(), task)
	var kept *KeptError
	require.ErrorAs(t, err, &kept)
	assert.True(t, kept.Irreversible)
}

func TestRestoreKeepsTheSlashOfADirectory(t *testing.T) {
	for path, want := range map[string]string{"/cur/d/": "/a/d/", "/cur/d": "/a/d"} {
		r, ok := ResourceFromResult(types.TaskResult{Module: "file", Changed: true,
			Before: map[string]interface{}{"path": path, "kind": "absent", "real_path": "/a/d"}}, "h", 0)
		if !ok || r.RollbackOp == nil || r.RollbackOp.Args["path"] != want {
			t.Fatalf("%s: %+v", path, r.RollbackOp)
		}
	}
}

func TestRestoreLink(t *testing.T) {
	name := t.TempDir() + "/current"
	before := map[string]any{"kind": "link", "path": name}
	task := types.TaskResult{Target: &types.Host{Name: "example.com", Vars: map[string]any{"ansible_connection": "local"}}, Before: before}
	r, ok := ResourceFromResult(task, "", 2)
	require.True(t, ok)
	assert.False(t, r.Reversible)
	assert.Contains(t, r.State["reason"], "link target")
	before["link_target"] = "release-a"
	r, ok = ResourceFromResult(task, "", 2)
	require.True(t, ok && r.Reversible)
	require.NotNil(t, r.RollbackOp)
	assert.Equal(t, "file", r.RollbackOp.Module)
	assert.Equal(t, map[string]any{"path": name, "src": "release-a", "state": "link", "_undo_link": true}, r.RollbackOp.Args)
	assert.Contains(t, describeOperation(r.RollbackOp), "link")
	ex := NewRollbackExecutor(nil, modules.NewRegistry(), &mockLogger{})
	require.NoError(t, os.Symlink("release-b", name))
	ok, err := ex.Undo(t.Context(), task)
	require.NoError(t, err)
	require.True(t, ok)
	got, err := os.Readlink(name)
	require.NoError(t, err)
	assert.Equal(t, "release-a", got)
	_, err = ex.Undo(t.Context(), task)
	var kept *KeptError
	require.ErrorAs(t, err, &kept)
	assert.True(t, kept.Irreversible)
}

func TestChangeOrder(t *testing.T) {
	var results []types.TaskResult
	for _, seq := range []int64{2, 5, 0, 1, 3} { // two hosts, one after the other
		results = append(results, types.TaskResult{Seq: seq})
	}
	assert.Equal(t, []int{3, 0, 4, 1, 2}, ChangeOrder(results))
	assert.Equal(t, []int{0, 1}, ChangeOrder(make([]types.TaskResult, 2)))
}
