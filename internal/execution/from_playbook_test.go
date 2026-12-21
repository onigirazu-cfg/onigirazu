package execution

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFromPlaybookResultMasksRegisteredSecret(t *testing.T) {
	const secret = `execution-fixture"\&value`
	const host = "192.0.2.10"
	logger.Redact(secret)
	result := &types.PlaybookResult{Failed: true, Plays: []types.PlayResult{{Hosts: []types.HostResult{{
		Host: host, Failed: true, Tasks: []types.TaskResult{
			{TaskName: "check " + secret + " (item 1)", Failed: true, Error: "error " + secret},
			{TaskName: "show value", Module: "debug", Changed: true, Output: map[string]interface{}{
				"msg": []string{secret},
			}},
		},
	}}}}}
	before, err := json.Marshal(result)
	require.NoError(t, err)

	record := FromPlaybookResult(result, "site.yml", "site.yml", time.Now(), time.Second)
	data, err := json.Marshal(record)
	require.NoError(t, err)
	escaped, err := json.Marshal(secret)
	require.NoError(t, err)
	assert.NotContains(t, string(data), secret)
	assert.NotContains(t, string(data), strings.Trim(string(escaped), `"`))
	assert.Contains(t, string(data), "***")
	var decoded ExecutionResult
	require.NoError(t, json.Unmarshal(data, &decoded))
	assert.Equal(t, "failed", decoded.Status)
	assert.Equal(t, 1, decoded.TotalHosts)
	assert.Equal(t, 1, decoded.TotalFailed)
	assert.Equal(t, 1, decoded.TotalSuccess)
	assert.Equal(t, 1, decoded.TotalChanged)
	require.Len(t, decoded.Tasks, 2)
	assert.Equal(t, "check ***", decoded.Tasks[0].Name)
	assert.Equal(t, "failed", decoded.HostResults[host].Status)
	failed := decoded.Tasks[0].HostResults[host]
	assert.Equal(t, host, failed.Hostname)
	assert.Equal(t, "failed", failed.Status)
	assert.Equal(t, "error ***", failed.Error)
	assert.Equal(t, "error ***", failed.Output)
	assert.Equal(t, `["***"]`, decoded.Tasks[1].HostResults[host].Output)

	after, err := json.Marshal(result)
	require.NoError(t, err)
	assert.Equal(t, before, after, "the input result is also used by other consumers")
}

func TestFromPlaybookResultMasksSecretInCachedRecord(t *testing.T) {
	const secret = `cached-fixture"\&value`
	logger.Redact(secret)
	result := &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{{
		Host: "192.0.2.11", Tasks: []types.TaskResult{{TaskName: "check " + secret, Failed: true, Error: secret}},
	}}}}}
	record := FromPlaybookResult(result, "site.yml", "site.yml", time.Now(), time.Second)
	dir := t.TempDir()
	cache, err := NewCacheManagerWithPath(dir)
	require.NoError(t, err)
	require.NoError(t, cache.Save(record))
	escaped, err := json.Marshal(secret)
	require.NoError(t, err)
	for _, path := range []string{record.CacheFile, filepath.Join(dir, "current.json")} {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.NotContains(t, string(data), secret)
		assert.NotContains(t, string(data), strings.Trim(string(escaped), `"`))
		assert.Contains(t, string(data), "***")
	}
}

func TestFromPlaybookResult(t *testing.T) {
	result := &types.PlaybookResult{
		Plays: []types.PlayResult{{
			Name: "web",
			Hosts: []types.HostResult{
				{Host: "a", Success: true, Tasks: []types.TaskResult{
					{TaskName: "copy", Changed: true, Success: true},
					{TaskName: "cmd", Success: true},
				}},
				{Host: "b", Failed: true, Tasks: []types.TaskResult{
					{TaskName: "copy", Success: true},
					{TaskName: "cmd", Failed: true, Error: "exit 1"},
				}},
			},
		}},
		Stats: map[string]interface{}{"a": 1, "b": 2, "c": 3},
	}
	start := time.Now()
	exec := FromPlaybookResult(result, "/p/site.yml", "site.yml", start, time.Second)

	assert.Equal(t, 2, exec.TotalHosts, "hosts, not stats entries")
	require.Len(t, exec.Tasks, 2)
	assert.Equal(t, "copy", exec.Tasks[0].Name)
	assert.Equal(t, 2, exec.Tasks[0].Total)
	assert.Equal(t, 1, exec.Tasks[0].Changed)
	assert.Equal(t, 1, exec.Tasks[1].Failed)
	assert.Equal(t, "failed", exec.Tasks[1].HostResults["b"].Status)
	assert.Equal(t, 3, exec.TotalSuccess)
	assert.Equal(t, 1, exec.TotalFailed)
	assert.Equal(t, "partial_success", exec.Status)

	other := FromPlaybookResult(result, "/p/site.yml", "site.yml", start.Add(time.Millisecond), time.Second)
	assert.NotEqual(t, exec.ExecutionID, other.ExecutionID, "runs within one second get their own id")
}

