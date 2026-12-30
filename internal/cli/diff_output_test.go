package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestPrintDiffs(t *testing.T) {
	task := types.TaskResult{TaskName: "conf", Output: map[string]interface{}{"diff": []interface{}{
		map[string]interface{}{"before_header": "/etc/app", "before": "a\nb\n", "after": "a\nc\n"},
	}}}
	result := &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{{Host: "web1", Tasks: []types.TaskResult{task, {TaskName: "none"}}}}}}}
	var out bytes.Buffer
	printDiffs(&out, result, true)
	assert.Contains(t, out.String(), "--- web1: conf")
	assert.Contains(t, out.String(), "-b\n+c\n")
	assert.NotContains(t, out.String(), "none")
}

func TestPrintDiffsOfTasks(t *testing.T) {
	change := map[string]interface{}{"diff": []interface{}{map[string]interface{}{"before": "a\n", "after": "b\n"}}}
	tasks := []types.TaskResult{{TaskName: "asked", Changed: true, ShowDiff: true, Output: change}, {TaskName: "unasked", Changed: true, Output: change}}
	var out bytes.Buffer
	printDiffs(&out, &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{{Host: "example.com", Tasks: tasks}}}}}, false)
	if s := out.String(); !strings.Contains(s, "example.com: asked") || strings.Contains(s, "unasked") {
		t.Errorf("%s", s)
	}
}
