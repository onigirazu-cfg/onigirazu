package modules

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/onigirazu-cfg/onigirazu/internal/executor"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// Target paths from Ansible's module argument specs (type=path or elements=path).
var pathArgs = map[string][]string{
	"file":           {"path", "dest", "name", "src"},
	"copy":           {"dest", "src"},
	"template":       {"dest"},
	"stat":           {"path"},
	"lineinfile":     {"path"},
	"blockinfile":    {"path"},
	"replace":        {"path", "dest", "name"},
	"ini_file":       {"path", "dest"},
	"find":           {"paths", "path"},
	"slurp":          {"src", "path"},
	"fetch":          {"src"},
	"tempfile":       {"path"},
	"wait_for":       {"path"},
	"get_url":        {"dest"},
	"git":            {"dest"},
	"subversion":     {"dest", "executable"},
	"assemble":       {"dest", "src"},
	"unarchive":      {"dest", "creates", "src"},
	"archive":        {"path", "dest", "exclude_path"},
	"command":        {"chdir", "creates", "removes"},
	"shell":          {"chdir", "creates", "removes"},
	"expect":         {"chdir", "creates", "removes"},
	"pip":            {"virtualenv", "virtualenv_command", "executable"},
	"user":           {"home", "shell"},
	"apt_key":        {"file", "keyring"},
	"known_hosts":    {"path"},
	"yum_repository": {"reposdir"},
	"mount":          {"path", "src"},
	"sysctl":         {"sysctl_file"},
	"flatpak":        {"executable"},
	"docker_compose": {"project_src", "project_dir", "file", "files", "env_files"},
	"docker_image":   {"path"},
	"mysql_db":       {"target"},
	"postgresql_db":  {"target"},
}

func needsPathLookup(p string) bool { return strings.HasPrefix(p, "~") || pathVar.MatchString(p) }

type pathCheckKey struct{}

// PathCheckError: the check of WithPathCheck refused the expanded task, and
// its module did not run.
type PathCheckError struct{ error }

// WithPathCheck has check look at a task again once its paths are expanded:
// a security policy must see where the task really goes, not "$DIR/x".
func WithPathCheck(ctx context.Context, check func(types.Task) error) context.Context {
	return context.WithValue(ctx, pathCheckKey{}, check)
}

// checkExpanded runs the check of WithPathCheck on the task's own arguments.
func checkExpanded(ctx context.Context, task *types.Task, args map[string]any) error {
	check, _ := ctx.Value(pathCheckKey{}).(func(types.Task) error)
	if check == nil {
		return nil
	}
	own := make(map[string]any, len(task.Args))
	for k := range task.Args {
		own[k] = args[k]
	}
	if err := check(types.Task{Name: task.Name, Module: task.Module, Args: own}); err != nil {
		return PathCheckError{err}
	}
	return nil
}

// expandPathArgs expands the module's path arguments in args; expanded is
// false when there was nothing to expand.
func expandPathArgs(ctx context.Context, host types.Host, module string, args map[string]any) (expanded bool, err error) {
	if module == "known_hosts" && args["path"] == nil {
		args["path"] = "~/.ssh/known_hosts"
	}
	var paths []string
	var setters []func(string)
	add := func(p string, set func(string)) {
		if needsPathLookup(p) {
			paths = append(paths, p)
			setters = append(setters, set)
		}
	}
	for _, k := range pathArgs[module] {
		if k == "src" && (module == "copy" || module == "unarchive" || module == "assemble") && !getBoolArg(args, "remote_src", module == "assemble") {
			continue
		}
		var list []any
		switch v := args[k].(type) {
		case string:
			// Split before expansion: a variable value may contain commas.
			commaList := module == "find" || module == "docker_compose" && (k == "file" || k == "files" || k == "env_files")
			if commaList && v != "" {
				for _, p := range listArg(args, k) {
					list = append(list, p)
				}
			} else if module == "archive" && k != "dest" && v != "" {
				for p := range strings.SplitSeq(v, ",") {
					list = append(list, p)
				}
			} else {
				add(v, func(s string) { args[k] = s })
				continue
			}
		case []string:
			for _, p := range v {
				list = append(list, p)
			}
		case []any:
			list = slices.Clone(v)
		default:
			continue
		}
		args[k] = list
		for i, p := range list {
			if s, ok := p.(string); ok {
				add(s, func(s string) { list[i] = s })
			}
		}
	}
	if err := expandPaths(ctx, host, paths); err != nil {
		return false, err
	}
	for i, set := range setters {
		set(paths[i])
	}
	return len(paths) > 0, nil
}

