package inventory

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/interfaces"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// groupMember is a host in a group.
type groupMember struct{ group, host string }

// MultiSourceLoader handles loading and merging inventory from multiple sources
// (files, directories, and dynamic scripts)
type MultiSourceLoader struct {
	parser       interfaces.PlaybookParser
	logger       interfaces.Logger
	cache        interfaces.CacheManager
	dynamicTTL   time.Duration // Time-to-live for dynamic inventory cache
	hostMap      map[string]*types.Host
	groupMap     map[string]*types.Group
	bareKept     map[groupMember]bool // hosts kept without settings
	groupsOnly   string               // Ansible YAML source waiting for hosts
	joined       joinedHosts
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
	// those of the sources; read when all hosts and groups are known
	varsDirs []string
	// group_vars of each directory: group -> number of the directory -> variables
	groupVarsDirs map[string][]map[string]interface{}
	varsDirsRead  int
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
	msl.groupsOnly = ""
	msl.hostMap = make(map[string]*types.Host)
	msl.groupMap = make(map[string]*types.Group)
	msl.hostOrder = make([]string, 0)
	msl.bareKept = make(map[groupMember]bool)
	msl.varsDirs, msl.varsDirsRead = nil, 0
	msl.groupVarsDirs = make(map[string][]map[string]interface{})
	msl.joined = joinedHosts{hosts: make(map[string]*joinedHost)}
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

	if msl.groupsOnly != "" && len(msl.joined.hosts) == 0 {
		return nil, fmt.Errorf("%s: no valid hosts found in Ansible inventory", msl.groupsOnly)
	}
	msl.finishKept()
	msl.finishJoined()
	msl.linkBareHosts()
	msl.finishUngrouped()

	for _, dir := range msl.varsDirs {
		if err := msl.loadVarsDirs(dir); err != nil {
			return nil, fmt.Errorf("failed to load group_vars/host_vars: %w", err)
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
		Hosts:         msl.buildHostsList(),
		LocalhostVars: msl.hostVarsFiles["localhost"],
		Groups:        msl.groupMap,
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
	msl.varsDirs = append(msl.varsDirs, varsDir)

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

	if inventory != nil && inventory.AnsibleGroupsOnly {
		msl.groupsOnly = filePath
	}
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
			msl.mergeInventorySource(cloneInventory(inventory), scriptPath)
			return nil
		}
	}

	// Execute the script
	inventory, err := msl.executeDynamicInventoryScript(ctx, scriptPath)
	if errors.Is(err, syscall.ENOEXEC) {
		switch strings.ToLower(filepath.Ext(scriptPath)) {
		case ".ini", ".yml", ".yaml", ".json", ".toml": // a plain file with the executable bit
			return msl.loadStaticFile(ctx, scriptPath)
		}
	}
	if err != nil {
		return fmt.Errorf("failed to execute dynamic inventory script: %w", err)
	}

	// Cache the result with TTL
	_ = msl.cache.SetWithTTL(ctx, cacheKey, cloneInventory(inventory), msl.dynamicTTL)

	// Merge the loaded inventory
	msl.mergeInventorySource(inventory, scriptPath)

	return nil
}

// cloneInventory keeps a cached inventory apart from the merged one, which
// takes the variables of host_vars and of later sources.
func cloneInventory(inv *types.Inventory) *types.Inventory {
	out := *inv
	shared := make(map[uintptr]map[string]interface{}) // a host and its group entries share their maps
	mapCopy := func(m map[string]interface{}) map[string]interface{} {
		if m == nil {
			return nil
		}
		at := reflect.ValueOf(m).Pointer()
		if shared[at] == nil {
			shared[at] = maps.Clone(m)
		}
		return shared[at]
	}
	hostCopy := func(h types.Host) types.Host {
		h.Vars, h.ConnectionSecrets, h.HostLine = mapCopy(h.Vars), mapCopy(h.ConnectionSecrets), mapCopy(h.HostLine)
		return h
	}
	out.Hosts = slices.Clone(inv.Hosts)
	for i := range out.Hosts {
		out.Hosts[i] = hostCopy(out.Hosts[i])
	}
	copies := make(map[*types.Host]*types.Host) // groups may share an entry
	out.Groups = maps.Clone(inv.Groups)
	for name, group := range inv.Groups {
		if group == nil {
			continue
		}
		g := *group
		g.Vars, g.Hosts, g.Children = mapCopy(group.Vars), maps.Clone(group.Hosts), slices.Clone(group.Children)
		for key, h := range g.Hosts {
			if h == nil {
				continue
			}
			if copies[h] == nil {
				c := hostCopy(*h)
				copies[h] = &c
			}
			g.Hosts[key] = copies[h]
		}
		out.Groups[name] = &g
	}
	return &out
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
				if len(host.HostLine) > 0 {
					msl.sources.hostLines[name] = source
				}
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
	msl.joinHosts(inv, source)
	msl.mergeInventory(inv)
	if msl.trackSources && inv != nil {
		for _, host := range inv.Hosts {
			name := host.Name
			if name == "" {
				name = host.Address
			}
			if merged := msl.hostMap[name]; merged != nil {
				msl.sources.recordHostVars(merged, host.Vars, source)
			}
		}
	}
}

