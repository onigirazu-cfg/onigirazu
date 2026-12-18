package managed

import (
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/modules"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// Declaration belongs to one task occurrence, independent of its printable
// key (which can repeat). Pending hosts have not reached it yet.
type Declaration struct {
	Key, Module, Delegate string
	Pending               map[string]bool
}

// Family classifies declarations without reading arguments. A dynamic
// action or an unexecuted include can manage any family.
func Family(module string) string {
	module = types.ShortModuleName(module)
	switch module {
	case "apt", "yum", "dnf", "package":
		return "package"
	case "service", "systemd":
		return "service"
	case "user", "group":
		return module
	case "unarchive":
		return "file"
	case types.DynamicAction, "include", "include_tasks", "import_tasks", "include_role", "import_role":
		return "*"
	}
	if expression.HasTemplate(module) {
		return "*"
	}
	if len(modules.CapturePathKeys(module)) > 0 {
		return "file"
	}
	return ""
}

type familyKey struct{ host, family string }
type holds map[familyKey]string

func (h holds) add(host, module, key string) {
	switch types.ShortModuleName(module) {
	case "include", "include_tasks", "import_tasks", "include_role", "import_role":
		// A skipped include can contain tasks delegated anywhere.
		if host != "" {
			host = "*"
		}
	}
	family := Family(module)
	if family == "" {
		return
	}
	if key == "" {
		key = module
	}
	if expression.HasTemplate(host) {
		host = "*"
	}
	k := familyKey{host, family}
	if h[k] == "" {
		h[k] = key
	}
}

func (h holds) reason(r *Record) string {
	for _, k := range []familyKey{{r.Host, r.Type}, {r.Host, "*"}, {"*", r.Type}, {"*", "*"}} {
		if why := h[k]; why != "" {
			return why
		}
	}
	if r.Delegated {
		return h.delegateReason(r.Type)
	}
	return ""
}

// An empty host indexes delegated declarations regardless of target name.
func (h holds) delegateReason(family string) string {
	if key := h[familyKey{"", family}]; key != "" {
		return key
	}
	return h[familyKey{"", "*"}]
}

func (run Run) holds() holds {
	held := holds{}
	for _, d := range run.Scopes.Declarations {
		// Delegate names can change without changing the machine.
		if d.Delegate != "" {
			held.add("", d.Module, d.Key)
		}
		for host := range d.Pending {
			held.add(host, d.Module, d.Key)
			if d.Delegate != "" {
				held.add(strings.TrimSpace(d.Delegate), d.Module, d.Key)
			}
		}
	}
	for _, p := range run.Result.Plays {
		for _, h := range p.Hosts {
			for _, t := range h.Tasks {
				family := Family(t.Module)
				missing := len(t.Resources) == 0 && family != "" && family != "*"
				if t.Skipped || t.Failed || t.RolledBack || t.ModuleFailed || missing {
					module := t.Module
					if t.Dynamic {
						module = types.DynamicAction
					}
					held.add(h.Host, module, t.TaskKey)
					if t.Delegate != "" {
						held.add(t.Delegate, module, t.TaskKey)
					}
				}
			}
		}
	}
	return held
}
