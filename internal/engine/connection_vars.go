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
	"github.com/onigirazu-cfg/onigirazu/internal/rollback"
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
func (e *ExecutionEngine) ResolveUndoConnection(ctx context.Context, host types.Host, saved rollback.ResourceSnapshot) (types.Host, error) {
	if saved.Connection != "" {
		host.Vars = e.mergeVariables(host.Vars)
		host.Vars["ansible_connection"] = saved.Connection
		if _, ok := host.Vars["onigirazu_connection"]; ok {
			host.Vars["onigirazu_connection"] = saved.Connection
		}
	}
	defaults := &types.Play{RemoteUser: saved.User}
	if saved.Port != 0 {
		defaults.Port = saved.Port
	}
	return e.resolveHostConnection(ctx, host, nil, defaults, true)
}

// resolveConnection freezes a host's connection settings before the play connects.
func (e *ExecutionEngine) resolveConnection(ctx context.Context, host types.Host, playVars map[string]interface{}) (types.Host, error) {
	return e.resolvePlayConnection(ctx, host, playVars, &types.Play{})
}

func (e *ExecutionEngine) resolvePlayConnection(ctx context.Context, host types.Host, playVars map[string]interface{}, play *types.Play) (types.Host, error) {
	return e.resolveHostConnection(ctx, host, playVars, play, false)
}

func (e *ExecutionEngine) resolveHostConnection(ctx context.Context, host types.Host, playVars map[string]any, play *types.Play, fixedType bool) (types.Host, error) {
	vars := e.layerHostVariables(&host, playVars, false, nil)
	// as for tasks: ansible_user: "{{ login }}" with login: "{{ deploy_user }}"
	ctx = e.lazyVariables(ctx, &host, vars, true, fixedType, playVars)
	if pending := expression.Scope(ctx); len(pending) > 0 {
		vars = e.mergeVariables(vars, pending)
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
			connection = play.Connection
			if hasTemplate(play.Connection) {
				connection, err = e.renderEvaluation(ctx, play.Connection, vars)
				if err != nil {
					return host, fmt.Errorf("host %s: connection: %w", host.Name, err)
				}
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
	if present {
		port, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || port <= 0 {
			return host, fmt.Errorf("host %s: %s %q is not a port", host.Name, name, value)
		}
		host.Port = port
	}
	needUser := host.User == "" && play.RemoteUser != ""
	needPort := !present && play.Port != nil && (host.Port == 0 || host.Port == 22 && host.Vars["_original_port"] == 0)
	kind := host.ConnectionType()
	if (needUser || needPort) && kind != "docker" && kind != "podman" && (kind == "winrm" || !ssh.IsLocal(host)) {
		render := func(key, raw string) (string, error) {
			if fixedType || !hasTemplate(raw) {
				return raw, nil
			}
			value, err := e.renderEvaluation(ctx, raw, vars)
			if err != nil {
				return "", fmt.Errorf("host %s: %s: template rendering failed", host.Name, key)
			}
			return strings.TrimSpace(value), nil
		}
		if needUser {
			user, err := render("remote_user", play.RemoteUser)
			if err != nil {
				return host, err
			}
			host.User, host.PlayUser = user, user
		}
		if needPort {
			text, err := render("port", fmt.Sprint(play.Port))
			if err != nil {
				return host, err
			}
			port, err := strconv.ParseUint(strings.TrimSpace(text), 10, 16)
			if err != nil || port == 0 {
				return host, fmt.Errorf("host %s: port must be a number from 1 to 65535", host.Name)
			}
			host.Port, host.PlayPort = int(port), int(port)
		}
	}
	if !present && host.PlayPort == 0 {
		winrm.ApplyDefaultPort(&host)
	} else if host.Port == 22 {
		host.Vars = e.mergeVariables(host.Vars)
		host.Vars["_original_port"] = 22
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
