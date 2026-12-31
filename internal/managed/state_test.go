package managed

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func fileRes(path, kind string) types.ManagedResource {
	return types.ManagedResource{Type: "file", ID: path, Before: map[string]interface{}{"kind": kind, "content": "old\n"}}
}

func task(key string, res ...types.ManagedResource) types.TaskResult {
	return types.TaskResult{TaskName: key, TaskKey: key, Success: true, Resources: res}
}

func run(complete bool, keys []string, kept []string, tasks ...types.TaskResult) Run {
	k := map[string]bool{}
	for _, key := range keys {
		k[key] = true
	}
	return Run{Complete: complete, Scopes: Scopes{Keys: k, Kept: kept},
		Result: &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{{Host: "h", Tasks: tasks}}}}}}
}

func TestUpdateOriginsAndOrphans(t *testing.T) {
	st := &State{}
	orphans := st.Update(run(true, []string{"p/a", "p/b", "p/c", "p/d"}, nil,
		task("p/a", fileRes("/a", "absent")),
		task("p/b", fileRes("/b", "file")),
		task("p/c", types.ManagedResource{Type: "package", ID: "nginx", Before: map[string]interface{}{"installed": []interface{}{}}}),
		task("p/d", types.ManagedResource{Type: "user", ID: "u", Before: map[string]interface{}{"exists": true}}),
	))
	assert.Empty(t, orphans)
	assert.Equal(t, OriginCreated, st.Find("h", "file", "/a").Origin)
	assert.Equal(t, OriginAdopted, st.Find("h", "file", "/b").Origin)
	assert.Equal(t, OriginCreated, st.Find("h", "package", "nginx").Origin)
	assert.Equal(t, OriginAdopted, st.Find("h", "user", "u").Origin)

	// a, c and d left the playbook
	orphans = st.Update(run(true, []string{"p/b"}, nil, task("p/b", fileRes("/b", "file"))))
	got := map[string]string{}
	for _, r := range orphans {
		got[r.Type+" "+r.ID] = r.Action()
	}
	assert.Equal(t, map[string]string{
		"file /a": ActionDestroy, "package nginx": ActionDestroy, "user u": ActionForget,
	}, got)
	assert.Equal(t, []string{"p/b"}, st.Find("h", "file", "/b").Tasks)
}

func TestUpdateKeepsClaims(t *testing.T) {
	base := func() *State {
		st := &State{}
		st.Update(run(true, []string{"p/a", "p/role:x/tasks/t"}, nil,
			task("p/a", fileRes("/a", "absent")), task("p/role:x/tasks/t", fileRes("/r", "absent"))))
		return st
	}

	// the task is still there but skipped (when): kept
	st := base()
	assert.Empty(t, st.Update(run(true, []string{"p/a", "p/role:x/tasks/t"}, nil)))

	// the role was skipped whole: its keys were never assigned
	st = base()
	assert.Empty(t, st.Update(run(true, []string{"p/a"}, []string{"p/role:x"})))

	// a partial run (--tags) drops nothing
	st = base()
	assert.Empty(t, st.Update(run(false, nil, nil)))

	// a failed task on the host drops nothing
	st = base()
	failed := types.TaskResult{TaskKey: "p/z", Failed: true}
	assert.Empty(t, st.Update(run(true, nil, nil, failed)))

	// the task ran and manages another path now: the old one is an orphan
	st = base()
	orphans := st.Update(run(true, []string{"p/a", "p/role:x/tasks/t"}, nil,
		task("p/a", fileRes("/a2", "absent")), task("p/role:x/tasks/t", fileRes("/r", "file"))))
	require.Len(t, orphans, 1)
	assert.Equal(t, "/a", orphans[0].ID)

	// state: absent forgets the record
	st = base()
	gone := fileRes("/a", "file")
	gone.Absent = true
	st.Update(run(true, []string{"p/a", "p/role:x/tasks/t"}, nil, task("p/a", gone)))
	assert.Nil(t, st.Find("h", "file", "/a"))
}

func TestActions(t *testing.T) {
	adoptedFile := &Record{Type: "file", Origin: OriginAdopted, Before: map[string]interface{}{"kind": "file", "content": "x"}}
	assert.Equal(t, ActionRestore, adoptedFile.Action())
	binary := &Record{Type: "file", Origin: OriginAdopted, Before: map[string]interface{}{"kind": "file"}}
	assert.Equal(t, ActionForget, binary.Action())
	kept := &Record{Type: "file", Origin: OriginCreated, PreventDestroy: true}
	assert.Equal(t, ActionForget, kept.Action())
	svc := &Record{Type: "service", Origin: OriginAdopted, Before: map[string]interface{}{"active": "active"}}
	assert.Equal(t, ActionRestore, svc.Action())
	assert.Equal(t, ActionForget, (&Record{Type: "file", Origin: OriginUnknown}).Action())
}

