package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/onigirazu-cfg/onigirazu/internal/expression"
	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/ssh"
	"github.com/onigirazu-cfg/onigirazu/internal/winrm"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// connectionTemplate reports whether a definition is rendered before the
// connection. "{#" alone does not make a password a template: it must reach
// the host as written.
func connectionTemplate(name string, value interface{}) bool {
	if s, ok := value.(string); ok && inventory.IsConnectionVar(name) && strings.Contains(name, "pass") {
		return strings.Contains(s, "{{") || strings.Contains(s, "{%")
	}
	return hasTemplate(value)
}

// ResolveUndoConnection keeps the saved type, or the raw inventory type for old snapshots.
func (e *ExecutionEngine) ResolveUndoConnection(ctx context.Context, host types.Host, saved string) (types.Host, error) {
	if saved != "" {
		host.Vars = e.mergeVariables(host.Vars)
		host.Vars["ansible_connection"] = saved
		if _, ok := host.Vars["onigirazu_connection"]; ok {
			host.Vars["onigirazu_connection"] = saved
		}
	}
	return e.resolveHostConnection(ctx, host, nil, &types.Play{}, true)
}

// resolveConnection freezes a host's connection settings before the play connects.
func (e *ExecutionEngine) resolveConnection(ctx context.Context, host types.Host, playVars map[string]interface{}) (types.Host, error) {
	return e.resolvePlayConnection(ctx, host, playVars, "")
}

func (e *ExecutionEngine) resolvePlayConnection(ctx context.Context, host types.Host, playVars map[string]interface{}, keyword string) (types.Host, error) {
	return e.resolveHostConnection(ctx, host, playVars, &types.Play{Connection: keyword}, false)
}

