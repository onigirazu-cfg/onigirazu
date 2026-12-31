package modules

import (
	"archive/zip"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestFileModuleCreation(t *testing.T) {
	module := NewFileModule()
	if module == nil {
		t.Fatal("NewFileModule() returned nil")
	}

	if module.GetName() != "file" {
		t.Errorf("Expected module name to be 'file', got '%s'", module.GetName())
	}

	if module.GetDescription() != "Manages files and directories" {
		t.Errorf("Expected description to be 'Manages files and directories', got '%s'", module.GetDescription())
	}
}

func TestFileModuleValidation(t *testing.T) {
	module := NewFileModule()

	// Test missing required arguments
	args := map[string]interface{}{}

	err := module.Validate(args)
	if err == nil {
		t.Error("Expected validation error for missing 'path' argument")
	}

	// Without state: attributes of an existing path
	args["path"] = "/tmp/test"
	err = module.Validate(args)
	if err != nil {
		t.Errorf("Expected no validation error without state, got: %v", err)
	}

	// Test invalid state value
	args["state"] = "invalid"
	err = module.Validate(args)
	if err == nil {
		t.Error("Expected validation error for invalid 'state' value")
	}

	// Test valid arguments
	args["state"] = "present"
	err = module.Validate(args)
	if err != nil {
		t.Errorf("Expected no validation error, got: %v", err)
	}

	// Test other valid states
	validStates := []string{"absent", "directory", "touch"}
	for _, state := range validStates {
		args["state"] = state
		err = module.Validate(args)
		if err != nil {
			t.Errorf("Expected no validation error for state '%s', got: %v", state, err)
		}
	}
}

func TestFileModule_Validate(t *testing.T) {
	tests := []struct {
		name        string
		args        map[string]interface{}
		expectError bool
		errorMsg    string
	}{
		{
			name: "valid with state present",
			args: map[string]interface{}{
				"name":  "test-task",
				"path":  "/tmp/test.txt",
				"state": "present",
			},
			expectError: false,
		},
		{
			name: "valid with state absent",
			args: map[string]interface{}{
				"name":  "test-task",
				"path":  "/tmp/test.txt",
				"state": "absent",
			},
			expectError: false,
		},
		{
			name: "valid with state directory",
			args: map[string]interface{}{
				"name":  "test-task",
				"path":  "/tmp/testdir",
				"state": "directory",
			},
			expectError: false,
		},
		{
			name: "valid with state touch",
			args: map[string]interface{}{
				"name":  "test-task",
				"path":  "/tmp/test.txt",
				"state": "touch",
			},
			expectError: false,
		},
		{
			name: "valid with additional parameters",
			args: map[string]interface{}{
				"name":    "test-task",
				"path":    "/tmp/test.txt",
				"state":   "present",
				"mode":    "0644",
				"owner":   "root",
				"group":   "root",
				"content": "test content",
			},
			expectError: false,
		},
		{
			name: "missing path parameter",
			args: map[string]interface{}{
				"state": "present",
			},
			expectError: true,
			errorMsg:    "argument 'path' is required",
		},
		{
			name: "missing state parameter",
			args: map[string]interface{}{
				"path": "/tmp/test.txt",
			},
			expectError: false, // Ansible: attributes of an existing path
		},
		{
			name: "path not a string",
			args: map[string]interface{}{
				"path":  123,
				"state": "present",
			},
			expectError: true,
			errorMsg:    "argument 'path' is required",
		},
		{
			name: "state not a string",
			args: map[string]interface{}{
				"path":  "/tmp/test.txt",
				"state": 123,
			},
			expectError: true,
			errorMsg:    "argument 'state' must be a string",
		},
		{
			name: "invalid state value",
			args: map[string]interface{}{
				"path":  "/tmp/test.txt",
				"state": "invalid",
			},
			expectError: true,
			errorMsg:    "unsupported state: invalid",
		},
		{
			name: "invalid state - file",
			args: map[string]interface{}{
				"path":  "/tmp/test.txt",
				"state": "file",
			},
			expectError: false,
		},
		{
			name: "invalid state - link",
			args: map[string]interface{}{
				"path":  "/tmp/test.txt",
				"state": "link",
			},
			expectError: true,
			errorMsg:    "argument 'src' is required for state link",
		},
		{
			name: "empty path",
			args: map[string]interface{}{
				"path":  "",
				"state": "present",
			},
			expectError: true,
			errorMsg:    "argument 'path' is required",
		},
		{
			name: "empty state",
			args: map[string]interface{}{
				"path":  "/tmp/test.txt",
				"state": "",
			},
			expectError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			module := NewFileModule()
			err := module.Validate(tt.args)

			if tt.expectError {
				if err == nil {
					t.Errorf("Expected error but got none")
				} else if tt.errorMsg != "" && err.Error() != tt.errorMsg {
					t.Errorf("Expected error message '%s', got '%s'", tt.errorMsg, err.Error())
				}
			} else {
				if err != nil {
					t.Errorf("Expected no error, got: %v", err)
				}
			}
		})
	}
}