// Keys are $NAME and ~user. A nil value records a negative answer.
type pathValues map[string]*string

// An unclosed ${ takes the rest of the value, which then stays as written.
var pathVar = regexp.MustCompile(`\$(\w+|\{[^}]*\}?)`)
var pathUser = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]*$`)

func varKey(token string) string {
	if token[1] == '{' && !strings.HasSuffix(token, "}") {
		return "$"
	}
	if token[1] == '{' {
		return "$" + token[2:len(token)-1]
	}
	return token
}

func (v pathValues) expandVars(p string) string {
	return pathVar.ReplaceAllStringFunc(p, func(token string) string {
		if s := v[varKey(token)]; s != nil {
			return *s
		}
		return token
	})
}

func (v pathValues) expandUser(p string) string {
	if !strings.HasPrefix(p, "~") {
		return p
	}
	key, _, _ := strings.Cut(p, "/")
	home := v[key]
	if key == "~" && v["$HOME"] != nil {
		home = v["$HOME"]
	}
	if home == nil {
		return p
	}
	out := strings.TrimRight(*home, "/") + p[len(key):]
	if out == "" {
		return "/"
	}
	return out
}

type pathLookupsKey struct{}
type pathLookups struct {
	mu     sync.Mutex
	values map[string]pathValues
	lookup func(context.Context, types.Host, []string) (pathValues, error)
}

// WithPathLookups shares environment and home lookups within one loop.
func WithPathLookups(ctx context.Context) context.Context {
	return context.WithValue(ctx, pathLookupsKey{}, &pathLookups{values: make(map[string]pathValues), lookup: lookupPaths})
}

func invalidatePathLookups(ctx context.Context) {
	if c, _ := ctx.Value(pathLookupsKey{}).(*pathLookups); c != nil {
		c.mu.Lock()
		clear(c.values)
		c.mu.Unlock()
	}
}

func pathHostKey(h types.Host) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%q %q %d %q %t %q %q", h.Name, h.Address, h.Port, h.User, h.Become, h.BecomeUser, h.BecomeMethod)
	for _, k := range slices.Sorted(maps.Keys(h.Environment)) {
		fmt.Fprintf(&b, " %q=%q", k, h.Environment[k])
	}
	return b.String()
}

// expandPaths owns paths. Only a variable substitution can reveal another user.
func expandPaths(ctx context.Context, h types.Host, paths []string) error {
	if !slices.ContainsFunc(paths, needsPathLookup) {
		return nil
	}
	values, lookup := pathValues{}, lookupPaths
	if c, _ := ctx.Value(pathLookupsKey{}).(*pathLookups); c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		key := pathHostKey(h)
		if c.values[key] == nil {
			c.values[key] = values
		}
		values, lookup = c.values[key], c.lookup
	}
	// the task's own values are known, and a shell may reset some (PWD)
	for k, v := range h.Environment {
		values["$"+k] = &v
	}
	missing := map[string]bool{}
	need := func(key string) {
		if _, ok := values[key]; !ok {
			missing[key] = true
		}
	}
	needUser := func(p string) {
		if !strings.HasPrefix(p, "~") {
			return
		}
		key, _, _ := strings.Cut(p, "/")
		if pathUser.MatchString(key[1:]) && strings.Trim(key[1:], "0123456789") != "" {
			need(key)
		}
	}
	fetch := func() error {
		if len(missing) == 0 {
			return nil
		}
		found, err := lookup(ctx, h, slices.Sorted(maps.Keys(missing)))
		if err != nil {
			return err
		}
		maps.Copy(values, found)
		clear(missing)
		return nil
	}
	need("$HOME")
	for _, p := range paths {
		needUser(p)
		for _, token := range pathVar.FindAllString(p, -1) {
			key := varKey(token)
			if len(key) > 1 && key[1] != '-' && !strings.ContainsAny(key, "=\x00") {
				need(key)
			}
		}
	}
	if err := fetch(); err != nil {
		return err
	}
	for i, p := range paths {
		paths[i] = values.expandVars(p)
		needUser(paths[i])
	}
	if err := fetch(); err != nil {
		return err
	}
	for i, p := range paths {
		paths[i] = values.expandUser(p)
	}
	return nil
}

// Keep printenv's final newline inside the substitution, then remove just
// that newline. Positional parameters leave the environment untouched.
// The task's PATH may lack the tools or have others under their names, so the
// system's come first.
const pathLookupScript = `
tool() {
 if [ -x "/usr/bin/$1" ]; then "/usr/bin/$@"
 elif [ -x "/bin/$1" ]; then "/bin/$@"
 else command "$@"
 fi
}
printenv() { tool printenv "$@"; }
id() { tool id "$@"; }
variable() {
 set -- "$(printenv "$1"; printf '.%s' "$?")"
 case ${1##*.} in
  0) set -- "${1%.*}"; printf '1%s\0' "${1%?}" ;;
  127) echo 'printenv not found' >&2; exit 127 ;;
  1) printf '0\0' ;;
  *) exit "${1##*.}" ;;
 esac
}
home() (
 LC_ALL=C
 case "$1" in
  ''|[!A-Za-z0-9_]*|*[!A-Za-z0-9_.@-]*) printf '0\0'; return ;;
 esac
 case "$1" in
  *[!0123456789]*) eval "set -- ~$1 \"\$1\"" ;;
  *) printf '0\0'; return ;;
 esac
 if [ "$1" = "~$2" ]; then printf '0\0'; else printf '1%s\0' "$1"; fi
)
printf '\0'
`

func lookupPaths(ctx context.Context, h types.Host, keys []string) (pathValues, error) {
	exec, err := executor.NewCommandExecutor(h)
	if err != nil {
		return nil, err
	}
	defer exec.Close()
	var script strings.Builder
	script.WriteString(pathLookupScript)
	for _, key := range keys {
		if key[0] == '$' {
			script.WriteString("variable " + shellQuote(key[1:]) + "\n")
		} else {
			script.WriteString("home " + shellQuote(key[1:]) + "\n")
		}
	}
	if slices.Contains(keys, "$HOME") {
		script.WriteString(`if printenv HOME >/dev/null; then printf '0\0'; else home "$(id -un)"; fi`)
		keys = append(keys, "~")
	}
	run, err := exec.Run(ctx, shellJoin("sh", "-c", script.String()))
	_, data, ok := strings.Cut(run.Stdout, "\x00")
	if err == nil && run.RC != 0 {
		err = fmt.Errorf("path lookup exited with code %d", run.RC)
	}
	if err == nil && !ok {
		err = fmt.Errorf("path lookup returned no marker")
	}
	if err != nil {
		if stderr := strings.TrimSpace(run.Stderr); stderr != "" {
			err = fmt.Errorf("%w: %s", err, stderr)
		}
		return nil, err
	}
	values := pathValues{}
	for _, key := range keys {
		record, rest, ok := strings.Cut(data, "\x00")
		if !ok || (record != "0" && !strings.HasPrefix(record, "1")) {
			return nil, fmt.Errorf("invalid path lookup response")
		}
		values[key] = nil
		if record[0] == '1' {
			values[key] = new(record[1:])
		}
		data = rest
	}
	return values, nil
}
