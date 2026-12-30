package parser

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"

	"github.com/onigirazu-cfg/onigirazu/internal/vault"

	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// InventoryParser handles parsing of inventory files in multiple formats
type InventoryParser struct {
	preserveStructure bool
	logger            interface {
		Debug(format string, args ...interface{})
		Info(format string, args ...interface{})
		Warn(format string, args ...interface{})
	}
}

// NewInventoryParser creates a new inventory parser
func NewInventoryParser(logger interface {
	Debug(format string, args ...interface{})
	Info(format string, args ...interface{})
	Warn(format string, args ...interface{})
}) *InventoryParser {
	return &InventoryParser{
		logger: logger,
	}
}

// FindInventoryFile searches for inventory file in common locations with priority system:
// Priority 2: playbook directory (baseDir)
// Priority 3: /etc/onigirazu/
func (p *InventoryParser) FindInventoryFile(baseDir string) (string, error) {
	return p.FindInventoryFileWithPath("", baseDir)
}

// FindInventoryFileWithPath searches for inventory file with priority system:
// Priority 1: Explicitly specified path
// Priority 2: playbook directory (baseDir)
// Priority 3: /etc/onigirazu/
func (p *InventoryParser) FindInventoryFileWithPath(explicitPath, baseDir string) (string, error) {
	pathDiscovery := NewPathDiscovery(p.logger)
	path, priority, err := pathDiscovery.DiscoverInventoryFilePathWithPriority(explicitPath, baseDir)
	if err == nil {
		p.logger.Info("Auto-detected inventory file at priority %d: %s", priority, path)
		return path, nil
	}
	return "", err
}

// ParseInventoryFile parses inventory file and auto-detects format
func (p *InventoryParser) ParseInventoryFile(ctx context.Context, filePath string) (*types.Inventory, error) {
	// Read file content
	data, err := vault.ReadFile(filePath) // #nosec G304 -- filePath is provided by user
	if err != nil {
		return nil, fmt.Errorf("error reading inventory file: %w", err)
	}

	// Detect format based on file extension and content
	ext := strings.ToLower(filepath.Ext(filePath))

	switch ext {
	case ".toml":
		return p.parseTomlInventory(data)
	case ".yml", ".yaml":
		return p.parseYamlInventory(data)
	case ".json":
		return p.parseJsonInventory(data)
	case ".ini":
		return p.parseIniInventory(data)
	default:
		// Try to auto-detect format
		return p.autoDetectAndParse(data, filePath)
	}
}

// autoDetectAndParse tries to detect format and parse accordingly
func (p *InventoryParser) autoDetectAndParse(data []byte, filePath string) (*types.Inventory, error) {
	content := string(data)

	// Check if it's executable (dynamic inventory script)
	if p.isExecutable(filePath) {
		p.logger.Debug("Detected executable script for %s", filePath)
		return p.parseDynamicInventory(filePath)
	}

	// Check if it's a simple list (no YAML/TOML markers)
	if p.isSimpleList(content) {
		p.logger.Debug("Detected simple list format for %s", filePath)
		return p.parseSimpleList(data)
	}

	// Try JSON first
	if inv, err := p.parseJsonInventory(data); err == nil {
		p.logger.Debug("Successfully parsed as JSON: %s", filePath)
		return inv, nil
	}

	// Try YAML
	if inv, err := p.parseYamlInventory(data); err == nil {
		p.logger.Debug("Successfully parsed as YAML: %s", filePath)
		return inv, nil
	}

	// Try TOML
	if inv, err := p.parseTomlInventory(data); err == nil {
		p.logger.Debug("Successfully parsed as TOML: %s", filePath)
		return inv, nil
	}

	// Try INI
	if inv, err := p.parseIniInventory(data); err == nil {
		p.logger.Debug("Successfully parsed as INI: %s", filePath)
		return inv, nil
	}

	// Try simple list as fallback
	p.logger.Debug("Falling back to simple list format for %s", filePath)
	return p.parseSimpleList(data)
}

// isSimpleList checks if content looks like a simple list
func (p *InventoryParser) isSimpleList(content string) bool {
	lines := strings.Split(content, "\n")

	// Check if most lines look like addresses (no YAML/TOML syntax)
	detector := NewInlineInventoryDetector(p.logger)
	simpleLines := 0
	totalLines := 0

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		totalLines++

		// [user@]host[:port]
		if detector.isValidHostSpecification(line) {
			simpleLines++
			continue
		}

		// If line contains YAML/TOML markers, it's not a simple list
		if strings.Contains(line, ":") && !strings.Contains(line, "://") {
			// Could be YAML or TOML
			return false
		}
		if strings.Contains(line, "=") || strings.HasPrefix(line, "[") {
			// Likely TOML
			return false
		}

		simpleLines++
	}

	// If most lines are simple, treat as simple list
	return totalLines > 0 && simpleLines >= totalLines/2
}

// parseSimpleList parses a simple list of addresses (one per line)
func (p *InventoryParser) parseSimpleList(data []byte) (*types.Inventory, error) {
	inventory := &types.Inventory{
		Groups: make(map[string]*types.Group),
		Hosts:  make([]types.Host, 0),
	}

	// Create a default "all" group
	allGroup := &types.Group{
		Name:  "all",
		Hosts: make(map[string]*types.Host),
		Vars:  make(map[string]interface{}),
	}

	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	lineNum := 0

	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())

		// Skip empty lines and comments
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		// A range needs INI quoting, port handling and repeated host lines.
		if isHostRange(iniHostField(line)) {
			return p.parseIniInventory(data)
		}

		// Parse the line as host address
		host := p.parseSimpleHostLine(line, lineNum)
		if host != nil {
			inventory.Hosts = append(inventory.Hosts, *host)
			allGroup.Hosts[host.Name] = host
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading inventory: %w", err)
	}

	if len(inventory.Hosts) == 0 {
		return nil, fmt.Errorf("no valid hosts found in inventory")
	}

	uniqueHostNames(inventory, allGroup)
	inventory.Groups["all"] = allGroup

	p.logger.Info("Parsed simple list inventory: %d hosts", len(inventory.Hosts))
	return inventory, nil
}

