package validator

import (
	"fmt"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/bridge"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// ModuleSyntaxValidator validates module syntax and existence
type ModuleSyntaxValidator struct {
	validModules  map[string]bool
	bridgeAllowed func(string) bool
	// Warnings of the last ValidatePlaybookModules: collection modules a
	// role uses that onigirazu lacks; the task fails only if it runs
	Warnings  []string
	roleDepth int
}

// NewModuleSyntaxValidator creates a new module syntax validator
func NewModuleSyntaxValidator(availableModules []string) *ModuleSyntaxValidator {
	validator := &ModuleSyntaxValidator{
		validModules:  make(map[string]bool),
		bridgeAllowed: bridge.Allowed,
	}

	for _, module := range availableModules {
		validator.validModules[module] = true
	}

	return validator
}

// NewModuleSyntaxValidatorWithBridge creates a validator with per-run bridge settings.
func NewModuleSyntaxValidatorWithBridge(availableModules []string, cfg bridge.Config) *ModuleSyntaxValidator {
	v := NewModuleSyntaxValidator(availableModules)
	v.bridgeAllowed = cfg.Clone().Allowed
	return v
}

// ValidateTaskModule validates that a task's module exists and is valid
func (m *ModuleSyntaxValidator) ValidateTaskModule(task *types.Task, playIndex, taskIndex int) error {
	if task.Module == "" {
		return fmt.Errorf("play #%d, task #%d (%s): module not specified", playIndex+1, taskIndex+1, task.Name)
	}

	// Extract base module name (remove any underscore variations)
	moduleName := strings.TrimSpace(task.Module)

	// A deferred task include is a directive handled by the engine.
	if moduleName == "include_tasks" && task.Include != "" {
		return nil
	}

	// an action whose module is a template is known only when it runs
	if moduleName == types.DynamicAction {
		return nil
	}

	// Check if module exists; modules allowed through the Ansible bridge run
	// with ansible-core
	if !m.validModules[moduleName] && !m.bridgeAllowed(moduleName) {
		return &ModuleSyntaxError{
			PlayIndex:  playIndex + 1,
			TaskIndex:  taskIndex + 1,
			TaskName:   task.Name,
			ModuleName: moduleName,
			ErrorType:  "UnknownModule",
			Message:    fmt.Sprintf("unknown module '%s'", moduleName),
			Suggestion: m.suggestModuleName(moduleName),
		}
	}

	return nil
}

// ValidatePlayTasks validates all tasks in a play: pre_tasks, tasks,
// post_tasks, handlers, health_check and the tasks of its loaded roles
func (m *ModuleSyntaxValidator) ValidatePlayTasks(play *types.Play, playIndex int) error {
	for _, list := range [][]types.Task{play.PreTasks, play.Tasks, play.PostTasks, play.Handlers, play.HealthCheck} {
		if err := m.validateTaskList(list, playIndex); err != nil {
			return err
		}
	}
	for _, role := range play.RoleObjects {
		if err := m.validateRole(role, playIndex); err != nil {
			return err
		}
	}
	return nil
}

// validateRole validates the tasks and handlers of a role, naming it in
// the error
func (m *ModuleSyntaxValidator) validateRole(role *types.Role, playIndex int) error {
	if role == nil {
		return nil
	}
	m.roleDepth++
	defer func() { m.roleDepth-- }()
	for _, list := range [][]types.Task{role.Tasks, role.Handlers} {
		if err := m.validateTaskList(list, playIndex); err != nil {
			return fmt.Errorf("role %s: %w", role.Name, err)
		}
	}
	return nil
}

// validateTaskList validates tasks, descending into block/rescue/always
func (m *ModuleSyntaxValidator) validateTaskList(tasks []types.Task, playIndex int) error {
	for i := range tasks {
		task := &tasks[i]
		if len(task.Block) > 0 {
			for _, list := range [][]types.Task{task.Block, task.Rescue, task.Always} {
				if err := m.validateTaskList(list, playIndex); err != nil {
					return err
				}
			}
			continue
		}
		if err := m.ValidateTaskModule(task, playIndex, i); err != nil {
			// a role written for many systems names collection modules for
			// the others (community.general.homebrew under a when): Ansible
			// has the collection installed, onigirazu fails the task if it runs
			if m.roleDepth == 0 || !isCollectionModule(task.Module) {
				return err
			}
			m.Warnings = append(m.Warnings, fmt.Sprintf("task %q uses %s, which onigirazu lacks; it fails if it runs", task.Name, task.Module))
		}
		if err := m.validateRole(task.IncludedRole, playIndex); err != nil {
			return err
		}
	}
	return nil
}

// isCollectionModule tells a namespace.collection.module name of a
// collection other than ansible.builtin
func isCollectionModule(name string) bool {
	return strings.Count(name, ".") >= 2 && !strings.HasPrefix(name, "ansible.builtin.") && !strings.HasPrefix(name, "ansible.legacy.")
}

// ValidatePlaybookModules validates all modules in playbook
func (m *ModuleSyntaxValidator) ValidatePlaybookModules(playbook *types.Playbook) error {
	m.Warnings = nil
	for i, play := range playbook.Plays {
		if err := m.ValidatePlayTasks(&play, i); err != nil {
			return err
		}
	}

	return nil
}

// suggestModuleName suggests similar module names for misspelled modules
func (m *ModuleSyntaxValidator) suggestModuleName(moduleName string) string {
	suggestions := m.findSimilarModules(moduleName, 3)
	if len(suggestions) == 0 {
		return ""
	}

	if len(suggestions) == 1 {
		return fmt.Sprintf("Did you mean '%s'?", suggestions[0])
	}

	return fmt.Sprintf("Did you mean one of: %s?", strings.Join(suggestions, ", "))
}

// findSimilarModules finds modules similar to the given name (Levenshtein distance)
func (m *ModuleSyntaxValidator) findSimilarModules(moduleName string, maxDistance int) []string {
	var suggestions []string

	for validModule := range m.validModules {
		distance := levenshteinDistance(moduleName, validModule)
		if distance <= maxDistance && distance > 0 {
			suggestions = append(suggestions, validModule)
		}
	}

	// Sort by distance (closer matches first)
	// Simple bubble sort for small arrays
	for i := 0; i < len(suggestions); i++ {
		for j := i + 1; j < len(suggestions); j++ {
			if levenshteinDistance(moduleName, suggestions[i]) > levenshteinDistance(moduleName, suggestions[j]) {
				suggestions[i], suggestions[j] = suggestions[j], suggestions[i]
			}
		}
	}

	if len(suggestions) > 3 {
		suggestions = suggestions[:3]
	}

	return suggestions
}

// levenshteinDistance calculates the Levenshtein distance between two strings
func levenshteinDistance(a, b string) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}

	if a == b {
		return 0
	}
	// module names are short; a long string is simply not similar
	const maxLen = 128
	if len(a) > maxLen || len(b) > maxLen {
		return maxLen
	}

	d := make([][]int, len(a)+1)
	for i := range d {
		d[i] = make([]int, len(b)+1)
		d[i][0] = i
	}

	for j := 0; j <= len(b); j++ {
		d[0][j] = j
	}

	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}

			d[i][j] = min(
				d[i-1][j]+1,                        // deletion
				min(d[i][j-1]+1, d[i-1][j-1]+cost), // insertion or substitution
			)
		}
	}

	return d[len(a)][len(b)]
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ModuleSyntaxError represents a module syntax validation error
type ModuleSyntaxError struct {
	PlayIndex  int
	TaskIndex  int
	TaskName   string
	ModuleName string
	ErrorType  string
	Message    string
	Suggestion string
}

// Error implements the error interface
func (e *ModuleSyntaxError) Error() string {
	msg := fmt.Sprintf("play #%d, task #%d (%s): %s", e.PlayIndex, e.TaskIndex, e.TaskName, e.Message)
	if e.Suggestion != "" {
		msg += fmt.Sprintf(" - %s", e.Suggestion)
	}
	return msg
}
