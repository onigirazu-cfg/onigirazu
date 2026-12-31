package modules

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// PauseModule pauses playbook execution for a specified time or until user input
type PauseModule struct {
	*BaseModule
}

// NewPauseModule creates a new pause module
func NewPauseModule() *PauseModule {
	return &PauseModule{
		BaseModule: NewBaseModule("pause"),
	}
}

func (m *PauseModule) GetDescription() string {
	return "Pause playbook execution for a specified duration or until user input"
}

func (m *PauseModule) Execute(ctx context.Context, host types.Host, args map[string]interface{}) (types.TaskResult, error) {
	startTime := time.Now()

	result := types.TaskResult{
		TaskName:  taskName(args),
		Host:      host.Name,
		Module:    m.name,
		Timestamp: startTime,
		Success:   true,
		Changed:   false,
		Output:    make(map[string]interface{}),
	}

	// Get pause parameters
	seconds := getIntArg(args, "seconds", 0)

	minutes := getIntArg(args, "minutes", 0)

	// Convert minutes to seconds
	totalSeconds := seconds + (minutes * 60)

	prompt := ""
	if promptVal, exists := args["prompt"]; exists {
		if promptStr, ok := promptVal.(string); ok {
			prompt = logger.Scrub(promptStr)
		}
	}

	// If there's a prompt, wait for user input
	if prompt != "" {
		fmt.Fprint(outputFromContext(ctx), prompt)
		if len(prompt) > 0 && prompt[len(prompt)-1:] != "\n" && prompt[len(prompt)-1:] != " " {
			fmt.Fprint(outputFromContext(ctx), "\n")
		}
		line := make(chan string, 1)
		go func() { // a read of the terminal cannot be stopped, only left behind
			scanner := bufio.NewScanner(os.Stdin)
			if scanner.Scan() {
				line <- scanner.Text()
			}
			close(line)
		}()
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case text, ok := <-line:
			if ok {
				result.Output["user_input"] = text
			}
		}
	} else if totalSeconds > 0 {
		// Sleep for the specified duration
		result.Output["seconds"] = totalSeconds
		result.Output["msg"] = fmt.Sprintf("Pausing for %d seconds", totalSeconds)
		timer := time.NewTimer(time.Duration(totalSeconds) * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-timer.C:
		}
	}

	result.Duration = time.Since(startTime)
	return result, nil
}

func (m *PauseModule) Validate(args map[string]interface{}) error {
	return m.BaseModule.Validate(args)
}
