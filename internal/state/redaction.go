package state

import (
	"slices"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// scrubStateResults copies historical results for storage. The diff and state
// commands find entries by play and task name and by args_hash, so those values,
// task keys and resource identities must survive saving.
func scrubStateResults(state *types.State) *types.State {
	if state == nil {
		return nil
	}
	out := *state
	out.Results = slices.Clone(out.Results)
	for i := range out.Results {
		play := &out.Results[i]
		play.Tasks = scrubStateTasks(play.Tasks)
		play.Hosts = slices.Clone(play.Hosts)
		for j := range play.Hosts {
			play.Hosts[j].Tasks = scrubStateTasks(play.Hosts[j].Tasks)
		}
	}
	return &out
}

func scrubStateTasks(tasks []types.TaskResult) []types.TaskResult {
	out := slices.Clone(tasks)
	for i := range out {
		task := &out[i]
		task.Error = logger.Scrub(task.Error)
		if task.Output == nil {
			continue
		}
		output := make(map[string]interface{}, len(task.Output))
		for key, value := range task.Output {
			if key != "args_hash" {
				value = logger.ScrubCopy(value)
			}
			output[key] = value
		}
		task.Output = output
	}
	return out
}
