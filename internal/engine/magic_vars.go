package engine

import (
	"context"
	"maps"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/onigirazu-cfg/onigirazu/internal/cache"
	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/interfaces"
	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// ansibleFacts gives the gathered facts their Ansible names, so playbooks
// written for Ansible work: ansible_os_family, ansible_hostname, ... and the
// same values without the prefix in ansible_facts
func ansibleFacts(sf *cache.SystemFacts, onigirazu map[string]interface{}) map[string]interface{} {
	short, _, _ := strings.Cut(sf.Hostname, ".")
	major, _, _ := strings.Cut(sf.OSVersion, ".")
	facts := map[string]interface{}{
		"hostname":                   short,
		"nodename":                   sf.Hostname,
		"fqdn":                       sf.FQDN,
		"os_family":                  sf.OSFamily,
		"distribution":               ansibleDistribution(sf.Distribution),
		"distribution_version":       sf.OSVersion,
		"distribution_major_version": major,
		"distribution_release":       sf.OSCodename,
		"architecture":               sf.Architecture,
		"system":                     sf.Kernel,
		"kernel":                     sf.KernelVersion,
		"processor_cores":            sf.CPUCores,
		"processor_vcpus":            sf.CPUCores,
		"memtotal_mb":                sf.MemTotalMB,
		"default_ipv4":               map[string]interface{}{"address": sf.DefaultIPv4},
		"virtualization_type":        sf.VirtualizationType,
		"virtualization_role":        sf.VirtualizationRole,
		"local":                      localFacts(sf.Local),
		"user_id":                    sf.Username,
		"pkg_mgr":                    packageManager(sf.OSFamily, sf.Distribution, major),
		"date_time":                  onigirazu["onigirazu_date_time"],
		"env":                        onigirazu["onigirazu_env"],
	}
	vars := map[string]interface{}{"ansible_facts": facts}
	for k, v := range facts {
		vars["ansible_"+k] = v
	}
	return vars
}

// localFacts is ansible_local, an empty map when there are none
func localFacts(local map[string]interface{}) map[string]interface{} {
	if local == nil {
		return map[string]interface{}{}
	}
	return local
}

// The task shares only immutable inventory definitions. Writes save the
// previous runtime layer under the engine lock, even after the first read.
type taskInventory struct {
	firstHost     string
	addHost       bool
	before, facts map[string]map[string]any
	capture       func()
	hosts         map[string]*types.Host
	groups        map[string]any
	added         map[string]inventory.RuntimeValues
	play          map[string]any
	magic         map[string]any
}

func (e *ExecutionEngine) taskInventory(ctx context.Context, vars map[string]any) context.Context {
	view := &taskInventory{before: map[string]map[string]any{}, play: vars}
	e.mutex.RLock()
	view.magic = make(map[string]any)
	e.addMagicVars(view.magic)
	e.mutex.RUnlock()
	view.capture = sync.OnceFunc(func() {
		hosts, groups, ok := e.inventoryView.get(e.inventoryMgr)
		if !ok {
			return
		}
		view.groups = groups
		view.hosts = make(map[string]*types.Host, len(hosts))
		inv, _ := e.inventoryMgr.(interface {
			RuntimeVars(string) inventory.RuntimeValues
		})
		for i := range hosts {
			name := hosts[i].Name
			view.hosts[name] = &hosts[i]
			if inv != nil {
				if added := inv.RuntimeVars(name); len(added.Latest) > 0 {
					if view.added == nil {
						view.added = map[string]inventory.RuntimeValues{}
					}
					view.added[name] = added
				}
			}
		}
	})
	return context.WithValue(ctx, inventoryKey{}, view)
}

// Each reader owns its cache, including references between host scopes.
func (e *ExecutionEngine) hostMap(ctx context.Context, view *taskInventory) *expression.IndexedMap {
	cache := map[string]any{}
	m := &expression.IndexedMap{}
	m.Lookup = func(name string) (any, bool) {
		if v, ok := cache[name]; ok {
			return v, true
		}
		view.capture()
		h := view.hosts[name]
		if h == nil && name == "localhost" && view.hosts != nil {
			// not in the inventory: it can be read, but is not listed
			if local, err := e.inventoryMgr.GetHosts(name); err == nil && len(local) == 1 && local[0].Name == name {
				h = &local[0]
			}
		}
		if h == nil {
			return nil, false
		}
		vars := e.snapshotHost(ctx, view, h, m)
		cache[name] = vars
		return vars, true
	}
	var entries map[string]any
	m.Entries = func() map[string]any {
		if entries != nil {
			return entries
		}
		view.capture()
		entries = make(map[string]any, len(view.hosts))
		for name := range view.hosts {
			entries[name] = expression.Deferred(name, func() (any, error) { v, _ := m.Lookup(name); return v, nil })
		}
		return entries
	}
	return m
}

// Bind only source definitions. Runtime layers are already values, even
// when their text looks identical to a playbook expression.
func (e *ExecutionEngine) snapshotHost(ctx context.Context, view *taskInventory, h *types.Host, m *expression.IndexedMap) map[string]any {
	vars := e.layerHostVariables(h, view.play, true, view)
	delete(vars, "hostvars")
	delete(vars, "groups")
	maps.Copy(vars, view.magic)
	pending := map[string]any{}
	e.mutex.RLock()
	facts, stored := e.snapshotLayers(h.Name, view)
	for k, v := range vars {
		if notLazy[k] || k == "group_names" {
			continue
		}
		if _, extra := e.extraVars[k]; extra {
			continue
		}
		if x, ok := stored[k]; ok {
			if _, included := x.(includedDefinition); !included {
				continue
			}
		} else {
			if _, fact := facts[k]; fact {
				continue
			}
			if _, data := view.added[h.Name].Latest[k]; data {
				continue
			}
			if (k == "onigirazu_host" && v == h.Address) || (k == "onigirazu_hostname" && v == h.Name) {
				continue
			}
		}
		if hasTemplate(v) {
			pending[k] = v
			delete(vars, k)
		}
	}
	e.mutex.RUnlock()
	if len(pending) > 0 {
		local := expression.WithScope(ctx, pending)
		env := expression.EvaluationVars(local, e.expressionVariables(vars))
		env["hostvars"], env["groups"] = m, view.groups
		e.bindDefinitions(local, env, pending)
		maps.Copy(vars, pending)
	}

	return vars
}

func (e *ExecutionEngine) withMagicVariables(variables map[string]any) map[string]any {
	hosts, groups, ok := e.inventoryView.get(e.inventoryMgr)
	if !ok {
		return variables
	}

	// nested task lists (blocks, run_once) come here again: start from the
	// variables without an earlier snapshot, or hostvars would nest
	base := make(map[string]any, len(variables)+2)
	maps.Copy(base, variables)
	delete(base, "hostvars")
	delete(base, "groups")
	hostvars := make(map[string]interface{}, len(hosts))
	for i := range hosts {
		hostvars[hosts[i].Name] = e.hostVariables(&hosts[i], base)
	}
	base["hostvars"], base["groups"] = hostvars, groups
	return base
}

// inventorySnapshot holds the inventory's hosts and the groups variable for
// a run: building them for every task (a host view per host, every group's
// members) cost a share of the run that grew with the inventory
type inventorySnapshot struct {
	mu      sync.Mutex
	valid   bool
	changed bool
	hosts   []types.Host
	groups  map[string]interface{}
}

func (s *inventorySnapshot) reset(hosts []types.Host, changed bool) {
	s.mu.Lock()
	s.valid, s.hosts, s.groups = false, hosts, nil
	s.changed = changed
	s.mu.Unlock()
}

// get returns the snapshot, taking it on first use; ok is false without an
// inventory. The groups map is shared: nothing changes it in place.
func (s *inventorySnapshot) get(inv interfaces.InventoryManager) (hosts []types.Host, groups map[string]interface{}, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.valid {
		return s.hosts, s.groups, true
	}
	all := s.hosts
	if all == nil {
		var err error
		all, err = inv.GetHosts("all")
		if err != nil {
			return nil, nil, false
		}
	}
	groups = map[string]interface{}{}
	names := make([]interface{}, 0, len(all))
	for _, h := range all {
		names = append(names, h.Name)
	}
	groups["all"] = names
	groups["ungrouped"] = []interface{}{} // Ansible has it also when it is empty
	groupNames := inv.ListGroups()
	sort.Strings(groupNames)
	for _, name := range groupNames {
		if name == "all" {
			continue
		}
		members, err := inv.GetHosts(name)
		if err != nil {
			continue
		}
		list := make([]interface{}, 0, len(members))
		for _, m := range members {
			list = append(list, m.Name)
		}
		groups[name] = list
	}
	s.valid, s.hosts, s.groups = true, all, groups
	return all, groups, true
}

// ansibleDistribution is the distribution name as Ansible spells it: the
// os-release ID "rocky" is "Rocky", "rhel" is "RedHat"
func ansibleDistribution(id string) string {
	names := map[string]string{
		"ubuntu": "Ubuntu", "debian": "Debian", "rocky": "Rocky", "almalinux": "AlmaLinux",
		"centos": "CentOS", "rhel": "RedHat", "redhat": "RedHat", "fedora": "Fedora", "amzn": "Amazon",
		"ol": "OracleLinux", "sles": "SLES", "opensuse-leap": "openSUSE Leap", "arch": "Archlinux",
		"alpine": "Alpine", "linuxmint": "Linux Mint", "darwin": "MacOSX", "macos": "MacOSX",
	}
	if name, ok := names[strings.ToLower(id)]; ok {
		return name
	}
	return id
}

// addMagicVars sets the Ansible variables about the run itself; the caller
// holds the read lock
func (e *ExecutionEngine) addMagicVars(vars map[string]interface{}) {
	vars["ansible_check_mode"] = e.checkMode
	vars["ansible_diff_mode"] = e.showDiff
	if e.limit != "" {
		vars["ansible_limit"] = e.limit
	}
	all, batch := e.playHostLists()
	vars["ansible_play_hosts_all"] = all
	vars["ansible_play_batch"] = batch
	vars["ansible_play_hosts"] = batch
	vars["play_hosts"] = batch // the old name, still set by Ansible
	for name, value := range e.extraVars {
		if notLazy[name] {
			vars[name] = value
		}
	}
}

// magicLists caches the play host lists of the magic variables: built for
// every host of every task they made each task quadratic in the hosts
type magicLists struct {
	mu         sync.Mutex
	version    uint64
	valid      bool
	all, batch []interface{}
}

// playHostLists are ansible_play_hosts_all and ansible_play_batch, built
// again only when the hosts changed (the caller holds e.mutex for reading).
// The lists are shared: nothing changes them in place.
func (e *ExecutionEngine) playHostLists() (all, batch []interface{}) {
	m := &e.magic
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.valid && m.version == e.hostsVersion {
		return m.all, m.batch
	}
	list := func(names []string, skipFailed bool) []interface{} {
		out := make([]interface{}, 0, len(names))
		for _, n := range names {
			if skipFailed && e.failedHosts[n] {
				continue
			}
			out = append(out, n)
		}
		return out
	}
	names := e.batchHosts
	if len(names) == 0 {
		names = e.playHosts
	}
	m.all, m.batch = list(e.playHosts, false), list(names, true)
	m.version, m.valid = e.hostsVersion, true
	return m.all, m.batch
}

// SetCheckMode tells the run it is a check (ansible_check_mode)
func (e *ExecutionEngine) SetCheckMode(check bool) {
	e.checkMode = check
}

// packageManager is Ansible's ansible_pkg_mgr from the OS family
func packageManager(family, distribution, major string) string {
	switch strings.ToLower(family) {
	case "debian":
		return "apt"
	case "redhat":
		if strings.EqualFold(distribution, "fedora") {
			return "dnf"
		}
		if n, err := strconv.Atoi(major); err == nil && n < 8 {
			return "yum"
		}
		return "dnf"
	case "suse":
		return "zypper"
	case "archlinux":
		return "pacman"
	case "alpine":
		return "apk"
	}
	return "unknown"
}
