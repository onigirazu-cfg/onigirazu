package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestBuildDriftReport(t *testing.T) {
	result := &types.PlaybookResult{Plays: []types.PlayResult{{Name: "p", Hosts: []types.HostResult{
		{Host: "web1", Tasks: []types.TaskResult{
			{TaskName: "conf", TaskKey: "config-key", Module: "copy", Changed: true, Output: map[string]interface{}{"msg": "file would be updated"}},
			{TaskName: "pkg", Module: "apt"},
		}},
		{Host: "web2", Tasks: []types.TaskResult{{TaskName: "conf", Module: "copy"}}},
		{Host: "db", Tasks: []types.TaskResult{{TaskName: "probe", Failed: true, Error: "unreachable"}}},
	}}}}
	r := buildDriftReport("site.yml", result)
	assert.Equal(t, 3, r.Hosts)
	assert.Equal(t, []string{"web2"}, r.InSync)
	assert.Equal(t, []DriftItem{{Key: "config-key", Play: "p", Task: "conf", Module: "copy", Detail: "file would be updated"}}, r.Drift["web1"])
	assert.Equal(t, "unreachable", r.Errors["db"][0].Detail)

	var out bytes.Buffer
	writeDriftText(&out, r)
	assert.Contains(t, out.String(), "Drift: 1 task(s) on 1 of 3 host(s)")
	assert.Contains(t, out.String(), "~ conf (copy): file would be updated")
	assert.Contains(t, out.String(), "! db: probe: unreachable")
}

func TestDriftApplyArgs(t *testing.T) {
	o := driftCheckOptions{limit: "web", extraVars: []string{"a=1"}, become: true}
	args := o.applyArgs("site.yml", true)
	assert.Equal(t, []string{"site.yml", "--check", "--diff", "-e", "a=1"}, args[:5])
	assert.Contains(t, args, "--limit")
	assert.Contains(t, args, "--become")
	assert.NotContains(t, o.applyArgs("site.yml", false), "--check")
}

func TestDriftApplyArgsInventoryAndState(t *testing.T) {
	o := driftCheckOptions{inventory: []string{"a", "b"}, state: "s"}
	assert.Equal(t, []string{"site.yml", "-i", "a", "-i", "b", "--state", "s"}, o.applyArgs("site.yml", false))

	empty := driftCheckOptions{}
	assert.Equal(t, []string{"site.yml"}, empty.applyArgs("site.yml", false))
}

func TestRunPlaybookOwnInventoryAndState(t *testing.T) {
	// Each run uses its own flags without changing the command defaults.
	playbook := `- hosts: all
  gather_facts: false
  tasks:
    - command: "true"
`
	prevInventory, prevState := inventoryPaths, statePath
	defer func() { inventoryPaths, statePath = prevInventory, prevState }()
	inventoryPaths, statePath = []string{"sentinel,"}, "sentinel-state"
	run := func(host string) *types.PlaybookResult {
		dir := t.TempDir()
		pb := filepath.Join(dir, "site.yml")
		require.NoError(t, os.WriteFile(pb, []byte(playbook), 0o600))
		inv := filepath.Join(dir, "hosts.yml")
		require.NoError(t, os.WriteFile(inv, []byte("all:\n  hosts:\n    "+host+":\n      ansible_connection: local\n"), 0o600))
		state := filepath.Join(dir, ".onigirazu-state")
		res, err := runPlaybook([]string{pb, "-i", inv, "--state", state})
		require.NoError(t, err)
		_, err = os.Stat(state)
		require.NoError(t, err, "state file of the run")
		return res
	}
	hostsOf := func(r *types.PlaybookResult) []string {
		var hosts []string
		for _, play := range r.Plays {
			for _, h := range play.Hosts {
				hosts = append(hosts, h.Host)
			}
		}
		return hosts
	}
	assert.Equal(t, []string{"hostA"}, hostsOf(run("hostA")))
	assert.Equal(t, []string{"hostB"}, hostsOf(run("hostB")))
	assert.Equal(t, []string{"sentinel,"}, inventoryPaths)
	assert.Equal(t, "sentinel-state", statePath)
}

