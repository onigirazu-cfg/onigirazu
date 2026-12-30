package cache

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// FactSource identifies the endpoint behind an inventory name.
type FactSource struct {
	Connection string  `json:"connection"`
	Address    string  `json:"address"`
	Port       int     `json:"port"`
	Port22     bool    `json:"port_22,omitempty"` // 22 was asked for, SSH config does not replace it
	User       *string `json:"user,omitempty"`    // nil in caches written before the login was recorded
}

// SystemFacts represents cached system facts for a host
type SystemFacts struct {
	Source *FactSource `json:"source,omitempty"`

	// Operating System
	OSFamily      string `json:"os_family"`
	Distribution  string `json:"distribution"`
	OSVersion     string `json:"os_version"`
	Architecture  string `json:"architecture"`
	Kernel        string `json:"kernel"`
	KernelVersion string `json:"kernel_version"`

	// Hardware
	Hostname    string `json:"hostname"`
	CPUCores    int    `json:"cpu_cores"`
	MemoryTotal string `json:"memory_total"`
	MemTotalMB  int    `json:"memtotal_mb"`
	OSCodename  string `json:"os_codename"`

	// Virtualization, with Ansible's values: docker, kvm, VMware, ... or NA
	VirtualizationType string `json:"virtualization_type"`
	VirtualizationRole string `json:"virtualization_role"`

	// Local facts (ansible_local): /etc/ansible/facts.d/*.fact by name
	Local map[string]interface{} `json:"local"`

	// Network
	FQDN        string `json:"fqdn"`
	DefaultIPv4 string `json:"default_ipv4"`

	// User and Environment
	Username string `json:"username"`
	HomeDir  string `json:"home_dir"`
	Path     string `json:"path"`

	// Timestamps
	CachedAt  time.Time `json:"cached_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// FactsCacheEntry represents a cached facts entry
type FactsCacheEntry struct {
	Facts     *SystemFacts
	ExpiresAt time.Time
}

// FactsCache provides thread-safe caching for system facts
type FactsCache struct {
	mu      sync.RWMutex
	entries map[string]*FactsCacheEntry // key: hostname
	ttl     time.Duration
	enabled bool
	// dir, when set, keeps every entry as <dir>/<host>.json across runs
	// (Ansible's jsonfile fact caching)
	dir string

	// Statistics
	// hits and misses change under the read lock: atomic
	hits   atomic.Uint64
	misses atomic.Uint64
}

// FactsCacheStats contains cache statistics
type FactsCacheStats struct {
	Hits    uint64
	Misses  uint64
	Entries int
	HitRate float64
	Enabled bool
}

var (
	globalFactsCache     *FactsCache
	globalFactsCacheOnce sync.Once
)

// NewFactsCache creates a new facts cache
func NewFactsCache(ttl time.Duration) *FactsCache {
	if ttl == 0 {
		ttl = 10 * time.Minute // Default: 10 minutes (facts change rarely)
	}

	fc := &FactsCache{
		entries: make(map[string]*FactsCacheEntry),
		ttl:     ttl,
		enabled: true,
	}

	// Start cleanup goroutine
	go fc.cleanupLoop()

	return fc
}

// GetGlobalFactsCache returns the global facts cache singleton
func GetGlobalFactsCache() *FactsCache {
	globalFactsCacheOnce.Do(func() {
		globalFactsCache = NewFactsCache(10 * time.Minute)
	})
	return globalFactsCache
}

// Get retrieves cached facts for a host
func (fc *FactsCache) Get(hostname string) (*SystemFacts, bool) {
	if !fc.enabled {
		return nil, false
	}

	fc.mu.RLock()
	defer fc.mu.RUnlock()

	entry, exists := fc.entries[hostname]
	if !exists || time.Now().After(entry.ExpiresAt) {
		if disk := fc.load(hostname); disk != nil {
			fc.hits.Add(1)
			return disk.Facts, true
		}
		fc.misses.Add(1)
		return nil, false
	}

	fc.hits.Add(1)
	return entry.Facts, true
}

// UseDir keeps the entries on disk too; "" turns it off
func (fc *FactsCache) UseDir(dir string) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.dir = dir
}

func (fc *FactsCache) file(hostname string) string {
	return filepath.Join(fc.dir, strings.NewReplacer("/", "_", "\\", "_", ":", "_").Replace(hostname)+".json")
}

// load reads a host's entry from disk when it is there and not expired;
// the caller holds at least the read lock
func (fc *FactsCache) load(hostname string) *FactsCacheEntry {
	if fc.dir == "" {
		return nil
	}
	data, err := os.ReadFile(fc.file(hostname)) // #nosec G304 -- our own cache directory
	if err != nil {
		return nil
	}
	var entry FactsCacheEntry
	if json.Unmarshal(data, &entry) != nil || entry.Facts == nil || time.Now().After(entry.ExpiresAt) {
		return nil
	}
	return &entry
}

// Flush forgets every entry, on disk too
func (fc *FactsCache) Flush() {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.entries = make(map[string]*FactsCacheEntry)
	if fc.dir != "" {
		files, _ := filepath.Glob(filepath.Join(fc.dir, "*.json"))
		for _, f := range files {
			_ = os.Remove(f)
		}
	}
}

// Set stores facts for a host
func (fc *FactsCache) Set(hostname string, facts *SystemFacts) {
	if !fc.enabled {
		return
	}

	fc.mu.Lock()
	defer fc.mu.Unlock()

	now := time.Now()
	expiresAt := now.Add(fc.ttl)

	// Update facts timestamps
	facts.CachedAt = now
	facts.ExpiresAt = expiresAt

	entry := &FactsCacheEntry{Facts: facts, ExpiresAt: expiresAt}
	fc.entries[hostname] = entry
	if fc.dir != "" {
		if err := os.MkdirAll(fc.dir, 0o700); err == nil {
			if data, err := json.Marshal(entry); err == nil {
				_ = os.WriteFile(fc.file(hostname), data, 0o600)
			}
		}
	}
}

// Invalidate removes cached facts for a specific host
func (fc *FactsCache) Invalidate(hostname string) {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	delete(fc.entries, hostname)
}

// Clear removes all cached facts
func (fc *FactsCache) Clear() {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	fc.entries = make(map[string]*FactsCacheEntry)
	fc.hits.Store(0)
	fc.misses.Store(0)
}

// GetStats returns cache statistics
func (fc *FactsCache) GetStats() FactsCacheStats {
	fc.mu.RLock()
	defer fc.mu.RUnlock()

	hits, misses := fc.hits.Load(), fc.misses.Load()
	total := hits + misses
	hitRate := 0.0
	if total > 0 {
		hitRate = float64(hits) / float64(total) * 100.0
	}

	return FactsCacheStats{
		Hits:    hits,
		Misses:  misses,
		Entries: len(fc.entries),
		HitRate: hitRate,
		Enabled: fc.enabled,
	}
}

// Enable enables the cache
func (fc *FactsCache) Enable() {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.enabled = true
}

// Disable disables the cache
func (fc *FactsCache) Disable() {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.enabled = false
}

// IsEnabled returns whether the cache is enabled
func (fc *FactsCache) IsEnabled() bool {
	fc.mu.RLock()
	defer fc.mu.RUnlock()
	return fc.enabled
}

// cleanupLoop periodically removes expired entries
func (fc *FactsCache) cleanupLoop() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		fc.cleanup()
	}
}

// cleanup removes expired entries
func (fc *FactsCache) cleanup() {
	fc.mu.Lock()
	defer fc.mu.Unlock()

	now := time.Now()
	for hostname, entry := range fc.entries {
		if now.After(entry.ExpiresAt) {
			delete(fc.entries, hostname)
		}
	}
}

// GetTTL returns the cache TTL
func (fc *FactsCache) GetTTL() time.Duration {
	fc.mu.RLock()
	defer fc.mu.RUnlock()
	return fc.ttl
}

// SetTTL updates the cache TTL
func (fc *FactsCache) SetTTL(ttl time.Duration) {
	fc.mu.Lock()
	defer fc.mu.Unlock()
	fc.ttl = ttl
}

// GetEntryCount returns the number of cached entries
func (fc *FactsCache) GetEntryCount() int {
	fc.mu.RLock()
	defer fc.mu.RUnlock()
	return len(fc.entries)
}

// GetAllHosts returns all cached hostnames
func (fc *FactsCache) GetAllHosts() []string {
	fc.mu.RLock()
	defer fc.mu.RUnlock()

	hosts := make([]string, 0, len(fc.entries))
	for hostname := range fc.entries {
		hosts = append(hosts, hostname)
	}
	return hosts
}
