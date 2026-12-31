package modules

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/vault"

	sshpkg "github.com/onigirazu-cfg/onigirazu/internal/ssh"
	"github.com/onigirazu-cfg/onigirazu/internal/winrm"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// CopyModule handles file copying operations
type CopyModule struct {
	BaseModule
}

// NewCopyModule creates a new copy module instance
func NewCopyModule() *CopyModule {
	return &CopyModule{
		BaseModule: BaseModule{
			name:        "copy",
			description: "Copy files to remote locations",
		},
	}
}

// GetDescription returns the module description
func (m *CopyModule) GetDescription() string {
	return m.description
}

// Execute runs the copy module
func (m *CopyModule) Execute(ctx context.Context, host types.Host, args map[string]interface{}) (types.TaskResult, error) {
	result := types.TaskResult{
		Host:      host.Name,
		Module:    m.name,
		Timestamp: time.Now(),
		Output:    make(map[string]interface{}),
	}

	startTime := time.Now()
	defer func() {
		result.Duration = time.Since(startTime)
	}()

	// Validate arguments
	if err := m.Validate(args); err != nil {
		result.Failed = true
		result.Error = err.Error()
		return result, err
	}

	src, _ := args["src"].(string)
	dest, _ := args["dest"].(string)
	backup := getBoolArg(args, "backup", false)
	// Ansible: force: false leaves an existing dest alone, whatever it holds
	force := getBoolArg(args, "force", true)
	remoteSrc := getBoolArg(args, "remote_src", false)
	mode := getStringArg(args, "mode", "")
	owner := getStringArg(args, "owner", "")
	group := getStringArg(args, "group", "")
	content, hasContent := contentArg(args) // empty content makes an empty file

	// Ansible's directory forms: content cannot go to a directory; a source
	// directory is copied file by file (its contents with a trailing /); a file
	// copied to "dir/" or to an existing directory keeps its name in there
	if hasContent && strings.HasSuffix(dest, "/") {
		result.Failed = true
		result.Error = "can not use content with a dir as dest"
		return result, fmt.Errorf("%s", result.Error)
	}
	if src != "" && !hasContent && !remoteSrc {
		if st, err := os.Stat(src); err == nil && st.IsDir() {
			return m.copyTree(ctx, host, args, src, dest, result)
		}
		if args["_dest_file"] != true && (strings.HasSuffix(dest, "/") || m.destIsDir(ctx, host, args, dest)) {
			dest = path.Join(dest, filepath.Base(src))
			sub := make(map[string]interface{}, len(args))
			for k, v := range args {
				sub[k] = v
			}
			sub["dest"] = dest
			args = sub
		}
	}

	// Handle content vs src
	var sourceData []byte
	var err error

	if hasContent {
		// Use provided content
		sourceData = []byte(content)
		result.Output["source"] = "content"
	} else if src != "" {
		// Check if we're working with a local or remote host
		isLocal := sshpkg.IsLocal(host)

		// If remote_src is true and host is remote, defer reading to executeRemote
		if remoteSrc && !isLocal {
			// Pass src path to be read from remote host
			result.Output["source"] = src
			result.Output["source_mode"] = "remote"
			sourceChecksum := "" // Will be calculated after reading from remote

			return m.applyOwnership(ctx, host, args, dest, owner, group)(m.executeRemote(ctx, host, args, dest, nil, backup, force, remoteSrc, mode, src, sourceChecksum, result))
		}

		// Read from source file (local - either control machine or local host)
		sourceData, err = os.ReadFile(src) // #nosec G304 -- src is validated by security validator
		if err != nil {
			result.Failed = true
			result.Error = fmt.Sprintf("failed to read source file %s: %v", src, err)
			return result, err
		}
		// a vault-encrypted source is copied decrypted, as Ansible does
		// (decrypt: false copies it as it is)
		if vault.IsEncrypted(sourceData) && getBoolArg(args, "decrypt", true) {
			if sourceData, err = vault.Open(sourceData); err != nil {
				result.Failed = true
				result.Error = fmt.Sprintf("%s: %v", src, err)
				return result, err
			}
		}
		result.Output["source"] = src
	} else {
		err := fmt.Errorf("either 'src' or 'content' must be specified")
		result.Failed = true
		result.Error = err.Error()
		return result, err
	}

	// Calculate source checksum
	sourceChecksum := fmt.Sprintf("%x", sha256.Sum256(sourceData))
	result.Output["checksum"] = sourceChecksum

	// Check if we're working with a local or remote host
	isLocal := sshpkg.IsLocal(host)

	// check mode takes the executor path, which only reads before its check
	if isLocal && !inCheckMode(args) {
		return m.applyOwnership(ctx, host, args, dest, owner, group)(m.executeLocal(ctx, host, args, dest, sourceData, backup, force, mode, owner, group, sourceChecksum, result))
	} else {
		return m.applyOwnership(ctx, host, args, dest, owner, group)(m.executeRemote(ctx, host, args, dest, sourceData, backup, force, remoteSrc, mode, "", sourceChecksum, result))
	}
}

