package modules

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/executor"
	sshpkg "github.com/onigirazu-cfg/onigirazu/internal/ssh"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// ScriptModule executes a local script on the remote host
type ScriptModule struct {
	*BaseModule
}

// NewScriptModule creates a new script module
func NewScriptModule() *ScriptModule {
	return &ScriptModule{
		BaseModule: NewBaseModule("script"),
	}
}

func (m *ScriptModule) GetDescription() string {
	return "Execute a local script on the remote host"
}

func (m *ScriptModule) Execute(ctx context.Context, host types.Host, args map[string]interface{}) (types.TaskResult, error) {
	startTime := time.Now()

	result := types.TaskResult{
		TaskName:  taskName(args),
		Host:      host.Name,
		Module:    m.name,
		Timestamp: startTime,
		Success:   true,
		Changed:   true,
		Output:    make(map[string]interface{}),
	}

	// Get script path
	scriptPath := ""
	if scriptVal, exists := args["script"]; exists {
		if scriptStr, ok := scriptVal.(string); ok {
			scriptPath = scriptStr
		}
	}

	// cmd (or a free form with a path and arguments), as in Ansible:
	// the first word is the script, the rest its arguments
	if scriptPath == "" {
		if cmd, ok := args["cmd"].(string); ok {
			path, rest, _ := strings.Cut(strings.TrimSpace(cmd), " ")
			scriptPath = path
			if _, has := args["args"]; !has && strings.TrimSpace(rest) != "" {
				args["args"] = strings.TrimSpace(rest)
			}
		}
	}

	if scriptPath == "" {
		result.Success = false
		result.Error = "'script' (or 'cmd') parameter is required"
		result.Duration = time.Since(startTime)
		return result, nil
	}

	// Make path absolute if relative
	if !filepath.IsAbs(scriptPath) {
		abs, err := filepath.Abs(scriptPath)
		if err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("failed to resolve script path: %v", err)
			result.Duration = time.Since(startTime)
			return result, nil
		}
		scriptPath = abs
	}

	// Check if script exists
	if _, err := os.Stat(scriptPath); err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("script not found: %s", scriptPath)
		result.Duration = time.Since(startTime)
		return result, nil
	}

	// Get arguments
	argsStr := ""
	if argsVal, exists := args["args"]; exists {
		if argsStr2, ok := argsVal.(string); ok {
			argsStr = argsStr2
		}
	}

	if !sshpkg.IsLocal(host) {
		return m.executeRemote(ctx, host, args, scriptPath, argsStr, result, startTime)
	}

	// Prepare command
	var cmd *exec.Cmd
	if argsStr != "" {
		// Parse arguments
		cmdArgs := strings.Fields(argsStr)
		cmd = exec.CommandContext(ctx, "bash", append([]string{scriptPath}, cmdArgs...)...)
	} else {
		cmd = exec.CommandContext(ctx, "bash", scriptPath)
	}
	executor.StopWithContext(cmd)

	// Capture output
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	cmd.Stdout = io.MultiWriter(&stdout)
	cmd.Stderr = io.MultiWriter(&stderr)

	// Execute script
	err := cmd.Run()

	// Get return code
	rc := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			rc = exitErr.ExitCode()
		}
		result.Success = false
		result.Error = fmt.Sprintf("script execution failed: %v", err)
	}

	result.Output["stdout"] = stdout.String()
	result.Output["stderr"] = stderr.String()
	result.Output["rc"] = rc
	result.Output["args"] = argsStr

	result.Duration = time.Since(startTime)
	return result, nil
}

// executeRemote uploads the local script to the host, runs it there and removes it
func (m *ScriptModule) executeRemote(ctx context.Context, host types.Host, args map[string]interface{}, scriptPath, argsStr string, result types.TaskResult, startTime time.Time) (types.TaskResult, error) {
	fail := func(msg string) (types.TaskResult, error) {
		result.Success = false
		result.Error = msg
		result.Duration = time.Since(startTime)
		return result, nil
	}

	data, err := os.ReadFile(scriptPath) // #nosec G304 -- script path comes from the playbook
	if err != nil {
		return fail(fmt.Sprintf("failed to read script: %v", err))
	}

	remotePath := remoteTempName("onigirazu-script-", filepath.Base(scriptPath))
	if inContainer(host) {
		if err := putContainerFile(ctx, host, remotePath, data, 0700); err != nil {
			return fail(fmt.Sprintf("failed to upload script: %v", err))
		}
	} else {
		pool := sshpkg.GetGlobalPool()
		client, err := pool.GetConnectionContext(ctx, host)
		if err != nil {
			return fail(fmt.Sprintf("failed to get SSH connection: %v", err))
		}
		defer pool.ReleaseConnection(host)
		if err := client.WriteFile(remotePath, data, 0700); err != nil {
			return fail(fmt.Sprintf("failed to upload script: %v", err))
		}
	}
	defer func() { _, _ = runOnHost(context.WithoutCancel(ctx), host, nil, "rm", "-f", remotePath) }()

	// args is a shell fragment, as in Ansible's script module
	out, err := runShellOnHost(ctx, host, args, strings.TrimSpace("bash "+shellQuote(remotePath)+" "+argsStr))
	rc := 0
	if err != nil {
		rc = -1
		var exitErr interface{ ExitStatus() int }
		if errors.As(err, &exitErr) {
			rc = exitErr.ExitStatus()
		}
		result.Success = false
		result.Error = fmt.Sprintf("script execution failed: %v", err)
	}

	result.Output["stdout"] = out
	result.Output["rc"] = rc
	result.Output["args"] = argsStr
	result.Duration = time.Since(startTime)
	return result, nil
}

func (m *ScriptModule) Validate(args map[string]interface{}) error {
	if err := m.BaseModule.Validate(args); err != nil {
		return err
	}

	// Check that script parameter is provided
	_, hasScript := args["script"]
	_, hasCmd := args["cmd"]
	if !hasScript && !hasCmd {
		return fmt.Errorf("script module requires 'script' or 'cmd'")
	}

	return nil
}
