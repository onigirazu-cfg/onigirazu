package modules

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/executor"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// LineinfileModule manages lines in files
type LineinfileModule struct {
	*BaseModule
}

func NewLineinfileModule() *LineinfileModule {
	return &LineinfileModule{
		BaseModule: NewBaseModule("lineinfile"),
	}
}

func (m *LineinfileModule) GetDescription() string {
	return "Manages lines in text files"
}

func (m *LineinfileModule) Execute(ctx context.Context, host types.Host, args map[string]interface{}) (types.TaskResult, error) {
	startTime := time.Now()

	result := types.TaskResult{
		TaskName:  taskName(args),
		Host:      host.Name,
		Module:    m.name,
		Timestamp: startTime,
	}

	// Validate arguments
	if err := m.Validate(args); err != nil {
		result.Success = false
		result.Error = err.Error()
		result.Duration = time.Since(startTime)
		return result, err
	}

	// Initialize executor for remote execution
	exec, err := executor.NewCommandExecutor(host)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to create executor: %v", err)
		result.Duration = time.Since(startTime)
		return result, err
	}
	defer exec.Close()

	path, _ := args["path"].(string)
	line, _ := args["line"].(string)

	// Get optional parameters
	state := "present"
	if s, ok := args["state"].(string); ok {
		state = s
	}

	create := getBoolArg(args, "create", false)

	backup := getBoolArg(args, "backup", false)

	insertafter := ""
	if ia, ok := args["insertafter"].(string); ok {
		insertafter = ia
	}

	insertbefore := ""
	if ib, ok := args["insertbefore"].(string); ok {
		insertbefore = ib
	}

	// regexp pattern to search for line
	var regexpPattern *regexp.Regexp
	if regexpStr, ok := args["regexp"].(string); ok {
		var err error
		regexpPattern, err = regexp.Compile(regexpStr)
		if err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("invalid regexp: %v", err)
			result.Duration = time.Since(startTime)
			return result, err
		}
	}

	// The capture taken before the task knows whether the file exists and,
	// for a small text file, its content: no round trips then
	var fileExists, known, read bool
	var lines []string
	if b, ok := captured(args, path); ok {
		switch b["kind"] {
		case "absent":
			known = true
		case "file":
			fileExists, known = true, true
			if content, ok := b["content"].(string); ok {
				lines, read = splitFileLines(content), true
			}
		}
	}
	if !known {
		fileExists, err = m.checkFileExists(exec, path)
	}
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to check file existence: %v", err)
		result.Duration = time.Since(startTime)
		return result, err
	}

	// nothing to remove from a file that is not there
	if !fileExists && state == "absent" {
		if result.Output == nil {
			result.Output = map[string]interface{}{}
		}
		result.Output["msg"] = "file does not exist"
		result.Success = true
		result.Duration = time.Since(startTime)
		return result, nil
	}

	if !fileExists && !create {
		result.Success = false
		result.Error = fmt.Sprintf("file %s does not exist and create=false", path)
		result.Duration = time.Since(startTime)
		return result, fmt.Errorf("file does not exist")
	}

	// Read existing lines from remote file
	if fileExists && !read {
		lines, err = m.readRemoteFile(exec, path)
		if err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("failed to read file: %v", err)
			result.Duration = time.Since(startTime)
			return result, err
		}
	}

	// before, taken now: ensureLine may change lines in place
	before := strings.Join(lines, "\n")
	if fileExists && before != "" {
		before += "\n"
	}

	// Process based on state
	var newLines []string
	changed := false

	if state == "absent" {
		// Remove matching lines
		newLines, changed = m.removeLines(lines, line, regexpPattern)
	} else {
		// Add or replace line
		newLines, changed, err = m.ensureLine(lines, line, regexpPattern, insertafter, insertbefore, getBoolArg(args, "firstmatch", false), getBoolArg(args, "backrefs", false))
		if err != nil {
			result.Success = false
			result.Error = err.Error()
			result.Duration = time.Since(startTime)
			return result, err
		}
	}

	if changed {
		addDiff(args, &result, path, before, strings.Join(newLines, "\n")+"\n")
	}

	// Back up and write only when something changes; check mode stops here
	if changed && !inCheckMode(args) {
		if backup && fileExists {
			backupPath := fmt.Sprintf("%s.%d.backup", path, time.Now().Unix())
			if err := m.copyFileRemote(exec, path, backupPath); err != nil {
				result.Success = false
				result.Error = fmt.Sprintf("failed to create backup: %v", err)
				result.Duration = time.Since(startTime)
				return result, err
			}
			if result.Output == nil {
				result.Output = make(map[string]interface{})
			}
			result.Output["backup_file"] = backupPath
		}
		content := strings.Join(newLines, "\n")
		if len(newLines) > 0 {
			content += "\n"
		}
		if err := validateBeforeWrite(ctx, host, args, path, []byte(content)); err != nil {
			result.Success = false
			result.Error = err.Error()
			result.Duration = time.Since(startTime)
			return result, err
		}
		if err := m.writeRemoteFile(ctx, host, exec, args, path, newLines, !fileExists); err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("failed to write file: %v", err)
			result.Duration = time.Since(startTime)
			return result, err
		}
	}

	result.Success = true
	result.Changed = changed
	result.Duration = time.Since(startTime)

	if result.Output == nil {
		result.Output = make(map[string]interface{})
	}
	result.Output["msg"] = fmt.Sprintf("line %s in file %s", state, path)

	// mode, owner and group, as for every file module in Ansible
	if fileExists || changed {
		return applyFileArgs(ctx, host, args, path, result, startTime)
	}
	return result, nil
}

