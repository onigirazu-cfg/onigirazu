package parser

import (
	"context"
	"fmt"

	"github.com/onigirazu-cfg/onigirazu/internal/vault"

	"gopkg.in/yaml.v3"

	"github.com/onigirazu-cfg/onigirazu/internal/validator"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

type Parser struct {
	variables             map[string]interface{}
	inventoryParser       *InventoryParser
	moduleSyntaxValidator *validator.ModuleSyntaxValidator
}

func New() *Parser {
	return &Parser{
		variables: make(map[string]interface{}),
	}
}

// SetInventoryParser sets the inventory parser (for dependency injection)
func (p *Parser) SetInventoryParser(invParser *InventoryParser) {
	p.inventoryParser = invParser
}

// SetModuleSyntaxValidator sets the module syntax validator (for dependency injection)
func (p *Parser) SetModuleSyntaxValidator(validator *validator.ModuleSyntaxValidator) {
	p.moduleSyntaxValidator = validator
}

// ParsePlaybook parses playbook from YAML file
func (p *Parser) ParsePlaybook(ctx context.Context, filePath string) (*types.Playbook, error) {
	data, err := vault.ReadFile(filePath) // #nosec G304 -- filePath is provided by user as playbook file
	if err != nil {
		return nil, fmt.Errorf("error reading playbook: %w", err)
	}

	var playbook types.Playbook
	if err := yaml.Unmarshal(data, &playbook); err != nil {
		return nil, fmt.Errorf("error parsing playbook %s: %w", filePath, err)
	}

	// Validate playbook
	if err := p.ValidatePlaybook(&playbook); err != nil {
		return nil, fmt.Errorf("error validating playbook: %w", err)
	}

	// Validate module syntax if validator is available
	if p.moduleSyntaxValidator != nil {
		if err := p.moduleSyntaxValidator.ValidatePlaybookModules(&playbook); err != nil {
			return nil, fmt.Errorf("module syntax validation failed: %w", err)
		}
	}

	return &playbook, nil
}

// ValidatePlaybook validates playbook correctness
func (p *Parser) ValidatePlaybook(playbook *types.Playbook) error {
	if playbook.Name == "" {
		return fmt.Errorf("playbook name cannot be empty")
	}

	if len(playbook.Plays) == 0 {
		return fmt.Errorf("playbook must contain at least one play")
	}

	for i, play := range playbook.Plays {
		if err := p.ValidatePlay(&play, i); err != nil {
			return err
		}
	}

	return nil
}

// ValidatePlay validates play correctness
func (p *Parser) ValidatePlay(play *types.Play, index int) error {
	if play.Name == "" {
		return fmt.Errorf("play #%d: play name cannot be empty", index+1)
	}

	if play.Hosts == "" {
		return fmt.Errorf("play #%d: hosts not specified", index+1)
	}

	if len(play.Tasks) == 0 && len(play.PreTasks) == 0 && len(play.PostTasks) == 0 && len(play.Roles) == 0 && len(play.Verify) == 0 {
		return fmt.Errorf("play #%d: play must contain at least one task or role", index+1)
	}

	for i, task := range play.Tasks {
		if err := p.ValidateTask(&task, index, i); err != nil {
			return err
		}
	}

	return nil
}

// ValidateTask validates task correctness
func (p *Parser) ValidateTask(task *types.Task, playIndex, taskIndex int) error {
	if task.Name == "" {
		return fmt.Errorf("play #%d, task #%d: task name cannot be empty", playIndex+1, taskIndex+1)
	}

	if task.Module == "" {
		return fmt.Errorf("play #%d, task #%d: module not specified", playIndex+1, taskIndex+1)
	}

	return nil
}

// ParseInventory parses inventory from file or inline specification
// Supports file formats: YAML, TOML, JSON, INI, and simple list formats
// Also supports inline host specifications like "192.168.1.1," or "host1,host2"
func (p *Parser) ParseInventory(ctx context.Context, filePath string) (*types.Inventory, error) {
	// Use new inventory parser if available
	if p.inventoryParser != nil {
		return p.inventoryParser.ParseInventoryOrInline(ctx, filePath)
	}

	// Fallback to old YAML-only parsing for backward compatibility
	data, err := vault.ReadFile(filePath) // #nosec G304 -- filePath is provided by user as inventory file
	if err != nil {
		return nil, fmt.Errorf("error reading inventory: %w", err)
	}

	var inventory types.Inventory
	if err := yaml.Unmarshal(data, &inventory); err != nil {
		return nil, fmt.Errorf("error parsing inventory: %w", err)
	}

	return &inventory, nil
}

// SetVariables sets global variables for template rendering
func (p *Parser) SetVariables(variables map[string]interface{}) {
	p.variables = variables
}

// AddVariable adds a single variable
func (p *Parser) AddVariable(key string, value interface{}) {
	if p.variables == nil {
		p.variables = make(map[string]interface{})
	}
	p.variables[key] = value
}
