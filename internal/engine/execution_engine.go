package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"

	"github.com/onigirazu-cfg/onigirazu/internal/asyncjob"
	"github.com/onigirazu-cfg/onigirazu/internal/cache"
	"github.com/onigirazu-cfg/onigirazu/internal/facts"
	"github.com/onigirazu-cfg/onigirazu/internal/hostpattern"
	"github.com/onigirazu-cfg/onigirazu/internal/interfaces"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/managed"
	"github.com/onigirazu-cfg/onigirazu/internal/metrics"
	"github.com/onigirazu-cfg/onigirazu/internal/modules"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/plugins"
	"github.com/onigirazu-cfg/onigirazu/internal/security"
	"github.com/onigirazu-cfg/onigirazu/internal/tagfilter"
	"github.com/onigirazu-cfg/onigirazu/internal/validator"
	"github.com/onigirazu-cfg/onigirazu/internal/winrm"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// ExecutionObserverI is the interface for execution observers (import cycle avoidance)
type ExecutionObserverI interface {
	OnExecutionStart(playbookName string, playCount int, taskCount int)
	OnPlayStart(playName string, playIndex int, totalPlays int)
	OnPlayEnd(playName string, playIndex int, success bool, duration time.Duration)
	OnTaskStart(taskName string, hostName string)
	OnTaskEnd(taskResult *types.TaskResult)
	OnExecutionEnd(result *types.PlaybookResult, duration time.Duration)
	OnError(taskName string, hostName string, error string)
}

// PlayPlanObserver optionally receives the estimated task count per host in a batch.
type PlayPlanObserver interface {
	OnPlayPlan(play string, hosts []string, tasks int)
}

// PlanAdjustObserver optionally receives additions to a host's estimate:
// handlers and health checks are not in it until they run
type PlanAdjustObserver interface {
	OnPlanAdjust(task, host string, delta int)
}

// LoopObserver optionally learns where a loop starts and ends on a host: the
// estimate counts a loop as one task, its items report task ends of their own
type LoopObserver interface {
	OnLoopStart(task, host string, items int)
	OnLoopEnd(task, host string)
}

// ExecutionEngine is the main engine for executing playbooks
type ExecutionEngine struct {
	output io.Writer
	// extra vars (-e) override every other variable; limit (--limit)
	// narrows the hosts of every play
	extraVars map[string]interface{}
	jobData   map[string]bool
	limit     string
	// forceBecome (-b) turns become on for every play
	forceBecome     bool
	forceBecomeUser string
	// startAt (--start-at-task) skips tasks until one with this name;
	// startedAt records that it was reached
	startAt   string
	startedAt bool

	// managed state: task keys assigned in this run, scopes skipped whole,
	// and the scope roles are keyed under (the play, or an include_role)
	declarations []managed.Declaration
	includes     map[uint64]int
	taskKeys     map[string]bool
	keptScopes   []string
	keptFor      map[string][]string
	scope        string
	// hosts every play matched, and how many plays got that far
	// adopt: capture targets in check mode (apply --check --adopt)
	adopt         bool
	targetedHosts map[string]bool
	playsTargeted int
	playsTotal    int

	config interfaces.Config
	// hostSlots bounds the hosts worked on at once (max_concurrency)
	hostSlots chan struct{}
	// hostsVersion changes with playHosts, batchHosts and failedHosts (under
	// mutex); the magic variables built from them are cached by it
	hostsVersion uint64
	magic        magicLists
	// once: the host of each include with run_once in the current batch
	once onceHosts
	// inventoryView: the inventory's hosts and groups for hostvars and
	// groups, read once per playbook run (nothing changes them during it)
	inventoryView     inventorySnapshot
	logger            interfaces.Logger
	stateManager      interfaces.StateManager
	inventoryMgr      interfaces.InventoryManager
	moduleRegistry    interfaces.ModuleRegistry
	templateEngine    interfaces.TemplateEngine
	progressTracker   interfaces.ProgressTracker
	executionPool     interfaces.ExecutionPool
	cacheManager      interfaces.CacheManager
	metricsManager    *metrics.Metrics
	securityValidator *security.SecurityValidator
	factsGatherer     factGatherer
	roleLoader        *parser.RoleLoader
	tagFilter         *tagfilter.Filter

	// Execution context
	variables map[string]interface{}
	facts     map[string]map[string]interface{} // host -> facts
	factsMu   sync.RWMutex
	// host -> variables set at run time by register and set_fact
	hostVars    map[string]map[string]interface{}
	setFactKeys map[string]map[string]bool // host -> set_fact key -> present
	mutex       sync.RWMutex

	// Statistics
	stats *ExecutionStats

	// Observers for execution events
	observers []ExecutionObserverI
	// callback plugins, see callbacks.go
	callbacks []plugins.CallbackPlugin
	// handlers and meta state of the play being run, see handlers.go
	handlers *playHandlers

	// Task defaults for the current play. Plays run one at a time.
	playDefaults   types.Task
	connectionPlay *types.Play
	remoteUser     string // apply -u
	playBecome     becomeSettings
	// environment of the play being executed
	playEnvironment any
	playVariables   map[string]any
	// showDiff asks modules for before/after of their changes (--diff)
	showDiff bool
	// inheritedTags are the tags of the play and of the roles: entry that
	// every task under them has too
	inheritedTags []string
	// failedHosts have left the run (a task failed on them); policy is how
	// the running play treats failures
	failedHosts map[string]bool
	// playHosts are all hosts of the running play, batchHosts those of its
	// current serial batch (ansible_play_hosts_all, ansible_play_batch)
	playHosts  []string
	batchHosts []string
	// checkMode is --check for this run (ansible_check_mode)
	checkMode     bool
	policy        failurePolicy
	forceHandlers bool
	// control pauses and stops the run between tasks (interactive mode)
	control *RunControl
	// resultMu guards the play results that parallel hosts add to
	resultMu sync.Mutex
	// safe apply: canary, health checks and rollback of an unhealthy batch
	safe           SafeApply
	restorer       Restorer
	verifyOnly     bool   // run only the plays' verify: checks (onigirazu verify)
	skipVerify     bool   // the plays' verify: checks do not run (serve check runs)
	freeStrategy   bool   // the play runs with strategy: free
	playThrottle   string // the play's throttle, for tasks without their own
	rolloutApplied []types.TaskResult
	rolloutPlays   []*types.PlayResult // finished plays, a rollback of the run marks them
	rolloutReports []types.BatchReport
}

// SetRunControl lets the caller pause and stop the run between tasks
func (e *ExecutionEngine) SetRunControl(c *RunControl) {
	e.control = c
}

// becomeSettings is the privilege escalation a task runs with
type becomeSettings struct {
	Expr   string
	Become bool
	User   string
	Method string
}

// effectiveBecome applies the play's become settings to a task that does not
// set become itself
func effectiveBecome(task *types.Task, play becomeSettings) becomeSettings {
	if task.BecomeSet && !task.Become && task.BecomeExpr == "" {
		return becomeSettings{} // become: false wins over the play
	}
	if task.Become || task.BecomeExpr != "" {
		return becomeSettings{Become: task.Become, Expr: task.BecomeExpr, User: task.BecomeUser, Method: task.BecomeMethod}
	}
	if !play.Become && play.Expr == "" {
		return becomeSettings{}
	}
	user, method := task.BecomeUser, task.BecomeMethod
	if user == "" {
		user = play.User
	}
	if method == "" {
		method = play.Method
	}
	return becomeSettings{Become: play.Become, Expr: play.Expr, User: user, Method: method}
}

// resolveBecome renders escalation with the same variables as the task.
func (e *ExecutionEngine) resolveBecome(ctx context.Context, task *types.Task, variables map[string]interface{}) (becomeSettings, error) {
	e.mutex.RLock()
	become := effectiveBecome(task, e.playBecome)
	e.mutex.RUnlock()
	for _, field := range []struct {
		name  string
		value *string
	}{{"become_user", &become.User}, {"become_method", &become.Method}} {
		if hasTemplate(*field.value) {
			rendered, err := e.renderEvaluation(ctx, *field.value, variables)
			if err != nil {
				return becomeSettings{}, fmt.Errorf("%s: %w", field.name, err)
			}
			*field.value = rendered
		}
	}
	if become.Expr == "" {
		return become, nil
	}
	rendered, err := e.renderEvaluation(ctx, become.Expr, variables)
	if err != nil {
		return becomeSettings{}, fmt.Errorf("become %q: %w", become.Expr, err)
	}
	switch strings.ToLower(strings.TrimSpace(rendered)) {
	case "true", "yes", "on", "y", "1":
		become.Become = true
	case "false", "no", "off", "n", "0", "":
		become.Become = false
	default:
		return becomeSettings{}, fmt.Errorf("become %q is not a boolean (rendered %q)", become.Expr, rendered)
	}
	become.Expr = ""
	return become, nil
}

// ExecutionStats holds execution statistics
type ExecutionStats struct {
	StartTime       time.Time
	EndTime         time.Time
	TotalTasks      int
	CompletedTasks  int
	SuccessfulTasks int
	FailedTasks     int
	ChangedTasks    int
	SkippedTasks    int
	HostStats       map[string]*HostStats
	mutex           sync.RWMutex
}

// HostStats holds per-host statistics
type HostStats struct {
	TotalTasks      int
	CompletedTasks  int
	SuccessfulTasks int
	FailedTasks     int
	ChangedTasks    int
	SkippedTasks    int
	LastTaskTime    time.Time
}

// NewExecutionEngine creates a new execution engine
func NewExecutionEngine(
	config interfaces.Config,
	logger interfaces.Logger,
	stateManager interfaces.StateManager,
	inventoryMgr interfaces.InventoryManager,
	moduleRegistry interfaces.ModuleRegistry,
	templateEngine interfaces.TemplateEngine,
	progressTracker interfaces.ProgressTracker,
	executionPool interfaces.ExecutionPool,
	cacheManager interfaces.CacheManager,
) *ExecutionEngine {
	// Create default tag filter (no filtering)
	defaultFilter, _ := tagfilter.New("", "")

	var hostSlots chan struct{}
	if config != nil && config.GetMaxConcurrency() > 0 {
		hostSlots = make(chan struct{}, config.GetMaxConcurrency())
	}
	return &ExecutionEngine{
		output:            os.Stdout,
		hostSlots:         hostSlots,
		config:            config,
		logger:            logger,
		stateManager:      stateManager,
		inventoryMgr:      inventoryMgr,
		moduleRegistry:    moduleRegistry,
		templateEngine:    templateEngine,
		progressTracker:   progressTracker,
		executionPool:     executionPool,
		cacheManager:      cacheManager,
		metricsManager:    metrics.NewMetrics(),
		securityValidator: security.NewSecurityValidator(security.DefaultSecurityConfig()),
		factsGatherer:     facts.NewGatherer(),
		roleLoader:        parser.NewRoleLoader(logger, "playbooks/roles"),
		tagFilter:         defaultFilter,
		variables:         make(map[string]interface{}),
		facts:             make(map[string]map[string]interface{}),
		setFactKeys:       make(map[string]map[string]bool),
		hostVars:          make(map[string]map[string]interface{}),
		stats: &ExecutionStats{
			HostStats: make(map[string]*HostStats),
		},
		observers: make([]ExecutionObserverI, 0),
	}
}

// SetFactsCache sets the cache shared by runs with matching cache settings.
func (e *ExecutionEngine) SetFactsCache(fc *cache.FactsCache) {
	e.factsGatherer = facts.NewGathererWithCache(fc)
}

// SetOutput sets the writer for task output.
func (e *ExecutionEngine) SetOutput(out io.Writer) {
	if out == nil {
		out = os.Stdout
	}
	e.output = out
}

// SetTagFilter sets the tag filter for this execution engine
// SetMetrics makes the engine count into m (the instance the metrics server
// serves) instead of its own
func (e *ExecutionEngine) SetMetrics(m *metrics.Metrics) {
	if m != nil {
		e.metricsManager = m
	}
}

func (e *ExecutionEngine) SetTagFilter(filter *tagfilter.Filter) {
	if filter != nil {
		e.tagFilter = filter
	}
}

// AttachObserver attaches an observer to receive execution events
func (e *ExecutionEngine) AttachObserver(observer ExecutionObserverI) {
	if observer != nil {
		e.observers = append(e.observers, observer)
	}
}

// notifyExecutionStart notifies observers of execution start
func (e *ExecutionEngine) notifyExecutionStart(playbookName string, playCount int, taskCount int) {
	for _, obs := range e.observers {
		obs.OnExecutionStart(playbookName, playCount, taskCount)
	}
}

// countPlaybookTasks counts the total number of tasks in a playbook
func (e *ExecutionEngine) countPlaybookTasks(playbook *types.Playbook) int {
	totalTasks := 0
	for _, play := range playbook.Plays {
		totalTasks += len(play.Tasks)
	}
	return totalTasks
}

// notifyPlayStart notifies observers of play start
func (e *ExecutionEngine) notifyPlayStart(playName string, playIndex int, totalPlays int) {
	for _, obs := range e.observers {
		obs.OnPlayStart(playName, playIndex, totalPlays)
	}
}

// countPlayTasks estimates task completions per host, excluding handlers and
// checks; tasks the tag filter drops emit nothing and are not counted
func (e *ExecutionEngine) countPlayTasks(ctx context.Context, play *types.Play) int {
	total := e.countPlannedTasks(ctx, play.PreTasks, play.Tags) + e.countPlannedTasks(ctx, play.Tasks, play.Tags) + e.countPlannedTasks(ctx, play.PostTasks, play.Tags)
	for i, role := range play.RoleObjects {
		tags := play.Tags
		if i < len(play.Roles) {
			tags = append(append([]string{}, play.Tags...), play.Roles[i].Tags...)
		}
		total += e.countRoleTasks(ctx, role, tags)
	}
	return total
}

// countRoleTasks counts the role and its meta dependencies, in the order
// executeRoleWithDependencies runs them
func (e *ExecutionEngine) countRoleTasks(ctx context.Context, role *types.Role, tags []string) int {
	if role == nil {
		return 0
	}
	order := []*types.Role{role}
	if e.roleLoader != nil {
		if resolved, err := e.roleLoader.ResolveDependencyOrder(ctx, role); err == nil {
			order = resolved
		}
	}
	total := 0
	for _, r := range order {
		total += e.countPlannedTasks(ctx, r.PreTasks, tags) + e.countPlannedTasks(ctx, r.Tasks, tags) + e.countPlannedTasks(ctx, r.PostTasks, tags)
	}
	return total
}

func (e *ExecutionEngine) countPlannedTasks(ctx context.Context, tasks []types.Task, inherited []string) int {
	total := 0
	for _, task := range tasks {
		tags := append(append([]string{}, inherited...), task.Tags...)
		switch {
		case len(task.Block) > 0:
			// Blocks emit no task_end of their own; rescue is conditional.
			total += e.countPlannedTasks(ctx, task.Block, tags) + e.countPlannedTasks(ctx, task.Always, tags)
		case e.tagFilter != nil && !e.tagFilter.ShouldRun(tags):
			// the filter drops an include_role before its role is read
		case task.IncludedRole != nil:
			total += e.countRoleTasks(ctx, task.IncludedRole, tags)
		default:
			// Loops emit per item, but their item count is resolved at runtime.
			total++
		}
	}
	return total
}

func (e *ExecutionEngine) notifyPlanAdjust(task, host string, delta int) {
	if delta == 0 {
		return
	}
	for _, obs := range e.observers {
		if planner, ok := obs.(PlanAdjustObserver); ok {
			planner.OnPlanAdjust(task, host, delta)
		}
	}
}

func (e *ExecutionEngine) notifyLoop(task, host string, items int, end bool) {
	for _, obs := range e.observers {
		if loops, ok := obs.(LoopObserver); ok {
			if end {
				loops.OnLoopEnd(task, host)
			} else {
				loops.OnLoopStart(task, host, items)
			}
		}
	}
}

// notifyUnplannedTask adds a task the play estimate leaves out (a handler, a
// health check) to the plan of the hosts it runs on; these run whatever the
// tag filter says
func (e *ExecutionEngine) notifyUnplannedTask(ctx context.Context, task *types.Task, hosts []types.Host) {
	unfiltered := &ExecutionEngine{roleLoader: e.roleLoader}
	n := unfiltered.countPlannedTasks(ctx, []types.Task{*task}, nil)
	for _, host := range hosts {
		e.notifyPlanAdjust(task.Name, host.Name, n)
	}
}

func (e *ExecutionEngine) notifyPlayPlan(ctx context.Context, play *types.Play, hosts []types.Host) {
	names := make([]string, len(hosts))
	for i, host := range hosts {
		names[i] = host.Name
	}
	tasks := 0
	if !e.verifyOnly {
		tasks = e.countPlayTasks(ctx, play)
	}
	for _, obs := range e.observers {
		if planner, ok := obs.(PlayPlanObserver); ok {
			planner.OnPlayPlan(play.Name, names, tasks)
		}
	}
}

