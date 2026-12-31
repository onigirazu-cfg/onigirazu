package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/secrets"

	"github.com/spf13/cobra"
	"golang.org/x/term"
	"gopkg.in/yaml.v2"

	"github.com/onigirazu-cfg/onigirazu/internal/audit"
	"github.com/onigirazu-cfg/onigirazu/internal/cache"
	"github.com/onigirazu-cfg/onigirazu/internal/config"
	"github.com/onigirazu-cfg/onigirazu/internal/engine"
	"github.com/onigirazu-cfg/onigirazu/internal/execution"
	"github.com/onigirazu-cfg/onigirazu/internal/interfaces"
	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/metrics"
	"github.com/onigirazu-cfg/onigirazu/internal/modules"
	"github.com/onigirazu-cfg/onigirazu/internal/output"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/plugins"
	"github.com/onigirazu-cfg/onigirazu/internal/progress"
	"github.com/onigirazu-cfg/onigirazu/internal/rollback"
	"github.com/onigirazu-cfg/onigirazu/internal/security"
	sshpkg "github.com/onigirazu-cfg/onigirazu/internal/ssh"
	"github.com/onigirazu-cfg/onigirazu/internal/state"
	"github.com/onigirazu-cfg/onigirazu/internal/tagdiscovery"
	"github.com/onigirazu-cfg/onigirazu/internal/tagfilter"
	"github.com/onigirazu-cfg/onigirazu/internal/taskpreview"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/onigirazu-cfg/onigirazu/internal/validator"
	"github.com/onigirazu-cfg/onigirazu/pkg/profiler"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/onigirazu-cfg/onigirazu/pkg/utils"
)

// NewApplyCommand creates the apply command with improved TUI architecture
func NewApplyCommand() *cobra.Command {
	return newApplyCommand(nil)
}

// Job parameters may contain event data that has already been rendered.
type jobSourceKey struct{}

func jobContext() context.Context {
	return context.WithValue(context.Background(), jobSourceKey{}, map[string]bool(nil))
}

