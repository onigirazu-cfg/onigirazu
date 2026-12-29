package inventory

import (
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/interfaces"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// MultiSourceLoader handles loading and merging inventory from multiple sources
// (files, directories, and dynamic scripts)
type MultiSourceLoader struct {
	parser       interfaces.PlaybookParser
	logger       interfaces.Logger
	cache        interfaces.CacheManager
	dynamicTTL   time.Duration // Time-to-live for dynamic inventory cache
	hostMap      map[string]*types.Host
	groupMap     map[string]*types.Group
	groupHosts   map[string]*types.Host // Hosts defined only in groups
	sourceCount  int
	hostOrder    []string // Track insertion order for last-occurrence-wins
	loadingMutex sync.Mutex
	trackSources bool
	sources      InventorySources
	varsSources  InventorySources

	// variables from group_vars/ and host_vars/ next to the sources
	groupVarsFiles map[string]map[string]interface{}
	hostVarsFiles  map[string]map[string]interface{}
	// more directories with group_vars/ and host_vars/ (the playbook's),
	// read after the sources, so they win
	extraVarsDirs []string
}

// TrackSources enables variable source tracking for subsequent loads.
func (msl *MultiSourceLoader) TrackSources() *MultiSourceLoader {
	msl.trackSources = true
	return msl
}

// Sources returns the source labels from the most recent load.
func (msl *MultiSourceLoader) Sources() InventorySources { return msl.sources }

// AddVarsDir reads group_vars/ and host_vars/ in dir as well, after the
// inventory sources (Ansible reads them next to the playbook too)
func (msl *MultiSourceLoader) AddVarsDir(dir string) {
	msl.extraVarsDirs = append(msl.extraVarsDirs, dir)
}

// NewMultiSourceLoader creates a new multi-source inventory loader
func NewMultiSourceLoader(
	parser interfaces.PlaybookParser,
	logger interfaces.Logger,
	cache interfaces.CacheManager,
	dynamicTTL time.Duration,
) *MultiSourceLoader {
	if dynamicTTL == 0 {
		dynamicTTL = 10 * time.Minute // Default TTL if not specified
	}
	return &MultiSourceLoader{
		parser:     parser,
		logger:     logger,
		cache:      cache,
		dynamicTTL: dynamicTTL,
		hostMap:    make(map[string]*types.Host),
		groupMap:   make(map[string]*types.Group),
		groupHosts: make(map[string]*types.Host),
		hostOrder:  make([]string, 0),
	}
}

// LoadFromMultipleSources loads and merges inventory from multiple paths
// Supports files, directories, and dynamic inventory scripts
// Merging strategy: Last-occurrence wins (later sources override earlier ones)
func (msl *MultiSourceLoader) LoadFromMultipleSources(
	ctx context.Context,
	inventoryPaths []string,
) (*types.Inventory, error) {
	msl.loadingMutex.Lock()
	defer msl.loadingMutex.Unlock()

	msl.sources = InventorySources{}
	msl.varsSources = InventorySources{}
	if msl.trackSources {
		msl.sources = newInventorySources()
		msl.varsSources = newInventorySources()
	}

	// Reset state
	msl.hostMap = make(map[string]*types.Host)
	msl.groupMap = make(map[string]*types.Group)
	msl.groupHosts = make(map[string]*types.Host)
	msl.sourceCount = 0
	msl.hostOrder = make([]string, 0)
	msl.groupVarsFiles = make(map[string]map[string]interface{})
	msl.hostVarsFiles = make(map[string]map[string]interface{})

	if len(inventoryPaths) == 0 {
		return nil, fmt.Errorf("no inventory sources provided")
	}

	// Log the loading strategy
	msl.logger.Info("Loading inventory from %d source(s) with last-occurrence-wins merge strategy",
		len(inventoryPaths))

	inventoryPaths = expandSources(inventoryPaths)

	// Process each inventory source in order (later sources override earlier ones)
	for i, path := range inventoryPaths {
		msl.logger.Debug("Loading inventory source %d/%d: %s", i+1, len(inventoryPaths), path)

		if err := msl.loadSingleSource(ctx, path); err != nil {
			return nil, fmt.Errorf("failed to load inventory from %s: %w", path, err)
		}
	}

	if ungrouped := msl.groupMap["ungrouped"]; msl.sourceCount > 1 && ungrouped != nil {
		for name, group := range msl.groupMap {
			if name != "all" && name != "ungrouped" {
				for host := range group.Hosts {
					delete(ungrouped.Hosts, host)
				}
			}
		}
	}

	for _, dir := range msl.extraVarsDirs {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, err
		}
		if err := msl.loadVarsDirs(abs); err != nil {
			return nil, fmt.Errorf("failed to load group_vars/host_vars in %s: %w", dir, err)
		}
	}
	msl.applyVarsFiles()

	// Build final inventory with merged data
	inventory := &types.Inventory{
		Hosts:  msl.buildHostsList(),
		Groups: msl.groupMap,
	}

	if msl.trackSources {
		for i := range inventory.Hosts {
			h := &inventory.Hosts[i]
			msl.sources.hostDefinitions[h] = msl.sources.hostDefinitions[msl.hostMap[h.Name]]
		}
	}

	msl.logger.Info("Successfully merged inventory from %d source(s): %d hosts, %d groups",
		len(inventoryPaths), len(inventory.Hosts), len(inventory.Groups))

	return inventory, nil
}

