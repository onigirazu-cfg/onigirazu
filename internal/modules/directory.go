package modules

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	sshpkg "github.com/onigirazu-cfg/onigirazu/internal/ssh"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// A file's mode never determines the permissions of its parent directories.
func createParents(ctx context.Context, host types.Host, args map[string]any, dir, mode string) error {
	if sshpkg.IsLocal(host) {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return nil
		}
	}
	script, err := directoryScript(dir, args, mode)
	if err != nil {
		return err
	}
	_, err = runShellOnHost(ctx, host, args, script)
	return err
}

func directoryScript(path string, args map[string]any, mode string) (string, error) {
	attrs, err := pathAttributes(args, mode)
	if err != nil {
		return "", err
	}
	dir := "."
	if strings.HasPrefix(path, "/") {
		dir = ""
	}
	// Walk components on the host. Only a successful mkdir authorizes
	// changing attributes, even if another process creates a parent.
	// Apply restrictive modes only after all children exist, deepest first.
	return "set_attributes() {\n:\n" + attrs + "}\n" +
		"set --; d=" + shellQuote(dir) + "; for part in " + shellJoin(strings.Split(path, "/")...) + `; do
		[ -n "$part" ] || continue
		d="$d/$part"
		status=exists
		[ ! -d "$d" ] || continue
		mkdir "$d" || { [ -d "$d" ] && continue; exit 1; }
		set -- "$d" "$@"
		status=created
	done
	for d in "$@"; do
		set_attributes
	done; echo "$status"`, nil
}

// pathAttributes operates on the current path ($d) in a host-side loop.
func pathAttributes(args map[string]any, mode string) (string, error) {
	var script string
	owner, group := getStringArg(args, "owner", ""), getStringArg(args, "group", "")
	if group != "" {
		owner += ":" + group
	}
	if owner != "" {
		script += "chown -- " + shellQuote(owner) + ` "$d" || exit 1
`
	}
	if mode != "" {
		want, perr := strconv.ParseUint(mode, 8, 32)
		if perr != nil {
			return "", fmt.Errorf("invalid mode %q", mode)
		}
		script += fmt.Sprintf(`chmod %05o "$d" || exit 1
`, want)
	}
	var flags []string
	for _, component := range []struct{ flag, field, value string }{
		{"-u", "1", getStringArg(args, "seuser", "")},
		{"-r", "2", getStringArg(args, "serole", "")},
		{"-t", "3", getStringArg(args, "setype", "")},
		{"-l", "4-", getStringArg(args, "selevel", "")},
	} {
		if component.value == "" {
			continue
		}
		value := shellQuote(component.value)
		if component.value == "_default" {
			value = `"$(matchpathcon -n "$d" | cut -d: -f` + component.field + `)"`
		}
		flags = append(flags, component.flag, value)
	}
	if len(flags) > 0 {
		script += `if [ -e /sys/fs/selinux/enforce ] || (command -v selinuxenabled >/dev/null && selinuxenabled); then
			chcon ` + strings.Join(flags, " ") + ` -- "$d" || exit 1
		fi
`
	}
	return script, nil
}