// replaceHostVars puts the variables of a later source into the entries that
// earlier sources gave the host in their groups, where they have another value.
// With onlyINI it leaves out the entries that do not come from an INI file.
func (msl *MultiSourceLoader) replaceHostVars(name string, host *types.Host, onlyINI bool) {
	if len(host.Vars) == 0 {
		return
	}
	for _, group := range msl.groupMap {
		entry := group.Hosts[name]
		if entry == nil || onlyINI && entry.HostLine == nil {
			continue
		}
		// native formats may give the entry a name of its own: another machine
		named := entry.Name != "" && entry.Name != name || host.Name != "" && host.Name != name
		if named && entry.Address != host.Address {
			continue
		}
		for k, v := range host.Vars {
			if _, set := entry.Vars[k]; !set || k == "_original_port" {
				continue
			}
			entry.Vars[k] = v
			if source := msl.sources.Hosts[name][k]; msl.trackSources && source != "" {
				msl.sources.hostLabels(entry)[k] = source
			}
		}
	}
}

// mergeInventory merges an inventory into the current state using last-occurrence-wins strategy
func (msl *MultiSourceLoader) mergeInventory(inv *types.Inventory) {
	if inv == nil {
		return
	}

	// Merge hosts (last-occurrence-wins)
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
		if _, exists := msl.hostMap[hostname]; !exists {
			msl.hostOrder = append(msl.hostOrder, hostname)
		}

		// Merge host: for each host, merge variables (last-occurrence wins for individual vars)
		if existingHost, exists := msl.hostMap[hostname]; exists {
			// Update connection parameters if provided
			if host.Address != "" && host.Address != existingHost.Address {
				existingHost.Address = host.Address
			}
			if host.Port != 0 && host.Vars["_original_port"] != 0 {
				existingHost.ListDefault = false
				existingHost.Port = host.Port
				delete(existingHost.Vars, "_original_port") // the port is set now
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
				// the later file decides between deploy@app and a login by name
				if _, ok := host.HostLine[types.LoginInName]; ok {
					delete(line, "ansible_user")
				} else if slices.ContainsFunc(ConnectionNames["ansible_user"], func(name string) bool { return host.HostLine[name] != nil }) {
					delete(line, types.LoginInName)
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
					if k == "_original_port" {
						continue
					}
					existingHost.Vars[k] = v
				}
				msl.replaceHostVars(hostname, &host, false)
			}
		} else {
			// New host
			msl.hostMap[hostname] = &host
		}
	}

	// Native formats may define a host only inside its groups. Such definitions
	// stay apart from each other, but an INI host has one for all its groups.
	parents := make(map[string][]string)
	for _, groups := range []map[string]*types.Group{msl.groupMap, inv.Groups} {
		for name, group := range groups {
			for _, child := range group.Children {
				parents[child] = append(parents[child], name)
			}
		}
	}
	names := slices.Collect(maps.Keys(inv.Groups))
	sortByDepth(names, parents)
	for _, groupName := range names {
		for name, host := range inv.Groups[groupName].Hosts {
			if host != nil {
				msl.replaceHostVars(name, host, true)
			}
		}
	}

	// the hosts this source describes itself
	defined := make(map[string]bool, len(inv.Hosts))
	for i := range inv.Hosts {
		defined[cmp.Or(inv.Hosts[i].Name, inv.Hosts[i].Address)] = true
	}
	for _, group := range inv.Groups {
		for name, host := range group.Hosts {
			defined[name] = defined[name] || !bareHost(name, host)
		}
	}

	// Merge groups: the hosts and children of every source, the later entry of
	// a host and the later value of a variable.
	for groupName, group := range inv.Groups {
		existing := msl.groupMap[groupName]
		if existing == nil {
			// a copy: a cached dynamic inventory keeps its own maps
			added := *group
			added.Hosts = maps.Clone(group.Hosts)
			added.Children = slices.Clone(group.Children)
			msl.groupMap[groupName] = &added
			continue
		}
		// a file with groups only says nothing about the hosts of a group
		if group.Hosts != nil && !inv.AnsibleGroupsOnly {
			hosts := maps.Clone(group.Hosts)
			for name := range hosts {
				delete(msl.bareKept, groupMember{groupName, name})
			}
			for name, host := range existing.Hosts {
				if _, listed := hosts[name]; !listed {
					hosts[name] = msl.keepHost(host)
					if host == nil {
						msl.bareKept[groupMember{groupName, name}] = true
					}
				} else if !defined[name] && bareHost(name, hosts[name]) && !bareHost(name, host) {
					named := *host // the later source only names it
					named.Kept = false
					hosts[name] = &named
					if msl.trackSources {
						msl.sources.hostDefinitions[&named] = msl.sources.hostDefinitions[host]
					}
				}
			}
			existing.Hosts = hosts
		}
		if group.Vars != nil {
			if existing.Vars == nil {
				existing.Vars = make(map[string]interface{})
			}
			maps.Copy(existing.Vars, group.Vars)
		}
		// the later children first: a parent takes a host from the first of them
		children := slices.Clone(group.Children)
		kept := maps.Clone(existing.KeptChildren)
		if kept == nil {
			kept = make(map[string]bool)
		}
		for _, child := range children {
			delete(kept, child)
		}
		for _, child := range existing.Children {
			if !slices.Contains(children, child) {
				children = append(children, child)
				if group.Children != nil && (len(group.Children) > 0 || !inv.AnsibleGroupsOnly) {
					kept[child] = true
				}
			}
		}
		existing.Children, existing.KeptChildren = children, kept
	}
}