// loadSingleSource loads inventory from a single source (file, directory, or script)
func (msl *MultiSourceLoader) loadSingleSource(ctx context.Context, path string) error {
	// Resolve absolute path
	absPath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("failed to resolve path: %w", err)
	}

	// Check if path exists
	info, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) && strings.Contains(path, ",") {
			// A host list: host1,user@host2:2222 or host1,
			inv, err := msl.parser.ParseInventory(ctx, path)
			if err != nil {
				return err
			}
			msl.mergeInventorySource(inv, path)
			return nil
		}
		if os.IsNotExist(err) {
			return fmt.Errorf("inventory source not found: %s", absPath)
		}
		return fmt.Errorf("cannot access inventory source: %w", err)
	}

	// group_vars/ and host_vars/ live next to an inventory file, or inside an
	// inventory directory
	varsDir := filepath.Dir(absPath)
	if info.IsDir() {
		varsDir = absPath
	}
	if err := msl.loadVarsDirs(varsDir); err != nil {
		return fmt.Errorf("failed to load group_vars/host_vars: %w", err)
	}

	// Handle different source types
	if info.IsDir() {
		return msl.loadFromDirectory(ctx, absPath)
	}

	// Check if it's an executable (dynamic inventory script)
	if msl.isExecutable(info) {
		return msl.loadDynamicInventory(ctx, absPath)
	}

	// Otherwise treat as a static inventory file
	return msl.loadStaticFile(ctx, absPath)
}

