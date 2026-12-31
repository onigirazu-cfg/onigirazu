package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/rollback"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// SafeApply are the rollout options of apply: a canary first batch, a soak
// after it, and rolling back an unhealthy batch
type SafeApply struct {
	Canary       string        // first batch size: a number or a percentage
	CanaryPause  time.Duration // soak after a healthy canary, then check again
	AutoRollback bool          // roll back a batch whose tasks failed, in every play
	Scope        string        // "batch" (default) or "run": what a rollback undoes
}

// Restorer undoes the changes of task results (rollback.RollbackExecutor)
type Restorer func(ctx context.Context, results []types.TaskResult) rollback.RestoreReport

// RolloutObserver is told how the batches of a checked rollout go; an
// observer of the engine that implements it gets these calls
type RolloutObserver interface {
	// phase: start, checking, canary_pause, healthy, unhealthy,
	// rolling_back, rolled_back, stopped
	OnRolloutBatch(phase string, report types.BatchReport)
}

func (e *ExecutionEngine) notifyBatch(phase string, report types.BatchReport) {
	for _, obs := range e.observers {
		if ro, ok := obs.(RolloutObserver); ok {
			ro.OnRolloutBatch(phase, report)
		}
	}
}

// ErrRolledBack ends a run whose unhealthy batch was rolled back
var ErrRolledBack = errors.New("rolled back")

// SetSafeApply sets the rollout options
func (e *ExecutionEngine) SetSafeApply(s SafeApply) {
	e.safe = s
}

// SetRestorer sets how changes are undone when a batch is unhealthy
func (e *ExecutionEngine) SetRestorer(r Restorer) {
	e.restorer = r
}

// RolloutReports are the batches of the run's rollouts
func (e *ExecutionEngine) RolloutReports() []types.BatchReport {
	return e.rolloutReports
}

// rolloutEnabled: the play's batches are checked (health checks, a canary,
// or --auto-rollback)
func (e *ExecutionEngine) rolloutEnabled(play *types.Play) bool {
	return len(play.HealthCheck) > 0 || e.safe.AutoRollback || e.safe.Canary != ""
}

// onUnhealthy is what an unhealthy batch leads to: rollback, stop or continue
func (e *ExecutionEngine) onUnhealthy(play *types.Play) string {
	if play.OnUnhealthy != "" {
		return play.OnUnhealthy
	}
	if len(play.HealthCheck) > 0 || e.safe.AutoRollback {
		return "rollback"
	}
	return "stop"
}

// rolloutBatches are the batch sizes: the play's serial, with --canary as the
// first batch
func (e *ExecutionEngine) rolloutBatches(play *types.Play, total int) ([]int, bool, error) {
	if e.safe.Canary == "" || total == 0 {
		b, err := serialBatches(play.Serial, total)
		return b, false, err
	}
	first, err := batchSize(e.safe.Canary, total)
	if err != nil {
		return nil, false, fmt.Errorf("canary: %w", err)
	}
	if first >= total {
		return []int{total}, true, nil
	}
	rest, err := serialBatches(play.Serial, total-first)
	if err != nil {
		return nil, false, err
	}
	return append([]int{first}, rest...), true, nil
}

