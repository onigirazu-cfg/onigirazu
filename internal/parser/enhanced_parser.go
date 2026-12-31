package parser

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/onigirazu-cfg/onigirazu/internal/vault"

	"gopkg.in/yaml.v3"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/interfaces"
	"github.com/onigirazu-cfg/onigirazu/internal/validator"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// EnhancedParser provides advanced playbook parsing capabilities
type EnhancedParser struct {
	warningPlay           *types.Play
	warnedFiles           map[string]bool
	templateEngine        interfaces.TemplateEngine
	logger                interfaces.Logger
	variables             map[string]interface{}
	inventoryParser       *InventoryParser
	roleLoader            *RoleLoader                      // NEW: For loading roles
	lenient               bool                             // NEW: Lenient mode for inventory parsing
	moduleSyntaxValidator *validator.ModuleSyntaxValidator // NEW: Module syntax validation
}

// NewEnhancedParser creates a new enhanced parser
func NewEnhancedParser(templateEngine interfaces.TemplateEngine, logger interfaces.Logger) *EnhancedParser {
	parser := &EnhancedParser{
		templateEngine: templateEngine,
		logger:         logger,
		variables:      make(map[string]interface{}),
		lenient:        false, // Default to strict mode
	}
	// Create inventory parser
	parser.inventoryParser = NewInventoryParser(logger)
	// Create role loader (default roles path: playbooks/roles)
	parser.roleLoader = NewRoleLoader(logger, "playbooks/roles")
	return parser
}

// SetRoleSearch sets the role and collection paths for this parser.
func (p *EnhancedParser) SetRoleSearch(roles, collections []string) {
	p.roleLoader.SetRoleSearch(roles, collections)
}

// SetLenient sets lenient mode for inventory parsing
func (p *EnhancedParser) SetLenient(lenient bool) {
	p.lenient = lenient
	if lenient {
		p.logger.Info("Lenient mode enabled: inventory validation is relaxed")
	}
}

// SetModuleSyntaxValidator sets the module syntax validator
func (p *EnhancedParser) SetModuleSyntaxValidator(validator *validator.ModuleSyntaxValidator) {
	p.moduleSyntaxValidator = validator
}

// ParsePlaybook parses a playbook file with template rendering
func (p EnhancedParser) ParsePlaybook(ctx context.Context, filePath string) (*types.Playbook, error) {
	p.logger.Debug("Parsing playbook: %s", filePath)

	// Read file content
	content, err := vault.ReadFile(filePath) // #nosec G304 -- filePath is provided by user as playbook file
	if err != nil {
		return nil, fmt.Errorf("failed to read playbook file %s: %w", filePath, err)
	}

	// NOTE: We do NOT render templates at parse time!
	// Template rendering happens during task execution when variables are available.
	// Rendering here would replace {{ variable }} with <no value> before execution.

	// import_playbook items become the plays of the imported files
	content, sources, err := expandImportPlaybooks(content, filePath, 0)
	if err != nil {
		return nil, fmt.Errorf("playbook %s: %w", filePath, err)
	}

	// Parse YAML directly without template rendering
	var playbook types.Playbook
	if err := yaml.Unmarshal(content, &playbook); err != nil {
		return nil, fmt.Errorf("failed to parse YAML in playbook %s: %w", filePath, err)
	}
	// The parser copy keeps the set of files local to this load.
	p.warnedFiles = make(map[string]bool)
	seen := make(map[playSource]bool)
	for i := range playbook.Plays {
		playbook.Plays[i].BaseDir = filepath.Dir(filePath)
		if i < len(sources) {
			source := sources[i]
			playbook.Plays[i].BaseDir = filepath.Dir(source.path)
			if seen[source] {
				playbook.Plays[i].Warnings = nil
			}
			seen[source] = true
		}
	}

	// Set playbook metadata
	playbook.FilePath = filePath
	playbook.Name = filepath.Base(filePath)

	// vars_files, relative to the playbook, override the play's vars
	for i := range playbook.Plays {
		if err := loadVarsFiles(&playbook.Plays[i], playbook.Plays[i].BaseDir); err != nil {
			return nil, fmt.Errorf("play %q: %w", playbook.Plays[i].Name, err)
		}
	}

	// Expand includes first, so validation sees the included tasks
	if err := p.processIncludes(ctx, &playbook, filepath.Dir(filePath)); err != nil {
		return nil, fmt.Errorf("failed to process includes in playbook %s: %w", filePath, err)
	}

	// Validate and process playbook
	if err := p.validatePlaybook(&playbook); err != nil {
		return nil, fmt.Errorf("playbook validation failed for %s: %w", filePath, err)
	}

	// Load roles for each play (NEW v1.42.0)
	if err := p.processRoles(ctx, &playbook, filepath.Dir(filePath)); err != nil {
		return nil, fmt.Errorf("failed to process roles in playbook %s: %w", filePath, err)
	}

	for i := range playbook.Plays {
		for _, warning := range playbook.Plays[i].Warnings {
			p.logger.Warn("%s", warning)
		}
	}

	// Validate module syntax if validator is available, the roles' tasks too
	if p.moduleSyntaxValidator != nil {
		if err := p.moduleSyntaxValidator.ValidatePlaybookModules(&playbook); err != nil {
			return nil, fmt.Errorf("module syntax validation failed: %w", err)
		}
		for _, w := range p.moduleSyntaxValidator.Warnings {
			p.logger.Warn("%s", w)
		}
	}

	p.logger.Info("Successfully parsed playbook: %s (%d plays)", filePath, len(playbook.Plays))
	return &playbook, nil
}