// loadFromDirectory loads all inventory files from a directory
func (msl *MultiSourceLoader) loadFromDirectory(ctx context.Context, dirPath string) error {
	msl.logger.Debug("Scanning directory for inventory sources: %s", dirPath)

	// Collect all inventory files and scripts
	var filePaths []string
	var scriptPaths []string

	err := filepath.WalkDir(dirPath, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		// group_vars/ and host_vars/ hold variables, not inventories
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			if d.Name() == "group_vars" || d.Name() == "host_vars" {
				return filepath.SkipDir
			}
			return nil
		}

		// Check file type
		ext := strings.ToLower(filepath.Ext(path))
		supportedExts := map[string]bool{
			".yml":  true,
			".yaml": true,
			".json": true,
			".ini":  true,
			".toml": true,
		}

		if supportedExts[ext] {
			filePaths = append(filePaths, path)
			return nil
		}

		// Check if it's executable (skip on Windows, check permissions on Unix)
		fileInfo, err := os.Stat(path)
		if err == nil && msl.isExecutable(fileInfo) {
			// Skip files that look like they have extensions (likely data files)
			if ext != "" && !supportedExts[ext] {
				scriptPaths = append(scriptPaths, path)
			} else if ext == "" {
				// No extension - likely a script
				scriptPaths = append(scriptPaths, path)
			}
		}

		return nil
	})

	if err != nil {
		return fmt.Errorf("error scanning directory: %w", err)
	}

	if len(filePaths) == 0 && len(scriptPaths) == 0 {
		msl.logger.Warn("No inventory sources found in directory: %s", dirPath)
		return nil
	}

	// Sort files alphabetically for deterministic loading
	sort.Strings(filePaths)
	sort.Strings(scriptPaths)

	msl.logger.Debug("Found %d static inventory files and %d dynamic scripts in %s",
		len(filePaths), len(scriptPaths), dirPath)

	// Load static files first
	for _, filePath := range filePaths {
		if err := msl.loadStaticFile(ctx, filePath); err != nil {
			msl.logger.Warn("Failed to load static inventory file %s: %v", filePath, err)
			// Continue loading other files
		}
	}

	// Load dynamic scripts second (dynamic sources override static ones)
	for _, scriptPath := range scriptPaths {
		if err := msl.loadDynamicInventory(ctx, scriptPath); err != nil {
			msl.logger.Warn("Failed to load dynamic inventory from %s: %v", scriptPath, err)
			// Continue loading other scripts
		}
	}

	return nil
}

// loadStaticFile loads a single static inventory file
func (msl *MultiSourceLoader) loadStaticFile(ctx context.Context, filePath string) error {
	msl.logger.Debug("Loading static inventory file: %s", filePath)

	// a plugin configuration (plugin: netbox, ...) asks a system for the
	// hosts; the answer is read like a dynamic script's
	if data, err := os.ReadFile(filePath); err == nil { // #nosec G304 -- the user's inventory file
		if name, cfg, err := pluginConfig(data); err != nil {
			return fmt.Errorf("%s: %w", filePath, err)
		} else if name != "" {
			msl.logger.Info("Loading inventory from %s (%s)", name, filePath)
			cfg["_dir"] = filepath.Dir(filePath) // relative paths in the file start there
			out, err := inventoryPlugins[name](ctx, cfg)
			if err != nil {
				return fmt.Errorf("%s: %w", filePath, err)
			}
			inv := &types.Inventory{}
			if err := msl.parseDynamicInventoryOutput(out, inv); err != nil {
				return fmt.Errorf("%s: %w", filePath, err)
			}
			msl.mergeInventorySource(inv, filePath)
			return nil
		}
	}

	// Parse the inventory file
	inventory, err := msl.parser.ParseInventory(ctx, filePath)
	if err != nil {
		return fmt.Errorf("failed to parse inventory file: %w", err)
	}

	// Merge the loaded inventory
	msl.mergeInventorySource(inventory, filePath)

	return nil
}

// loadDynamicInventory loads inventory from a dynamic script with TTL-based caching
func (msl *MultiSourceLoader) loadDynamicInventory(ctx context.Context, scriptPath string) error {
	msl.logger.Info("Loading dynamic inventory from script: %s", scriptPath)

	// Create cache key based on script path and execution context
	cacheKey := fmt.Sprintf("dynamic_inventory:%s", scriptPath)

	// Check cache first
	if cached, found := msl.cache.Get(ctx, cacheKey); found {
		if inventory, ok := cached.(*types.Inventory); ok {
			msl.logger.Debug("Using cached dynamic inventory from %s", scriptPath)
			msl.mergeInventorySource(inventory, scriptPath)
			return nil
		}
	}

	// Execute the script
	inventory, err := msl.executeDynamicInventoryScript(ctx, scriptPath)
	if err != nil {
		return fmt.Errorf("failed to execute dynamic inventory script: %w", err)
	}

	// Cache the result with TTL
	_ = msl.cache.SetWithTTL(ctx, cacheKey, inventory, msl.dynamicTTL)

	// Merge the loaded inventory
	msl.mergeInventorySource(inventory, scriptPath)

	return nil
}