// notifyPlayEnd notifies observers of play end
func (e *ExecutionEngine) notifyPlayEnd(playName string, playIndex int, success bool, duration time.Duration) {
	for _, obs := range e.observers {
		obs.OnPlayEnd(playName, playIndex, success, duration)
	}
}

// notifyTaskStart notifies observers of task start
func (e *ExecutionEngine) notifyTaskStart(taskName string, hostName string) {
	for _, obs := range e.observers {
		obs.OnTaskStart(taskName, hostName)
	}
}

// notifyTaskEnd notifies observers of task end
func (e *ExecutionEngine) notifyTaskEnd(taskResult *types.TaskResult) {
	for _, obs := range e.observers {
		obs.OnTaskEnd(taskResult)
	}
}

// notifyExecutionEnd notifies observers of execution end
func (e *ExecutionEngine) notifyExecutionEnd(result *types.PlaybookResult, duration time.Duration) {
	for _, obs := range e.observers {
		obs.OnExecutionEnd(result, duration)
	}
}

// notifyError notifies observers of an error
func (e *ExecutionEngine) notifyError(taskName string, hostName string, error string) {
	for _, obs := range e.observers {
		obs.OnError(taskName, hostName, error)
	}
}

// ExecutePlaybook executes a complete playbook
func (e *ExecutionEngine) ExecutePlaybook(ctx context.Context, playbook *types.Playbook) (*types.PlaybookResult, error) {
	e.logger.Info("Starting playbook execution: %s", playbook.Name)
	e.mutex.Lock()
	e.failedHosts = nil
	e.hostsVersion++
	e.inventoryView.reset(nil, false)
	e.rolloutApplied, e.rolloutPlays = nil, nil
	defer func() { e.rolloutApplied, e.rolloutPlays = nil, nil }()
	e.rolloutReports = nil
	e.taskKeys = nil
	e.declarations = nil
	e.includes = nil
	e.keptScopes = nil
	e.keptFor = nil
	e.targetedHosts = map[string]bool{}
	e.playsTargeted = 0
	e.playsTotal = len(playbook.Plays)
	e.mutex.Unlock()
	scopes := playScopes(playbook.Plays)

	// Record playbook execution start
	e.metricsManager.IncrementPlaybooksExecuted()
	playbookStartTime := time.Now()

	// Initialize execution
	e.initializeExecution()

	// Set playbook variables
	if playbook.Vars != nil {
		e.setVariables(playbook.Vars)
	}

	result := &types.PlaybookResult{
		Name:      playbook.Name,
		StartTime: time.Now(),
		Plays:     make([]types.PlayResult, 0, len(playbook.Plays)),
	}

	// Count total tasks for progress tracking
	totalTaskCount := e.countPlaybookTasks(playbook)

	// Initialize progress tracker with total task count
	e.progressTracker.UpdateProgress(0, totalTaskCount)

	// Notify observers of execution start
	e.notifyExecutionStart(playbook.Name, len(playbook.Plays), totalTaskCount)
	e.callbackPlaybookStart(ctx, playbook)

	// Execute each play
	var patternErr error
	contextCancelled := false
	for i, play := range playbook.Plays {
		// Check for context cancellation (graceful shutdown)
		select {
		case <-ctx.Done():
			e.logger.Warn("Playbook execution canceled: %v", ctx.Err())
			result.Failed = true
			result.Error = "execution canceled: " + ctx.Err().Error()
			contextCancelled = true
		default:
		}

		// Exit loop if context was canceled
		if contextCancelled {
			break
		}

		playStartTime := time.Now()
		e.logger.PlayStart(play.Name, i+1, len(playbook.Plays))

		// Notify observers of play start
		e.notifyPlayStart(play.Name, i+1, len(playbook.Plays))
		e.callbackPlayStart(ctx, &play)

		// Record play execution start
		e.metricsManager.IncrementPlaysExecuted()

		e.scope = scopes[i]
		playResult, err := e.executePlay(ctx, &play)
		if err != nil && playResult != nil {
			// keep what the failed play did: the tasks that ran and failed
			playResult.Success = false
			result.Plays = append(result.Plays, *playResult)
		}
		if err != nil {
			e.callbackPlayEnd(ctx, &play, false, time.Since(playStartTime))
			e.logger.Error("Play '%s' failed: %v", play.Name, err)
			result.Failed = true
			result.Error = err.Error()
			if errors.Is(err, hostpattern.ErrInvalid) {
				patternErr = err
				break
			}

			// Check if error is due to context cancellation (graceful shutdown)
			if err == context.Canceled || strings.Contains(err.Error(), "context canceled") {
				contextCancelled = true
				break
			}

			// Check if we should continue on failure
			if !play.IgnoreErrors {
				break
			}
			continue // the failed play is already in result.Plays
		}

		result.Plays = append(result.Plays, *playResult)

		// Update overall success status
		if !playResult.Success {
			result.Failed = true
		}

		// Notify observers of play end
		e.notifyPlayEnd(play.Name, i+1, playResult.Success, time.Since(playStartTime))
		e.callbackPlayEnd(ctx, &play, playResult.Success, time.Since(playStartTime))

		e.logger.PlayEnd(play.Name, "", playResult.Success, time.Since(playStartTime))
	}

	// Finalize execution
	// tasks started with poll: 0 finish before the run ends: the connections
	// close with it (each job ends within its async seconds)
	if n := asyncjob.Wait(ctx); n > 0 {
		e.logger.Info("Waited for %d background (poll: 0) task(s)", n)
	}

	for i := range result.Plays {
		for _, h := range result.Plays[i].Hosts {
			for ti := range h.Tasks {
				h.Tasks[ti].Settle(ctx) // for the snapshot
			}
		}
	}

	result.EndTime = time.Now()
	result.Duration = result.EndTime.Sub(result.StartTime)
	result.Stats = e.getExecutionStats()

	// Calculate aggregate task statistics
	totalTasks := 0
	successCount := 0
	failedCount := 0
	changedCount := 0
	skippedCount := 0

	for _, play := range result.Plays {
		// Tasks are stored in Hosts[].Tasks, not in play.Tasks
		for _, host := range play.Hosts {
			for i, task := range host.Tasks {
				if target := task.Target; target != nil {
					h := &types.Host{Name: target.Name, PlayUser: target.PlayUser, PlayPort: target.PlayPort}
					if connection := target.ConnectionType(); connection != "" {
						h.Vars = map[string]any{"ansible_connection": connection}
					}
					host.Tasks[i].Target = h
				}
				totalTasks++
				if task.Failed && task.Ignored {
					successCount++ // handled failures do not count as failed
				} else if task.Failed {
					failedCount++
				} else if task.Skipped {
					skippedCount++
				} else {
					successCount++
					if task.Changed {
						changedCount++
					}
				}
			}
		}
	}

	result.Rollout = e.rolloutReports
	for _, r := range e.rolloutReports {
		if r.RolledBack {
			result.RolledBack = true
		}
	}

	result.TotalTasks = totalTasks
	result.SuccessTasks = successCount
	result.FailedTasks = failedCount
	result.ChangedTasks = changedCount
	result.SkippedTasks = skippedCount

	// Record playbook execution metrics
	e.metricsManager.AddExecutionTime(time.Since(playbookStartTime))

	// Notify observers of execution end
	e.notifyExecutionEnd(result, result.Duration)
	e.callbackPlaybookEnd(ctx, playbook, !result.Failed, result.Duration)

	e.logger.Info("Playbook execution completed: %s (duration: %v, success: %t)",
		playbook.Name, result.Duration, !result.Failed)

	// Return error if context was canceled
	if contextCancelled {
		return result, fmt.Errorf("task execution canceled: %w", ctx.Err())
	}

	return result, patternErr
}

// executePlay executes a single play
func (e *ExecutionEngine) executePlay(ctx context.Context, play *types.Play) (*types.PlayResult, error) {
	// hosts: and serial: may be templates of -e and play vars
	if hasTemplate(play.Hosts) || hasTemplate(play.Serial) {
		vars := e.mergeVariables(e.mergeVariables(e.variables, play.Vars), e.extraVars)
		playCtx := e.lazyHostContext(ctx, &types.Host{}, vars, play.Vars)
		rendered := *play
		if hasTemplate(play.Hosts) {
			out, err := e.templateEngine.Render(playCtx, play.Hosts, vars)
			if err != nil {
				return nil, fmt.Errorf("play '%s': hosts: %w", play.Name, err)
			}
			rendered.Hosts = strings.TrimSpace(out)
		}
		if serial, ok := play.Serial.(string); ok && hasTemplate(serial) {
			out, err := e.templateEngine.Render(playCtx, serial, vars)
			if err != nil {
				return nil, fmt.Errorf("play '%s': serial: %w", play.Name, err)
			}
			rendered.Serial = strings.TrimSpace(out)
		}
		play = &rendered
	}

	hosts, err := e.getPlayHosts(play)
	if err != nil {
		return nil, fmt.Errorf("failed to get hosts for play '%s': %w", play.Name, err)
	}
	e.mutex.Lock()
	// An unrestricted all-host play already has the immutable inventory
	// entries. Connection resolution builds a separate slice.
	if play.Hosts == "all" && e.limit == "" && len(e.failedHosts) == 0 {
		e.inventoryView.reset(hosts, false)
	}
	if e.targetedHosts == nil {
		e.targetedHosts = map[string]bool{}
	}
	e.playHosts = e.playHosts[:0]
	for _, h := range hosts {
		e.targetedHosts[h.Name] = true
		e.playHosts = append(e.playHosts, h.Name)
	}
	e.hostsVersion++
	e.playsTargeted++
	e.mutex.Unlock()
	playScope := e.scope
	e.assignKeys(play.PreTasks, playScope+"/pre_tasks")
	e.assignKeys(play.Tasks, playScope+"/tasks")
	e.assignKeys(play.PostTasks, playScope+"/post_tasks")
	e.assignKeys(play.HealthCheck, playScope+"/health_check")
	e.assignKeys(play.Handlers, playScope+"/handlers")
	for _, role := range play.RoleObjects {
		if role != nil {
			e.assignRoleKeys(role, playScope)
		}
	}
	batches, canary, err := e.rolloutBatches(play, len(hosts))
	if err != nil {
		return nil, fmt.Errorf("play '%s': %w", play.Name, err)
	}
	if e.rolloutEnabled(play) {
		return e.executeRollout(ctx, play, hosts, batches, canary)
	}
	if len(batches) <= 1 {
		return e.executePlayOn(ctx, play, hosts)
	}

	// serial: the whole play runs on one batch of hosts after another; a
	// failed batch stops the rollout
	result := &types.PlayResult{Name: play.Name, PlayName: play.Name, StartTime: time.Now(), Success: true}
	finish := func() {
		result.EndTime = time.Now()
		result.Duration = result.EndTime.Sub(result.StartTime)
	}
	start := 0
	for i, size := range batches {
		batch := hosts[start : start+size]
		start += size
		e.logger.Info("Play '%s': batch %d/%d (%d hosts)", play.Name, i+1, len(batches), len(batch))
		batchResult, err := e.executePlayOn(ctx, play, batch)
		if batchResult != nil {
			result.Hosts = append(result.Hosts, batchResult.Hosts...)
			result.Tasks = append(result.Tasks, batchResult.Tasks...)
			if !batchResult.Success {
				result.Success = false
			}
		}
		if err != nil {
			result.Success = false
			finish()
			return result, fmt.Errorf("batch %d/%d: %w", i+1, len(batches), err)
		}
	}
	finish()
	return result, nil
}

// executePlayOn runs a play on the given hosts
func (e *ExecutionEngine) executePlayOn(ctx context.Context, play *types.Play, hosts []types.Host) (*types.PlayResult, error) {
	return e.executeBatch(ctx, play, hosts, &batchHealth{})
}

