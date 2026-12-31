package managed

import (
	"cmp"
	"path/filepath"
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

// destHold prefixes the family of a hold on the files under one directory
const destHold = "file under "

func (h holds) reason(r *Record) string {
	for _, k := range []familyKey{{r.Host, r.Type}, {r.Host, "*"}, {"*", r.Type}, {"*", "*"}} {
		if why := h[k]; why != "" {
			return why
		}
	}
	if r.Type == "file" {
		// A path through ".." may lead anywhere once symlinks resolve:
		// hold it whenever an archive was extracted on its host.
		id := filepath.Clean(r.ID)
		dotdot := strings.Contains(r.ID, "..")
		// the same reason every run: the deepest dest, then by name
		best, reason := "", ""
		for k, why := range h {
			dest, ok := strings.CutPrefix(k.family, destHold)
			if ok && k.host == r.Host && (dotdot || id == dest || dest == "." && !filepath.IsAbs(id) || strings.HasPrefix(id, strings.TrimSuffix(dest, "/")+"/")) &&
				(reason == "" || len(dest) > len(best) || len(dest) == len(best) && dest < best) {
				best, reason = dest, why
			}
		}
		if reason != "" {
			return reason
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
				// a copied directory names none of its files: hold them
				for _, res := range t.Resources {
					if k := (familyKey{h.Host, destHold + filepath.Clean(res.ID)}); res.Tree && held[k] == "" {
						held[k] = "a directory copied into it may contain it (" + t.TaskKey + ")"
					}
				}
				family := Family(t.Module)
				missing := len(t.Resources) == 0 && family != "" && family != "*"
				// unarchive reports no resources: once it extracted, hold
				// only the files under its dest, which it may have written
				if missing && !t.Skipped && !t.Failed && !t.RolledBack && !t.ModuleFailed &&
					t.Delegate == "" && types.ShortModuleName(t.Module) == "unarchive" {
					if dest, _ := t.Output["dest"].(string); filepath.IsAbs(dest) {
						k := familyKey{h.Host, destHold + filepath.Clean(dest)}
						if held[k] == "" {
							held[k] = "an archive extracted under it may have written it (" + t.TaskKey + ")"
						}
						continue
					}
				}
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

// Older captures have only the path the task used.
func (r *Record) fileKey() [2]string {
	real, _ := r.Before["real_path"].(string)
	return [2]string{r.Host, cmp.Or(real, r.ID)}
}