// newApplyCommand is apply; with onResult the run prints nothing on stdout
// and hands its result to onResult instead (drift uses it)
func newApplyCommand(onResult func(*types.PlaybookResult)) *cobra.Command {
	var (
		// Command-specific flags
		applyInventory []string
		applyState     string
		check          bool
		diff           bool
		dryRun         bool
		pluginsConfig  string
		logLevel       string
		logFormat      string
		outputFormat   string
		extraVars      []string
		limit          string
		exclude        string
		flushCache     bool
		become         bool
		becomeUser     string
		remoteUser     string
		privateKey     string
		startAtTask    string
		verifyOnly     bool // onigirazu verify: only the plays' verify: checks
		skipVerify     bool // serve check runs: the plays' verify: checks do not run
		parallel       int
		timeout        time.Duration
		interactive    bool
		canary         string
		canaryPause    time.Duration
		autoRollback   bool
		noDestroy      bool
		adopt          bool
		stateLock      bool
		lockTimeout    time.Duration
		autoApprove    bool
		rollbackScope  string
		tags           string
		skipTags       string
		listTags       bool
		listTasks      bool
		listHosts      bool
		syntaxCheck    bool
		verboseOutput  bool
		backgroundMode bool
		lenient        bool
		// Profiling flags
		profileEnabled bool
		profileDir     string
		profileCPU     bool
		profileMem     bool
		profileTrace   bool
	)

	cmd := &cobra.Command{
		Use:   "apply [playbook]",
		Short: "Execute a playbook",
		Long: `Execute a playbook and apply configuration changes to target hosts.

This command runs the specified playbook, executing all tasks against the
inventory hosts. Changes are tracked in the state file for future reference.

Examples:
  # Execute a playbook
  onigirazu apply production.yml

  # Execute with custom inventory
  onigirazu apply production.yml --inventory hosts.yml

  # Dry-run mode (no changes)
  onigirazu apply production.yml --check

  # Show differences
  onigirazu apply production.yml --diff

  # Verbose output
  onigirazu apply production.yml --verbose

  # Interactive mode with beautiful TUI
  onigirazu apply production.yml --interactive`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			playbookPath := args[0]

			// apply's own -i/-s take priority; otherwise this run uses the
			// root command's (so in-process callers never need to touch
			// those package globals to steer this run)
			resolvedInventory := applyInventory
			if len(resolvedInventory) == 0 {
				resolvedInventory = inventoryPaths
			}
			resolvedState := applyState
			if !cmd.Flags().Changed("state") {
				resolvedState = statePath
			}

			// output_format and interactive_mode from the config stand for -o and
			// --interactive; they are needed before the rest of the config loads
			if !cmd.Flags().Changed("output") || !cmd.Flags().Changed("interactive") {
				if early, err := config.LoadConfigWithDiscovery(configPath, filepath.Dir(playbookPath)); err == nil {
					if early.IsSet("output_format") && !cmd.Flags().Changed("output") && early.OutputFormat != "" {
						outputFormat = early.OutputFormat
					}
					if early.IsSet("interactive_mode") && !cmd.Flags().Changed("interactive") {
						interactive = early.InteractiveMode
					}
				}
			}

			resultOut := io.Writer(os.Stdout)
			out := resultOut
			var runResult *types.PlaybookResult
			var runStart time.Time
			if outputFormat == "json" || outputFormat == "yaml" || onResult != nil || listHosts || syntaxCheck || listTasks {
				out = os.Stderr
				defer func() {
					if runResult == nil {
						return
					}
					if onResult != nil {
						onResult(runResult)
					} else {
						writeRunResult(resultOut, outputFormat, runResult, playbookPath, runStart)
					}
				}()
			}

			if onResult == nil && noColor {
				utils.EnableColors(false)
			}
			ctx := cmd.Context()
			var signalHandler *execution.SignalHandler
			if onResult == nil {
				signalHandler = execution.NewSignalHandlerWithWriter(ctx, 10*time.Second, out)
				defer signalHandler.Close()
				ctx = signalHandler.Context()
				signalHandler.RegisterCleanup(func() error {
					return sshpkg.GetGlobalPool().CloseAll()
				})
			}

			// Determine playbook directory for discovery
			playbookDir := filepath.Dir(playbookPath)

			// Load configuration with priority-based discovery
			cfg, err := config.LoadConfigWithDiscovery(configPath, playbookDir)
			if err != nil {
				return fmt.Errorf("failed to load configuration: %w", err)
			}
			factsCache := configureFactsCache(cfg, playbookDir, flushCache)
			secretResolver := secrets.NewResolver(cfg.Secrets)
			defer func() { _ = secretResolver.Close() }()

			// Override config with command line flags
			if verbose {
				cfg.LogLevel = "debug"
				cfg.Verbose = true
			}
			if logLevel != "info" {
				cfg.LogLevel = logLevel
			}
			if logFormat != "text" {
				cfg.LogFormat = logFormat
			}
			if outputFormat != "text" {
				cfg.OutputFormat = outputFormat
			}
			if parallel != 10 {
				cfg.MaxConcurrency = parallel
			}
			if resolvedState != ".onigirazu-state" {
				cfg.StateFile = resolvedState
			}
			if check || dryRun {
				cfg.CheckMode = true
				cfg.DryRun = true
			}
			if diff {
				cfg.ShowDiff = true
			}
			if noColor {
				cfg.ColorOutput = false
			}
			if interactive {
				cfg.InteractiveMode = true
			}
			// keys of the file that stand for flags, unless the flag is given
			if cfg.IsSet("show_diff") && !cmd.Flags().Changed("diff") {
				diff = cfg.ShowDiff
			}
			if cfg.IsSet("default_timeout") && !cmd.Flags().Changed("timeout") {
				timeout = cfg.DefaultTimeout
			}
			if cfg.IsSet("verbose") && cfg.Verbose && !verbose && !cmd.Flags().Changed("log-level") {
				cfg.LogLevel = "debug"
			}

			// Create TUI model early if interactive mode to capture all logs
			var tuiModel *execution.EnhancedTUIModel
			var logWriter io.Writer = out

			// the dashboard needs a terminal; -o json/yaml keeps stdout for the result
			if interactive && (onResult != nil || !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stderr.Fd())) ||
				outputFormat == "json" || outputFormat == "yaml") {
				fmt.Fprintln(os.Stderr, "Interactive mode needs a terminal and text output; running without the dashboard")
				interactive = false
			}
			runControl := engine.NewRunControl()
			if interactive {
				tuiModel = execution.NewEnhancedTUIModel()
				tuiModel.SetRunController(runControl)
				logWriter = tuiModel.GetLogWriter()
			}

			// Initialize logger - redirect to TUI if in interactive mode
			log := logger.NewEnhanced(cfg.LogLevel, logger.LogFormat(cfg.LogFormat), logWriter)
			if noColor {
				log.SetColors(false)
			}
			for _, w := range cfg.Warnings {
				log.Warn("%s", w)
			}

			// Set display mode based on verbosity flag or log level
			if verboseOutput || cfg.LogLevel == "debug" {
				if cfg.LogLevel == "debug" {
					log.SetMode(logger.LogModeDebug)
				} else {
					log.SetMode(logger.LogModeVerbose)
				}
			}

			// Print startup banner
			if cfg.IsColorOutputEnabled() {
				fmt.Fprintln(out, utils.Colors.Header("🍙 Starting Onigirazu Configuration Management Tool"))
			} else {
				fmt.Fprintln(out, "Starting Onigirazu Configuration Management Tool")
			}

			log.Info("Starting Onigirazu configuration management tool")
			log.Debug("Configuration loaded: max_concurrency=%d, log_level=%s", cfg.MaxConcurrency, cfg.LogLevel)

			// Print initialization phase with formatter
			log.PrintInitialization(logger.InitConfig{
				StateBackend:   cfg.StateFile,
				MaxConcurrency: cfg.MaxConcurrency,
				SSHStrictMode:  cfg.IsSSHStrictHostKeyEnabled(),
				ConfigPath:     configPath,
				LogLevel:       cfg.LogLevel,
				ColorOutput:    cfg.IsColorOutputEnabled(),
			})

			// Initialize audit recorder
			homeDir, err := os.UserHomeDir()
			if err != nil {
				log.Warn("Failed to get home directory for audit: %v", err)
			}
			var auditRecorder *audit.Recorder
			var executionID string
			if homeDir != "" {
				auditPath := filepath.Join(homeDir, ".onigirazu", "audit")
				auditConfig := audit.AuditConfig{
					Enabled:     true,
					StoragePath: auditPath,
				}
				auditRecorder, err = audit.NewRecorder(auditConfig, log)
				if err != nil {
					log.Warn("Failed to initialize audit recorder: %v", err)
				}
			} else {
				log.Warn("Audit recording disabled: cannot determine home directory")
			}

			// Initialize plugin system
			var pluginManager *plugins.Manager
			if pluginsConfig != "" {
				log.Info("Loading plugins from configuration: %s", pluginsConfig)
				pluginConfig, err := plugins.LoadConfig(pluginsConfig)
				if err != nil {
					log.Warn("Failed to load plugins configuration: %v", err)
					log.Info("Continuing without plugins")
				} else {
					// Create plugin manager with in-memory loader
					loader := plugins.NewInMemoryLoader()
					pluginManager = plugins.NewManager(loader)

					// Load plugins from configuration
					if err := plugins.LoadPluginsFromConfig(ctx, pluginManager, pluginConfig); err != nil {
						log.Warn("Failed to load plugins: %v", err)
						log.Info("Continuing without plugins")
						pluginManager = nil
					} else {
						allPlugins := pluginManager.ListAll()
						totalPlugins := 0
						for _, pluginList := range allPlugins {
							totalPlugins += len(pluginList)
						}
						log.Info("Plugins loaded successfully: %d plugins registered", totalPlugins)
					}
				}
			} else {
				// Try to auto-detect plugins.yml in playbook directory
				if playbookPath != "" {
					playbookDir := filepath.Dir(playbookPath)
					autoPluginsPath := filepath.Join(playbookDir, "plugins.yml")
					if _, err := os.Stat(autoPluginsPath); err == nil {
						log.Info("Auto-detected plugins configuration: %s", autoPluginsPath)
						pluginConfig, err := plugins.LoadConfig(autoPluginsPath)
						if err == nil {
							loader := plugins.NewInMemoryLoader()
							pluginManager = plugins.NewManager(loader)
							if err := plugins.LoadPluginsFromConfig(ctx, pluginManager, pluginConfig); err != nil {
								log.Warn("Failed to load auto-detected plugins: %v", err)
								pluginManager = nil
							} else {
								allPlugins := pluginManager.ListAll()
								totalPlugins := 0
								for _, pluginList := range allPlugins {
									totalPlugins += len(pluginList)
								}
								log.Info("Auto-detected plugins loaded: %d plugins registered", totalPlugins)
							}
						}
					}
				}
			}

			// Initialize components
			cacheManager := cache.NewManager(5 * time.Minute) // Default TTL of 5 minutes

			// Initialize SSH connection pool with host key manager and logger
			sshpkg.InitializeGlobalPoolWithLogger(cfg, log)
			log.Debug("SSH connection pool initialized (strict_mode=%v)", cfg.IsSSHStrictHostKeyEnabled())

			// Create template engine with plugin support
			var templateEngine *template.Engine
			if pluginManager != nil {
				templateEngine = template.NewEngineWithPlugins(pluginManager)
				log.Debug("Template engine initialized with plugin support")
			} else {
				templateEngine = template.NewEngine()
			}

			templateEngine.SetSecretLookup(secretResolver.Get)

			// Initialize state backend based on configuration
			stateConfig := state.NewDefaultConfig()
			backendFactory := state.NewBackendFactory(stateConfig)
			stateBackend, err := backendFactory.CreateBackend(cfg.StateFile)
			if err != nil {
				log.Warn("Failed to create state backend: %v, falling back to file backend", err)
				// Fallback to file backend
				stateBackend, _ = backendFactory.CreateFileBackend(cfg.StateFile)
			}

			log.Info("Using state backend: %v", stateConfig.Backend)

			// Also keep the enhanced manager for compatibility with execution engine
			stateManager := state.NewEnhancedManager(cfg.StateFile, log)

			// Create execution pool with signal handler's context for graceful shutdown support
			executionPool := execution.NewPoolWithContext(ctx, cfg.MaxConcurrency, log)
			progressTracker := progress.NewTrackerWithOptions(0, out, true)
			moduleRegistry := modules.NewRegistry()
			cfg.AnsibleBridge.CollectionsPath = parser.CollectionSearchPaths(filepath.Dir(playbookPath), cfg.CollectionsPath)
			moduleRegistry.SetBridgeConfig(cfg.AnsibleBridge)
			var callbacks []plugins.CallbackPlugin
			if pluginManager != nil {
				// module plugins are used like built-in modules
				for _, p := range pluginManager.List(plugins.PluginTypeModule) {
					if module, ok := p.(plugins.ModulePlugin); ok {
						if err := moduleRegistry.Register(module.GetName(), module); err != nil {
							log.Warn("Module plugin %s not registered: %v", module.GetName(), err)
						}
					}
				}
				for _, p := range pluginManager.List(plugins.PluginTypeCallback) {
					if cb, ok := p.(plugins.CallbackPlugin); ok {
						callbacks = append(callbacks, cb)
					}
				}
			}

			// Initialize parser and inventory manager
			enhancedParser := parser.NewEnhancedParser(templateEngine, log)
			enhancedParser.SetRoleSearch(cfg.RolesPath, cfg.CollectionsPath)

			// Enable lenient mode if requested
			if lenient {
				enhancedParser.SetLenient(true)
			}

			// Set up module syntax validator with available modules
			moduleSyntaxValidator := validator.NewModuleSyntaxValidatorWithBridge(moduleRegistry.ListModules(), cfg.AnsibleBridge)
			enhancedParser.SetModuleSyntaxValidator(moduleSyntaxValidator)

			inventoryManager := inventory.NewManager(enhancedParser, log, cacheManager)

			// Enable lenient mode in manager if requested
			if lenient {
				inventoryManager.SetLenient(true)
			}

			// Initialize execution engine
			executionEngine := engine.NewExecutionEngine(
				cfg,
				log,
				stateManager,
				inventoryManager,
				moduleRegistry,
				templateEngine,
				progressTracker,
				executionPool,
				cacheManager,
			)
			if obs, ok := cmd.Context().Value(runObserverKey{}).(engine.ExecutionObserverI); ok {
				executionEngine.AttachObserver(obs)
			}
			executionEngine.SetOutput(out)
			executionEngine.SetFactsCache(factsCache)
			executionEngine.SetCallbacks(callbacks)
			executionEngine.SetRolesPath(filepath.Join(filepath.Dir(playbookPath), "roles"))
			executionEngine.SetRoleSearch(cfg.RolesPath, cfg.CollectionsPath)
			executionEngine.SetPlaybookDir(filepath.Dir(playbookPath))
			// the dashboard shows the diff of a changed file in its details
			executionEngine.SetShowDiff(diff || interactive)
			executionEngine.SetRunControl(runControl)

			// safe apply: canary, health checks, rollback of an unhealthy batch
			if rollbackScope != "batch" && rollbackScope != "run" {
				return fmt.Errorf("--rollback-scope: expected batch or run, got %q", rollbackScope)
			}
			executionEngine.SetSafeApply(engine.SafeApply{Canary: canary, CanaryPause: canaryPause,
				AutoRollback: autoRollback, Scope: rollbackScope})
			restorer := rollback.NewRollbackExecutor(nil, moduleRegistry, log).WithHosts(
				undoHosts(ctx, inventoryManager, executionEngine.ResolveUndoConnection))
			executionEngine.SetRestorer(restorer.RestoreResults)

			policy, policySource, err := security.LoadPolicy(securityPolicyPath)
			if err != nil {
				return err
			}
			executionEngine.SetSecurityPolicy(policy)

			// -e / --extra-vars and --limit
			if len(extraVars) > 0 {
				vars, err := parseExtraVars(extraVars)
				if err != nil {
					return err
				}
				executionEngine.SetExtraVars(vars)
				// Direct -e is controller source. Jobs accept templates only
				// from configured names that a request did not replace.
				var literal map[string]bool
				if source, job := ctx.Value(jobSourceKey{}).(map[string]bool); job {
					literal = make(map[string]bool, len(vars))
					for k := range vars {
						literal[k] = !source[k]
					}
				}
				executionEngine.SetJobData(literal)
				inventoryManager.SetConnectionSources(vars, literal)
			}
			if exclude != "" {
				if limit == "" {
					limit = "all"
				}
				limit += ":!" + exclude
			}
			executionEngine.SetLimit(limit)
			executionEngine.SetForceBecome(become || becomeUser != "", becomeUser)
			executionEngine.SetStartAtTask(startAtTask)
			executionEngine.SetVerifyOnly(verifyOnly)
			executionEngine.SetSkipVerify(skipVerify)

			if policySource != "" {
				log.Info("Security policy loaded from %s", policySource)
			} else {
				log.Debug("No security policy file found, running without restrictions")
			}

			// Set execution timeout
			if timeout > 0 {
				var timeoutCancel context.CancelFunc
				ctx, timeoutCancel = context.WithTimeout(ctx, timeout)
				defer timeoutCancel()
			}

			// Set up tag filtering
			if tags != "" || skipTags != "" {
				tagFilter, err := tagfilter.New(tags, skipTags)
				if err != nil {
					return fmt.Errorf("failed to create tag filter: %w", err)
				}
				executionEngine.SetTagFilter(tagFilter)
				log.Info("Tag filtering enabled: %s", tagFilter.String())
			}

			// Load inventory from multiple sources (files, directories, dynamic scripts)
			var finalInventoryPaths []string
			if len(resolvedInventory) > 0 {
				// Use specified inventory paths
				finalInventoryPaths = resolvedInventory
			} else {
				// Try to find inventory file in playbook directory (auto-discovery)
				playbookDir := filepath.Dir(playbookPath)
				foundPath, err := enhancedParser.FindInventoryFile(playbookDir)
				if err != nil {
					log.Warn("No inventory file found in playbook directory: %v", err)
					log.Info("Continuing without inventory: only 'localhost' is available (runs locally)")
					finalInventoryPaths = []string{"localhost,"}
				} else {
					finalInventoryPaths = []string{foundPath}
					log.Info("Auto-detected inventory source: %s", foundPath)
				}
			}

			// Load inventory from multiple sources if we have paths
			if len(finalInventoryPaths) > 0 {
				log.Info("Loading inventory from %d source(s) with last-occurrence-wins merge strategy",
					len(finalInventoryPaths))

				// Create multi-source loader
				multiSourceLoader := inventory.NewMultiSourceLoader(
					enhancedParser,
					log,
					cacheManager,
					10*time.Minute, // Dynamic inventory cache TTL
				)

				// group_vars/ and host_vars/ next to the playbook as well
				multiSourceLoader.AddVarsDir(filepath.Dir(playbookPath))

				// Load from all sources
				mergedInventory, err := multiSourceLoader.LoadFromMultipleSources(ctx, finalInventoryPaths)
				if err != nil {
					return fmt.Errorf("failed to load inventory from multiple sources: %w", err)
				}

				// Update inventory manager with merged inventory
				if err := inventoryManager.SetInventory(mergedInventory); err != nil {
					return fmt.Errorf("failed to set merged inventory: %w", err)
				}

				// Print inventory info with formatter using stats
				stats := inventoryManager.GetInventoryStats()
				hostCount := 0
				groupCount := 0
				if groupsCnt, ok := stats["groups"].(int); ok {
					groupCount = groupsCnt
				}
				if hostsCnt, ok := stats["total_hosts"].(int); ok {
					hostCount = hostsCnt
				}

				// Show merged inventory info
				sourcesStr := strings.Join(finalInventoryPaths, ", ")
				log.PrintInventoryLoaded(logger.InventoryInfo{
					Path:       sourcesStr,
					GroupCount: groupCount,
					HostCount:  hostCount,
				})
			}

			// Parse playbook
			log.Info("Parsing playbook: %s", playbookPath)
			playbook, err := enhancedParser.ParsePlaybook(ctx, playbookPath)
			if err != nil {
				return fmt.Errorf("failed to parse playbook: %w", err)
			}

			log.Info("Playbook parsed successfully: %s (%d plays)", playbook.Name, len(playbook.Plays))

			// Print playbook info with formatter
			log.PrintPlaybookLoaded(logger.PlaybookInfo{
				Path:      playbookPath,
				PlayCount: len(playbook.Plays),
				Name:      playbook.Name,
			})

			// Handle --list-tags flag
			if listTags {
				tagsResult, err := tagdiscovery.DiscoverTags(playbook)
				if err != nil {
					return fmt.Errorf("failed to discover tags: %w", err)
				}

				// Format and display output
				var result string
				switch outputFormat {
				case "json":
					result = output.FormatTagsJSON(tagsResult)
				case "yaml":
					result = output.FormatTagsYAML(tagsResult)
				case "csv":
					result = output.FormatTagsCSV(tagsResult)
				default:
					result = output.FormatTagsText(tagsResult)
				}
				fmt.Fprint(resultOut, result)
				return nil
			}

			// --syntax-check: the playbook parsed and validated above
			if syntaxCheck {
				fmt.Fprintf(resultOut, "\nplaybook: %s\n", playbookPath)
				return nil
			}
			// --list-hosts: the hosts of every play, as ansible-playbook prints them
			if listHosts {
				fmt.Fprintf(resultOut, "\nplaybook: %s\n", playbookPath)
				for i := range playbook.Plays {
					play := &playbook.Plays[i]
					hosts, err := executionEngine.PlayHosts(play)
					if err != nil {
						return err
					}
					fmt.Fprintf(resultOut, "\n  play #%d (%s): %s\tTAGS: [%s]\n    pattern: ['%s']\n    hosts (%d):\n",
						i+1, play.Hosts, play.Name, strings.Join(play.Tags, ", "), play.Hosts, len(hosts))
					for _, h := range hosts {
						fmt.Fprintf(resultOut, "      %s\n", h.Name)
					}
				}
				return nil
			}

			// Handle --list-tasks flag
			if listTasks {
				tasksResult, err := taskpreview.PreviewTasks(playbook, tags, skipTags)
				if err != nil {
					return fmt.Errorf("failed to preview tasks: %w", err)
				}

				// Format and display output
				var result string
				switch outputFormat {
				case "json":
					result = output.FormatTasksJSON(tasksResult)
				case "yaml":
					result = output.FormatTasksYAML(tasksResult)
				case "csv":
					result = output.FormatTasksCSV(tasksResult)
				default:
					result = output.FormatTasksText(tasksResult)
				}
				fmt.Fprint(resultOut, result)
				return nil
			}

			// Set check mode if specified
			if cfg.IsCheckMode() {
				if cfg.IsColorOutputEnabled() {
					fmt.Fprintln(out, utils.Colors.Warning("⚠️  Running in check mode (dry-run) - no changes will be made"))
				} else {
					fmt.Fprintln(out, "Running in check mode (dry-run) - no changes will be made")
				}
				log.Info("Running in check mode (dry-run)")
			}

			// Start progress tracking
			progressTracker.StartTracking()
			defer progressTracker.Stop()

			// Start audit recording
			if auditRecorder != nil {
				// Create a single inventory path string for audit recording
				inventoryPathForAudit := strings.Join(finalInventoryPaths, ", ")
				executionID, err = auditRecorder.StartExecution(playbookPath, inventoryPathForAudit, []string{})
				if err != nil {
					log.Warn("Failed to start audit recording: %v", err)
				} else {
					log.Info("Audit recording started: execution_id=%s", executionID)
				}
			}

			// Print execution start with formatter
			log.PrintExecutionStart()

			// Setup TUI if interactive mode is requested
			if interactive && tuiModel != nil {
				// Attach TUI as observer to execution engine to receive live events
				executionEngine.AttachObserver(tuiModel)
				// Start TUI in a goroutine
				go func() {
					if err := tuiModel.Start(); err != nil {
						log.Warn("Failed to start interactive TUI: %v", err)
					}
				}()
				// Wait for TUI to be ready before starting playbook
				if err := tuiModel.WaitForReady(5 * time.Second); err != nil {
					log.Warn("TUI startup timeout: %v", err)
				}
			}

			// Set up signal handler callbacks for graceful shutdown
			if signalHandler != nil {
				signalHandler.SetCancelCallbacks(
					// onConfirm callback - graceful shutdown with state saving
					func(saveState bool) error {
						// Stop all running tasks via execution pool
						executionPool.StopAll()

						// Record execution interruption in audit
						if auditRecorder != nil && executionID != "" {
							if saveState {
								_ = auditRecorder.SetMetadata("interrupt_status", "saved")
							} else {
								_ = auditRecorder.SetMetadata("interrupt_status", "discarded")
							}
						}

						// Save state if requested
						if saveState && stateManager != nil {
							fmt.Fprintln(out, "Saving state...")
							// Load current state first
							currentState, err := stateManager.LoadState(ctx)
							if err != nil {
								log.Warn("Failed to load state: %v", err)
								currentState = &types.State{
									Version:   state.CurrentVersion,
									Variables: make(map[string]interface{}),
									Checksums: make(map[string]string),
								}
							}
							// Save state with loaded data
							if err := stateManager.SaveState(ctx, currentState); err != nil {
								log.Warn("Failed to save state: %v", err)
							} else {
								fmt.Fprintln(out, "✓ State saved successfully")
							}
						} else {
							fmt.Fprintln(out, "State discarded as requested")
						}

						return nil
					},
					// onForce callback - immediate shutdown
					func() error {
						// Force stop all tasks immediately
						executionPool.KillAll()

						// Try to record force termination in audit
						if auditRecorder != nil && executionID != "" {
							_ = auditRecorder.SetMetadata("execution_force_terminated", map[string]interface{}{
								"timestamp": time.Now(),
								"reason":    "force_interrupt",
							})
						}

						return nil
					},
				)
			}

			// === METRICS SERVER SETUP ===
			var metricsInstance *metrics.Metrics
			if cfg.IsMetricsEnabled() {
				log.Info("Metrics collection enabled")
				metricsInstance = metrics.NewMetricsWithPrometheus()

				// Build metrics server address
				metricsAddr := fmt.Sprintf("%s:%d", cfg.GetMetricsListenAddress(), cfg.GetMetricsPort())

				// Start metrics server in a goroutine
				go func() {
					log.Info("Starting metrics HTTP server on %s%s", metricsAddr, cfg.GetMetricsPath())
					if err := metricsInstance.StartMetricsServer(
						metricsAddr,
						cfg.GetMetricsAuthToken(),
						cfg.GetMetricsIPWhitelist(),
					); err != nil {
						log.Warn("Metrics server error: %v", err)
					}
				}()

				// Register cleanup for graceful shutdown
				if signalHandler != nil {
					signalHandler.RegisterCleanup(func() error {
						log.Info("Shutting down metrics server")
						// Note: metrics server shutdown would need to be implemented separately
						// The current implementation uses ListenAndServe which blocks
						return nil
					})
				}
				log.Info("Metrics server configured - endpoints available at http://%s%s", metricsAddr, cfg.GetMetricsPath())
				if cfg.GetMetricsAuthToken() != "" {
					log.Info("  - Bearer token authentication enabled")
				}
				if len(cfg.GetMetricsIPWhitelist()) > 0 {
					log.Info("  - IP whitelist enabled (%d IPs)", len(cfg.GetMetricsIPWhitelist()))
				}
			}

			// the engine counts into the instance the metrics server serves
			executionEngine.SetMetrics(metricsInstance)

			// === EXECUTION ===
			log.Info("Starting playbook execution")
			// -u / --private-key apply to the loaded inventory
			executionEngine.SetRemoteUser(remoteUser)
			if remoteUser != "" || privateKey != "" {
				inventoryManager.ApplyHostOverrides(remoteUser, privateKey)
			}

			startTime := time.Now()

			// Initialize profiler if enabled
			var profileMgr *profiler.ProfileManager
			if profileEnabled {
				cfg := profiler.Config{
					Enabled:   true,
					OutputDir: profileDir,
					CPU:       profileCPU && !profileTrace, // Trace disables CPU profiling
					Memory:    profileMem,
					Trace:     profileTrace,
				}
				var err error
				profileMgr, err = profiler.NewProfileManager(cfg)
				if err != nil {
					log.Warn("Failed to initialize profiler: %v", err)
				} else {
					if err := profileMgr.StartProfiling(); err != nil {
						log.Warn("Failed to start profiling: %v", err)
					} else {
						log.Info("Profiling enabled - output: %s", profileDir)
					}
					// Ensure profiling stops even if execution fails
					defer func() {
						if err := profileMgr.StopProfiling(); err != nil {
							log.Warn("Failed to stop profiling: %v", err)
						}
						if report, err := profileMgr.GenerateReport(); err == nil && report != "" {
							log.Info("Profiling report:\n%s", report)
						}
					}()
				}
			}

			// one apply of a playbook at a time: its managed state
			mstore, err := managedStore(cfg, playbookPath)
			if err != nil {
				return err
			}
			if adopt && !cfg.IsCheckMode() {
				return fmt.Errorf("--adopt goes with --check: it records what exists and changes nothing")
			}
			executionEngine.SetAdopt(adopt)
			executionEngine.SetCheckMode(cfg.IsCheckMode())
			if (!cfg.IsCheckMode() || adopt) && stateLock {
				lock, err := mstore.Lock(ctx, "apply", lockTimeout)
				if err != nil {
					return err
				}
				defer func() {
					if err := lock.Release(); err != nil {
						log.Warn("Managed state lock: %v", err)
					}
				}()
			}

			result, err := executionEngine.ExecutePlaybook(ctx, playbook)
			duration := time.Since(startTime)
			// state and audit are saved after the run even when --timeout or
			// Ctrl-C ended it
			saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer saveCancel()
			runResult, runStart = result, startTime
			if result != nil {
				result.ExecutionID = executionID // before any early return hands it to onResult
			}
			var mrun *managedRun
			if result != nil && !verifyOnly {
				complete := limit == "" && tags == "" && skipTags == "" && startAtTask == "" && ctx.Err() == nil && !runControl.Stopped()
				mrun = updateManagedState(saveCtx, mstore, result, executionEngine.ManagedScopes(), complete, limit == "",
					cfg.IsCheckMode(), adopt, log)
				if onResult == nil && outputFormat != "json" && outputFormat != "yaml" {
					for _, line := range result.Kept {
						fmt.Fprintln(resultOut, line)
					}
					printOrphans(resultOut, result.Orphans)
				}
			}
			// diff: true of a task shows its change without --diff
			if onResult == nil && result != nil && outputFormat != "json" && outputFormat != "yaml" {
				printDiffs(resultOut, result, diff)
			}
			if err == nil && !executionEngine.StartAtTaskFound() {
				err = fmt.Errorf("--start-at-task: no task named %q ran", startAtTask)
			}

			// Wait for TUI to finish if it's running (user presses Q to exit)
			if interactive && tuiModel != nil {
				tuiModel.WaitForExit()
				// X in the dashboard: main runs apply again on the failed hosts
				if hosts := tuiModel.RerunHosts(); len(hosts) > 0 {
					rerunLimit = strings.Join(hosts, ",")
				}
			}

			if err != nil {
				if onResult == nil && (err == context.Canceled || strings.Contains(err.Error(), "context canceled")) {
					fmt.Fprintf(os.Stderr, "\n⚠️  Playbook execution interrupted by user\n")
					os.Exit(130)
				}
				return fmt.Errorf("playbook execution failed: %w", err)
			}

			// resources that left the playbook: removed or put back
			if !verifyOnly && !noDestroy && !cfg.IsCheckMode() && result != nil && !result.Failed {
				known := func(host string) bool {
					hosts, err := inventoryManager.GetHosts(host)
					return err == nil && len(hosts) > 0
				}
				if err := mrun.destroyOrphans(saveCtx, restorer, result, known, confirmDestroy(autoApprove), out, log); err != nil {
					return err
				}
			}

			// Display results
			log.Info("Playbook execution completed in %v", duration)

			// Record plays and tasks in audit if recorder is available
			if auditRecorder != nil && executionID != "" && result != nil {
				recordAuditResults(auditRecorder, result, log)
			}

			execResult := execution.FromPlaybookResult(result, playbookPath, filepath.Base(playbookPath), startTime, duration)

			// === PHASE 2A: Cache Execution Results ===
			// Save results to cache for later retrieval without re-execution
			if homeDir != "" {
				cacheDir := filepath.Join(homeDir, ".onigirazu", "cache", "executions")
				cacheMgr, err := execution.NewCacheManagerWithPath(cacheDir)
				if err == nil {
					// Save to cache
					if err := cacheMgr.Save(execResult); err != nil {
						log.Warn("Failed to cache execution results: %v", err)
					} else {
						log.Debug("Execution results cached: %s", execResult.ExecutionID)
					}
				}
			}

			// === PHASE 2B: Handle Execution Modes ===
			// Background mode: Return execution ID immediately
			if backgroundMode {
				execID := fmt.Sprintf("exec-%d", time.Now().Unix())
				fmt.Fprintf(out, "\n✓ Playbook started in background\n")
				fmt.Fprintf(out, "Execution ID: %s\n", execID)
				fmt.Fprintf(out, "\nView results with:\n")
				fmt.Fprintf(out, "  onigirazu show-execution %s\n", execID)
				fmt.Fprintf(out, "  onigirazu show-execution %s --verbose\n", execID)
				fmt.Fprintf(out, "  onigirazu show-execution %s --debug\n", execID)
				return nil
			}

			// Display results (after the dashboard has closed in interactive mode)
			{
				displayMode := execution.DisplayNormal
				if verboseOutput || cfg.LogLevel == "debug" {
					if cfg.LogLevel == "debug" {
						displayMode = execution.DisplayDebug
					} else {
						displayMode = execution.DisplayVerbose
					}
				}

				useColors := cfg.IsColorOutputEnabled() && utils.IsColorTerminalFor(out)
				displayer := execution.NewDisplayerWithWriter(displayMode, useColors, out)

				displayer.DisplayExecution(execResult)
			}

			// Prepare execution summary
			// Use progress tracker stats if available (more accurate), otherwise use result fields
			summary := logger.ExecutionSummary{
				TotalDuration: duration,
				PlayCount:     len(result.Plays),
				Stats:         result.Stats,
				HostResults:   make(map[string]logger.HostResultSummary),
			}

			// Get task counts from progress tracker if available
			trackerStats := progressTracker.GetStats()
			if trackerStats != nil {
				if total, ok := trackerStats["total"].(int); ok {
					summary.TaskCount = total
				}
				if completed, ok := trackerStats["completed"].(int); ok {
					summary.SuccessCount = completed
				}
				if failed, ok := trackerStats["failed"].(int); ok {
					summary.FailedCount = failed
				}
				if skipped, ok := trackerStats["skipped"].(int); ok {
					summary.SkippedCount = skipped
				}
			} else {
				// Fallback to result fields
				summary.TaskCount = result.TotalTasks
				summary.SuccessCount = result.SuccessTasks
				summary.FailedCount = result.FailedTasks
				summary.SkippedCount = result.SkippedTasks
			}

			// Calculate changed count from result
			summary.ChangedCount = result.ChangedTasks

			// Populate per-host breakdown from plays
			if result.Plays != nil {
				for _, play := range result.Plays {
					if len(play.Hosts) > 0 {
						for _, hostResult := range play.Hosts {
							hostname := hostResult.Host
							existing, found := summary.HostResults[hostname]

							// Count task results for this host
							tasksOK := 0
							tasksChanged := 0
							tasksFailed := 0
							tasksSkipped := 0

							for _, task := range hostResult.Tasks {
								if task.Skipped {
									tasksSkipped++
								} else if task.Failed && task.Ignored {
									// handled by ignore_errors or a rescue
									tasksOK++
								} else if task.Failed {
									tasksFailed++
								} else if task.Changed {
									tasksChanged++
								} else if task.Success {
									tasksOK++
								}
							}

							// Determine overall status
							hostStatus := "OK"
							if tasksFailed > 0 {
								hostStatus = "FAILED"
							} else if tasksChanged > 0 {
								hostStatus = "CHANGED"
							}

							// Accumulate counts for hosts that appear in multiple plays
							if found {
								existing.TasksOK += tasksOK
								existing.TasksChanged += tasksChanged
								existing.TasksFailed += tasksFailed
								existing.TasksSkipped += tasksSkipped
								// Update status if this play shows failure
								if hostStatus == "FAILED" {
									existing.Status = "FAILED"
								} else if hostStatus == "CHANGED" && existing.Status != "FAILED" {
									existing.Status = "CHANGED"
								}
								summary.HostResults[hostname] = existing
							} else {
								summary.HostResults[hostname] = logger.HostResultSummary{
									Hostname:     hostname,
									TasksOK:      tasksOK,
									TasksChanged: tasksChanged,
									TasksFailed:  tasksFailed,
									TasksSkipped: tasksSkipped,
									Status:       hostStatus,
								}
							}
						}
					}
				}
			}

			if result.Failed {
				log.Error("Playbook execution failed")
				// Print formatted execution end
				log.PrintExecutionEnd(summary)

				// Still save state even on failure for audit trail
				currentState := &types.State{
					Version:   state.CurrentVersion,
					LastRun:   time.Now(),
					Playbook:  playbookPath,
					Variables: result.Variables,
					Checksums: make(map[string]string),
				}
				if currentState.Variables == nil {
					currentState.Variables = make(map[string]interface{})
				}
				if len(result.Plays) > 0 {
					currentState.Results = result.Plays
				}

				if !cfg.IsCheckMode() {
					if err := stateManager.SaveState(saveCtx, currentState); err != nil {
						log.Warn("Failed to save state after failure (manager): %v", err)
					}

					// Also save to backend
					if err := stateBackend.SaveState(saveCtx, currentState); err != nil {
						log.Warn("Failed to save state to backend: %v", err)
					} else {
						log.Info("State file saved to backend (failure recorded)")
					}
				}

				// Complete audit with failure status
				if auditRecorder != nil && executionID != "" {
					if _, err := auditRecorder.CompleteExecution(audit.StatusFailure, 1, result.Error); err != nil {
						log.Warn("Failed to complete audit recording: %v", err)
					}
				}

				// what the failed run changed can be rolled back too
				if homeDir != "" && (!cfg.IsCheckMode() || changedForReal(result)) {
					saveRunSnapshot(homeDir, playbookPath, result, log)
				}
				if runControl.Stopped() {
					return fmt.Errorf("run stopped by user before it finished")
				}
				if result.RolledBack {
					printRollout(out, result.Rollout)
					return &ExitError{Code: 5, Message: "an unhealthy batch was rolled back; the rollout stopped"}
				}
				printRollout(out, result.Rollout)
				return fmt.Errorf("playbook execution failed")
			}

			printRollout(out, result.Rollout)
			log.Info("Playbook execution successful")
			// Print formatted execution end
			log.PrintExecutionEnd(summary)

			// Snapshot for rollback (in check mode only check_mode: false changes something)
			if homeDir != "" && (!cfg.IsCheckMode() || changedForReal(result)) {
				saveRunSnapshot(homeDir, playbookPath, result, log)
			}

			// Save final state with playbook results
			currentState := &types.State{
				Version:   state.CurrentVersion,
				LastRun:   time.Now(),
				Playbook:  playbookPath,
				Variables: result.Variables,
				Checksums: make(map[string]string),
			}
			if currentState.Variables == nil {
				currentState.Variables = make(map[string]interface{})
			}

			// Add playbook results to state
			if len(result.Plays) > 0 {
				currentState.Results = result.Plays
			}

			if cfg.IsCheckMode() {
				log.Info("Check mode: state file and snapshot left untouched")
			} else {
				log.Info("Saving state to: %s", cfg.StateFile)
				// a file backend writes the same file (with its backups):
				// writing it twice cost a full serialization of the run
				if stateBackend.GetPath() != cfg.StateFile {
					if err := stateManager.SaveState(saveCtx, currentState); err != nil {
						log.Warn("Failed to save final state (manager): %v", err)
					}
				}

				// Also save to backend
				if err := stateBackend.SaveState(saveCtx, currentState); err != nil {
					log.Warn("Failed to save final state to backend: %v", err)
				} else {
					log.Info("State file successfully saved to backend with %d play results", len(currentState.Results))
					log.Debug("State backend path: %s", stateBackend.GetPath())
				}
			}

			// Complete audit with success status
			if auditRecorder != nil && executionID != "" {
				if _, err := auditRecorder.CompleteExecution(audit.StatusSuccess, 0, ""); err != nil {
					log.Warn("Failed to complete audit recording: %v", err)
				}
			}

			log.Info("Onigirazu execution completed successfully")
			return nil
		},
	}

	// Command-specific flags
	cmd.Flags().BoolVarP(&check, "check", "C", false, "Check mode (dry-run)")
	cmd.Flags().BoolVarP(&diff, "diff", "d", false, "Show differences when changing files")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Dry run mode (alias for --check)")
	cmd.Flags().StringVar(&pluginsConfig, "plugins-config", "", "Path to plugins configuration file")
	cmd.Flags().StringVarP(&logLevel, "log-level", "l", "info", "Log level (debug, info, warn, error)")
	cmd.Flags().StringVar(&logFormat, "log-format", "text", "Log format (text, json)")
	cmd.Flags().StringVarP(&outputFormat, "output", "o", "text", "Output format (text, json, yaml)")
	cmd.Flags().StringArrayVarP(&extraVars, "extra-vars", "e", nil, "Variables that override all others: key=value ..., JSON/YAML, or @file (repeatable)")
	cmd.Flags().StringVar(&limit, "limit", "", "Run only on hosts matching this pattern (e.g. web1, web:!web3)")
	cmd.Flags().StringVar(&exclude, "exclude", "", "Leave out hosts matching this pattern (as --limit 'all:!PATTERN')")
	cmd.Flags().BoolVar(&flushCache, "flush-cache", false, "Forget the cached facts of every host before the run")
	cmd.Flags().BoolVarP(&become, "become", "b", false, "Use privilege escalation in every play")
	cmd.Flags().StringVar(&becomeUser, "become-user", "", "User to become (implies --become)")
	cmd.Flags().StringVarP(&remoteUser, "user", "u", "", "SSH user for every host")
	cmd.Flags().StringVar(&privateKey, "private-key", "", "SSH private key for every host")
	cmd.Flags().StringVar(&startAtTask, "start-at-task", "", "Skip tasks until the one with this name")
	cmd.Flags().BoolVar(&verifyOnly, "verify-only", false, "Run only the plays' verify: checks (what `onigirazu verify` does)")
	_ = cmd.Flags().MarkHidden("verify-only")
	cmd.Flags().BoolVar(&skipVerify, "skip-verify", false, "Do not run the plays' verify: checks")
	_ = cmd.Flags().MarkHidden("skip-verify")
	cmd.MarkFlagsMutuallyExclusive("verify-only", "skip-verify")
	cmd.Flags().IntVarP(&parallel, "parallel", "f", 10, "Number of parallel executions")
	cmd.Flags().DurationVarP(&timeout, "timeout", "t", 30*time.Minute, "Execution timeout")
	cmd.Flags().BoolVar(&interactive, "interactive", false, "Interactive mode with beautiful TUI")
	cmd.Flags().StringVar(&canary, "canary", "", "Run the first batch on this many hosts (N or P%) and check it before the rest")
	cmd.Flags().DurationVar(&canaryPause, "canary-pause", 0, "After a healthy canary batch, wait this long and check its health again")
	cmd.Flags().BoolVar(&autoRollback, "auto-rollback", false, "Roll back a batch whose tasks or health checks failed, and stop")
	cmd.Flags().BoolVar(&adopt, "adopt", false, "With --check: record the resources the playbook manages that already exist as adopted in the managed state")
	cmd.Flags().BoolVar(&noDestroy, "no-destroy", false, "Keep the resources that left the playbook (plan keeps listing them)")
	cmd.Flags().BoolVar(&stateLock, "lock", true, "Lock the playbook's managed state for the run")
	cmd.Flags().DurationVar(&lockTimeout, "lock-timeout", 0, "Wait this long for another run's state lock")
	cmd.Flags().BoolVar(&autoApprove, "auto-approve", false, "Remove or put back the resources that left the playbook without asking")
	cmd.Flags().StringVar(&rollbackScope, "rollback-scope", "batch", "What a rollback undoes: batch (the unhealthy batch) or run (every batch so far)")
	cmd.Flags().StringVar(&tags, "tags", "", "Only run tasks with these tags (comma-separated). Use 'tagged' for tasks with any tag, 'untagged' for tasks without tags, 'all' for default behavior")
	cmd.Flags().StringVar(&skipTags, "skip-tags", "", "Skip tasks with these tags (comma-separated)")
	cmd.Flags().BoolVar(&listTags, "list-tags", false, "List all available tags in the playbook without executing")
	cmd.Flags().BoolVar(&listTasks, "list-tasks", false, "List tasks that would execute with current filters")
	cmd.Flags().BoolVar(&listHosts, "list-hosts", false, "List the hosts of every play (with --limit) and exit")
	cmd.Flags().BoolVar(&syntaxCheck, "syntax-check", false, "Parse and validate the playbook and exit")
	cmd.Flags().BoolVar(&verboseOutput, "verbose-output", false, "Use verbose output formatting (more details)")
	cmd.Flags().BoolVar(&backgroundMode, "background", false, "Run in background mode (returns immediately, use show-execution to view results)")

	// Inventory flags
	cmd.Flags().StringArrayVarP(&applyInventory, "inventory", "i", nil, "Inventory file, directory or script, or a host list such as host1,user@host2:2222 (repeatable; default: the root command's -i)")
	cmd.Flags().StringVarP(&applyState, "state", "s", ".onigirazu-state", "Path to state file")
	cmd.Flags().BoolVar(&lenient, "lenient", false, "Lenient mode: skip inventory validation errors and process what is valid")

	// Profiling flags
	cmd.Flags().BoolVar(&profileEnabled, "profile", false, "Enable profiling (CPU, memory, trace)")
	cmd.Flags().StringVar(&profileDir, "profile-dir", ".onigirazu/profiles", "Output directory for profile files")
	cmd.Flags().BoolVar(&profileCPU, "profile-cpu", true, "Profile CPU usage (enabled by default with --profile)")
	cmd.Flags().BoolVar(&profileMem, "profile-mem", true, "Profile memory usage (enabled by default with --profile)")
	cmd.Flags().BoolVar(&profileTrace, "profile-trace", false, "Generate execution trace (disables CPU profiling)")

	return cmd
}