func (e *ExecutionEngine) executeBatch(ctx context.Context, play *types.Play, hosts []types.Host, health *batchHealth) (*types.PlayResult, error) {
	defer e.enterPlay(play)()
	e.mutex.Lock()
	e.batchHosts = make([]string, len(hosts))
	for i, h := range hosts {
		e.batchHosts[i] = h.Name
	}
	e.hostsVersion++
	e.mutex.Unlock()
	e.once.reset()

	if len(hosts) == 0 {
		e.logger.Warn("No hosts found for play '%s'", play.Name)
		return &types.PlayResult{
			Name:    play.Name,
			Success: true,
			Hosts:   []types.HostResult{},
		}, nil
	}

	e.logger.Debug("Executing play '%s' on %d hosts", play.Name, len(hosts))

	result := &types.PlayResult{
		Name:      play.Name,
		PlayName:  play.Name,
		StartTime: time.Now(),
		Hosts:     []types.HostResult{},
		Success:   true,
	}

	playVars0 := e.mergeVariables(e.variables, play.Vars, e.extraVars)
	resolved := make([]types.Host, 0, len(hosts))
	connectionErrors := make(map[string]error)
	for _, host := range hosts {
		h, err := e.resolvePlayConnection(ctx, host, playVars0, play)
		if err != nil {
			connectionErrors[host.Name] = err
			health.unresolved = append(health.unresolved, host.Name)
		} else {
			resolved = append(resolved, h)
		}
	}
	health.hosts, health.vars = resolved, playVars0
	e.mutex.Lock()
	e.policy.anyErrorsFatal = play.AnyErrorsFatal
	e.mutex.Unlock()
	if err := e.hostsLeftAfterPreparation(connectionErrors, hosts, result, "Connection variables", "connection variables: ", ""); err != nil {
		result.EndTime = time.Now()
		return result, err
	}
	hosts = resolved

	// Gather facts if enabled (before setting play variables so they can use facts)
	if play.GatherFacts {
		failed := e.gatherFacts(ctx, hosts)
		if play.IgnoreUnreachable {
			maps.DeleteFunc(failed, func(name string, err error) bool {
				skip := isUnreachableError(err.Error())
				if skip {
					e.logger.Warn("host %s is unreachable, continuing without facts (ignore_unreachable)", name)
				}
				return skip
			})
		}
		if err := e.hostsLeftAfterFacts(failed, hosts, result); err != nil {
			result.EndTime = time.Now()
			return result, err
		}
		hosts = e.activeHosts(hosts)
	}

	e.notifyPlayPlan(ctx, play, hosts)

	// Set play variables - merge with facts if available
	playVars := e.mergeVariables(e.variables, play.Vars)

	// templated vars are rendered per host when a task runs (as Ansible
	// does): "/backup/{{ inventory_hostname }}" differs per host
	playVars = e.mergeVariables(playVars, e.extraVars)
	for _, role := range play.RoleObjects {
		if err := e.exposeRole(ctx, role, playVars); err != nil {
			return result, err
		}
		if err := e.exposeImportedRoles(ctx, role.Tasks, playVars); err != nil {
			return result, err
		}
	}
	for _, tasks := range [][]types.Task{play.PreTasks, play.Tasks, play.PostTasks} {
		if err := e.exposeImportedRoles(ctx, tasks, playVars); err != nil {
			return result, err
		}
	}

	if opts := types.ArgumentSpecsEntry(play.ArgumentSpecs, "main"); len(opts) > 0 {
		pv := validator.NewParameterValidator(types.ArgumentSpecOptions(opts))
		if res := pv.ValidateParameters(playVars); !res.Valid {
			msgs := make([]string, 0, len(res.Errors))
			for _, ve := range res.Errors {
				msgs = append(msgs, ve.Parameter+": "+ve.Error)
			}
			return nil, fmt.Errorf("play '%s': argument_specs: %s", play.Name, strings.Join(msgs, "; "))
		}
		for name, def := range types.ArgumentSpecOptions(opts) {
			if _, set := playVars[name]; !set && def.Default != nil {
				playVars[name] = def.Default
			}
		}
	}
	playScope := e.scope
	free, err := playStrategyFree(play.Strategy)
	if err != nil {
		return result, err
	}
	e.freeStrategy, e.playThrottle = free, play.Throttle
	defer func() { e.freeStrategy, e.playThrottle = false, "" }()
	e.startPlayHandlers(hosts, play.Handlers, playVars)
	e.inheritedTags = play.Tags
	defer func() { e.inheritedTags = nil }()
	e.mutex.Lock()
	e.policy = failurePolicy{anyErrorsFatal: play.AnyErrorsFatal, maxFailPct: -1, batchSize: len(hosts)}
	if play.MaxFailPercentage != nil {
		e.policy.maxFailPct = *play.MaxFailPercentage
	}
	e.forceHandlers = play.ForceHandlers
	e.mutex.Unlock()
	defer func() {
		// force_handlers: notified handlers run even when the play failed
		if play.ForceHandlers && e.handlers != nil {
			if err := e.flushHandlers(ctx, hosts, result); err != nil {
				e.logger.Error("Handlers failed: %v", err)
			}
		}
		e.handlers = nil
		e.forceHandlers = false
	}()

	// onigirazu verify: only the verify: checks of the play run
	if e.verifyOnly {
		only := *play
		only.PreTasks, only.Roles, only.RoleObjects, only.Tasks, only.PostTasks = nil, nil, nil, nil, nil
		play = &only
	}
	// As in Ansible: pre_tasks, handlers, roles and tasks, handlers,
	// post_tasks, handlers
	if len(play.PreTasks) > 0 {
		e.logger.Debug("Executing %d pre-tasks for play '%s'", len(play.PreTasks), play.Name)
		if err := e.executeTaskList(ctx, play.PreTasks, hosts, playVars, result); err != nil {
			return result, fmt.Errorf("pre-tasks failed: %w", err)
		}
	}
	if err := e.flushHandlers(ctx, hosts, result); err != nil {
		return result, err
	}

	// Execute roles (with conditional and dependency support)
	if len(play.Roles) > 0 || len(play.RoleObjects) > 0 {
		e.logger.Debug("Executing roles for play '%s'", play.Name)

		// Use Roles (RoleReference) if available, otherwise fallback to RoleObjects
		var roleRefs []types.RoleReference
		if len(play.Roles) > 0 {
			roleRefs = play.Roles
		} else {
			// Convert RoleObjects back to RoleReferences for consistency
			for _, role := range play.RoleObjects {
				roleRefs = append(roleRefs, types.RoleReference{Name: role.Name, Path: role.Path})
			}
		}

		for i, roleRef := range roleRefs {
			e.logger.Debug("Processing role %d/%d: %s", i+1, len(roleRefs), roleRef.Name)

			// Check conditional execution
			if roleRef.When != "" {
				// the role's condition sees the published role defaults and vars
				scope, _ := playVars[roleScopeKey].(roleVariableScope)
				conditionVars := e.mergeVariables(scope.defaults, playVars, scope.vars)
				evalCtx := e.lazyHostContext(ctx, &types.Host{}, conditionVars)
				holds, err := e.conditionHolds(evalCtx, roleRef.When, conditionVars)
				if err != nil {
					return result, fmt.Errorf("role '%s': %w", roleRef.Name, err)
				} else if !holds {
					e.logger.Debug("Skipping role '%s' due to condition", roleRef.Name)
					e.keepScope(playScope + "/role:" + roleRef.Name)
					continue
				}
			}

			// The parser loads roles relative to the playbook (RoleObjects);
			// load here only what it did not
			var role *types.Role
			if i < len(play.RoleObjects) && play.RoleObjects[i] != nil {
				role = play.RoleObjects[i]
			} else {
				var err error
				role, err = e.roleLoader.LoadRole(ctx, roleRef)
				if err != nil {
					e.logger.Error("Failed to load role '%s': %v", roleRef.Name, err)
					e.keepScope(playScope + "/role:" + roleRef.Name)
					if !play.IgnoreErrors {
						return result, fmt.Errorf("failed to load role '%s': %w", roleRef.Name, err)
					}
					result.Success = false
					continue
				}
			}

			// Execute role with dependencies
			if len(roleRef.Vars) > 0 {
				withParams := *role
				withParams.Params = roleRef.Vars
				role = &withParams
			}
			e.inheritedTags = append(append([]string{}, play.Tags...), roleRef.Tags...)
			e.scope = playScope
			var parent *types.Task
			if roleRef.Environment != nil {
				parent = &types.Task{Environment: roleRef.Environment}
			}
			err := e.executeRoleWithDependencies(ctx, role, hosts, playVars, result, parent)
			e.inheritedTags = play.Tags
			if err != nil {
				e.logger.Error("Role '%s' failed: %v", role.Name, err)
				if !play.IgnoreErrors {
					return result, fmt.Errorf("role '%s' failed: %w", role.Name, err)
				}
				result.Success = false
			}
		}
	}

	// Execute main tasks
	if len(play.Tasks) > 0 {
		e.logger.Debug("Executing %d main tasks for play '%s'", len(play.Tasks), play.Name)
		if err := e.executeTaskListWithRetry(ctx, play.Tasks, hosts, playVars, result); err != nil {
			if !play.IgnoreErrors && !play.AnyErrorsFatal {
				return result, fmt.Errorf("main tasks failed: %w", err)
			}
			result.Success = false

			// Handle any_errors_fatal
			if play.AnyErrorsFatal {
				e.logger.Error("Task failed with any_errors_fatal=true, stopping execution")
				return result, fmt.Errorf("task failed with any_errors_fatal: %w", err)
			}
		}
	}

	if err := e.flushHandlers(ctx, hosts, result); err != nil {
		result.Success = false
		if !play.IgnoreErrors {
			return result, err
		}
	}

	// Execute post-tasks
	if len(play.PostTasks) > 0 {
		e.logger.Debug("Executing %d post-tasks for play '%s'", len(play.PostTasks), play.Name)
		if err := e.executeTaskList(ctx, play.PostTasks, hosts, playVars, result); err != nil {
			e.logger.Warn("Post-tasks failed: %v", err)
			// Post-task failures don't fail the play unless explicitly configured
		}
	}

	if err := e.flushHandlers(ctx, hosts, result); err != nil {
		e.logger.Error("Handlers failed: %v", err)
		result.Success = false
		if !play.IgnoreErrors {
			return result, err
		}
	}

	// verify: the goss-style checks of the play, one task on every host
	if len(play.Verify) > 0 && !e.skipVerify {
		// a plain list: the argument renderer walks []interface{} only
		checks := make([]interface{}, len(play.Verify))
		for i, c := range play.Verify {
			checks[i] = c
		}
		check := types.Task{Name: "verify", Module: "verify", Args: map[string]interface{}{"checks": checks}}
		if err := e.executeTask(ctx, &check, e.activeHosts(hosts), playVars, result); err != nil {
			var hf *hostsFailedError
			if !errors.As(err, &hf) {
				return result, fmt.Errorf("verify failed: %w", err)
			}
		}
	}

	// health checks of the batch, for the rollout to decide on
	health.vars = playVars
	if len(play.HealthCheck) > 0 {
		e.notifyBatch("checking", types.BatchReport{Play: play.Name})
		health.unhealthy = e.runHealthChecks(ctx, play.HealthCheck, hosts, playVars, result)
	}

	result.EndTime = time.Now()
	result.Duration = result.EndTime.Sub(result.StartTime)

	return result, nil
}

// executeTaskList executes a list of tasks
func (e *ExecutionEngine) executeTaskList(ctx context.Context, tasks []types.Task, hosts []types.Host,
	variables map[string]interface{}, playResult *types.PlayResult) error {
	// strategy: free — every host runs the list at its own pace, as a block
	// runs on each host; a host stops at its first failure
	if e.freeStrategy && len(hosts) > 1 && len(tasks) > 0 {
		return e.executeBlock(ctx, &types.Task{Name: "strategy: free", Block: tasks}, hosts, variables, playResult)
	}
	for i, task := range tasks {
		// Check for context cancellation (graceful shutdown)
		select {
		case <-ctx.Done():
			e.logger.Debug("Task list execution canceled: %v", ctx.Err())
			return fmt.Errorf("task execution canceled: %w", ctx.Err())
		default:
		}

		e.logger.Debug("Executing task %d/%d: %s (tags: %v)", i+1, len(tasks), task.Name, task.Tags)

		// --start-at-task: skip until the named task (a block only if the task
		// is not inside it)
		if e.startAt != "" && !e.isStarted() {
			if task.Name == e.startAt {
				e.markStarted()
			} else if !containsTask(&task, e.startAt) {
				e.logger.Debug("Skipping task '%s' before --start-at-task", task.Name)
				continue
			}
		}

		// paused: wait; stopped: the run ends here
		if err := e.control.Checkpoint(ctx); err != nil {
			return err
		}

		// hosts a task failed on have left the run
		active := e.activeHosts(hosts)
		if len(active) == 0 {
			return nil
		}
		// a task of an include with run_once: on the include's host only;
		// a failure there is weighed against the whole batch
		batch := active
		if task.OnceGroup != "" {
			if active = e.onceHost(task.OnceGroup, active); len(active) == 0 {
				continue
			}
		}

		// a block filters its own tasks by tag, so it is not filtered here
		if len(task.Block) > 0 {
			if err := e.executeBlock(ctx, &task, active, variables, playResult); err != nil {
				if err = e.continueAfter(ctx, err, batch, playResult); err != nil {
					return fmt.Errorf("block '%s' failed: %w", task.Name, err)
				}
			}
			continue
		}

		// Check if task should be skipped based on tags
		if e.tagFilter != nil && !e.tagFilter.ShouldRun(e.taskTags(&task)) {
			e.logger.Debug("Skipping task '%s' due to tag filter (%s), task tags: %v", task.Name, e.tagFilter.String(), task.Tags)
			e.updateTaskStats("", &task, types.TaskResult{Skipped: true})
			continue
		}

		// when is evaluated per host in executeTaskOnHost

		// Execute task on all hosts
		if err := e.executeTask(ctx, &task, active, variables, playResult); err != nil {
			if err = e.continueAfter(ctx, err, batch, playResult); err != nil {
				return fmt.Errorf("task '%s' failed: %w", task.Name, err)
			}
		}
	}

	return nil
}

// executeTask executes a single task on multiple hosts
func (e *ExecutionEngine) executeTask(ctx context.Context, task *types.Task, hosts []types.Host,
	variables map[string]interface{}, playResult *types.PlayResult) error {
	effective := *task
	effective.InheritDefaults(&e.playDefaults)
	task = &effective
	// Static batch shortcuts. Dynamic actions make these decisions after
	// rendering the selector in the host or loop item's scope.
	dynamic := task.Module == types.DynamicAction
	if !dynamic && task.Module == "meta" && metaAction(task) == "flush_handlers" {
		return e.flushHandlers(ctx, hosts, playResult)
	}
	// import_role passes run_once on to each task of the role, like any
	// keyword of a static import; include_role runs on one host below
	if task.IncludedRole != nil && task.RunOnce && types.ShortModuleName(task.Module) == "import_role" {
		role := *task.IncludedRole
		role.Tasks = make([]types.Task, len(role.Tasks))
		for i, t := range task.IncludedRole.Tasks {
			t.RunOnce = true
			role.Tasks[i] = t
		}
		imported := runOnceTask(task)
		imported.IncludedRole = &role
		return e.runIncludedRole(ctx, imported, hosts, variables, playResult)
	}
	// run_once inside a block: blocks run per host, so the hosts share a
	// registry; the first runs the task, the others wait and take its result
	if task.RunOnce && len(hosts) == 1 {
		if once, ok := ctx.Value(runOnceKey{}).(*sync.Map); ok {
			entry := &runOnceEntry{host: hosts[0].Name, done: make(chan struct{})}
			actual, loaded := once.LoadOrStore(fmt.Sprint(task.Name, "\x00", task.Module, "\x00", task.Args), entry)
			if loaded {
				first, ok := actual.(*runOnceEntry)
				if !ok {
					return fmt.Errorf("run_once: unexpected registry entry %T", actual)
				}
				<-first.done
				if task.Register != "" {
					e.setHostVar(hosts[0].Name, task.Register, e.getHostVar(first.host, task.Register))
				}
				return first.err
			}
			entry.err = e.executeTask(ctx, runOnceTask(task), hosts, variables, playResult)
			close(entry.done)
			return entry.err
		}
	}

	// run_once: the first host runs it, the others get its registered result;
	// add_host runs once per task (per loop item) whatever the hosts, as in
	// Ansible
	if (task.RunOnce || (!dynamic && types.ShortModuleName(task.Module) == "add_host")) && len(hosts) > 1 {
		if err := e.executeTask(ctx, runOnceTask(task), hosts[:1], variables, playResult); err != nil {
			return err
		}
		if task.Register != "" {
			value := e.getHostVar(hosts[0].Name, task.Register)
			for _, h := range hosts[1:] {
				e.setHostVar(h.Name, task.Register, value)
			}
		}
		return nil
	}
	// include_role: with run_once it got here on one host
	if task.IncludedRole != nil {
		return e.runIncludedRole(ctx, task, hosts, variables, playResult)
	}

	ctx = e.taskInventory(ctx, variables)
	view, _ := ctx.Value(inventoryKey{}).(*taskInventory)
	// group_by and add_host can change inventory precedence mid-play.
	// Retain the connection settings frozen at play start.
	e.inventoryView.mu.Lock()
	changed := e.inventoryView.changed
	e.inventoryView.mu.Unlock()
	if changed {
		view.capture()
		hosts = slices.Clone(hosts)
		for i := range hosts {
			if fresh := view.hosts[hosts[i].Name]; fresh != nil {
				vars := e.mergeVariables(fresh.Vars)
				for _, key := range []string{"onigirazu_connection", "ansible_connection"} {
					if v, ok := hosts[i].Vars[key]; ok {
						vars[key] = v
					} else {
						delete(vars, key)
					}
				}
				hosts[i].Vars = vars
			}
		}
	}

	if dynamic && len(hosts) > 1 {
		view.firstHost = hosts[0].Name
	}

	var err error
	switch {
	case task.Loop != nil:
		err = e.executeTaskWithLoop(ctx, task, hosts, variables, playResult)
	// Publish set_fact writes to a shared delegate in inventory order.
	case task.Serial || len(hosts) == 1 || (task.Module == "set_fact" && task.DelegateFacts && task.DelegateTo != "" && !hasTemplate(task.DelegateTo)):
		err = e.executeTaskSerial(ctx, task, hosts, variables, playResult)
	default:
		err = e.executeTaskParallel(ctx, task, hosts, variables, playResult)
	}
	// Only the first host writes addHost. Wait for all workers and the
	// complete loop result before sharing it with hosts that skipped it.
	if err == nil && view.addHost && task.Register != "" {
		value := e.getHostVar(hosts[0].Name, task.Register)
		for _, h := range hosts[1:] {
			if _, wrote := view.before[h.Name]; !wrote {
				e.setHostVar(h.Name, task.Register, value)
			}
		}
	}
	return err
}

// executeTaskSerial executes a task on hosts serially
func (e *ExecutionEngine) executeTaskSerial(ctx context.Context, task *types.Task, hosts []types.Host,
	variables map[string]interface{}, playResult *types.PlayResult) error {
	var failed failures
	for _, host := range hosts {
		// Check for context cancellation (graceful shutdown)
		select {
		case <-ctx.Done():
			e.logger.Debug("Serial task execution canceled: %v", ctx.Err())
			return fmt.Errorf("task execution canceled: %w", ctx.Err())
		default:
		}

		if err := e.executeTaskOnHost(ctx, task, &host, variables, playResult); err != nil {
			if !task.IgnoreErrors {
				failed.add(host.Name, err)
				continue
			}
			e.logger.Warn("Task '%s' failed on host '%s' (ignored): %v", task.Name, host.Name, err)
		}
	}

	return failed.err()
}

// executeTaskParallel executes a task on hosts in parallel
func (e *ExecutionEngine) executeTaskParallel(ctx context.Context, task *types.Task, hosts []types.Host,
	variables map[string]interface{}, playResult *types.PlayResult) error {
	var wg sync.WaitGroup
	var mutex sync.Mutex
	var failed failures
	slots, err := e.throttleSlots(ctx, task, variables)
	if err != nil {
		return err
	}

	for _, host := range hosts {
		// Check for context cancellation before submitting new tasks
		select {
		case <-ctx.Done():
			wg.Wait()
			e.logger.Debug("Parallel task execution canceled: %v", ctx.Err())
			return fmt.Errorf("task execution canceled: %w", ctx.Err())
		default:
		}

		wg.Add(1)

		// Submit to execution pool
		e.executionPool.Submit(func() {
			defer wg.Done()
			ctx, release := e.hostSlot(ctx)
			defer release()
			defer slots.acquire()()

			if err := e.executeTaskOnHost(ctx, task, &host, variables, playResult); err != nil {
				mutex.Lock()
				if !task.IgnoreErrors {
					failed.add(host.Name, err)
				}
				mutex.Unlock()

				if task.IgnoreErrors {
					e.logger.Warn("Task '%s' failed on host '%s' (ignored): %v", task.Name, host.Name, err)
				}
			}
		})
	}

	wg.Wait()
	return failed.err()
}

// withPathPolicy has the modules apply the security policy to expanded paths
func (e *ExecutionEngine) withPathPolicy(ctx context.Context) context.Context {
	return modules.WithPathCheck(ctx, func(t types.Task) error {
		if v := e.securityValidator.ValidateExpandedTask(t); !v.Valid {
			return fmt.Errorf("security validation failed: %s", v.Error())
		}
		return nil
	})
}

// SetSecurityPolicy replaces the security policy tasks are validated against
func (e *ExecutionEngine) SetSecurityPolicy(cfg security.SecurityConfig) {
	e.securityValidator = security.NewSecurityValidator(cfg)
}

