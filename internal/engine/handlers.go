package engine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// Handlers, as in Ansible: a task that changed something notifies handlers
// for its host; notified handlers run in the order they are defined, only on
// the hosts that notified them, after pre_tasks, after roles and tasks, after
// post_tasks, and at meta: flush_handlers. meta: end_host and end_play stop
// hosts for the rest of the play.

type handlerEntry struct {
	task types.Task
	vars map[string]interface{}
}

type playHandlers struct {
	mu       sync.Mutex
	entries  []handlerEntry
	notified map[string]map[string]bool // notify name -> hosts
	ended    map[string]bool            // hosts stopped by end_host/end_play
	hosts    []types.Host               // hosts of the play
}

// startPlayHandlers resets the handler state for a play
func (e *ExecutionEngine) startPlayHandlers(hosts []types.Host, handlers []types.Task, vars map[string]interface{}) {
	e.handlers = &playHandlers{
		notified: map[string]map[string]bool{},
		ended:    map[string]bool{},
		hosts:    hosts,
	}
	e.addHandlers(handlers, vars)
}

// addHandlers registers handlers (a role's, with the role's variables)
func (e *ExecutionEngine) addHandlers(handlers []types.Task, vars map[string]interface{}) {
	h := e.handlers
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, t := range handlers {
		h.entries = append(h.entries, handlerEntry{task: t, vars: vars})
	}
}

// notifyHandlers records that host notified the given handlers
func (e *ExecutionEngine) notifyHandlers(names []string, host string) {
	h := e.handlers
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, name := range names {
		if h.notified[name] == nil {
			h.notified[name] = map[string]bool{}
		}
		h.notified[name][host] = true
	}
}

// hostEnded tells whether meta end_host/end_play stopped a host
func (e *ExecutionEngine) hostEnded(host string) bool {
	h := e.handlers
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.ended[host]
}

func (e *ExecutionEngine) endHosts(names ...string) {
	h := e.handlers
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, n := range names {
		h.ended[n] = true
	}
}

// takeNotified returns, per handler entry, the hosts (of the given ones)
// that notified it, and forgets the notifications it hands out; a
// notification no handler answers to yet is kept for a later flush
func (h *playHandlers) takeNotified(hosts []types.Host) [][]types.Host {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([][]types.Host, len(h.entries))
	taken := map[string]map[string]bool{} // notify name -> hosts handed out
	take := func(name, host string) {
		if taken[name] == nil {
			taken[name] = map[string]bool{}
		}
		taken[name][host] = true
	}
	// of handlers with the same name only the first runs, as in Ansible (a
	// role included twice loads its handlers twice)
	seen := map[string]bool{}
	for i, entry := range h.entries {
		byName := !seen[entry.task.Name]
		seen[entry.task.Name] = true
		for _, host := range hosts {
			if h.ended[host.Name] {
				continue
			}
			if byName && h.notified[entry.task.Name][host.Name] {
				out[i] = append(out[i], host)
				take(entry.task.Name, host.Name)
			} else if listensTo(&entry.task, h.notified, host.Name) {
				out[i] = append(out[i], host)
				for _, topic := range listenTopics(&entry.task) {
					take(topic, host.Name)
				}
			}
		}
	}
	for name, hostsOf := range taken {
		for host := range hostsOf {
			delete(h.notified[name], host)
		}
	}
	return out
}

// flushHandlers runs the handlers notified by the given hosts. A handler may
// notify another one, which then runs in a further pass.
func (e *ExecutionEngine) flushHandlers(ctx context.Context, hosts []types.Host, playResult *types.PlayResult) error {
	h := e.handlers
	if h == nil {
		return nil
	}
	// handlers run on the hosts still in the run, or on all with force_handlers
	if !e.forceHandlers {
		hosts = e.activeHosts(hosts)
	}
	for pass := 0; pass < 10; pass++ {
		toRun := h.takeNotified(hosts)
		ran := false
		for i, targets := range toRun {
			if len(targets) == 0 {
				continue
			}
			ran = true
			entry := h.entries[i]
			// a handler of an include with run_once: on the include's host only
			if entry.task.OnceGroup != "" {
				if targets = e.onceHost(entry.task.OnceGroup, targets); len(targets) == 0 {
					continue
				}
			}
			e.logger.Debug("Running handler %s on %d host(s)", entry.task.Name, len(targets))
			e.notifyUnplannedTask(ctx, &entry.task, targets)
			if err := e.executeTask(ctx, &entry.task, targets, entry.vars, playResult); err != nil && !entry.task.IgnoreErrors {
				return fmt.Errorf("handler '%s' failed: %w", entry.task.Name, err)
			}
		}
		if !ran {
			return nil
		}
	}
	return fmt.Errorf("handlers kept notifying each other")
}

