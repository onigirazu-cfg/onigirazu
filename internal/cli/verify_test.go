package cli

import (
	"testing"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestVerifyReportHiddenChecks(t *testing.T) {
	task := types.TaskResult{Module: "verify", Success: true, Output: map[string]interface{}{"censored": "hidden"}}
	r := buildVerifyReport("play.yml", &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{{Host: "example.com", Tasks: []types.TaskResult{task}}}}}})
	if r.Passed != 1 || r.Failed != 0 {
		t.Errorf("passed %d, failed %d", r.Passed, r.Failed)
	}
}