// executeTaskOnHost executes a task on a single host
func (e *ExecutionEngine) executeTaskOnHost(ctx context.Context, task *types.Task, host *types.Host,
	variables map[string]interface{}, playResult *types.PlayResult) error {
	if e.hostEnded(host.Name) {
		return nil // meta: end_host / end_play
	}
	e.logger.TaskStart(task.Name, host.Name)

	// Notify observers of task start
	e.notifyTaskStart(task.Name, host.Name)
	e.callbackTaskStart(ctx, task, *host)

	// a task that cannot even start is a failed task: counted, reported and
	// subject to ignore_errors and rescue like any other failure
	failed := func(err error) error {
		return e.finishTask(ctx, task, host, types.TaskResult{
			TaskName: task.Name, Host: host.Name, Module: task.Module,
			Failed: true, Error: err.Error(), Timestamp: time.Now(),
		}, playResult)
	}

	taskVars := e.hostVariables(host, variables)
	maps.Copy(taskVars, task.Vars)
	maps.Copy(taskVars, e.extraVars)
	ctx = e.lazyHostContext(ctx, host, taskVars, variables, task.Vars, task.IncludeParams)
	if task.When != "" {
		holds, err := e.conditionHolds(ctx, task.When, taskVars)
		if err != nil {
			return e.finishTask(ctx, task, host, types.TaskResult{
				TaskName: task.Name, Host: host.Name, Module: task.Module,
				Failed: true, Error: err.Error(), Timestamp: time.Now(),
			}, playResult)
		}
		if !holds {
			e.logger.Debug("Skipping task '%s' on %s: condition is false", task.Name, host.Name)
			return e.finishTask(ctx, task, host, types.TaskResult{
				TaskName: task.Name, Host: host.Name, Module: task.Module,
				Success: true, Skipped: true, Timestamp: time.Now(),
				Output: map[string]interface{}{"skip_reason": "condition is false"},
			}, playResult)
		}
	}

	if task.IncludeError != nil {
		return failed(task.IncludeError)
	}
	if task.Module == "include_role" || task.Module == "include_tasks" {
		return failed(fmt.Errorf("%s: dynamic include targets are unsupported", task.Module))
	}
	if task.Module == "meta" {
		return e.runMeta(ctx, task, host, playResult)
	}

	become, err := e.resolveBecome(ctx, task, taskVars)
	if err != nil {
		return failed(err)
	}

	// Render task arguments with templates
	dynamicAction := task.Module == types.DynamicAction
	renderedTask, err := modules.RenderAction(ctx, e.templateEngine, task, taskVars)
	if err != nil {
		return failed(fmt.Errorf("failed to render task arguments: %w", err))
	}
	task = renderedTask
	renderedArgs := task.Args
	if task.Module == "add_host" {
		if view, ok := ctx.Value(inventoryKey{}).(*taskInventory); ok && view.firstHost != "" {
			if host.Name != view.firstHost {
				return nil
			}
			view.addHost = true
		}
	}
	if task.Module == "meta" {
		if metaAction(task) == "flush_handlers" {
			return e.flushHandlers(ctx, []types.Host{*host}, playResult)
		}
		return e.runMeta(ctx, task, host, playResult)
	}

	resolveRoleSource(task.Module, renderedArgs)
	// delegate_to: the module runs on another host with this host's variables;
	// the result stays recorded for this host
	target := *host
	if task.DelegateTo != "" {
		delegate, err := e.renderEvaluation(ctx, task.DelegateTo, taskVars)
		if err != nil {
			return failed(fmt.Errorf("delegate_to: %w", err))
		}
		task.DelegateTo = strings.TrimSpace(delegate)
		target, err = e.delegateHost(ctx, task.DelegateTo, variables)
		if err != nil {
			return failed(fmt.Errorf("delegate_to: %w", err))
		}
	}

	environment, err := e.resolveEnvironment(ctx, task.Environment, taskVars)
	if err != nil {
		return failed(err)
	}
	// Perform security validation
	taskForValidation := types.Task{
		Timeout:     task.Timeout,
		Environment: environment,
		Name:        task.Name,
		Module:      task.Module,
		Args:        renderedArgs,
	}
	if task.DelegateTo != "" {
		if err := e.securityValidator.ValidateHostAccess(*host); err != nil {
			e.metricsManager.IncrementErrorByType("security_validation")
			return failed(fmt.Errorf("security validation failed: %w", err))
		}
	}
	if err := e.securityValidator.ValidateHostAccess(target); err != nil {
		e.metricsManager.IncrementErrorByType("security_validation")
		return failed(fmt.Errorf("security validation failed: %w", err))
	}
	validationResult := e.securityValidator.ValidateTask(taskForValidation)
	if !validationResult.Valid {
		e.metricsManager.IncrementErrorByType("security_validation")
		return failed(fmt.Errorf("security validation failed: %s", validationResult.Error()))
	}
	ctx = e.withPathPolicy(ctx)

	if task.Module == "setup" || task.Module == "gather_facts" {
		target.Environment = taskForValidation.CommandEnvironment()
		target.Become, target.BecomeUser, target.BecomeMethod = become.Become, become.User, become.Method
		if task.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, task.Timeout)
			defer cancel()
		}
		return e.runSetup(ctx, task, host, &target, renderedArgs, playResult)
	}

	// Create execution context (for future use)
	_ = &types.ExecutionContext{
		Host:      host,
		Task:      task,
		Variables: taskVars,
		Facts:     nil,
	}

	// check mode: --check, unless the task says check_mode: false; a task with
	// check_mode: true is checked in any run
	check := e.config.GetDryRun()
	if task.CheckMode != nil {
		check = *task.CheckMode
	}

	// Execute with retry logic: retries count extra attempts; with until the
	// task repeats until the condition holds (3 attempts unless retries is set)
	var result types.TaskResult
	retries, retryDelay := task.Retries, task.Delay
	if task.RetriesExpr != "" {
		rendered, err := e.renderEvaluation(ctx, task.RetriesExpr, taskVars)
		if err != nil {
			return failed(err)
		}
		n, convErr := strconv.Atoi(strings.TrimSpace(rendered))
		if convErr != nil {
			return failed(fmt.Errorf("retries %q is not a number", task.RetriesExpr))
		}
		retries = n
	}
	if task.DelayExpr != "" {
		rendered, err := e.renderEvaluation(ctx, task.DelayExpr, taskVars)
		if err != nil {
			return failed(err)
		}
		d, parseErr := time.ParseDuration(strings.TrimSpace(rendered))
		if parseErr != nil {
			secs, numErr := strconv.ParseFloat(strings.TrimSpace(rendered), 64)
			if numErr != nil {
				return failed(fmt.Errorf("delay %q is not a duration", task.DelayExpr))
			}
			d = time.Duration(secs * float64(time.Second))
		}
		retryDelay = d
	}
	maxAttempts := max(retries, 0) + 1
	if task.Until != "" && retries == 0 {
		maxAttempts = 3
	}

	// Record task execution start
	e.metricsManager.IncrementTasksExecuted()
	e.metricsManager.IncrementModuleUsage(task.Module)
	taskStartTime := time.Now()

	moduleCtx := ctx
	module := types.ShortModuleName(strings.TrimSpace(task.Module))
	// External modules consume task variables through the plain _vars map.
	if _, builtin := modules.ModuleArgs[module]; !builtin {
		for _, k := range slices.Sorted(maps.Keys(task.Vars)) {
			if v, ok := expression.Scope(ctx)[k]; ok {
				value, err := expression.Finalize(v)
				if err != nil {
					return failed(fmt.Errorf("task var %s: %w", k, err))
				}
				taskVars[k] = value
			}
		}
	}
	if module == "template" && task.DelegateTo != "" && renderedArgs["src"] != nil {
		// Delegate-only names belong to the template, never result conditions.
		delegate := e.hostVariables(&target, nil)
		delegateCtx := e.lazyHostContext(ctx, &target, delegate)
		maps.Copy(delegate, expression.Scope(delegateCtx))
		local := maps.Clone(expression.Scope(ctx))
		for k := range target.Vars {
			_, exists := taskVars[k]
			if _, bound := local[k]; !exists && !bound {
				local[k] = delegate[k]
			}
		}
		moduleCtx = expression.WithScope(ctx, local)
	}

	showDiff := e.showDiff
	if task.ShowDiff != nil {
		showDiff = *task.ShowDiff
	}
	moduleTask := &types.Task{
		Name:              task.Name,
		Module:            task.Module,
		Args:              renderedArgs,
		Become:            become.Become,
		BecomeUser:        become.User,
		BecomeMethod:      become.Method,
		CheckMode:         &check,
		Timeout:           task.Timeout,
		IgnoreUnreachable: task.IgnoreUnreachable,
		Environment:       environment,
		Diff:              showDiff,
		Capture:           e.adopt,
		NoLog:             task.NoLog,
	}

	// async with poll: 0 starts the task in the background; async_status
	// reports on it by the job id. The run waits for such jobs at its end.
	if task.Async > 0 && task.PollSet && task.Poll == 0 {
		return e.startAsyncJob(moduleCtx, task, moduleTask, host, target, taskVars, playResult)
	}

	changedEarlier := false
	var before map[string]any // found by the first attempt that changed the host
	var firstSeq int64
	resultBound := false
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		// async: the task may run at most that many seconds (Ansible polls
		// it every poll seconds; here the connection waits for it)
		runCtx, cancelRun := moduleCtx, context.CancelFunc(func() {})
		if limit := taskLimit(task); limit > 0 {
			runCtx, cancelRun = context.WithTimeout(moduleCtx, limit)
		}
		result, err = e.moduleRegistry.ExecuteTask(modules.WithOutput(runCtx, e.output), moduleTask, target, e.expressionVariables(taskVars))
		if module != "async_status" { // it never counts as a change
			result.Checked = check
		}
		if changedEarlier {
			result.Before, result.ChangedEarlier, result.Seq = before, true, firstSeq
		} else if result.Changed && !result.Checked && (!result.Failed || result.Before != nil) {
			before, changedEarlier, firstSeq = result.Before, true, result.Seq
		}
		applyDiffKeyword(task, &result)
		err = taskOutcome(&result, err, runCtx, moduleCtx, task)
		cancelRun()
		// refused by the policy, as before the run: no retry, no failed_when
		if refused := (modules.PathCheckError{}); errors.As(err, &refused) {
			e.metricsManager.IncrementErrorByType("security_validation")
			return failed(refused)
		}
		// a skipped task (check mode the module does not support) has
		// nothing to retry, as in Ansible
		if result.Skipped && err == nil {
			break
		}
		// Ansible records how many attempts an until loop took
		if task.Until != "" && err == nil {
			if result.Output == nil {
				result.Output = map[string]interface{}{}
			}
			result.Output["attempts"] = attempt
			attemptCtx, untilVars := e.resultScope(ctx, host, task, variables, result)
			holds, condErr := e.conditionHolds(attemptCtx, task.Until, untilVars)
			if condErr != nil {
				err = condErr
				break
			}
			if holds {
				if !result.Failed {
					ctx, taskVars = attemptCtx, untilVars
					resultBound = true
				}
				result.Failed = false
				break
			}
			result.Failed = true
			result.Error = fmt.Sprintf("until condition not met after %d attempt(s)", attempt)
		} else if err == nil && !result.Failed {
			break // Success
		}

		if attempt < maxAttempts {
			delay := task.RetryDelay
			if delay <= 0 {
				delay = retryDelay
			}
			if delay <= 0 {
				delay = 1 * time.Second
			}

			// the reason: the error, else the task's own failure (an until
			// condition not met leaves err nil)
			reason := err
			if reason == nil {
				reason = errors.New(result.Error)
				if result.Error == "" {
					reason = errors.New("task failed")
				}
			}
			if task.NoLog {
				reason = errors.New(noLogMessage)
			}
			e.logger.Retry(task.Name, host.Name, attempt, maxAttempts, delay, reason)

			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
				// Continue to next attempt
			}
		}
	}

	// Handle final result
	if err != nil {
		result.Failed = true
		result.Error = err.Error()
	}
	result.ModuleFailed = result.Failed
	result.Dynamic = dynamicAction
	templatedNotify := slices.ContainsFunc(task.Notify, func(name string) bool { return hasTemplate(name) })
	resultConditions := task.ChangedWhen != "" || task.FailedWhen != ""
	if !resultBound && (resultConditions || templatedNotify || len(task.RegisterVars) > 0 || task.IgnoreErrorsExpr != "") {
		ctx, taskVars = e.resultScope(ctx, host, task, variables, result)
	}
	// a skipped task keeps its result: Ansible evaluates neither condition for it
	if resultConditions && !result.Skipped {
		e.applyResultConditions(ctx, task, taskVars, &result)
	}
	// a templated ignore_errors outside a loop; ignore_unreachable for a
	// host that could not be reached
	if task.IgnoreErrorsExpr != "" && result.Failed {
		if holds, err := e.conditionHolds(ctx, task.IgnoreErrorsExpr, taskVars); err != nil {
			// keep why the task failed; the broken ignore_errors comes after
			result.Error = fmt.Sprintf("%s; ignore_errors: %v", result.Error, err)
		} else if holds {
			copy := *task
			copy.IgnoreErrors = true
			task = &copy
		}
	}
	if task.IgnoreUnreachable && result.Failed && taskUnreachable(&result, target) {
		copy := *task
		copy.IgnoreErrors = true
		task = &copy
	}
	if result.Success && !result.Failed && result.Changed && !result.Skipped && templatedNotify {
		local := *task
		local.Notify = slices.Clone(task.Notify)
		for i, name := range task.Notify {
			rendered, err := e.renderEvaluation(ctx, name, taskVars)
			if err != nil {
				result.Failed, result.Success, result.Error = true, false, "notify: "+err.Error()
				break
			}
			local.Notify[i] = rendered
		}
		task = &local
	}
	if len(task.RegisterVars) > 0 {
		e.applyRegisterProjections(ctx, task, *host, taskVars, &result)
	}

	result.Target = &target
	e.metricsManager.AddExecutionTime(time.Since(taskStartTime))
	return e.finishTask(ctx, task, host, result, playResult)
}

// taskResultLogger is a logger that records the whole task result
type taskResultLogger interface {
	TaskFinished(result types.TaskResult)
}

// finishTask records a task result for a host: metrics, stats, play result,
// register and set_fact. It returns an error when the task failed.
func (e *ExecutionEngine) finishTask(ctx context.Context, task *types.Task, host *types.Host, result types.TaskResult,
	playResult *types.PlayResult) error {
	// no_log: register and set_fact get the real result; logs, the play
	// result, state and the returned error get a placeholder
	result.TaskKey = task.Key
	result.Delegate = task.DelegateTo
	if result.Module == "" {
		result.Module = task.Module
	}
	if !result.Skipped && !result.Failed && !result.ModuleFailed {
		e.reached(task, host.Name)
	}
	// an unnamed task is called after its module, as Ansible does
	// "" -> "debug", " (item 2)" -> "debug (item 2)",
	// "debug task (item 2)" -> "debug (item 2)"
	// (some modules put their own name in the result: only a loop item's
	// " (item N)" suffix is kept)
	if task.Name == "" || task.NameGenerated {
		suffix := strings.TrimPrefix(result.TaskName, task.Name)
		if !strings.HasPrefix(suffix, " (item ") {
			suffix = ""
		}
		result.TaskName = task.Module + suffix
	}
	if task.PreventDestroy {
		for i := range result.Resources {
			result.Resources[i].PreventDestroy = true
		}
	}
	real := result
	if task.NoLog {
		result = censored(result)
	}
	if result.Failed {
		e.metricsManager.IncrementTasksFailed()
		e.metricsManager.CountTask("failed", task.Module)
		e.metricsManager.IncrementErrorByType("task_execution")
	} else if result.Skipped {
		e.metricsManager.IncrementTasksSkipped()
		e.metricsManager.CountTask("skipped", task.Module)
	} else {
		e.metricsManager.IncrementTasksSucceeded()
		e.metricsManager.CountTask("success", task.Module)
		if result.Changed {
			e.metricsManager.IncrementTasksChanged()
		}
	}

	// Update statistics
	e.updateTaskStats(host.Name, task, result)

	// Add notify handlers if task was successful
	// only a task that changed something notifies its handlers
	if result.Success && result.Changed && !result.Skipped && len(task.Notify) > 0 {
		result.Notify = task.Notify
		e.notifyHandlers(task.Notify, host.Name)
	}

	// Update play result: hosts finish tasks in parallel
	e.resultMu.Lock()
	if playResult.Hosts == nil {
		playResult.Hosts = make([]types.HostResult, 0)
	}

	// Find or create host result
	var hostResult *types.HostResult
	for i := range playResult.Hosts {
		if playResult.Hosts[i].Host == host.Name {
			hostResult = &playResult.Hosts[i]
			break
		}
	}

	if hostResult == nil {
		playResult.Hosts = append(playResult.Hosts, types.HostResult{
			Host:    host.Name,
			Tasks:   make([]types.TaskResult, 0),
			Success: true,
			Failed:  false,
		})
		hostResult = &playResult.Hosts[len(playResult.Hosts)-1]
	}

	hostResult.Tasks = append(hostResult.Tasks, result)
	result.Target = nil // keep credentials out of loggers and callbacks
	// an ignored failure is recorded but does not fail the host or the play;
	// nor does one inside a block with a rescue section, which handles it
	if result.Failed && (task.IgnoreErrors || task.Rescuable) {
		hostResult.Tasks[len(hostResult.Tasks)-1].Ignored = true
	}
	if result.Failed && !task.IgnoreErrors && !task.Rescuable {
		hostResult.Failed = true
		hostResult.Success = false
		playResult.Success = false
	}
	e.resultMu.Unlock()

	// Log result; a logger that takes the whole result reports skipped,
	// ignored and the message too
	logged := result
	logged.Host = host.Name // not every module fills it in
	logged.Ignored = result.Failed && (task.IgnoreErrors || task.Rescuable)
	if l, ok := e.logger.(taskResultLogger); ok {
		l.TaskFinished(logged)
	} else {
		e.logger.TaskEnd(result.TaskName, host.Name, result.Changed, !result.Failed)
	}

	// Print debug output if this is a debug module
	if task.Module == "debug" && !result.Failed {
		if msg, ok := result.Output["msg"]; ok {
			if text, isText := msg.(string); isText {
				fmt.Fprintf(e.output, "    %s\n", logger.Scrub(text))
			} else if b, err := json.Marshal(msg); err == nil {
				fmt.Fprintf(e.output, "    %s\n", logger.Scrub(string(b)))
			}
		}
	}

	// Update progress
	e.progressTracker.UpdateTask(host.Name, result.TaskName, !result.Failed)

	// register belongs to the play host. A failed or skipped task
	// is registered too, so later tasks can test r.failed / r.skipped.
	if task.Register != "" {
		e.setTaskVar(ctx, host.Name, task.Register, registeredValue(real))
	}
	// a failure a rescue section handles: rescue sees which task and why
	if task.Rescuable && real.Failed {
		failedTask := map[string]interface{}{"name": task.Name, "module": task.Module}
		failedResult := registeredValue(real)
		for _, prefix := range []string{"ansible", "onigirazu"} {
			e.setTaskVar(ctx, host.Name, prefix+"_failed_task", failedTask)
			e.setTaskVar(ctx, host.Name, prefix+"_failed_result", failedResult)
		}
	}
	if !real.Failed {
		e.applyInventoryChange(ctx, task, host, real)
		owner := factOwner(task, host.Name)
		if task.Module == "set_fact" || task.Module == "include_vars" || task.Module == "getent" {
			values, _ := real.Output["onigirazu_facts"].(map[string]any)
			cacheable := task.Module == "set_fact" && cacheableFact(task.Args["cacheable"])
			if cacheable {
				e.mergeFacts(ctx, owner, values)
			}
			for key, value := range values {
				if task.Module == "include_vars" {
					value = includedDefinition{value}
				}
				if task.Module == "set_fact" {
					e.storeTaskVar(ctx, owner, key, value, true)
				} else {
					e.setTaskVar(ctx, owner, key, value)
				}
			}
		}
		// Setup has already stored the complete set. Its result may be filtered.
		if values, ok := real.Output["ansible_facts"].(map[string]any); ok && task.Module != "setup" && task.Module != "gather_facts" {
			e.mergeFacts(ctx, owner, values)
		}
	}

	// Notify observers of task completion
	observed := result
	observed.Host = host.Name
	e.notifyTaskEnd(&observed)
	e.callbackTaskEnd(context.Background(), task, *host, result)

	if result.Failed && !task.IgnoreErrors {
		e.notifyError(task.Name, host.Name, result.Error)
		return fmt.Errorf("task failed: %s", result.Error)
	}

	return nil
}

