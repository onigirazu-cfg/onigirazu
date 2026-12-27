package inventory

import (
	"maps"
	"slices"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func implicitGroup(name string) bool { return name == "all" || name == "ungrouped" }

// groupOrder lists the groups with "all" first: its entry of a host is the one
// that follows the order of the sources.
func groupOrder(groups map[string]*types.Group) []string {
	names := slices.Sorted(maps.Keys(groups))
	if i := slices.Index(names, "all"); i > 0 {
		names = slices.Insert(slices.Delete(names, i, i+1), 0, "all")
	}
	return names
}

// settleImplicitGroups updates "all" and "ungrouped" after a source is merged.
// oldAll and oldUngrouped are their entries from before the merge.
func (msl *MultiSourceLoader) settleImplicitGroups(inv *types.Inventory, oldAll, oldUngrouped map[string]*types.Host) {
	msl.settleUngrouped(inv, oldUngrouped)

	// The source's own view of each host, from all of its groups.
	incoming := map[string]*types.Host{}
	first := map[string]*types.Host{}
	for _, name := range groupOrder(inv.Groups) {
		for host, entry := range inv.Groups[name].Hosts {
			switch {
			case entry == nil || entry == first[host]:
			case first[host] == nil:
				first[host], incoming[host] = entry, entry
			default:
				incoming[host] = msl.overlayHost(entry, incoming[host])
			}
		}
	}
	// Groups that only earlier sources gave the host still hold older settings.
	stale := map[string]*types.Host{}
	for _, name := range groupOrder(msl.groupMap) {
		if name == "all" {
			continue
		}
		for host, entry := range msl.groupMap[name].Hosts {
			if entry == nil || stale[host] != nil || incoming[host] == nil {
				continue
			}
			if g := inv.Groups[name]; g != nil {
				if _, ok := g.Hosts[host]; ok {
					continue
				}
			}
			stale[host] = entry
		}
	}
	for host, later := range incoming {
		earlier, listed := oldAll[host]
		if earlier == nil {
			earlier = stale[host]
		} else if g := inv.Groups["all"]; g != nil && g.Hosts[host] != nil && stale[host] == nil {
			continue // the source replaces its entry in "all"
		}
		if earlier == nil && !listed {
			continue
		}
		all := msl.groupMap["all"]
		if all == nil {
			all = &types.Group{Name: "all", Hosts: map[string]*types.Host{}, Vars: map[string]any{}}
			msl.groupMap["all"] = all
		}
		all.Hosts[host] = msl.overlayHost(earlier, later)
	}
}

// settleUngrouped takes a host out of "ungrouped" once a source puts it in a
// group. The group's entry keeps the settings that only the old entry has.
func (msl *MultiSourceLoader) settleUngrouped(inv *types.Inventory, oldUngrouped map[string]*types.Host) {
	ungrouped := msl.groupMap["ungrouped"]
	if ungrouped == nil {
		return
	}
	for host := range ungrouped.Hosts {
		grouped, regrouped := false, false
		for name, group := range msl.groupMap {
			if _, ok := group.Hosts[host]; !ok || implicitGroup(name) {
				continue
			}
			grouped = true
			if g := inv.Groups[name]; g != nil {
				if later, ok := g.Hosts[host]; ok {
					regrouped = true
					if old := oldUngrouped[host]; old != nil {
						group.Hosts[host] = msl.overlayHost(old, later)
					}
				}
			}
		}
		if !grouped {
			continue
		}
		// The source lists a host of an existing group outside any group.
		var later *types.Host
		if g := inv.Groups["ungrouped"]; g != nil {
			later = g.Hosts[host]
		}
		if later != nil && !regrouped {
			for name, group := range msl.groupMap {
				if earlier := group.Hosts[host]; earlier != nil && !implicitGroup(name) {
					group.Hosts[host] = msl.overlayHost(earlier, later)
				}
			}
		}
		delete(ungrouped.Hosts, host)
	}
}

// hostFields are the connection fields with the variables that can set them.
var hostFields = []struct {
	field func(*types.Host) *string
	vars  []string
}{
	{func(h *types.Host) *string { return &h.Address }, []string{"onigirazu_host", "ansible_host", "address"}},
	{func(h *types.Host) *string { return &h.User }, []string{"onigirazu_user", "ansible_user", "ansible_ssh_user", "user"}},
	{func(h *types.Host) *string { return &h.Password }, []string{"onigirazu_password", "ansible_password", "ansible_ssh_pass", "password"}},
	{func(h *types.Host) *string { return &h.KeyFile }, []string{"onigirazu_ssh_private_key_file", "ansible_ssh_private_key_file", "ansible_private_key_file", "key_file"}},
	{func(h *types.Host) *string { return &h.BecomePassword }, []string{"onigirazu_become_password", "ansible_become_password", "ansible_become_pass", "ansible_sudo_pass"}},
}

var portVars = []string{"onigirazu_port", "ansible_port", "ansible_ssh_port", "port", "_original_port"}

// overlayHost returns a copy of later completed with what only earlier sets.
// Whether to skip the host key check always comes from later: a source that
// does not ask for it gets the check.
func (msl *MultiSourceLoader) overlayHost(earlier, later *types.Host) *types.Host {
	if earlier == nil {
		return later
	}
	if later == nil {
		later = &types.Host{Name: earlier.Name, InsecureIgnoreHostKey: earlier.InsecureIgnoreHostKey}
	}
	merged := *later
	vars := maps.Clone(earlier.Vars)
	if vars == nil {
		vars = map[string]interface{}{}
	}
	secrets := maps.Clone(earlier.ConnectionSecrets)
	drop := func(names []string) {
		for _, name := range names {
			delete(vars, name)
			delete(secrets, name)
		}
	}
	setIn := func(h *types.Host, names []string) bool {
		return slices.ContainsFunc(names, func(name string) bool {
			return name != "_original_port" && (h.Vars[name] != nil || h.ConnectionSecrets[name] != nil)
		})
	}
	for i, f := range hostFields {
		value := *f.field(later)
		// The parsers put the host's name into an address nobody set.
		noAddress := i == 0 && value == later.Name
		if setIn(later, f.vars) || (value != "" && !noAddress) {
			drop(f.vars)
		} else {
			*f.field(&merged) = *f.field(earlier)
		}
	}
	if secrets == nil {
		secrets = later.ConnectionSecrets
	} else {
		maps.Copy(secrets, later.ConnectionSecrets)
	}
	merged.ConnectionSecrets = secrets
	if merged.Address == "" {
		merged.Address = later.Address
	}
	original, marked := later.Vars["_original_port"].(int)
	defaultPort := marked && original == 0
	keepPort := !setIn(later, portVars) && (later.Port == 0 || defaultPort)
	if keepPort {
		merged.Port = earlier.Port
	} else {
		drop(portVars)
	}
	for name, value := range later.Vars {
		if name != "_original_port" || !keepPort {
			vars[name] = value
		}
	}
	merged.Vars = vars
	if msl.trackSources {
		before, after := msl.sources.hostDefinitions[earlier], msl.sources.hostDefinitions[later]
		labels := msl.sources.hostLabels(&merged)
		for name := range vars {
			if _, ok := later.Vars[name]; ok {
				labels[name] = after[name]
			} else {
				labels[name] = before[name]
			}
		}
	}
	return &merged
}
