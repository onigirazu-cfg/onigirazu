package inventory

import (
	"context"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/interfaces"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// Manager manages inventory operations
type Manager struct {
	inventory    *types.Inventory
	parser       interfaces.PlaybookParser
	logger       interfaces.Logger
	cache        interfaces.CacheManager
	mutex        sync.RWMutex
	hostFilters  []HostFilter
	groupFilters []GroupFilter
	lastUpdated  time.Time
	lenient      bool // NEW: Lenient mode for parsing

	// Each group's own variables and parents, taken before inheritance
	// merges hosts into parent groups; host variables are resolved from these
	groupVars       map[string]map[string]interface{}
	groupParents    map[string][]string
	groupPriorities map[string]int
	runtimeVars     map[string]RuntimeValues
	// connection variables given with -e: they win over the inventory
	connOverrides    map[string]interface{}
	literalOverrides map[string]bool
	extraVars        map[string]interface{}
}

// HostFilter defines a function type for filtering hosts
type HostFilter func(*types.Host) bool

// GroupFilter defines a function type for filtering groups
type GroupFilter func(*types.Group) bool

// NewManager creates a new inventory manager
func NewManager(parser interfaces.PlaybookParser, logger interfaces.Logger, cache interfaces.CacheManager) *Manager {
	return &Manager{
		parser:       parser,
		logger:       logger,
		cache:        cache,
		hostFilters:  make([]HostFilter, 0),
		groupFilters: make([]GroupFilter, 0),
		lenient:      false, // Default to strict mode
	}
}

// SetLenient sets lenient mode for inventory processing
func (m *Manager) SetLenient(lenient bool) {
	m.lenient = lenient
	if lenient {
		m.logger.Info("Lenient mode enabled for inventory manager")
	}
}

// LoadInventory loads inventory from file
func (m *Manager) LoadInventory(ctx context.Context, filePath string) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()

	m.logger.Debug("Loading inventory from: %s", filePath)

	// Check cache first
	cacheKey := fmt.Sprintf("inventory:%s", filePath)
	if cached, found := m.cache.Get(ctx, cacheKey); found {
		if inventory, ok := cached.(*types.Inventory); ok {
			m.inventory = inventory
			m.runtimeVars = nil
			m.lastUpdated = time.Now()
			m.logger.Debug("Loaded inventory from cache")
			return nil
		}
	}

	// Parse inventory file
	inventory, err := m.parser.ParseInventory(ctx, filePath)
	if err != nil {
		return fmt.Errorf("failed to parse inventory: %w", err)
	}

	// Process and validate inventory
	if err := m.processInventory(inventory); err != nil {
		return fmt.Errorf("failed to process inventory: %w", err)
	}

	m.inventory = inventory
	m.runtimeVars = nil
	m.lastUpdated = time.Now()

	// Cache the inventory
	_ = m.cache.Set(ctx, cacheKey, inventory)

	m.logger.Info("Successfully loaded inventory: %d groups, %d hosts",
		len(inventory.Groups), m.getTotalHostCount())

	return nil
}

// SetInventory directly sets the inventory (used for pre-loaded/merged inventory)
func (m *Manager) SetInventory(inv *types.Inventory) error {
	m.mutex.Lock()
	defer m.mutex.Unlock()

	if inv == nil {
		return fmt.Errorf("cannot set nil inventory")
	}

	// Process and validate inventory
	if err := m.processInventory(inv); err != nil {
		return fmt.Errorf("failed to process inventory: %w", err)
	}

	m.inventory = inv
	m.runtimeVars = nil
	m.lastUpdated = time.Now()

	m.logger.Info("Successfully set inventory: %d groups, %d hosts",
		len(inv.Groups), m.getTotalHostCount())

	return nil
}

// GetHosts returns all hosts matching the given pattern
func (m *Manager) GetHosts(pattern string) ([]types.Host, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	if m.inventory == nil {
		return nil, fmt.Errorf("no inventory loaded")
	}

	hosts := m.hostsForPattern(pattern)

	// Apply filters
	filteredHosts := m.applyHostFilters(hosts)
	m.sortHosts(filteredHosts)

	m.logger.Debug("Found %d hosts matching pattern '%s'", len(filteredHosts), pattern)
	return filteredHosts, nil
}

// hostsForPattern resolves a host pattern: "all", "localhost", a group, a
// host name or wildcard, or several of them joined with "," or ":" (union);
// a part starting with "!" removes its hosts, as in Ansible
func (m *Manager) hostsForPattern(pattern string) []types.Host {
	parts := m.patternParts(pattern)
	if len(parts) > 1 {
		var hosts []types.Host
		seen := make(map[string]bool)
		excluded := make(map[string]bool)
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if strings.HasPrefix(part, "!") {
				for _, h := range m.hostsForPattern(strings.TrimPrefix(part, "!")) {
					excluded[h.Name] = true
				}
				continue
			}
			for _, h := range m.hostsForPattern(part) {
				if !seen[h.Name] {
					seen[h.Name] = true
					hosts = append(hosts, h)
				}
			}
		}
		kept := hosts[:0]
		for _, h := range hosts {
			if !excluded[h.Name] {
				kept = append(kept, h)
			}
		}
		return kept
	}

	pattern = strings.TrimSpace(pattern)
	switch pattern {
	case "all":
		return m.getAllHosts()
	case "localhost":
		return []types.Host{m.getLocalhostHost()}
	}
	if group, exists := m.inventory.Groups[pattern]; exists {
		return m.getGroupHosts(group, pattern)
	}
	return m.getHostsByPattern(pattern)
}