// PreserveInventoryStructure keeps direct membership and the implicit all group
// for inventory inspection. Password variable names remain as markers without values.
func (p *EnhancedParser) PreserveInventoryStructure() {
	p.inventoryParser.preserveStructure = true
}

// ParseInventory parses an inventory file or inline specification
// Supports file formats: YAML, TOML, JSON, INI, and simple list formats
// Also supports inline host specifications like "192.168.1.1," or "host1,host2"
func (p *EnhancedParser) ParseInventory(ctx context.Context, filePath string) (*types.Inventory, error) {
	p.logger.Debug("Parsing inventory: %s", filePath)

	// Use the new inventory parser that handles both file-based and inline inventory
	inventory, err := p.inventoryParser.ParseInventoryOrInline(ctx, filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to parse inventory %s: %w", filePath, err)
	}

	// Validate inventory (unless in lenient mode)
	if !p.lenient {
		if err := p.validateInventory(inventory); err != nil {
			return nil, fmt.Errorf("inventory validation failed for %s: %w", filePath, err)
		}
	} else {
		// In lenient mode, just warn about issues instead of failing
		if err := p.validateInventoryLenient(inventory); err != nil {
			p.logger.Warn("Inventory validation issues (lenient mode): %v", err)
		}
	}

	p.logger.Info("Successfully parsed inventory: %s (%d groups, %d hosts)",
		filePath, len(inventory.Groups), p.countHosts(inventory))
	return inventory, nil
}

// FindInventoryFile searches for inventory file in common locations
func (p *EnhancedParser) FindInventoryFile(baseDir string) (string, error) {
	return p.inventoryParser.FindInventoryFile(baseDir)
}

// SetVariables sets global variables for template rendering
func (p *EnhancedParser) SetVariables(variables map[string]interface{}) {
	p.variables = variables
}

// AddVariable adds a single variable
func (p *EnhancedParser) AddVariable(key string, value interface{}) {
	if p.variables == nil {
		p.variables = make(map[string]interface{})
	}
	p.variables[key] = value
}

// ValidatePlaybook validates playbook structure (public interface method)
func (p *EnhancedParser) ValidatePlaybook(playbook *types.Playbook) error {
	return p.validatePlaybook(playbook)
}

// validatePlaybook validates playbook structure
func (p *EnhancedParser) validatePlaybook(playbook *types.Playbook) error {
	if len(playbook.Plays) == 0 {
		return fmt.Errorf("playbook must contain at least one play")
	}

	for i, play := range playbook.Plays {
		if err := p.validatePlay(&play, i); err != nil {
			return fmt.Errorf("play %d validation failed: %w", i, err)
		}
	}

	return nil
}