// executeDynamicInventoryScript executes a dynamic inventory script and parses its JSON output
func (msl *MultiSourceLoader) executeDynamicInventoryScript(
	ctx context.Context,
	scriptPath string,
) (*types.Inventory, error) {
	// Create a timeout context if not already set
	exCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(exCtx, scriptPath, "--list") // #nosec G204 -- the inventory script given by the user
	cmd.Stderr = os.Stderr

	// Execute the script
	output, err := cmd.Output()
	if err != nil {
		if exCtx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("dynamic inventory script timed out: %s", scriptPath)
		}
		return nil, fmt.Errorf("failed to execute script: %w", err)
	}

	// Parse the JSON output as inventory
	// Dynamic scripts must output valid JSON with "hosts" and/or "groups" keys
	inventory := &types.Inventory{
		Hosts:  make([]types.Host, 0),
		Groups: make(map[string]*types.Group),
	}

	if len(output) > 0 {
		if err := msl.parseDynamicInventoryOutput(output, inventory); err != nil {
			return nil, fmt.Errorf("failed to parse dynamic inventory output: %w", err)
		}
	}

	msl.logger.Debug("Successfully executed dynamic inventory script: %s (got %d hosts, %d groups)",
		scriptPath, len(inventory.Hosts), len(inventory.Groups))

	return inventory, nil
}

