package engine

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/cache"
	"github.com/onigirazu-cfg/onigirazu/internal/expression"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// runSetup gathers the facts of a host again (setup, gather_facts): the
// host's variables get them, and the result holds the ones filter selects
func (e *ExecutionEngine) runSetup(ctx context.Context, task *types.Task, host, target *types.Host,
	args map[string]interface{}, playResult *types.PlayResult) error {
	start := time.Now()
	result := types.TaskResult{TaskName: task.Name, Host: host.Name, Target: target, Module: task.Module,
		Success: true, Timestamp: start, Output: map[string]interface{}{}}
	factPath, _ := args["fact_path"].(string)
	e.factSourceChanged(*target)
	sf, err := e.factsGatherer.Regather(ctx, *target, factPath)
	if err != nil {
		result.Success, result.Failed = false, true
		result.Error = fmt.Sprintf("failed to gather facts: %v", err)
	} else {
		owner := host
		if task.DelegateFacts {
			owner = target
		}
		facts := hostFacts(*owner, sf)
		e.mergeFacts(ctx, owner.Name, facts)
		result.Output["ansible_facts"] = filterFacts(facts, factFilters(args["filter"]))
	}
	result.Duration = time.Since(start)
	return e.finishTask(ctx, task, host, result, playResult)
}

// factFilters reads setup's filter: a pattern, a list of them, or a
// comma-separated string
func factFilters(value interface{}) []string {
	var out []string
	switch v := value.(type) {
	case string:
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	case []interface{}:
		for _, p := range v {
			out = append(out, factFilters(fmt.Sprint(p))...)
		}
	}
	return out
}

// filterFacts keeps the ansible_ facts whose names match a pattern (all of
// them without patterns)
func filterFacts(facts map[string]interface{}, patterns []string) map[string]interface{} {
	out := map[string]interface{}{}
	for name, value := range facts {
		if !strings.HasPrefix(name, "ansible_") || name == "ansible_facts" {
			continue
		}
		if len(patterns) == 0 {
			out[name] = value
			continue
		}
		for _, p := range patterns {
			if ok, _ := path.Match(p, name); ok || p == name {
				out[name] = value
				break
			}
		}
	}
	return out
}

type factSource struct{ connection, address string }

// The facts cache is keyed by name, even when a play changes the target.
func (e *ExecutionEngine) factSourceChanged(h types.Host) bool {
	e.factsMu.Lock()
	defer e.factsMu.Unlock()
	if e.factSources == nil {
		e.factSources = make(map[string]factSource)
	}
	source := factSource{h.ConnectionType(), h.Address}
	old, known := e.factSources[h.Name]
	e.factSources[h.Name] = source
	return known && old != source
}

type factGatherer interface {
	GatherFacts(context.Context, types.Host) (*cache.SystemFacts, error)
	Regather(context.Context, types.Host, string) (*cache.SystemFacts, error)
	GetCacheStats() cache.FactsCacheStats
	InvalidateCache(string)
}

// cacheableFact reads set_fact's cacheable as ansible-core does: a string
// that is not a true word ("off") is false.
func cacheableFact(value interface{}) bool {
	if s, ok := value.(string); ok {
		return slices.Contains([]string{"y", "yes", "on", "1", "true", "t", "1.0"}, strings.ToLower(strings.TrimSpace(s)))
	}
	return expression.Truthy(value)
}

func factOwner(task *types.Task, host string) string {
	if task.DelegateFacts && task.DelegateTo != "" {
		return task.DelegateTo
	}
	return host
}

// Publish both views together. Never mutate maps retained by a task's
// hostvars snapshot, even when several hosts delegate to the same host.
func (e *ExecutionEngine) mergeFacts(ctx context.Context, host string, values map[string]any) {
	e.mutex.Lock()
	defer e.mutex.Unlock()
	old, _ := e.hostFactsOf(host)
	if view, ok := ctx.Value(inventoryKey{}).(*taskInventory); ok && view.before != nil {
		if view.facts == nil {
			view.facts = map[string]map[string]any{}
		}
		if _, saved := view.facts[host]; !saved {
			view.facts[host] = old
		}
	}
	all := map[string]any{}
	maps.Copy(all, old)
	maps.Copy(all, values)
	nested, _ := old["ansible_facts"].(map[string]any)
	short := map[string]any{}
	maps.Copy(short, nested)
	for k, v := range values {
		if k != "ansible_facts" && !strings.HasPrefix(k, "onigirazu_") {
			short[strings.TrimPrefix(k, "ansible_")] = v
		}
	}
	all["ansible_facts"] = short
	e.setFacts(host, all)
}

func (e *ExecutionEngine) clearFacts(host string) {
	e.mutex.Lock()
	defer e.mutex.Unlock()
	e.setFacts(host, nil)
	e.factsGatherer.InvalidateCache(host)
}
