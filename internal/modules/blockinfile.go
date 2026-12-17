package modules

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// BlockinfileModule inserts/updates/removes text blocks in files
type BlockinfileModule struct {
	*BaseModule
}

// NewBlockinfileModule creates a new blockinfile module
func NewBlockinfileModule() *BlockinfileModule {
	return &BlockinfileModule{
		BaseModule: NewBaseModule("blockinfile"),
	}
}

func (m *BlockinfileModule) GetDescription() string {
	return "Insert/update/remove a text block in a file using markers"
}

func (m *BlockinfileModule) Execute(ctx context.Context, host types.Host, args map[string]interface{}) (types.TaskResult, error) {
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

	// Get parameters
	filePath := ""
	if pathVal, exists := args["path"]; exists {
		if pathStr, ok := pathVal.(string); ok {
			filePath = pathStr
		}
	}

	if filePath == "" {
		result.Success = false
		result.Error = "'path' parameter is required"
		result.Duration = time.Since(startTime)
		return result, nil
	}

	// Make path absolute
	if !filepath.IsAbs(filePath) {
		var err error
		filePath, err = filepath.Abs(filePath)
		if err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("failed to resolve path: %v", err)
			result.Duration = time.Since(startTime)
			return result, nil
		}
	}

	block := ""
	if blockVal, exists := args["block"]; exists {
		// a number or a boolean is text, as in Ansible: an empty block removes the block
		if blockVal != nil {
			block = expression.PyStr(blockVal)
		}
	}

	marker := "# {mark} ANSIBLE MANAGED BLOCK"
	if markerVal, exists := args["marker"]; exists {
		if markerStr, ok := markerVal.(string); ok {
			marker = markerStr
		}
	}

	state := "present"
	if stateVal, exists := args["state"]; exists {
		if stateStr, ok := stateVal.(string); ok {
			state = stateStr
		}
	}

	insertAfter := ""
	if afterVal, exists := args["insertafter"]; exists {
		if afterStr, ok := afterVal.(string); ok {
			insertAfter = afterStr
		}
	}

	insertBefore := ""
	if beforeVal, exists := args["insertbefore"]; exists {
		if beforeStr, ok := beforeVal.(string); ok {
			insertBefore = beforeStr
		}
	}

	backup := getBoolArg(args, "backup", false)

	// Read the file on the target host
	data, fileExists, err := readHostFile(ctx, host, args, filePath)
	if err != nil {
		result.Success = false
		result.Error = err.Error()
		result.Duration = time.Since(startTime)
		return result, nil
	}
	// a missing file is made only with create: true (Ansible); removing a
	// block from it changes nothing
	if !fileExists && !getBoolArg(args, "create", false) {
		if state == "absent" {
			result.Success = true
			result.Output["msg"] = "file does not exist"
			result.Duration = time.Since(startTime)
			return result, nil
		}
		result.Success = false
		result.Error = fmt.Sprintf("Destination %s does not exist !", filePath)
		result.Duration = time.Since(startTime)
		return result, nil
	}
	fileContent := string(data)
	newContent, err := editBlock(fileContent, block, marker, state, insertAfter, insertBefore, getBoolArg(args, "firstmatch", false))
	if err != nil {
		result.Success = false
		result.Error = err.Error()
		result.Duration = time.Since(startTime)
		return result, nil
	}
	result.Changed = newContent != fileContent || !fileExists && state == "present"
	addDiff(args, &result, filePath, fileContent, newContent)

	// Write on the target host only if something changed; check mode stops here
	if result.Changed && !inCheckMode(args) {
		if backup && fileExists {
			backupPath := filePath + ".bak"
			if err := writeHostFile(ctx, host, args, backupPath, data, 0); err != nil {
				result.Success = false
				result.Error = fmt.Sprintf("failed to create backup: %v", err)
				result.Duration = time.Since(startTime)
				return result, nil
			}
			result.Output["backup"] = backupPath
		}
		if err := validateBeforeWrite(ctx, host, args, filePath, []byte(newContent)); err != nil {
			result.Success = false
			result.Error = err.Error()
			result.Duration = time.Since(startTime)
			return result, nil
		}
		if err := writeHostFile(ctx, host, args, filePath, []byte(newContent), argMode(args, filePath)); err != nil {
			result.Success = false
			result.Error = err.Error()
			result.Duration = time.Since(startTime)
			return result, nil
		}
	}

	result.Output["path"] = filePath
	result.Output["state"] = state
	result.Output["msg"] = fmt.Sprintf("Block %s", state)

	result.Duration = time.Since(startTime)
	if fileExists || result.Changed {
		return applyFileArgs(ctx, host, args, filePath, result, startTime)
	}
	return result, nil
}

func (m *BlockinfileModule) Validate(args map[string]interface{}) error {
	if err := m.BaseModule.Validate(args); err != nil {
		return err
	}

	if _, exists := args["path"]; !exists {
		return fmt.Errorf("blockinfile module requires 'path' parameter")
	}

	return nil
}

// editBlock returns the text of the file with the block put in or taken out, as
// ansible-core does: the last marker of each kind counts, and a block without
// both markers is not a block
func editBlock(text, block, marker, state, after, before string, first bool) (string, error) {
	if state != "present" && state != "absent" {
		return "", fmt.Errorf("state must be 'present' or 'absent', got %q", state)
	}
	begin := strings.ReplaceAll(marker, "{mark}", "BEGIN")
	end := strings.ReplaceAll(marker, "{mark}", "END")
	lines := slices.Collect(strings.Lines(text))
	find := func(isMarker func(line, marker string) bool) (int, int) {
		n0, n1 := -1, -1
		for i, line := range lines {
			if isMarker(line, begin) {
				n0 = i
			}
			if isMarker(line, end) {
				n1 = i
			}
		}
		return n0, n1
	}
	n0, n1 := find(func(line, marker string) bool { return line == marker+"\n" })
	if n0 < 0 || n1 < 0 {
		// Ansible does not see markers with CRLF or at the end of a file without
		// a newline, and adds a second block; they count here, but only in order
		n0, n1 = find(func(line, marker string) bool { return line == marker || line == marker+"\r\n" || line == marker+"\n" })
		if n1 < n0 {
			n0 = -1
		}
	}
	insert := state == "present" && block != ""
	if n0 >= 0 && n1 >= 0 {
		if n1 < n0 {
			n0, n1 = n1, n0
		}
		lines = slices.Delete(lines, n0, n1+1)
	} else {
		if !insert {
			return text, nil
		}
		plain := make([]string, len(lines))
		for i, line := range lines {
			plain[i] = strings.TrimSuffix(line, "\n")
		}
		var err error
		n0, err = anchorIndex(plain, after, before, first)
		if err != nil {
			return "", err
		}
	}
	if insert {
		if n0 > 0 && !strings.HasSuffix(lines[n0-1], "\n") {
			lines[n0-1] += "\n"
		}
		if !strings.HasSuffix(block, "\n") {
			block += "\n"
		}
		lines = slices.Insert(lines, n0, begin+"\n", block, end+"\n")
	}
	return strings.Join(lines, ""), nil
}
