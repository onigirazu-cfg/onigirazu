package modules

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/executor"
	sshpkg "github.com/onigirazu-cfg/onigirazu/internal/ssh"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// shellQuote quotes s for safe use as a single POSIX shell word.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellJoin quotes every word and joins them into one command line.
func shellJoin(argv ...string) string {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = shellQuote(a)
	}
	return strings.Join(quoted, " ")
}

// runOnHost runs argv on the task's target host (locally or over SSH), honoring
// the become settings in args. It returns the combined output.
func runOnHost(ctx context.Context, host types.Host, args map[string]interface{}, argv ...string) (string, error) {
	return runShellOnHost(ctx, host, args, shellJoin(argv...))
}

// runShellOnHost runs a shell script on the task's target host, honoring become.
func runShellOnHost(ctx context.Context, host types.Host, args map[string]interface{}, script string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	exec, err := executor.NewCommandExecutorContext(ctx, host)
	if err != nil {
		return "", fmt.Errorf("failed to create executor: %w", err)
	}
	defer exec.Close()

	if become, ok := args["_become"].(bool); ok && become {
		becomeUser, _ := args["_become_user"].(string)
		becomeMethod, _ := args["_become_method"].(string)
		exec.SetBecome(true, becomeUser, becomeMethod)
	}

	// The executor quotes the script the same way locally and over SSH, adds the
	// output to the error, and stops the command when ctx ends
	return exec.ExecuteContext(ctx, "sh", "-c", script)
}

// probeOnHost describes path through the host's command server without a
// process; served is false when the host cannot, and the caller runs the
// shell probe
func probeOnHost(ctx context.Context, host types.Host, args map[string]interface{}, path string, limit int) (string, bool, error) {
	exec, err := executor.NewCommandExecutorContext(ctx, host)
	if err != nil {
		return "", false, nil
	}
	defer exec.Close()
	if become, ok := args["_become"].(bool); ok && become {
		becomeUser, _ := args["_become_user"].(string)
		becomeMethod, _ := args["_become_method"].(string)
		exec.SetBecome(true, becomeUser, becomeMethod)
	}
	return exec.Probe(ctx, path, limit)
}

// ensureOwnership sets owner and/or group of path on host when they differ from the
// current ones. It reports whether anything was changed. Become settings from args apply.
func ensureOwnership(ctx context.Context, host types.Host, args map[string]interface{}, path, owner, group string) (bool, error) {
	if owner == "" && group == "" {
		return false, nil
	}
	// the capture before the task has the owner and group of a path that
	// was there (writes keep them): when the names match, nothing to ask
	if b, ok := captured(args, path); ok && (b["kind"] == "file" || b["kind"] == "directory") &&
		(owner == "" || owner == b["owner"]) && (group == "" || group == b["group"]) {
		return false, nil
	}

	qPath := shellQuote(path)
	// GNU stat first, BSD stat as a fallback; -L: chown follows a link too
	current, err := runShellOnHost(ctx, host, args, fmt.Sprintf("stat -L -c '%%U:%%G:%%u:%%g' %s 2>/dev/null || stat -L -f '%%Su:%%Sg:%%u:%%g' %s", qPath, qPath))
	if err != nil {
		if inCheckMode(args) {
			return true, nil // the file does not exist yet; its ownership would be set
		}
		return false, fmt.Errorf("failed to read ownership of %s: %w", path, err)
	}
	// name:group:uid:gid; owner and group may be given by name or id
	ids := strings.Split(strings.TrimSpace(current), ":")
	for len(ids) < 4 {
		ids = append(ids, "")
	}
	ownerOK := owner == "" || owner == ids[0] || owner == ids[2]
	groupOK := group == "" || group == ids[1] || group == ids[3]
	if ownerOK && groupOK {
		return false, nil
	}
	wantOwner, wantGroup := owner, group
	if wantOwner == "" {
		wantOwner = ids[0]
	}
	if wantGroup == "" {
		wantGroup = ids[1]
	}
	if inCheckMode(args) {
		return true, nil
	}

	if _, err := runOnHost(ctx, host, args, "chown", wantOwner+":"+wantGroup, path); err != nil {
		return false, fmt.Errorf("failed to set ownership of %s to %s:%s: %w", path, wantOwner, wantGroup, err)
	}
	// chown clears setuid and setgid of a file: set the mode of the task again
	if mode, err := strconv.ParseUint(taskMode(args), 8, 32); err == nil && mode&0o6000 != 0 {
		if _, err := runOnHost(ctx, host, args, "chmod", octal(os.FileMode(mode)), path); err != nil {
			return false, fmt.Errorf("failed to set mode of %s: %w", path, err)
		}
	}
	return true, nil
}

