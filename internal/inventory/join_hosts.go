package inventory

import (
	"fmt"
	"maps"
	"slices"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// joinedHost is one host with its settings from all inventory sources.
type joinedHost struct {
	host    *types.Host
	sources int
	// native: a source of the native formats describes the host. There a host may
	// differ from group to group, so its entries stay as they are.
	native bool
	labels map[string]string // the source of each setting
}

type joinedHosts struct {
	hosts map[string]*joinedHost
}

// ansibleStyle tells whether the settings of a host are Ansible variables.
func ansibleStyle(host *types.Host) bool {
	return host != nil && (host.AnsibleHost || host.HostLine != nil)
}

// joinHosts adds the hosts of one source to those of the earlier ones. In INI and
// Ansible YAML a host is the same in all groups of a file.
func (msl *MultiSourceLoader) joinHosts(inv *types.Inventory, source string) {
	if inv == nil {
		return
	}
	seen := make(map[string]bool)
	entry := func(name string) *joinedHost {
		if msl.joined.hosts[name] == nil {
			msl.joined.hosts[name] = &joinedHost{labels: make(map[string]string)}
		}
		return msl.joined.hosts[name]
	}
	for i := range inv.Hosts {
		host := &inv.Hosts[i]
		name := host.Name
		if name == "" {
			name = host.Address
		}
		if name == "" {
			continue
		}
		joined := entry(name)
		if !ansibleStyle(host) {
			joined.native = true
			continue
		}
		if seen[name] { // INI lists it once for each group
			continue
		}
		seen[name] = true
		joined.sources++
		if joined.host == nil {
			joined.host = host
		} else {
			if port := settingOf(host, "ansible_port"); host.PortInName && fmt.Sprint(port) != fmt.Sprint(settingOf(joined.host, "ansible_port")) {
				msl.logger.Warn("host %s: port %v in the name is ignored in %s, an earlier inventory lists the host; use ansible_port", name, port, source)
			}
			joined.host = joinHost(joined.host, host)
		}
		for name := range settingNames(host) {
			if name == "ansible_port" && host.PortInName && joined.sources > 1 ||
				name == types.LoginInName && joined.host.HostLine[name] != host.HostLine[name] {
				continue // not used
			}
			joined.labels[name] = source
		}
		left := settingNames(joined.host)
		maps.DeleteFunc(joined.labels, func(name, _ string) bool { return !left[name] })
	}
	for _, group := range inv.Groups {
		if group == nil {
			continue
		}
		for name, host := range group.Hosts {
			joined := entry(name)
			if bareHost(name, host) {
				continue // only names the host, its settings are elsewhere
			}
			if !ansibleStyle(host) || !seen[name] {
				joined.native = true
			}
		}
	}
}

// finishJoined gives a host from several sources all its settings in every group.
func (msl *MultiSourceLoader) finishJoined() {
	for name, joined := range msl.joined.hosts {
		if joined.native || joined.sources < 2 {
			continue
		}
		msl.hostMap[name] = joined.host
		if msl.trackSources {
			maps.Copy(msl.sources.hostLabels(joined.host), joined.labels)
			msl.sources.lineLabels[name] = joined.labels
		}
		for _, group := range msl.groupMap {
			if _, member := group.Hosts[name]; member {
				entry := *joined.host
				group.Hosts[name] = &entry
				if msl.trackSources {
					msl.sources.hostLabels(&entry)
				}
			}
		}
	}
}

// linkBareHosts fills native group entries from the merged host list.
func (msl *MultiSourceLoader) linkBareHosts() {
	for _, group := range msl.groupMap {
		for name, host := range group.Hosts {
			if !bareHost(name, host) {
				// A bare INI or Ansible entry can follow a native host list.
				base := msl.hostMap[name]
				if ansibleStyle(host) && host.Vars["_original_port"] == 0 && base != nil && base.Port != 0 && base.Vars["_original_port"] != 0 {
					entry := *host
					entry.Port, entry.ListDefault = base.Port, false
					entry.Vars = maps.Clone(host.Vars)
					delete(entry.Vars, "_original_port")
					group.Hosts[name] = &entry
				}
				continue
			}
			if host == nil && msl.definedInGroup(name) {
				continue // the manager takes the entry of the other group
			}
			base := msl.hostMap[name]
			if base == nil && host == nil {
				base = msl.entryNamed(name)
			}
			if base == nil {
				if host != nil && host.Name != "" {
					continue
				}
				// _original_port 0: a group may set the port
				base = &types.Host{Name: name, Address: name, Port: 22, Vars: map[string]interface{}{"_original_port": 0}}
			}
			entry := *base
			entry.Kept = host != nil && host.Kept
			entry.Vars = maps.Clone(base.Vars)
			group.Hosts[name] = &entry
			if msl.trackSources {
				maps.Copy(msl.sources.hostLabels(&entry), msl.sources.hostLabels(base))
			}
		}
	}
}

func (msl *MultiSourceLoader) definedInGroup(name string) bool {
	for range hostEntries(msl.groupMap, name) {
		return true
	}
	return false
}

// entryNamed finds the entry that a group has for the host under another key.
func (msl *MultiSourceLoader) entryNamed(name string) *types.Host {
	for _, group := range slices.Sorted(maps.Keys(msl.groupMap)) {
		hosts := msl.groupMap[group].Hosts
		for _, key := range slices.Sorted(maps.Keys(hosts)) {
			if host := hosts[key]; key != name && host != nil && host.Name == name {
				return host
			}
		}
	}
	return nil
}

// bareHost tells whether a native group entry only names its host.
func bareHost(name string, host *types.Host) bool {
	if host == nil {
		return true
	}
	// The enhanced parser records the default port in Vars.
	noVars := len(host.Vars) == 0 || len(host.Vars) == 1 && host.Vars["_original_port"] == 0
	return !ansibleStyle(host) && (host.Name == "" || host.Name == name) &&
		(host.Address == "" || host.Address == name) && (host.Port == 0 || host.Port == 22 && host.Vars["_original_port"] == 0) &&
		host.User == "" && host.Password == "" && host.KeyFile == "" && !host.InsecureIgnoreHostKey &&
		host.BecomePassword == "" && host.SSHArgs == "" && len(host.ConnectionSecrets) == 0 && noVars
}

// finishUngrouped puts the hosts that are in no group but "all" into "ungrouped"
// and takes those with a group out of it, over all sources, as Ansible does.
func (msl *MultiSourceLoader) finishUngrouped() {
	grouped, listed := make(map[string]bool), make(map[string]bool)
	for name, group := range msl.groupMap {
		if group == nil {
			continue
		}
		record := func(host string) {
			listed[host] = true
			if name != "all" && name != "ungrouped" {
				grouped[host] = true
			}
		}
		for host, entry := range group.Hosts {
			record(host)
			if entry != nil && entry.Name != "" {
				record(entry.Name)
			}
		}
	}
	ungrouped := msl.groupMap["ungrouped"]
	if ungrouped != nil {
		maps.DeleteFunc(ungrouped.Hosts, func(name string, host *types.Host) bool {
			return grouped[name] && ansibleStyle(host)
		})
	}
	for name, host := range msl.hostMap {
		// a host in the list of a native file may be in no group, not even "all"
		joined := msl.joined.hosts[name]
		if grouped[name] || listed[name] && (joined == nil || joined.native) {
			continue
		}
		if ungrouped == nil {
			ungrouped = &types.Group{Name: "ungrouped", Vars: make(map[string]interface{})}
			msl.groupMap["ungrouped"] = ungrouped
		}
		if ungrouped.Hosts == nil {
			ungrouped.Hosts = make(map[string]*types.Host)
		}
		if ungrouped.Hosts[name] == nil {
			entry := *host
			ungrouped.Hosts[name] = &entry
			if msl.trackSources {
				maps.Copy(msl.sources.hostLabels(&entry), msl.sources.hostLabels(host))
			}
		}
	}
}

func settingNames(host *types.Host) map[string]bool {
	names := make(map[string]bool)
	for _, settings := range []map[string]interface{}{host.Vars, host.HostLine, host.ConnectionSecrets} {
		for name := range settings {
			names[name] = true
		}
	}
	return names
}

// settingOf is the value of a setting under this name, nil when it is not set
// or empty.
func settingOf(host *types.Host, name string) interface{} {
	for _, settings := range []map[string]interface{}{host.HostLine, host.ConnectionSecrets, host.Vars} {
		if value := settings[name]; value != nil && value != "" {
			return value
		}
	}
	return nil
}

// joinHost is the host with the settings of both sources, a setting of the later
// one replaces the setting of the same name.
func joinHost(earlier, later *types.Host) *types.Host {
	host := *earlier
	host.AnsibleHost = earlier.AnsibleHost || later.AnsibleHost
	host.Vars = maps.Clone(earlier.Vars)
	host.HostLine = maps.Clone(earlier.HostLine)
	host.ConnectionSecrets = maps.Clone(earlier.ConnectionSecrets)
	drop := func(name string) {
		delete(host.Vars, name)
		delete(host.HostLine, name)
		delete(host.ConnectionSecrets, name)
	}
	for _, name := range later.Emptied {
		drop(name)
		if name == "ansible_user" {
			drop(types.LoginInName)
		}
	}
	// deploy@app is the same as ansible_user, a stronger name keeps its value
	_, login := later.HostLine[types.LoginInName]
	if login && (settingOf(later, "onigirazu_user") != nil || settingOf(later, "ansible_ssh_user") != nil ||
		settingOf(&host, "onigirazu_user") != nil || settingOf(&host, "ansible_ssh_user") != nil) {
		login = false
	}
	add := func(to *map[string]interface{}, from map[string]interface{}) {
		for name, value := range from {
			if name == "ansible_port" && later.PortInName || name == types.LoginInName && !login {
				continue
			}
			if *to == nil {
				*to = make(map[string]interface{})
			}
			(*to)[name] = value
		}
	}
	for name := range settingNames(later) {
		if name == "ansible_port" {
			if later.PortInName {
				continue
			}
			host.PortInName = false
		}
		if name == types.LoginInName {
			if login {
				drop("ansible_user")
			}
			continue
		}
		if setting, _ := types.ConnectionSetting(name); setting == "ansible_user" && settingOf(later, name) != nil {
			delete(host.HostLine, types.LoginInName)
		}
		drop(name)
	}
	add(&host.Vars, later.Vars)
	add(&host.HostLine, later.HostLine)
	add(&host.ConnectionSecrets, later.ConnectionSecrets)
	setConnectionFields(&host)
	host.ListDefault = false // a joined host takes the plain port of a group
	if host.HostLine != nil && !slices.ContainsFunc(ConnectionNames["ansible_port"], func(k string) bool { return settingOf(&host, k) != nil }) {
		host.Vars["_original_port"] = 0
	} else {
		delete(host.Vars, "_original_port")
	}
	return &host
}

// setConnectionFields reads the fields of a host from its settings. Templates
// are rendered later, in the view of the host.
func setConnectionFields(host *types.Host) {
	host.Address, host.Port, host.User = host.Name, 0, ""
	if host.HostLine != nil {
		host.Port = 22
	}
	host.Password, host.KeyFile, host.BecomePassword = "", "", ""
	if login, ok := host.HostLine[types.LoginInName]; ok {
		host.User = fmt.Sprint(login)
	}
	for setting, names := range ConnectionNames {
		i := slices.IndexFunc(names, func(name string) bool { return settingOf(host, name) != nil })
		if i < 0 {
			continue
		}
		value := settingOf(host, names[i])
		if _, nameOnly := value.(types.InventoryNameOnly); nameOnly || isTemplate(value) {
			continue
		}
		text := fmt.Sprint(value)
		switch setting {
		case "ansible_host":
			host.Address = text
		case "ansible_port":
			var port int
			if _, err := fmt.Sscanf(text, "%d", &port); err == nil && port > 0 {
				host.Port = port
			}
		case "ansible_user":
			host.User = text
		case "ansible_password":
			host.Password = text
		case "ansible_ssh_private_key_file":
			host.KeyFile = text
		case "ansible_become_password":
			host.BecomePassword = text
		}
	}
	check, ok := host.Vars["ansible_ssh_host_key_checking"].(bool)
	host.InsecureIgnoreHostKey = ok && !check
}