// patternParts splits a pattern on "," and then ":", except that a part
// naming a host or group exactly stays whole ("127.0.0.1:2222" is a host)
func (m *Manager) patternParts(pattern string) []string {
	var parts []string
	for _, part := range strings.Split(pattern, ",") {
		name := strings.TrimPrefix(strings.TrimSpace(part), "!")
		if name == "" {
			continue
		}
		if m.isName(name) || !strings.Contains(name, ":") {
			parts = append(parts, strings.TrimSpace(part))
			continue
		}
		for _, sub := range strings.Split(part, ":") {
			if sub = strings.TrimSpace(sub); sub != "" {
				parts = append(parts, sub)
			}
		}
	}
	return parts
}

// isName tells whether s is the name of a host or group
func (m *Manager) isName(s string) bool {
	if _, ok := m.inventory.Groups[s]; ok {
		return true
	}
	for _, h := range m.inventory.Hosts {
		if h.Name == s {
			return true
		}
	}
	for _, g := range m.inventory.Groups {
		if _, ok := g.Hosts[s]; ok {
			return true
		}
	}
	return false
}

// GetGroups returns all groups matching the given pattern
func (m *Manager) GetGroups(pattern string) (map[string]*types.Group, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	if m.inventory == nil {
		return nil, fmt.Errorf("no inventory loaded")
	}

	groups := make(map[string]*types.Group)

	if pattern == "all" {
		// Return all groups
		for name, group := range m.inventory.Groups {
			groups[name] = group
		}
	} else {
		// Pattern matching for group names
		for name, group := range m.inventory.Groups {
			if m.matchPattern(name, pattern) {
				groups[name] = group
			}
		}
	}

	// Apply group filters
	filteredGroups := m.applyGroupFilters(groups)

	m.logger.Debug("Found %d groups matching pattern '%s'", len(filteredGroups), pattern)
	return filteredGroups, nil
}

// GetHostByName returns a specific host by name
func (m *Manager) GetHostByName(name string) (*types.Host, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	if m.inventory == nil {
		return nil, fmt.Errorf("no inventory loaded")
	}

	// Search through direct hosts first
	for _, host := range m.inventory.Hosts {
		if host.Name == name {
			return &host, nil
		}
	}

	return nil, fmt.Errorf("host '%s' not found", name)
}

// GetGroupByName returns a specific group by name
func (m *Manager) GetGroupByName(name string) (*types.Group, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	if m.inventory == nil {
		return nil, fmt.Errorf("no inventory loaded")
	}

	if group, exists := m.inventory.Groups[name]; exists {
		return group, nil
	}

	return nil, fmt.Errorf("group '%s' not found", name)
}

// AddHostFilter adds a host filter
func (m *Manager) AddHostFilter(filter HostFilter) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.hostFilters = append(m.hostFilters, filter)
}

// AddGroupFilter adds a group filter
func (m *Manager) AddGroupFilter(filter GroupFilter) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.groupFilters = append(m.groupFilters, filter)
}

// ClearFilters clears all filters
func (m *Manager) ClearFilters() {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.hostFilters = make([]HostFilter, 0)
	m.groupFilters = make([]GroupFilter, 0)
}

// ApplyHostOverrides applies SSH user and key file overrides to all hosts
func (m *Manager) ApplyHostOverrides(user, keyFile string) {
	m.mutex.Lock()
	defer m.mutex.Unlock()

	if m.inventory == nil {
		return
	}

	apply := func(host *types.Host) {
		vars := m.hostView(host).Vars
		if host.Vars == nil {
			host.Vars = make(map[string]interface{})
		}
		if user != "" {
			host.User = user
			for _, name := range []string{"onigirazu_user", "ansible_user", "ansible_ssh_user"} {
				if _, ok := vars[name]; ok {
					host.Vars[name] = user
				}
			}
		}
		if keyFile != "" {
			host.KeyFile = keyFile
			for _, name := range []string{"onigirazu_ssh_private_key_file", "ansible_ssh_private_key_file", "ansible_private_key_file"} {
				if _, ok := vars[name]; ok {
					host.Vars[name] = keyFile
				}
			}
		}
	}
	for i := range m.inventory.Hosts {
		apply(&m.inventory.Hosts[i])
	}
	for _, group := range m.inventory.Groups {
		for _, host := range group.Hosts {
			apply(host)
		}
	}
}

// GetInventoryStats returns inventory statistics
func (m *Manager) GetInventoryStats() map[string]interface{} {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	if m.inventory == nil {
		return map[string]interface{}{
			"loaded": false,
		}
	}

	stats := map[string]interface{}{
		"loaded":       true,
		"last_updated": m.lastUpdated,
		"groups":       len(m.inventory.Groups),
		"total_hosts":  m.getTotalHostCount(),
		"group_stats":  m.getGroupStats(),
	}

	return stats
}

// ValidateConnectivity validates connectivity to hosts
func (m *Manager) ValidateConnectivity(ctx context.Context, hosts []types.Host, timeout time.Duration) map[string]error {
	results := make(map[string]error)
	var wg sync.WaitGroup
	var mutex sync.Mutex

	for _, host := range hosts {
		wg.Add(1)
		go func(h types.Host) {
			defer wg.Done()

			err := m.testHostConnectivity(ctx, &h, timeout)

			mutex.Lock()
			results[h.Name] = err
			mutex.Unlock()
		}(host)
	}

	wg.Wait()
	return results
}

