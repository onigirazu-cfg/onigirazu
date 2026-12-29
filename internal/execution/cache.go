package execution

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// ExecutionID generates unique execution IDs
type ExecutionID string

// HostResult stores result for a single host
type HostResult struct {
	Hostname  string    `json:"hostname"`
	Status    string    `json:"status"` // success, failed, skipped, changed
	Error     string    `json:"error,omitempty"`
	ExitCode  int       `json:"exit_code,omitempty"`
	Stderr    string    `json:"stderr,omitempty"`
	Timestamp time.Time `json:"timestamp"`
	Output    string    `json:"output,omitempty"`
}

// TaskResult stores aggregated result for a task
type TaskResult struct {
	Name         string                `json:"name"`
	Total        int                   `json:"total"`
	Success      int                   `json:"success"`
	Failed       int                   `json:"failed"`
	Changed      int                   `json:"changed"`
	Skipped      int                   `json:"skipped"`
	Ignored      int                   `json:"ignored,omitempty"` // failed, handled by ignore_errors or rescue; also in Success
	Duration     time.Duration         `json:"duration"`
	HostResults  map[string]HostResult `json:"host_results"`   // hostname -> result
	ErrorsByType map[string][]string   `json:"errors_by_type"` // error type -> hosts
	StartTime    time.Time             `json:"start_time"`
	EndTime      time.Time             `json:"end_time"`
}

// ExecutionResult stores complete execution data
type ExecutionResult struct {
	ExecutionID  string                 `json:"execution_id"`
	Timestamp    time.Time              `json:"timestamp"`
	PlaybookPath string                 `json:"playbook_path"`
	PlaybookName string                 `json:"playbook_name"`
	TotalHosts   int                    `json:"total_hosts"`
	Tasks        []TaskResult           `json:"tasks"`
	Status       string                 `json:"status"` // success, partial_success, failed
	TotalSuccess int                    `json:"total_success"`
	TotalFailed  int                    `json:"total_failed"`
	TotalChanged int                    `json:"total_changed"`
	TotalSkipped int                    `json:"total_skipped"`
	TotalIgnored int                    `json:"total_ignored,omitempty"`
	Duration     time.Duration          `json:"duration"`
	StartTime    time.Time              `json:"start_time"`
	EndTime      time.Time              `json:"end_time"`
	HostResults  map[string]*HostResult `json:"host_results,omitempty"`
	CacheFile    string                 `json:"-"`
}

// CacheManager handles execution result storage and retrieval
type CacheManager struct {
	cacheDir string
}

// NewCacheManager creates a new cache manager
func NewCacheManager() (*CacheManager, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get home directory: %w", err)
	}

	return NewCacheManagerWithPath(filepath.Join(homeDir, ".onigirazu", "cache", "executions"))
}

// NewCacheManagerWithPath creates a new cache manager with a specific path.
func NewCacheManagerWithPath(cacheDir string) (*CacheManager, error) {
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return nil, fmt.Errorf("failed to create cache directory: %w", err)
	}
	// Best effort for what an earlier version left: the cache may be mounted
	// read-only, and it must still open. New files are 0600 anyway.
	_ = os.Chmod(cacheDir, 0o700) // #nosec G302 -- this is a directory
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && filepath.Ext(entry.Name()) == ".json" {
			_ = os.Chmod(filepath.Join(cacheDir, entry.Name()), 0o600)
		}
	}
	return &CacheManager{cacheDir: cacheDir}, nil
}

// Save persists an execution result to cache
func (cm *CacheManager) Save(result *ExecutionResult) error {
	if result.ExecutionID == "" {
		result.ExecutionID = generateExecutionID()
	}

	filename := filepath.Join(cm.cacheDir, result.ExecutionID+".json")
	result.CacheFile = filename

	// compact: one buffer instead of two for a large run
	data, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("failed to marshal execution result: %w", err)
	}

	if err := cm.writeFile(filename, data); err != nil {
		return fmt.Errorf("failed to write cache file: %w", err)
	}

	// Also update the current record.
	currentFile := filepath.Join(cm.cacheDir, "current.json")
	if err := cm.writeFile(currentFile, data); err != nil {
		// Non-critical error
		fmt.Fprintf(os.Stderr, "Warning: failed to update current.json: %v\n", err)
	}
	cm.prune(keepExecutions)
	return nil
}

func (cm *CacheManager) writeFile(path string, data []byte) error {
	file, err := os.CreateTemp(cm.cacheDir, ".execution-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}

// keepExecutions is how many runs show-execution keeps; older ones are
// removed when a run is saved
const keepExecutions = 50

// prune removes all but the newest keep execution files
func (cm *CacheManager) prune(keep int) {
	entries, err := os.ReadDir(cm.cacheDir)
	if err != nil {
		return
	}
	type run struct {
		path string
		mod  time.Time
	}
	var runs []run
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "current.json" || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		if info, err := entry.Info(); err == nil {
			runs = append(runs, run{filepath.Join(cm.cacheDir, entry.Name()), info.ModTime()})
		}
	}
	if len(runs) <= keep {
		return
	}
	sort.Slice(runs, func(i, j int) bool { return runs[i].mod.After(runs[j].mod) })
	for _, r := range runs[keep:] {
		_ = os.Remove(r.path)
	}
}

// LoadLatest loads the most recent execution result
func (cm *CacheManager) LoadLatest() (*ExecutionResult, error) {
	entries, err := os.ReadDir(cm.cacheDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read cache directory: %w", err)
	}

	if len(entries) == 0 {
		return nil, fmt.Errorf("no cached executions found")
	}

	// Find most recent .json file (excluding current.json)
	var latestFile string
	var latestTime time.Time

	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "current.json" {
			continue
		}

		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}

		info, err := entry.Info()
		if err != nil {
			continue
		}

		if info.ModTime().After(latestTime) {
			latestTime = info.ModTime()
			latestFile = filepath.Join(cm.cacheDir, entry.Name())
		}
	}

	if latestFile == "" {
		return nil, fmt.Errorf("no valid cached executions found")
	}

	return cm.Load(filepath.Base(latestFile))
}

// Load loads a specific execution result by ID (without .json extension)
func (cm *CacheManager) Load(executionID string) (*ExecutionResult, error) {
	// Add .json extension if not present
	if filepath.Ext(executionID) != ".json" {
		executionID = executionID + ".json"
	}

	filename := filepath.Join(cm.cacheDir, executionID)

	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("failed to read cache file: %w", err)
	}

	var result ExecutionResult
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal execution result: %w", err)
	}

	result.CacheFile = filename
	return &result, nil
}

// ListExecutions lists all cached executions
func (cm *CacheManager) ListExecutions(limit int) ([]ExecutionResult, error) {
	entries, err := os.ReadDir(cm.cacheDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read cache directory: %w", err)
	}

	var results []ExecutionResult

	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "current.json" {
			continue
		}

		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}

		result, err := cm.Load(entry.Name())
		if err != nil {
			continue
		}

		results = append(results, *result)
	}

	// Sort by timestamp descending
	sort.Slice(results, func(i, j int) bool {
		return results[i].Timestamp.After(results[j].Timestamp)
	})

	if limit > 0 && len(results) > limit {
		results = results[:limit]
	}

	return results, nil
}

// generateExecutionID creates a unique execution ID
func generateExecutionID() string {
	return fmt.Sprintf("exec-%d", time.Now().UnixNano())
}