// parseSimpleHostLine parses a single line from simple list format
func (p *InventoryParser) parseSimpleHostLine(line string, lineNum int) *types.Host {
	// Format can be:
	// - IP address: 192.168.1.10
	// - Hostname: server.example.com
	// - IP with port: 192.168.1.10:2222
	// - Hostname with port: server.example.com:2222
	// - With user: user@192.168.1.10
	// - With user and port: user@192.168.1.10:2222

	var user, address, name string
	port := 0

	// Check for user@host format
	if strings.Contains(line, "@") {
		parts := strings.SplitN(line, "@", 2)
		user = parts[0]
		line = parts[1]
	}

	// Check for host:port format
	if strings.Contains(line, ":") && !strings.Contains(line, "://") {
		parts := strings.SplitN(line, ":", 2)
		address = parts[0]
		if _, err := fmt.Sscanf(parts[1], "%d", &port); err != nil {
			p.logger.Warn("Invalid port in line %d: %s, using default 22", lineNum, line)
			port = 22
		}
	} else {
		address = line
	}

	name = address

	// no user: SSH connects as the local user, as Ansible does
	host := &types.Host{
		Name:    name,
		Address: address,
		Port:    port,
		User:    user,
		Vars:    make(map[string]interface{}),
	}
	if port == 0 {
		host.Port, host.ListDefault = 22, true
		host.Vars["_original_port"] = 0
	}

	return host
}

// parseYamlInventory parses YAML format inventory with auto-detection of Ansible format
func (p *InventoryParser) parseYamlInventory(data []byte) (*types.Inventory, error) {
	// First, try to detect if this is Ansible-style YAML
	if isAnsibleYaml(data) {
		p.logger.Debug("Detected Ansible-style YAML inventory format")
		return p.parseAnsibleYamlInventory(data)
	}

	// Otherwise, parse as standard Onigirazu YAML
	var inventory types.Inventory
	if err := yaml.Unmarshal(data, &inventory); err != nil {
		return nil, fmt.Errorf("error parsing YAML inventory: %w", err)
	}

	// Initialize maps if nil
	if inventory.Groups == nil {
		inventory.Groups = make(map[string]*types.Group)
	}
	if inventory.Hosts == nil {
		inventory.Hosts = make([]types.Host, 0)
	}
	linkGroupHosts(&inventory)

	return &inventory, nil
}

// linkGroupHosts takes each group's "vars:" and completes the entries of a
// group's hosts with the host of the same name in the top-level list: {"web1": {}} in a group means that
// host, and what the entry sets (port, user, vars, ...) goes on top of it
func linkGroupHosts(inv *types.Inventory) {
	byName := make(map[string]*types.Host, len(inv.Hosts))
	for i := range inv.Hosts {
		byName[inv.Hosts[i].Name] = &inv.Hosts[i]
	}
	for groupName, g := range inv.Groups {
		if g == nil {
			inv.Groups[groupName] = &types.Group{Name: groupName}
			continue
		}
		// "vars:" of a group is read into Variables; everything else reads Vars
		if len(g.Vars) == 0 && len(g.Variables) > 0 {
			g.Vars = g.Variables
		}
		if g.Name == "" {
			g.Name = groupName
		}
		for name, entry := range g.Hosts {
			base, ok := byName[name]
			if !ok {
				continue
			}
			merged := *base
			merged.Vars = make(map[string]interface{}, len(base.Vars))
			for k, v := range base.Vars {
				merged.Vars[k] = v
			}
			if entry != nil {
				if entry.Address != "" && entry.Address != name {
					merged.Address = entry.Address
				}
				if entry.Port != 0 {
					merged.Port = entry.Port
				}
				if entry.User != "" {
					merged.User = entry.User
				}
				if entry.Password != "" {
					merged.Password = entry.Password
				}
				if entry.KeyFile != "" {
					merged.KeyFile = entry.KeyFile
				}
				if entry.InsecureIgnoreHostKey {
					merged.InsecureIgnoreHostKey = true
				}
				if entry.BecomePassword != "" {
					merged.BecomePassword = entry.BecomePassword
				}
				for k, v := range entry.Vars {
					merged.Vars[k] = v
				}
			}
			g.Hosts[name] = &merged
		}
	}
}

// isAnsibleYaml detects if YAML content is in Ansible format
func isAnsibleYaml(data []byte) bool {
	var rawMap map[string]interface{}
	if err := yaml.Unmarshal(data, &rawMap); err != nil {
		return false
	}

	// Ansible format has top-level "all" key or uses "ansible_" prefix in host vars
	if _, hasAll := rawMap["all"]; hasAll {
		return true
	}
	// or groups at the top level, each a map of hosts/children/vars (Ansible
	// reads such a file as the children of all)
	if topLevelGroups(rawMap) {
		return true
	}

	// Check for ansible_* variable names in host definitions
	if hosts, ok := rawMap["hosts"].(map[string]interface{}); ok {
		for _, hostData := range hosts {
			if hostMap, ok := hostData.(map[string]interface{}); ok {
				for key := range hostMap {
					if strings.HasPrefix(key, "ansible_") {
						return true
					}
				}
			}
		}
	}

	return false
}

// parseAnsibleYamlInventory parses Ansible-format YAML inventory: "all" and
// groups next to it, or only groups
func (p *InventoryParser) parseAnsibleYamlInventory(data []byte) (*types.Inventory, error) {
	var top map[string]interface{}
	if err := yaml.Unmarshal(data, &top); err != nil {
		return nil, fmt.Errorf("error parsing Ansible YAML inventory: %w", err)
	}
	var doc yaml.Node
	order := map[string][]string{}
	if yaml.Unmarshal(data, &doc) == nil && len(doc.Content) > 0 {
		root := doc.Content[0]
		order[topGroups] = mappingKeys(root)
		for i := 0; i+1 < len(root.Content); i += 2 {
			collectKeyOrder(groupPath("", root.Content[i].Value), root.Content[i+1], order, 0)
		}
	}
	return p.parseAnsibleTreeOrdered(top, order)
}

