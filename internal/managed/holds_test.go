package managed

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestFileIdentity(t *testing.T) {
	s := &State{}
	s.Update(run(true, nil, nil, task("old", fileRes("/dir/file", "absent"))))
	require.Empty(t, s.Update(run(true, nil, nil, task("new", fileRes("/dir/./file", "file")))))
	require.Len(t, s.Resources, 1)
	require.Equal(t, OriginCreated, s.Find("h", "file", "/dir/./file").Origin)
	require.Nil(t, s.Find("h", "file", "/dir/link/../file"))
	// "file/." is the target when file is a symlink to a directory
	require.Nil(t, s.Find("h", "file", "/dir/file/."))
	require.Equal(t, recordKey("h", "file", "/dir/app/."), recordKey("h", "file", "/dir/./app//."))
}

func TestMaskedFailure(t *testing.T) {
	s := &State{}
	s.Update(run(true, nil, nil, task("old", fileRes("/x", "absent"))))
	masked := task("old")
	masked.Module = "copy"
	require.Empty(t, s.Update(run(true, nil, nil, masked)))
}

func TestHeldFamily(t *testing.T) {
	for _, tc := range []struct {
		name, module string
		result       *types.TaskResult
		all          bool
	}{
		{"handler not notified", "template", nil, false},
		{"include not reached", "include_tasks", nil, true},
		{"role not reached", "include_role", nil, true},
		{"dynamic module", "{{ module }}", nil, true},
		{"dynamic action", types.DynamicAction, nil, true},
		{"ignore_errors", "copy", &types.TaskResult{Failed: true, Ignored: true}, false},
		{"rescue", "lineinfile", &types.TaskResult{Failed: true, Ignored: true}, false},
		{"failed_when false", "copy", &types.TaskResult{ModuleFailed: true, Success: true}, false},
		{"skipped loop item", "copy", &types.TaskResult{Skipped: true}, false},
		{"empty loop", "unarchive", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &State{}
			s.Update(run(true, nil, nil, task("before", fileRes("/old", "absent"), fileRes("/orphan", "file"), types.ManagedResource{Type: "package", ID: "pkg"})))
			s.Find("h", "file", "/orphan").Tasks = nil
			r := run(true, nil, nil, task("writer", fileRes("/new", "file")))
			if tc.result == nil {
				r.Scopes.Declarations = []Declaration{{Key: "play/role/writer", Module: tc.module, Pending: map[string]bool{"h": true}}}
			} else {
				item := *tc.result
				item.TaskKey = "writer"
				item.Module = tc.module
				h := &r.Result.Plays[0].Hosts[0]
				h.Tasks = append(h.Tasks, item)
			}
			orphans := s.Update(r)
			if tc.all {
				require.Empty(t, orphans)
				require.Len(t, r.Result.Kept, 3)
			} else {
				require.Len(t, orphans, 1)
				require.Equal(t, "package", orphans[0].Type)
				require.Len(t, r.Result.Kept, 2)
			}
			require.Equal(t, []string{"before"}, s.Find("h", "file", "/old").Tasks)
			require.Equal(t, []string{"writer"}, s.Find("h", "file", "/new").Tasks)
			require.Len(t, s.Update(run(true, nil, nil, types.TaskResult{Module: "debug", Skipped: true})), 4)
		})
	}
}

func TestVerifyOnlyAndPartial(t *testing.T) {
	s := &State{}
	s.Update(run(true, nil, nil, task("writer", fileRes("/x", "absent"))))
	gone := fileRes("/x", "file")
	gone.Absent = true
	for _, verify := range []bool{true, false} {
		r := run(verify, nil, nil, task("delete", gone))
		r.VerifyOnly = verify
		require.Empty(t, s.Update(r))
		require.Equal(t, []string{"writer"}, s.Find("h", "file", "/x").Tasks)
	}
}

func TestSharedDelegate(t *testing.T) {
	s := &State{}
	write := task("writer", fileRes("/x", "absent"))
	write.Module, write.Delegate = "copy", "localhost"
	r := run(true, nil, nil, write)
	r.AllHosts, r.Scopes.AllPlays = true, true
	r.Scopes.Hosts = map[string]bool{"h": true, "other": true}
	play := &r.Result.Plays[0]
	play.Hosts = append(play.Hosts, types.HostResult{Host: "other", Tasks: []types.TaskResult{write}})
	require.Empty(t, s.Update(r))
	require.Len(t, s.Resources, 2)
	require.NotNil(t, s.Find("h", "file", "/x"))
	require.NotNil(t, s.Find("other", "file", "/x"))
	require.False(t, HostRan(r.Result, "localhost"))
	play.Hosts[0].Tasks = nil
	require.Empty(t, s.Update(r))
	play.Hosts[1].Tasks = nil
	r.Scopes.Declarations = []Declaration{{Key: "writer", Module: "copy", Delegate: "localhost", Pending: map[string]bool{"other": true}}}
	require.Empty(t, s.Update(r))
	require.Len(t, r.Result.Kept, 2)
	r.Scopes.Declarations = nil
	orphans := s.Update(r)
	require.Len(t, orphans, 2)
	for _, o := range orphans {
		// the file was written on the delegate, not on o.Host
		require.Equal(t, ActionForget, o.Action())
	}
}

