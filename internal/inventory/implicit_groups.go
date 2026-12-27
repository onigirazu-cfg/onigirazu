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

// implicitHosts returns the entries "all" and "ungrouped" have for the hosts of
// a source that is about to be merged.
func (msl *MultiSourceLoader) implicitHosts(inv *types.Inventory) (all, ungrouped map[string]*types.Host) {
	all, ungrouped = map[string]*types.Host{}, map[string]*types.Host{}
	for _, group := range inv.Groups {
		for host := range group.Hosts {
			for name, entries := range map[string]map[string]*types.Host{"all": all, "ungrouped": ungrouped} {
				if g := msl.groupMap[name]; g != nil {
					if entry, ok := g.Hosts[host]; ok {
						entries[host] = entry
					}
				}
			}
		}
	}
	return all, ungrouped
}

// settleImplicitGroups updates "all" and "ungrouped" after a source is merged.
// A host leaves "ungrouped" once a source puts it in a group, and its entry in
// "all" follows the order of the sources. oldAll and oldUngrouped come from
// implicitHosts, before the merge.
func (msl *MultiSourceLoader) settleImplicitGroups(inv *types.Inventory, oldAll, oldUngrouped map[string]*types.Host) {
	hosts := map[string]bool{}
	for _, group := range inv.Groups {
		for host := range group.Hosts {
			hosts[host] = true
		}
	}
	order := groupOrder(msl.groupMap)
	for host := range hosts {
		msl.settleUngrouped(inv, host, oldUngrouped[host])

		// The source's own view of the host from all of its groups, and the
		// older settings in groups that only earlier sources gave the host.
		var later, first, stale *types.Host
		for _, name := range order {
			entry, listed := sourceHost(inv, name, host)
			switch {
			case listed:
				if !implicitGroup(name) {
					entry = msl.groupMap[name].Hosts[host] // completed by settleUngrouped
				}
				if first == nil {
					first, later = entry, entry
				} else if entry != nil && entry != first {
					later = msl.overlayHost(entry, later)
				}
			case name != "all":
				if entry = msl.groupMap[name].Hosts[host]; entry != nil {
					stale = msl.overlayHost(entry, stale)
				}
			}
		}
		if later == nil {
			continue
		}
		earlier, listed := oldAll[host]
		if earlier == nil {
			earlier = stale
		} else if entry, _ := sourceHost(inv, "all", host); entry != nil && stale == nil {
			earlier = nil // the source replaces its entry in "all"
		}
		if _, inAll := sourceHost(inv, "all", host); earlier == nil && !listed && !inAll {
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

func sourceHost(inv *types.Inventory, group, host string) (*types.Host, bool) {
	g := inv.Groups[group]
	if g == nil {
		return nil, false
	}
	entry, ok := g.Hosts[host]
	return entry, ok
}

// settleUngrouped takes a host out of "ungrouped" if it is in a group. The
// group's entry keeps the settings that only the "ungrouped" one has.
func (msl *MultiSourceLoader) settleUngrouped(inv *types.Inventory, host string, old *types.Host) {
	ungrouped := msl.groupMap["ungrouped"]
	if ungrouped == nil {
		return
	}
	if _, ok := ungrouped.Hosts[host]; !ok {
		return
	}
	loose, _ := sourceHost(inv, "ungrouped", host)
	groups := map[string]*types.Group{}
	regrouped := false
	for name, group := range msl.groupMap {
		if _, ok := group.Hosts[host]; ok && !implicitGroup(name) {
			groups[name] = group
			_, listed := sourceHost(inv, name, host)
			regrouped = regrouped || listed
		}
	}
	if len(groups) == 0 {
		return
	}
	for name, group := range groups {
		entry := group.Hosts[host]
		if _, listed := sourceHost(inv, name, host); listed {
			if loose != nil && loose != entry {
				entry = msl.overlayHost(loose, entry)
			}
			if old != nil {
				entry = msl.overlayHost(old, entry)
			}
		} else if loose != nil && !regrouped {
			// The source lists a host of an existing group outside any group.
			entry = msl.overlayHost(entry, loose)
		}
		group.Hosts[host] = entry
	}
	delete(ungrouped.Hosts, host)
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
		noAddress := i == 0 && later.AddressDefault && value == later.Name
		if setIn(later, f.vars) || (value != "" && !noAddress) {
			drop(f.vars)
		} else {
			*f.field(&merged) = *f.field(earlier)
			if i == 0 {
				merged.AddressDefault = earlier.AddressDefault
			}
		}
	}
	if secrets == nil {
		secrets = later.ConnectionSecrets
	} else {
		maps.Copy(secrets, later.ConnectionSecrets)
	}
	merged.ConnectionSecrets = secrets
	if merged.Address == "" {
		merged.Address, merged.AddressDefault = later.Address, later.AddressDefault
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