// runHealthChecks runs the checks on the hosts still in the run and returns
// the hosts that failed one; checks do not take hosts out of the run
func (e *ExecutionEngine) runHealthChecks(ctx context.Context, checks []types.Task, hosts []types.Host,
	vars map[string]interface{}, result *types.PlayResult) []string {
	bad := map[string]bool{}
	for i := range checks {
		check := checks[i]
		if check.Name == "" {
			check.Name = fmt.Sprintf("health check %d", i+1)
		} else {
			check.Name = "health check: " + check.Name
		}
		var active []types.Host
		for _, h := range e.activeHosts(hosts) {
			if !bad[h.Name] {
				active = append(active, h)
			}
		}
		if len(active) == 0 {
			break
		}
		e.notifyUnplannedTask(ctx, &check, active)
		if err := e.executeTask(ctx, &check, active, vars, result); err != nil {
			var hf *hostsFailedError
			if !errors.As(err, &hf) {
				for _, h := range active {
					bad[h.Name] = true
				}
				continue
			}
			for _, name := range hf.hosts {
				bad[name] = true
			}
		}
	}
	names := make([]string, 0, len(bad))
	for name := range bad {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

type batchHealth struct {
	hosts                 []types.Host
	vars                  map[string]any
	unresolved, unhealthy []string
}

func (e *ExecutionEngine) recheck(ctx context.Context, play *types.Play, health *batchHealth, result *types.PlayResult) []string {
	defer e.enterPlay(play)()
	bad := e.runHealthChecks(ctx, play.HealthCheck, health.hosts, health.vars, result)
	return append(bad, health.unresolved...)
}

// executeRollout runs a play batch by batch; after each batch its health is
// checked, and an unhealthy batch is rolled back (or stops the rollout)
func (e *ExecutionEngine) executeRollout(ctx context.Context, play *types.Play, hosts []types.Host,
	batches []int, canary bool) (*types.PlayResult, error) {
	result := &types.PlayResult{Name: play.Name, PlayName: play.Name, StartTime: time.Now(), Success: true}
	finish := func() {
		result.EndTime = time.Now()
		result.Duration = result.EndTime.Sub(result.StartTime)
	}
	defer func() { e.rolloutPlays = append(e.rolloutPlays, result) }()
	start := 0
	for i, size := range batches {
		batch := hosts[start : start+size]
		start += size
		label := fmt.Sprintf("batch %d/%d", i+1, len(batches))
		if canary && i == 0 {
			label = fmt.Sprintf("canary batch 1/%d", len(batches))
		}
		e.logger.Info("Play '%s': %s (%d hosts)", play.Name, label, len(batch))
		report := types.BatchReport{Play: play.Name, Batch: i + 1, Batches: len(batches),
			Canary: canary && i == 0, Healthy: true}
		for _, h := range batch {
			report.Hosts = append(report.Hosts, h.Name)
		}
		e.notifyBatch("start", report)

		var health batchHealth
		batchResult, err := e.executeBatch(ctx, play, batch, &health)
		if batchResult != nil {
			result.Hosts = append(result.Hosts, batchResult.Hosts...)
			result.Tasks = append(result.Tasks, batchResult.Tasks...)
		}
		if err != nil && (errors.Is(err, ErrStoppedByUser) || ctx.Err() != nil) {
			result.Success = false
			finish()
			return result, err
		}

		unhealthy := e.batchUnhealthy(batch, health.unhealthy)
		reason := ""
		switch {
		case err != nil:
			reason = err.Error()
			unhealthy = report.Hosts
		case len(unhealthy) > 0 && len(health.unhealthy) > 0:
			reason = "health checks failed"
		case len(unhealthy) > 0:
			reason = "tasks failed"
		}

		batchChanges := changesOf(batchResult)
		// a healthy canary soaks, then is checked again
		if len(unhealthy) == 0 && report.Canary && e.safe.CanaryPause > 0 && i < len(batches)-1 && len(play.HealthCheck) > 0 {
			e.logger.Info("Canary healthy; checking again in %s", e.safe.CanaryPause)
			e.notifyBatch("canary_pause", report)
			if werr := e.wait(ctx, e.safe.CanaryPause); werr != nil {
				result.Success = false
				finish()
				return result, werr
			}
			seen := make([]int, len(result.Hosts))
			for hi := range result.Hosts {
				seen[hi] = len(result.Hosts[hi].Tasks)
			}
			again := e.recheck(ctx, play, &health, result)
			checks := types.PlayResult{Hosts: slices.Clone(result.Hosts)}
			for hi, n := range seen {
				checks.Hosts[hi].Tasks = checks.Hosts[hi].Tasks[n:]
			}
			batchChanges = append(batchChanges, changesOf(&checks)...)
			if len(again) > 0 {
				unhealthy, reason = again, "health checks failed after the canary pause"
			}
		}

		if len(unhealthy) == 0 {
			e.logger.Info("Play '%s': %s healthy", play.Name, label)
			e.notifyBatch("healthy", report)
			e.rolloutApplied = append(e.rolloutApplied, batchChanges...)
			e.rolloutReports = append(e.rolloutReports, report)
			continue
		}

		result.Success = false
		report.Healthy = false
		report.UnhealthyHosts = unhealthy
		report.Reason = reason
		action := e.onUnhealthy(play)
		undo := batchChanges
		if e.safe.Scope == "run" {
			undo = append(slices.Clone(e.rolloutApplied), batchChanges...)
		}
		// a task with check_mode: false makes real changes in check mode too
		if action == "rollback" && len(undo) == 0 && e.config != nil && e.config.GetDryRun() {
			action = "stop"
			reason += "; check mode, nothing to roll back"
		}
		e.logger.Warn("Play '%s': %s unhealthy (%s: %s); %s", play.Name, label, reason, strings.Join(unhealthy, ", "), action)
		e.notifyBatch("unhealthy", report)

		switch action {
		case "continue":
			e.rolloutApplied = append(e.rolloutApplied, batchChanges...)
			e.rolloutReports = append(e.rolloutReports, report)
			continue
		case "rollback":
			e.notifyBatch("rolling_back", report)
			e.rollbackBatch(ctx, play, &health, undo, result, &report)
			e.rolloutReports = append(e.rolloutReports, report)
			e.notifyBatch("rolled_back", report)
			finish()
			return result, fmt.Errorf("%s unhealthy (%s): %w", label, reason, ErrRolledBack)
		default: // stop
			e.rolloutReports = append(e.rolloutReports, report)
			e.notifyBatch("stopped", report)
			finish()
			return result, fmt.Errorf("%s unhealthy (%s): rollout stopped", label, reason)
		}
	}
	finish()
	return result, nil
}

// batchUnhealthy are the batch's hosts that failed a task or a health check
func (e *ExecutionEngine) batchUnhealthy(batch []types.Host, unhealthy []string) []string {
	bad := map[string]bool{}
	for _, name := range unhealthy {
		bad[name] = true
	}
	e.mutex.RLock()
	for _, h := range batch {
		if e.failedHosts[h.Name] {
			bad[h.Name] = true
		}
	}
	e.mutex.RUnlock()
	names := make([]string, 0, len(bad))
	for name := range bad {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// changesOf are the changed task results of a batch, in run order, without
// those of tasks in check mode: they changed nothing
func changesOf(r *types.PlayResult) []types.TaskResult {
	if r == nil {
		return nil
	}
	var out []types.TaskResult
	for _, h := range r.Hosts {
		for _, t := range h.Tasks {
			if t.ChangedHost() {
				if t.Host == "" || t.Target != nil {
					t.Host = h.Host
				}
				out = append(out, t)
			}
		}
	}
	return out
}

// settle waits for the background tasks of a play, for a rollback
func settle(play *types.PlayResult) {
	for hi := range play.Hosts {
		for ti := range play.Hosts[hi].Tasks {
			play.Hosts[hi].Tasks[ti].Settle()
		}
	}
}

// rollbackBatch undoes the changes, marks them rolled back in the result,
// and checks the batch's health again
func (e *ExecutionEngine) rollbackBatch(ctx context.Context, play *types.Play, health *batchHealth,
	undo []types.TaskResult, result *types.PlayResult, report *types.BatchReport) {
	if e.restorer == nil {
		report.RollbackErrors = []string{"no rollback available in this run"}
		return
	}
	// a background task must end before its change can be undone
	plays := []*types.PlayResult{result}
	if e.safe.Scope == "run" {
		plays = append(slices.Clone(e.rolloutPlays), result)
	}
	for _, p := range plays {
		settle(p)
	}
	for i := range undo {
		undo[i].Settle()
	}
	undo = slices.DeleteFunc(undo, func(t types.TaskResult) bool { return !t.ChangedHost() })
	e.logger.Warn("Rolling back %d change(s)", len(undo))
	// a new context: a canceled run still puts the batch back
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Minute)
	defer cancel()
	rep := e.restorer(rctx, undo)
	report.RolledBack = true
	report.Undone = rep.Undone
	report.Irreversible = rep.Irreversible
	report.RollbackErrors = rep.Failed
	e.markRolledBack(undo, rep.NotUndone, plays...)
	if len(rep.Irreversible) > 0 {
		e.logger.Warn("Kept (no previous state): %s", strings.Join(rep.Irreversible, "; "))
	}
	for _, f := range rep.Failed {
		e.logger.Error("Rollback failed: %s", f)
	}
	e.logger.Warn("Rolled back %d change(s)", rep.Undone)

	if len(play.HealthCheck) > 0 {
		// the failed hosts are checked again too: they are the ones rolled back
		e.mutex.Lock()
		failed := e.failedHosts
		e.failedHosts = nil
		e.hostsVersion++
		e.mutex.Unlock()
		bad := e.recheck(rctx, play, health, result)
		e.mutex.Lock()
		e.failedHosts = failed
		e.hostsVersion++
		e.mutex.Unlock()
		ok := len(bad) == 0
		report.HealthyAfterRollback = &ok
		if ok {
			e.logger.Info("Health checks pass after the rollback")
		} else {
			e.logger.Error("Health checks still fail after the rollback: %s", strings.Join(bad, ", "))
		}
	}
}

// markRolledBack flags the undone changes in the play result, so the run
// snapshot does not undo them again
func (e *ExecutionEngine) markRolledBack(undo []types.TaskResult, failed []int, results ...*types.PlayResult) {
	type key struct{ host, task string }
	// per task whether each of its changes was undone, in run order; one that
	// could not be put back stays in the snapshot for another try
	undone := map[key][]bool{}
	for i, t := range undo {
		k := key{t.Host, t.TaskName}
		undone[k] = append(undone[k], !slices.Contains(failed, i))
	}
	for _, result := range results {
		for hi := range result.Hosts {
			h := &result.Hosts[hi]
			for ti := range h.Tasks {
				t := &h.Tasks[ti]
				k := key{h.Host, t.TaskName}
				if t.ChangedHost() && len(undone[k]) > 0 {
					t.RolledBack, undone[k] = undone[k][0], undone[k][1:]
				}
			}
		}
	}
}

// wait sleeps for d, or until the run is stopped or canceled
func (e *ExecutionEngine) wait(ctx context.Context, d time.Duration) error {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if e.control != nil && e.control.Stopped() {
			return ErrStoppedByUser
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return nil
}