func (m *LineinfileModule) Validate(args map[string]interface{}) error {
	if err := m.BaseModule.Validate(args); err != nil {
		return err
	}

	path, exists := args["path"]
	if !exists {
		return fmt.Errorf("argument 'path' is required")
	}
	if _, ok := path.(string); !ok {
		return fmt.Errorf("argument 'path' must be a string")
	}

	// Validate state if provided
	state := "present"
	if st, ok := args["state"].(string); ok {
		if st != "present" && st != "absent" {
			return fmt.Errorf("state must be 'present' or 'absent'")
		}
		state = st
	}

	// present needs the line; absent removes the line or what regexp matches
	line, hasLine := args["line"]
	if hasLine {
		if _, ok := line.(string); !ok {
			return fmt.Errorf("argument 'line' must be a string")
		}
	}
	re, hasRegexp := args["regexp"].(string)
	if state == "present" && !hasLine {
		return fmt.Errorf("argument 'line' is required")
	}
	if state == "absent" && !hasLine && (!hasRegexp || re == "") {
		return fmt.Errorf("state=absent needs 'line' or 'regexp'")
	}

	return nil
}

func sameLine(a, b string) bool {
	return strings.TrimRight(a, "\r\n") == strings.TrimRight(b, "\r\n")
}

// removeLines removes lines matching the pattern or exact line
func (m *LineinfileModule) removeLines(lines []string, line string, pattern *regexp.Regexp) ([]string, bool) {
	newLines := []string{}
	changed := false

	for _, l := range lines {
		match := false
		if pattern != nil {
			match = pattern.MatchString(l)
		} else {
			match = sameLine(l, line)
		}

		if !match {
			newLines = append(newLines, l)
		} else {
			changed = true
		}
	}

	return newLines, changed
}

// ensureLine ensures the line exists in the file
func (m *LineinfileModule) ensureLine(lines []string, line string, pattern *regexp.Regexp, insertafter, insertbefore string, firstmatch, backrefs bool) ([]string, bool, error) {
	// The line regexp matches (the last one, as in Ansible; the first with
	// firstmatch), or else the line itself
	lineIndex := -1
	exact := false
	for i, l := range lines {
		match := false
		if pattern != nil {
			match = pattern.MatchString(l)
			exact = exact || sameLine(l, line)
		} else {
			match = sameLine(l, line)
		}
		if match {
			lineIndex = i
			if firstmatch || pattern == nil {
				break
			}
		}
	}

	if lineIndex >= 0 {
		newLine := line
		if backrefs && pattern != nil {
			// \1 and \g<name> in line take the groups of the matched line
			src := lines[lineIndex]
			newLine = string(pattern.ExpandString(nil, pythonTemplate(line), src, pattern.FindStringSubmatchIndex(src)))
		}
		if sameLine(lines[lineIndex], newLine) {
			return lines, false, nil
		}
		lines[lineIndex] = newLine
		return lines, true, nil
	}

	// backrefs: no matching line leaves the file as it is
	if exact || backrefs && pattern != nil {
		return lines, false, nil
	}

	// Line doesn't exist: add it at the insertafter/insertbefore position
	at, err := anchorIndex(lines, insertafter, insertbefore, firstmatch)
	if err != nil {
		return nil, false, err
	}
	newLines := append(append(append([]string{}, lines[:at]...), line), lines[at:]...)
	return newLines, true, nil
}