// metaAction is the action of a meta task: "meta: flush_handlers"
func metaAction(task *types.Task) string {
	for _, key := range []string{"free_form", "_raw_params", "action"} {
		if s, ok := task.Args[key].(string); ok {
			return s
		}
	}
	return ""
}

// runMeta performs a per-host meta action; flush_handlers is handled for all
// hosts of the task in executeTask
func (e *ExecutionEngine) runMeta(ctx context.Context, task *types.Task, host *types.Host, playResult *types.PlayResult) error {
	result := types.TaskResult{
		TaskName: task.Name, Host: host.Name, Module: "meta", Success: true,
		Output: map[string]interface{}{"msg": metaAction(task)},
	}
	switch action := metaAction(task); action {
	case "noop", "flush_handlers", "clear_host_errors", "refresh_inventory", "reset_connection":
	case "clear_facts":
		// As ansible-core's linear strategy: the first host of the batch
		// still running decides (its condition) and every host of the play
		// loses its facts; the other hosts' runs do nothing.
		e.mutex.Lock()
		first := ""
		batch := e.batchHosts
		if len(batch) == 0 {
			batch = e.playHosts
		}
		for _, name := range batch {
			if !e.failedHosts[name] {
				first = name
				break
			}
		}
		names := append([]string{host.Name}, e.playHosts...)
		e.mutex.Unlock()
		if first == "" || first == host.Name {
			for _, name := range names {
				e.clearFacts(name)
			}
		}
	case "end_host":
		e.endHosts(host.Name)
	case "end_play":
		names := []string{}
		if e.handlers != nil {
			for _, h := range e.handlers.hosts {
				names = append(names, h.Name)
			}
		}
		e.endHosts(append(names, host.Name)...)
	default:
		result.Success, result.Failed = false, true
		result.Error = fmt.Sprintf("unsupported meta action %q", action)
	}
	return e.finishTask(ctx, task, host, result, playResult)
}

// runIncludedRole runs the role of an include_role/import_role task on the
// hosts where its when holds, with the task's vars as role parameters
func (e *ExecutionEngine) runIncludedRole(ctx context.Context, task *types.Task, hosts []types.Host,
	variables map[string]interface{}, playResult *types.PlayResult) error {
	targets := hosts
	// a when that cannot be evaluated fails only its own host; the others
	// still decide for themselves
	var whenErr error
	if task.When != "" {
		targets = nil
		conditionCtx := e.taskInventory(ctx, variables)
		for i := range hosts {
			vars := e.mergeVariables(e.hostVariables(&hosts[i], variables), task.Vars, e.extraVars)
			evalCtx := e.lazyHostContext(conditionCtx, &hosts[i], vars, variables, task.Vars, task.IncludeParams)
			holds, err := e.conditionHolds(evalCtx, task.When, vars)
			if err != nil {
				ferr := e.finishTask(ctx, task, &hosts[i], types.TaskResult{
					TaskName: task.Name, Host: hosts[i].Name, Module: task.Module,
					Failed: true, Error: err.Error(), Timestamp: time.Now(),
				}, playResult)
				if whenErr == nil {
					whenErr = ferr
				}
				continue
			}
			if holds {
				targets = append(targets, hosts[i])
			}
		}
	}
	if len(targets) < len(hosts) {
		// the hosts that skip the role keep what it manages there
		in := map[string]bool{}
		for _, h := range targets {
			in[h.Name] = true
		}
		for _, h := range hosts {
			if !in[h.Name] {
				e.keepScopeFor(task.Key, h.Name)
			}
		}
	}
	if len(targets) == 0 {
		return whenErr
	}
	for _, h := range targets {
		e.reached(task, h.Name)
	}
	parent := e.scope
	e.scope = task.Key
	defer func() { e.scope = parent }()
	role := *task.IncludedRole
	role.Params = e.mergeVariables(role.Params, task.Vars)
	if err := e.executeRoleWithDependencies(ctx, &role, targets, variables, playResult, task); err != nil {
		return err
	}
	return whenErr
}

// listensTo tells whether host notified one of the handler's listen topics
// listenTopics are the names a handler listens to (listen: one or a list)
func listenTopics(t *types.Task) []string {
	topics := t.Listens
	if len(topics) == 0 && t.Listen != "" {
		topics = []string{t.Listen}
	}
	return topics
}

func listensTo(t *types.Task, notified map[string]map[string]bool, host string) bool {
	for _, topic := range listenTopics(t) {
		if notified[topic][host] {
			return true
		}
	}
	return false
}