func TestUpgradeV12138(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"version":1,"serial":1,"resources":[
 {"host":"h","type":"file","id":"/dir/./x","tasks":["old"],"origin":"created"},
 {"host":"h","type":"file","id":"/dir/x","tasks":[],"origin":"adopted"}]}`), 0600))
	s, err := Load(path)
	require.NoError(t, err)
	require.Empty(t, s.Update(run(true, nil, nil, task("old", fileRes("/dir/x", "file")))))
	require.Len(t, s.Resources, 1)
	require.Equal(t, OriginCreated, s.Resources[0].Origin)
}

func TestDelegateAliasAndSkippedInclude(t *testing.T) {
	for _, module := range []string{"copy", "include_tasks"} {
		t.Run(module, func(t *testing.T) {
			s := &State{}
			write := task("writer", fileRes("/x", "absent"))
			write.Module, write.Delegate = "copy", "localhost"
			s.Update(run(true, nil, nil, write))
			write.Delegate = "127.0.0.1"
			d := Declaration{Module: module, Key: "writer", Delegate: write.Delegate}
			if module == "include_tasks" {
				d.Delegate = ""
				d.Pending = map[string]bool{"h": true}
				write = types.TaskResult{Module: module, Skipped: true}
				s.Resources = append(s.Resources, &Record{Host: "other", Type: "package", ID: "pkg"})
			}
			r := run(true, nil, nil, write)
			r.AllHosts, r.Scopes.AllPlays = true, true
			r.Scopes.Hosts = map[string]bool{"h": true}
			r.Scopes.Declarations = []Declaration{d}
			require.Empty(t, s.Update(r))
			require.Equal(t, []string{"writer"}, s.Find("h", "file", "/x").Tasks)
			if module == "include_tasks" {
				require.Len(t, r.Result.Kept, 2)
			} else {
				require.Len(t, s.Resources, 1)
			}
		})
	}
}

func TestLegacyCaptureTie(t *testing.T) {
	s := &State{Resources: []*Record{
		{Host: "h", Type: "file", ID: "/dir/x", Origin: OriginAdopted, Before: map[string]any{"kind": "file", "content": "original"}, Tasks: []string{"first"}},
		{Host: "h", Type: "file", ID: "/dir/./x", Origin: OriginAdopted, Before: map[string]any{"kind": "file", "content": "intermediate"}, Tasks: []string{"second"}},
	}}
	require.Equal(t, "original", s.Find("h", "file", "/dir/x").Before["content"])
	orphans := s.Update(run(true, nil, nil))
	require.Len(t, orphans, 1)
	require.Equal(t, ActionRestore, orphans[0].Action())
	require.Equal(t, "original", orphans[0].Before["content"])
}

func TestClaimAcrossHostKeys(t *testing.T) {
	for _, old := range []string{"", "localhost"} {
		s := &State{}
		write := task("writer", fileRes("/dir/./x", "absent"))
		write.Module, write.Delegate = "copy", old
		s.Update(run(true, nil, nil, write))
		write = task("writer", fileRes("/dir/x", "file"))
		write.Module = "copy"
		if old == "" {
			write.Delegate = "localhost"
		}
		r := run(true, nil, nil, write)
		r.AllHosts, r.Scopes.AllPlays = true, true
		r.Scopes.Hosts = map[string]bool{"h": true}
		require.Empty(t, s.Update(r))
	}
}

func TestLegacyCreatedCaptureTie(t *testing.T) {
	for _, createdFirst := range []bool{false, true} {
		created := &Record{Host: "h", Type: "file", ID: "owned", Origin: OriginCreated, Before: map[string]any{"kind": "absent"}}
		adopted := &Record{Host: "h", Type: "file", ID: "./owned", Origin: OriginAdopted, Before: map[string]any{"kind": "file"}}
		s := &State{Resources: []*Record{adopted, created}}
		if createdFirst {
			s.Resources[0], s.Resources[1] = created, adopted
		}
		require.Same(t, created, s.Find("h", "file", "owned"))
		orphans := s.Update(run(true, nil, nil))
		require.Len(t, orphans, 1)
		require.Equal(t, ActionDestroy, orphans[0].Action())
		require.Equal(t, "absent", orphans[0].Before["kind"])
	}
}

func TestDelegatedThenDirectThenSkipped(t *testing.T) {
	s := &State{}
	write := task("writer", fileRes("/x", "absent"))
	write.Module, write.Delegate = "copy", "other"
	s.Update(run(true, nil, nil, write))
	write.Delegate = ""
	require.Empty(t, s.Update(run(true, nil, nil, write)))
	write.Skipped, write.Resources = true, nil
	r := run(true, nil, nil, write)
	r.AllHosts, r.Scopes.AllPlays = true, true
	r.Scopes.Hosts = map[string]bool{"h": true}
	require.Empty(t, s.Update(r))
	require.Len(t, s.Resources, 1)
	require.Equal(t, OriginCreated, s.Find("h", "file", "/x").Origin)
}

func TestSharedClaimAfterPruning(t *testing.T) {
	for _, delegate := range []string{"", "h", "other"} {
		s := &State{}
		r := run(true, nil, nil)
		play := &r.Result.Plays[0]
		play.Hosts = append(play.Hosts, types.HostResult{Host: "other"})
		for i, h := range play.Hosts {
			write := task(h.Host, fileRes([]string{"/dir/./x", "/dir/x"}[i], "absent"))
			write.Module = "copy"
			if delegate == h.Host {
				write.Delegate = "localhost"
			}
			play.Hosts[i].Tasks = []types.TaskResult{write}
		}
		s.Update(r)
		path := filepath.Join(t.TempDir(), "state.json")
		require.NoError(t, s.Save(path))
		s, err := Load(path)
		require.NoError(t, err)
		play.Hosts[0].Tasks = nil
		play.Hosts[1].Tasks[0].Delegate = ""
		if delegate == "" {
			require.Len(t, s.Update(r), 1)
		} else {
			require.Empty(t, s.Update(r))
		}
		play.Hosts[1].Tasks = []types.TaskResult{{Module: "copy", Skipped: true}}
		orphans := s.Update(r)
		if delegate == "" {
			require.Len(t, orphans, 1)
			require.Equal(t, "h", orphans[0].Host)
		} else {
			require.Empty(t, orphans)
			require.Empty(t, s.Find("h", "file", "/dir/x").Tasks)
		}
		play.Hosts[1].Tasks = nil
		require.Len(t, s.Update(r), 2)
	}
}

func TestCompletedDelegationHoldsFamilyOnOtherHosts(t *testing.T) {
	s := &State{Resources: []*Record{
		{Host: "other", Type: "file", ID: "/old", Tasks: []string{"old"}},
		{Host: "other", Type: "package", ID: "pkg", Tasks: []string{"old"}},
	}}
	write := task("writer", fileRes("/new", "absent"))
	write.Module, write.Delegate = "copy", "localhost"
	r := run(true, nil, nil, write)
	r.Scopes.Hosts = map[string]bool{"h": true, "other": true}
	r.Scopes.Declarations = []Declaration{{Key: "writer", Module: "copy", Delegate: "localhost"}}
	orphans := s.Update(r)
	require.Len(t, orphans, 1)
	require.Equal(t, "package", orphans[0].Type)
	require.Equal(t, []string{"old"}, s.Find("other", "file", "/old").Tasks)
	require.Len(t, r.Result.Kept, 1)
	require.Contains(t, r.Result.Kept[0], "delegated task")
}

// An extracted archive may have written any file under its dest: those stay,
// files elsewhere are still cleaned up.
func TestUnarchiveHoldsItsDest(t *testing.T) {
	s := &State{}
	s.Update(run(true, nil, nil, task("old", fileRes("/srv/app/app.conf", "absent"), fileRes("/srv/application", "absent"), fileRes("/etc/other", "absent"))))
	extract := task("extract")
	extract.Module = "unarchive"
	extract.Output = map[string]any{"dest": "/srv/app/"}
	orphans := s.Update(run(true, nil, nil, extract))
	require.Len(t, orphans, 2)
	for _, o := range orphans {
		require.NotEqual(t, "/srv/app/app.conf", o.ID)
	}
	require.NotNil(t, s.Find("h", "file", "/srv/app/app.conf"))

	// through "..", a symlink under dest may lead back into it
	s = &State{}
	s.Update(run(true, nil, nil, task("old", fileRes("/srv/app/link/../../config", "absent"))))
	require.Empty(t, s.Update(run(true, nil, nil, extract)))
}