func TestSaveLoad(t *testing.T) {
	path := Path(filepath.Join(t.TempDir(), "site.yml"))
	st, err := Load(path)
	require.NoError(t, err)
	assert.Empty(t, st.Resources)
	st.Update(run(true, []string{"p/a"}, nil, task("p/a", fileRes("/a", "absent"))))
	require.NoError(t, st.Save(path))
	back, err := Load(path)
	require.NoError(t, err)
	require.Len(t, back.Resources, 1)
	assert.Equal(t, []string{"p/a"}, back.Resources[0].Tasks)
	assert.True(t, back.Remove("h", "file", "/a"))
	assert.False(t, back.Remove("h", "file", "/a"))
}

func TestSortForDestroyAndUndoResult(t *testing.T) {
	recs := []*Record{
		{Type: "user", ID: "u"},
		{Type: "file", ID: "/d"},
		{Type: "file", ID: "/d/f"},
		{Type: "package", ID: "p"},
	}
	SortForDestroy(recs)
	var got []string
	for _, r := range recs {
		got = append(got, r.ID)
	}
	assert.Equal(t, []string{"/d/f", "/d", "p", "u"}, got)

	res := UndoResult(&Record{Host: "h", Type: "file", Origin: OriginCreated, Before: map[string]interface{}{"kind": "absent"}})
	assert.Equal(t, true, res.Before["_keep_nonempty_dir"])
	assert.True(t, res.Changed)
	res = UndoResult(&Record{Type: "file", Origin: OriginAdopted, Before: map[string]interface{}{"kind": "file"}})
	assert.Nil(t, res.Before["_keep_nonempty_dir"])
}

func TestLock(t *testing.T) {
	path := Path(filepath.Join(t.TempDir(), "site.yml"))
	l, err := AcquireLock(path, "apply", 0)
	require.NoError(t, err)
	_, err = AcquireLock(path, "apply", 0)
	var locked *LockedError
	require.ErrorAs(t, err, &locked)
	assert.Equal(t, l.info.ID, locked.Info.ID)
	assert.Contains(t, err.Error(), "state unlock")

	assert.Error(t, ForceUnlock(path, "wrong"))
	require.NoError(t, ForceUnlock(path, l.info.ID))
	assert.Error(t, l.Release(), "the lock is gone")

	l2, err := AcquireLock(path, "apply", 0)
	require.NoError(t, err)
	require.NoError(t, l2.Release())
	assert.Error(t, ForceUnlock(path, l2.info.ID))
}

func TestKeptForSomeHosts(t *testing.T) {
	st := &State{}
	two := func(tasks ...types.TaskResult) *types.PlaybookResult {
		return &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{{Host: "a", Tasks: tasks}, {Host: "b"}}}}}
	}
	res := fileRes("/x", "absent")
	st.Update(Run{Complete: true, Scopes: Scopes{Keys: map[string]bool{"inc/role:r/tasks/t": true}},
		Result: two(task("inc/role:r/tasks/t", res))})
	rb := *st.Find("a", "file", "/x")
	rb.Host = "b"
	st.Resources = append(st.Resources, &rb)

	// the task left the role; the include was skipped on b only
	orphans := st.Update(Run{Complete: true, Scopes: Scopes{Keys: map[string]bool{},
		KeptFor: map[string][]string{"inc": {"b"}}}, Result: two()})
	require.Len(t, orphans, 1)
	assert.Equal(t, "a", orphans[0].Host)
}

func TestAdoptRecordsWhatExists(t *testing.T) {
	st := &State{}
	r := run(true, []string{"p/a", "p/b"}, nil, task("p/a", fileRes("/a", "file")), task("p/b", fileRes("/b", "absent")))
	r.Adopt = true
	st.Update(r)
	assert.Equal(t, OriginAdopted, st.Find("h", "file", "/a").Origin)
	assert.Nil(t, st.Find("h", "file", "/b"), "missing: the first apply creates and records it")
}

func TestPathManagedStateDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ONIGIRAZU_MANAGED_STATE_DIR", dir)
	if got := Path("/x/site.yml"); got != filepath.Join(dir, "site.state.json") {
		t.Errorf("Path = %s", got)
	}
}

