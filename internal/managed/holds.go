package managed

import (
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
	reason := "a task that could manage it did not complete"
	if host == "*" {
		reason = "a delegated task could still manage it"
	}
	switch types.ShortModuleName(module) {
	case "include", "include_tasks", "import_tasks", "include_role", "import_role":
		// A skipped include can contain tasks delegated anywhere.
		host = "*"
	}
	family := Family(module)
	if family == "" {
		return
	}
	if key == "" {
		key = module
	}
	k := familyKey{host, family}
	if h[k] == "" {
		h[k] = reason + " (" + key + ")"
	}
}

func (h holds) reason(r *Record) string {
	for _, k := range []familyKey{{r.Host, r.Type}, {r.Host, "*"}, {"*", r.Type}, {"*", "*"}} {
		if why := h[k]; why != "" {
			return why
		}
	}
	return ""
}

func (run Run) holds() holds {
	held := holds{}
	for _, d := range run.Scopes.Declarations {
		if d.Delegate != "" {
			held.add("*", d.Module, d.Key)
			continue
		}
		for host := range d.Pending {
			held.add(host, d.Module, d.Key)
		}
	}
	for _, p := range run.Result.Plays {
		for _, h := range p.Hosts {
			for _, t := range h.Tasks {
				family := Family(t.Module)
				// unarchive never reports resources, even when it succeeds
				missing := len(t.Resources) == 0 && family != "" && family != "*" &&
					types.ShortModuleName(t.Module) != "unarchive"
				if t.Skipped || t.Failed || t.RolledBack || t.ModuleFailed || missing {
					module := t.Module
					if t.Dynamic {
						module = types.DynamicAction
					}
					held.add(h.Host, module, t.TaskKey)
					if t.Delegate != "" {
						held.add("*", module, t.TaskKey)
					}
				}
			}
		}
	}
	return held
}