// executeTaskWithLoop runs a looped task: every host evaluates its own items
// and runs them in order; hosts run in parallel unless the task is serial
func (e *ExecutionEngine) executeTaskWithLoop(ctx context.Context, task *types.Task, hosts []types.Host,
	variables map[string]interface{}, playResult *types.PlayResult) error {
	var failed failures
	if task.Serial || len(hosts) == 1 {
		for i := range hosts {
			if err := e.runLoopOnHost(ctx, task, &hosts[i], variables, playResult); err != nil {
				failed.add(hosts[i].Name, err)
			}
		}
		return failed.err()
	}

	var wg sync.WaitGroup
	var mutex sync.Mutex
	slots, err := e.throttleSlots(ctx, task, variables)
	if err != nil {
		return err
	}
	for i := range hosts {
		host := &hosts[i]
		wg.Add(1)
		e.executionPool.Submit(func() {
			defer wg.Done()
			ctx, release := e.hostSlot(ctx)
			defer release()
			defer slots.acquire()()
			if err := e.runLoopOnHost(ctx, task, host, variables, playResult); err != nil {
				mutex.Lock()
				failed.add(host.Name, err)
				mutex.Unlock()
			}
		})
	}
	wg.Wait()
	return failed.err()
}

// runLoopOnHost runs every item of a looped task on one host. A registered
// loop keeps each item's result under "results", as Ansible does.
func (e *ExecutionEngine) runLoopOnHost(ctx context.Context, task *types.Task, host *types.Host,
	variables map[string]interface{}, playResult *types.PlayResult) error {
	loopVars := e.mergeVariables(e.hostVariables(host, variables), task.Vars)
	loopVars = e.mergeVariables(loopVars, e.extraVars)
	loopCtx := e.lazyHostContext(ctx, host, loopVars, variables, task.Vars, task.IncludeParams)
	items, err := e.getLoopItems(loopCtx, task.Loop, loopVars)
	if err != nil {
		return e.finishTask(ctx, task, host, types.TaskResult{
			TaskName: task.Name, Host: host.Name, Module: task.Module,
			Failed: true, Error: fmt.Sprintf("loop: %v", err), Timestamp: time.Now(),
		}, playResult)
	}
	e.logger.Debug("Executing task '%s' on %s with loop (%d items)", task.Name, host.Name, len(items))
	// an unnamed task's items are "debug (item 1)", as in Ansible
	base := task.Name
	if base == "" || task.NameGenerated {
		base = task.Module
	}
	e.notifyLoop(base, host.Name, len(items), false)
	defer e.notifyLoop(base, host.Name, 0, true)

	itemVar, indexVar := task.Loop.Variable, task.Loop.Index
	if itemVar == "" {
		itemVar = "item"
	}
	if indexVar == "" {
		indexVar = "item_index"
	}

	ctx = e.withPathPolicy(modules.WithPathLookups(ctx))
	// Dynamic selectors can vary per item, so there is no batch to prefetch.
	if task.Module != types.DynamicAction {
		ctx = modules.WithLoopProbes(ctx, e.prefetchLoop(ctx, task, host, variables, items, itemVar, indexVar))
	}

	results := make([]interface{}, 0, len(items))
	changed, failed := false, false
	register := func() {
		if task.Register != "" {
			value := map[string]interface{}{"results": results, "changed": changed, "failed": failed}
			if len(items) == 0 {
				value["skipped"] = true // absent when false, as in ansible-core 2.21
			}
			e.setTaskVar(ctx, host.Name, task.Register, value)
		}
	}
	for i, item := range items {
		select {
		case <-ctx.Done():
			return fmt.Errorf("task execution canceled: %w", ctx.Err())
		default:
		}

		taskCopy := *task
		taskCopy.Name = fmt.Sprintf("%s (item %d)", base, i+1)
		taskCopy.NameGenerated = false
		taskCopy.Loop = nil
		itemValues := map[string]any{
			itemVar:  item,
			indexVar: i,
			"loop": map[string]interface{}{
				"index": i + 1, "index0": i, "length": len(items),
				"first": i == 0, "last": i == len(items)-1,
			},
			// loop_control extended: true in Ansible; always set here
			"ansible_loop":     extendedLoopVars(items, i),
			"ansible_loop_var": itemVar,
		}
		loopVars := e.mergeVariables(variables, itemValues)
		// the items were rendered once by loopItems: the loop variables are
		// data, as registered results are, and never rendered again
		ctx := context.WithValue(ctx, loopDataKey{}, itemValues)
		// Preserve per-item ignore_errors for failures before the module runs.
		if task.IgnoreErrorsExpr != "" {
			ignoreVars := e.mergeVariables(e.hostVariables(host, loopVars), task.Vars, e.extraVars)
			ignoreCtx := e.lazyHostContext(ctx, host, ignoreVars, variables, task.Vars, task.IncludeParams)
			if holds, err := e.conditionHolds(ignoreCtx, task.IgnoreErrorsExpr, ignoreVars); err == nil && holds {
				taskCopy.IgnoreErrors = true
			}
		}
		if task.BreakWhen != "" && task.Register == "" {
			taskCopy.Register = "_onigirazu_break_when"
		}
		err := e.executeTaskOnHost(ctx, &taskCopy, host, loopVars, playResult)
		// A secondary host that skipped dynamic add_host has no item result.
		// Never reuse a previous task's register while waiting for the batch.
		if task.Module == types.DynamicAction && taskCopy.Register != "" && err == nil {
			if view, ok := ctx.Value(inventoryKey{}).(*taskInventory); ok && view.firstHost != "" && host.Name != view.firstHost {
				e.mutex.RLock()
				_, wrote := view.before[host.Name]
				e.mutex.RUnlock()
				if !wrote {
					continue
				}
			}
		}
		var itemResult map[string]interface{}
		if taskCopy.Register != "" {
			itemResult, _ = e.getHostVar(host.Name, taskCopy.Register).(map[string]interface{})
		}
		stop := false
		if task.BreakWhen != "" && itemResult != nil {
			vars := e.mergeVariables(e.hostVariables(host, loopVars), task.Vars, e.extraVars, map[string]interface{}{"_task": map[string]interface{}{"result": itemResult}})
			if taskCopy.Register != "" {
				vars[taskCopy.Register] = itemResult
			}
			data := maps.Clone(itemValues)
			data["_task"] = vars["_task"]
			data[taskCopy.Register] = itemResult
			evalCtx := context.WithValue(ctx, loopDataKey{}, data)
			evalCtx = e.lazyHostContext(evalCtx, host, vars, variables, task.Vars, task.IncludeParams)
			holds, berr := e.conditionHolds(evalCtx, task.BreakWhen, vars)
			itemResult["break_when_result"] = holds
			if berr != nil {
				if errors.Is(berr, expression.ErrConditionSource) {
					register()
					return e.finishTask(ctx, task, host, types.TaskResult{TaskName: task.Name, Host: host.Name, Module: task.Module, Failed: true, Error: "break_when: " + berr.Error(), Timestamp: time.Now()}, playResult)
				}
				itemResult["break_when_suppressed_exception"] = berr.Error()
			}
			stop = holds
		}
		if task.Register != "" && itemResult != nil {
			itemResult[itemVar] = item
			results = append(results, itemResult)
			changed = changed || itemResult["changed"] == true
			failed = failed || itemResult["failed"] == true
		}
		if err != nil {
			register()
			return err
		}
		if stop {
			e.logger.Debug("Loop of '%s' on %s ends at item %d: break_when holds", task.Name, host.Name, i+1)
			break
		}
	}
	if len(items) == 0 || len(results) > 0 {
		register()
	}
	return nil
}

// Helper methods

// initializeExecution initializes execution state
func (e *ExecutionEngine) initializeExecution() {
	e.mutex.Lock()
	defer e.mutex.Unlock()

	e.stats = &ExecutionStats{
		StartTime: time.Now(),
		HostStats: make(map[string]*HostStats),
	}

	// the previous state is not read: nothing in a run uses it, and it holds
	// the previous run's results (a full decompress and parse)
}

// getPlayHosts gets target hosts for a play
func (e *ExecutionEngine) getPlayHosts(play *types.Play) ([]types.Host, error) {
	hosts, err := e.inventoryMgr.GetHosts(play.Hosts)
	if err != nil {
		return nil, fmt.Errorf("failed to get hosts for pattern '%s': %w", play.Hosts, err)
	}
	// hosts that failed in an earlier play have left the run
	hosts = e.activeHosts(hosts)
	if e.limit == "" {
		return hosts, nil
	}
	allowed, err := e.inventoryMgr.GetHosts(e.limit)
	if err != nil {
		return nil, fmt.Errorf("--limit %q: %w", e.limit, err)
	}
	names := make(map[string]bool, len(allowed))
	for _, h := range allowed {
		names[h.Name] = true
	}
	limited := hosts[:0]
	for _, h := range hosts {
		if names[h.Name] {
			limited = append(limited, h)
		}
	}
	return limited, nil
}

// PlayHosts are the hosts a play runs on (its pattern and --limit)
func (e *ExecutionEngine) PlayHosts(play *types.Play) ([]types.Host, error) {
	return e.getPlayHosts(play)
}

// SetJobData marks connection overrides as literal job parameters.
func (e *ExecutionEngine) SetJobData(literal map[string]bool) { e.jobData = literal }

// SetExtraVars sets variables that override every other variable (-e)
func (e *ExecutionEngine) SetExtraVars(vars map[string]interface{}) {
	e.extraVars = vars
}

// SetLimit narrows the hosts of every play to a host pattern (--limit)
func (e *ExecutionEngine) SetLimit(pattern string) {
	e.limit = strings.TrimSpace(pattern)
}

// gatherFacts gathers facts from hosts
func (e *ExecutionEngine) gatherFacts(ctx context.Context, hosts []types.Host) map[string]error {
	var failedMu sync.Mutex
	failed := map[string]error{}
	e.logger.Debug("Gathering facts from %d hosts", len(hosts))

	// on all hosts at once, as the tasks run: one after another, 10 hosts
	// took ten times as long as one
	var wg sync.WaitGroup
	for _, host := range hosts {
		wg.Add(1)
		e.executionPool.Submit(func() {
			defer wg.Done()
			ctx, release := e.hostSlot(ctx)
			defer release()
			if limit := e.playDefaults.Timeout; limit > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, limit)
				defer cancel()
			}
			// Gather system facts using the facts gatherer (with caching)
			systemFacts, err := e.factsGatherer.GatherFacts(ctx, host)
			if err != nil {
				failedMu.Lock()
				failed[host.Name] = err
				failedMu.Unlock()
				e.setFacts(host.Name, map[string]interface{}{
					"onigirazu_hostname": host.Name,
					"onigirazu_host":     host.Address,
					"onigirazu_port":     host.Port,
					"onigirazu_user":     host.User,
				})
				return
			}
			e.mergeFacts(ctx, host.Name, hostFacts(host, systemFacts))
		})
	}
	wg.Wait()

	// Log cache statistics
	stats := e.factsGatherer.GetCacheStats()
	if stats.Hits > 0 || stats.Misses > 0 {
		e.logger.Debug("Facts cache stats: %d hits, %d misses (%.1f%% hit rate)",
			stats.Hits, stats.Misses, stats.HitRate)
	}

	return failed
}

// hostFacts are the variables the gathered facts of a host give: the
// onigirazu_ names and the Ansible ones
func hostFacts(host types.Host, systemFacts *cache.SystemFacts) map[string]interface{} {
	// Get current time for date_time facts
	now := time.Now()

	// Store facts in Onigirazu format
	facts := map[string]interface{}{
		// Basic host info
		"onigirazu_hostname": host.Name,
		"onigirazu_host":     host.Address,
		"onigirazu_port":     host.Port,
		"onigirazu_user":     host.User,

		// System facts
		"onigirazu_os_family":            systemFacts.OSFamily,
		"onigirazu_distribution":         systemFacts.Distribution,
		"onigirazu_distribution_version": systemFacts.OSVersion,
		"onigirazu_architecture":         systemFacts.Architecture,
		"onigirazu_kernel":               systemFacts.Kernel,
		"onigirazu_kernel_version":       systemFacts.KernelVersion,
		"onigirazu_fqdn":                 systemFacts.FQDN,
		"onigirazu_processor_cores":      systemFacts.CPUCores,
		"onigirazu_memtotal_mb":          systemFacts.MemTotalMB,
		"onigirazu_default_ipv4": map[string]interface{}{
			"address": systemFacts.DefaultIPv4,
		},

		// Date and time facts
		"onigirazu_date_time": map[string]interface{}{
			"iso8601":        now.Format(time.RFC3339),
			"date":           now.Format("2006-01-02"),
			"time":           now.Format("15:04:05"),
			"year":           now.Year(),
			"month":          int(now.Month()),
			"day":            now.Day(),
			"hour":           now.Hour(),
			"minute":         now.Minute(),
			"second":         now.Second(),
			"epoch":          now.Unix(),
			"weekday":        now.Weekday().String(),
			"weekday_number": int(now.Weekday()),
		},

		// User and environment facts
		"onigirazu_user_id": systemFacts.Username,
		"onigirazu_env": map[string]interface{}{
			"HOME": systemFacts.HomeDir,
			"PATH": systemFacts.Path,
		},
	}
	for k, v := range ansibleFacts(systemFacts, facts) {
		facts[k] = v
	}
	return facts
}

// setFacts replaces the facts of a host; setup runs on hosts in parallel
func (e *ExecutionEngine) setFacts(host string, facts map[string]interface{}) {
	e.factsMu.Lock()
	if facts == nil {
		delete(e.facts, host)
	} else {
		e.facts[host] = facts
	}
	e.factsMu.Unlock()
}