// destIsDir reports whether dest is a directory on the host: from the
// capture taken before the task, else asked
func (m *CopyModule) destIsDir(ctx context.Context, host types.Host, args map[string]interface{}, dest string) bool {
	if before, ok := args["_before"].(map[string]interface{}); ok && before["path"] == dest && before["error"] == nil {
		return before["kind"] == "directory"
	}
	if sshpkg.IsLocal(host) {
		st, err := os.Stat(dest)
		return err == nil && st.IsDir()
	}
	_, err := runShellOnHost(ctx, host, args, "[ -d "+shellQuote(dest)+" ]")
	return err == nil
}

// fileInDirectory is the file a copy or template task writes when its dest is
// a directory: the source keeps its name in there, as in Ansible. It is empty
// when dest names the file itself, or when a whole directory is copied.
func fileInDirectory(ctx context.Context, host types.Host, module string, args, before map[string]interface{}) string {
	src, dest := getStringArg(args, "src", ""), getStringArg(args, "dest", "")
	content, _ := contentArg(args)
	if module != "copy" && module != "template" || src == "" || content != "" || dest == "" || winrm.IsWindows(host) || sourceTree(module, args) {
		return ""
	}
	switch kind, _ := before["kind"].(string); {
	case strings.HasSuffix(dest, "/"), kind == "directory":
	case kind == "", kind == "link": // not known yet, or it may lead to a directory
		if !(&CopyModule{}).destIsDir(ctx, host, args, dest) {
			return ""
		}
	default:
		return ""
	}
	return path.Join(dest, filepath.Base(src))
}

// sourceTree: the task copies a directory of this machine
func sourceTree(module string, args map[string]interface{}) bool {
	if module != "copy" || getBoolArg(args, "remote_src", false) {
		return false
	}
	st, err := os.Stat(getStringArg(args, "src", ""))
	return err == nil && st.IsDir()
}

// copyTree copies a local directory: src/ puts its contents into dest, src
// puts the directory itself there, as Ansible does. Every file goes through
// the single-file copy (compare, then write); empty directories are skipped.
func (m *CopyModule) copyTree(ctx context.Context, host types.Host, args map[string]interface{}, src, dest string, result types.TaskResult) (types.TaskResult, error) {
	root := dest
	if !strings.HasSuffix(src, "/") {
		root = path.Join(dest, filepath.Base(src))
	}
	var files, changed int
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		sub := make(map[string]interface{}, len(args))
		for k, v := range args {
			sub[k] = v
		}
		sub["_dest_file"] = true
		delete(sub, "_before") // it describes dest, not this file
		sub["src"], sub["dest"] = p, path.Join(root, filepath.ToSlash(rel))
		r, err := m.Execute(ctx, host, sub)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		files++
		if r.Changed {
			changed++
		}
		return nil
	})
	if err != nil {
		result.Failed = true
		result.Error = err.Error()
		return result, err
	}
	result.Success = true
	result.Changed = changed > 0
	result.Output["dest"] = root
	result.Output["files"] = files
	result.Output["msg"] = fmt.Sprintf("%d of %d files changed", changed, files)
	return result, nil
}

// copyMode is the task's octal mode, when it gives a valid one
func copyMode(mode string) (os.FileMode, bool) {
	if mode == "" {
		return 0, false
	}
	n, err := strconv.ParseUint(mode, 8, 32)
	if err != nil {
		return 0, false
	}
	return os.FileMode(n), true
}

