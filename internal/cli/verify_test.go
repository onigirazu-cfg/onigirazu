package cli

import (
	"testing"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestVerifyReportHiddenChecks(t *testing.T) {
	task := types.TaskResult{Module: "verify", Failed: true, Output: map[string]interface{}{"censored": "hidden", "passed": 2, "failed": 1}}
	r := buildVerifyReport("play.yml", &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{{Host: "example.com", Tasks: []types.TaskResult{task}}}}}})
	if r.Passed != 2 || r.Failed != 1 || len(r.Errors) > 0 {
		t.Errorf("passed %d, failed %d", r.Passed, r.Failed)
	}
}