func groupPriority(name string, group *types.Group) (int, error) {
	v, ok := group.Vars["ansible_group_priority"]
	if !ok {
		return 1, nil
	}
	// JSON numbers may print in scientific notation even for whole values.
	if n, ok := v.(float32); ok {
		v = float64(n)
	}
	if n, ok := v.(float64); ok && float64(int(n)) == n {
		return int(n), nil
	}
	priority, err := strconv.Atoi(strings.TrimSpace(fmt.Sprint(v)))
	if err != nil {
		return 0, fmt.Errorf("group %q: ansible_group_priority must be an integer", name)
	}
	return priority, nil
}

func (m *Manager) indexGroups(inventory *types.Inventory) {
	m.groupVars = make(map[string]map[string]interface{}, len(inventory.Groups))
	m.groupPriorities = make(map[string]int, len(inventory.Groups))
	m.groupParents = make(map[string][]string)
	for name, group := range inventory.Groups {
		priority, err := groupPriority(name, group)
		if err != nil {
			if m.logger != nil {
				m.logger.Warn("%v; using default priority", err)
			}
			priority = 1
		}
		m.groupPriorities[name] = priority
		own := make(map[string]interface{}, len(group.Vars))
		for k, v := range group.Vars {
			if k != "ansible_group_priority" {
				own[k] = v
			}
		}
		m.groupVars[name] = own
		for _, child := range group.Children {
			m.groupParents[child] = append(m.groupParents[child], name)
		}
	}
}

// processInventory processes and validates inventory
func (m *Manager) processInventory(inventory *types.Inventory) error {
	m.indexGroups(inventory)
	// Resolve group inheritance
	if err := m.resolveGroupInheritance(inventory); err != nil {
		return fmt.Errorf("failed to resolve group inheritance: %w", err)
	}

	// Validate host connectivity information
	if err := m.validateHosts(inventory); err != nil {
		return fmt.Errorf("host validation failed: %w", err)
	}

	// A group_vars file can introduce all after parsing the inventory.
	if all := inventory.Groups["all"]; all != nil {
		if all.Hosts == nil {
			all.Hosts = map[string]*types.Host{}
		}
		for _, g := range inventory.Groups {
			for name, h := range g.Hosts {
				if all.Hosts[name] == nil {
					all.Hosts[name] = h
				}
			}
		}
	}
	m.processGroupVariables(inventory)

	return nil
}

// A cycle can span otherwise valid sources. Missing children are handled
// separately by the manager according to its lenient setting.
func checkGroupCycles(groups map[string]*types.Group) error {
	active := make(map[string]int)
	done := make(map[string]bool)
	var path []string
	var visit func(string) error
	visit = func(name string) error {
		if i, ok := active[name]; ok {
			return fmt.Errorf("inventory group cycle: %s -> %s", strings.Join(path[i:], " -> "), name)
		}
		if done[name] || groups[name] == nil {
			return nil
		}
		active[name] = len(path)
		path = append(path, name)
		for _, child := range groups[name].Children {
			if err := visit(child); err != nil {
				return err
			}
		}
		path = path[:len(path)-1]
		delete(active, name)
		done[name] = true
		return nil
	}
	for name := range groups {
		if err := visit(name); err != nil {
			return err
		}
	}
	return nil
}

// resolveGroupInheritance resolves parent-child relationships between groups
func (m *Manager) resolveGroupInheritance(inventory *types.Inventory) error {
	if err := checkGroupCycles(inventory.Groups); err != nil {
		return err
	}

	// Resolve inheritance using topological sort
	resolved := make(map[string]bool)
	var resolve func(string) error

	resolve = func(groupName string) error {
		if resolved[groupName] {
			return nil
		}

		group, exists := inventory.Groups[groupName]
		if !exists {
			if m.lenient {
				m.logger.Warn("Group '%s' not found during inheritance resolution", groupName)
				return nil
			}
			return fmt.Errorf("group '%s' not found", groupName)
		}

		// Resolve children first
		for _, childName := range group.Children {
			if err := resolve(childName); err != nil {
				if m.lenient {
					m.logger.Warn("Failed to resolve child group '%s' of '%s': %v", childName, groupName, err)
					continue // Skip this child in lenient mode
				}
				return err
			}

			// Inherit hosts and variables from child
			childGroup := inventory.Groups[childName]
			if childGroup != nil {
				// Inherit hosts
				for hostName, host := range childGroup.Hosts {
					if group.Hosts == nil {
						group.Hosts = make(map[string]*types.Host)
					}
					if _, exists := group.Hosts[hostName]; !exists {
						group.Hosts[hostName] = host
					}
				}
			}
		}

		resolved[groupName] = true
		return nil
	}

	// Resolve all groups
	for groupName := range inventory.Groups {
		if err := resolve(groupName); err != nil {
			if m.lenient {
				m.logger.Warn("Failed to resolve group '%s': %v", groupName, err)
				continue // Skip this group in lenient mode
			}
			return err
		}
	}

	return nil
}

// findHostInOtherGroups searches for a host with the given name in other groups
func (m *Manager) findHostInOtherGroups(inventory *types.Inventory, hostName, excludeGroup string) *types.Host {
	for groupName, group := range inventory.Groups {
		if groupName == excludeGroup {
			continue
		}
		if host, exists := group.Hosts[hostName]; exists && host != nil {
			return host
		}
	}
	return nil
}