// executeLocal handles file copying on local host
func (m *CopyModule) executeLocal(ctx context.Context, host types.Host, args map[string]interface{}, dest string, sourceData []byte, backup, force bool, mode, owner, group, sourceChecksum string, result types.TaskResult) (types.TaskResult, error) {
	// Check if destination exists
	destExists := true
	_, err := os.Stat(dest)
	if os.IsNotExist(err) {
		destExists = false
	} else if err != nil {
		result.Failed = true
		result.Error = fmt.Sprintf("failed to stat destination %s: %v", dest, err)
		return result, err
	}

	var destChecksum string
	var destData []byte
	if destExists {
		destData, err = os.ReadFile(dest) // #nosec G304 -- dest is validated by security validator
		if err != nil {
			result.Failed = true
			result.Error = fmt.Sprintf("failed to read destination file %s: %v", dest, err)
			return result, err
		}
		destChecksum = fmt.Sprintf("%x", sha256.Sum256(destData))
		result.Output["dest_checksum"] = destChecksum
	}

	// Check if file needs to be copied
	needsCopy := !destExists || (force && sourceChecksum != destChecksum)

	if !needsCopy {
		result.Success = true
		result.Output["msg"] = "file already exists with correct content"
		// the content is right; the mode is still the task's to set, as over SSH
		if fileMode, ok := copyMode(mode); ok {
			owned, err := ownSpecialFile(ctx, host, args, dest, fileMode)
			if err != nil {
				result.Failed = true
				result.Error = err.Error()
				return result, err
			}
			result.Changed = owned
			changed, err := chmodLocal(dest, fileMode, false)
			if err != nil {
				result.Failed = true
				result.Error = fmt.Sprintf("failed to set mode on %s: %v", dest, err)
				return result, err
			}
			if changed {
				result.Changed = true
				result.Output["msg"] = "mode updated"
			}
		}
		return result, nil
	}

	addDiff(args, &result, dest, diffText(destData, destExists), diffText(sourceData, true))

	// Create backup if requested and file exists
	if backup && destExists {
		backupPath := dest + ".backup." + time.Now().Format("20060102-150405")
		if err := copyFile(dest, backupPath); err != nil {
			result.Failed = true
			result.Error = fmt.Sprintf("failed to create backup: %v", err)
			return result, err
		}
		result.Output["backup_file"] = backupPath
	}

	// Ensure destination directory exists
	destDir := filepath.Dir(dest)
	if err := createParents(ctx, host, args, destDir, getStringArg(args, "directory_mode", "")); err != nil {
		result.Failed = true
		result.Error = fmt.Sprintf("failed to create destination directory %s: %v", destDir, err)
		return result, err
	}

	// Determine file mode
	fileMode := os.FileMode(0644)
	if mode != "" {
		modeInt, err := strconv.ParseUint(mode, 8, 32)
		if err != nil {
			result.Output["mode_warning"] = fmt.Sprintf("invalid mode %s, using default 0644", mode)
		} else {
			fileMode = os.FileMode(modeInt)
		}
	}

	// Write the file
	if err := os.WriteFile(dest, sourceData, fileMode); err != nil {
		result.Failed = true
		result.Error = fmt.Sprintf("failed to write file %s: %v", dest, err)
		return result, err
	}
	// WriteFile leaves an existing file its mode, and a new one loses the bits
	// of the umask
	if _, ok := copyMode(mode); ok {
		if _, err := ownSpecialFile(ctx, host, args, dest, fileMode); err != nil {
			result.Failed = true
			result.Error = err.Error()
			return result, err
		}
		if _, err := chmodLocal(dest, fileMode, false); err != nil {
			result.Failed = true
			result.Error = fmt.Sprintf("failed to set mode on %s: %v", dest, err)
			return result, err
		}
	}

	result.Changed = true
	result.Success = true
	result.Output["dest"] = dest
	result.Output["size"] = len(sourceData)

	// Get final file info
	if finalInfo, err := os.Stat(dest); err == nil {
		result.Output["mode_actual"] = finalInfo.Mode().String()
		result.Output["size_actual"] = finalInfo.Size()
		result.Output["modified"] = finalInfo.ModTime()
	}

	if destExists {
		result.Output["msg"] = "file updated"
	} else {
		result.Output["msg"] = "file created"
	}

	return result, nil
}