func TestFromPlaybookResultKeepsTasksWithTheSameName(t *testing.T) {
	res := &types.PlaybookResult{Plays: []types.PlayResult{{Name: "p", Hosts: []types.HostResult{
		{Host: "a", Tasks: []types.TaskResult{
			{TaskName: "debug", Module: "debug", Output: map[string]interface{}{"msg": "one"}},
			{TaskName: "debug", Module: "debug", Skipped: true},
			{TaskName: "fail", Module: "fail", Failed: true, Ignored: true, Error: "boom"},
		}},
		{Host: "b", Tasks: []types.TaskResult{
			{TaskName: "debug", Module: "debug", Output: map[string]interface{}{"msg": "one"}},
			{TaskName: "debug", Module: "debug", Changed: true},
			{TaskName: "fail", Module: "fail"},
		}},
	}}}}
	exec := FromPlaybookResult(res, "p.yml", "p.yml", time.Now(), time.Second)
	if len(exec.Tasks) != 3 {
		t.Fatalf("tasks = %d, want 3", len(exec.Tasks))
	}
	if got := exec.Tasks[0].HostResults["a"].Output; got != "one" {
		t.Errorf("debug output = %q", got)
	}
	if exec.Tasks[1].HostResults["a"].Status != "skipped" || exec.Tasks[1].HostResults["b"].Status != "changed" {
		t.Errorf("second task = %+v", exec.Tasks[1].HostResults)
	}
	if r := exec.Tasks[2].HostResults["a"]; r.Status != "ignored" || r.Output != "boom" {
		t.Errorf("ignored failure = %+v", r)
	}
	if task := exec.Tasks[2]; task.Ignored != 1 || task.Success != 2 || task.Failed != 0 {
		t.Errorf("handled failure counts = ignored %d, success %d, failed %d", task.Ignored, task.Success, task.Failed)
	}
	var out bytes.Buffer
	NewDisplayerWithWriter(DisplayVerbose, false, &out).DisplayExecution(exec)
	for _, want := range []string{"3. ! fail [2/2] (100% success, 1 failed and handled)", "1. ✓ debug [2/2] (100% success)", "Handled: 1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("summary misses %q:\n%s", want, out.String())
		}
	}
	// a run cached before the counter existed still shows the marker
	exec.Tasks[2].Ignored = 0
	out.Reset()
	NewDisplayerWithWriter(DisplayNormal, false, &out).DisplayExecution(exec)
	if !strings.Contains(out.String(), "3. ! fail [2/2] (100% success, 1 failed and handled)") {
		t.Errorf("old cache summary misses the handled marker:\n%s", out.String())
	}
}

// a task's duration is its wall time over hosts and loop items
func TestFromPlaybookResultTaskWallTime(t *testing.T) {
	t0 := time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)
	item := func(at, took time.Duration) types.TaskResult {
		return types.TaskResult{TaskName: "copy (item 1)", TaskKey: "copy", Success: true, Timestamp: t0.Add(at), Duration: took}
	}
	result := &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{
		{Host: "a", Tasks: []types.TaskResult{item(0, 0), item(time.Second, 0), item(2*time.Second, 500*time.Millisecond)}},
		{Host: "b", Tasks: []types.TaskResult{item(100*time.Millisecond, 3*time.Second)}},
	}}}}
	exec := FromPlaybookResult(result, "p", "p", t0, 5*time.Second)
	require.Len(t, exec.Tasks, 1)
	assert.Equal(t, 4, exec.Tasks[0].Total)
	assert.Equal(t, "copy", exec.Tasks[0].Name)
	assert.Equal(t, t0, exec.Tasks[0].StartTime)
	assert.Equal(t, t0.Add(3100*time.Millisecond), exec.Tasks[0].EndTime)
	assert.Equal(t, 3100*time.Millisecond, exec.Tasks[0].Duration)
}

// The loop suffix goes first: a secret can be a part of it
func TestFromPlaybookResultStripsLoopSuffixBeforeMasking(t *testing.T) {
	logger.Redact("(item 7")
	result := &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{{
		Host: "192.0.2.12", Tasks: []types.TaskResult{{TaskName: "check (item 7)", Success: true}},
	}}}}}
	record := FromPlaybookResult(result, "site.yml", "site.yml", time.Now(), time.Second)
	require.Len(t, record.Tasks, 1)
	assert.Equal(t, "check", record.Tasks[0].Name)
}