// validatePlay validates a single play
func (p *EnhancedParser) validatePlay(play *types.Play, index int) error {
	if play.Name == "" {
		play.Name = fmt.Sprintf("Play %d", index+1)
	}

	if len(play.Hosts) == 0 {
		return fmt.Errorf("play '%s' must specify hosts", play.Name)
	}

	if len(play.Tasks) == 0 && len(play.PreTasks) == 0 && len(play.PostTasks) == 0 && len(play.Roles) == 0 && len(play.Verify) == 0 {
		return fmt.Errorf("play '%s' must contain at least one task or role", play.Name)
	}

	// Validate tasks
	for i, task := range play.Tasks {
		if err := p.validateTask(&task, fmt.Sprintf("%s.task[%d]", play.Name, i)); err != nil {
			return err
		}
	}

	// Validate pre-tasks
	for i, task := range play.PreTasks {
		if err := p.validateTask(&task, fmt.Sprintf("%s.pre_task[%d]", play.Name, i)); err != nil {
			return err
		}
	}

	// Validate post-tasks
	for i, task := range play.PostTasks {
		if err := p.validateTask(&task, fmt.Sprintf("%s.post_task[%d]", play.Name, i)); err != nil {
			return err
		}
	}

	for i, task := range play.HealthCheck {
		if err := p.validateTask(&task, fmt.Sprintf("%s.health_check[%d]", play.Name, i)); err != nil {
			return err
		}
	}

	return nil
}

