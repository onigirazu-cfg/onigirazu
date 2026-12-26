package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// resolveConnection freezes a host's connection settings before the play connects.
func (e *ExecutionEngine) resolveConnection(ctx context.Context, host types.Host, playVars map[string]interface{}) (types.Host, error) {
	vars := e.layerHostVariables(&host, playVars, false, nil)
	// as for tasks: ansible_user: "{{ login }}" with login: "{{ deploy_user }}"
	ctx = e.lazyVariables(ctx, &host, vars, true, playVars)
	if pending := expression.Scope(ctx); len(pending) > 0 {
		vars = e.mergeVariables(vars, pending)
	}
	resolve := func(secret bool, names ...string) (string, string, bool, error) {
		// -e wins whichever alias it is given under: -e ansible_user=x over
		// an inventory onigirazu_user
		pick := func() (string, interface{}) {
			for _, name := range names {
				if e.extraVars[name] != nil {
					return name, vars[name]
				}
			}
			// Only -e can override a native host key policy.
			if names[0] == "insecure_ignore_host_key" && host.InventoryFields["insecure_ignore_host_key"] {
				return "", nil
			}
			for _, name := range names {
				if host.ShadowedAliases[name] && e.getHostVar(host.Name, name) == nil {
					continue
				}
				if vars[name] != nil {
					return name, vars[name]
				}
			}
			return "", nil
		}
		if name, v := pick(); name != "" {
			value, err := expression.Finalize(v)
			if err != nil {
				if secret {
					return "", name, true, fmt.Errorf("host %s: %s: template rendering failed", host.Name, name)
				}
				return "", name, true, fmt.Errorf("host %s: %s: %w", host.Name, name, err)
			}
			if raw, cli := e.extraVars[name]; cli && !e.jobData[name] && hasTemplate(raw) {
				return strings.TrimSpace(fmt.Sprint(value)), name, true, nil
			}
			return fmt.Sprint(value), name, true, nil
		}
		return "", "", false, nil
	}
	fields := []struct {
		target *string
		secret bool
		names  []string
	}{
		{&host.Address, false, []string{"onigirazu_host", "ansible_host", "ansible_ssh_host"}},
		{&host.User, false, []string{"onigirazu_user", "ansible_user", "ansible_ssh_user"}},
		{&host.Password, true, []string{"onigirazu_password", "ansible_password", "ansible_ssh_pass", "ansible_ssh_password"}},
		{&host.KeyFile, false, []string{"onigirazu_ssh_private_key_file", "ansible_ssh_private_key_file", "ansible_private_key_file"}},
		{&host.BecomePassword, true, []string{"onigirazu_become_password", "ansible_become_password", "ansible_become_pass", "ansible_sudo_pass"}},
	}
	for _, field := range fields {
		value, name, present, err := resolve(field.secret, field.names...)
		if err != nil {
			return host, err
		}
		if present {
			if name == "onigirazu_ssh_private_key_file" && strings.HasPrefix(value, "~/") {
				if home, err := os.UserHomeDir(); err == nil {
					value = filepath.Join(home, value[2:])
				}
			}
			*field.target = value
			if field.secret {
				logger.Redact(value)
			}
		}
	}
	value, name, present, err := resolve(false, "onigirazu_port", "ansible_port", "ansible_ssh_port")
	if err != nil {
		return host, err
	}
	if present {
		port, err := strconv.Atoi(value)
		if err != nil || port <= 0 {
			return host, fmt.Errorf("host %s: %s %q is not a port", host.Name, name, value)
		}
		host.Port = port
	}
	var args []string
	argsPresent := false
	rawInsecure := strings.Contains(host.SSHArgs, "StrictHostKeyChecking=no")
	for _, argName := range []string{"ansible_ssh_common_args", "ansible_ssh_extra_args"} {
		if raw, ok := vars[argName]; ok {
			rawInsecure = rawInsecure || strings.Contains(fmt.Sprint(raw), "StrictHostKeyChecking=no")
		}
		arg, _, found, argErr := resolve(false, argName)
		if argErr != nil {
			return host, argErr
		}
		argsPresent = argsPresent || found
		if trimmed := strings.TrimSpace(arg); found && trimmed != "" {
			args = append(args, trimmed)
		}
	}
	if argsPresent {
		host.SSHArgs = strings.Join(args, " ")
	}
	if argsPresent && !host.InventoryFields["insecure_ignore_host_key"] {
		if strings.Contains(host.SSHArgs, "StrictHostKeyChecking=no") {
			host.InsecureIgnoreHostKey = true
		} else if rawInsecure {
			host.InsecureIgnoreHostKey = false
		}
	}
	value, name, present, err = resolve(false, "insecure_ignore_host_key", "onigirazu_insecure_ignore_host_key", "ansible_host_key_checking", "ansible_ssh_host_key_checking")
	if err != nil {
		return host, err
	}
	if present {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "true", "yes", "1", "on":
			host.InsecureIgnoreHostKey = !strings.HasPrefix(name, "ansible_")
		case "false", "no", "0", "off":
			host.InsecureIgnoreHostKey = strings.HasPrefix(name, "ansible_")
		}
	}
	return host, nil
}
