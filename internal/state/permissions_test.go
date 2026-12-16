package state

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// State archives and compressed state files hold play results and must not
// be readable by other users, like the state files themselves.
func TestStateArchivePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not enforced on Windows")
	}

	archiveDir := filepath.Join(t.TempDir(), "archive")
	mgr := NewRotationManager(&RotationPolicy{ArchiveDir: archiveDir})

	results := []types.PlayResult{{PlayName: "test", Host: "localhost", StartTime: time.Now()}}
	if err := mgr.archiveResults(results, "site.yml"); err != nil {
		t.Fatalf("archiveResults failed: %v", err)
	}

	assertMode(t, archiveDir, 0750)

	entries, err := os.ReadDir(archiveDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one archive file, got %d (err %v)", len(entries), err)
	}
	assertMode(t, filepath.Join(archiveDir, entries[0].Name()), 0600)
}

func TestCompressFilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not enforced on Windows")
	}

	dir := t.TempDir()
	input := filepath.Join(dir, "state.json")
	if err := os.WriteFile(input, []byte(`{"results":[]}`), 0600); err != nil {
		t.Fatal(err)
	}

	output := filepath.Join(dir, "state.json.gz")
	cm := NewCompressionManager(DefaultCompressionConfig())
	if err := cm.CompressFile(input, output); err != nil {
		t.Fatalf("CompressFile failed: %v", err)
	}

	assertMode(t, output, 0600)
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s: mode %o, want %o", filepath.Base(path), got, want)
	}
}

// Backups are copies of the state file, and a restore may have to create it.
func TestStateBackupPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not enforced on Windows")
	}

	stateFile := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(stateFile, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	mgr := &EnhancedManager{stateFile: stateFile}
	if err := mgr.createBackup(); err != nil {
		t.Fatalf("createBackup failed: %v", err)
	}
	backups, err := filepath.Glob(stateFile + ".backup.*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected one backup file, got %d (err %v)", len(backups), err)
	}
	assertMode(t, backups[0], 0600)

	if err := os.Remove(stateFile); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Restore(backups[0]); err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	assertMode(t, stateFile, 0600)
}
