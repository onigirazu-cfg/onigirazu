package modules

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/executor"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// FileModule manages files
type FileModule struct {
	*BaseModule
}

func NewFileModule() *FileModule {
	return &FileModule{
		BaseModule: NewBaseModule("file"),
	}
}

func (m *FileModule) GetDescription() string {
	return "Manages files and directories"
}

func (m *FileModule) Execute(ctx context.Context, host types.Host, args map[string]interface{}) (types.TaskResult, error) {
	startTime := time.Now()

	result := types.TaskResult{
		TaskName:  taskName(args),
		Host:      host.Name,
		Module:    m.name,
		Timestamp: startTime,
		Success:   true,
	}

	// Validate arguments
	if err := m.Validate(args); err != nil {
		result.Success = false
		result.Error = err.Error()
		result.Duration = time.Since(startTime)
		return result, err
	}

	// Initialize executor for remote execution
	exec, err := executor.NewCommandExecutorContext(ctx, host)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to create executor: %v", err)
		result.Duration = time.Since(startTime)
		return result, err
	}
	defer exec.Close()

	path := filePath(args)
	state, _ := args["state"].(string)
	src := getStringArg(args, "src", "")
	if state == "" {
		// Ansible: a link when src is given, otherwise attributes of an
		// existing path
		state = "file"
		if src != "" {
			state = "link"
		}
	}

	switch state {
	case "file":
		exists, known := capturedExists(args, path)
		if !known {
			out, err := runShellOnHost(ctx, host, args, "test -e "+shellQuote(path)+" && echo exists || true")
			exists = err == nil && strings.TrimSpace(out) == "exists"
		}
		if !exists {
			result.Success = false
			result.Error = fmt.Sprintf("file %s does not exist (use state: touch or directory to create it)", path)
			result.Duration = time.Since(startTime)
			return result, nil
		}
	case "link", "hard":
		return m.ensureLink(ctx, host, args, path, src, state == "hard", result, startTime)
	case "present":
		result, err = m.ensureFilePresent(exec, path, result, startTime, args)
	case "absent":
		return m.ensureFileAbsent(exec, path, result, startTime, inCheckMode(args), getBoolArg(args, "_keep_nonempty_dir", false))
	case "directory":
		// the capture already says it is a directory: no round trip
		if b, ok := captured(args, path); ok && b["kind"] == "directory" {
			result.Success = true
			result.Output = map[string]interface{}{"message": fmt.Sprintf("Directory %s already exists", path)}
		} else {
			result, err = m.ensureDirectory(exec, args, path, result, startTime, inCheckMode(args))
		}
	case "touch":
		result, err = m.touchFile(exec, args, path, result, startTime, inCheckMode(args))
	default:
		result.Success = false
		result.Error = fmt.Sprintf("unsupported state: %s", state)
		result.Duration = time.Since(startTime)
		return result, nil
	}
	if err != nil || !result.Success {
		return result, err
	}
	if state == "directory" && result.Changed && !inCheckMode(args) {
		// Just created with its attributes, with no descendants to recurse into.
		return result, nil
	}
	if state == "directory" && getBoolArg(args, "recurse", false) {
		result, err = m.applyRecursive(ctx, host, args, path, result, startTime)
		if err != nil || !result.Success {
			return result, err
		}
	}
	return m.applyAttributes(ctx, host, args, path, result, startTime)
}

// capturedExists reports whether path exists, from the registry's capture of
// the task's target (args["_before"]); known is false without a capture.
func capturedExists(args map[string]interface{}, path string) (exists, known bool) {
	before, ok := args["_before"].(map[string]interface{})
	if !ok || before["path"] != path {
		return false, false
	}
	switch before["kind"] {
	case "absent":
		return false, true
	case nil, "", "link":
		// a link may dangle: let test -e decide
		return false, false
	}
	return true, true
}

// filePath is path, or its Ansible aliases dest and name
func filePath(args map[string]interface{}) string {
	for _, key := range []string{"path", "dest", "name"} {
		if p := getStringArg(args, key, ""); p != "" {
			return p
		}
	}
	return ""
}

