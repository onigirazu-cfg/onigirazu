package inventory

import (
	"cmp"
	"context"
	"fmt"
	"iter"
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

	"github.com/onigirazu-cfg/onigirazu/internal/hostpattern"
	"github.com/onigirazu-cfg/onigirazu/internal/interfaces"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/ssh"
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
	groupVars    map[string]map[string]interface{}
	groupParents map[string][]string
	runtimeVars  map[string]RuntimeValues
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

	hosts, err := m.hostsForPattern(pattern)
	if err != nil {
		return nil, err
	}

	// Apply filters
	filteredHosts := m.applyHostFilters(hosts)
	m.sortHosts(filteredHosts)

	m.logger.Debug("Found %d hosts matching pattern '%s'", len(filteredHosts), pattern)
	return filteredHosts, nil
}

func (m *Manager) hostsForPattern(pattern string) ([]types.Host, error) {
	pattern = strings.TrimSpace(pattern)
	switch pattern {
	case "all":
		return m.getAllHosts(), nil
	case "localhost":
		// the key of a group may be another name
		for _, h := range allEntries(m.inventory.Groups) {
			if h.Name == "localhost" {
				return []types.Host{m.hostView(h)}, nil
			}
		}
		return []types.Host{m.implicitLocalhost()}, nil
	}
	if group := m.inventory.Groups[pattern]; group != nil {
		return m.getGroupHosts(group), nil
	}
	for h := range hostEntries(m.inventory.Groups, pattern) {
		// the key of a group may be another name; a comma always separates names
		if h.Name == pattern && !strings.Contains(pattern, ",") {
			return []types.Host{m.hostView(h)}, nil
		}
	}

	// Select names before resolving variables and connection settings.
	byName := map[string]*types.Host{}
	for _, h := range allEntries(m.inventory.Groups) {
		if byName[h.Name] == nil {
			byName[h.Name] = h
		}
	}
	compare := m.hostOrder()
	names := slices.SortedFunc(maps.Keys(byName), compare)
	groups := map[string][]string{"all": names}
	for name, g := range m.inventory.Groups {
		if name != "all" {
			members := make([]string, 0, len(g.Hosts))
			for _, h := range g.Hosts {
				members = append(members, h.Name)
			}
			slices.SortFunc(members, compare)
			groups[name] = members
		}
	}
	inv := hostpattern.Inventory{Hosts: names, Groups: groups}
	// Only a literal localhost can add the implicit host.
	local := strings.Contains(pattern, "localhost") && slices.Contains(inv.Parts(pattern), "localhost")
	if local {
		groups["localhost"] = []string{"localhost"}
	}
	selected, err := hostpattern.Select(pattern, inv)
	if err != nil {
		return nil, err
	}
	// The first group that names a host gives its entry, as the group alone does.
	// After "all" every host has one.
	named := map[string]bool{}
	for _, part := range inv.Parts(pattern) {
		if part == "all" {
			break
		}
		if g := m.inventory.Groups[part]; g != nil {
			for _, h := range g.Hosts {
				if !named[h.Name] {
					named[h.Name] = true
					byName[h.Name] = h
				}
			}
		}
	}
	hosts := make([]types.Host, 0, len(selected))
	for _, name := range selected {
		if name == "localhost" && byName[name] == nil {
			hosts = append(hosts, m.implicitLocalhost())
		} else {
			hosts = append(hosts, m.hostView(byName[name]))
		}
	}
	return hosts, nil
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
			if hostpattern.Glob(pattern, name) {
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
			if _, ok := host.HostLine[types.LoginInName]; ok {
				host.HostLine[types.LoginInName] = user
			}
			for _, name := range ConnectionNames["ansible_user"] {
				if _, ok := host.HostLine[name]; ok {
					host.HostLine[name] = user
				}
				if _, ok := vars[name]; ok {
					host.Vars[name] = user
				}
			}
		}
		if keyFile != "" {
			host.KeyFile = keyFile
			for _, name := range ConnectionNames["ansible_ssh_private_key_file"] {
				if _, ok := host.HostLine[name]; ok {
					host.HostLine[name] = keyFile
				}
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

// processInventory processes and validates inventory
func (m *Manager) processInventory(inventory *types.Inventory) error {
	if inventory.AnsibleGroupsOnly {
		return fmt.Errorf("no valid hosts found in Ansible inventory")
	}
	m.groupVars = make(map[string]map[string]interface{}, len(inventory.Groups))
	m.groupParents = make(map[string][]string)
	for name, group := range inventory.Groups {
		own := make(map[string]interface{}, len(group.Vars))
		for k, v := range group.Vars {
			own[k] = v
		}
		m.groupVars[name] = own
		for _, child := range group.Children {
			m.groupParents[child] = append(m.groupParents[child], name)
		}
	}

	// Resolve group inheritance
	if err := m.resolveGroupInheritance(inventory); err != nil {
		return fmt.Errorf("failed to resolve group inheritance: %w", err)
	}

	// Validate host connectivity information
	if err := m.validateHosts(inventory); err != nil {
		return fmt.Errorf("host validation failed: %w", err)
	}

	// Process group variables
	m.processGroupVariables(inventory)

	return nil
}

// resolveGroupInheritance resolves parent-child relationships between groups
func (m *Manager) resolveGroupInheritance(inventory *types.Inventory) error {
	visiting := make(map[string]int)
	var path []string

	// Resolve inheritance using topological sort
	resolved := make(map[string]bool)
	var resolve func(string) error

	resolve = func(groupName string) error {
		if resolved[groupName] {
			return nil
		}

		if i, ok := visiting[groupName]; ok {
			return fmt.Errorf("inventory group cycle: %s -> %s", strings.Join(path[i:], " -> "), groupName)
		}

		group, exists := inventory.Groups[groupName]
		if !exists {
			if m.lenient {
				m.logger.Warn("Group '%s' not found during inheritance resolution", groupName)
				return nil
			}
			return fmt.Errorf("group '%s' not found", groupName)
		}

		visiting[groupName] = len(path)
		path = append(path, groupName)
		defer func() {
			delete(visiting, groupName)
			path = path[:len(path)-1]
		}()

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
					if group.KeptChildren[childName] && (host == nil || !host.Kept) {
						kept := types.Host{}
						if host == nil {
							host = m.findHostInOtherGroups(inventory, hostName, "")
						}
						if host != nil {
							kept = *host
						}
						kept.Kept = true
						host = &kept
					}
					if own, exists := group.Hosts[hostName]; !exists || (own != nil && own.Kept && host != nil && !host.Kept) {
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
	for host, name := range hostEntries(inventory.Groups, hostName) {
		if name != excludeGroup {
			return host
		}
	}
	return nil
}

// hostEntries yields the entries of one host with their groups in groupOrder,
// those kept from an earlier source last.
func hostEntries(groups map[string]*types.Group, hostName string) iter.Seq2[*types.Host, string] {
	return func(yield func(*types.Host, string) bool) {
		names := groupOrder(groups)
		for _, kept := range []bool{false, true} {
			for _, name := range names {
				if host := groups[name].Hosts[hostName]; host != nil && host.Kept == kept && !yield(host, name) {
					return
				}
			}
		}
	}
}

// allEntries yields every entry of every group in the same order.
func allEntries(groups map[string]*types.Group) iter.Seq2[string, *types.Host] {
	return func(yield func(string, *types.Host) bool) {
		names := groupOrder(groups)
		for _, kept := range []bool{false, true} {
			for _, name := range names {
				for key, host := range groups[name].Hosts {
					if host.Kept == kept && !yield(key, host) {
						return
					}
				}
			}
		}
	}
}

// groupOrder lists the group names sorted, "all" last: its entry of a host is
// often the bare one.
func groupOrder(groups map[string]*types.Group) []string {
	names := slices.Sorted(maps.Keys(groups))
	if i := slices.Index(names, "all"); i >= 0 {
		names = append(slices.Delete(names, i, i+1), "all")
	}
	return names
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
					hostCopy.Kept = false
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
						Vars:    make(map[string]interface{}),
					}
				}
				group.Hosts[hostName] = host
			}

			// Initialize Vars if nil
			if host.Vars == nil {
				host.Vars = make(map[string]interface{})
			}

			redactPasswords(host.Vars)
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
	redactPasswords(inventory.LocalhostVars)
	for _, group := range inventory.Groups {
		if group.Vars == nil {
			group.Vars = make(map[string]interface{})
		}

		redactPasswords(group.Vars)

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

	for _, host := range allEntries(m.inventory.Groups) {
		if !seen[host.Name] {
			hosts = append(hosts, m.hostView(host))
			seen[host.Name] = true
		}
	}

	return hosts
}

// implicitLocalhost is a localhost that is not in the inventory: always this
// machine, with the variables of "all" and of host_vars/localhost
func (m *Manager) implicitLocalhost() types.Host {
	h := m.hostView(&types.Host{Name: "localhost", Vars: m.inventory.LocalhostVars})
	h.ImplicitLocalhost = true
	h.Address, h.Port = "127.0.0.1", 22
	h.Vars["group_names"] = []any{}
	if h.User == "" {
		h.User = "root"
	}
	// The engine resolves the address and port again from these variables.
	h.Vars["onigirazu_host"], h.Vars["onigirazu_port"] = h.Address, h.Port
	h.Vars["onigirazu_connection"], h.Vars["ansible_connection"] = "local", "local"
	return h
}

// getGroupHosts returns all hosts from a specific group
func (m *Manager) getGroupHosts(group *types.Group) []types.Host {
	hosts := make([]types.Host, 0, len(group.Hosts))
	for _, host := range group.Hosts {
		hosts = append(hosts, m.hostView(host))
	}
	return hosts
}

// hostView returns a copy of a host with the variables of every group it
// belongs to: "all" first, then parent groups before their children (by
// depth, then name), and the host's own variables over all of them. The same
// host gets the same variables whichever pattern selected it.
func (m *Manager) hostView(host *types.Host) types.Host {
	groups := m.orderedHostGroups(host.Name)

	merged := make(map[string]interface{})
	lineSecrets := make(map[string]interface{})
	m.visitHostVariables(host, groups, func(_ string, _ *types.Host, vars map[string]interface{}) {
		for k, v := range vars {
			if secret, ok := v.(hostLineSecret); ok {
				delete(merged, k)
				lineSecrets[k] = secret.value
				continue
			}
			merged[k] = v
		}
	})
	hostCopy := *host
	hostCopy.InventorySnapshot = true
	hostCopy.Kept = false
	hostCopy.Vars = make(map[string]interface{}, len(host.Vars))
	for k, v := range merged {
		hostCopy.Vars[k] = v
	}
	for k, v := range host.Vars {
		hostCopy.Vars[k] = v
	}
	// host_vars and other definitions of the host win over its line
	for name := range lineSecrets {
		if _, ok := hostCopy.Vars[name]; ok {
			delete(lineSecrets, name)
		}
	}
	maps.Copy(lineSecrets, host.ConnectionSecrets)
	if len(lineSecrets) > 0 {
		hostCopy.ConnectionSecrets = lineSecrets
	}

	hostCopy.HostLine = competingHostLine(host, hostCopy.Vars, lineSecrets)
	connectionVars := make(map[string]interface{}, len(hostCopy.Vars))
	maps.Copy(connectionVars, hostCopy.HostLine)
	maps.Copy(connectionVars, hostCopy.Vars)
	maps.Copy(connectionVars, lineSecrets)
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
	applyGroupConnectionVars(&hostCopy, host, renderInventoryConnections(connectionVars, connectionVars, data, m.extraVars))
	if len(overrides) > 0 {
		empty := types.Host{Name: host.Name, Vars: map[string]interface{}{}}
		applyGroupConnectionVars(&hostCopy, &empty, renderInventoryConnections(overrides, connectionVars, data, m.extraVars))
	}

	names := append([]string(nil), groups...)
	sort.Strings(names)
	hostCopy.Vars["group_names"] = names
	return hostCopy
}

// ConnectionNames lists connection aliases in priority order.
var ConnectionNames = types.ConnectionNames

// passwordNames are the variables whose values stay out of listings and logs.
func passwordNames() []string {
	return slices.Concat(ConnectionNames["ansible_password"], ConnectionNames["ansible_become_password"], []string{"password", "routeros_api_password", "onigirazu_ssh_pass", "onigirazu_become_pass"})
}

// redactPasswords hides the literal passwords among the variables in all logs.
func redactPasswords(vars map[string]interface{}) {
	for _, name := range passwordNames() {
		if v := fmt.Sprint(vars[name]); vars[name] != nil && !strings.Contains(v, "{{") && !strings.Contains(v, "{%") {
			logger.Redact(v)
		}
	}
}

// hostLineSecret takes the place of a group's password that an INI host line
// replaces: the value is for the connection only, out of the variables.
type hostLineSecret struct{ value interface{} }

// isTemplate tells whether a value is rendered before the connection.
func isTemplate(value interface{}) bool {
	text, ok := value.(string)
	return ok && (strings.Contains(text, "{{") || strings.Contains(text, "{%"))
}

// competingHostLine is the part of the host line that has to be compared with
// variables or rendered: without that the fields of the host decide.
func competingHostLine(host *types.Host, vars, secrets map[string]interface{}) map[string]interface{} {
	line := maps.Clone(host.HostLine)
	for alias := range host.HostLine {
		setting, _ := types.ConnectionSetting(alias)
		if !slices.ContainsFunc(ConnectionNames[setting], func(name string) bool {
			return vars[name] != nil || secrets[name] != nil || isTemplate(host.HostLine[name])
		}) {
			delete(line, alias)
		}
	}
	return line
}

// hostLineVars replaces existing group names without adding fields to task variables.
func (m *Manager) hostLineVars(host *types.Host, groups []string) map[string]interface{} {
	vars := make(map[string]interface{})
	login, byLogin := host.HostLine[types.LoginInName]
	if _, named := groupVar(host.Vars, ConnectionNames["ansible_user"]...); named {
		byLogin = false
	}
	for setting, names := range ConnectionNames {
		// a name takes the line's value for it or for the nearest stronger one
		alias, value := "", interface{}(nil)
		if byLogin && setting == "ansible_user" {
			alias, value = types.LoginInName, login
		}
		for _, name := range names {
			if v, ok := host.HostLine[name]; ok {
				alias, value = name, v
			}
			// a name among the host's variables wins by itself
			if _, visible := host.Vars[alias]; alias == "" || visible {
				continue
			}
			// a template may refer to the other names of the setting
			if alias != name && alias != types.LoginInName && isTemplate(value) {
				continue
			}
			var old interface{}
			found := false
			for _, g := range append([]string{"all"}, groups...) {
				if v, ok := m.groupVars[g][name]; ok {
					old, found = v, true
				}
			}
			if !found {
				continue
			}
			switch setting {
			case "ansible_password", "ansible_become_password":
				vars[name] = hostLineSecret{value}
			default:
				vars[name] = value
				if _, text := old.(string); text {
					vars[name] = fmt.Sprint(value) // tasks keep the type they had
				}
			}
		}
	}
	return vars
}

// orderedHostGroups is shared by the engine's host view and provenance.
func (m *Manager) orderedHostGroups(hostName string) []string {
	groups := make([]string, 0)
	for name, group := range m.inventory.Groups {
		if _, ok := group.Hosts[hostName]; ok && name != "all" {
			groups = append(groups, name)
		}
	}
	sortByDepth(groups, m.groupParents)
	return groups
}

// sortByDepth orders groups as their variables are applied: by inheritance
// depth, so that a child comes after its parents, then by name.
func sortByDepth(groups []string, parents map[string][]string) {
	// "all" is above every group, whether or not a source says so
	depth := map[string]int{"all": -1}
	var depthOf func(string, int) int
	depthOf = func(g string, guard int) int {
		if d, ok := depth[g]; ok {
			return d
		}
		d := 0
		if guard < 64 { // cycles are reported elsewhere; do not loop here
			for _, parent := range parents[g] {
				if pd := depthOf(parent, guard+1) + 1; pd > d {
					d = pd
				}
			}
		}
		depth[g] = d
		return d
	}
	sort.Slice(groups, func(i, j int) bool {
		di, dj := depthOf(groups[i], 0), depthOf(groups[j], 0)
		if di != dj {
			return di < dj
		}
		return groups[i] < groups[j]
	})
}

// visitHostVariables visits group variables and then the host definitions in
// engine order. The selected host's own variables are applied last by callers.
func (m *Manager) visitHostVariables(host *types.Host, groups []string, visit func(string, *types.Host, map[string]interface{})) {
	visit("all", nil, m.groupVars["all"])
	for _, g := range groups {
		visit(g, nil, m.groupVars[g])
	}
	// group_vars files come after everything written in the inventory
	files := func(g string) []map[string]interface{} {
		if group := m.inventory.Groups[g]; group != nil {
			return group.FileVars
		}
		return nil
	}
	for _, vars := range files("all") {
		visit("all", nil, vars)
	}
	// a later directory wins for all groups, so the files next to the playbook
	// override those next to the inventory, those of child groups too
	for dir, left := 0, true; left; dir++ {
		left = false
		for _, g := range groups {
			if vars := files(g); dir < len(vars) {
				left = true
				visit(g, nil, vars[dir])
			}
		}
	}
	if line := m.hostLineVars(host, groups); len(line) > 0 {
		visit("", host, line)
	}
	for _, g := range groups {
		if entry := m.inventory.Groups[g].Hosts[host.Name]; entry != nil && entry.Kept == host.Kept {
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

// Native fields take precedence. Ansible and INI fields mirror variables.
func applyGroupConnectionVars(hostCopy, host *types.Host, vars map[string]interface{}) {
	fromVars := host.AnsibleHost || host.HostLine != nil
	// the plain names (user, port, ...) only fill what the host leaves open
	connectionVar := func(setting string, unset bool, plain ...string) (any, bool) {
		if fromVars || unset {
			if value, ok := groupVar(vars, ConnectionNames[setting]...); ok {
				return value, true
			}
		}
		if unset {
			return groupVar(vars, plain...)
		}
		return nil, false
	}
	if v, ok := connectionVar("ansible_host", host.Address == "" || host.Address == host.Name, "address"); ok {
		hostCopy.Address = fmt.Sprint(v)
	}
	if v, ok := connectionVar("ansible_user", host.User == "", "user"); ok {
		hostCopy.User = fmt.Sprint(v)
	}
	origPort, hasOrig := host.Vars["_original_port"].(int)
	unsetPort := hasOrig && origPort == 0 || !hasOrig && (host.Port == 0 || host.Port == 22)
	if v, ok := connectionVar("ansible_port", unsetPort && !host.ListDefault, "port"); ok {
		if port, err := strconv.Atoi(fmt.Sprint(v)); err == nil && port > 0 {
			hostCopy.Port = port
			hostCopy.Vars["_original_port"] = port
		}
	}
	if v, ok := connectionVar("ansible_password", host.Password == "", "password"); ok {
		hostCopy.Password = fmt.Sprint(v)
	}
	if v, ok := connectionVar("ansible_ssh_private_key_file", host.KeyFile == "", "key_file"); ok {
		hostCopy.KeyFile = fmt.Sprint(v)
		if vars["onigirazu_ssh_private_key_file"] == hostCopy.KeyFile && strings.HasPrefix(hostCopy.KeyFile, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				hostCopy.KeyFile = filepath.Join(home, hostCopy.KeyFile[2:])
			}
		}
	}
	if v, ok := connectionVar("ansible_become_password", host.BecomePassword == ""); ok {
		hostCopy.BecomePassword = fmt.Sprint(v)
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
	if ssh.DisablesHostKeyCheck(strings.Join(sshArgs, " ")) {
		hostCopy.InsecureIgnoreHostKey = true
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
	seen := make(map[*types.Group]bool)
	var collect func(*types.Group)
	collect = func(g *types.Group) {
		if g == nil || seen[g] {
			return
		}
		seen[g] = true
		for hostName := range g.Hosts {
			hostSet[hostName] = true
		}
		for _, child := range g.Children {
			collect(m.inventory.Groups[child])
		}
	}
	collect(group)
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
	if len(hosts) < 2 {
		return
	}
	compare := m.hostOrder()
	slices.SortStableFunc(hosts, func(a, b types.Host) int { return compare(a.Name, b.Name) })
}

func (m *Manager) hostOrder() func(string, string) int {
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
		return len(m.inventory.Hosts)
	}
	return func(a, b string) int {
		if diff := cmp.Compare(rank(a), rank(b)); diff != 0 {
			return diff
		}
		return strings.Compare(a, b)
	}
}

// connectionVarNames are the variables that set how a host is reached
var connectionVarNames = func() []string {
	names := []string{"ansible_ssh_common_args", "ansible_ssh_extra_args"}
	for _, aliases := range ConnectionNames {
		names = append(names, aliases...)
	}
	return names
}()

// IsConnectionVar reports whether a variable sets a scalar connection field.
func IsConnectionVar(name string) bool {
	return name == "ansible_connection" || name == "onigirazu_connection" || slices.Contains(connectionVarNames, name)
}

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
		if slices.Contains(passwordNames(), name) {
			logger.Redact(strings.TrimSpace(rendered))
		}
	}
	if out == nil {
		return vars
	}
	return out
}