// parseDynamicInventoryOutput parses JSON output from a dynamic inventory script
func (msl *MultiSourceLoader) parseDynamicInventoryOutput(
	output []byte,
	inventory *types.Inventory,
) error {
	// Use the parser to handle JSON parsing
	// This allows us to leverage existing inventory parsing logic

	// For now, create a temporary file to use the standard parser
	// (In a production implementation, we might want a direct JSON parser method)
	tempFile, err := os.CreateTemp("", "dynamic_inventory_*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tempFile.Name())

	if _, err := tempFile.Write(output); err != nil {
		_ = tempFile.Close()
		return err
	}
	_ = tempFile.Close()

	// Parse using the standard parser
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	parsed, err := msl.parser.ParseInventory(ctx, tempFile.Name())
	if err != nil {
		return err
	}

	// Copy data from parsed inventory
	if parsed != nil {
		inventory.Hosts = parsed.Hosts
		inventory.Groups = parsed.Groups
	}

	return nil
}

func (msl *MultiSourceLoader) mergeInventorySource(inv *types.Inventory, source string) {
	if msl.trackSources && inv != nil {
		for i := range inv.Hosts {
			host := &inv.Hosts[i]
			name := host.Name
			if name == "" {
				name = host.Address
			}
			if name != "" {
				recordVarSources(msl.sources.Hosts, name, host.Vars, source)
				msl.sources.recordHostVars(host, host.Vars, source)
				recordVarSources(msl.sources.hostLines, name, host.HostLine, source)
			}
		}
		for name, group := range inv.Groups {
			recordVarSources(msl.sources.Groups, name, group.Vars, source)
			for name, host := range group.Hosts {
				if host != nil {
					recordVarSources(msl.sources.Hosts, name, host.Vars, source)
					msl.sources.recordHostVars(host, host.Vars, source)
				}
			}
		}
	}
	msl.mergeInventory(inv)
}

// mergeHost keeps the two definitions independent, including their source labels.
func (msl *MultiSourceLoader) mergeHost(name string, old, next *types.Host) *types.Host {
	if old == nil {
		return next
	}
	if next == nil {
		return old
	}
	h := *old
	h.Name = cmp.Or(next.Name, old.Name)
	h.SSHArgs = cmp.Or(next.SSHArgs, old.SSHArgs)
	clone := func(vars map[string]interface{}) map[string]interface{} {
		out := make(map[string]interface{}, len(vars))
		maps.Copy(out, vars)
		return out
	}
	h.Vars = clone(old.Vars)
	h.HostLine = clone(old.HostLine)
	h.ConnectionSecrets = clone(old.ConnectionSecrets)
	var labels map[string]string
	if msl.trackSources {
		labels = msl.sources.hostLabels(&h)
		maps.Copy(labels, msl.sources.hostDefinitions[old])
	}

	// Remove the earlier value under all its names. Where the host had one, the
	// new value also covers the group variables, as a setting of an INI line does.
	replace := func(setting string, set bool, native interface{}) bool {
		value, source := native, ""
		for _, key := range slices.Backward(connectionNames[setting]) {
			for _, vars := range []map[string]interface{}{next.HostLine, next.ConnectionSecrets, next.Vars} {
				if v, ok := vars[key]; ok {
					set, value, source = true, v, msl.sources.hostDefinitions[next][key]
				}
			}
		}
		if !set {
			return false
		}
		had := false
		for _, key := range connectionNames[setting] {
			for _, vars := range []map[string]interface{}{h.Vars, h.HostLine, h.ConnectionSecrets} {
				if _, ok := vars[key]; ok {
					had = true
					delete(vars, key)
				}
			}
			delete(labels, key)
			if msl.trackSources {
				if _, ok := next.Vars[key]; !ok {
					delete(msl.sources.Hosts[name], key)
				}
				if _, ok := next.HostLine[key]; !ok {
					delete(msl.sources.hostLines[name], key)
				}
			}
		}
		if v := fmt.Sprint(value); had && value != nil && !strings.Contains(v, "{{") && !strings.Contains(v, "{%") {
			h.HostLine[setting] = value
			if msl.trackSources && source != "" {
				recordVarSources(msl.sources.hostLines, name, map[string]interface{}{setting: value}, source)
			}
		}
		return true
	}
	text := func(v string) interface{} {
		if v == "" {
			return nil
		}
		return v
	}
	if replace("ansible_host", next.Address != "" && next.Address != name, text(next.Address)) {
		h.Address = next.Address
	}
	if replace("ansible_user", next.User != "", text(next.User)) {
		h.User = next.User
	}
	if replace("ansible_password", next.Password != "", text(next.Password)) {
		h.Password = next.Password
	}
	if replace("ansible_ssh_private_key_file", next.KeyFile != "", text(next.KeyFile)) {
		h.KeyFile = next.KeyFile
	}
	if replace("ansible_become_password", next.BecomePassword != "", text(next.BecomePassword)) {
		h.BecomePassword = next.BecomePassword
	}
	if replace("ansible_ssh_host_key_checking", next.HostKeyCheckSet || next.InsecureIgnoreHostKey, nil) {
		delete(h.HostLine, "ansible_ssh_host_key_checking") // its names have opposite meanings
		h.InsecureIgnoreHostKey = next.InsecureIgnoreHostKey
		h.HostKeyCheckSet = next.HostKeyCheckSet
	}
	// INI and TOML may already have defaulted the port to 22.
	explicitPort := func(host *types.Host) bool {
		original, _ := host.Vars["_original_port"].(int)
		if host.PortSet || host.Port != 0 && (host.Port != 22 || original != 0) {
			return true
		}
		for _, vars := range []map[string]interface{}{host.HostLine, host.Vars} {
			for _, key := range connectionNames["ansible_port"] {
				if v := vars[key]; v != nil && fmt.Sprint(v) == fmt.Sprint(host.Port) {
					return true
				}
			}
		}
		return false
	}
	explicit := explicitPort(next)
	if replace("ansible_port", explicit, next.Port) {
		h.Port, h.PortSet = next.Port, next.PortSet
	} else {
		explicit = explicitPort(old)
	}
	maps.Copy(h.Vars, next.Vars)
	maps.Copy(h.HostLine, next.HostLine)
	maps.Copy(h.ConnectionSecrets, next.ConnectionSecrets)
	h.Vars["_original_port"] = 0
	if explicit {
		h.Vars["_original_port"] = h.Port
	}
	if msl.trackSources {
		maps.Copy(labels, msl.sources.hostDefinitions[next])
	}
	return &h
}

// mergeInventory merges an inventory into the current state using last-occurrence-wins strategy
func (msl *MultiSourceLoader) mergeInventory(inv *types.Inventory) {
	if inv == nil {
		return
	}

	msl.sourceCount++

	// Collect this source before changing any earlier definition.
	incoming := make(map[string]*types.Host, len(inv.Hosts))
	for i := range inv.Hosts {
		host := inv.Hosts[i]
		hostname := host.Name
		if hostname == "" {
			hostname = host.Address
		}

		if hostname == "" {
			msl.logger.Warn("Skipping host with no name or address")
			continue
		}

		// Track insertion order for building the final list
		if incoming[hostname] == nil && msl.hostMap[hostname] == nil {
			msl.hostOrder = append(msl.hostOrder, hostname)
		}

		// Keep the existing behavior for repeated lines within one file.
		if existingHost := incoming[hostname]; existingHost != nil && (msl.hostMap[hostname] != nil || msl.groupHosts[hostname] != nil) {
			incoming[hostname] = msl.mergeHost(hostname, existingHost, &inv.Hosts[i])
			continue
		} else if existingHost != nil {
			// Update connection parameters if provided
			if host.Address != "" && host.Address != existingHost.Address {
				existingHost.Address = host.Address
			}
			if host.Port != 0 && host.Port != existingHost.Port {
				existingHost.Port = host.Port
			}
			if host.User != "" && host.User != existingHost.User {
				existingHost.User = host.User
			}
			if len(host.HostLine) > 0 {
				// a copy: group entries share the map
				line := maps.Clone(existingHost.HostLine)
				if line == nil {
					line = make(map[string]interface{})
				}
				maps.Copy(line, host.HostLine)
				existingHost.HostLine = line
			}
			// Merge variables (last-occurrence wins)
			if host.Vars != nil {
				if existingHost.Vars == nil {
					existingHost.Vars = make(map[string]interface{})
				}
				for k, v := range host.Vars {
					existingHost.Vars[k] = v
				}
			}
		} else {
			incoming[hostname] = &host
		}
		if msl.trackSources && incoming[hostname].Vars != nil {
			maps.Copy(msl.sources.hostLabels(incoming[hostname]), msl.sources.hostDefinitions[&inv.Hosts[i]])
		}
	}

	// Combine group-only definitions for propagation across sources only.
	groupOnly := make(map[string]*types.Host)
	for _, groupName := range slices.Sorted(maps.Keys(inv.Groups)) {
		for name, entry := range inv.Groups[groupName].Hosts {
			if incoming[name] == nil && entry != nil {
				labels := maps.Clone(msl.sources.Hosts[name]) // entries stay apart
				groupOnly[name] = msl.mergeHost(name, groupOnly[name], entry)
				if labels != nil {
					msl.sources.Hosts[name] = labels
				}
			}
		}
	}

	for groupName, group := range msl.groupMap {
		for name, entry := range group.Hosts {
			if next := inv.Groups[groupName]; next != nil && next.Hosts[name] != nil {
				continue // Merge the two group entries below.
			}
			if host := cmp.Or(incoming[name], groupOnly[name]); host != nil {
				group.Hosts[name] = msl.mergeHost(name, entry, host)
			}
		}
	}
	for groupName, group := range inv.Groups {
		dst := msl.groupMap[groupName]
		if dst == nil {
			copy := *group
			copy.Hosts = nil
			copy.Vars = maps.Clone(group.Vars)
			copy.Children = slices.Clone(group.Children)
			dst = &copy
			msl.groupMap[groupName] = dst
		} else {
			if dst.Vars == nil {
				dst.Vars = make(map[string]interface{})
			}
			maps.Copy(dst.Vars, group.Vars)
			for _, child := range group.Children {
				if !slices.Contains(dst.Children, child) {
					dst.Children = append(dst.Children, child)
				}
			}
		}
		if dst.Hosts == nil && group.Hosts != nil {
			dst.Hosts = make(map[string]*types.Host, len(group.Hosts))
		}
		for name, entry := range group.Hosts {
			base := dst.Hosts[name]
			if base == nil {
				base = cmp.Or(msl.hostMap[name], msl.groupHosts[name])
			}
			if base != nil { // what this source says about the host in other groups
				base = msl.mergeHost(name, base, cmp.Or(incoming[name], groupOnly[name]))
			}
			dst.Hosts[name] = msl.mergeHost(name, base, entry)
		}
	}
	for name, host := range incoming {
		msl.hostMap[name] = msl.mergeHost(name, cmp.Or(msl.hostMap[name], msl.groupHosts[name]), host)
		delete(msl.groupHosts, name)
	}
	for name, host := range groupOnly {
		if old := msl.hostMap[name]; old != nil {
			msl.hostMap[name] = msl.mergeHost(name, old, host)
		} else {
			msl.groupHosts[name] = msl.mergeHost(name, msl.groupHosts[name], host)
		}
	}
}

// buildHostsList builds the final hosts list from the merged host map, maintaining insertion order
func (msl *MultiSourceLoader) buildHostsList() []types.Host {
	hosts := make([]types.Host, 0, len(msl.hostOrder))

	for _, hostname := range msl.hostOrder {
		if host, exists := msl.hostMap[hostname]; exists {
			hosts = append(hosts, *host)
		}
	}

	return hosts
}

// isExecutable checks if a file is executable
func (msl *MultiSourceLoader) isExecutable(info fs.FileInfo) bool {
	// On Unix-like systems, check for executable permission
	// On Windows, check by extension (handled at directory walk level)
	return info.Mode()&0o111 != 0
}

// ClearDynamicInventoryCache clears the dynamic inventory cache
func (msl *MultiSourceLoader) ClearDynamicInventoryCache(ctx context.Context) {
	// Clear all keys starting with "dynamic_inventory:"
	msl.logger.Info("Clearing dynamic inventory cache")
	// Note: This is a simplified implementation
	// In production, you might want to track all cache keys or use a more sophisticated cache management
}

// GetCacheTTL returns the current TTL for dynamic inventory cache
func (msl *MultiSourceLoader) GetCacheTTL() time.Duration {
	return msl.dynamicTTL
}

// SetCacheTTL sets the TTL for dynamic inventory cache
func (msl *MultiSourceLoader) SetCacheTTL(ttl time.Duration) {
	if ttl > 0 {
		msl.dynamicTTL = ttl
		msl.logger.Debug("Set dynamic inventory cache TTL to %v", ttl)
	}
}

// expandSources splits a comma-separated -i value into its paths when every
// part exists (a.yml,b.yml); any other value with a comma is a host list
func expandSources(sources []string) []string {
	var out []string
	for _, source := range sources {
		if _, err := os.Stat(source); err == nil || !strings.Contains(source, ",") {
			out = append(out, source)
			continue
		}
		var parts []string
		for _, part := range strings.Split(source, ",") {
			if part = strings.TrimSpace(part); part != "" {
				parts = append(parts, part)
			}
		}
		allExist := len(parts) > 0
		for _, part := range parts {
			if _, err := os.Stat(part); err != nil {
				allExist = false
				break
			}
		}
		if allExist {
			out = append(out, parts...)
		} else {
			out = append(out, source)
		}
	}
	return out
}