// ensureLink makes path a symbolic (or hard) link to src. An existing file
// or directory that is not the link is replaced only with force: true.
func (m *FileModule) ensureLink(ctx context.Context, host types.Host, args map[string]interface{}, path, src string, hard bool, result types.TaskResult, startTime time.Time) (types.TaskResult, error) {
	fail := func(msg string) (types.TaskResult, error) {
		result.Success = false
		result.Error = msg
		result.Duration = time.Since(startTime)
		return result, nil
	}
	if src == "" {
		return fail("src is required for a link")
	}
	q, qs := shellQuote(path), shellQuote(src)
	if !hard && getBoolArg(args, "_undo_link", false) {
		cmd := fmt.Sprintf("p=%s; src=%s; check=%t; tmp=.onigirazu-%s\n", q, qs, inCheckMode(args), rand.Text())
		out, err := runShellOnHost(ctx, host, args, cmd+restoreLink)
		if err != nil {
			return fail(fmt.Sprintf("failed to restore link %s: %v", path, err))
		}
		var kept string
		switch strings.TrimSpace(out) {
		case "same":
			kept = "the link is as it was, what it leads to is not put back"
		case "directory":
			kept = path + " is a directory now, left alone"
		default:
			if inCheckMode(args) {
				return wouldChange(result, startTime, fmt.Sprintf("%s would link to %s", path, src))
			}
			result.Changed = true
		}
		if kept != "" {
			result.Output = map[string]interface{}{"kept": kept, "kept_irreversible": true}
		}
		result.Duration = time.Since(startTime)
		return result, nil
	}
	// same: the link is in place; other: path exists and is something else
	probe := fmt.Sprintf(`l=$(readlink %s); if [ "$l" = %s ]; then echo same; elif [ -e %s ] || [ -L %s ]; then echo other; fi`, q, qs, q, q)
	if hard {
		probe = fmt.Sprintf(`if [ %s -ef %s ] && [ ! -L %s ]; then echo same; elif [ -e %s ] || [ -L %s ]; then echo other; fi`, q, qs, q, q, q)
	}
	out, err := runShellOnHost(ctx, host, args, probe)
	if err != nil {
		return fail(fmt.Sprintf("failed to inspect %s: %v", path, err))
	}
	switch strings.TrimSpace(out) {
	case "same":
		result.Changed = false
		result.Duration = time.Since(startTime)
		return result, nil
	case "other":
		out, _ := runShellOnHost(ctx, host, args, fmt.Sprintf("[ -L %s ] && echo link || true", q))
		if strings.TrimSpace(out) != "link" && !getBoolArg(args, "force", false) {
			return fail(fmt.Sprintf("%s exists and is not a link; set force: true to replace it", path))
		}
	}
	if inCheckMode(args) {
		return wouldChange(result, startTime, fmt.Sprintf("%s would link to %s", path, src))
	}
	cmd := fmt.Sprintf("rm -rf %s && ln -s %s %s", q, qs, q)
	if hard {
		cmd = fmt.Sprintf("rm -rf %s && ln %s %s", q, qs, q)
	}
	if _, err := runShellOnHost(ctx, host, args, cmd); err != nil {
		return fail(fmt.Sprintf("failed to link %s to %s: %v", path, src, err))
	}
	result.Changed = true
	result.Duration = time.Since(startTime)
	return result, nil
}

// Stage the link beside its destination. GNU mv takes -T and BSD mv -h to
// replace a link to a directory. Plain mv would move the new link into it.
const restoreLink = `
case "$p" in -*) p=./$p ;; esac
if [ -L "$p" ]; then
  old=$(readlink -n "$p" && printf .) || exit 1
  if [ "$old" = "$src." ]; then echo same; exit 0; fi
elif [ -d "$p" ]; then
  echo directory; exit 0
fi
if "$check"; then exit 0; fi
case "$p" in */*) tmp=${p%/*}/$tmp ;; esac
ln -s -- "$src" "$tmp" || exit 1
trap 'rm -f "$tmp"' EXIT
mv -fT "$tmp" "$p" 2>/dev/null || mv -fh "$tmp" "$p" 2>/dev/null ||
  { [ -L "$p" ] && rm -f "$p" && ln -s -- "$src" "$p"; } ||
  { [ ! -d "$p" ] && mv -f "$tmp" "$p"; } || exit 1
# a directory made in the meantime took the new link in
[ -L "$p" ] || { rm -f "$p/${tmp##*/}"; exit 1; }
`