// topGroups is the key of the order of the groups at the top of the document
const topGroups = "/top"

// childrenFirst marks a group whose children are written above its hosts
const childrenFirst = "/children first"

// groupPath is the place of a child group in the tree. A group may stand in
// several places, each with an order of its own.
func groupPath(parent, name string) string { return parent + "\x00" + name }

// collectKeyOrder records the document order of the hosts and children of
// every group, and whether the children come first
func collectKeyOrder(path string, n *yaml.Node, order map[string][]string, depth int) {
	if n = aliased(n); n == nil || n.Kind != yaml.MappingNode || depth > 32 {
		return
	}
	if hosts := mappingValue(n, "hosts"); hosts != nil && hosts.Kind == yaml.MappingNode {
		order[path+"/hosts"] = mappingKeys(hosts)
		if keys := mappingKeys(n); slices.Contains(keys[:slices.Index(keys, "hosts")], "children") {
			order[path+childrenFirst] = keys
		}
	}
	if children := mappingValue(n, "children"); children != nil && children.Kind == yaml.MappingNode {
		order[path+"/children"] = mappingKeys(children)
		for i := 0; i+1 < len(children.Content); i += 2 {
			collectKeyOrder(groupPath(path, children.Content[i].Value), children.Content[i+1], order, depth+1)
		}
	}
}

// aliased is the node that an alias (*name) stands for
func aliased(n *yaml.Node) *yaml.Node {
	if n != nil && n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n
}

func mappingValue(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return aliased(n.Content[i+1])
		}
	}
	return nil
}

func mappingKeys(n *yaml.Node) []string {
	keys := make([]string, 0, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		keys = append(keys, n.Content[i].Value)
	}
	return keys
}

// parseAnsibleTree builds an inventory from the Ansible tree under "all"
func (p *InventoryParser) parseAnsibleTree(all map[string]interface{}) (*types.Inventory, error) {
	return p.parseAnsibleTreeOrdered(map[string]interface{}{"all": all}, nil)
}

func (p *InventoryParser) parseAnsibleTreeOrdered(top map[string]interface{}, keyOrder map[string][]string) (*types.Inventory, error) {
	inventory := &types.Inventory{
		Groups: make(map[string]*types.Group),
		Hosts:  make([]types.Host, 0),
	}

	// The tree under "all": hosts may be defined in any group, groups nest
	// through children (as a map of groups or a list of names), and every
	// host belongs to "all"
	if len(top) > 0 {
		w := &ansibleWalk{p: p, inventory: inventory, raw: map[string]map[string]interface{}{}, namePort: map[string]bool{}, listed: map[string]bool{}, members: map[string][]string{}, keyOrder: keyOrder}
		w.top(top)
		// a host may be listed in several groups: its settings from all of
		// them are merged, then it is parsed once
		hosts := map[string]*types.Host{}
		for _, name := range w.order {
			var data interface{}
			if raw := w.raw[name]; len(raw) > 0 {
				data = raw
			}
			if host := p.parseAnsibleHost(name, data); host != nil {
				host.PortInName = w.namePort[name]
				hosts[name] = host
				inventory.Hosts = append(inventory.Hosts, *host)
			}
		}
		// hosts in no group but "all" are "ungrouped", as in Ansible
		grouped := map[string]bool{}
		for groupName, names := range w.members {
			if groupName == "all" {
				continue
			}
			for _, name := range names {
				grouped[name] = true
			}
		}
		for _, name := range w.order {
			if !grouped[name] {
				if inventory.Groups["ungrouped"] == nil {
					inventory.Groups["ungrouped"] = &types.Group{Name: "ungrouped", Hosts: map[string]*types.Host{}, Vars: map[string]interface{}{}}
				}
				w.members["ungrouped"] = append(w.members["ungrouped"], name)
			}
		}
		if !p.preserveStructure {
			w.members["all"] = w.order
		}
		for groupName, names := range w.members {
			for _, name := range names {
				if host, ok := hosts[name]; ok {
					inventory.Groups[groupName].Hosts[name] = host
				}
			}
		}
		// Only YAML supplies key order. Script output keeps its own validation.
		if len(inventory.Hosts) == 0 && keyOrder != nil && len(inventory.Groups) > 1 {
			inventory.AnsibleGroupsOnly = true
			p.logger.Warn("Ansible YAML inventory has no hosts")
		}
		// "all" is implicit; it is kept as a group only to carry its vars
		if !p.preserveStructure && len(inventory.Groups["all"].Vars) == 0 {
			delete(inventory.Groups, "all")
		}
	}

	if len(inventory.Hosts) == 0 && !inventory.AnsibleGroupsOnly {
		return nil, fmt.Errorf("no valid hosts found in Ansible inventory")
	}

	p.logger.Info("Parsed Ansible YAML inventory: %d groups, %d hosts", len(inventory.Groups), len(inventory.Hosts))
	return inventory, nil
}