// remoteFile describes a file on the target host as root (or the become user)
// sees it, so root-only files can be compared without downloading them.
type remoteFile struct {
	Exists bool
	Mode   os.FileMode
	Owner  string
	Group  string
	SHA256 string
}

// captured is the registry's capture of the task's target taken just before
// the task (args["_before"]), when it is about path and complete
func captured(args map[string]interface{}, path string) (map[string]interface{}, bool) {
	before, ok := args["_before"].(map[string]interface{})
	if !ok || before["path"] != path || before["error"] != nil {
		return nil, false
	}
	return before, true
}

// statRemoteFile reads mode, owner and content hash of path on the host;
// the registry's capture of the task's target (args["_before"]) answers
// without a round trip
func statRemoteFile(ctx context.Context, host types.Host, args map[string]interface{}, path string) (remoteFile, error) {
	if before, ok := args["_before"].(map[string]interface{}); ok && before["path"] == path {
		switch before["kind"] {
		case "absent":
			return remoteFile{}, nil
		case "file":
			if sum, ok := before["sha256"].(string); ok && sum != "" {
				mode, err := strconv.ParseUint(fmt.Sprint(before["mode"]), 8, 32)
				if err == nil {
					return remoteFile{Exists: true, Mode: os.FileMode(mode), Owner: fmt.Sprint(before["owner"]),
						Group: fmt.Sprint(before["group"]), SHA256: sum}, nil
				}
			}
		}
	}
	q := shellQuote(path)
	out, err := runShellOnHost(ctx, host, args, fmt.Sprintf(
		// -L: a link has the mode 0777, its target counts. GNU stat/sha256sum, with BSD fallbacks (a local macOS host)
		"if [ -e %s ]; then (stat -L -c '%%a %%U %%G' %s 2>/dev/null || stat -L -f '%%Lp %%Su %%Sg' %s) && "+
			"(sha256sum %s 2>/dev/null || shasum -a 256 %s) | cut -d' ' -f1; else echo absent; fi", q, q, q, q, q))
	if err != nil {
		return remoteFile{}, fmt.Errorf("failed to stat %s: %w", path, err)
	}
	lines := strings.Fields(strings.TrimSpace(out))
	if len(lines) == 1 && lines[0] == "absent" {
		return remoteFile{}, nil
	}
	if len(lines) != 4 {
		return remoteFile{}, fmt.Errorf("unexpected stat output for %s: %q", path, out)
	}
	mode, err := strconv.ParseUint(lines[0], 8, 32)
	if err != nil {
		return remoteFile{}, fmt.Errorf("unexpected mode for %s: %q", path, lines[0])
	}
	return remoteFile{Exists: true, Mode: os.FileMode(mode), Owner: lines[1], Group: lines[2], SHA256: lines[3]}, nil
}

// maxInlineFile: files up to this size go to the host inside a command
// (base64, under Linux's 128 KiB limit of one argument) instead of SFTP
const maxInlineFile = 48 << 10

// wantedOwner is the owner and group the task asks for when path is its
// target, not a backup or a temporary file; "" is not asked for. copy and
// template name the file themselves (_dest): their dest may be a directory.
func wantedOwner(args map[string]interface{}, path string) (owner, group string) {
	if before, ok := args["_before"].(map[string]interface{}); args["_dest"] != path && (!ok || before["path"] != path) {
		return "", ""
	}
	// read by a variable name: gen_modargs would add both to every module
	// that writes a file
	want := map[string]string{"owner": "", "group": ""}
	for key := range want {
		want[key] = getStringArg(args, key, "")
	}
	return want["owner"], want["group"]
}