// applyRecursive sets owner, group and mode on everything below a directory
// (recurse: true); the directory itself is handled by applyAttributes
func (m *FileModule) applyRecursive(ctx context.Context, host types.Host, args map[string]interface{}, path string, result types.TaskResult, startTime time.Time) (types.TaskResult, error) {
	owner, group, mode := getStringArg(args, "owner", ""), getStringArg(args, "group", ""), getStringArg(args, "mode", "")
	var differs, fix []string
	if owner != "" || group != "" {
		if owner != "" {
			differs = append(differs, "! -user "+shellQuote(owner))
		}
		if group != "" {
			differs = append(differs, "! -group "+shellQuote(group))
		}
		fix = append(fix, "chown -R "+shellQuote(owner+":"+group)+" "+shellQuote(path))
		if owner == "" {
			fix[len(fix)-1] = "chgrp -R " + shellQuote(group) + " " + shellQuote(path)
		}
	}
	if mode != "" {
		if _, err := strconv.ParseUint(mode, 8, 32); err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("invalid mode %q", mode)
			return result, nil
		}
		differs = append(differs, "! -perm "+shellQuote(mode))
		fix = append(fix, "chmod -R "+shellQuote(mode)+" "+shellQuote(path))
	}
	if len(differs) == 0 {
		return result, nil
	}
	out, err := runShellOnHost(ctx, host, args, fmt.Sprintf(`find %s -mindepth 1 \( %s \) -print -quit`, shellQuote(path), strings.Join(differs, " -o ")))
	if err != nil && !inCheckMode(args) {
		result.Success = false
		result.Error = fmt.Sprintf("failed to inspect %s: %v", path, err)
		return result, nil
	}
	if strings.TrimSpace(out) == "" {
		return result, nil
	}
	result.Changed = true
	if inCheckMode(args) {
		return result, nil
	}
	if _, err := runShellOnHost(ctx, host, args, strings.Join(fix, " && ")); err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to set attributes below %s: %v", path, err)
	}
	result.Duration = time.Since(startTime)
	return result, nil
}

// applyAttributes enforces mode, owner and group on path when they are given
func (m *FileModule) applyAttributes(ctx context.Context, host types.Host, args map[string]interface{}, path string, result types.TaskResult, startTime time.Time) (types.TaskResult, error) {
	fail := func(msg string) (types.TaskResult, error) {
		result.Success = false
		result.Error = msg
		result.Duration = time.Since(startTime)
		return result, nil
	}

	if mode := getStringArg(args, "mode", ""); mode != "" {
		want, err := strconv.ParseUint(mode, 8, 32)
		if err != nil {
			return fail(fmt.Sprintf("invalid mode %q", mode))
		}
		var out string
		// unchanged so far: the mode captured before the task is current
		if b, ok := captured(args, path); ok && !result.Changed && (b["kind"] == "file" || b["kind"] == "directory") && b["mode"] != nil {
			out = fmt.Sprint(b["mode"])
		} else if args["_mode_set"] == path {
			out = fmt.Sprintf("%o", want)
		} else {
			// -L: chmod follows a link too; BSD stat as a fallback
			q := shellQuote(path)
			out, err = runShellOnHost(ctx, host, args, "stat -L -c %a "+q+" 2>/dev/null || stat -L -f %Mp%Lp "+q)
		}
		if err != nil && inCheckMode(args) {
			out = "" // the path does not exist yet; its mode would be set
		} else if err != nil {
			return fail(fmt.Sprintf("failed to read mode of %s: %v", path, err))
		}
		have, _ := strconv.ParseUint(strings.TrimSpace(out), 8, 32)
		if have != want && out != "" {
			addDiff(args, &result, path+" (mode)", fmt.Sprintf("%04o\n", have), fmt.Sprintf("%04o\n", want))
		}
		if have != want && inCheckMode(args) {
			result.Changed = true
		} else if have != want {
			if _, err := ownSpecialFile(ctx, host, args, path, os.FileMode(want)); err != nil {
				return fail(err.Error())
			}
			if _, err := runOnHost(ctx, host, args, "chmod", fmt.Sprintf("%04o", want), path); err != nil {
				return fail(fmt.Sprintf("failed to set mode of %s: %v", path, err))
			}
			result.Changed = true
		}
	}

	changed, err := ensureOwnership(ctx, host, args, path, getStringArg(args, "owner", ""), getStringArg(args, "group", ""))
	if err != nil {
		return fail(err.Error())
	}
	result.Changed = result.Changed || changed
	result.Duration = time.Since(startTime)
	return result, nil
}

