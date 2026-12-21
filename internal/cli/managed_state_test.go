package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/internal/engine"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/managed"
	"github.com/onigirazu-cfg/onigirazu/internal/rollback"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func anyHost(string) bool { return true }

type fakeUndo struct {
	calls []string
	errs  map[string]error
}

func (f *fakeUndo) Undo(_ context.Context, t types.TaskResult) (bool, error) {
	id, _ := t.Before["path"].(string)
	if id == "" {
		id, _ = t.Before["name"].(string)
	}
	f.calls = append(f.calls, id)
	return true, f.errs[id]
}

func runOf(host string, tasks ...types.TaskResult) *types.PlaybookResult {
	return &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{{Host: host, Tasks: tasks}}}}}
}

func TestDestroyOrphans(t *testing.T) {
	log := logger.NewWithWriter(false, io.Discard)
	playbook := filepath.Join(t.TempDir(), "site.yml")
	store := managed.NewFileStore(playbook)
	created := func(path string) types.ManagedResource {
		return types.ManagedResource{Type: "file", ID: path, Before: map[string]interface{}{"path": path, "kind": "absent"}}
	}
	first := runOf("h",
		types.TaskResult{TaskKey: "p/a", Success: true, Resources: []types.ManagedResource{created("/a")}},
		types.TaskResult{TaskKey: "p/b", Success: true, Resources: []types.ManagedResource{created("/b")}},
		types.TaskResult{TaskKey: "p/c", Success: true, Resources: []types.ManagedResource{created("/c")}})
	keys := engine.ManagedScopes{Keys: map[string]bool{"p/a": true, "p/b": true, "p/c": true}}
	updateManagedState(context.Background(), store, first, keys, true, false, false, false, log)

	// p/b and p/c left the playbook; /c cannot be removed
	second := runOf("h", types.TaskResult{TaskKey: "p/a", Success: true, Resources: []types.ManagedResource{created("/a")}})
	m := updateManagedState(context.Background(), store, second, engine.ManagedScopes{Keys: map[string]bool{"p/a": true}}, true, false, false, false, log)
	require.Len(t, second.Orphans, 2)
	u := &fakeUndo{errs: map[string]error{"/c": errors.New("busy")}}
	var out bytes.Buffer
	err := m.destroyOrphans(context.Background(), u, second, anyHost, func(int) bool { return true }, &out, log)
	assert.Error(t, err)
	assert.ElementsMatch(t, []string{"/b", "/c"}, u.calls)
	assert.Contains(t, out.String(), "removed file /b on h")
	assert.Contains(t, out.String(), "failed file /c on h")
	st, err := managed.Load(managed.Path(playbook))
	require.NoError(t, err)
	assert.Nil(t, st.Find("h", "file", "/b"))
	assert.NotNil(t, st.Find("h", "file", "/c"), "a failed removal stays an orphan")

	// declined: nothing happens; a failed host: nothing happens
	u = &fakeUndo{}
	assert.NoError(t, m.destroyOrphans(context.Background(), u, second, anyHost, func(int) bool { return false }, &out, log))
	failed := runOf("h", types.TaskResult{TaskKey: "p/x", Failed: true})
	assert.NoError(t, m.destroyOrphans(context.Background(), u, failed, anyHost, func(int) bool { return true }, &out, log))
	assert.Empty(t, u.calls)

	// a kept directory is forgotten
	u = &fakeUndo{errs: map[string]error{"/c": &rollback.KeptError{Reason: "not empty"}}}
	assert.NoError(t, m.destroyOrphans(context.Background(), u, second, anyHost, func(int) bool { return true }, &out, log))
	st, _ = managed.Load(managed.Path(playbook))
	assert.Nil(t, st.Find("h", "file", "/c"))
}

