package cli

import (
	"bytes"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/managed"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/assert"
)

func TestPrintDiffsMasksRegisteredSecret(t *testing.T) {
	const secret = "diff-report-fixture"
	const host = secret + ".example.com"
	logger.Redact(secret)
	result := &types.PlaybookResult{Plays: []types.PlayResult{{Hosts: []types.HostResult{{
		Host: host, Tasks: []types.TaskResult{{
			TaskName: "copy " + secret, Output: map[string]interface{}{"diff": []interface{}{
				map[string]interface{}{"before": "old\n", "after": secret + "\n"},
			}},
		}},
	}}}}}
	var out bytes.Buffer
	printDiffs(&out, result, true)
	assert.Contains(t, out.String(), "--- "+host+": copy ***\n")
	assert.Contains(t, out.String(), "-old\n+***\n")
}

func TestPrintOrphansMasksRegisteredSecret(t *testing.T) {
	const secret = "orphan-report-fixture"
	const host = secret + ".example.com"
	logger.Redact(secret)
	var out bytes.Buffer
	printOrphans(&out, []types.ManagedOrphan{{
		Host: host, Type: "file", ID: "/tmp/" + secret, Task: "copy " + secret, Action: managed.ActionDestroy,
	}})
	assert.Contains(t, out.String(), "file /tmp/*** on "+host+":")
	assert.Contains(t, out.String(), "[was: copy ***]")
}

func TestPrintRolloutMasksRegisteredSecret(t *testing.T) {
	const secret = "rollout-report-fixture"
	const host = secret + ".example.com"
	logger.Redact(secret)
	var out bytes.Buffer
	printRollout(&out, []types.BatchReport{{
		Batch: 1, Batches: 1, Hosts: []string{host}, UnhealthyHosts: []string{host}, Reason: "check " + secret,
		RolledBack: true, Irreversible: []string{"file " + secret}, RollbackErrors: []string{"error " + secret},
	}})
	assert.Contains(t, out.String(), "("+host+"): unhealthy, check ***: "+host+"\n")
	assert.Contains(t, out.String(), "kept (no previous state): file ***\n")
	assert.Contains(t, out.String(), "NOT undone: error ***\n")
}