func (m *FileModule) Validate(args map[string]interface{}) error {
	if err := m.BaseModule.Validate(args); err != nil {
		return err
	}

	if filePath(args) == "" {
		return fmt.Errorf("argument 'path' is required")
	}
	state, ok := args["state"].(string)
	if _, set := args["state"]; set && !ok {
		return fmt.Errorf("argument 'state' must be a string")
	}
	switch state {
	case "", "file", "present", "absent", "directory", "touch":
		return nil
	case "link", "hard":
		if getStringArg(args, "src", "") == "" {
			return fmt.Errorf("argument 'src' is required for state %s", state)
		}
		return nil
	}
	return fmt.Errorf("unsupported state: %s", state)
}

func (m *FileModule) ensureFilePresent(exec *executor.CommandExecutor, path string, result types.TaskResult, startTime time.Time, args map[string]interface{}) (types.TaskResult, error) {
	// Get content if provided
	var content string
	if contentArg, exists := args["content"]; exists {
		if contentStr, ok := contentArg.(string); ok {
			content = contentStr
		}
	}

	// Check if file exists and get current content
	fileExists := false
	currentContent := ""
	checkCmd := fmt.Sprintf(`test -e %s && cat %s || echo __NOTEXISTS__`, shellQuote(path), shellQuote(path))
	output, err := exec.Execute(checkCmd)
	if err == nil {
		if strings.Contains(output, "__NOTEXISTS__") {
			fileExists = false
		} else {
			fileExists = true
			currentContent = output
		}
	}

	needsUpdate := !fileExists || (content != "" && currentContent != content)

	if needsUpdate && inCheckMode(args) {
		return wouldChange(result, startTime, fmt.Sprintf("%s would be written", path))
	}
	if needsUpdate {
		// Create directory if needed
		dir := filepath.Dir(path)
		mkdirCmd := fmt.Sprintf(`mkdir -p %s`, shellQuote(dir))
		_, err := exec.Execute(mkdirCmd)
		if err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("error creating directory: %v", err)
			result.Duration = time.Since(startTime)
			return result, nil
		}

		writeCmd := fmt.Sprintf(`printf '%%s' %s > %s`, shellQuote(content), shellQuote(path))
		_, err = exec.Execute(writeCmd)
		if err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("error writing file: %v", err)
			result.Duration = time.Since(startTime)
			return result, nil
		}

		result.Success = true
		result.Changed = true
		if fileExists {
			result.Output = map[string]interface{}{
				"message": fmt.Sprintf("File %s updated", path),
			}
		} else {
			result.Output = map[string]interface{}{
				"message": fmt.Sprintf("File %s created", path),
			}
		}
	} else {
		result.Success = true
		result.Changed = false
		result.Output = map[string]interface{}{
			"message": fmt.Sprintf("File %s already exists with correct content", path),
		}
	}

	result.Duration = time.Since(startTime)
	return result, nil
}

// With keepFull (the managed state removing a directory it created) a
// directory that is not empty is left in place and reported as kept.
func (m *FileModule) ensureFileAbsent(exec *executor.CommandExecutor, path string, result types.TaskResult, startTime time.Time, check, keepFull bool) (types.TaskResult, error) {
	// Check if file exists
	// test -e follows a link: one that leads nowhere is there all the same
	q := shellQuote(path)
	checkCmd := fmt.Sprintf(`if test -e %s || test -L %s; then echo exists; else echo notexists; fi`, q, q)
	output, err := exec.Execute(checkCmd)

	if err == nil && strings.TrimSpace(output) == "notexists" {
		result.Success = true
		result.Changed = false
		result.Output = map[string]interface{}{
			"message": fmt.Sprintf("File %s does not exist", path),
		}
		result.Duration = time.Since(startTime)
		return result, nil
	}

	if check {
		return wouldChange(result, startTime, fmt.Sprintf("%s would be removed", path))
	}

	if keepFull {
		out, _ := exec.Execute(fmt.Sprintf(`test -d %s && test ! -L %s && ls -A %s | head -1`, q, q, q))
		if strings.TrimSpace(out) != "" {
			result.Success = true
			result.Output = map[string]interface{}{"kept": fmt.Sprintf("directory %s is not empty", path)}
			result.Duration = time.Since(startTime)
			return result, nil
		}
	}

	// Remove file
	removeCmd := fmt.Sprintf(`rm -rf %s`, shellQuote(path))
	_, err = exec.Execute(removeCmd)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("error deleting file: %v", err)
		result.Duration = time.Since(startTime)
		return result, nil
	}

	result.Success = true
	result.Changed = true
	result.Output = map[string]interface{}{
		"message": fmt.Sprintf("File %s deleted", path),
	}
	result.Duration = time.Since(startTime)
	return result, nil
}