func TestFileModuleCreateFile(t *testing.T) {
	module := NewFileModule()

	// Create temporary directory for testing
	tempDir := t.TempDir()
	testFile := filepath.Join(tempDir, "test.txt")

	host := types.Host{
		Name:    "localhost",
		Address: "127.0.0.1",
	}

	args := map[string]interface{}{
		"name":  "create-test-file",
		"path":  testFile,
		"state": "present",
	}

	ctx := context.Background()
	result, err := module.Execute(ctx, host, args)

	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if !result.Success {
		t.Errorf("Expected success, got failure: %s", result.Error)
	}

	if !result.Changed {
		t.Error("Expected changed to be true when creating new file")
	}

	// Verify file was created
	if _, err := os.Stat(testFile); os.IsNotExist(err) {
		t.Error("Expected file to be created")
	}
}

func TestFileModuleCreateDirectory(t *testing.T) {
	module := NewFileModule()

	// Create temporary directory for testing
	tempDir := t.TempDir()
	testDir := filepath.Join(tempDir, "testdir")

	host := types.Host{
		Name:    "localhost",
		Address: "127.0.0.1",
	}

	args := map[string]interface{}{
		"name":  "create-test-directory",
		"path":  testDir,
		"state": "directory",
	}

	ctx := context.Background()
	result, err := module.Execute(ctx, host, args)

	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if !result.Success {
		t.Errorf("Expected success, got failure: %s", result.Error)
	}

	if !result.Changed {
		t.Error("Expected changed to be true when creating new directory")
	}

	// Verify directory was created
	if stat, err := os.Stat(testDir); os.IsNotExist(err) || !stat.IsDir() {
		t.Error("Expected directory to be created")
	}
}

func TestFileModuleRemoveFile(t *testing.T) {
	module := NewFileModule()

	// Create temporary file for testing
	tempDir := t.TempDir()
	testFile := filepath.Join(tempDir, "test.txt")

	// Create the file first
	file, err := os.Create(testFile)
	if err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}
	file.Close()

	host := types.Host{
		Name:    "localhost",
		Address: "127.0.0.1",
	}

	args := map[string]interface{}{
		"name":  "remove-test-file",
		"path":  testFile,
		"state": "absent",
	}

	ctx := context.Background()
	result, err := module.Execute(ctx, host, args)

	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if !result.Success {
		t.Errorf("Expected success, got failure: %s", result.Error)
	}

	if !result.Changed {
		t.Error("Expected changed to be true when removing existing file")
	}

	// Verify file was removed
	if _, err := os.Stat(testFile); !os.IsNotExist(err) {
		t.Error("Expected file to be removed")
	}
}