// executeRemote handles file copying on remote host via SFTP
func (m *CopyModule) executeRemote(ctx context.Context, host types.Host, args map[string]interface{}, dest string, sourceData []byte, backup, force, remoteSrc bool, mode, srcPath, sourceChecksum string, result types.TaskResult) (types.TaskResult, error) {
	fail := func(msg string, err error) (types.TaskResult, error) {
		result.Failed = true
		result.Error = msg
		return result, err
	}

	// The SFTP connection is for writing and for remote_src; a local host
	// reaches this path only in check mode, which does neither over SSH
	var sshClient *sshpkg.Client
	var err error
	if !sshpkg.IsLocal(host) && !inContainer(host) {
		pool := sshpkg.GetGlobalPool()
		sshClient, err = pool.GetConnectionContext(ctx, host)
		if err != nil {
			return fail(fmt.Sprintf("failed to get SSH connection: %v", err), err)
		}
		defer pool.ReleaseConnection(host)
	}

	// If remote_src is true, read source file from remote host
	if remoteSrc && sourceData == nil && srcPath != "" {
		if inContainer(host) {
			sourceData, _, err = readHostFile(ctx, host, args, srcPath)
		} else if sshClient == nil {
			sourceData, err = os.ReadFile(srcPath) // #nosec G304 -- remote_src on the local host
		} else {
			sourceData, err = sshClient.ReadFile(srcPath)
		}
		if err != nil {
			return fail(fmt.Sprintf("failed to read remote source file %s: %v", srcPath, err), err)
		}
		sourceChecksum = fmt.Sprintf("%x", sha256.Sum256(sourceData))
		result.Output["checksum"] = sourceChecksum
	}

	fileMode := os.FileMode(0644)
	if mode != "" {
		modeInt, err := strconv.ParseUint(mode, 8, 32)
		if err != nil {
			return fail(fmt.Sprintf("invalid mode %s", mode), err)
		}
		fileMode = os.FileMode(modeInt)
	}

	// Stat and hash on the host, so root-only files work with become
	current, err := statRemoteFile(ctx, host, args, dest)
	if err != nil {
		return fail(err.Error(), err)
	}
	if current.Exists {
		result.Output["dest_checksum"] = current.SHA256
	}

	if current.Exists && (current.SHA256 == sourceChecksum || !force) {
		result.Success = true
		result.Output["msg"] = "file already exists with correct content"
		if mode != "" && octal(current.Mode) != octal(fileMode) {
			addDiff(args, &result, dest+" (mode)", octal(current.Mode)+"\n", octal(fileMode)+"\n")
			if inCheckMode(args) {
				result.Changed = true
				result.Output["msg"] = "mode would be updated"
				return result, nil
			}
			if _, err := ownSpecialFile(ctx, host, args, dest, fileMode); err != nil {
				return fail(err.Error(), err)
			}
			if _, err := runOnHost(ctx, host, args, "chmod", octal(fileMode), dest); err != nil {
				return fail(fmt.Sprintf("failed to set mode on %s: %v", dest, err), err)
			}
			result.Changed = true
			result.Output["msg"] = "mode updated"
		}
		return result, nil
	}

	if sourceData != nil {
		addFileDiff(ctx, host, args, &result, dest, current.Exists, sourceData)
	}
	if inCheckMode(args) {
		result.Changed = true
		result.Success = true
		result.Output["dest"] = dest
		result.Output["msg"] = map[bool]string{true: "file would be updated", false: "file would be created"}[current.Exists]
		return result, nil
	}

	if backup && current.Exists {
		backupPath := dest + ".backup." + time.Now().Format("20060102-150405")
		if _, err := runOnHost(ctx, host, args, "cp", "-p", dest, backupPath); err != nil {
			return fail(fmt.Sprintf("failed to create backup: %v", err), err)
		}
		result.Output["backup_file"] = backupPath
	}

	if err := validateBeforeWrite(ctx, host, args, dest, sourceData); err != nil {
		return fail(err.Error(), err)
	}
	if !current.Exists {
		if err := createParents(ctx, host, args, filepath.Dir(dest), getStringArg(args, "directory_mode", "")); err != nil {
			return fail(err.Error(), err)
		}
	}
	if mode == "" && current.Exists {
		fileMode = current.Mode // as in Ansible: 0600 stays 0600
	}
	args["_dest"] = dest
	if err := installRemoteFile(ctx, host, args, sshClient, dest, sourceData, fileMode, current); err != nil {
		return fail(err.Error(), err)
	}

	result.Changed = true
	result.Success = true
	result.Output["dest"] = dest
	result.Output["size"] = len(sourceData)
	if current.Exists {
		result.Output["msg"] = "file updated"
	} else {
		result.Output["msg"] = "file created"
	}
	return result, nil
}