func TestOrphanConnection(t *testing.T) {
	st := &State{}
	write := task("p/a", fileRes("/a", "absent"))
	for _, kind := range []string{"ssh", "local"} {
		write.Target = &types.Host{Name: "h", Vars: map[string]any{"ansible_connection": kind}}
		require.Empty(t, st.Update(run(true, []string{"p/a"}, nil, write)))
		require.Len(t, st.Resources, 1)
	}
	orphans := st.Update(run(true, nil, nil))
	require.Len(t, orphans, 1)
	require.Equal(t, "local", UndoResult(orphans[0]).Connection)
	require.Equal(t, ActionForget, orphans[0].Action())
}

func TestClaimRealPath(t *testing.T) {
	s := &State{}
	const id = "/current/f"
	first, next := time.Unix(1, 0), time.Unix(2, 0)
	old := fileRes(id, "absent")
	s.claim("h", claim{res: old}, first)
	r := s.Find("h", "file", id)
	add := func(real, kind string) {
		res := fileRes(id, kind)
		if real != "" {
			res.Before["real_path"] = real
		}
		s.claim("h", claim{res: res}, next)
	}
	add("/a/f", "file")
	assert.NotContains(t, old.Before, "real_path")
	assert.Equal(t, "/a/f", r.Before["real_path"])
	assert.Equal(t, OriginCreated, r.Origin)
	assert.Equal(t, first, r.FirstApplied)
	s.claim("h", claim{res: types.ManagedResource{Type: "file", ID: id}}, next)
	assert.Equal(t, "/a/f", r.Before["real_path"])
	add("/b/f", "file")
	add("/b/f", "absent")
	assert.Equal(t, OriginAdopted, r.Origin)
	assert.Equal(t, "/b/f", r.Before["real_path"])
	assert.Equal(t, next, r.FirstApplied)
	add("", "absent")
	assert.Equal(t, OriginAdopted, r.Origin)
	assert.Equal(t, "/b/f", r.Before["real_path"])
	assert.Equal(t, next, r.FirstApplied)
}

func TestOrphanFileAlias(t *testing.T) {
	for _, kind := range []string{"file", "absent"} {
		st := &State{}
		alias := fileRes("/current/f", kind)
		alias.Before["real_path"] = "/a/f"
		direct := fileRes("/a/f", "file")
		st.Update(run(true, []string{"old", "live"}, nil, task("old", alias), task("live", direct)))
		next := run(true, []string{"live"}, nil)
		assert.Empty(t, st.Update(next))
		assert.Contains(t, next.Result.Kept, "kept: file /current/f on h, /a/f is the same file (live)")
		require.Len(t, st.Resources, 2)
		assert.Empty(t, st.Find("h", "file", alias.ID).Tasks)
		require.Len(t, st.Update(run(true, nil, nil)), 2)
	}
	st := &State{}
	alias := fileRes("/current/f", "file")
	alias.Before["real_path"] = "/a/f"
	st.claim("other", claim{key: "live", res: alias}, time.Now())
	st.Update(run(true, []string{"old"}, nil, task("old", fileRes("/a/f", "absent"))))
	require.Len(t, st.Update(run(true, nil, nil)), 1)
}

func TestOrphanLinks(t *testing.T) {
	st := &State{}
	adopted := types.ManagedResource{Type: "file", ID: "/current", Before: map[string]any{"kind": "link", "link_target": "old"}}
	created := types.ManagedResource{Type: "file", ID: "/new", Before: map[string]any{"kind": "absent"}}
	st.Update(run(true, []string{"p/a", "p/b"}, nil, task("p/a", adopted), task("p/b", created)))
	actions := map[string]string{}
	for _, r := range st.Update(run(true, nil, nil)) {
		actions[r.ID] = r.Action()
	}
	assert.Equal(t, map[string]string{"/current": ActionForget, "/new": ActionDestroy}, actions)
}

// a record of an older version does not say in which directory a relative
// path was
func TestClaimRelativePathOfOlderRecord(t *testing.T) {
	for _, tc := range []struct {
		id      string
		changed bool
		origin  string
	}{{"f", true, OriginUnknown}, {"f", false, OriginCreated}, {"/a/f", true, OriginCreated}} {
		s := &State{Resources: []*Record{{Host: "h", Type: "file", ID: tc.id, Origin: OriginCreated, Before: map[string]interface{}{"kind": "absent"}}}}
		s.claim("h", claim{key: "k", changed: tc.changed, res: types.ManagedResource{Type: "file", ID: tc.id,
			Before: map[string]interface{}{"kind": "file", "content": "mine", "real_path": "/b/f"}}}, time.Now())
		if r := s.Resources[0]; len(s.Resources) != 1 || r.Origin != tc.origin || r.Origin != OriginUnknown && r.Before["real_path"] != "/b/f" {
			t.Errorf("%+v: %+v", tc, r)
		}
	}
}