// parseAnsibleHost converts Ansible host definition to Onigirazu Host
func (p *InventoryParser) parseAnsibleHost(hostName string, hostData interface{}) *types.Host {
	host := &types.Host{
		Name:        hostName,
		AnsibleHost: true,
		Address:     hostName,
		Vars:        make(map[string]interface{}),
	}

	if hostData == nil {
		return host
	}

	hostMap, ok := hostData.(map[string]interface{})
	if !ok {
		return host
	}

	// Map Ansible variables to Onigirazu fields; every variable but the
	// literal passwords also stays under its own name, as Ansible has it
	// (hostvars[h].ansible_host, ansible_connection, ansible_ssh_common_args)
	for key, value := range hostMap {
		switch key {
		case "ansible_password", "ansible_ssh_pass", "ansible_become_password", "ansible_become_pass", "ansible_sudo_pass", "onigirazu_become_password":
			if p.preserveStructure {
				host.Vars[key] = types.InventoryNameOnly{}
			} else if v, ok := value.(string); ok && (strings.Contains(v, "{{") || strings.Contains(v, "{%")) {
				host.Vars[key] = value
			} else {
				if host.ConnectionSecrets == nil {
					host.ConnectionSecrets = make(map[string]interface{})
				}
				host.ConnectionSecrets[key] = value
				logger.Redact(fmt.Sprint(value))
			}
		case "onigirazu_password", "ansible_ssh_password":
			host.Vars[key] = value
			if v := fmt.Sprint(value); value != nil && !strings.Contains(v, "{{") && !strings.Contains(v, "{%") {
				logger.Redact(v)
			}
		default:
			host.Vars[key] = value
		}
	}
	if check, ok := hostMap["ansible_ssh_host_key_checking"].(bool); ok && !check {
		host.InsecureIgnoreHostKey = true
	}
	for setting, names := range types.ConnectionNames {
		var value any
		for _, name := range names {
			if value = hostMap[name]; value != nil {
				break
			}
		}
		if value == nil {
			continue
		}
		if v, ok := value.(string); ok && (strings.Contains(v, "{{") || strings.Contains(v, "{%")) {
			continue
		}
		switch setting {
		case "ansible_host":
			if v, ok := value.(string); ok {
				host.Address = v
			}
		case "ansible_port":
			switch v := value.(type) {
			case int:
				host.Port = v
			case float64:
				host.Port = int(v)
			case string:
				if _, err := fmt.Sscanf(v, "%d", &host.Port); err != nil {
					p.logger.Warn("Invalid ansible_port value: %v", value)
				}
			}
		case "ansible_user":
			if v, ok := value.(string); ok {
				host.User = v
			}
		case "ansible_ssh_private_key_file":
			if v, ok := value.(string); ok {
				host.KeyFile = v
			}
		case "ansible_password":
			host.Password = fmt.Sprint(value)
		case "ansible_become_password":
			host.BecomePassword = fmt.Sprint(value)
		}
	}

	return host
}

// TOML structure for inventory
type tomlInventory struct {
	Hosts  map[string]tomlHost  `toml:"hosts"`
	Groups map[string]tomlGroup `toml:"groups"`
}

type tomlHost struct {
	Address               string                 `toml:"address"`
	Port                  int                    `toml:"port"`
	User                  string                 `toml:"user"`
	KeyFile               string                 `toml:"key_file"`
	Password              string                 `toml:"password"`
	InsecureIgnoreHostKey bool                   `toml:"insecure_ignore_host_key"`
	Vars                  map[string]interface{} `toml:"vars"`
}

type tomlGroup struct {
	Hosts    []string               `toml:"hosts"`
	Children []string               `toml:"children"`
	Vars     map[string]interface{} `toml:"vars"`
}

// parseTomlInventory parses TOML format inventory
func (p *InventoryParser) parseTomlInventory(data []byte) (*types.Inventory, error) {
	var tomlInv tomlInventory
	if err := toml.Unmarshal(data, &tomlInv); err != nil {
		return nil, fmt.Errorf("error parsing TOML inventory: %w", err)
	}

	// Convert to standard inventory format
	inventory := &types.Inventory{
		Groups: make(map[string]*types.Group),
		Hosts:  make([]types.Host, 0),
	}

	// Convert hosts
	for name, tomlHost := range tomlInv.Hosts {
		host := types.Host{
			Name:                  name,
			Address:               tomlHost.Address,
			Port:                  tomlHost.Port,
			User:                  tomlHost.User,
			KeyFile:               tomlHost.KeyFile,
			Password:              tomlHost.Password,
			InsecureIgnoreHostKey: tomlHost.InsecureIgnoreHostKey,
			Vars:                  tomlHost.Vars,
		}

		// Set defaults
		if host.Vars == nil {
			host.Vars = make(map[string]interface{})
		}
		if host.Port == 0 {
			host.Port = 22
			host.Vars["_original_port"] = 0 // a group may set the port
		}
		if host.Address == "" {
			host.Address = name
		}

		inventory.Hosts = append(inventory.Hosts, host)
	}

	// Convert groups
	for name, tomlGroup := range tomlInv.Groups {
		group := &types.Group{
			Name:     name,
			Hosts:    make(map[string]*types.Host),
			Children: tomlGroup.Children,
			Vars:     tomlGroup.Vars,
		}

		if group.Vars == nil {
			group.Vars = make(map[string]interface{})
		}

		// Link hosts to group
		for _, hostName := range tomlGroup.Hosts {
			group.Hosts[hostName] = nil // another file may define it
			for i := range inventory.Hosts {
				if inventory.Hosts[i].Name == hostName {
					group.Hosts[hostName] = &inventory.Hosts[i]
					break
				}
			}
		}

		inventory.Groups[name] = group
	}

	p.logger.Info("Parsed TOML inventory: %d groups, %d hosts", len(inventory.Groups), len(inventory.Hosts))
	return inventory, nil
}

// parseJsonInventory parses JSON format inventory
func (p *InventoryParser) parseJsonInventory(data []byte) (*types.Inventory, error) {
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err == nil && isAnsibleScriptOutput(raw) {
		return p.parseAnsibleTree(ansibleScriptTree(raw))
	}

	var inventory types.Inventory
	if err := json.Unmarshal(data, &inventory); err != nil {
		return nil, fmt.Errorf("error parsing JSON inventory: %w", err)
	}

	if inventory.Groups == nil {
		inventory.Groups = make(map[string]*types.Group)
	}
	if inventory.Hosts == nil {
		inventory.Hosts = make([]types.Host, 0)
	}

	linkGroupHosts(&inventory)
	p.logger.Info("Parsed JSON inventory: %d groups, %d hosts", len(inventory.Groups), len(inventory.Hosts))
	return &inventory, nil
}