// ownSpecialFile sets the owner and group of the task before a mode with
// setuid or setgid: the other way round the program would run as the login,
// often root, for a moment, and for good when the owner cannot be set. It does
// nothing for other modes.
func ownSpecialFile(ctx context.Context, host types.Host, args map[string]interface{}, path string, mode os.FileMode) (bool, error) {
	if mode&0o6000 == 0 {
		return false, nil
	}
	want := map[string]string{"owner": "", "group": ""}
	for key := range want {
		want[key] = getStringArg(args, key, "")
	}
	return ensureOwnership(ctx, host, args, path, want["owner"], want["group"])
}

// taskMode is the mode argument of the task. It is read by a variable name:
// gen_modargs would add it to every module that sets an owner.
func taskMode(args map[string]interface{}) string {
	key := "mode"
	return getStringArg(args, key, "")
}

// specialBits are setuid, setgid and sticky as Go and as chmod write them
var specialBits = map[os.FileMode]os.FileMode{os.ModeSetuid: 0o4000, os.ModeSetgid: 0o2000, os.ModeSticky: 0o1000}

// chmodLocal sets an octal mode on this machine; os.Chmod alone ignores its
// setuid, setgid and sticky bits. changed is false when the file has it.
func chmodLocal(path string, mode os.FileMode, check bool) (changed bool, err error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	want, have := mode.Perm(), info.Mode()
	for bit, unix := range specialBits {
		if mode&unix != 0 {
			want |= bit
		}
	}
	if have&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) == want {
		return false, nil
	}
	if check {
		return true, nil
	}
	return true, os.Chmod(path, want)
}

// octal is the mode with setuid, setgid and sticky, as chmod takes it
func octal(mode os.FileMode) string {
	return fmt.Sprintf("%04o", uint32(mode)&0o7777)
}

// installScript installs tmp at path. A login that cannot keep the owner and
// group of an existing file gets it, as in Ansible, but not without the owner
// and group of the task.
func installScript(args map[string]interface{}, tmp, path string, existing remoteFile, mode os.FileMode) string {
	install := func(owner, group string) string {
		cmd := "install -D "
		if owner != "" {
			cmd += "-o " + shellQuote(owner) + " "
		}
		if group != "" {
			cmd += "-g " + shellQuote(group) + " "
		}
		return cmd + "-m " + octal(mode) + " " + shellQuote(tmp) + " " + shellQuote(path)
	}
	owner, group := wantedOwner(args, path)
	script := install(owner, group)
	if existing.Exists {
		script = "{ " + install(cmp.Or(owner, existing.Owner), cmp.Or(group, existing.Group)) + " 2>/dev/null || " + script + "; }"
	}
	if owner == "" && group == "" {
		return script
	}
	// install(1) replaces the file before it sets the owner: try the owner on
	// an empty file first, so that a refusal leaves the file as it was
	want := owner
	if group != "" {
		want += ":" + group
	}
	return "{ o=$(mktemp /tmp/.onigirazu-XXXXXX) && { chown " + shellQuote(want) + " \"$o\"; r=$?; rm -f \"$o\"; [ $r = 0 ]; } && " + script + "; }"
}

// inlineInstallScript writes data to tmp from the command line and installs
// it at path
func inlineInstallScript(tmp, install string, data []byte) string {
	qt := shellQuote(tmp)
	return fmt.Sprintf("umask 077; printf '%%s' %s | base64 -d > %s && %s; rc=$?; rm -f %s; exit $rc",
		base64.StdEncoding.EncodeToString(data), qt, install, qt)
}

