package modules

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// promptInput is the input of all prompts of this process
var promptInput = newPromptReader(os.Stdin)

// promptReader gives each prompt a line of its own. A read of a terminal
// cannot be stopped: the one a timed out prompt leaves goes to the next prompt.
type promptReader struct {
	turn chan struct{} // held by the prompt that waits
	in   *bufio.Scanner
	read chan promptLine // the read under way, or nil
}

type promptLine struct {
	text string
	ok   bool
}

func newPromptReader(in io.Reader) *promptReader {
	return &promptReader{turn: make(chan struct{}, 1), in: bufio.NewScanner(in)}
}

// line waits for a line until ctx ends; ok is false at the end of the input
func (p *promptReader) line(ctx context.Context) (text string, ok bool, err error) {
	select {
	case p.turn <- struct{}{}:
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
	defer func() { <-p.turn }()
	if p.read == nil {
		read := make(chan promptLine, 1)
		p.read = read
		go func() {
			ok := p.in.Scan()
			read <- promptLine{p.in.Text(), ok}
		}()
	}
	select {
	case got := <-p.read:
		p.read = nil
		return got.text, got.ok, nil
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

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
		text, ok, err := promptInput.line(ctx)
		if err != nil {
			return result, err
		}
		if ok {
			result.Output["user_input"] = text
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