// parseIniInventory parses INI/Ansible format inventory
func (p *InventoryParser) parseIniInventory(data []byte) (*types.Inventory, error) {
	inventory := &types.Inventory{
		Groups: make(map[string]*types.Group),
		Hosts:  make([]types.Host, 0),
	}

	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	var currentGroup *types.Group
	var isChildrenSection bool
	var isVarsSection bool
	lineNum := 0
	hostLines := make(map[string]*iniHostLines)

	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())

		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}

		header := line
		if end := strings.IndexByte(line, ']'); end > 0 && iniHeaderWithComment.MatchString(line) {
			header = line[:end+1]
		}
		if strings.HasPrefix(header, "[") && strings.HasSuffix(header, "]") {
			groupName := strings.Trim(header, "[]")
			isChildrenSection = false
			isVarsSection = false

			if strings.Contains(groupName, ":") {
				parts := strings.SplitN(groupName, ":", 2)
				groupName = parts[0]
				groupType := parts[1]

				if groupType == "children" {
					isChildrenSection = true
					if existingGroup, exists := inventory.Groups[groupName]; exists {
						currentGroup = existingGroup
					} else {
						currentGroup = &types.Group{
							Name:     groupName,
							Hosts:    make(map[string]*types.Host),
							Children: make([]string, 0),
							Vars:     make(map[string]interface{}),
						}
						inventory.Groups[groupName] = currentGroup
					}
					continue
				} else if groupType == "vars" {
					isVarsSection = true
					if existingGroup, exists := inventory.Groups[groupName]; exists {
						currentGroup = existingGroup
					} else {
						currentGroup = &types.Group{
							Name:     groupName,
							Hosts:    make(map[string]*types.Host),
							Children: make([]string, 0),
							Vars:     make(map[string]interface{}),
						}
						inventory.Groups[groupName] = currentGroup
					}
					continue
				}
			}

			if existingGroup, exists := inventory.Groups[groupName]; exists {
				currentGroup = existingGroup
			} else {
				currentGroup = &types.Group{
					Name:     groupName,
					Hosts:    make(map[string]*types.Host),
					Children: make([]string, 0),
					Vars:     make(map[string]interface{}),
				}
				inventory.Groups[groupName] = currentGroup
			}
			continue
		}

		// hosts before any section are "ungrouped", as in Ansible
		if currentGroup == nil {
			currentGroup = &types.Group{
				Name:     "ungrouped",
				Hosts:    make(map[string]*types.Host),
				Children: make([]string, 0),
				Vars:     make(map[string]interface{}),
			}
			inventory.Groups["ungrouped"] = currentGroup
		}
		if isChildrenSection {
			child, _, _ := strings.Cut(line, "#")
			currentGroup.Children = append(currentGroup.Children, strings.TrimSpace(child))
			continue
		}
		if isVarsSection {
			if key, value, ok := strings.Cut(line, "="); ok {
				key = strings.TrimSpace(key)
				currentGroup.Vars[key] = iniValue(key, strings.TrimSpace(value), true)
			}
			continue
		}

		field := iniHostField(line)
		names, rangeErr := expandHostRange(field)
		if rangeErr != nil {
			names = []string{field}
		} else if len(names) == 0 {
			p.logger.Warn("INI host line %d: %v, no hosts", lineNum, errRangeEmpty)
		}
		for _, name := range names {
			expanded := name + line[len(field):]
			host := p.parseIniHostLineWithRange(expanded, lineNum, rangeErr)
			if host == nil {
				continue
			}
			inventory.Hosts = append(inventory.Hosts, *host)
			currentGroup.Hosts[host.Name] = host
			if hostLines[host.Name] == nil {
				hostLines[host.Name] = &iniHostLines{}
			}
			hostLines[host.Name].lines = append(hostLines[host.Name].lines, expanded)
			hostLines[host.Name].lineNum = lineNum
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading INI inventory: %w", err)
	}

	p.joinIniHostLines(inventory, hostLines)

	p.logger.Info("Parsed INI inventory: %d groups, %d hosts", len(inventory.Groups), len(inventory.Hosts))
	return inventory, nil
}

// iniHostLines are all lines of one host in a file, the number is of the last.
type iniHostLines struct {
	lines   []string
	lineNum int
}

// joinIniHostLines gives a host that has several lines, usually one in each of
// its groups, the settings of all of them as if they were on one line. A later
// line wins, as in Ansible.
func (p *InventoryParser) joinIniHostLines(inventory *types.Inventory, hostLines map[string]*iniHostLines) {
	hosts := make(map[string]*types.Host)
	for name, host := range hostLines {
		if len(host.lines) < 2 {
			continue
		}
		// The entries share one map of variables: the loader puts the values of
		// later files into it, and they have to reach every group.
		joined := p.parseIniHostLine(host.lines[0], host.lineNum, host.lines[1:]...)
		used := iniNamePort(host.lines[0])
		for _, alias := range types.ConnectionNames["ansible_port"] {
			if value, set := joined.HostLine[alias]; set {
				if used = joined.Port; isTemplate(fmt.Sprint(value)) {
					used = -1 // known only later
				}
				break
			}
		}
		for _, line := range host.lines[1:] {
			if port := iniNamePort(line); port != 0 && port != used {
				p.logger.Warn("INI host %s: port %d in the name is ignored, the host is already listed above; use ansible_port", name, port)
			}
		}
		for _, group := range inventory.Groups {
			if group.Hosts[name] != nil {
				entry := *joined
				group.Hosts[name] = &entry
			}
		}
		hosts[name] = joined
	}
	for i := range inventory.Hosts {
		if joined := hosts[inventory.Hosts[i].Name]; joined != nil {
			inventory.Hosts[i] = *joined
		}
	}
}