func TestRunPlaybookContextConcurrent(t *testing.T) {
	type run struct {
		host, state string
		args        []string
	}
	runs := make([]run, 3)
	for i := range runs {
		dir := t.TempDir()
		host := fmt.Sprintf("overlap%d", i)
		pb, inv := filepath.Join(dir, "site.yml"), filepath.Join(dir, "hosts.yml")
		task := "    - command: \"true\"\n"
		if i == 1 {
			task = "    - debug:\n        msg: isolated debug output\n"
		}
		require.NoError(t, os.WriteFile(pb, []byte("- hosts: all\n  gather_facts: false\n  tasks:\n"+task), 0o600))
		require.NoError(t, os.WriteFile(inv, []byte("all:\n  hosts:\n    "+host+":\n      ansible_connection: local\n"), 0o600))
		state := filepath.Join(dir, "state.json")
		runs[i] = run{host: host, state: state, args: []string{pb, "-i", inv, "--state", state}}
	}

	read, write, err := os.Pipe()
	require.NoError(t, err)
	stdout := os.Stdout
	os.Stdout = write
	defer func() { os.Stdout = stdout }()
	captured := make(chan []byte, 1)
	go func() {
		data, _ := io.ReadAll(read)
		captured <- data
	}()
	defer read.Close()
	defer write.Close()

	type outcome struct {
		i      int
		result *types.PlaybookResult
		err    error
	}
	results := make(chan outcome, len(runs))
	start := make(chan struct{})
	for i, r := range runs {
		go func(i int, args []string) {
			<-start
			result, err := runPlaybookContext(context.Background(), args)
			results <- outcome{i: i, result: result, err: err}
		}(i, r.args)
	}
	close(start)
	for range runs {
		got := <-results
		if !assert.NoError(t, got.err, "run %d", got.i) || !assert.NotNil(t, got.result) {
			continue
		}
		var hosts []string
		for _, play := range got.result.Plays {
			for _, host := range play.Hosts {
				hosts = append(hosts, host.Host)
				if assert.Len(t, host.Tasks, 1) {
					task := host.Tasks[0]
					assert.True(t, task.Success, "run %d: %s", got.i, task.Error)
					assert.False(t, task.Failed)
					if got.i == 1 {
						assert.Equal(t, "debug", task.Module)
						assert.Equal(t, "isolated debug output", task.Output["msg"])
					}
				}
			}
		}
		assert.Equal(t, []string{runs[got.i].host}, hosts)
		_, err := os.Stat(runs[got.i].state)
		assert.NoError(t, err, "state file of run %d", got.i)
	}
	require.NoError(t, write.Close())
	assert.Empty(t, string(<-captured), "in-process runs must leave process stdout empty")
}

func TestRunPlaybookContextCancellation(t *testing.T) {
	dir := t.TempDir()
	pb, inv := filepath.Join(dir, "site.yml"), filepath.Join(dir, "hosts.yml")
	require.NoError(t, os.WriteFile(pb, []byte("- hosts: all\n  gather_facts: false\n  tasks:\n    - pause:\n        seconds: 5\n"), 0o600))
	require.NoError(t, os.WriteFile(inv, []byte("all:\n  hosts:\n    localhost:\n      ansible_connection: local\n"), 0o600))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := runPlaybookContext(ctx, []string{pb, "-i", inv, "--state", filepath.Join(dir, "state.json")})
		finished <- err
	}()
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case err := <-finished:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("canceled playbook did not stop within two seconds")
	}
}

func TestPlanWording(t *testing.T) {
	r := &DriftReport{Playbook: "site.yml", Hosts: 2, Plan: true, Drift: map[string][]DriftItem{"web1": {{Task: "conf"}}}, DriftTasks: 1}
	var out bytes.Buffer
	writeDriftText(&out, r)
	assert.Contains(t, out.String(), "Plan: 1 task(s) would change 1 of 2 host(s)")
	out.Reset()
	writeDriftText(&out, &DriftReport{Playbook: "site.yml", Hosts: 2, Plan: true})
	assert.Contains(t, out.String(), "No changes: 2 host(s) already match site.yml")
}

func TestNotifyWebhook(t *testing.T) {
	var got map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
	}))
	defer srv.Close()
	r := &DriftReport{Playbook: "site.yml", Hosts: 1, Drift: map[string][]DriftItem{"web1": {{Task: "conf"}}}, DriftTasks: 1}
	assert.NoError(t, notifyWebhook(srv.URL+"/hooks/secret", r))
	assert.Contains(t, got["text"], "Drift: 1 task(s) on 1 of 1 host(s)")
	assert.NotNil(t, got["report"])
	assert.Equal(t, "https://chat.example/…", redactURL("https://chat.example/hooks/abc123"))
}