// installRemoteFile writes data to path on the host: it uploads to a private
// temporary file (over SFTP, or inside the command when small) and moves it
// into place with install(1), so with become it can write where the SSH
// user cannot. Parent directories are
// created; the owner of an existing file is kept.
func installRemoteFile(ctx context.Context, host types.Host, args map[string]interface{}, client *sshpkg.Client,
	path string, data []byte, mode os.FileMode, existing remoteFile) error {
	// the command server writes it itself: no upload, no install(1)
	if client != nil {
		if served, err := writeOnHost(ctx, host, args, path, data, octal(mode)); served {
			if err != nil {
				return fmt.Errorf("failed to write %s: %w", path, err)
			}
			return nil
		}
	}
	tmp := remoteTempName(".onigirazu-", filepath.Base(path))
	// a container gets the file through its runtime; a local host has no SSH
	// client: the temporary file is written directly
	if client == nil && inContainer(host) {
		if err := putContainerFile(ctx, host, tmp, data, 0600); err != nil {
			return err
		}
	} else if client == nil {
		if err := os.WriteFile(tmp, data, 0600); err != nil {
			return fmt.Errorf("failed to write %s: %w", tmp, err)
		}
	} else if len(data) > maxInlineFile {
		if err := client.WriteFile(tmp, data, 0600); err != nil {
			return fmt.Errorf("failed to upload %s: %w", path, err)
		}
	}
	install := installScript(args, tmp, path, existing, mode)
	qt := shellQuote(tmp)
	if client != nil && len(data) <= maxInlineFile {
		// a small file travels in the command itself: no SFTP session
		_, err := runShellOnHost(ctx, host, args, inlineInstallScript(tmp, install, data))
		if err != nil {
			return fmt.Errorf("failed to write %s: %w", path, err)
		}
		return nil
	}
	_, err := runShellOnHost(ctx, host, args, install+"; rc=$?; rm -f "+qt+"; exit $rc")
	if err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	return nil
}

// validateBeforeWrite runs the task's validate command on a temporary copy
// of the new content before the file is written, as Ansible does: %s in the
// command is the copy; a non-zero exit leaves the file as it was
func validateBeforeWrite(ctx context.Context, host types.Host, args map[string]interface{}, path string, data []byte) error {
	cmd := getStringArg(args, "validate", "")
	if cmd == "" || inCheckMode(args) {
		return nil
	}
	if !strings.Contains(cmd, "%s") {
		return fmt.Errorf("validate must contain %%s: %s", cmd)
	}
	tmp := remoteTempName(".onigirazu-validate-", filepath.Base(path))
	if err := writeHostFile(ctx, host, args, tmp, data, 0o600); err != nil {
		return err
	}
	q := shellQuote(tmp)
	out, err := runShellOnHost(ctx, host, args, strings.ReplaceAll(cmd, "%s", q)+"; rc=$?; rm -f "+q+"; exit $rc")
	if err != nil {
		return fmt.Errorf("failed to validate %s with %q: %v: %s", path, cmd, err, strings.TrimSpace(out))
	}
	return nil
}

// readHostFile returns the content of path on the host (with become), and
// whether it exists. Content travels base64-encoded, so any bytes survive.
func readHostFile(ctx context.Context, host types.Host, args map[string]interface{}, path string) ([]byte, bool, error) {
	// the capture before the task has it already (text up to the capture
	// limit): no round trip
	if b, ok := captured(args, path); ok {
		switch b["kind"] {
		case "absent":
			return nil, false, nil
		case "file":
			if content, has := b["content"].(string); has {
				return []byte(content), true, nil
			}
		}
	}
	q := shellQuote(path)
	out, err := runShellOnHost(ctx, host, args, fmt.Sprintf(
		"if [ -e %s ]; then printf 'present:'; base64 < %s | tr -d '\\n'; else printf absent; fi", q, q))
	if err != nil {
		return nil, false, fmt.Errorf("failed to read %s: %w", path, err)
	}
	out = strings.TrimSpace(out)
	if out == "absent" {
		return nil, false, nil
	}
	encoded, ok := strings.CutPrefix(out, "present:")
	if !ok {
		return nil, false, fmt.Errorf("unexpected output reading %s", path)
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, false, fmt.Errorf("failed to decode %s: %w", path, err)
	}
	return data, true, nil
}