// validateHosts validates host configuration
func (m *Manager) validateHosts(inventory *types.Inventory) error {
	for groupName, group := range inventory.Groups {
		for hostName, host := range group.Hosts {
			// Skip nil hosts (hosts with no configuration)
			if host == nil {
				// Try to find this host in other groups and copy its configuration
				foundHost := m.findHostInOtherGroups(inventory, hostName, groupName)
				if foundHost != nil {
					// Create a copy of the found host
					hostCopy := *foundHost
					// Make a deep copy of Vars
					hostCopy.Vars = make(map[string]interface{})
					for k, v := range foundHost.Vars {
						hostCopy.Vars[k] = v
					}
					host = &hostCopy
					m.logger.Debug("Copied host '%s' configuration from another group to '%s'", hostName, groupName)
				} else {
					// Create a minimal host entry
					host = &types.Host{
						Name:    hostName,
						Address: hostName,
						Port:    22,
						Vars:    make(map[string]interface{}),
					}
				}
				group.Hosts[hostName] = host
			}

			// Initialize Vars if nil
			if host.Vars == nil {
				host.Vars = make(map[string]interface{})
			}

			// Debug: log what we have in Vars
			m.logger.Debug("Host '%s' in group '%s': Vars=%+v, User=%s, Address=%s",
				hostName, groupName, host.Vars, host.User, host.Address)

			// Process Onigirazu-style variables from host.Vars
			if onigirazuHost, ok := host.Vars["onigirazu_host"].(string); ok && onigirazuHost != "" && !strings.Contains(onigirazuHost, "{{") && !strings.Contains(onigirazuHost, "{%") {
				m.logger.Debug("Setting host.Address from onigirazu_host: %s", onigirazuHost)
				host.Address = onigirazuHost
			}
			if onigirazuUser, ok := host.Vars["onigirazu_user"].(string); ok && onigirazuUser != "" && !strings.Contains(onigirazuUser, "{{") && !strings.Contains(onigirazuUser, "{%") {
				m.logger.Debug("Setting host.User from onigirazu_user: %s", onigirazuUser)
				host.User = onigirazuUser
			}
			if onigirazuPort, ok := host.Vars["onigirazu_port"].(int); ok && onigirazuPort > 0 {
				host.Port = onigirazuPort
			}
			if keyFile, ok := host.Vars["onigirazu_ssh_private_key_file"].(string); ok && keyFile != "" && !strings.Contains(keyFile, "{{") && !strings.Contains(keyFile, "{%") {
				m.logger.Debug("Found onigirazu_ssh_private_key_file: %s", keyFile)
				// Expand ~ to home directory
				if strings.HasPrefix(keyFile, "~/") {
					if homeDir, err := os.UserHomeDir(); err == nil {
						keyFile = filepath.Join(homeDir, keyFile[2:])
						m.logger.Debug("Expanded key file path to: %s", keyFile)
					}
				}
				host.KeyFile = keyFile
				m.logger.Debug("Set host.KeyFile to: %s", host.KeyFile)
			} else {
				m.logger.Debug("No onigirazu_ssh_private_key_file found in Vars for host %s", hostName)
			}
			if password, ok := host.Vars["onigirazu_password"].(string); ok && password != "" && !strings.Contains(password, "{{") && !strings.Contains(password, "{%") {
				host.Password = password
			}

			// Set default values
			if host.Name == "" {
				host.Name = hostName
			}
			if host.Address == "" {
				host.Address = hostName
			}
			// Store original port value before setting default
			if host.Vars == nil {
				host.Vars = make(map[string]interface{})
			}
			if _, set := host.Vars["_original_port"]; !set {
				host.Vars["_original_port"] = host.Port
			}
			if host.Port == 0 {
				host.Port = 22
			}

			// Log final host configuration
			m.logger.Debug("Final host configuration for '%s': Name=%s, Address=%s, Port=%d, User=%s, KeyFile=%s",
				hostName, host.Name, host.Address, host.Port, host.User, host.KeyFile)

			// Validate address format
			if net.ParseIP(host.Address) == nil {
				// Not an IP, check if it's a valid hostname
				if !m.isValidHostname(host.Address) {
					m.logger.Warn("Host '%s' in group '%s' has invalid address: %s",
						hostName, groupName, host.Address)
				}
			}
		}
	}

	return nil
}

// processGroupVariables processes and merges group variables
func (m *Manager) processGroupVariables(inventory *types.Inventory) {
	for _, group := range inventory.Groups {
		if group.Vars == nil {
			group.Vars = make(map[string]interface{})
		}

		// Add group metadata
		group.Vars["group_name"] = group.Name
		group.Vars["group_hosts"] = len(group.Hosts)
		group.Vars["group_children"] = len(group.Children)
	}
}

// getAllHosts returns all hosts from all groups
func (m *Manager) getAllHosts() []types.Host {
	// The play and hostvars both need this inventory. Avoid repeatedly
	// reallocating the full host slice as the snapshot grows.
	n := len(m.inventory.Hosts)
	if all := m.inventory.Groups["all"]; all != nil {
		n = len(all.Hosts)
	}
	hosts := make([]types.Host, 0, n)
	seen := make(map[string]bool, n)

	for _, group := range m.inventory.Groups {
		for _, host := range group.Hosts {
			if !seen[host.Name] {
				hosts = append(hosts, m.hostView(host))
				seen[host.Name] = true
			}
		}
	}

	return hosts
}

// getLocalhostHost returns localhost host configuration
func (m *Manager) getLocalhostHost() types.Host {
	return types.Host{
		Name:    "localhost",
		Address: "127.0.0.1",
		Port:    22,
		User:    "root",
		Vars:    map[string]interface{}{"onigirazu_connection": "local"},
	}
}