func TestWriteDriftHTML(t *testing.T) {
	r := &DriftReport{Playbook: "site.yml", Hosts: 2, InSync: []string{"db1"}, DriftTasks: 1,
		Drift:  map[string][]DriftItem{"web1": {{Task: "conf <x>", Module: "copy", Diff: "--- before: /a\n+++ after: /a\n-old\n+new\n"}}},
		Errors: map[string][]DriftItem{"web2": {{Task: "probe", Detail: "unreachable"}}}}
	var out bytes.Buffer
	assert.NoError(t, writeDriftHTML(&out, r))
	html := out.String()
	assert.Contains(t, html, "<title>Drift: site.yml</title>")
	assert.Contains(t, html, `<span class="add">&#43;new</span>`)
	assert.Contains(t, html, `<span class="del">-old</span>`)
	assert.Contains(t, html, "conf &lt;x&gt;", "task names are escaped")
	assert.Contains(t, html, "unreachable")
	assert.Contains(t, html, "In sync: db1")

	r.Orphans = []types.ManagedOrphan{{Host: "old1", Type: "file", ID: "/etc/x", Task: "x", Action: "destroy"},
		{Host: "old1", Type: "file", ID: "/etc/y", Action: "restore"}}
	out.Reset()
	assert.NoError(t, writeDriftHTML(&out, r))
	html = out.String()
	assert.Contains(t, html, `<b>2</b><span>Left the playbook</span>`)
	assert.Contains(t, html, `<span class="del">- file /etc/x: remove (onigirazu created it) (was: x)</span>`)
	assert.Contains(t, html, `<span class="hunk">&lt; file /etc/y: put back as it was</span>`)
}

func TestAnnotateSince(t *testing.T) {
	t0 := time.Date(2026, 9, 26, 10, 0, 0, 0, time.UTC)
	drift := func(at time.Time, hosts ...string) historyEntry {
		r := DriftReport{CheckedAt: at, Drift: map[string][]DriftItem{}}
		for _, h := range hosts {
			r.Drift[h] = []DriftItem{{Task: "conf"}}
		}
		return historyEntry{DriftReport: r}
	}
	inSync := func(at time.Time, host string) historyEntry {
		return historyEntry{DriftReport: DriftReport{CheckedAt: at, InSync: []string{host}}}
	}
	history := []historyEntry{
		drift(t0, "web1"),
		inSync(t0.Add(time.Hour), "web1"),  // fixed: breaks the run
		drift(t0.Add(2*time.Hour), "web1"), // drifts again
		drift(t0.Add(3*time.Hour), "db1"),  // did not look at web1
		drift(t0.Add(4*time.Hour), "web1", "db1"),
	}
	now := DriftReport{CheckedAt: t0.Add(5 * time.Hour), Drift: map[string][]DriftItem{
		"web1": {{Task: "conf"}}, "web2": {{Task: "conf"}}}}
	annotateSince(&now, history)
	assert.Equal(t, t0.Add(2*time.Hour), *now.Drift["web1"][0].Since)
	assert.Equal(t, now.CheckedAt, *now.Drift["web2"][0].Since, "first seen now")
	assert.Equal(t, "since 3h", sinceText(*now.Drift["web1"][0].Since, now.CheckedAt))
}

func TestDriftHistoryStore(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 3; i++ {
		r := &DriftReport{CheckedAt: time.Now().Add(time.Duration(i) * time.Second)}
		assert.NoError(t, saveDriftHistory(dir, "/a/site.yml", r))
	}
	assert.NoError(t, saveDriftHistory(dir, "/b/site.yml", &DriftReport{CheckedAt: time.Now()}))
	h, err := loadDriftHistory(dir, "/a/site.yml")
	assert.NoError(t, err)
	assert.Len(t, h, 3)
	assert.True(t, h[0].CheckedAt.Before(h[2].CheckedAt))
	var out bytes.Buffer
	writeDriftHistory(&out, "site.yml", h)
	assert.Equal(t, 4, strings.Count(out.String(), "\n"))
}