// hostFactsOf returns the facts of a host, if gathered
func (e *ExecutionEngine) hostFactsOf(host string) (map[string]interface{}, bool) {
	e.factsMu.RLock()
	defer e.factsMu.RUnlock()
	facts, ok := e.facts[host]
	return facts, ok
}

// getLoopItems gets items for loop execution
// Supports formats:
//   - "1-10" -> [1, 2, 3, ..., 10]
//   - "1-10:2" -> [1, 3, 5, 7, 9]
//   - "a-z" -> ['a', 'b', 'c', ..., 'z']
//   - "0-3" -> [0, 1, 2, 3]
func (e *ExecutionEngine) getLoopItems(ctx context.Context, loop *types.Loop, variables map[string]interface{}) ([]interface{}, error) {
	items, err := e.loopItems(ctx, loop, variables)
	if err != nil || !loop.FlattenOnce {
		return items, err
	}
	flat := make([]interface{}, 0, len(items))
	for _, item := range items {
		if list, ok := item.([]interface{}); ok {
			flat = append(flat, list...)
		} else {
			flat = append(flat, item)
		}
	}
	return flat, nil
}

func (e *ExecutionEngine) loopItems(ctx context.Context, loop *types.Loop, variables map[string]interface{}) ([]interface{}, error) {
	if loop.Items != nil {
		return e.renderLoopItems(ctx, loop.Items, variables)
	}

	if loop.Expr != "" {
		value, err := expression.Eval(loop.Expr, expression.EvaluationVars(ctx, e.expressionVariables(variables)))
		if err != nil {
			return nil, fmt.Errorf("%q: %w", loop.Expr, err)
		}
		// items from a variable are its value: templated variables are
		// rendered before the task, registered results are data
		return expression.Items(value)
	}

	if loop.Lookup != "" {
		return e.lookupLoopItems(ctx, loop, variables)
	}

	if loop.Range != "" {
		if !hasTemplate(loop.Range) {
			return e.parseRange(ctx, loop.Range)
		}
		value, err := e.renderEvaluation(ctx, loop.Range, variables)
		if err != nil {
			return nil, err
		}
		return e.parseRange(ctx, value)
	}

	return nil, fmt.Errorf("loop must specify either items or range")
}

// lookupLoopItems runs the lookup of a with_<lookup> loop: its terms are
// rendered with the host's variables ("{{ a_list }}" stays a list), a
// single term is a list of one, and relative paths start at playbook_dir
func (e *ExecutionEngine) lookupLoopItems(ctx context.Context, loop *types.Loop, variables map[string]interface{}) ([]interface{}, error) {
	rendered, err := e.renderEvaluationArgs(ctx, map[string]interface{}{"terms": loop.Terms}, variables)
	if err != nil {
		return nil, fmt.Errorf("with_%s: %w", loop.Lookup, err)
	}
	terms, ok := rendered["terms"].([]interface{})
	if !ok {
		terms = []interface{}{rendered["terms"]}
	}
	dir, _ := variables["playbook_dir"].(string)
	items, err := expression.LookupItems(dir, expression.EvaluationVars(ctx, e.expressionVariables(variables)), loop.Lookup, terms)
	if err != nil {
		return nil, fmt.Errorf("with_%s: %w", loop.Lookup, err)
	}
	value, err := expression.Finalize(items)
	if err != nil {
		return nil, err
	}
	return expression.Items(value)
}

// renderLoopItems renders the templates inside the items written in the
// loop, nested ones too: {name: x, value: "{{ var }}"} gets the value of var
func (e *ExecutionEngine) renderLoopItems(ctx context.Context, items []interface{}, variables map[string]interface{}) ([]interface{}, error) {
	out := make([]interface{}, len(items))
	for i, item := range items {
		if !hasTemplate(item) {
			out[i] = item
			continue
		}
		if str, ok := item.(string); ok {
			rendered, err := e.renderEvaluation(ctx, str, variables)
			if err != nil {
				return nil, fmt.Errorf("item %d: %w", i+1, err)
			}
			out[i] = rendered
			continue
		}
		rendered, err := e.renderEvaluationArgs(ctx, map[string]interface{}{"item": item}, variables)
		if err != nil {
			return nil, fmt.Errorf("item %d: %w", i+1, err)
		}
		out[i] = rendered["item"]
	}
	return out, nil
}

// hasTemplate tells whether a value holds a template string at any depth
func hasTemplate(value interface{}) bool {
	switch v := value.(type) {
	case string:
		return expression.HasTemplate(v)
	case map[string]interface{}:
		for _, x := range v {
			if hasTemplate(x) {
				return true
			}
		}
	case []interface{}:
		for _, x := range v {
			if hasTemplate(x) {
				return true
			}
		}
	}
	return false
}

// parseRange parses range string and returns items
// Supports formats:
//   - Numeric ranges: "1-10" or "start-end:step"
//   - Character ranges: "a-z", "A-Z"
func (e *ExecutionEngine) parseRange(ctx context.Context, rangeStr string) ([]interface{}, error) {
	items := make([]interface{}, 0)

	// Check for context cancellation
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("range parsing canceled: %w", ctx.Err())
	default:
	}

	// Check if it's a step range (contains colon)
	step := 1
	rangeWithoutStep := rangeStr
	if idx := strings.Index(rangeStr, ":"); idx != -1 {
		stepStr := rangeStr[idx+1:]
		s, err := strconv.Atoi(stepStr)
		if err != nil {
			return nil, fmt.Errorf("invalid step in range '%s': %w", rangeStr, err)
		}
		if s <= 0 {
			return nil, fmt.Errorf("step must be positive, got: %d", s)
		}
		// Ensure step fits within rune (int32) bounds to prevent overflow
		if s > math.MaxInt32 {
			return nil, fmt.Errorf("step value %d exceeds maximum allowed value %d", s, math.MaxInt32)
		}
		step = s
		rangeWithoutStep = rangeStr[:idx]
	}

	// Split by dash to get start and end
	parts := strings.Split(rangeWithoutStep, "-")
	if len(parts) != 2 {
		return nil, fmt.Errorf("invalid range format '%s', expected 'start-end' or 'start-end:step'", rangeStr)
	}

	start, end := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
	if start == "" || end == "" {
		return nil, fmt.Errorf("invalid range format '%s', start and end must not be empty", rangeStr)
	}

	// Try numeric range first
	startNum, errStart := strconv.Atoi(start)
	endNum, errEnd := strconv.Atoi(end)

	if errStart == nil && errEnd == nil {
		// Numeric range
		if startNum <= endNum {
			for i := startNum; i <= endNum; i += step {
				// Check for context cancellation every 1000 items to avoid overhead
				if len(items)%1000 == 0 && len(items) > 0 {
					select {
					case <-ctx.Done():
						return nil, fmt.Errorf("range parsing canceled: %w", ctx.Err())
					default:
					}
				}
				items = append(items, i)
			}
		} else {
			// Reverse order
			for i := startNum; i >= endNum; i -= step {
				// Check for context cancellation every 1000 items to avoid overhead
				if len(items)%1000 == 0 && len(items) > 0 {
					select {
					case <-ctx.Done():
						return nil, fmt.Errorf("range parsing canceled: %w", ctx.Err())
					default:
					}
				}
				items = append(items, i)
			}
		}
		return items, nil
	}

	// Try character range
	if len(start) == 1 && len(end) == 1 {
		startChar := rune(start[0])
		endChar := rune(end[0])

		// Validate character range consistency
		// Either both should be letters (a-z, A-Z) or both should be something else
		startIsLetter := (startChar >= 'a' && startChar <= 'z') || (startChar >= 'A' && startChar <= 'Z')
		endIsLetter := (endChar >= 'a' && endChar <= 'z') || (endChar >= 'A' && endChar <= 'Z')

		// Don't allow mixing letters with digits or other characters
		if startIsLetter != endIsLetter {
			return nil, fmt.Errorf("range '%s' cannot mix letters and non-letters (got '%s' and '%s')", rangeStr, start, end)
		}

		// Safe conversion: step already validated to fit in int32 bounds above
		stepRune := rune(step)

		if startChar <= endChar {
			for i := startChar; i <= endChar; i += stepRune {
				// Check for context cancellation every 1000 items to avoid overhead
				if len(items)%1000 == 0 && len(items) > 0 {
					select {
					case <-ctx.Done():
						return nil, fmt.Errorf("range parsing canceled: %w", ctx.Err())
					default:
					}
				}
				items = append(items, string(i))
			}
		} else {
			// Reverse order
			for i := startChar; i >= endChar; i -= stepRune {
				// Check for context cancellation every 1000 items to avoid overhead
				if len(items)%1000 == 0 && len(items) > 0 {
					select {
					case <-ctx.Done():
						return nil, fmt.Errorf("range parsing canceled: %w", ctx.Err())
					default:
					}
				}
				items = append(items, string(i))
			}
		}
		return items, nil
	}

	return nil, fmt.Errorf("range '%s' must be numeric (e.g., '1-10') or character (e.g., 'a-z'), not mixed", rangeStr)
}

// executeRole executes a role with its tasks, handlers, and dependencies
func (e *ExecutionEngine) executeRole(ctx context.Context, role *types.Role, hosts []types.Host,
	variables map[string]interface{}, playResult *types.PlayResult) error {
	if role == nil {
		return fmt.Errorf("role is nil")
	}

	e.logger.Debug("Starting role execution: %s", role.Name)
	if len(role.Tasks) > 0 && role.Tasks[0].Key == "" {
		e.assignRoleKeys(role, e.scope)
	}

	// Merge role variables with play variables
	// Priority: RoleVars > PlayVars > Defaults (handled by roleLoader)
	roleVars := e.mergeRoleVariables(role, variables)
	// the role's argument specs (meta/argument_specs.yml or parameters:)
	// hold for the variables it will run with; defaults fill the gaps
	if len(role.Meta.Parameters) > 0 {
		pv := validator.NewParameterValidator(role.Meta.Parameters)
		if res := pv.ValidateParameters(roleVars); !res.Valid {
			msgs := make([]string, 0, len(res.Errors))
			for _, ve := range res.Errors {
				msgs = append(msgs, ve.Parameter+": "+ve.Error)
			}
			return fmt.Errorf("role '%s': argument_specs: %s", role.Name, strings.Join(msgs, "; "))
		}
		for name, def := range role.Meta.Parameters {
			if _, set := roleVars[name]; !set && def.Default != nil {
				roleVars[name] = def.Default
			}
		}
	}
	// role_path and role_name, as Ansible sets them inside a role
	roleVars = e.mergeVariables(roleVars, map[string]interface{}{"role_path": role.Path, "role_name": role.Name, "ansible_role_name": role.Name})

	// role handlers run with the play's at the next flush: known before the
	// role's tasks, which may flush them themselves (meta: flush_handlers)
	e.addHandlers(role.Handlers, roleVars)

	// Execute role pre_tasks if defined
	if len(role.PreTasks) > 0 {
		e.logger.Debug("Executing %d pre-tasks for role '%s'", len(role.PreTasks), role.Name)
		if err := e.executeTaskList(ctx, role.PreTasks, hosts, roleVars, playResult); err != nil {
			return fmt.Errorf("role pre-tasks failed: %w", err)
		}
	}

	// Execute role main tasks if defined
	if len(role.Tasks) > 0 {
		e.logger.Debug("Executing %d main tasks for role '%s'", len(role.Tasks), role.Name)
		if err := e.executeTaskListWithRetry(ctx, role.Tasks, hosts, roleVars, playResult); err != nil {
			return fmt.Errorf("role main tasks failed: %w", err)
		}
	}

	// Execute role post_tasks if defined
	if len(role.PostTasks) > 0 {
		e.logger.Debug("Executing %d post-tasks for role '%s'", len(role.PostTasks), role.Name)
		if err := e.executeTaskList(ctx, role.PostTasks, hosts, roleVars, playResult); err != nil {
			e.logger.Warn("Role post-tasks failed: %v", err)
		}
	}

	e.logger.Debug("Completed role execution: %s", role.Name)
	return nil
}

// executeRoleWithDependencies executes a role and all its dependencies in correct order
func (e *ExecutionEngine) executeRoleWithDependencies(ctx context.Context, role *types.Role, hosts []types.Host,
	variables map[string]interface{}, playResult *types.PlayResult, parentTask *types.Task) error {
	if role == nil {
		return fmt.Errorf("role is nil")
	}

	// Resolve dependency execution order (topological sort)
	roleOrder, err := e.roleLoader.ResolveDependencyOrder(ctx, role)
	if err != nil {
		e.logger.Error("Failed to resolve dependencies for role '%s': %v", role.Name, err)
		return fmt.Errorf("failed to resolve dependencies: %w", err)
	}

	e.logger.Debug("Resolved role execution order for '%s': %v", role.Name, len(roleOrder))

	// Execute all dependencies first, then the main role
	for i, depRole := range roleOrder {
		isMainRole := (i == len(roleOrder)-1)
		roleType := "dependency"
		if isMainRole {
			roleType = "main"
		}

		e.logger.Debug("Executing %s role %d/%d: %s", roleType, i+1, len(roleOrder), depRole.Name)

		env := role.Environment
		if parentTask != nil {
			env = inheritEnvironment(parentTask.Environment, env)
		}
		if !isMainRole {
			env = inheritEnvironment(env, depRole.Environment)
		}
		if parentTask != nil || env != nil {
			inheritedRole := *depRole
			for _, list := range []*[]types.Task{&inheritedRole.PreTasks, &inheritedRole.Tasks, &inheritedRole.PostTasks, &inheritedRole.Handlers} {
				inherited := append([]types.Task(nil), (*list)...)
				for i := range inherited {
					if parentTask != nil {
						inheritBecome(parentTask, &inherited[i])
						inherited[i].InheritDefaults(parentTask)
					}
					inherited[i].Environment = inheritEnvironment(env, inherited[i].Environment)
				}
				*list = inherited
			}
			depRole = &inheritedRole
		}

		// Execute the role
		if err := e.executeRole(ctx, depRole, hosts, variables, playResult); err != nil {
			e.logger.Error("Role '%s' (%s) failed: %v", depRole.Name, roleType, err)
			return err
		}
	}

	e.logger.Debug("Completed role with dependencies: %s", role.Name)
	return nil
}

// mergeRoleVariables merges role variables with play variables using correct precedence:
// ExtraVars > Params > RoleVars > PlayVars > Defaults
func (e *ExecutionEngine) mergeRoleVariables(role *types.Role, playVars map[string]interface{}) map[string]interface{} {
	if role == nil {
		return playVars
	}

	// Materialize values for argument validation, retaining their layers for
	// hostVariables to place inventory above defaults and below role vars.
	scope, _ := playVars[roleScopeKey].(roleVariableScope)
	scope.defaults = e.mergeVariables(scope.defaults, role.Defaults)
	scope.vars = e.mergeVariables(scope.vars, role.Vars)
	scope.params = e.mergeVariables(scope.params, role.Params)
	merged := e.mergeVariables(scope.defaults, playVars, scope.vars, role.Params, e.extraVars)
	merged[roleScopeKey] = scope
	return merged
}

// mergeVariables merges multiple variable maps (later maps take precedence)
func (e *ExecutionEngine) mergeVariables(layers ...map[string]interface{}) map[string]interface{} {
	result := make(map[string]interface{})

	for _, m := range layers {
		maps.Copy(result, m)
	}

	return result
}

// setVariables sets global variables
func (e *ExecutionEngine) setVariables(vars map[string]interface{}) {
	e.mutex.Lock()
	defer e.mutex.Unlock()

	for k, v := range vars {
		e.variables[k] = v
	}
}

// updateTaskStats updates task execution statistics
func (e *ExecutionEngine) updateTaskStats(hostName string, task *types.Task, result types.TaskResult) {
	e.stats.mutex.Lock()
	defer e.stats.mutex.Unlock()

	e.stats.TotalTasks++
	e.stats.CompletedTasks++

	if result.Failed {
		e.stats.FailedTasks++
	} else if result.Skipped {
		e.stats.SkippedTasks++
	} else {
		e.stats.SuccessfulTasks++
		if result.Changed {
			e.stats.ChangedTasks++
		}
	}

	// Update host stats
	if hostName != "" {
		if e.stats.HostStats[hostName] == nil {
			e.stats.HostStats[hostName] = &HostStats{}
		}

		hostStats := e.stats.HostStats[hostName]
		hostStats.TotalTasks++
		hostStats.CompletedTasks++
		hostStats.LastTaskTime = time.Now()

		if result.Failed {
			hostStats.FailedTasks++
		} else if result.Skipped {
			hostStats.SkippedTasks++
		} else {
			hostStats.SuccessfulTasks++
			if result.Changed {
				hostStats.ChangedTasks++
			}
		}
	}
}

// getExecutionStats returns current execution statistics
func (e *ExecutionEngine) getExecutionStats() map[string]interface{} {
	e.stats.mutex.RLock()
	defer e.stats.mutex.RUnlock()

	e.stats.EndTime = time.Now()

	return map[string]interface{}{
		"start_time":       e.stats.StartTime,
		"end_time":         e.stats.EndTime,
		"duration":         e.stats.EndTime.Sub(e.stats.StartTime),
		"total_tasks":      e.stats.TotalTasks,
		"completed_tasks":  e.stats.CompletedTasks,
		"successful_tasks": e.stats.SuccessfulTasks,
		"failed_tasks":     e.stats.FailedTasks,
		"changed_tasks":    e.stats.ChangedTasks,
		"skipped_tasks":    e.stats.SkippedTasks,
		"host_stats":       e.stats.HostStats,
	}
}