// getGroupHosts returns all hosts from a specific group
func (m *Manager) getGroupHosts(group *types.Group, groupName string) []types.Host {
	hosts := make([]types.Host, 0, len(group.Hosts))
	for _, host := range group.Hosts {
		hosts = append(hosts, m.hostView(host))
	}
	return hosts
}

// keepInheritedAliases keeps the spellings of a connection setting that groups
// used, now with the host's value: templates may refer to any of them.
func keepInheritedAliases(vars, inherited map[string]interface{}, host *types.Host) {
	var address, port, user, key interface{}
	if host.Address != "" && host.Address != host.Name {
		address = host.Address
	}
	if host.Port != 0 && host.Vars["_original_port"] != 0 {
		port = host.Port
	}
	if host.User != "" {
		user = host.User
	}
	if host.KeyFile != "" {
		key = host.KeyFile
	}
	for _, setting := range []struct {
		value   interface{}
		aliases []string
	}{
		{address, []string{"onigirazu_host", "ansible_host", "ansible_ssh_host"}},
		{user, []string{"onigirazu_user", "ansible_user", "ansible_ssh_user"}},
		{port, []string{"onigirazu_port", "ansible_port", "ansible_ssh_port"}},
		{key, []string{"onigirazu_ssh_private_key_file", "ansible_ssh_private_key_file", "ansible_private_key_file"}},
	} {
		value := setting.value
		for _, name := range setting.aliases {
			if own, ok := host.Vars[name]; ok {
				value = own
				break
			}
		}
		for _, name := range setting.aliases {
			_, had := inherited[name]
			if _, kept := vars[name]; had && !kept && value != nil {
				vars[name] = value
			}
		}
	}
}

// hostView returns a copy of a host with the variables of every group it
// belongs to: "all" first, then parent groups before their children (by
// depth, priority, then name), and the host's own variables over all of them. The same
// host gets the same variables whichever pattern selected it.
func (m *Manager) hostView(host *types.Host) types.Host {
	groups := m.orderedHostGroups(host.Name)

	merged := make(map[string]interface{})
	m.visitHostVariables(host, groups, func(_ string, _ *types.Host, vars map[string]interface{}) {
		for k, v := range vars {
			merged[k] = v
		}
	})
	hostCopy := *host
	hostCopy.InventorySnapshot = true
	// Apply the selected entry last, clearing inherited aliases for each
	// connection field it sets, just as when merging inventory sources.
	overlay := types.Host{Vars: maps.Clone(merged)}
	overlay.MergeInventoryHost(host.Name, host)
	hostCopy.Vars = overlay.Vars
	keepInheritedAliases(hostCopy.Vars, merged, host)
	if original, ok := host.Vars["_original_port"]; ok {
		hostCopy.Vars["_original_port"] = original
	}

	connectionVars := make(map[string]interface{}, len(hostCopy.Vars))
	for name, value := range hostCopy.Vars {
		connectionVars[name] = value
	}
	overrides := make(map[string]interface{}, len(m.connOverrides))
	for name, value := range m.connOverrides {
		switch name {
		case "ansible_ssh_common_args", "ansible_ssh_extra_args":
			connectionVars[name] = value
		default:
			overrides[name] = value
		}
	}
	data := m.runtimeVars[host.Name].Latest
	if len(m.literalOverrides) > 0 {
		data = make(map[string]interface{})
		maps.Copy(data, m.runtimeVars[host.Name].Latest)
		for k, v := range m.connOverrides {
			if m.literalOverrides[k] {
				data[k] = v
			}
		}
	}
	applyGroupConnectionVars(&hostCopy, host, renderInventoryConnections(connectionVars, hostCopy.Vars, data, m.extraVars))
	if host.InventoryFields["insecure_ignore_host_key"] {
		hostCopy.InsecureIgnoreHostKey = host.InsecureIgnoreHostKey
	}
	if len(overrides) > 0 {
		empty := types.Host{Name: host.Name, Vars: map[string]interface{}{}}
		applyGroupConnectionVars(&hostCopy, &empty, renderInventoryConnections(overrides, hostCopy.Vars, data, m.extraVars))
	}

	names := append([]string(nil), groups...)
	sort.Strings(names)
	hostCopy.Vars["group_names"] = names
	return hostCopy
}

// orderedHostGroups is shared by the engine's host view and provenance.
func (m *Manager) orderedHostGroups(hostName string) []string {
	groups := make([]string, 0)
	for name, group := range m.inventory.Groups {
		if _, ok := group.Hosts[hostName]; ok && name != "all" {
			groups = append(groups, name)
		}
	}
	depth := make(map[string]int)
	var depthOf func(string, int) int
	depthOf = func(g string, guard int) int {
		if d, ok := depth[g]; ok {
			return d
		}
		d := 0
		if guard < 64 { // cycles are reported elsewhere; do not loop here
			for _, parent := range m.groupParents[g] {
				// Every root is implicitly a child of all, even across sources.
				if parent == "all" {
					continue
				}
				if pd := depthOf(parent, guard+1) + 1; pd > d {
					d = pd
				}
			}
		}
		depth[g] = d
		return d
	}
	priority := func(group string) int {
		if n, ok := m.groupPriorities[group]; ok {
			return n
		}
		return 1 // Groups created during a play have no inventory priority.
	}
	sort.Slice(groups, func(i, j int) bool {
		di, dj := depthOf(groups[i], 0), depthOf(groups[j], 0)
		if di != dj {
			return di < dj
		}
		if a, b := priority(groups[i]), priority(groups[j]); a != b {
			return a < b
		}
		return groups[i] < groups[j]
	})

	return groups
}

