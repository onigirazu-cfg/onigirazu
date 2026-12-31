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

func TestSettleTakesTheResourcesOfABackgroundTask(t *testing.T) {
	file := types.ManagedResource{Type: "file", ID: "/a", Before: map[string]any{"kind": "file", "content": "secret"}}
	launch := func(done types.TaskResult) types.TaskResult {
		return types.TaskResult{Changed: true, Job: func(context.Context) (types.TaskResult, bool) { return done, true }}
	}

	r := launch(types.TaskResult{Resources: []types.ManagedResource{file}})
	r.Settle(t.Context())
	assert.Equal(t, []types.ManagedResource{file}, r.Resources)
	assert.False(t, r.ModuleFailed)

	r = launch(types.TaskResult{Failed: true})
	r.Settle(t.Context())
	assert.True(t, r.ModuleFailed)

	r = censored(launch(types.TaskResult{Before: file.Before, Resources: []types.ManagedResource{file}}))
	r.Settle(t.Context())
	assert.Nil(t, r.Before)
	assert.Equal(t, []types.ManagedResource{{Type: "file", ID: "/a"}}, r.Resources)
}