// recordAuditResults records playbook execution results in the audit log
func recordAuditResults(recorder *audit.Recorder, result *types.PlaybookResult, log interface{}) {
	if recorder == nil || result == nil {
		return
	}

	// Get a logger for error messages
	logger, ok := log.(interface {
		Warn(format string, args ...interface{})
	})
	if !ok {
		return
	}

	// Record each play
	for playIndex, play := range result.Plays {
		// the task results live per host
		var playTasks []types.TaskResult
		for _, h := range play.Hosts {
			for _, t := range h.Tasks {
				if t.Host == "" {
					t.Host = h.Host
				}
				playTasks = append(playTasks, t)
			}
		}
		playTasks = append(playTasks, play.Tasks...)

		// Get unique hosts for this play
		hosts := make([]string, 0)
		hostMap := make(map[string]bool)

		for _, task := range playTasks {
			if _, seen := hostMap[task.Host]; !seen && task.Host != "" {
				hosts = append(hosts, task.Host)
				hostMap[task.Host] = true
			}
		}

		// Record play execution
		playRecorder := recorder.RecordPlay(play.Name, playIndex, hosts)
		if playRecorder == nil {
			logger.Warn("Failed to create play recorder for play %d: %s", playIndex, play.PlayName)
			continue
		}

		// Record each task in the play
		for _, task := range playTasks {
			// Convert task status
			var taskStatus audit.TaskStatus
			if task.Failed {
				taskStatus = audit.TaskStatusFailed
			} else if task.Skipped {
				taskStatus = audit.TaskStatusSkipped
			} else if task.Changed {
				taskStatus = audit.TaskStatusChanged
			} else {
				taskStatus = audit.TaskStatusOk
			}

			// Create audit task result
			auditTaskResult := audit.TaskResult{
				Name:       task.TaskName,
				Module:     task.Module,
				Status:     taskStatus,
				Host:       task.Host,
				Duration:   task.Duration.Seconds(),
				StartTime:  task.Timestamp,
				EndTime:    task.Timestamp.Add(task.Duration),
				Changed:    task.Changed,
				ReturnCode: 0,
				Error:      task.Error,
			}

			// Add output as JSON string if available
			if task.Output != nil {
				if jsonBytes, err := json.Marshal(task.Output); err == nil {
					auditTaskResult.Output = string(jsonBytes)
				}
			}

			// Record the task result
			if err := recorder.RecordTaskResult(auditTaskResult); err != nil {
				logger.Warn("Failed to record task result for %s on %s: %v", task.TaskName, task.Host, err)
			}
		}

		// Mark play as complete
		playStatus := audit.StatusSuccess
		if !play.Success {
			playStatus = audit.StatusFailure
		}
		playRecorder.Complete(playStatus)
	}
}