// visitHostVariables visits group variables and then the host definitions in
// engine order. The selected host's own variables are applied last by callers.
func (m *Manager) visitHostVariables(host *types.Host, groups []string, visit func(string, *types.Host, map[string]interface{})) {
	visit("all", nil, m.groupVars["all"])
	for _, g := range groups {
		visit(g, nil, m.groupVars[g])
	}
	for _, g := range groups {
		if entry := m.inventory.Groups[g].Hosts[host.Name]; entry != nil {
			visit("", entry, entry.Vars)
		}
	}
}

// groupVar is the first of the names a group variable is set under:
// onigirazu_x, ansible_x, or the plain name of the JSON/TOML format
func groupVar(vars map[string]interface{}, names ...string) (interface{}, bool) {
	for _, n := range names {
		if v, ok := vars[n]; ok && v != nil && fmt.Sprint(v) != "" {
			return v, true
		}
	}
	return nil, false
}

// applyGroupConnectionVars fills connection fields the host leaves at their
// defaults from group variables (ansible_user in group_vars/all, ...)
func applyGroupConnectionVars(hostCopy, host *types.Host, vars map[string]interface{}) {
	if v, ok := groupVar(vars, "onigirazu_host", "ansible_host", "ansible_ssh_host", "address"); ok && (host.Address == "" || host.Address == host.Name) {
		hostCopy.Address = fmt.Sprint(v)
	}
	if v, ok := groupVar(vars, "onigirazu_user", "ansible_user", "ansible_ssh_user", "user"); ok && host.User == "" {
		hostCopy.User = fmt.Sprint(v)
	}
	if v, ok := groupVar(vars, "onigirazu_port", "ansible_port", "ansible_ssh_port", "port"); ok {
		origPort, hasOrig := host.Vars["_original_port"].(int)
		if (hasOrig && origPort == 0) || (!hasOrig && (host.Port == 0 || host.Port == 22)) {
			if port, err := strconv.Atoi(fmt.Sprint(v)); err == nil && port > 0 {
				hostCopy.Port = port
			}
		}
	}
	if v, ok := groupVar(vars, "onigirazu_password", "ansible_password", "ansible_ssh_pass", "ansible_ssh_password", "password"); ok && host.Password == "" {
		hostCopy.Password = fmt.Sprint(v)
	}
	if v, ok := groupVar(vars, "onigirazu_ssh_private_key_file", "ansible_ssh_private_key_file", "ansible_private_key_file", "key_file"); ok && host.KeyFile == "" {
		hostCopy.KeyFile = fmt.Sprint(v)
	}
	if v, ok := groupVar(vars, "onigirazu_become_password", "ansible_become_password", "ansible_become_pass", "ansible_sudo_pass"); ok && host.BecomePassword == "" {
		hostCopy.BecomePassword = fmt.Sprint(v)
	}
	if v, ok := groupVar(vars, "ansible_ssh_common_args", "ansible_ssh_extra_args"); ok && strings.Contains(fmt.Sprint(v), "StrictHostKeyChecking=no") {
		hostCopy.InsecureIgnoreHostKey = true
	}
	// both kinds of arguments, as ssh gets them
	var sshArgs []string
	hasSSHArgs := false
	for _, name := range []string{"ansible_ssh_common_args", "ansible_ssh_extra_args"} {
		if v, ok := vars[name]; ok && v != nil {
			hasSSHArgs = true
			if arg := strings.TrimSpace(fmt.Sprint(v)); arg != "" {
				sshArgs = append(sshArgs, arg)
			}
		}
	}
	if hasSSHArgs && host.SSHArgs == "" {
		hostCopy.SSHArgs = strings.Join(sshArgs, " ")
	}
	// true, or "true"/"yes" once rendered or read from INI
	if v, ok := groupVar(vars, "insecure_ignore_host_key", "onigirazu_insecure_ignore_host_key"); ok && !host.InsecureIgnoreHostKey {
		switch strings.ToLower(fmt.Sprint(v)) {
		case "true", "yes", "1":
			hostCopy.InsecureIgnoreHostKey = true
		}
	}
}

// getHostsByPattern returns hosts matching a pattern
func (m *Manager) getHostsByPattern(pattern string) []types.Host {
	hosts := make([]types.Host, 0)
	seen := make(map[string]bool)

	for _, group := range m.inventory.Groups {
		for _, host := range group.Hosts {
			if !seen[host.Name] && m.matchPattern(host.Name, pattern) {
				hosts = append(hosts, m.hostView(host))
				seen[host.Name] = true
			}
		}
	}

	return hosts
}

// matchPattern checks if a string matches a pattern (supports wildcards)
func (m *Manager) matchPattern(str, pattern string) bool {
	// Simple wildcard matching
	if pattern == "*" {
		return true
	}

	if strings.Contains(pattern, "*") {
		// Convert wildcard pattern to regex-like matching
		parts := strings.Split(pattern, "*")
		if len(parts) == 2 {
			prefix, suffix := parts[0], parts[1]
			return strings.HasPrefix(str, prefix) && strings.HasSuffix(str, suffix)
		}
	}

	return str == pattern
}

