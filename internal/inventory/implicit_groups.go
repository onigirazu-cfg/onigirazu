package inventory

import (
	"maps"
	"slices"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func implicitGroup(name string) bool { return name == "all" || name == "ungrouped" }

// settleImplicitGroups updates "all" and "ungrouped" after a source is merged.
// Every host is in "all", and a host leaves "ungrouped" once a source puts it
// in a group, so an entry kept there from an earlier source must neither hide
// newer settings nor lose the ones only it has. oldAll and oldUngrouped are the
// entries from before the merge.
func (msl *MultiSourceLoader) settleImplicitGroups(inv *types.Inventory, oldAll, oldUngrouped map[string]*types.Host) {
	incoming := func(group, host string) *types.Host {
		if g := inv.Groups[group]; g != nil {
			return g.Hosts[host]
		}
		return nil
	}
	names := slices.Sorted(maps.Keys(inv.Groups))
	for host, old := range oldAll {
		if incoming("all", host) != nil {
			continue
		}
		for _, name := range names {
			if later := incoming(name, host); later != nil {
				msl.groupMap["all"].Hosts[host] = msl.overlayHost(old, later)
				break
			}
		}
	}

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
		if later := incoming("ungrouped", host); later != nil && !regrouped {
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
	if later == nil {
		later = &types.Host{Name: earlier.Name, InsecureIgnoreHostKey: earlier.InsecureIgnoreHostKey}
	}
	merged := *later
	vars := maps.Clone(earlier.Vars)
	if vars == nil {
		vars = map[string]interface{}{}
	}
	drop := func(names []string) {
		for _, name := range names {
			delete(vars, name)
		}
	}
	setIn := func(h *types.Host, names []string) bool {
		return slices.ContainsFunc(names, func(name string) bool { return name != "_original_port" && h.Vars[name] != nil })
	}
	for _, f := range hostFields {
		value := *f.field(later)
		switch {
		case setIn(later, f.vars) || (value != "" && value != later.Name):
			drop(f.vars)
		default:
			*f.field(&merged) = *f.field(earlier)
		}
	}
	if merged.Address == "" {
		merged.Address = later.Address
	}
	_, defaultPort := later.Vars["_original_port"]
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