func (e *ExecutionEngine) resolveHostConnection(ctx context.Context, host types.Host, playVars map[string]any, play *types.Play, fixedType bool) (types.Host, error) {
	vars := e.layerHostVariables(&host, playVars, false, nil)
	// as for tasks: ansible_user: "{{ login }}" with login: "{{ deploy_user }}"
	ctx = e.lazyVariables(ctx, &host, vars, true, fixedType, playVars)
	if pending := expression.Scope(ctx); len(pending) > 0 {
		vars = e.mergeVariables(vars, pending)
	}
	render := func(key, raw string) (string, error) {
		if !hasTemplate(raw) {
			return raw, nil
		}
		value, err := e.renderEvaluation(ctx, raw, vars)
		if err != nil {
			return "", fmt.Errorf("host %s: %s: %w", host.Name, key, err)
		}
		return value, nil
	}
	unused := false
	resolve := func(secret bool, names ...string) (string, string, bool, error) {
		// -e wins whichever alias it is given under: -e ansible_user=x over
		// an inventory onigirazu_user
		pick := func() (string, interface{}) {
			for _, layer := range []map[string]interface{}{e.extraVars, vars} {
				for _, name := range names {
					if v, ok := layer[name]; ok && v != nil {
						return name, vars[name]
					}
				}
			}
			return "", nil
		}
		if name, v := pick(); name != "" {
			value, err := expression.Finalize(v)
			if err != nil && unused {
				if e.logger != nil { // onigirazu run has none
					e.logger.Debug("host localhost: %s cannot be rendered, it is left out", name)
				}
				return "", name, false, nil
			}
			if err != nil {
				if secret {
					return "", name, true, fmt.Errorf("host %s: %s: template rendering failed", host.Name, name)
				}
				return "", name, true, fmt.Errorf("host %s: %s: %w", host.Name, name, err)
			}
			if raw, cli := e.extraVars[name]; cli && !e.jobData[name] && connectionTemplate(name, raw) {
				return strings.TrimSpace(fmt.Sprint(value)), name, true, nil
			}
			return fmt.Sprint(value), name, true, nil
		}
		return "", "", false, nil
	}
	connection := "local"
	if fixedType {
		connection = host.ConnectionType()
	} else if !host.ImplicitLocalhost {
		var err error
		var alias string
		connection, alias, _, err = resolve(false, "onigirazu_connection", "ansible_connection")
		if err == nil && alias == "onigirazu_connection" && connection == "" {
			connection, _, _, err = resolve(false, "ansible_connection")
		}
		if err != nil {
			return host, err
		}
		if connection == "" {
			connection, err = render("connection", play.Connection)
			if err != nil {
				return host, err
			}
		}
	}
	if !fixedType && connection != "" {
		host.Vars = e.mergeVariables(host.Vars)
		host.Vars["ansible_connection"] = connection
		if _, ok := host.Vars["onigirazu_connection"]; ok {
			host.Vars["onigirazu_connection"] = connection
		}
	}
	// A local localhost does not need the login of the other hosts.
	unused = host.Name == "localhost" && ssh.IsLocalConnection(connection)
	fields := []struct {
		target *string
		secret bool
		names  []string
	}{
		{&host.Address, false, inventory.ConnectionNames["ansible_host"]},
		{&host.User, false, inventory.ConnectionNames["ansible_user"]},
		{&host.Password, true, inventory.ConnectionNames["ansible_password"]},
		{&host.KeyFile, false, inventory.ConnectionNames["ansible_ssh_private_key_file"]},
		{&host.BecomePassword, true, inventory.ConnectionNames["ansible_become_password"]},
	}
	for _, field := range fields {
		value, name, present, err := resolve(field.secret, field.names...)
		if err != nil {
			return host, err
		}
		if !present && field.target == &host.User && host.User == "" && !unused {
			host.User, err = render("remote_user", play.RemoteUser)
			if err != nil {
				return host, err
			}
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
	value, name, present, err := resolve(false, inventory.ConnectionNames["ansible_port"]...)
	if err != nil {
		return host, err
	}
	original, marked := host.Vars["_original_port"].(int)
	if !present && !unused && play.Port != "" && host.Vars["port"] == nil && (host.Port == 0 || host.Port == 22 && marked && original == 0) {
		name, present = "port", true
		value, err = render(name, play.Port)
		if err != nil {
			return host, err
		}
	}
	if present {
		port, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || port <= 0 {
			return host, fmt.Errorf("host %s: %s %q is not a port", host.Name, name, value)
		}
		host.Port = port
	} else {
		winrm.ApplyDefaultPort(&host)
	}
	var args []string
	argsPresent := false
	rawInsecure := ssh.DisablesHostKeyCheck(host.SSHArgs)
	for _, name := range []string{"ansible_ssh_common_args", "ansible_ssh_extra_args"} {
		if raw, ok := vars[name]; ok {
			rawInsecure = rawInsecure || ssh.DisablesHostKeyCheck(fmt.Sprint(raw))
		}
		value, _, present, err := resolve(false, name)
		if err != nil {
			return host, err
		}
		argsPresent = argsPresent || present
		if trimmed := strings.TrimSpace(value); present && trimmed != "" {
			args = append(args, trimmed)
		}
	}
	if argsPresent {
		host.SSHArgs = strings.Join(args, " ")
		explicitInsecure := false
		for _, name := range []string{"insecure_ignore_host_key", "onigirazu_insecure_ignore_host_key", "ansible_ssh_host_key_checking"} {
			value, _, present, err := resolve(false, name)
			if err != nil {
				return host, err
			}
			if present {
				switch strings.ToLower(value) {
				case "true", "yes", "1":
					explicitInsecure = explicitInsecure || name != "ansible_ssh_host_key_checking"
				case "false", "no", "0":
					explicitInsecure = explicitInsecure || name == "ansible_ssh_host_key_checking"
				}
			}
		}
		if ssh.DisablesHostKeyCheck(host.SSHArgs) || explicitInsecure {
			host.InsecureIgnoreHostKey = true
		} else if rawInsecure {
			host.InsecureIgnoreHostKey = false
		}
	}
	return host, nil
}