// applyHostFilters applies all host filters
func (m *Manager) applyHostFilters(hosts []types.Host) []types.Host {
	if len(m.hostFilters) == 0 {
		return hosts
	}

	filtered := make([]types.Host, 0)
	for _, host := range hosts {
		include := true
		for _, filter := range m.hostFilters {
			if !filter(&host) {
				include = false
				break
			}
		}
		if include {
			filtered = append(filtered, host)
		}
	}

	return filtered
}

// applyGroupFilters applies all group filters
func (m *Manager) applyGroupFilters(groups map[string]*types.Group) map[string]*types.Group {
	if len(m.groupFilters) == 0 {
		return groups
	}

	filtered := make(map[string]*types.Group)
	for name, group := range groups {
		include := true
		for _, filter := range m.groupFilters {
			if !filter(group) {
				include = false
				break
			}
		}
		if include {
			filtered[name] = group
		}
	}

	return filtered
}

// getTotalHostCount returns total number of unique hosts
func (m *Manager) getTotalHostCount() int {
	if m.inventory == nil {
		return 0
	}

	seen := make(map[string]bool)
	count := 0

	for _, group := range m.inventory.Groups {
		for hostName := range group.Hosts {
			if !seen[hostName] {
				seen[hostName] = true
				count++
			}
		}
	}

	return count
}

// getGroupStats returns statistics for each group
func (m *Manager) getGroupStats() map[string]interface{} {
	stats := make(map[string]interface{})

	for groupName, group := range m.inventory.Groups {
		stats[groupName] = map[string]interface{}{
			"hosts":    len(group.Hosts),
			"children": len(group.Children),
			"vars":     len(group.Vars),
		}
	}

	return stats
}

// testHostConnectivity tests connectivity to a host
func (m *Manager) testHostConnectivity(ctx context.Context, host *types.Host, timeout time.Duration) error {
	// Use net.JoinHostPort to properly handle both IPv4 and IPv6 addresses
	address := net.JoinHostPort(host.Address, fmt.Sprintf("%d", host.Port))

	conn, err := net.DialTimeout("tcp", address, timeout)
	if err != nil {
		return fmt.Errorf("failed to connect to %s: %w", address, err)
	}
	defer conn.Close()

	return nil
}

// isValidHostname checks if a string is a valid hostname
func (m *Manager) isValidHostname(hostname string) bool {
	if len(hostname) == 0 || len(hostname) > 253 {
		return false
	}

	// Check for valid characters
	for _, char := range hostname {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (char < '0' || char > '9') && char != '-' && char != '.' {
			return false
		}
	}

	return true
}

// ListHosts returns a sorted list of all host names
func (m *Manager) ListHosts() []string {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	if m.inventory == nil {
		return []string{}
	}

	seen := make(map[string]bool)
	var names []string

	for _, group := range m.inventory.Groups {
		for hostName := range group.Hosts {
			if !seen[hostName] {
				names = append(names, hostName)
				seen[hostName] = true
			}
		}
	}

	sort.Strings(names)
	return names
}

// ListGroups returns a sorted list of all group names
func (m *Manager) ListGroups() []string {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	if m.inventory == nil {
		return []string{}
	}

	names := make([]string, 0, len(m.inventory.Groups))
	for groupName := range m.inventory.Groups {
		names = append(names, groupName)
	}

	sort.Strings(names)
	return names
}

// GetHostGroups returns all groups that contain the specified host
func (m *Manager) GetHostGroups(hostName string) []string {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	if m.inventory == nil {
		return []string{}
	}

	groups := make([]string, 0)
	for groupName, group := range m.inventory.Groups {
		if _, exists := group.Hosts[hostName]; exists {
			groups = append(groups, groupName)
		}
	}

	sort.Strings(groups)
	return groups
}

// GetGroupHierarchy returns the full hierarchy of a group including all parent and child groups
func (m *Manager) GetGroupHierarchy(groupName string) (*GroupHierarchy, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	if m.inventory == nil {
		return nil, fmt.Errorf("no inventory loaded")
	}

	group, exists := m.inventory.Groups[groupName]
	if !exists {
		return nil, fmt.Errorf("group '%s' not found", groupName)
	}

	hierarchy := &GroupHierarchy{
		Name:     groupName,
		Children: make([]string, len(group.Children)),
		Parents:  m.findParentGroups(groupName),
		Hosts:    make([]string, 0, len(group.Hosts)),
	}

	copy(hierarchy.Children, group.Children)

	for hostName := range group.Hosts {
		hierarchy.Hosts = append(hierarchy.Hosts, hostName)
	}

	sort.Strings(hierarchy.Children)
	sort.Strings(hierarchy.Parents)
	sort.Strings(hierarchy.Hosts)

	return hierarchy, nil
}

// findParentGroups finds all groups that have the specified group as a child
func (m *Manager) findParentGroups(childGroupName string) []string {
	parents := make([]string, 0)

	for groupName, group := range m.inventory.Groups {
		for _, child := range group.Children {
			if child == childGroupName {
				parents = append(parents, groupName)
				break
			}
		}
	}

	return parents
}

// IsHostInGroup checks if a host belongs to a group (including through inheritance)
func (m *Manager) IsHostInGroup(hostName, groupName string) bool {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	if m.inventory == nil {
		return false
	}

	group, exists := m.inventory.Groups[groupName]
	if !exists {
		return false
	}

	_, found := group.Hosts[hostName]
	return found
}

