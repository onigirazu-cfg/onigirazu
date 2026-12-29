package modules

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/executor"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func commandChdir(args map[string]interface{}) string {
	dir := getStringArg(args, "chdir", "")
	if dir == "" {
		return ""
	}
	// Avoid cd options and CDPATH lookup.
	if !strings.HasPrefix(dir, "/") {
		dir = "./" + dir
	}
	// -P goes through links before "..", as Python's os.chdir does.
	return "cd -P " + shellQuote(dir)
}

// hasCommandGuard tells whether creates or removes says when the command runs
func hasCommandGuard(args map[string]interface{}) bool {
	return getStringArg(args, "creates", "") != "" || getStringArg(args, "removes", "") != ""
}

// guardedCommand fills in the result of a command that does not run: creates
// or removes holds, the path could not be looked at, or this is check mode,
// where the guard predicts the change. The keys and the text in stdout are the
// ones Ansible returns.
func guardedCommand(ctx context.Context, exec *executor.CommandExecutor, args map[string]interface{}, result *types.TaskResult) bool {
	command := getStringArg(args, "command", getStringArg(args, "cmd", ""))
	reason, run, err := commandGuardHolds(ctx, exec, args)
	if err != nil {
		result.Success, result.Failed = false, true
		result.Error = fmt.Sprintf("command could not run: %v", err)
		// failed_when and later tasks read these also after a failure. Without
		// an exit code rc is empty, as in Ansible: 0 would look like success.
		result.Output = map[string]interface{}{
			"cmd": command, "stdout": "", "stderr": strings.TrimRight(run.Stderr, "\r\n"), "rc": nil,
		}
		if run.RC != 0 {
			result.Output["rc"] = run.RC
		}
		return true
	}
	if reason == "" && !inCheckMode(args) {
		return false
	}
	output := map[string]interface{}{
		"cmd": command, "stdout": "", "stderr": "", "rc": 0,
		"msg": "command would have run if not in check mode",
	}
	if reason != "" {
		output["msg"], output["stdout"] = "skipped: "+reason, "skipped, since "+reason
	}
	result.Success, result.Changed, result.Output = true, reason == "", output
	return true
}

// commandGuardHolds applies creates/removes: the command does not run when
// what it creates is there, or what it removes is not. It returns the reason,
// and with an error what the lookup left behind.
func commandGuardHolds(ctx context.Context, exec *executor.CommandExecutor, args map[string]interface{}) (string, executor.RunResult, error) {
	exists := func(path string) (bool, executor.RunResult, error) {
		pattern, matches := commandGuardPattern(path)
		script := "export LC_ALL=C; "
		if cd := commandChdir(args); cd != "" {
			script += cd + " || { rc=$?; echo 'Unable to change directory before execution' >&2; exit $rc; }; "
		}
		// The first NUL separates login profile output from the path list.
		script += `printf '\0'; for f in ` + pattern + `; do ` +
			`if [ -e "$f" ] || [ -L "$f" ]; then printf '%s\0' "$f" || exit 1; fi; done; exit 0`
		run, err := exec.Run(ctx, shellJoin("sh", "-c", script))
		_, paths, ok := strings.Cut(run.Stdout, "\x00")
		if err == nil && run.RC != 0 {
			err = fmt.Errorf("guard exited with code %d", run.RC)
		}
		if err == nil && !ok {
			err = fmt.Errorf("guard returned no path list")
		}
		if err != nil {
			if stderr := strings.TrimRight(run.Stderr, "\r\n"); stderr != "" {
				err = fmt.Errorf("%w: %s", err, lastLines(stderr, 5))
			}
			return false, run, err
		}
		for name := range strings.SplitSeq(paths, "\x00") {
			if name != "" && matches(name) {
				return true, run, nil
			}
		}
		return false, run, nil
	}
	if path := getStringArg(args, "creates", ""); path != "" {
		if there, run, err := exists(path); err != nil {
			return "", run, err
		} else if there {
			return path + " exists", run, nil
		}
	}
	if path := getStringArg(args, "removes", ""); path != "" {
		if there, run, err := exists(path); err != nil {
			return "", run, err
		} else if !there {
			return path + " does not exist", run, nil
		}
	}
	return "", executor.RunResult{}, nil
}

// Let sh enumerate a superset. Its ? and bracket rules depend on the shell
// and locale, so match the actual names here, one path component at a time.
func commandGuardPattern(path string) (string, func(string) bool) {
	if !strings.ContainsAny(path, "*?[") {
		return shellQuote(path), func(name string) bool { return name == path }
	}
	parts := strings.Split(path, "/")
	var components []string
	var patterns []*regexp.Regexp
	for i, part := range parts {
		if part == "" {
			continue
		}
		components = append(components, part)
		var re *regexp.Regexp
		if strings.ContainsAny(part, "*?[") {
			parts[i], re = guardComponent(part)
		} else {
			parts[i] = shellQuote(part)
		}
		patterns = append(patterns, re)
	}
	return strings.Join(parts, "/"), func(name string) bool {
		names := strings.FieldsFunc(name, func(r rune) bool { return r == '/' })
		if len(names) != len(components) {
			return false
		}
		for i, n := range names {
			if patterns[i] == nil {
				if n != components[i] {
					return false
				}
				continue
			}
			if n == "." || n == ".." || (n[0] == '.' && components[i][0] != '.') || !patterns[i].MatchString(n) {
				return false
			}
		}
		return true
	}
}

func guardComponent(part string) (string, *regexp.Regexp) {
	var shell, re strings.Builder
	re.WriteString("(?s)^")
	literal := func(s string) {
		if s != "" {
			shell.WriteString(shellQuote(s))
			re.WriteString(regexp.QuoteMeta(s))
		}
	}
	start := 0
	for i := 0; i < len(part); i++ {
		end := i + 1
		var token string
		switch part[i] {
		case '*':
			token = ".*"
			for end < len(part) && part[end] == '*' {
				end++
			}
		case '?':
			token = "."
		case '[':
			j := end
			if j < len(part) && part[j] == '!' {
				j++
			}
			// A leading ] belongs to the set.
			if j < len(part) && part[j] == ']' {
				j++
			}
			k := strings.IndexByte(part[j:], ']')
			if k < 0 {
				continue
			}
			token = guardSet(part[end : j+k])
			end = j + k + 1
		default:
			continue
		}
		literal(part[start:i])
		if i == 0 || start < i {
			shell.WriteByte('*')
		}
		re.WriteString(token)
		start = end
		i = end - 1
	}
	literal(part[start:])
	re.WriteByte('$')
	return shell.String(), regexp.MustCompile(re.String())
}

func guardSet(set string) string {
	set, negate := strings.CutPrefix(set, "!")
	var members strings.Builder
	for chars := []rune(set); len(chars) > 0; {
		if len(chars) >= 3 && chars[1] == '-' {
			// Python drops reversed ranges before applying negation.
			if chars[0] <= chars[2] {
				fmt.Fprintf(&members, `\x{%x}-\x{%x}`, chars[0], chars[2])
			}
			chars = chars[3:]
		} else {
			fmt.Fprintf(&members, `\x{%x}`, chars[0])
			chars = chars[1:]
		}
	}
	if members.Len() == 0 {
		if negate {
			return "."
		}
		return `[^\x{0}-\x{10ffff}]`
	}
	if negate {
		return "[^" + members.String() + "]"
	}
	return "[" + members.String() + "]"
}
