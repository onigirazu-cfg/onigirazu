package engine

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestSettleTakesTheChangeOfABackgroundTask(t *testing.T) {
	before := map[string]any{"kind": "absent", "path": "/a"}
	for name, tc := range map[string]struct {
		done types.TaskResult
		want bool
	}{
		"changed":              {types.TaskResult{Changed: true, Before: before}, true},
		"changed, then failed": {types.TaskResult{Changed: true, Failed: true, Before: before}, true},
		"unchanged":            {types.TaskResult{}, false},
		"check mode":           {types.TaskResult{Changed: true, Checked: true}, false},
	} {
		t.Run(name, func(t *testing.T) {
			play := &types.PlayResult{Hosts: []types.HostResult{{Host: "h", Tasks: []types.TaskResult{
				{Host: "h", Changed: true, Job: func(context.Context) (types.TaskResult, bool) { return tc.done, true }},
			}}}}
			play.Hosts[0].Tasks[0].Settle(t.Context())
			got := play.Hosts[0].Tasks[0]
			assert.Nil(t, got.Job)
			assert.True(t, got.Changed, "the launch is shown as a change")
			assert.Equal(t, tc.want, got.ChangedHost())
			assert.Len(t, changesOf(play), map[bool]int{true: 1}[tc.want])
		})
	}
}