// GetAllHostsInGroup returns all hosts in a group including hosts from child groups
func (m *Manager) GetAllHostsInGroup(groupName string) ([]string, error) {
	m.mutex.RLock()
	defer m.mutex.RUnlock()

	if m.inventory == nil {
		return nil, fmt.Errorf("no inventory loaded")
	}

	group, exists := m.inventory.Groups[groupName]
	if !exists {
		return nil, fmt.Errorf("group '%s' not found", groupName)
	}

	hostSet := make(map[string]bool)
	m.collectHostsRecursive(group, hostSet)

	hosts := make([]string, 0, len(hostSet))
	for hostName := range hostSet {
		hosts = append(hosts, hostName)
	}

	sort.Strings(hosts)
	return hosts, nil
}

// collectHostsRecursive recursively collects all hosts from a group and its children
func (m *Manager) collectHostsRecursive(group *types.Group, hostSet map[string]bool) {
	for hostName := range group.Hosts {
		hostSet[hostName] = true
	}

	for _, childName := range group.Children {
		if childGroup, exists := m.inventory.Groups[childName]; exists {
			m.collectHostsRecursive(childGroup, hostSet)
		}
	}
}

// GroupHierarchy represents the hierarchy information for a group
type GroupHierarchy struct {
	Name     string
	Parents  []string
	Children []string
	Hosts    []string
}

// sortHosts puts hosts in inventory order (as Ansible runs them), hosts the
// inventory lists only in groups after, by name; batches and the canary are
// then the same on every run
func (m *Manager) sortHosts(hosts []types.Host) {
	order := make(map[string]int, len(m.inventory.Hosts))
	for i, h := range m.inventory.Hosts {
		if _, ok := order[h.Name]; !ok {
			order[h.Name] = i
		}
	}
	rank := func(name string) int {
		if i, ok := order[name]; ok {
			return i
		}
		return len(order)
	}
	sort.SliceStable(hosts, func(i, j int) bool {
		ri, rj := rank(hosts[i].Name), rank(hosts[j].Name)
		if ri != rj {
			return ri < rj
		}
		return hosts[i].Name < hosts[j].Name
	})
}

// connectionVarNames are the variables that set how a host is reached
var connectionVarNames = []string{
	"ansible_host", "ansible_ssh_host", "ansible_user", "ansible_ssh_user", "ansible_port", "ansible_ssh_port",
	"ansible_password", "ansible_ssh_pass", "ansible_ssh_password", "ansible_ssh_private_key_file", "ansible_private_key_file",
	"ansible_become_password", "ansible_become_pass", "ansible_sudo_pass",
	"ansible_ssh_common_args", "ansible_ssh_extra_args",
	"onigirazu_host", "onigirazu_user", "onigirazu_port", "onigirazu_password",
	"onigirazu_ssh_private_key_file", "onigirazu_become_password",
}

// IsConnectionVar reports whether a variable sets a scalar connection field.
func IsConnectionVar(name string) bool { return slices.Contains(connectionVarNames, name) }

// SetConnectionOverrides takes the connection variables of the extra vars
// (-e ansible_user=deploy): as in Ansible they win over the inventory
func (m *Manager) SetConnectionOverrides(extraVars map[string]interface{}) {
	m.SetConnectionSources(extraVars, nil)
}

// SetConnectionSources records which connection overrides came from callers.
func (m *Manager) SetConnectionSources(extraVars map[string]interface{}, literal map[string]bool) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.literalOverrides = literal
	m.connOverrides = nil
	m.extraVars = make(map[string]interface{}, len(extraVars))
	for name, value := range extraVars {
		m.extraVars[name] = value
	}
	for _, name := range connectionVarNames {
		if v, ok := extraVars[name]; ok {
			if m.connOverrides == nil {
				m.connOverrides = map[string]interface{}{}
			}
			m.connOverrides[name] = v
		}
	}
}

// connectionTemplates renders the templated connection variables
// (ansible_port: "{{ ssh_port }}")
var connectionTemplates = template.NewEngine()

// renderConnectionVars returns vars with its templated connection variables
// rendered with the host's variables; the rest is left as it is
func renderConnectionVars(vars, hostVars map[string]interface{}, extraVars ...map[string]interface{}) map[string]interface{} {
	return renderInventoryConnections(vars, hostVars, nil, extraVars...)
}

func renderInventoryConnections(vars, hostVars, runtime map[string]interface{}, extraVars ...map[string]interface{}) map[string]interface{} {
	renderVars := make(map[string]interface{}, len(hostVars))
	for name, value := range hostVars {
		renderVars[name] = value
	}
	for _, extras := range extraVars {
		for name, value := range extras {
			renderVars[name] = value
		}
	}
	var out map[string]interface{}
	for _, name := range connectionVarNames {
		s, ok := vars[name].(string)
		if !ok || !(strings.Contains(s, "{{") || strings.Contains(s, "{%")) {
			continue
		}
		if runtime[name] == s {
			continue
		}
		rendered, err := connectionTemplates.Render(context.Background(), s, renderVars)
		if out == nil {
			out = make(map[string]interface{}, len(vars))
			for k, v := range vars {
				out[k] = v
			}
		}
		if err != nil {
			delete(out, name)
			continue
		}
		out[name] = strings.TrimSpace(rendered)
		switch name {
		case "onigirazu_password", "ansible_password", "ansible_ssh_pass", "ansible_ssh_password", "onigirazu_become_password", "ansible_become_password", "ansible_become_pass", "ansible_sudo_pass":
			logger.Redact(strings.TrimSpace(rendered))
		}
	}
	if out == nil {
		return vars
	}
	return out
}