// keepHost marks the entry of a host that the group has from an earlier source.
func (msl *MultiSourceLoader) keepHost(host *types.Host) *types.Host {
	if host == nil || host.Kept {
		return host
	}
	kept := *host // other groups may share the entry
	kept.Kept = true
	if msl.trackSources {
		msl.sources.hostDefinitions[&kept] = msl.sources.hostDefinitions[host]
	}
	return &kept
}

// finishKept gives kept hosts without an entry the one of their other groups,
// takes kept hosts that have a group out of "ungrouped" and drops kept children
// that no source defines.
func (msl *MultiSourceLoader) finishKept() {
	filled := make(map[groupMember]*types.Host)
	for m := range msl.bareKept {
		if host, listed := msl.groupMap[m.group].Hosts[m.host]; !listed || host != nil {
			continue
		}
		entry := &types.Host{Kept: true}
		for host := range hostEntries(msl.groupMap, m.host) {
			entry = msl.keepHost(host)
			entry.Vars = maps.Clone(entry.Vars)
			break
		}
		filled[m] = entry
	}
	for m, entry := range filled {
		msl.groupMap[m.group].Hosts[m.host] = entry
	}

	// The later source may have replaced a list that names an unknown group.
	for _, group := range msl.groupMap {
		group.Children = slices.DeleteFunc(group.Children, func(child string) bool {
			return group.KeptChildren[child] && msl.groupMap[child] == nil
		})
	}

	if ungrouped := msl.groupMap["ungrouped"]; ungrouped != nil {
		for name, host := range ungrouped.Hosts {
			if host == nil || !host.Kept {
				continue
			}
			for group, g := range msl.groupMap {
				if _, member := g.Hosts[name]; member && group != "all" && group != "ungrouped" {
					delete(ungrouped.Hosts, name)
					break
				}
			}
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