// checkFileExists checks if a file exists on the remote host
func (m *LineinfileModule) checkFileExists(exec *executor.CommandExecutor, path string) (bool, error) {
	escapedPath := strings.ReplaceAll(path, "'", "'\\''")
	cmd := fmt.Sprintf("test -e '%s' && echo exists || echo notexists", escapedPath)

	// Note: executor.Execute will automatically use shell if needed
	output, err := exec.Execute(cmd)
	if err != nil {
		return false, err
	}

	return strings.TrimSpace(output) == "exists", nil
}

// readRemoteFile reads a file from the remote host and returns lines
func (m *LineinfileModule) readRemoteFile(exec *executor.CommandExecutor, path string) ([]string, error) {
	escapedPath := strings.ReplaceAll(path, "'", "'\\''")
	cmd := fmt.Sprintf("cat '%s'", escapedPath)

	// Note: executor.Execute will automatically use shell if needed
	output, err := exec.Execute(cmd)
	if err != nil {
		return nil, err
	}

	// Split output into lines
	lines := strings.Split(output, "\n")
	// Remove the last empty line if present (cat adds trailing newline)
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	return lines, nil
}

// writeRemoteFile writes lines to a file on the remote host: a new one with
// its parent directories (as create does in Ansible) and the mode asked for
// (0644 by default), set in the same command
func (m *LineinfileModule) writeRemoteFile(ctx context.Context, host types.Host, exec *executor.CommandExecutor, args map[string]interface{}, path string, lines []string, isNew bool) error {
	escapedPath := strings.ReplaceAll(path, "'", "'\\''")

	// Join lines with newline
	content := strings.Join(lines, "\n")
	if len(lines) > 0 {
		content += "\n" // Add trailing newline
	}

	// the command server writes it itself (parents made, a new file 0644 or
	// the mode asked for, an existing one keeps its mode and owner)
	wmode := "-"
	if want, err := strconv.ParseUint(getStringArg(args, "mode", ""), 8, 32); err == nil {
		wmode = fmt.Sprintf("%04o", want)
	} else if isNew {
		wmode = "0644"
	}
	if served, err := writeOnHost(ctx, host, args, path, []byte(content), wmode); served {
		markRewritten(host, args, path)
		if err == nil && wmode != "-" && getStringArg(args, "mode", "") != "" {
			args["_mode_set"] = path
		}
		return err
	}

	// Escape content for shell
	escapedContent := strings.ReplaceAll(content, "'", "'\\''")

	// Write content to file using printf
	cmd := fmt.Sprintf("printf '%%s' '%s' > '%s'", escapedContent, escapedPath)
	mode := getStringArg(args, "mode", "")
	if want, err := strconv.ParseUint(mode, 8, 32); mode != "" && err == nil {
		cmd += fmt.Sprintf(" && chmod %04o '%s'", want, escapedPath)
		args["_mode_set"] = path
	} else if isNew {
		cmd += fmt.Sprintf(" && chmod 0644 '%s'", escapedPath)
	}
	if isNew {
		cmd = "mkdir -p " + shellQuote(filepath.Dir(path)) + " && umask 077 && " + cmd
	}

	// Note: executor.Execute will automatically use shell if needed
	_, err := exec.Execute(cmd)
	return err
}

// copyFileRemote creates a backup copy of a file on the remote host
func (m *LineinfileModule) copyFileRemote(exec *executor.CommandExecutor, src, dst string) error {
	escapedSrc := strings.ReplaceAll(src, "'", "'\\''")
	escapedDst := strings.ReplaceAll(dst, "'", "'\\''")
	cmd := fmt.Sprintf("cp '%s' '%s'", escapedSrc, escapedDst)

	// Note: executor.Execute will automatically use shell if needed
	_, err := exec.Execute(cmd)
	return err
}

var pyGroupRef = regexp.MustCompile(`\\(\d+|g<(\w+)>)`)

// pythonTemplate turns a Python re replacement (\1, \g<1>, \g<name>) into
// Go's (${1}, ${name}); a literal $ stays literal
func pythonTemplate(t string) string {
	t = strings.ReplaceAll(t, "$", "$$")
	return pyGroupRef.ReplaceAllStringFunc(t, func(m string) string {
		sub := pyGroupRef.FindStringSubmatch(m)
		if sub[2] != "" {
			return "${" + sub[2] + "}"
		}
		return "${" + sub[1] + "}"
	})
}

// splitFileLines splits a file's text as readRemoteFile does
func splitFileLines(content string) []string {
	lines := strings.Split(content, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