func (m *FileModule) ensureDirectory(exec *executor.CommandExecutor, args map[string]interface{}, path string, result types.TaskResult, startTime time.Time, check bool) (types.TaskResult, error) {
	probe := "if test -d " + shellQuote(path) + "; then echo exists; exit 0; fi"
	if check {
		if b, ok := captured(args, path); !ok || b["kind"] != "absent" {
			if out, err := exec.Execute("sh", "-c", probe); err == nil && strings.TrimSpace(out) == "exists" {
				result.Output = map[string]interface{}{"message": fmt.Sprintf("Directory %s already exists", path)}
				result.Duration = time.Since(startTime)
				return result, nil
			}
		}
		return wouldChange(result, startTime, fmt.Sprintf("directory %s would be created", path))
	}

	script, err := directoryScript(path, args, getStringArg(args, "mode", ""))
	if err != nil {
		result.Success = false
		result.Error = err.Error()
		return result, nil
	}
	output, err := exec.Execute("sh", "-c", probe+"; "+script)
	if err != nil {
		result.Success = false
		result.Error = fmt.Sprintf("error creating directory: %v", err)
		result.Duration = time.Since(startTime)
		return result, nil
	}

	result.Changed = strings.HasSuffix(strings.TrimSpace(output), "created")
	message := "Directory %s already exists"
	if result.Changed {
		message = "Directory %s created"
	}
	result.Output = map[string]interface{}{"message": fmt.Sprintf(message, path)}
	result.Duration = time.Since(startTime)
	return result, nil
}

func (m *FileModule) touchFile(exec *executor.CommandExecutor, args map[string]interface{}, path string, result types.TaskResult, startTime time.Time, check bool) (types.TaskResult, error) {
	fileExists, known := capturedExists(args, path)
	if !known {
		checkCmd := fmt.Sprintf(`test -e %s && echo exists || echo notexists`, shellQuote(path))
		output, err := exec.Execute(checkCmd)
		fileExists = err == nil && strings.TrimSpace(output) == "exists"
	}
	if fileExists && getStringArg(args, "modification_time", "") == "preserve" &&
		getStringArg(args, "access_time", "") == "preserve" {
		// Ansible: nothing to touch when both times are kept
		result.Success = true
		result.Output = map[string]interface{}{"message": fmt.Sprintf("File %s exists", path)}
		result.Duration = time.Since(startTime)
		return result, nil
	}

	if check {
		return wouldChange(result, startTime, fmt.Sprintf("%s would be touched", path))
	}

	if !fileExists {
		// Create the file
		touchCmd := fmt.Sprintf(`touch %s`, shellQuote(path))
		_, err := exec.Execute(touchCmd)
		if err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("error creating file: %v", err)
			result.Duration = time.Since(startTime)
			return result, nil
		}

		result.Success = true
		result.Changed = true
		result.Output = map[string]interface{}{
			"message": fmt.Sprintf("File %s created", path),
		}
	} else {
		// Update the modification time
		touchCmd := fmt.Sprintf(`touch %s`, shellQuote(path))
		_, err := exec.Execute(touchCmd)
		if err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("error updating file times: %v", err)
			result.Duration = time.Since(startTime)
			return result, nil
		}

		result.Success = true
		result.Changed = false // Touch doesn't change content, just timestamps
		result.Output = map[string]interface{}{
			"message": fmt.Sprintf("File %s touched", path),
		}
	}

	result.Duration = time.Since(startTime)
	return result, nil
}

// wouldChange is the check mode result of a change that was not made
func wouldChange(result types.TaskResult, startTime time.Time, msg string) (types.TaskResult, error) {
	result.Success = true
	result.Changed = true
	if result.Output == nil {
		result.Output = map[string]interface{}{}
	}
	result.Output["msg"] = msg
	result.Duration = time.Since(startTime)
	return result, nil
}
