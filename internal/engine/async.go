package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/asyncjob"
	"github.com/onigirazu-cfg/onigirazu/internal/modules"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func taskLimit(task *types.Task) time.Duration {
	limit := time.Duration(task.Async) * time.Second
	if task.Timeout > 0 && (limit == 0 || task.Timeout < limit) {
		return task.Timeout
	}
	return limit
}

// Apply the shorter deadline to each attempt, including background jobs.
func taskOutcome(result *types.TaskResult, err error, runCtx, ctx context.Context, task *types.Task) error {
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		result.Failed, result.Success = true, false
		if task.Timeout > 0 && taskLimit(task) == task.Timeout {
			result.Error = fmt.Sprintf("task timed out after %s", task.Timeout)
		} else {
			result.Error = fmt.Sprintf("async task did not complete within %d seconds", task.Async)
		}
		return errors.New(result.Error)
	}
	if task.Async == 0 {
		return err
	}
	if result.Output == nil {
		result.Output = map[string]interface{}{}
	}
	result.Output["finished"] = true
	return err
}

// startAsyncJob starts a poll: 0 task in the background and records the
// launch, whose ansible_job_id async_status takes
func (e *ExecutionEngine) startAsyncJob(ctx context.Context, task, moduleTask *types.Task, host *types.Host,
	target types.Host, taskVars map[string]interface{}, playResult *types.PlayResult) error {
	jid, wait := asyncjob.Start(host.Name, func() types.TaskResult {
		runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskLimit(task))
		defer cancel()
		result, err := e.moduleRegistry.ExecuteTask(modules.WithOutput(runCtx, e.output), moduleTask, target, e.expressionVariables(taskVars))
		result.Checked = *moduleTask.CheckMode
		applyDiffKeyword(task, &result)
		if task.PreventDestroy {
			for i := range result.Resources {
				result.Resources[i].PreventDestroy = true
			}
		}
		err = taskOutcome(&result, err, runCtx, ctx, task)
		if err != nil && result.Error == "" {
			result.Failed, result.Success, result.Error = true, false, err.Error()
		}
		return result
	})
	return e.finishTask(ctx, task, host, types.TaskResult{
		TaskName: task.Name, Host: host.Name, Target: &target, Module: task.Module,
		Success: true, Changed: !*moduleTask.CheckMode || modules.InCheckMode(moduleTask.Module, moduleTask.Args), Checked: *moduleTask.CheckMode, Job: wait, Timestamp: time.Now(),
		Output: map[string]interface{}{
			"ansible_job_id": jid, "started": true, "finished": false,
			"results_file": "~/.ansible_async/" + jid,
		},
	}, playResult)
}