// contentArg is the text to write. A list or a dictionary is written as JSON, as
// in Ansible.
func contentArg(args map[string]interface{}) (string, bool) {
	switch v := args["content"].(type) {
	case string:
		return v, true
	case []interface{}, map[string]interface{}:
		text, err := expression.JSONText(v)
		return text, err == nil
	}
	return "", false
}

// Validate checks if the provided arguments are valid
func (m *CopyModule) Validate(args map[string]interface{}) error {
	// Must have dest
	dest, ok := args["dest"].(string)
	if !ok || dest == "" {
		return fmt.Errorf("'dest' is required and must be a non-empty string")
	}

	// Must have either src or content
	src, hasSrc := args["src"].(string)
	_, hasContent := contentArg(args)

	if !hasSrc && !hasContent {
		return fmt.Errorf("either 'src' or 'content' must be specified")
	}

	if hasSrc && hasContent {
		return fmt.Errorf("'src' and 'content' are mutually exclusive")
	}

	// If src is provided, check if it exists (locally, unless remote_src is true)
	if hasSrc && src != "" {
		remoteSrc := getBoolArg(args, "remote_src", false)
		if !remoteSrc {
			// Only validate local file existence if remote_src is false
			if _, err := os.Stat(src); os.IsNotExist(err) {
				return fmt.Errorf("source file '%s' does not exist", src)
			}
		}
		// If remote_src is true, the file existence will be validated when reading from remote
	}

	// Validate mode if provided (basic validation)
	if mode, ok := args["mode"].(string); ok && mode != "" {
		// Basic mode validation - should be octal string like "0644"
		if len(mode) < 3 || len(mode) > 4 {
			return fmt.Errorf("invalid mode '%s': mode should be 3-4 digit octal string", mode)
		}
	}

	return nil
}

// copyFile copies a file from src to dst (local only)
func copyFile(src, dst string) error {
	sourceFile, err := os.Open(src) // #nosec G304 -- src is validated by security validator
	if err != nil {
		return err
	}
	defer sourceFile.Close()

	destFile, err := os.Create(dst) // #nosec G304 -- dst is validated by security validator
	if err != nil {
		return err
	}
	defer func() {
		// Best-effort cleanup in case of panic
		_ = destFile.Close()
	}()

	if _, err = io.Copy(destFile, sourceFile); err != nil {
		return err
	}

	// Ensure data is flushed to disk before closing
	if err = destFile.Sync(); err != nil {
		return err
	}

	// Explicitly close and handle any errors
	if err = destFile.Close(); err != nil {
		return err
	}

	// Copy file permissions
	sourceInfo, err := os.Stat(src)
	if err != nil {
		return err
	}

	return os.Chmod(dst, sourceInfo.Mode())
}

// applyOwnership enforces owner/group on dest after a successful copy
func (m *CopyModule) applyOwnership(ctx context.Context, host types.Host, args map[string]interface{}, dest, owner, group string) func(types.TaskResult, error) (types.TaskResult, error) {
	return func(result types.TaskResult, err error) (types.TaskResult, error) {
		if err != nil || !result.Success {
			return result, err
		}
		changed, err := ensureOwnership(ctx, host, args, dest, owner, group)
		if err != nil {
			result.Success = false
			result.Failed = true
			result.Error = err.Error()
			return result, err
		}
		result.Changed = result.Changed || changed
		return result, nil
	}
}