// splitIniHostPort splits host:port. An IPv6 address has a port only when it is
// in brackets, as in [2001:db8::1]:2222.
func splitIniHostPort(spec string) (host, port string, hasPort bool) {
	if strings.Contains(spec, "://") {
		return spec, "", false
	}
	if _, err := netip.ParseAddr(spec); err == nil {
		return spec, "", false
	}
	if inner, rest, ok := strings.Cut(strings.TrimPrefix(spec, "["), "]"); ok && strings.HasPrefix(spec, "[") {
		if _, err := netip.ParseAddr(inner); err == nil {
			// anything else after the bracket is a wrong port
			return inner, strings.TrimPrefix(rest, ":"), rest != ""
		}
	}
	if strings.Contains(spec, "[") { // a range that could not be read has no port
		return spec, "", false
	}
	return strings.Cut(spec, ":")
}

// iniNamePort is the port in the name on a host line, 0 without one.
func iniNamePort(line string) int {
	words, _ := iniWords(line)
	if len(words) == 0 {
		return 0
	}
	_, spec, hasUser := strings.Cut(words[0], "@")
	if !hasUser {
		spec = words[0]
	}
	var port int
	if _, text, ok := splitIniHostPort(spec); ok {
		if _, err := fmt.Sscanf(text, "%d", &port); err != nil || port < 0 {
			return 0
		}
	}
	return port
}

// laterIniHostWords are the words of a further line of a host. First come those
// of user@host at its start, as a setting that replaces the earlier one. A port
// in the name counts only on the first line of a host, as in Ansible.
func laterIniHostWords(parts []string) (words []string) {
	if user, _, ok := strings.Cut(parts[0], "@"); ok {
		words = append(words, types.LoginInName+"="+user)
	}
	return append(words, parts[1:]...)
}

// isTemplate tells whether a value is rendered before the connection.
func isTemplate(value string) bool {
	return strings.Contains(value, "{{") || strings.Contains(value, "{%")
}

// parseIniHostLine parses a host from INI format: its line and any further
// lines of the same host
func (p *InventoryParser) parseIniHostLine(line string, lineNum int, further ...string) *types.Host {
	return p.parseIniHostLineWithRange(line, lineNum, nil, further...)
}

func (p *InventoryParser) parseIniHostLineWithRange(line string, lineNum int, rangeErr error, further ...string) *types.Host {
	parts, warning := iniWords(line)
	if len(parts) == 0 {
		return nil
	}

	hostSpec := parts[0]
	var user, name string
	port, namePort := 22, false
	own := map[string]interface{}{}
	lineOf := 0 // the line of the host the word is on
	setOn := map[string]int{}
	// the value of an earlier line does not come back
	replaceEarlier := func(name string) {
		if setOn[name] < lineOf {
			delete(own, name)
		}
		setOn[name] = lineOf
	}
	// an empty value does not replace the value of a group
	setOwn := func(name, value string) bool {
		replaceEarlier(name)
		if value != "" {
			own[name] = value
			return true
		}
		return false
	}

	if strings.Contains(hostSpec, "@") {
		userParts := strings.SplitN(hostSpec, "@", 2)
		user = userParts[0]
		setOwn(types.LoginInName, user)
		hostSpec = userParts[1]
	}

	address, portText, hasPort := splitIniHostPort(hostSpec)
	if warning != "" {
		warning += ", quote the value"
	}
	if hasPort {
		if _, err := fmt.Sscanf(portText, "%d", &port); err != nil {
			if warning != "" {
				warning += ". "
			}
			warning += "invalid port, using default 22"
			port = 22
		} else if port > 0 {
			own["ansible_port"] = port
			namePort = true
		}
	}

	if rangeErr != nil {
		warning = rangeErr.Error()
	}
	// The join reparses lines that already emitted their warnings.
	if len(further) == 0 && warning != "" {
		p.logger.Warn("INI host line %d: %s", lineNum, warning)
	}

	name = address

	host := &types.Host{
		Name:     name,
		Address:  address,
		Port:     port,
		User:     user,
		Vars:     make(map[string]interface{}),
		HostLine: own,

		PortInName: namePort,
	}

	words := parts[1:]
	for lineOf = 0; lineOf <= len(further); lineOf++ {
		if lineOf > 0 {
			parts, _ = iniWords(further[lineOf-1])
			words = laterIniHostWords(parts)
		}
		for _, word := range words {
			if key, value, ok := strings.Cut(word, "="); ok {
				if key == types.LoginInName { // of a further line
					if own["onigirazu_user"] == nil && own["ansible_ssh_user"] == nil {
						delete(own, "ansible_user")
						host.User = value
						setOwn(key, value)
					}
					continue
				}
				setting, rank := types.ConnectionSetting(key)
				// These names have always been visible to tasks as strings.
				switch key {
				case "ansible_ssh_user", "ansible_ssh_port", "ansible_ssh_host", "ansible_private_key_file",
					"ansible_ssh_pass", "ansible_ssh_password", "ansible_sudo_pass":
					host.Vars[key] = value
				}
				if setting == "ansible_port" {
					value = strings.TrimSpace(value)
				}
				if (setting == "ansible_password" || setting == "ansible_become_password") && !isTemplate(value) {
					logger.Redact(value)
				}
				if rank > 0 && slices.ContainsFunc(types.ConnectionNames[setting][:rank], func(name string) bool { return own[name] != nil }) {
					// not for the connection, but it still replaces the group's
					if n, err := strconv.Atoi(value); setting != "ansible_port" || isTemplate(value) {
						setOwn(key, value)
					} else if err == nil && n > 0 {
						replaceEarlier(key)
						own[key] = n
					}
					if key == "ansible_port" && own[key] != nil && setOn[key] == lineOf {
						host.PortInName = false
					}
					continue
				}
				switch setting {
				case "ansible_host":
					host.Address = value
					setOwn(key, value)
				case "ansible_port":
					if isTemplate(value) {
						setOwn(key, value)
						host.PortInName = host.PortInName && key != "ansible_port"
					} else if p, err := fmt.Sscanf(value, "%d", &port); err == nil && p > 0 {
						host.Port = port
						replaceEarlier(key)
						if _, err := strconv.Atoi(value); err == nil && port > 0 {
							own[key] = port
							host.PortInName = host.PortInName && key != "ansible_port"
						}
					}
				case "ansible_user":
					host.User = value
					if usable := setOwn(key, value); usable || setOn[types.LoginInName] < lineOf {
						delete(own, types.LoginInName)
					}
				case "ansible_ssh_private_key_file":
					host.KeyFile = value
					if home, err := os.UserHomeDir(); err == nil && key == "onigirazu_ssh_private_key_file" && strings.HasPrefix(value, "~/") {
						value = filepath.Join(home, value[2:])
					}
					setOwn(key, value)
				case "ansible_password":
					host.Password = value
					setOwn(key, value)
				case "ansible_become_password":
					host.BecomePassword = value
					setOwn(key, value)
				default:
					host.Vars[key] = iniValue(key, value, false)
				}
			}
		}
	}
	for name := range setOn {
		if _, set := own[name]; !set && name != types.LoginInName {
			host.Emptied = append(host.Emptied, name)
		}
	}

	if host.Port == 22 && !slices.ContainsFunc(types.ConnectionNames["ansible_port"], func(k string) bool { return own[k] != nil }) {
		host.ListDefault = true
		host.Vars["_original_port"] = 0
	}
	return host
}