func TestBuildDriftReportTaskRuns(t *testing.T) {
	tasks := []types.TaskResult{
		{TaskKey: "one", TaskName: "ok", Module: "command", Duration: 1500 * time.Microsecond},
		{TaskName: "change", Changed: true, Duration: 2 * time.Second},
		{TaskName: "fail", Failed: true, Duration: 3 * time.Millisecond},
		{TaskName: "skip", Skipped: true, Changed: true, Duration: 4 * time.Millisecond},
		{TaskName: "ignore", Failed: true, Ignored: true, Duration: 5 * time.Millisecond},
	}
	result := &types.PlaybookResult{Plays: []types.PlayResult{
		{Name: "first", Hosts: []types.HostResult{{Host: "web", Tasks: tasks[:3]}}},
		{Name: "second", Hosts: []types.HostResult{{Host: "web", Tasks: tasks[3:]}}},
	}}
	r := buildDriftReport("site.yml", result)
	require.Len(t, r.Tasks["web"], 5)
	for i, status := range []string{"ok", "changed", "failed", "skipped", "ignored"} {
		assert.Equal(t, status, r.Tasks["web"][i].Status)
		assert.Equal(t, tasks[i].Duration.Milliseconds(), r.Tasks["web"][i].DurationMS)
		assert.Equal(t, tasks[i].TaskName, r.Tasks["web"][i].Task)
	}
	assert.Equal(t, TaskRun{Key: "one", Play: "first", Task: "ok", Module: "command", Status: "ok", DurationMS: 1}, r.Tasks["web"][0])
	assert.Equal(t, "second", r.Tasks["web"][3].Play)
	assert.Equal(t, int64(2000), r.Drift["web"][0].DurationMS)
	assert.Equal(t, int64(3), r.Errors["web"][0].DurationMS)
	assert.False(t, r.TasksTruncated)
}

func TestBuildDriftReportTaskCap(t *testing.T) {
	tasks := make([]types.TaskResult, 2000)
	result := &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{{Host: "web", Tasks: tasks}}}}}
	assert.False(t, buildDriftReport("site.yml", result).TasksTruncated)
	result.Plays = append(result.Plays, types.PlayResult{Hosts: []types.HostResult{
		{Host: "web", Tasks: []types.TaskResult{{Changed: true, Duration: time.Second}}},
		{Host: "db", Tasks: []types.TaskResult{{TaskName: "other"}}},
	}})
	r := buildDriftReport("site.yml", result)
	assert.Len(t, r.Tasks["web"], 2000)
	assert.Len(t, r.Tasks["db"], 1)
	assert.True(t, r.TasksTruncated)
	assert.Equal(t, 1, r.DriftTasks)
	assert.Equal(t, int64(1000), r.Drift["web"][0].DurationMS)
}

func TestBuildDriftReportCopiesOrphansAndMasksKeys(t *testing.T) {
	const one, two = "drift-fixture-secret-one", "drift-fixture-secret-two"
	logger.Redact(one)
	logger.Redact(two)
	orphan := types.ManagedOrphan{Host: "host", Type: "file", ID: "/tmp/" + one, Task: "create " + one}
	result := runOf("host",
		types.TaskResult{TaskName: one, TaskKey: "play/tasks/" + one, Changed: true},
		types.TaskResult{TaskName: two, TaskKey: "play/tasks/" + two, Changed: true},
	)
	result.Orphans = []types.ManagedOrphan{orphan}
	report := buildDriftReport("play.yml", result)
	require.Equal(t, orphan, result.Orphans[0])
	require.Equal(t, types.ManagedOrphan{Host: "host", Type: "file", ID: "/tmp/***", Task: "create ***"}, report.Orphans[0])
	items := report.Drift["host"]
	require.Len(t, items, 2)
	require.Equal(t, "***", items[0].Task)
	require.Equal(t, items[0].Task, items[1].Task)
	require.Equal(t, "play/tasks/***", items[0].Key) // masked, not hashed: a hash of a weak secret can be guessed
	require.Equal(t, items[0].Key, report.Tasks["host"][0].Key)

	previous := &DriftReport{Drift: map[string][]DriftItem{"host": {{Key: result.Plays[0].Hosts[0].Tasks[0].TaskKey, Task: one}}}}
	require.True(t, hasDriftItem(previous, "host", items[0]))
	require.False(t, hasDriftItem(previous, "other", items[0]))
}