// writeRunResult prints the machine-readable result of a run: status,
// totals, and every task with its result per host
func writeRunResult(w io.Writer, format string, result *types.PlaybookResult, playbookPath string, start time.Time) {
	record := execution.FromPlaybookResult(result, playbookPath, filepath.Base(playbookPath), start, result.Duration)
	var data []byte
	var err error
	data, err = json.MarshalIndent(record, "", "  ")
	if err == nil && format == "yaml" {
		// through the JSON form, so YAML keys are the same as JSON ones
		var generic interface{}
		if err = json.Unmarshal(data, &generic); err == nil {
			data, err = yaml.Marshal(generic)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to encode the result: %v\n", err)
		return
	}
	fmt.Fprintln(w, string(data))
}

// changedForReal: a task changed a host, not only planned to
func changedForReal(result *types.PlaybookResult) bool {
	for _, play := range result.Plays {
		for _, host := range play.Hosts {
			for _, t := range host.Tasks {
				if (t.Changed || t.ChangedEarlier) && !t.Checked && !t.RolledBack {
					return true
				}
			}
		}
	}
	return false
}

// saveRunSnapshot keeps, for rollback, what the file modules of a run found
// before they changed something
func saveRunSnapshot(homeDir, playbookPath string, result *types.PlaybookResult, log interfaces.Logger) {
	snapshotMgr := rollback.NewSnapshotManager(filepath.Join(homeDir, ".onigirazu", "snapshots"))
	snapshot, err := snapshotMgr.CreateSnapshot(playbookPath, "Changes of a playbook run")
	if err != nil {
		log.Warn("Failed to create snapshot: %v", err)
		return
	}
	var tasks []types.TaskResult
	var hosts []string
	for _, play := range result.Plays {
		for _, host := range play.Hosts {
			for _, task := range host.Tasks {
				tasks, hosts = append(tasks, task), append(hosts, host.Host)
			}
		}
	}
	for seq, i := range rollback.ChangeOrder(tasks) {
		task := tasks[i]
		// a rollback of an unhealthy batch undid it, or check mode only planned it
		if !task.Changed && !task.ChangedEarlier || task.RolledBack || task.Checked {
			continue
		}
		if r, ok := rollback.ResourceFromResult(task, hosts[i], seq+1); ok {
			snapshotMgr.AddResourceSnapshot(snapshot, r)
		} else {
			snapshotMgr.AddResourceSnapshot(snapshot, rollback.ResourceSnapshot{
				Type: task.Module, Host: r.Host, Connection: r.Connection, User: r.User, Port: r.Port, Module: task.Module, TaskName: task.TaskName,
				Action: "modified", State: map[string]interface{}{"reason": "the module keeps no previous state"},
			})
		}
	}
	if err := snapshotMgr.SaveSnapshot(snapshot); err != nil {
		log.Warn("Failed to save snapshot: %v", err)
		return
	}
	log.Info("Snapshot created: %s (%d change(s), rollback: onigirazu rollback --snapshot %s)", snapshot.ID, len(snapshot.Resources), snapshot.ID)
	// one snapshot per run: keep the recent ones only
	if err := snapshotMgr.KeepNewest(100); err != nil {
		log.Warn("Failed to prune old snapshots: %v", err)
	}
}
