package rollback

import (
	"context"
	"fmt"
	"slices"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// RestoreReport says what a rollback of task results did
type RestoreReport struct {
	Undone       int      // changes put back
	Failed       []string // changes that could not be put back, with the reason
	Irreversible []string // changes kept: no previous state
	NotUndone    []int    // indexes of the results behind Failed and Irreversible
}

// RestoreResults undoes the changes of task results in the middle of a run
// (a batch that broke the service), newest first, with the operations a run
// snapshot would hold. Unchanged results are skipped.
func (re *RollbackExecutor) RestoreResults(ctx context.Context, results []types.TaskResult) RestoreReport {
	var report RestoreReport
	failed := map[[3]string][]int{} // resource -> its results in NotUndone
	for i, t := range slices.Backward(results) {
		if !t.ChangedHost() {
			continue
		}
		res, ok := ResourceFromResult(t, t.Host, i+1)
		if !ok || !res.Reversible || res.RollbackOp == nil {
			report.Irreversible = append(report.Irreversible, fmt.Sprintf("%s: %s (%s)", t.Host, t.TaskName, t.Module))
			report.NotUndone = append(report.NotUndone, i)
			continue
		}
		key := [3]string{res.Host, res.Type, res.Identifier}
		if real, _ := res.State["real_path"].(string); real != "" {
			key[2] = real
		}
		if err := re.executeRollbackOperation(ctx, &res, t.Target); err != nil {
			if kept, ok := err.(*KeptError); ok {
				report.Irreversible = append(report.Irreversible, fmt.Sprintf("%s: %s: %s", res.Host, res.Identifier, kept.Reason))
				report.NotUndone = append(report.NotUndone, i)
				continue
			}
			report.Failed = append(report.Failed, fmt.Sprintf("%s: %s: %v", res.Host, res.Identifier, err))
			report.NotUndone = append(report.NotUndone, i)
			failed[key] = append(failed[key], i)
			continue
		}
		report.Undone++
		// an older state is back: a second try must not bring a newer one
		newer := failed[key]
		report.NotUndone = slices.DeleteFunc(report.NotUndone, func(n int) bool { return slices.Contains(newer, n) })
	}
	slices.Reverse(report.Irreversible) // list kept changes in play order
	return report
}