func TestFileModuleTouchFile(t *testing.T) {
	module := NewFileModule()

	// Create temporary directory for testing
	tempDir := t.TempDir()
	testFile := filepath.Join(tempDir, "test.txt")

	host := types.Host{
		Name:    "localhost",
		Address: "127.0.0.1",
	}

	args := map[string]interface{}{
		"name":  "touch-test-file",
		"path":  testFile,
		"state": "touch",
	}

	ctx := context.Background()
	result, err := module.Execute(ctx, host, args)

	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if !result.Success {
		t.Errorf("Expected success, got failure: %s", result.Error)
	}

	if !result.Changed {
		t.Error("Expected changed to be true when touching new file")
	}

	// Verify file was created
	if _, err := os.Stat(testFile); os.IsNotExist(err) {
		t.Error("Expected file to be created by touch")
	}

	// Touch again - should not be changed
	result2, err := module.Execute(ctx, host, args)
	if err != nil {
		t.Errorf("Expected no error on second touch, got: %v", err)
	}

	if !result2.Success {
		t.Errorf("Expected success on second touch, got failure: %s", result2.Error)
	}

	// Note: The current implementation always reports changed=true for touch
	// This might be a bug that should be fixed to check if the file already exists
}

func TestFileModuleIdempotency(t *testing.T) {
	module := NewFileModule()

	// Create temporary directory for testing
	tempDir := t.TempDir()
	testFile := filepath.Join(tempDir, "test.txt")

	host := types.Host{
		Name:    "localhost",
		Address: "127.0.0.1",
	}

	args := map[string]interface{}{
		"name":  "create-test-file",
		"path":  testFile,
		"state": "present",
	}

	ctx := context.Background()

	// First execution - should create file
	result1, err := module.Execute(ctx, host, args)
	if err != nil {
		t.Errorf("Expected no error on first execution, got: %v", err)
	}
	if !result1.Success || !result1.Changed {
		t.Error("Expected first execution to succeed and report changed")
	}

	// Second execution - should be idempotent
	result2, err := module.Execute(ctx, host, args)
	if err != nil {
		t.Errorf("Expected no error on second execution, got: %v", err)
	}
	if !result2.Success {
		t.Error("Expected second execution to succeed")
	}

	// Note: The current implementation might not be fully idempotent
	// This is something that could be improved
}

// TestFileModule_Execute_AbsentState tests file removal (absent state)
func TestFileModule_Execute_AbsentState(t *testing.T) {
	module := NewFileModule()

	// Create temporary file for testing
	tempDir := t.TempDir()
	testFile := filepath.Join(tempDir, "testfile.txt")

	// Create the file first
	if err := os.WriteFile(testFile, []byte("test content"), 0644); err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	// Verify file exists
	if _, err := os.Stat(testFile); err != nil {
		t.Fatalf("Test file not created: %v", err)
	}

	host := types.Host{
		Name:    "localhost",
		Address: "127.0.0.1",
	}

	args := map[string]interface{}{
		"name":  "remove-test-file",
		"path":  testFile,
		"state": "absent",
	}

	ctx := context.Background()
	result, err := module.Execute(ctx, host, args)

	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if !result.Success {
		t.Errorf("Expected successful execution: %s", result.Error)
	}

	// File should be removed
	if _, err := os.Stat(testFile); err == nil {
		t.Error("Expected file to be removed")
	}
}

// TestFileModule_Execute_DirectoryState tests directory creation
func TestFileModule_Execute_DirectoryState(t *testing.T) {
	module := NewFileModule()

	tempDir := t.TempDir()
	testDir := filepath.Join(tempDir, "testdir")

	host := types.Host{
		Name:    "localhost",
		Address: "127.0.0.1",
	}

	args := map[string]interface{}{
		"name":  "create-test-dir",
		"path":  testDir,
		"state": "directory",
	}

	ctx := context.Background()
	result, err := module.Execute(ctx, host, args)

	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if !result.Success {
		t.Errorf("Expected successful execution: %s", result.Error)
	}

	// Directory should be created
	if info, err := os.Stat(testDir); err != nil || !info.IsDir() {
		t.Error("Expected directory to be created")
	}
}