// writeHostFile writes data to path on the host (with become) through a
// temporary file and install(1). mode 0 keeps the mode of an existing file
// (0644 for a new one); the owner of an existing file is kept.
func writeHostFile(ctx context.Context, host types.Host, args map[string]interface{}, path string, data []byte, mode os.FileMode) error {
	m := "-"
	if mode != 0 {
		m = octal(mode)
	}
	if served, err := writeOnHost(ctx, host, args, path, data, m); served {
		if err != nil {
			return fmt.Errorf("failed to write %s: %w", path, err)
		}
		return nil
	}
	q := shellQuote(path)
	wantOwner, wantGroup := wantedOwner(args, path)
	script := fmt.Sprintf(`set -e
p=%s
m=%s
wo=%s
wg=%s
if [ -e "$p" ]; then
  [ -n "$m" ] || m=$(stat -L -c %%a "$p" 2>/dev/null || stat -L -f %%Lp "$p")
  o=${wo:-$(stat -L -c %%U "$p" 2>/dev/null || stat -L -f %%Su "$p")}
  g=${wg:-$(stat -L -c %%G "$p" 2>/dev/null || stat -L -f %%Sg "$p")}
fi
[ -n "$m" ] || m=0644
mkdir -p "$(dirname "$p")"
t=$(mktemp)
trap 'rm -f "$t"' EXIT
printf '%%s' %s | base64 -d > "$t"
[ -z "$wo$wg" ] || chown "$wo${wg:+:$wg}" "$t"
[ -n "$o" ] && install -m "$m" -o "$o" -g "$g" "$t" "$p" 2>/dev/null || install -m "$m" ${wo:+-o "$wo"} ${wg:+-g "$wg"} "$t" "$p"`,
		q, shellQuote(modeString(mode)), shellQuote(wantOwner), shellQuote(wantGroup), shellQuote(base64.StdEncoding.EncodeToString(data)))
	if _, err := runShellOnHost(ctx, host, args, script); err != nil {
		return fmt.Errorf("failed to write %s: %w", path, err)
	}
	return nil
}

func modeString(mode os.FileMode) string {
	if mode == 0 {
		return ""
	}
	return octal(mode)
}

// inCheckMode reports whether the task runs in check mode: the module
// reports what it would change and changes nothing
func inCheckMode(args map[string]interface{}) bool {
	check, _ := args["_check_mode"].(bool)
	return check
}

// remoteTempName is a temporary path in /tmp on the host that parallel
// tasks (or hosts sharing a /tmp) do not collide on: the clock alone can
// repeat (microseconds on macOS)
func remoteTempName(prefix, base string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	name := fmt.Sprintf("/tmp/%s%d-%x", prefix, time.Now().UnixNano(), b)
	if base != "" {
		name += "-" + base
	}
	return name
}

// applyFileArgs applies mode, owner and group as the file module does, for
// the modules that edit a file (lineinfile, blockinfile, replace)
func applyFileArgs(ctx context.Context, host types.Host, args map[string]interface{}, path string, result types.TaskResult, start time.Time) (types.TaskResult, error) {
	if getStringArg(args, "mode", "") == "" && getStringArg(args, "owner", "") == "" && getStringArg(args, "group", "") == "" {
		return result, nil
	}
	return (&FileModule{}).applyAttributes(ctx, host, args, path, result, start)
}

// argMode is the mode argument for writeHostFile (0: keep or 0644); a mode
// given is marked as set, so applyFileArgs does not read it back
func argMode(args map[string]interface{}, path string) os.FileMode {
	mode := getStringArg(args, "mode", "")
	want, err := strconv.ParseUint(mode, 8, 32)
	if mode == "" || err != nil {
		return 0
	}
	args["_mode_set"] = path
	return os.FileMode(want)
}

// writeOnHost writes data to path through the host's command server (with
// the task's escalation), without a process; served is false when the server
// cannot, and the caller writes with commands. mode is octal or "-" (keep,
// 0644 for a new file); the owner and group of an existing file are kept
// where the login may, those of the task must be set.
func writeOnHost(ctx context.Context, host types.Host, args map[string]interface{}, path string, data []byte, mode string) (bool, error) {
	exec, err := executor.NewCommandExecutorContext(ctx, host)
	if err != nil {
		return false, nil
	}
	defer exec.Close()
	if become, ok := args["_become"].(bool); ok && become {
		becomeUser, _ := args["_become_user"].(string)
		becomeMethod, _ := args["_become_method"].(string)
		exec.SetBecome(true, becomeUser, becomeMethod)
	}
	owner, group := wantedOwner(args, path)
	if strings.ContainsAny(owner+group, " \t\r\n") {
		return false, nil // the request is separated by spaces
	}
	return exec.WriteFile(ctx, path, data, mode, cmp.Or(owner, "-"), cmp.Or(group, "-"))
}