// validateTask validates a single task
func (p *EnhancedParser) validateTask(task *types.Task, context string) error {
	if len(task.Block) > 0 {
		for name, list := range map[string][]types.Task{"block": task.Block, "rescue": task.Rescue, "always": task.Always} {
			for i := range list {
				if err := p.validateTask(&list[i], fmt.Sprintf("%s.%s[%d]", context, name, i)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if task.Include != "" {
		return nil // replaced by the included tasks, which are validated then
	}
	if task.Module == "" {
		return fmt.Errorf("task in %s must specify a module", context)
	}

	if task.Name == "" {
		task.Name = fmt.Sprintf("%s task", task.Module)
		task.NameGenerated = true
	}

	// Validate loop syntax
	if task.Loop != nil {
		if err := p.validateLoop(task.Loop, context); err != nil {
			return err
		}
	}

	// Validate conditional syntax
	if task.When != "" {
		if err := p.validateCondition(task.When, context); err != nil {
			return err
		}
	}

	return nil
}

// validateLoop validates loop syntax
func (p *EnhancedParser) validateLoop(loop *types.Loop, context string) error {
	sources := 0
	for _, set := range []bool{loop.Items != nil, loop.Expr != "", loop.Range != "", loop.Lookup != ""} {
		if set {
			sources++
		}
	}
	if sources == 0 {
		return fmt.Errorf("loop in %s must specify either 'items' or 'range'", context)
	}
	if sources > 1 {
		return fmt.Errorf("loop in %s cannot specify both 'items' and 'range'", context)
	}

	return nil
}

// validateCondition validates conditional syntax
func (p *EnhancedParser) validateCondition(condition, context string) error {
	// Basic validation - check for common syntax errors
	if strings.Contains(condition, "{{") && !strings.Contains(condition, "}}") {
		return fmt.Errorf("unclosed template expression in condition for %s", context)
	}

	return nil
}

// validateInventory validates inventory structure (strict mode)
func (p *EnhancedParser) validateInventory(inventory *types.Inventory) error {
	// hosts directly under "all" are an inventory without groups
	if len(inventory.Groups) == 0 && len(inventory.Hosts) == 0 {
		return fmt.Errorf("inventory must contain at least one host or group")
	}

	// Validate groups
	for groupName, group := range inventory.Groups {
		if err := p.validateGroup(group, groupName); err != nil {
			return fmt.Errorf("group '%s' validation failed: %w", groupName, err)
		}
	}

	return nil
}

// validateInventoryLenient validates inventory structure in lenient mode
// Issues are logged as warnings instead of errors
func (p *EnhancedParser) validateInventoryLenient(inventory *types.Inventory) error {
	var issues []string

	if len(inventory.Groups) == 0 {
		p.logger.Warn("Inventory contains no groups")
		if len(inventory.Hosts) == 0 {
			issues = append(issues, "inventory is empty (no hosts and no groups)")
		}
	}

	// Check groups in lenient mode - just warn about empty ones
	emptyGroups := []string{}
	for groupName, group := range inventory.Groups {
		if len(group.Hosts) == 0 && len(group.Children) == 0 {
			emptyGroups = append(emptyGroups, groupName)
		}

		// Validate hosts don't crash on nil
		for hostName, host := range group.Hosts {
			if err := p.validateHost(host, hostName); err != nil {
				p.logger.Warn("Host '%s' in group '%s': %v", hostName, groupName, err)
			}
		}
	}

	if len(emptyGroups) > 0 {
		p.logger.Warn("Found %d empty groups (no hosts or children): %v", len(emptyGroups), emptyGroups)
		issues = append(issues, fmt.Sprintf("empty groups: %v", emptyGroups))
	}

	if len(issues) > 0 {
		return fmt.Errorf("inventory has issues in lenient mode: %s", strings.Join(issues, "; "))
	}

	return nil
}

// validateGroup validates a single inventory group
func (p *EnhancedParser) validateGroup(group *types.Group, name string) error {
	// an empty group is fine, as in Ansible (a lifecycle group with no hosts yet)

	// Validate hosts
	for hostName, host := range group.Hosts {
		if err := p.validateHost(host, hostName); err != nil {
			return fmt.Errorf("host '%s' in group '%s' validation failed: %w", hostName, name, err)
		}
	}

	return nil
}

// validateHost validates a single host
func (p *EnhancedParser) validateHost(host *types.Host, name string) error {
	// Host can be nil if only name is specified in inventory
	if host == nil {
		return nil
	}

	if host.Address == "" {
		host.Address = name // Use hostname as address if not specified
	}

	// Set default SSH port if not specified; a group variable may set it later
	if host.Port == 0 {
		host.Port = 22
		if host.Vars == nil {
			host.Vars = make(map[string]interface{})
		}
		if _, set := host.Vars["_original_port"]; !set {
			host.Vars["_original_port"] = 0
		}
	}

	return nil
}

// processIncludes processes include and import statements
func (p *EnhancedParser) processIncludes(ctx context.Context, playbook *types.Playbook, baseDir string) error {
	// Process includes in each play
	for i := range playbook.Plays {
		p.warningPlay = &playbook.Plays[i]
		dir := playDir(&playbook.Plays[i], baseDir)
		p.roleLoader.rolesPath = filepath.Join(dir, "roles")
		if err := p.processPlayIncludes(ctx, &playbook.Plays[i], dir); err != nil {
			return fmt.Errorf("failed to process includes in play %d: %w", i, err)
		}
		// an imported play's task sources start at its own directory; the
		// modules resolve relative paths against the main playbook's
		if dir != baseDir {
			play := &playbook.Plays[i]
			for _, list := range [][]types.Task{play.PreTasks, play.Tasks, play.PostTasks, play.Handlers, play.HealthCheck} {
				resolvePlayFiles(list, dir)
			}
		}
	}

	return nil
}

// processPlayIncludes expands include/include_tasks/import_tasks in every
// task list of a play
func (p *EnhancedParser) processPlayIncludes(ctx context.Context, play *types.Play, baseDir string) error {
	for _, list := range []*[]types.Task{&play.PreTasks, &play.Tasks, &play.PostTasks, &play.Handlers, &play.HealthCheck} {
		expanded, err := p.expandIncludes(ctx, *list, baseDir, 0)
		if err != nil {
			return err
		}
		*list = expanded
	}
	return nil
}

// onceGroups numbers the includes with run_once
var onceGroups atomic.Uint64

// expandIncludes replaces include tasks with the tasks of the included file.
// Paths are relative to the including file; the include's when, tags and become
// apply to every included task, as with Ansible's import_tasks.
func (p *EnhancedParser) expandIncludes(ctx context.Context, tasks []types.Task, baseDir string, depth int) ([]types.Task, error) {
	if depth > 16 {
		return nil, fmt.Errorf("includes nested more than 16 levels (a loop?)")
	}
	var out []types.Task
	for _, task := range tasks {
		if len(task.Block) > 0 {
			for _, list := range []*[]types.Task{&task.Block, &task.Rescue, &task.Always} {
				expanded, err := p.expandIncludes(ctx, *list, baseDir, depth+1)
				if err != nil {
					return nil, err
				}
				*list = expanded
			}
			out = append(out, task)
			continue
		}
		// A conditional dynamic include may never run. Leave it for the
		// host's when check instead of opening a literal template as a path.
		if task.When != "" {
			name, _ := task.Args["name"].(string)
			if task.Module == "include_role" && expression.HasTemplate(name) || !task.IncludeStatic && expression.HasTemplate(task.Include) {
				if task.Include != "" {
					task.Module = "include_tasks"
				}
				out = append(out, task)
				continue
			}
		}
		if task.Module == "include_role" || task.Module == "import_role" {
			if err := p.loadIncludedRole(ctx, &task, depth); err != nil {
				if _, invalid := errors.AsType[types.TaskKeyError](err); invalid || task.Module == "import_role" {
					return nil, err
				}
				// Report dynamic role errors only after the host passes its condition.
				task.IncludeError = err
			}
			out = append(out, task)
			continue
		}
		if task.Include == "" {
			out = append(out, task)
			continue
		}
		path := task.Include
		if !filepath.IsAbs(path) {
			path = filepath.Join(baseDir, path)
		}
		included, err := p.loadIncludedTasks(ctx, path)
		if err != nil {
			// A role or enclosing block may still skip this include.
			var pathErr *fs.PathError
			if !task.IncludeStatic && !expression.HasTemplate(task.Include) && errors.As(err, &pathErr) {
				task.Module, task.IncludeError = "include_tasks", err
				out = append(out, task)
				continue
			}
			return nil, err
		}
		included, err = p.expandIncludes(ctx, included, filepath.Dir(path), depth+1)
		if err != nil {
			return nil, err
		}
		// run_once on include_tasks: its tasks run on one host, not each
		// of them once (an outer include's group wins over an inner one's);
		// import_tasks passes run_once on to each task
		includeID := onceGroups.Add(1)
		group := ""
		if task.RunOnce && !task.IncludeStatic {
			group = fmt.Sprintf("%s#%d", path, includeID)
		}
		if task.Loop != nil {
			for i := range included {
				if included[i].Loop != nil {
					return nil, fmt.Errorf("%s: a loop over an included file whose tasks loop themselves is not supported", task.Include)
				}
			}
		}
		for i := range included {
			// A static import's tasks are known and declare themselves:
			// only a dynamic include holds every family while unreached.
			if !task.IncludeStatic {
				included[i].IncludeGroups = append(included[i].IncludeGroups, includeID)
			}
			included[i].InheritDefaults(&task)
			// the include's become; the included task's own settings win
			if (task.BecomeSet || task.Become) && !included[i].BecomeSet {
				included[i].Become, included[i].BecomeExpr, included[i].BecomeSet = task.Become, task.BecomeExpr, task.BecomeSet
				if included[i].BecomeUser == "" {
					included[i].BecomeUser = task.BecomeUser
				}
				if included[i].BecomeMethod == "" {
					included[i].BecomeMethod = task.BecomeMethod
				}
			}
			// vars of the include apply to every included task and win over
			// the task's own, as Ansible's include params do
			if len(task.Vars) > 0 {
				params := map[string]any{}
				maps.Copy(params, included[i].IncludeParams)
				maps.Copy(params, task.Vars)
				included[i].IncludeParams = params
				merged := map[string]any{}
				maps.Copy(merged, included[i].Vars)
				maps.Copy(merged, params)
				included[i].Vars = merged
			}
			// a loop over the include runs each included task over the items
			if task.Loop != nil {
				loop := *task.Loop
				included[i].Loop = &loop
			}
			if task.When != "" {
				if included[i].When != "" {
					included[i].When = "(" + task.When + ") and (" + included[i].When + ")"
				} else {
					included[i].When = task.When
				}
			}
			included[i].Tags = append(append([]string{}, task.Tags...), included[i].Tags...)
			if group != "" {
				included[i].OnceGroup = group
			} else if task.RunOnce {
				included[i].RunOnce = true
			}
		}
		out = append(out, included...)
	}
	return out, nil
}

func (p *EnhancedParser) collectTaskWarnings(path string, tasks []types.Task) {
	path = filepath.Clean(path)
	if p.warningPlay != nil && !p.warnedFiles[path] {
		if p.warnedFiles == nil {
			p.warnedFiles = map[string]bool{}
		}
		p.warnedFiles[path] = true
		p.warningPlay.AddTaskWarnings(tasks)
	}
}

// loadIncludedTasks reads the tasks of an included file. They are rendered
// at run time like any other task, with the variables of each host.
func (p *EnhancedParser) loadIncludedTasks(ctx context.Context, path string) ([]types.Task, error) {
	content, err := vault.ReadFile(path) // #nosec G304 -- include paths come from the playbook
	if err != nil {
		return nil, fmt.Errorf("failed to read included file %s: %w", path, err)
	}

	var tasks []types.Task
	if err := yaml.Unmarshal(content, &tasks); err != nil {
		return nil, fmt.Errorf("failed to parse YAML in included file %s: %w", path, err)
	}

	for i := range tasks {
		if err := p.validateTask(&tasks[i], fmt.Sprintf("included[%s].task[%d]", path, i)); err != nil {
			return nil, err
		}
	}

	p.collectTaskWarnings(path, tasks)
	p.logger.Debug("Loaded %d tasks from included file: %s", len(tasks), path)
	return tasks, nil
}

// countHosts counts total number of hosts in inventory
func (p *EnhancedParser) countHosts(inventory *types.Inventory) int {
	count := 0
	for _, group := range inventory.Groups {
		count += len(group.Hosts)
	}
	return count
}

// GetSupportedFormats returns list of supported file formats
func (p *EnhancedParser) GetSupportedFormats() []string {
	return []string{"yaml", "yml"}
}

// ValidateFile validates file format and basic structure
func (p *EnhancedParser) ValidateFile(filePath string) error {
	// Check file extension
	ext := strings.ToLower(filepath.Ext(filePath))
	if ext != ".yaml" && ext != ".yml" {
		return fmt.Errorf("unsupported file format: %s (supported: .yaml, .yml)", ext)
	}

	// Check if file exists and is readable
	content, err := vault.ReadFile(filePath) // #nosec G304 -- filePath is provided by user for validation
	if err != nil {
		return fmt.Errorf("cannot read file %s: %w", filePath, err)
	}

	// Basic YAML syntax validation
	var temp interface{}
	if err := yaml.Unmarshal(content, &temp); err != nil {
		return fmt.Errorf("invalid YAML syntax in %s: %w", filePath, err)
	}

	return nil
}

// processRoles loads roles for each play in the playbook (NEW v1.42.0)
func (p *EnhancedParser) processRoles(ctx context.Context, playbook *types.Playbook, baseDir string) error {
	for i, play := range playbook.Plays {
		if len(play.Roles) == 0 {
			continue // No roles to process
		}

		p.logger.Debug("Loading %d roles for play %d: %s", len(play.Roles), i, play.Name)

		// Update role loader's path if playbook has custom path
		p.roleLoader.rolesPath = filepath.Join(playDir(&playbook.Plays[i], baseDir), "roles")

		p.warningPlay = &playbook.Plays[i]
		// Load each role
		for _, roleRef := range play.Roles {
			role, err := p.roleLoader.LoadRole(ctx, roleRef)
			if err != nil {
				return fmt.Errorf("failed to load role %s: %w", roleRef.Name, err)
			}
			expanded, err := p.expandRole(ctx, role, 0, false)
			if err != nil {
				return err
			}
			playbook.Plays[i].RoleObjects = append(playbook.Plays[i].RoleObjects, expanded)
		}

		p.logger.Debug("Loaded %d roles for play %d", len(playbook.Plays[i].RoleObjects), i)
	}
	return nil
}

func loadVarsFiles(play *types.Play, baseDir string) error {
	for _, name := range play.VarsFiles {
		path := name
		if !filepath.IsAbs(path) {
			path = filepath.Join(baseDir, path)
		}
		content, err := vault.ReadFile(path) // #nosec G304 -- vars_files come from the playbook
		if err != nil {
			return fmt.Errorf("vars_files: %w", err)
		}
		vars := make(map[string]interface{})
		if err := yaml.Unmarshal(content, &vars); err != nil {
			return fmt.Errorf("vars_files %s: %w", name, err)
		}
		if play.Vars == nil {
			play.Vars = make(map[string]interface{}, len(vars))
		}
		for k, v := range vars {
			play.Vars[k] = v
		}
	}
	return nil
}