// isExecutable checks if file is executable
func (p *InventoryParser) isExecutable(filePath string) bool {
	info, err := os.Stat(filePath)
	if err != nil {
		return false
	}
	return info.Mode()&0111 != 0
}

// parseDynamicInventory executes a dynamic inventory script and parses its JSON output
func (p *InventoryParser) parseDynamicInventory(scriptPath string) (*types.Inventory, error) {
	cmd := exec.Command(scriptPath, "--list") // #nosec G204 -- scriptPath is user-provided inventory file
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("error executing dynamic inventory script: %w", err)
	}

	return p.parseJsonInventory(output)
}

// ParseInventoryOrInline parses inventory from either a file path or inline specification.
// If the input looks like a file path, it's parsed as a file.
// If the input looks like an inline host specification (e.g., "192.168.1.1," or "host1,host2"),
// it's parsed as inline inventory.
func (p *InventoryParser) ParseInventoryOrInline(ctx context.Context, inventoryPath string) (*types.Inventory, error) {
	detector := NewInlineInventoryDetector(p.logger)

	// An existing file wins over a name that also looks like a host
	if _, err := os.Stat(inventoryPath); err != nil && detector.IsInlineInventory(inventoryPath) {
		p.logger.Debug("Detected inline inventory specification: %s", inventoryPath)
		return detector.ParseInlineInventory(inventoryPath)
	}

	// Otherwise, treat it as a file path
	p.logger.Debug("Treating as inventory file path: %s", inventoryPath)
	return p.ParseInventoryFile(ctx, inventoryPath)
}

// ansibleWalk collects the hosts and groups of an Ansible YAML inventory
type ansibleWalk struct {
	p         *InventoryParser
	inventory *types.Inventory
	raw       map[string]map[string]interface{} // host -> merged settings
	namePort  map[string]bool                   // hosts with a port only in the name
	members   map[string][]string               // group -> host names
	order     []string                          // hosts as they first appear
	listed    map[string]bool                   // hosts in order
	// keyOrder: the order of the keys under "<path>/hosts" and
	// "<path>/children" in the document, see groupPath; Ansible runs hosts in that order
	keyOrder map[string][]string
}