// GetMetrics returns current execution metrics
func (e *ExecutionEngine) GetMetrics() *metrics.Metrics {
	return e.metricsManager.GetSnapshot()
}

// executeTaskListWithRetry executes a list of tasks with enhanced retry logic
func (e *ExecutionEngine) executeTaskListWithRetry(ctx context.Context, tasks []types.Task, hosts []types.Host,
	variables map[string]interface{}, playResult *types.PlayResult) error {
	for i, task := range tasks {
		// Check for context cancellation (graceful shutdown)
		select {
		case <-ctx.Done():
			e.logger.Debug("Task list with retry execution canceled: %v", ctx.Err())
			return fmt.Errorf("task execution canceled: %w", ctx.Err())
		default:
		}

		e.logger.Debug("Executing task %d/%d: %s (tags: %v)", i+1, len(tasks), task.Name, task.Tags)

		// --start-at-task: skip until the named task (a block only if the task
		// is not inside it)
		if e.startAt != "" && !e.isStarted() {
			if task.Name == e.startAt {
				e.markStarted()
			} else if !containsTask(&task, e.startAt) {
				e.logger.Debug("Skipping task '%s' before --start-at-task", task.Name)
				continue
			}
		}

		// paused: wait; stopped: the run ends here
		if err := e.control.Checkpoint(ctx); err != nil {
			return err
		}

		// hosts a task failed on have left the run
		active := e.activeHosts(hosts)
		if len(active) == 0 {
			return nil
		}
		// a task of an include with run_once: on the include's host only;
		// a failure there is weighed against the whole batch
		batch := active
		if task.OnceGroup != "" {
			if active = e.onceHost(task.OnceGroup, active); len(active) == 0 {
				continue
			}
		}

		// a block filters its own tasks by tag, so it is not filtered here
		if len(task.Block) > 0 {
			if err := e.executeBlock(ctx, &task, active, variables, playResult); err != nil {
				if err = e.continueAfter(ctx, err, batch, playResult); err != nil {
					return fmt.Errorf("block '%s' failed: %w", task.Name, err)
				}
			}
			continue
		}

		// Check if task should be skipped based on tags
		if e.tagFilter != nil && !e.tagFilter.ShouldRun(e.taskTags(&task)) {
			e.logger.Debug("Skipping task '%s' due to tag filter (%s), task tags: %v", task.Name, e.tagFilter.String(), task.Tags)
			e.metricsManager.IncrementTasksSkipped()
			continue
		}

		// when is evaluated per host in executeTaskOnHost

		// Execute task with retry logic
		if err := e.executeTaskWithRetryLogic(ctx, &task, active, variables, playResult); err != nil {
			if !task.IgnoreErrors {
				if err = e.continueAfter(ctx, err, batch, playResult); err != nil {
					return fmt.Errorf("task '%s' failed: %w", task.Name, err)
				}
			} else {
				e.logger.Warn("Task '%s' failed but continuing due to ignore_errors", task.Name)
			}
		}
	}

	return nil
}

// executeTaskWithRetryLogic runs a task once on all hosts; retries and until
// are handled per host in executeTaskOnHost
func (e *ExecutionEngine) executeTaskWithRetryLogic(ctx context.Context, task *types.Task, hosts []types.Host,
	variables map[string]interface{}, playResult *types.PlayResult) error {
	return e.executeTask(ctx, task, hosts, variables, playResult)
}

// GetExecutionSummary returns a comprehensive execution summary
func (e *ExecutionEngine) GetExecutionSummary() map[string]interface{} {
	stats := e.getExecutionStats()
	metrics := e.metricsManager.GetSummary()

	return map[string]interface{}{
		"execution_stats": stats,
		"metrics":         metrics,
		"performance": map[string]interface{}{
			"total_execution_time": metrics.Performance.TotalExecutionTime,
			"average_task_time":    metrics.Performance.AverageTaskTime,
			"concurrent_tasks":     metrics.Performance.CurrentConcurrentTasks,
		},
		"errors": map[string]interface{}{
			"total_errors":     metrics.Errors.Total,
			"errors_by_module": metrics.Errors.ByModule,
			"errors_by_type":   metrics.Errors.ByType,
		},
		"hosts": map[string]interface{}{
			"connected":   metrics.Hosts.Connected,
			"unreachable": metrics.Hosts.Unreachable,
		},
		"cache": map[string]interface{}{
			"hits":     metrics.Cache.Hits,
			"misses":   metrics.Cache.Misses,
			"hit_rate": metrics.Cache.HitRate,
		},
	}
}

// Only include_vars returns controller definitions. All other host writes
// replace this marker, even when they happen to contain the same text.
type includedDefinition struct{ value any }

func (e *ExecutionEngine) setHostVar(host, key string, value interface{}) {
	e.setTaskVar(context.Background(), host, key, value)
}

func (e *ExecutionEngine) setTaskVar(ctx context.Context, host, key string, value any) {
	e.storeTaskVar(ctx, host, key, value, false)
}

func (e *ExecutionEngine) storeTaskVar(ctx context.Context, host, key string, value any, isFact bool) {
	e.mutex.Lock()
	defer e.mutex.Unlock()
	if view, ok := ctx.Value(inventoryKey{}).(*taskInventory); ok {
		if _, saved := view.before[host]; !saved && view.before != nil {
			view.before[host] = maps.Clone(e.hostVars[host])
		}
	}
	if e.hostVars[host] == nil {
		e.hostVars[host] = make(map[string]interface{})
	}
	e.hostVars[host][key] = value
	if isFact {
		if e.setFactKeys[host] == nil {
			e.setFactKeys[host] = map[string]bool{}
		}
		e.setFactKeys[host][key] = true
	} else {
		delete(e.setFactKeys[host], key)
	}
}

// registeredValue is what register stores: the module output plus the
// changed/failed/skipped flags
func registeredValue(result types.TaskResult) map[string]interface{} {
	value := make(map[string]interface{})
	for key, v := range result.Output {
		value[key] = v
	}
	// the Ansible *_lines companions of stdout and stderr
	for _, key := range []string{"stdout", "stderr"} {
		if text, ok := value[key].(string); ok {
			if _, set := value[key+"_lines"]; !set {
				value[key+"_lines"] = splitLines(text)
			}
		}
	}
	value["changed"] = result.Changed
	value["failed"] = result.Failed
	value["skipped"] = result.Skipped
	if result.Error != "" {
		value["msg"] = result.Error
	}
	return value
}

// applyResultConditions overrides the changed and failed status of a result
// with changed_when and failed_when; both see the result under its register name
func (e *ExecutionEngine) applyResultConditions(ctx context.Context, task *types.Task,
	vars map[string]any, result *types.TaskResult) {
	if task.ChangedWhen != "" {
		holds, err := e.conditionHolds(ctx, task.ChangedWhen, vars)
		if result.Output == nil {
			result.Output = map[string]interface{}{}
		}
		result.Output["changed_when_result"] = holds
		if err != nil {
			result.Output["changed_when_suppressed_exception"] = err.Error()
			result.Failed, result.Success, result.Error = true, false, "changed_when: "+err.Error()
			return
		}
		result.Changed = holds
	}
	if task.FailedWhen != "" {
		holds, err := e.conditionHolds(ctx, task.FailedWhen, vars)
		switch {
		case err != nil:
			result.Failed, result.Success, result.Error = true, false, "failed_when: "+err.Error()
		case holds:
			result.Failed, result.Success = true, false
			if result.Error == "" {
				result.Error = "failed_when condition is true"
			}
		default:
			result.Failed, result.Success, result.Error = false, true, ""
		}
	}
}

// getHostVar returns a run-time variable of one host
func (e *ExecutionEngine) getHostVar(host, key string) interface{} {
	e.mutex.RLock()
	defer e.mutex.RUnlock()
	return e.hostVars[host][key]
}

// hostVariables layers one host's variables over the given ones: global
// variables, inventory host vars, gathered facts (also as onigirazu_facts),
// then what register and set_fact stored for the host
func (e *ExecutionEngine) hostVariables(host *types.Host, variables map[string]interface{}) map[string]interface{} {
	return e.layerHostVariables(host, variables, true, nil)
}

// Caller holds e.mutex for reading.
func (e *ExecutionEngine) snapshotLayers(name string, view *taskInventory) (map[string]any, map[string]any) {
	facts, _ := e.hostFactsOf(name)
	stored := e.hostVars[name]
	if view != nil {
		if old, ok := view.facts[name]; ok {
			facts = old
		}
		if old, ok := view.before[name]; ok {
			stored = old
		}
	}
	return facts, stored
}

// layerHostVariables is hostVariables; without facts (connection resolution)
// it leaves out facts and the onigirazu_host/onigirazu_hostname defaults,
// which would win over ansible_host, and adds the host's literal passwords
func (e *ExecutionEngine) layerHostVariables(host *types.Host, variables map[string]interface{}, withFacts bool, view *taskInventory) map[string]interface{} {
	e.mutex.RLock()
	defer e.mutex.RUnlock()
	facts, hostVars := e.snapshotLayers(host.Name, view)
	hasFacts := facts != nil
	// one map, filled in order of precedence: it is built for every task
	// and loop item, and merging step by step copied it four times
	vars := make(map[string]interface{}, max(len(variables), len(e.variables), len(host.Vars), len(facts)))
	scope, _ := variables[roleScopeKey].(roleVariableScope)
	var line, secrets map[string]interface{}
	if !withFacts {
		line, secrets = host.HostLine, host.ConnectionSecrets
	}
	layers := []map[string]interface{}{scope.defaults, variables, e.variables, line, host.Vars, secrets}
	for _, m := range layers {
		for k, v := range m {
			vars[k] = v
		}
	}
	// always defined, facts or not
	vars["inventory_hostname"] = host.Name
	if withFacts {
		vars["ansible_facts"] = map[string]any{}
	}
	if _, ok := vars["onigirazu_hostname"]; withFacts && !ok {
		vars["onigirazu_hostname"] = host.Name
	}
	if _, ok := vars["onigirazu_host"]; withFacts && !ok {
		vars["onigirazu_host"] = host.Address
	}
	if withFacts && hasFacts {
		vars["onigirazu_facts"] = facts
		for k, v := range facts {
			vars[k] = v
		}
	}
	// Inventory snapshots keep inventory precedence over play variables.
	if view == nil {
		maps.Copy(vars, e.playVariables)
		e.addMagicVars(vars)
	}
	for _, m := range []map[string]interface{}{scope.vars, scope.params, hostVars, e.extraVars} {
		for k, v := range m {
			if d, ok := v.(includedDefinition); ok {
				v = d.value
			}
			vars[k] = v
		}
	}
	return vars
}

func splitLines(text string) []interface{} {
	text = strings.TrimRight(text, "\n")
	if text == "" {
		return []interface{}{}
	}
	lines := strings.Split(text, "\n")
	items := make([]interface{}, len(lines))
	for i, line := range lines {
		items[i] = strings.TrimSuffix(line, "\r")
	}
	return items
}

// onceHosts are the hosts the includes with run_once picked in this batch
type onceHosts struct {
	mu    sync.Mutex
	hosts map[string]string
}

func (o *onceHosts) reset() {
	o.mu.Lock()
	o.hosts = nil
	o.mu.Unlock()
}

// onceHost narrows hosts to the one the include of group runs on in this
// batch: the first host its first task reached (inside a block, where hosts
// run in parallel, the first to get there, as with run_once). Once that host
// left the run, the include's other tasks run nowhere.
func (e *ExecutionEngine) onceHost(group string, hosts []types.Host) []types.Host {
	o := &e.once
	o.mu.Lock()
	name, ok := o.hosts[group]
	if !ok {
		name = hosts[0].Name
		if o.hosts == nil {
			o.hosts = map[string]string{}
		}
		o.hosts[group] = name
	}
	o.mu.Unlock()
	for i := range hosts {
		if hosts[i].Name == name {
			return hosts[i : i+1]
		}
	}
	return nil
}

// registers are the register names of a block's tasks, nested blocks and
// imported roles too
func registers(block *types.Task) []string {
	var names []string
	lists := [][]types.Task{block.Block, block.Rescue, block.Always}
	if block.IncludedRole != nil {
		lists = append(lists, block.IncludedRole.Tasks)
	}
	for _, list := range lists {
		for i := range list {
			if list[i].Register != "" {
				names = append(names, list[i].Register)
			}
			names = append(names, registers(&list[i])...)
		}
	}
	return names
}

// runOnceTask is a copy of task without run_once, to run on one host
func runOnceTask(task *types.Task) *types.Task {
	t := *task
	t.RunOnce = false
	return &t
}

// delegateHost resolves a delegate_to name: localhost, an inventory host,
// or else an address to reach with the default connection settings
func (e *ExecutionEngine) delegateHost(ctx context.Context, name string, variables map[string]interface{}) (types.Host, error) {
	switch name {
	case "localhost", "127.0.0.1", "::1":
		return types.Host{Name: name, Address: "127.0.0.1", Vars: map[string]interface{}{"onigirazu_connection": "local"}}, nil
	}
	e.mutex.RLock()
	play := &types.Play{}
	inPlay := false
	if current := e.connectionPlay; current != nil {
		inPlay = slices.Contains(e.playHosts, name) || slices.Contains(e.batchHosts, name)
		if inPlay {
			play = current
		} else {
			play.RemoteUser, play.Port = current.RemoteUser, current.Port
		}
	}
	e.mutex.RUnlock()
	hosts, err := e.inventoryMgr.GetHosts(name)
	if err != nil {
		return types.Host{}, err
	}
	for _, h := range hosts {
		if h.Name == name {
			return e.resolvePlayConnection(ctx, h, variables, play)
		}
	}
	h := types.Host{Name: name, Address: name, User: e.remoteUser, Port: 22, Vars: map[string]any{"_original_port": 0}}
	if !inPlay && play.RemoteUser == "" && play.Port == nil {
		return h, nil
	}
	return e.resolvePlayConnection(ctx, h, variables, play)
}

// executeBlock runs block / rescue / always for every host, hosts in
// parallel: the block's tasks in order; after the first failure the rest of
// the block is skipped, rescue runs, and a successful rescue clears the
// failure; always runs in any case. The block's when, tags, become and
// ignore_errors apply to all its tasks.
func (e *ExecutionEngine) executeBlock(ctx context.Context, block *types.Task, hosts []types.Host,
	variables map[string]interface{}, playResult *types.PlayResult) error {
	// run_once on the block: each of its tasks runs once, so the block runs
	// on the first host and the others get what it registered there
	if block.RunOnce && len(hosts) > 1 {
		names := registers(block)
		before := make([]interface{}, len(names))
		for i, name := range names {
			before[i] = e.getHostVar(hosts[0].Name, name)
		}
		err := e.executeBlock(ctx, runOnceTask(block), hosts[:1], variables, playResult)
		for i, name := range names {
			value := e.getHostVar(hosts[0].Name, name)
			if value == nil || reflect.DeepEqual(value, before[i]) {
				continue // not registered by this block (a rescue that did not run)
			}
			for _, h := range hosts[1:] {
				e.setHostVar(h.Name, name, value)
			}
		}
		return err
	}
	// run_once inside the block: once for all hosts, not once per host
	if ctx.Value(runOnceKey{}) == nil {
		ctx = context.WithValue(ctx, runOnceKey{}, &sync.Map{})
	}
	body := inheritBlock(block, block.Block, len(block.Rescue) > 0)
	rescue := inheritBlock(block, block.Rescue, false)
	always := inheritBlock(block, block.Always, false)

	// inside the block a failure goes to rescue; the host leaves the run
	// only when the block as a whole failed on it
	ctx = context.WithValue(ctx, inBlockKey{}, true)
	runOnHost := func(ctx context.Context, host types.Host) error {
		one := []types.Host{host}
		err := e.executeTaskList(ctx, body, one, variables, playResult)
		if err != nil && len(rescue) > 0 {
			e.logger.Debug("Block '%s' failed on %s, running rescue: %v", block.Name, host.Name, err)
			err = e.executeTaskList(ctx, rescue, one, variables, playResult)
		}
		if len(always) > 0 {
			if alwaysErr := e.executeTaskList(ctx, always, one, variables, playResult); alwaysErr != nil && err == nil {
				err = alwaysErr
			}
		}
		return err
	}

	var failed failures
	if len(hosts) == 1 {
		if err := runOnHost(ctx, hosts[0]); err != nil {
			failed.add(hosts[0].Name, err)
		}
		return failed.err()
	}
	var wg sync.WaitGroup
	var mutex sync.Mutex
	for i := range hosts {
		host := hosts[i]
		wg.Add(1)
		e.executionPool.Submit(func() {
			defer wg.Done()
			ctx, release := e.hostSlot(ctx)
			defer release()
			if err := runOnHost(ctx, host); err != nil {
				mutex.Lock()
				failed.add(host.Name, err)
				mutex.Unlock()
			}
		})
	}
	wg.Wait()
	return failed.err()
}