func TestDestroyOrphansOfUntargetedHost(t *testing.T) {
	log := logger.NewWithWriter(false, io.Discard)
	store := managed.NewFileStore(filepath.Join(t.TempDir(), "site.yml"))
	res := types.ManagedResource{Type: "file", ID: "/a", Before: map[string]interface{}{"path": "/a", "kind": "absent"}}
	shared := types.ManagedResource{Type: "file", ID: "/shared", Before: map[string]any{"path": "/shared", "kind": "absent"}}
	both := &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{
		{Host: "web", Tasks: []types.TaskResult{{TaskKey: "p/a", Success: true, Resources: []types.ManagedResource{shared}}}},
		{Host: "old", Tasks: []types.TaskResult{{TaskKey: "p/a", Success: true, Resources: []types.ManagedResource{res, shared}}}},
		{Host: "gone", Tasks: []types.TaskResult{{TaskKey: "p/a", Success: true, Resources: []types.ManagedResource{res, shared}}}},
	}}}}
	scopes := engine.ManagedScopes{Keys: map[string]bool{"p/a": true}, Hosts: map[string]bool{"web": true, "old": true, "gone": true}, AllPlays: true}
	updateManagedState(context.Background(), store, both, scopes, true, true, false, false, log)

	// the play matches only web now; "gone" left the inventory too
	one := &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{
		{Host: "web", Tasks: []types.TaskResult{{TaskKey: "p/a", Success: true, Resources: []types.ManagedResource{shared}}}},
	}}}}
	scopes.Hosts = map[string]bool{"web": true}
	// with --limit nothing is untargeted
	updateManagedState(context.Background(), store, one, scopes, true, false, true, false, log)
	assert.Empty(t, one.Orphans)
	m := updateManagedState(context.Background(), store, one, scopes, true, true, false, false, log)
	assert.Len(t, one.Orphans, 4)
	u := &fakeUndo{}
	var out bytes.Buffer
	known := func(h string) bool { return h != "gone" }
	require.NoError(t, m.destroyOrphans(context.Background(), u, one, known, func(int) bool { return true }, &out, log))
	assert.ElementsMatch(t, []string{"/a", "/shared"}, u.calls)
	assert.Contains(t, out.String(), "removed file /a on old")
	assert.Contains(t, out.String(), "gone is in no play and not in the inventory")
	st, err := store.Load(context.Background())
	require.NoError(t, err)
	assert.NotNil(t, st.Find("gone", "file", "/a"))
	assert.Nil(t, st.Find("old", "file", "/a"))
	// Without delegation each host owns its own /shared: web's claim does not keep old's file.
	assert.Nil(t, st.Find("old", "file", "/shared"))
	assert.NotNil(t, st.Find("gone", "file", "/shared"))
}

func TestDestroyOrphansMasksRegisteredSecret(t *testing.T) {
	const secret = "destroy-report-fixture"
	const host = secret + ".example.com"
	logger.Redact(secret)
	log := logger.NewWithWriter(false, io.Discard)
	store := managed.NewFileStore(filepath.Join(t.TempDir(), "site.yml"))
	var resources []types.ManagedResource
	for _, name := range []string{"done", "kept", "failed"} {
		path := "/" + name + "/" + secret
		resources = append(resources, types.ManagedResource{Type: "file", ID: path, Before: map[string]interface{}{"path": path, "kind": "absent"}})
	}
	first := runOf(host, types.TaskResult{TaskKey: "p/a", Success: true, Resources: resources})
	updateManagedState(context.Background(), store, first, engine.ManagedScopes{Keys: map[string]bool{"p/a": true}}, true, false, false, false, log)
	second := runOf(host, types.TaskResult{TaskKey: "p/b", Success: true})
	m := updateManagedState(context.Background(), store, second, engine.ManagedScopes{Keys: map[string]bool{"p/b": true}}, true, false, false, false, log)
	u := &fakeUndo{errs: map[string]error{
		"/kept/" + secret:   &rollback.KeptError{Reason: "holds " + secret},
		"/failed/" + secret: errors.New("busy " + secret),
	}}
	var out bytes.Buffer
	assert.Error(t, m.destroyOrphans(context.Background(), u, second, anyHost, func(int) bool { return true }, &out, log))
	assert.Contains(t, out.String(), "  removed file /done/*** on "+host+"\n")
	assert.Contains(t, out.String(), "  kept file /kept/*** on "+host+": holds ***\n")
	assert.Contains(t, out.String(), "  failed file /failed/*** on "+host+": busy ***\n")
	assert.Contains(t, u.calls, "/done/"+secret, "the real path is undone")
}

func TestHeldOrphanIsNotDestroyed(t *testing.T) {
	ctx := t.Context()
	log := logger.NewWithWriter(false, io.Discard)
	store := managed.NewFileStore(filepath.Join(t.TempDir(), "site.yml"))
	st := &managed.State{Resources: []*managed.Record{{Host: "h", Type: "file", ID: "/old", Origin: managed.OriginCreated}}}
	require.NoError(t, store.Save(ctx, st))
	for _, check := range []bool{true, false} {
		result := runOf("h", types.TaskResult{TaskKey: "play/tasks/write", Module: "copy", Skipped: true})
		m := updateManagedState(ctx, store, result, engine.ManagedScopes{}, true, true, check, false, log)
		require.Empty(t, result.Orphans)
		require.Equal(t, []string{"kept: file /old on h, a task that could manage it did not complete (play/tasks/write)"}, result.Kept)
		u := &fakeUndo{}
		require.NoError(t, m.destroyOrphans(ctx, u, result, anyHost, func(int) bool { return true }, io.Discard, log))
		require.Empty(t, u.calls)
		saved, err := store.Load(ctx)
		require.NoError(t, err)
		require.Len(t, saved.Orphans(), 1)
	}
}