// ordered returns the keys of m in document order where it is known, the
// rest sorted
func (w *ansibleWalk) ordered(path string, m map[string]interface{}) []string {
	names := make([]string, 0, len(m))
	seen := map[string]bool{}
	for _, k := range w.keyOrder[path] {
		if _, ok := m[k]; ok && !seen[k] {
			names = append(names, k)
			seen[k] = true
		}
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	return append(names, rest...)
}

// top reads the groups at the top of the document. Those next to "all" are its
// children, as in Ansible.
func (w *ansibleWalk) top(groups map[string]interface{}) {
	all := w.group("all", "", nil, 0)
	var beside []string
	for _, name := range w.ordered(topGroups, groups) {
		if name == "all" {
			w.group(name, groupPath("", name), groups[name], 0)
			continue
		}
		if _, ok := stringKeys(groups[name]); !ok && groups[name] != nil {
			w.p.logger.Warn("inventory: %q is not a group, it is skipped", name)
			continue
		}
		w.group(name, groupPath("", name), groups[name], 1)
		beside = append(beside, name)
	}
	inner := make(map[string]bool)
	for _, group := range w.inventory.Groups {
		if group != all {
			for _, child := range group.Children {
				inner[child] = true
			}
		}
	}
	for _, name := range beside {
		if !inner[name] {
			all.Children = appendUnique(all.Children, name)
		}
	}
}

func (w *ansibleWalk) group(name, path string, data interface{}, depth int) *types.Group {
	group, ok := w.inventory.Groups[name]
	if !ok {
		group = &types.Group{Name: name, Hosts: map[string]*types.Host{}, Children: []string{}, Vars: map[string]interface{}{}}
		w.inventory.Groups[name] = group
	}
	m, ok := stringKeys(data)
	if !ok || depth > 32 {
		return group
	}
	// the hosts come first in the order of runs, but the settings are read as
	// the document has them, as in Ansible: what is written below wins
	settings := w.hosts(name, path, m)
	if w.keyOrder[path+childrenFirst] == nil {
		for _, add := range settings {
			add()
		}
		settings = nil
	}
	if vars, ok := stringKeys(m["vars"]); ok {
		for k, v := range vars {
			group.Vars[k] = v
		}
	}
	children := m["children"]
	if byName, ok := stringKeys(children); ok {
		children = byName
	}
	switch children := children.(type) {
	case map[string]interface{}:
		for _, childName := range w.ordered(path+"/children", children) {
			w.group(childName, groupPath(path, childName), children[childName], depth+1)
			group.Children = appendUnique(group.Children, childName)
		}
	case []interface{}:
		for _, c := range children {
			if childName, ok := c.(string); ok {
				w.group(childName, groupPath(path, childName), nil, depth+1)
				group.Children = appendUnique(group.Children, childName)
			}
		}
	}
	for _, add := range settings {
		add()
	}
	return group
}

// hosts lists the hosts of a group and returns what adds their settings.
func (w *ansibleWalk) hosts(group, path string, m map[string]interface{}) []func() {
	hostsData, ok := stringKeys(m["hosts"])
	if !ok {
		return nil
	}
	var adds []func()
	seen := make(map[string]bool)
	for _, member := range w.members[group] {
		seen[member] = true
	}
	for _, key := range w.ordered(path+"/hosts", hostsData) {
		names, port := []string{key}, 0
		// Script output uses this tree too, without YAML key order.
		if w.keyOrder != nil && strings.Contains(key, "[") {
			var err error
			if names, port, err = yamlRangeNames(key); err != nil {
				w.p.logger.Warn("inventory group %s, host %q: %v", group, key, err)
			}
		}
		settings, _ := stringKeys(hostsData[key])
		for _, name := range names {
			if !w.listed[name] {
				w.listed[name] = true
				w.order = append(w.order, name)
			}
			if !seen[name] {
				w.members[group] = append(w.members[group], name)
				seen[name] = true
			}
			adds = append(adds, func() { w.settings(name, settings, port, len(names) > 1) })
		}
	}
	return adds
}

// settings adds the settings that one group has for a host. port is that of a
// range, it counts only where the host is new.
func (w *ansibleWalk) settings(host string, settings map[string]interface{}, port int, shared bool) {
	raw := w.raw[host]
	if raw == nil {
		raw = map[string]interface{}{}
		w.raw[host] = raw
		if port != 0 {
			raw["ansible_port"] = port
			w.namePort[host] = true
		}
	}
	if _, set := settings["ansible_port"]; set {
		delete(w.namePort, host)
	}
	for k, v := range settings {
		if shared {
			v = copyRangeValue(v)
		}
		raw[k] = v
	}
}

func appendUnique(list []string, s string) []string {
	for _, v := range list {
		if v == s {
			return list
		}
	}
	return append(list, s)
}

// stringKeys is a YAML mapping with its keys as text: one number among the keys
// (a host named 101) gives the whole mapping another type.
func stringKeys(v interface{}) (map[string]interface{}, bool) {
	switch m := v.(type) {
	case map[string]interface{}:
		return m, true
	case map[interface{}]interface{}:
		out := make(map[string]interface{}, len(m))
		for k, item := range m {
			out[fmt.Sprint(k)] = item
		}
		return out, true
	}
	return nil, false
}

// isAnsibleScriptOutput tells the JSON of an Ansible inventory script
// ({"web": {"hosts": [...]}, "_meta": {"hostvars": {...}}}) from onigirazu's
// own JSON inventory ({"hosts": [...], "groups": {...}})
func isAnsibleScriptOutput(raw map[string]interface{}) bool {
	if _, ok := raw["_meta"]; ok {
		return true
	}
	if _, ok := raw["all"]; ok {
		return true
	}
	_, hosts := raw["hosts"]
	_, groups := raw["groups"]
	return len(raw) > 0 && !hosts && !groups
}

// ansibleScriptTree turns Ansible script output into the tree under "all"
// that an Ansible YAML inventory has
func ansibleScriptTree(raw map[string]interface{}) map[string]interface{} {
	hostvars := map[string]interface{}{}
	if meta, ok := raw["_meta"].(map[string]interface{}); ok {
		if hv, ok := meta["hostvars"].(map[string]interface{}); ok {
			hostvars = hv
		}
	}
	hostMap := func(list interface{}) map[string]interface{} {
		hosts := map[string]interface{}{}
		items, _ := list.([]interface{})
		for _, item := range items {
			if name, ok := item.(string); ok {
				hosts[name] = hostvars[name]
			}
		}
		return hosts
	}
	group := func(data interface{}) map[string]interface{} {
		out := map[string]interface{}{}
		switch g := data.(type) {
		case []interface{}: // a bare list of hosts
			out["hosts"] = hostMap(g)
		case map[string]interface{}:
			out["hosts"] = hostMap(g["hosts"])
			if vars, ok := g["vars"]; ok {
				out["vars"] = vars
			}
			if children, ok := g["children"]; ok {
				out["children"] = children
			}
		}
		return out
	}

	all := map[string]interface{}{}
	children := map[string]interface{}{}
	for name, data := range raw {
		switch name {
		case "_meta":
		case "all":
			for k, v := range group(data) {
				all[k] = v
			}
		default:
			children[name] = group(data)
		}
	}
	if existing, ok := all["children"].([]interface{}); ok {
		for _, c := range existing {
			if name, ok := c.(string); ok {
				if _, defined := children[name]; !defined {
					children[name] = nil
				}
			}
		}
	}
	all["children"] = children
	return all
}

// topLevelGroups tells whether every top-level key is a group (a map with
// hosts, children or vars, or nothing yet) and one of them has content: an
// Ansible inventory without the all: wrapper
func topLevelGroups(raw map[string]interface{}) bool {
	found := false
	for name, v := range raw {
		m, ok := v.(map[string]interface{})
		if !ok && v != nil {
			return false
		}
		if len(m) == 0 { // "db:" has no hosts yet
			if _, native := raw["groups"]; native || name == "hosts" {
				return false // these keys are the native format
			}
			continue
		}
		_, h := m["hosts"]
		_, c := m["children"]
		_, vars := m["vars"]
		if !h && !c && !vars {
			return false
		}
		found = true
	}
	return found
}