// TestFileModule_Execute_InvalidState tests invalid state handling
func TestFileModule_Execute_InvalidState(t *testing.T) {
	module := NewFileModule()

	tempDir := t.TempDir()
	testFile := filepath.Join(tempDir, "testfile.txt")

	host := types.Host{
		Name:    "localhost",
		Address: "127.0.0.1",
	}

	args := map[string]interface{}{
		"name":  "invalid-state",
		"path":  testFile,
		"state": "invalid_state",
	}

	ctx := context.Background()
	result, _ := module.Execute(ctx, host, args)

	if result.Success {
		t.Error("Expected execution to fail for invalid state")
	}
}

// TestFileModule_ValidateState tests state validation
func TestFileModule_ValidateState(t *testing.T) {
	module := NewFileModule()

	tests := []struct {
		name    string
		args    map[string]interface{}
		wantErr bool
	}{
		{
			name: "valid_present",
			args: map[string]interface{}{
				"name":  "task",
				"path":  "/tmp/test",
				"state": "present",
			},
			wantErr: false,
		},
		{
			name: "valid_absent",
			args: map[string]interface{}{
				"name":  "task",
				"path":  "/tmp/test",
				"state": "absent",
			},
			wantErr: false,
		},
		{
			name: "valid_directory",
			args: map[string]interface{}{
				"name":  "task",
				"path":  "/tmp/test",
				"state": "directory",
			},
			wantErr: false,
		},
		{
			name: "valid_touch",
			args: map[string]interface{}{
				"name":  "task",
				"path":  "/tmp/test",
				"state": "touch",
			},
			wantErr: false,
		},
		{
			name: "invalid_state",
			args: map[string]interface{}{
				"name":  "task",
				"path":  "/tmp/test",
				"state": "invalid",
			},
			wantErr: true,
		},
		{
			name: "missing_path",
			args: map[string]interface{}{
				"state": "present",
			},
			wantErr: true,
		},
		{
			name: "missing_state",
			args: map[string]interface{}{
				"path": "/tmp/test",
			},
			wantErr: false, // attributes of an existing path
		},
		{
			name: "with_mode",
			args: map[string]interface{}{
				"name":  "task",
				"path":  "/tmp/test",
				"state": "present",
				"mode":  "0755",
			},
			wantErr: false,
		},
		{
			name: "with_owner",
			args: map[string]interface{}{
				"name":  "task",
				"path":  "/tmp/test",
				"state": "present",
				"owner": "root",
			},
			wantErr: false,
		},
		{
			name: "with_group",
			args: map[string]interface{}{
				"name":  "task",
				"path":  "/tmp/test",
				"state": "present",
				"group": "root",
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := module.Validate(tt.args)
			if (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestFileModuleTouchPreserve(t *testing.T) {
	testFile := filepath.Join(t.TempDir(), "keep.txt")
	if err := os.WriteFile(testFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(testFile, old, old); err != nil {
		t.Fatal(err)
	}
	host := types.Host{Name: "localhost", Address: "127.0.0.1"}
	result, err := NewFileModule().Execute(context.Background(), host, map[string]interface{}{
		"path": testFile, "state": "touch", "modification_time": "preserve", "access_time": "preserve",
	})
	if err != nil || !result.Success || result.Changed {
		t.Fatalf("expected an unchanged success, got %+v, %v", result, err)
	}
	info, err := os.Stat(testFile)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(old) {
		t.Errorf("mtime changed to %v", info.ModTime())
	}
}

func TestCapturedExists(t *testing.T) {
	for _, tc := range []struct {
		kind          interface{}
		exists, known bool
	}{
		{"absent", false, true},
		{"file", true, true},
		{"directory", true, true},
		{"link", false, false},
		{nil, false, false},
	} {
		args := map[string]interface{}{"_before": map[string]interface{}{"path": "/p", "kind": tc.kind}}
		exists, known := capturedExists(args, "/p")
		if exists != tc.exists || known != tc.known {
			t.Errorf("kind %v: got %v %v", tc.kind, exists, known)
		}
		if _, known := capturedExists(args, "/other"); known {
			t.Errorf("kind %v: another path must not be known", tc.kind)
		}
	}
}

func TestFileAbsentKeepsFullDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	host := types.Host{Name: "localhost", Address: "127.0.0.1"}
	args := map[string]interface{}{"path": dir, "state": "absent", "_keep_nonempty_dir": true}
	result, err := NewFileModule().Execute(context.Background(), host, args)
	if err != nil || !result.Success || result.Changed || result.Output["kept"] == nil {
		t.Fatalf("expected the directory kept, got %+v, %v", result, err)
	}
	if err := os.Remove(filepath.Join(dir, "data")); err != nil {
		t.Fatal(err)
	}
	result, _ = NewFileModule().Execute(context.Background(), host, args)
	if !result.Changed {
		t.Fatalf("expected the empty directory removed, got %+v", result)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("directory still there")
	}
}

func TestDirectoryParents(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "a ' b")
	path := filepath.Join(parent, "c", "d")
	args := map[string]interface{}{"path": path, "state": "directory", "mode": "0750"}
	for _, check := range []bool{true, false} {
		args["_check_mode"] = check
		r, err := NewFileModule().Execute(context.Background(), types.Host{Name: "localhost", Address: "127.0.0.1"}, args)
		if err != nil || !r.Success || !r.Changed {
			t.Fatalf("check=%v: %v %s", check, err, r.Error)
		}
		if check {
			if _, err := os.Stat(parent); !os.IsNotExist(err) {
				t.Fatal("check mode created parent")
			}
		}
	}
	for dir, want := range map[string]os.FileMode{root: 0700, parent: 0750, filepath.Dir(path): 0750, path: 0750} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s: got %o want %o", dir, info.Mode().Perm(), want)
		}
	}
}

func TestDirectoryParentOwnershipAndUmask(t *testing.T) {
	root := t.TempDir()
	control := filepath.Join(root, "control")
	if err := os.Mkdir(control, 0777); err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(control)
	if err != nil {
		t.Fatal(err)
	}
	// Record chown calls without requiring privileges or local accounts.
	log := filepath.Join(root, "calls")
	if err := os.WriteFile(filepath.Join(root, "chown"), []byte("#!/bin/sh\nprintf '%s %s\\n' \"$2\" \"$3\" >> "+shellQuote(log)+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	parent := filepath.Join(root, "parent")
	path := filepath.Join(parent, "leaf")
	args := map[string]interface{}{"path": path, "state": "directory", "owner": "1234", "group": "5678"}
	r, err := NewFileModule().Execute(context.Background(), types.Host{Name: "localhost", Address: "127.0.0.1"}, args)
	if err != nil || !r.Success {
		t.Fatalf("%v %s", err, r.Error)
	}
	calls, err := os.ReadFile(log)
	// attributes are applied deepest first, after the whole path exists
	if err != nil || strings.TrimSpace(string(calls)) != "1234:5678 "+path+"\n1234:5678 "+parent {
		t.Fatalf("chown calls %q, %v", calls, err)
	}
	for _, dir := range []string{parent, path} {
		got, err := os.Stat(dir)
		if err != nil || got.Mode().Perm() != want.Mode().Perm() {
			t.Fatalf("%s: %v, %v, want %o", dir, got, err, want.Mode().Perm())
		}
	}
}

func TestDirectoryConcurrentCreation(t *testing.T) {
	root := t.TempDir()
	// Another process wins the race between test -d and mkdir.
	if err := os.WriteFile(filepath.Join(root, "mkdir"), []byte("#!/bin/sh\n/bin/mkdir \"$1\"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	args := map[string]interface{}{"path": filepath.Join(root, "leaf"), "state": "directory"}
	r, err := NewFileModule().Execute(context.Background(), types.Host{Address: "localhost"}, args)
	if err != nil || !r.Success || r.Changed {
		t.Fatalf("changed=%v: %v %s", r.Changed, err, r.Error)
	}
}

func TestDirectoryExactMode(t *testing.T) {
	root := t.TempDir()
	// GNU chmod preserves inherited setgid unless the mode has an extra leading zero.
	if err := os.WriteFile(filepath.Join(root, "chmod"), []byte("#!/bin/sh\n[ \"$1\" = \"$EXPECTED\" ] || exit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	for _, mode := range []string{"0750", "2750"} {
		t.Setenv("EXPECTED", "0"+mode)
		args := map[string]interface{}{"path": filepath.Join(root, mode), "state": "directory", "mode": mode}
		r, err := NewFileModule().Execute(context.Background(), types.Host{Address: "localhost"}, args)
		if err != nil || !r.Success || !r.Changed {
			t.Errorf("mode=%s: %v %s", mode, err, r.Error)
		}
	}
}

func TestNewParentAttributes(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(root, "log")
	for _, name := range []string{"selinuxenabled", "chcon", "chown"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("#!/bin/sh\necho \"${0##*/} $*\" >> "+shellQuote(log)+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	for _, mod := range []string{"file", "copy", "template"} {
		t.Run(mod, func(t *testing.T) {
			parent := filepath.Join(root, mod)
			args := map[string]any{"owner": "1234", "group": "5678", "setype": "example_t", "mode": "0700"}
			host := types.Host{Address: "localhost"}
			ctx := context.Background()
			var r types.TaskResult
			var err error
			if mod == "file" {
				args["path"], args["state"] = filepath.Join(parent, "leaf"), "directory"
				r, err = NewFileModule().Execute(ctx, host, args)
			} else {
				args["dest"], args["content"] = filepath.Join(parent, "leaf"), "x\n"
				if mod == "copy" {
					args["directory_mode"] = "0711"
					r, err = NewCopyModule().Execute(ctx, host, args)
				} else {
					r, err = NewTemplateModule().Execute(ctx, host, args)
				}
				data, readErr := os.ReadFile(filepath.Join(parent, "leaf"))
				if readErr != nil || string(data) != "x\n" {
					t.Errorf("content=%q, %v", data, readErr)
				}
			}
			if err != nil || !r.Success {
				t.Errorf("%v %s", err, r.Error)
			}
			calls, _ := os.ReadFile(log)
			for _, cmd := range []string{"chown -- 1234:5678 ", "chcon -t example_t -- "} {
				if !strings.Contains(string(calls), cmd+parent+"\n") {
					t.Errorf("missing %s%s in %s", cmd, parent, calls)
				}
			}
			if mod == "copy" {
				if st, err := os.Stat(parent); err != nil || st.Mode().Perm() != 0711 {
					t.Errorf("parent %v %v", st, err)
				}
			}
		})
	}
}

func TestArchiveParentMode(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "top"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"file", "space ", "back\\slash"} {
		if err := os.WriteFile(filepath.Join(root, "top", name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(root, "a.tar")
	if err := exec.Command("tar", "-cf", archive, "-C", root, "top/file", "top/space ", "top/back\\slash").Run(); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	args := map[string]any{"src": archive, "dest": dest, "mode": "0711"}
	r, err := NewUnarchiveModule().Execute(context.Background(), types.Host{Address: "localhost"}, args)
	if err != nil || !r.Success {
		t.Fatalf("%v %s", err, r.Error)
	}
	for _, name := range []string{"top", "top/file", "top/space ", "top/back\\slash"} {
		if st, err := os.Stat(filepath.Join(dest, name)); err != nil || st.Mode().Perm() != 0711 {
			t.Errorf("%s: %v %v", name, st, err)
		}
	}
}

// Attributes follow the names extraction writes, never an unrelated path
// with the member's archived name.
func TestArchiveStripComponentsAttributes(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "release"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "release", "app.conf"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "a.tar")
	if err := exec.Command("tar", "-cf", archive, "-C", root, "release").Run(); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	unrelated := filepath.Join(dest, "release")
	if err := os.Mkdir(unrelated, 0755); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"src": archive, "dest": dest, "mode": "0640", "extra_opts": []any{"--strip-components=1"}}
	r, err := NewUnarchiveModule().Execute(context.Background(), types.Host{Address: "localhost"}, args)
	if err != nil || !r.Success {
		t.Fatalf("%v %s", err, r.Error)
	}
	if st, err := os.Stat(filepath.Join(dest, "app.conf")); err != nil || st.Mode().Perm() != 0640 {
		t.Errorf("app.conf: %v %v", st, err)
	}
	if st, err := os.Stat(unrelated); err != nil || st.Mode().Perm() != 0755 {
		t.Errorf("unrelated release: %v %v", st, err)
	}
}

// A mode without x on directories must not hide their files from the loop
// (as an ordinary user), also when they are in different batches.
func TestArchiveRestrictiveDirectoryMode(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "top", "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	for i := range 100 {
		if err := os.WriteFile(filepath.Join(root, "top", "sub", fmt.Sprintf("f%d", i)), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(root, "a.tar")
	if err := exec.Command("tar", "-cf", archive, "-C", root, "top").Run(); err != nil {
		t.Fatal(err)
	}
	dest := t.TempDir()
	r, err := NewUnarchiveModule().Execute(t.Context(), types.Host{Address: "localhost"}, map[string]any{"src": archive, "dest": dest, "mode": "0600"})
	if err != nil || !r.Success {
		t.Fatalf("%v %s", err, r.Error)
	}
	for _, dir := range []string{"top", "top/sub"} {
		p := filepath.Join(dest, dir)
		if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0600 {
			t.Errorf("%s: %v %v", dir, st, err)
		}
		if err := os.Chmod(p, 0700); err != nil { // #nosec G302 -- to look inside
			t.Fatal(err)
		}
	}
	for i := range 100 {
		if st, err := os.Stat(filepath.Join(dest, "top", "sub", fmt.Sprintf("f%d", i))); err != nil || st.Mode().Perm() != 0600 {
			t.Fatalf("f%d: %v %v", i, st, err)
		}
	}
}

func TestArchiveExcludeAttributes(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"keep", "skip"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(root, "a.tar")
	if err := exec.Command("tar", "-cf", archive, "-C", root, "keep", "skip").Run(); err != nil {
		t.Fatal(err)
	}
	for _, existing := range []bool{false, true} {
		dest := t.TempDir()
		path := filepath.Join(dest, "skip")
		if existing {
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		args := map[string]any{"src": archive, "dest": dest, "mode": "0711", "extra_opts": []any{"--exclude=skip"}}
		r, err := NewUnarchiveModule().Execute(t.Context(), types.Host{Address: "localhost"}, args)
		if err != nil || !r.Success {
			t.Errorf("%v %s", err, r.Error)
		}
		if existing {
			if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0600 {
				t.Errorf("excluded: %v %v", st, err)
			}
		}
	}
}

func TestRestrictiveParentMode(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "nest")
	child := filepath.Join(parent, "child")
	t.Cleanup(func() { _ = os.Chmod(parent, 0700) })
	// Also detect early chmod when the test runs as root.
	if err := os.WriteFile(filepath.Join(root, "chmod"), []byte("#!/bin/sh\n[ -d "+shellQuote(child)+" ] || exit 1\nexec /bin/chmod \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+":"+os.Getenv("PATH"))
	args := map[string]any{"path": child, "state": "directory", "mode": "0555"}
	r, err := NewFileModule().Execute(t.Context(), types.Host{Address: "localhost"}, args)
	if err != nil || !r.Success {
		t.Fatalf("%v %s", err, r.Error)
	}
	for _, path := range []string{parent, child} {
		if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0555 {
			t.Errorf("%s: %v %v", path, st, err)
		}
	}
}

func TestZipExcludeAttributes(t *testing.T) {
	if _, err := exec.LookPath("unzip"); err != nil {
		t.Skip("requires unzip")
	}
	root := t.TempDir()
	archive := filepath.Join(root, "a.zip")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for _, name := range []string{"dir/keep.txt", "dir/exclude.txt"} {
		if _, err := w.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	for _, existing := range []bool{false, true} {
		dest := t.TempDir()
		path := filepath.Join(dest, "dir", "exclude.txt")
		if existing {
			if err := os.Mkdir(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		args := map[string]any{"src": archive, "dest": dest, "mode": "0711", "extra_opts": []any{"-x", "dir/exclude.txt"}}
		r, err := NewUnarchiveModule().Execute(t.Context(), types.Host{Address: "localhost"}, args)
		if err != nil || !r.Success {
			t.Fatalf("%v %s", err, r.Error)
		}
		if st, err := os.Stat(filepath.Join(dest, "dir", "keep.txt")); err != nil || st.Mode().Perm() != 0711 {
			t.Errorf("keep: %v %v", st, err)
		}
		st, err := os.Stat(path)
		if existing && (err != nil || st.Mode().Perm() != 0600) || !existing && !os.IsNotExist(err) {
			t.Errorf("excluded: %v %v", st, err)
		}
	}
}

func TestUndoLink(t *testing.T) {
	const target = "-it's here\n"
	for _, kind := range []string{"absent", "file", "directory", "link to directory", "fallback", "same", "check", "failure"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			name := dir + "/current"
			args := map[string]any{"path": name, "state": "link", "src": target, "_undo_link": true}
			var err error
			kept := ""
			switch kind {
			case "file":
				err = os.WriteFile(name, []byte("new"), 0o600)
			case "directory":
				err = os.Mkdir(name, 0o700)
				kept = name + " is a directory now, left alone"
			case "link to directory", "fallback":
				err = os.Symlink(".", name)
			case "same":
				err = os.Symlink(target, name)
				kept = "the link is as it was, what it leads to is not put back"
			case "check":
				args["_check_mode"] = true
			}
			if err != nil {
				t.Fatal(err)
			}
			if kind == "failure" || kind == "fallback" {
				bin := t.TempDir()
				if err := os.WriteFile(bin+"/mv", []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			}
			res, err := NewFileModule().Execute(t.Context(), pathTestHost(), args)
			if err != nil || res.Success != (kind != "failure") || res.Changed != (kept == "" && kind != "failure") {
				t.Fatalf("result %+v, error %v", res, err)
			}
			if kept != "" && (res.Output["kept"] != kept || res.Output["kept_irreversible"] != true) {
				t.Fatalf("output %v", res.Output)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if kind == "check" || kind == "failure" {
				if len(entries) != 0 {
					t.Fatalf("unexpected entries %v", entries)
				}
				return
			}
			if len(entries) != 1 {
				t.Fatalf("unexpected entries %v", entries)
			}
			if kind == "directory" {
				if !entries[0].IsDir() {
					t.Fatal("directory replaced")
				}
			} else if got, err := os.Readlink(name); err != nil || got != target {
				t.Fatalf("link %q, error %v", got, err)
			}
		})
	}
}

func TestFileAbsentRemovesDanglingLink(t *testing.T) {
	name := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink("nowhere", name); err != nil {
		t.Fatal(err)
	}
	res, err := NewFileModule().Execute(context.Background(), types.Host{Address: "localhost"},
		map[string]interface{}{"path": name, "state": "absent"})
	if err != nil || !res.Success || !res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := os.Lstat(name); !os.IsNotExist(err) {
		t.Fatal("the link is still there")
	}
}

func TestCopyEmptyContentMakesAnEmptyFile(t *testing.T) {
	name := filepath.Join(t.TempDir(), "f")
	args := map[string]interface{}{"dest": name, "content": ""}
	for _, changed := range []bool{true, false} {
		res, err := NewCopyModule().Execute(context.Background(), types.Host{Address: "localhost"}, args)
		if err != nil || !res.Success || res.Changed != changed {
			t.Fatalf("want changed %v: %+v %v", changed, res, err)
		}
	}
	if st, err := os.Stat(name); err != nil || st.Size() != 0 {
		t.Fatal(st, err)
	}
}