// inheritBecome gives a task the become of its block, include or role; the
// task's own become, become_user and become_method win
func inheritBecome(parent, task *types.Task) {
	if task.BecomeSet || !(parent.BecomeSet || parent.Become) {
		return
	}
	task.Become, task.BecomeExpr, task.BecomeSet = parent.Become, parent.BecomeExpr, parent.BecomeSet
	if task.BecomeUser == "" {
		task.BecomeUser = parent.BecomeUser
	}
	if task.BecomeMethod == "" {
		task.BecomeMethod = parent.BecomeMethod
	}
}

// inheritBlock returns copies of a block's tasks carrying the block's when,
// tags, become and ignore_errors
func inheritBlock(block *types.Task, tasks []types.Task, rescuable bool) []types.Task {
	out := make([]types.Task, len(tasks))
	for i, t := range tasks {
		if block.When != "" {
			if t.When != "" {
				t.When = "(" + block.When + ") and (" + t.When + ")"
			} else {
				t.When = block.When
			}
		}
		t.Tags = append(append([]string{}, block.Tags...), t.Tags...)
		inheritBecome(block, &t)
		t.InheritDefaults(block)
		if t.Notify == nil {
			t.Notify = block.Notify
		}
		// environment and vars of the block, overridden by the task's own
		t.Environment = inheritEnvironment(block.Environment, t.Environment)
		t.Vars = mergeMaps(block.Vars, t.Vars)
		t.IncludeParams = mergeMaps(t.IncludeParams, block.IncludeParams)
		if block.IgnoreErrors {
			t.IgnoreErrors = true
		}
		if block.RunOnce {
			t.RunOnce = true
		}
		if rescuable || block.Rescuable { // nested blocks inherit the outer rescue
			t.Rescuable = true
		}
		out[i] = t
	}
	return out
}

const noLogMessage = "the output has been hidden due to no_log: true"

// censored is a task result without anything the task could have leaked
func censored(result types.TaskResult) types.TaskResult {
	output := map[string]interface{}{"censored": noLogMessage}
	if result.Module == "verify" { // the numbers tell nothing about the checks
		for _, name := range []string{"passed", "failed"} {
			if n, ok := result.Output[name].(int); ok {
				output[name] = n
			}
		}
	}
	result.Output = output
	result.Before = nil // no content of a no_log task goes into a snapshot
	if job := result.Job; job != nil {
		result.Job = func(ctx context.Context) (types.TaskResult, bool) {
			done, ok := job(ctx)
			return censored(done), ok
		}
	}
	if len(result.Resources) > 0 {
		kept := make([]types.ManagedResource, len(result.Resources))
		for i, r := range result.Resources {
			r.Before = nil
			kept[i] = r
		}
		result.Resources = kept
	}
	if result.Error != "" {
		result.Error = noLogMessage
	}
	return result
}

// applyDiffKeyword drops a change that came back in spite of diff: false: a
// bridged module or async_status may return one unasked
func applyDiffKeyword(task *types.Task, result *types.TaskResult) {
	if task.ShowDiff == nil {
		return
	}
	result.ShowDiff = *task.ShowDiff
	if !result.ShowDiff {
		delete(result.Output, "diff")
	}
}

// SetShowDiff makes modules report the before/after of their changes
func (e *ExecutionEngine) SetShowDiff(show bool) {
	e.showDiff = show
}

// SetPlaybookDir sets playbook_dir, the directory relative paths of the
// control machine (include_vars, lookup) start from
func (e *ExecutionEngine) SetPlaybookDir(dir string) {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	e.mutex.Lock()
	e.variables["playbook_dir"] = dir
	e.mutex.Unlock()
}

// SetRoleSearch sets the role and collection paths for this run.
func (e *ExecutionEngine) SetRoleSearch(roles, collections []string) {
	e.roleLoader.SetRoleSearch(roles, collections)
}

// SetRolesPath sets where roles and their dependencies are looked up: the
// roles directory next to the playbook
func (e *ExecutionEngine) SetRolesPath(dir string) {
	e.roleLoader = parser.NewRoleLoader(e.logger, dir)
}

// SetRemoteUser sets the login of -u for delegates outside the inventory
func (e *ExecutionEngine) SetRemoteUser(user string) { e.remoteUser = user }

// SetForceBecome turns become on for every play (-b), optionally as user
func (e *ExecutionEngine) SetForceBecome(become bool, user string) {
	e.forceBecome, e.forceBecomeUser = become, user
}

// SetStartAtTask skips every task before the one with this name
// SetVerifyOnly makes every play run only its verify: checks
func (e *ExecutionEngine) SetVerifyOnly(on bool) { e.verifyOnly = on }

// SetSkipVerify leaves out every play's verify: checks
func (e *ExecutionEngine) SetSkipVerify(on bool) { e.skipVerify = on }

func (e *ExecutionEngine) SetStartAtTask(name string) {
	e.startAt = strings.TrimSpace(name)
}

func (e *ExecutionEngine) isStarted() bool {
	e.mutex.RLock()
	defer e.mutex.RUnlock()
	return e.startedAt
}

func (e *ExecutionEngine) markStarted() {
	e.mutex.Lock()
	defer e.mutex.Unlock()
	e.startedAt = true
}

// StartAtTaskFound reports whether --start-at-task named a task that ran
func (e *ExecutionEngine) StartAtTaskFound() bool {
	return e.startAt == "" || e.isStarted()
}

// containsTask reports whether a block holds a task with this name
func containsTask(task *types.Task, name string) bool {
	for _, list := range [][]types.Task{task.Block, task.Rescue, task.Always} {
		for i := range list {
			if list[i].Name == name || containsTask(&list[i], name) {
				return true
			}
		}
	}
	return false
}

// runOnceKey carries the run_once registry of a block through the context
type runOnceKey struct{}

// runOnceEntry is a run_once task started by one host of a block
type runOnceEntry struct {
	host string
	done chan struct{}
	err  error
}

// mergeMaps returns a new map with b's entries over a's; nil when both are empty
func mergeMaps(a, b map[string]interface{}) map[string]interface{} {
	if len(a) == 0 && len(b) == 0 {
		return b
	}
	out := make(map[string]interface{})
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}

// loopDataKey carries literal loop and result values
type loopDataKey struct{}

// Magic variables and facts are data, including shared host lists.
var notLazy = map[string]bool{"ansible_check_mode": true, "ansible_diff_mode": true, "ansible_play_hosts": true, "ansible_play_hosts_all": true, "ansible_play_batch": true, "play_hosts": true, "ansible_limit": true, "inventory_hostname": true, "hostvars": true, "groups": true, "ansible_facts": true, "onigirazu_facts": true}

// unrenderedVar is a variable whose template could not be rendered for a
// host: its raw text and the error
type unrenderedVar struct {
	text string
	err  error
}

// unrenderedUsed finds a rendered argument that still carries the raw text
// of a variable that could not be rendered
func unrenderedUsed(args map[string]interface{}, unrendered map[string]unrenderedVar) (string, error) {
	var contains func(any, string) bool
	contains = func(v any, source string) bool {
		switch x := v.(type) {
		case string:
			return strings.Contains(x, source)
		case []any:
			return slices.ContainsFunc(x, func(item any) bool { return contains(item, source) })
		case map[string]any:
			for _, item := range x {
				if contains(item, source) {
					return true
				}
			}
		}
		return false
	}
	for _, name := range slices.Sorted(maps.Keys(unrendered)) {
		if u := unrendered[name]; contains(args, u.text) {
			return name, u.err
		}
	}
	return "", nil
}

// taskTags are a task's own tags and those it inherits from its play and
// roles: entry
func (e *ExecutionEngine) taskTags(task *types.Task) []string {
	if len(e.inheritedTags) == 0 {
		return task.Tags
	}
	return append(append([]string{}, e.inheritedTags...), task.Tags...)
}

// enterPlay sets task defaults for the duration of a play.
func (e *ExecutionEngine) enterPlay(play *types.Play) func() {
	e.mutex.Lock()
	e.playBecome = becomeSettings{Become: play.Become, Expr: play.BecomeExpr, User: play.BecomeUser, Method: play.BecomeMethod}
	e.playEnvironment = play.Environment
	e.connectionPlay = play
	e.playDefaults = play.TaskDefaults()
	e.playVariables = play.Vars
	if e.forceBecome {
		// --become forces the play's become, a templated one too; a task's
		// own become still wins
		e.playBecome.Become, e.playBecome.Expr = true, ""
		if e.forceBecomeUser != "" {
			e.playBecome.User = e.forceBecomeUser
		}
	}
	e.mutex.Unlock()
	return func() {
		e.mutex.Lock()
		e.playBecome = becomeSettings{}
		e.playEnvironment = nil
		e.connectionPlay = nil
		e.playDefaults = types.Task{}
		e.playVariables = nil
		e.mutex.Unlock()
	}
}

// extendedLoopVars is Ansible's ansible_loop for item i of items
func extendedLoopVars(items []interface{}, i int) map[string]interface{} {
	n := len(items)
	v := map[string]interface{}{
		"allitems": items, "index": i + 1, "index0": i,
		"revindex": n - i, "revindex0": n - i - 1,
		"first": i == 0, "last": i == n-1, "length": n,
	}
	if prev := i - 1; prev >= 0 && prev < len(items) {
		v["previtem"] = items[prev]
	}
	if next := i + 1; next < len(items) {
		v["nextitem"] = items[next]
	}
	return v
}

// hostSlotKey marks a context whose host already holds a slot
type hostSlotKey struct{}

// hostSlot takes one of the max_concurrency slots for work on one host.
// Work nested in it (a block's tasks, a loop) runs in the slot its host
// already holds, so it cannot wait on itself.
func (e *ExecutionEngine) hostSlot(ctx context.Context) (context.Context, func()) {
	if e.hostSlots == nil || ctx.Value(hostSlotKey{}) != nil {
		return ctx, func() {}
	}
	select {
	case e.hostSlots <- struct{}{}:
	case <-ctx.Done():
		return ctx, func() {}
	}
	return context.WithValue(ctx, hostSlotKey{}, true), func() { <-e.hostSlots }
}

// prefetchLoop captures the targets of all items of a file module's loop on
// host in one round trip (see modules.LoopProbes); nil when it does not apply
func (e *ExecutionEngine) prefetchLoop(ctx context.Context, task *types.Task, host *types.Host,
	variables map[string]interface{}, items []interface{}, itemVar, indexVar string) *modules.LoopProbes {
	keys := modules.CapturePathKeys(task.Module)
	if len(keys) == 0 || len(items) < 2 || task.DelegateTo != "" {
		return nil
	}
	arg := ""
	for _, k := range keys {
		if v, ok := task.Args[k].(string); ok && v != "" {
			arg = v
			break
		}
	}
	if arg == "" {
		return nil
	}
	e.mutex.RLock()
	become := effectiveBecome(task, e.playBecome)
	hasEnv := task.Environment != nil || e.playEnvironment != nil
	e.mutex.RUnlock()
	// A become expression can vary by item or use task vars; each item
	// captures its own paths after resolving it.
	if become.Expr != "" || hasTemplate(become.User) || hasTemplate(become.Method) {
		return nil
	}
	base := e.mergeVariables(e.hostVariables(host, variables), task.Vars, e.extraVars)
	// A speculative read must not execute a definition (possibly a
	// lookup) before its loop item, or probe a path containing raw source.
	if hasTemplate(arg) && hasTemplate(base) {
		return nil
	}
	paths := make([]string, 0, len(items))
	for i, item := range items {
		vars := maps.Clone(base)
		vars[itemVar], vars[indexVar] = item, i
		if path, err := e.templateEngine.Render(ctx, arg, vars); err == nil {
			paths = append(paths, path)
		}
	}
	return modules.PrefetchLoop(ctx, *host, &types.Task{Module: task.Module, Become: become.Become,
		BecomeUser: become.User, BecomeMethod: become.Method}, paths, hasEnv)
}

// applyRegisterProjections sets the variables of a register: map, each the
// value of its expression over _task.result and the task's variables
// (ansible-core 2.20 register projections); a failing expression fails the
// task
func (e *ExecutionEngine) applyRegisterProjections(ctx context.Context, task *types.Task, host types.Host, taskVars map[string]interface{}, result *types.TaskResult) {
	vars := e.mergeVariables(taskVars, map[string]interface{}{"_task": map[string]interface{}{"result": registeredValue(*result)}})
	names := make([]string, 0, len(task.RegisterVars))
	for name := range task.RegisterVars {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value, err := expression.Eval(task.RegisterVars[name], expression.EvaluationVars(ctx, e.expressionVariables(vars)))
		if err != nil {
			result.Failed, result.Success, result.Error = true, false, fmt.Sprintf("register %s: %v", name, err)
			return
		}
		e.setTaskVar(ctx, host.Name, name, value)
	}
}

// isUnreachableError tells a connection failure from a task's own failure
func isUnreachableError(msg string) bool {
	m := strings.ToLower(msg)
	for _, sign := range []string{"failed to create ssh connection", "failed to connect to", "unreachable", "no route to host", "connection refused", "i/o timeout", "handshake failed"} {
		if strings.Contains(m, sign) {
			return true
		}
	}
	return false
}

// taskUnreachable tells a lost host from a task that ran and failed with such
// words in its own output ("connection refused" of a curl).
func taskUnreachable(result *types.TaskResult, target types.Host) bool {
	if rc, ran := result.Output["rc"].(int); winrm.IsWinRM(target) {
		return (!ran || rc == 0) && isUnreachableError(result.Error)
	}
	msg := strings.ToLower(result.Error)
	// the pool, a direct client, and ssh of the Ansible bridge
	return slices.ContainsFunc([]string{"failed to create ssh connection", "failed to create ssh client", "failed to connect to the host via ssh"},
		func(sign string) bool { return strings.Contains(msg, sign) })
}

// hostsLeftAfterFacts takes the hosts whose facts could not be gathered
// out of the run, as Ansible does: a connection failure makes the host
// UNREACHABLE, any other failure FAILED; neither runs another task. The
// error is the play's when no host is left or any_errors_fatal is set.
func (e *ExecutionEngine) hostsLeftAfterFacts(failed map[string]error, hosts []types.Host, result *types.PlayResult) error {
	return e.hostsLeftAfterPreparation(failed, hosts, result, "Gathering Facts", "gathering facts failed: ", "setup")
}

func (e *ExecutionEngine) hostsLeftAfterPreparation(failed map[string]error, hosts []types.Host, result *types.PlayResult, taskName, prefix, module string) error {
	if len(failed) == 0 {
		return nil
	}
	e.mutex.Lock()
	if e.failedHosts == nil {
		e.failedHosts = map[string]bool{}
	}
	for name := range failed {
		if !e.failedHosts[name] {
			e.failedHosts[name] = true
			e.policy.batchFailed++
			e.hostsVersion++
		}
	}
	fatal := e.policy.anyErrorsFatal
	e.mutex.Unlock()
	result.Success = false
	names := make([]string, 0, len(failed))
	for name := range failed {
		names = append(names, name)
	}
	sort.Strings(names)
	var first error
	for _, name := range names {
		err := failed[name]
		verdict := "failed"
		msg := prefix + err.Error()
		if module == "setup" && isUnreachableError(err.Error()) {
			verdict = "unreachable"
			msg = "unreachable: " + err.Error()
		}
		e.logger.Error("Host %s is %s, no task runs on it: %v", name, verdict, err)
		result.Hosts = append(result.Hosts, types.HostResult{Host: name, Failed: true, Tasks: []types.TaskResult{{
			TaskName: taskName, Host: name, Module: module, Failed: true, Error: msg, Timestamp: time.Now(),
		}}})
		if first == nil {
			first = fmt.Errorf("host %s %s: %w", name, verdict, err)
		}
	}
	if fatal || len(e.activeHosts(hosts)) == 0 {
		return first
	}
	return nil
}

// resolveRoleSource places a templated source of a role task after it was
// rendered: an absolute path stays, a relative one is the role's file
// (files/ or templates/, else the role directory)
func resolveRoleSource(module string, args map[string]interface{}) {
	roleDir, ok := args["_role_dir"].(string)
	if !ok {
		return
	}
	delete(args, "_role_dir")
	if remote, _ := args["remote_src"].(bool); remote {
		return
	}
	key := "src"
	switch module {
	case "script":
		key = "script"
	case "include_vars":
		key = "file"
	}
	src, ok := args[key].(string)
	if !ok || src == "" || filepath.IsAbs(src) {
		return
	}
	chosen := filepath.Join(roleDir, src)
	for _, candidate := range []string{chosen, filepath.Join(filepath.Dir(roleDir), src)} {
		if _, err := os.Stat(candidate); err == nil {
			chosen = candidate
			break
		}
	}
	args[key] = chosen
}
