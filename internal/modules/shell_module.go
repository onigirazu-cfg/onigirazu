package modules

import (
	"context"
	"fmt"
	"time"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// ShellModuleFixed executes shell commands with advanced features using remote executor
type ShellModuleFixed struct {
	BaseModule
}

func NewShellModuleFixed() *ShellModuleFixed {
	return &ShellModuleFixed{
		BaseModule: BaseModule{
			name:        "shell",
			description: "Executes shell commands with shell interpretation",
		},
	}
}

// NewShellModule creates a new shell module (compatibility wrapper)
func NewShellModule() *ShellModuleFixed {
	return NewShellModuleFixed()
}

func (m *ShellModuleFixed) GetDescription() string {
	return "Executes shell commands with shell interpretation"
}

func (m *ShellModuleFixed) Validate(args map[string]interface{}) error {
	// Support both 'command' and 'cmd' (Ansible compatibility)
	command, hasCommand := args["command"]
	cmd, hasCmd := args["cmd"]

	if !hasCommand && !hasCmd {
		return fmt.Errorf("command or cmd is required")
	}

	// Use cmd if command is not provided
	if !hasCommand && hasCmd {
		args["command"] = cmd
		command = cmd
	}

	if _, ok := command.(string); !ok {
		return fmt.Errorf("command must be a string")
	}

	// Validate chdir if provided
	if chdir, ok := args["chdir"]; ok {
		if _, ok := chdir.(string); !ok {
			return fmt.Errorf("chdir must be a string")
		}
	}

	// Validate environment if provided
	if env, ok := args["environment"]; ok {
		switch envVal := env.(type) {
		case map[string]interface{}:
			// Validate that all values are strings
			for key, value := range envVal {
				if _, ok := value.(string); !ok {
					return fmt.Errorf("environment variable %s must be a string", key)
				}
			}
		default:
			return fmt.Errorf("environment must be a map of string to string")
		}
	}

	return nil
}

func (m *ShellModuleFixed) Execute(ctx context.Context, host types.Host, args map[string]interface{}) (types.TaskResult, error) {
	startTime := time.Now()
	result := types.TaskResult{
		Success: false,
		Changed: false,
		Output:  make(map[string]interface{}),
	}

	return runCommand(ctx, host, args, true, false, result, startTime)
}

func (m *ShellModuleFixed) IsIdempotent() bool {
	// Shell commands are generally not idempotent
	return false
}
