package engine

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/interfaces"
	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/rollback"
	"github.com/onigirazu-cfg/onigirazu/internal/ssh"
	"github.com/onigirazu-cfg/onigirazu/internal/winrm"
	"github.com/stretchr/testify/mock"

	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestConnectionType(t *testing.T) {
	for _, kind := range []string{"local", "ssh"} {
		address, other := "192.0.2.10", "ssh"
		if kind == "ssh" {
			address, other = "localhost", "local"
		}
		for _, tt := range []struct {
			name                   string
			inventory, play, extra map[string]any
			keyword                string
		}{
			{"inventory", map[string]any{"ansible_connection": kind}, nil, nil, other},
			{"empty alias", map[string]any{"onigirazu_connection": "", "ansible_connection": kind}, nil, nil, other},
			{"aliases", map[string]any{"onigirazu_connection": kind, "ansible_connection": "docker"}, nil, nil, ""},
			{"extra", map[string]any{"onigirazu_connection": other, "ansible_connection": "winrm"}, nil, map[string]any{"ansible_connection": kind}, ""},
			{"extra template", map[string]any{"ansible_connection": other}, nil, map[string]any{"onigirazu_connection": "{{ transport }}", "transport": kind}, ""},
			{"play", nil, map[string]any{"ansible_connection": kind}, nil, other},
			{"play template", map[string]any{"transport": kind}, map[string]any{"ansible_connection": "{{ transport }}"}, nil, ""},
			{"keyword", nil, nil, nil, kind},
			{"keyword template", map[string]any{"transport": kind, "ansible_connection": "{{ '' }}"}, nil, nil, "{{ transport }}"},
		} {
			t.Run(tt.name+"/"+kind, func(t *testing.T) {
				e := NewAdhocEngine(template.NewEngine(), nil, tt.extra)
				before := maps.Clone(tt.inventory)
				h := types.Host{Name: "app", Address: address, Vars: tt.inventory}
				got, err := e.resolvePlayConnection(t.Context(), h, tt.play, tt.keyword)
				require.NoError(t, err)
				require.Equal(t, kind == "local", ssh.IsLocal(got))
				_, _, container := ssh.Container(got)
				require.False(t, container)
				require.False(t, winrm.IsWinRM(got))
				got.Vars["probe"] = true
				require.Equal(t, before, h.Vars)
			})
		}
	}
}

func TestPlayConnectionAndDelegate(t *testing.T) {
	e, config, _, inv, registry, _ := createTestEngine()
	config.On("GetDryRun").Return(false)
	e.templateEngine = template.NewEngine()
	inv.hosts = []types.Host{{Name: "web1", Address: "192.0.2.11"}}
	var targets []types.Host
	registry.On("ExecuteTask", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		targets = append(targets, args.Get(2).(types.Host))
	}).Return(types.TaskResult{Success: true}, nil)
	play := parseRolePlay(t, e, map[string]string{"play.yml": `- hosts: all
  connection: local
  remote_user: deploy
  port: 2222
  gather_facts: false
  tasks:
    - name: there
      command: echo
      delegate_to: web1
  health_check:
    - name: here
      command: echo
`})
	e.SetSafeApply(SafeApply{Canary: "1", CanaryPause: 1, Scope: "run"})
	hosts := []types.Host{{Name: "app", Address: "192.0.2.10"}, {Name: "app2", Address: "192.0.2.12"}}
	result, err := e.executeRollout(t.Context(), play, hosts, []int{1, 1}, true)
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Len(t, targets, 5)
	for i, name := range []string{"web1", "app", "app", "web1", "app2"} {
		require.Equal(t, name, targets[i].Name)
		require.Equal(t, name != "web1", ssh.IsLocal(targets[i]))
		require.Equal(t, name != "web1", targets[i].User == "deploy")
		require.Equal(t, name != "web1", targets[i].Port == 2222)
	}
	require.Equal(t, "web1", result.Hosts[0].Tasks[0].Target.Name)
	delegate, err := e.delegateHost(t.Context(), "web1", map[string]any{"ansible_connection": "docker"})
	require.NoError(t, err)
	runtime, _, ok := ssh.Container(delegate)
	require.True(t, ok)
	require.Equal(t, "docker", runtime)
	e.extraVars = map[string]any{"ansible_connection": "winrm"}
	delegate, err = e.delegateHost(t.Context(), "web1", nil)
	require.NoError(t, err)
	require.True(t, winrm.IsWinRM(delegate))
	e.extraVars = map[string]any{"ansible_connection": "ssh"}
	local, err := e.delegateHost(t.Context(), "localhost", nil)
	require.NoError(t, err)
	require.True(t, ssh.IsLocal(local))
}

func TestLocalConnectionIgnoresUnusedLogin(t *testing.T) {
	e := NewAdhocEngine(template.NewEngine(), nil, nil)
	h := types.Host{Name: "localhost", Vars: map[string]any{"ansible_user": "{{ missing.login }}"}}
	got, err := e.resolveConnection(t.Context(), h, map[string]any{"ansible_connection": "{{ 'ansible.builtin.local' }}"})
	require.NoError(t, err)
	require.True(t, ssh.IsLocal(got))
	_, err = e.resolvePlayConnection(t.Context(), h, nil, "ssh")
	require.ErrorContains(t, err, "ansible_user")
}

func TestResolveConnectionExtraVars(t *testing.T) {
	e, _, _, _, _, _ := createTestEngine()
	e.templateEngine = template.NewEngine()
	e.extraVars = map[string]interface{}{"flag": true}
	h := types.Host{Name: "dtl", Address: "192.0.2.10", Vars: map[string]interface{}{
		"flag": false, "ansible_ssh_common_args": "{{ '' if flag | default(false) else '-o ProxyJump=bastion' }}",
	}}
	got, err := e.resolveConnection(context.Background(), h, nil)
	require.NoError(t, err)
	require.Empty(t, got.SSHArgs)
}

func TestResolveConnection(t *testing.T) {
	tests := []struct {
		name                       string
		vars, play, extra, runtime map[string]interface{}
		host                       types.Host
		want                       types.Host
		err                        string
	}{
		{name: "inventory flag", vars: map[string]interface{}{"flag": false, "ansible_ssh_common_args": "{{ '' if flag | default(false) else '-o ProxyJump=bastion' }}"}, want: types.Host{SSHArgs: "-o ProxyJump=bastion"}},
		{name: "plain", vars: map[string]interface{}{"ansible_host": "192.0.2.10", "ansible_user": "deploy", "ansible_port": 2222, "ansible_ssh_private_key_file": "/tmp/example-key", "ansible_password": "example-password", "ansible_become_pass": "example-become"}, want: types.Host{Address: "192.0.2.10", User: "deploy", Port: 2222, KeyFile: "/tmp/example-key", Password: "example-password", BecomePassword: "example-become"}},
		{name: "host templates", vars: map[string]interface{}{"ansible_host": "{{ address }}", "address": "192.0.2.20", "ansible_user": "{{ login }}", "login": "deploy", "ansible_port": "{{ ssh_port }}", "ssh_port": 2222}, want: types.Host{Address: "192.0.2.20", User: "deploy", Port: 2222}},
		{name: "SSH aliases", vars: map[string]any{
			"ansible_host": "192.0.2.2", "ansible_ssh_host": "{{ target }}", "target": "192.0.2.1",
			"ansible_user": "other", "ansible_ssh_user": "deploy", "ansible_port": 22, "ansible_ssh_port": 2201,
			"ansible_ssh_pass": "other", "ansible_ssh_password": "{{ login_secret }}", "login_secret": "first",
			"ansible_private_key_file": "/second", "ansible_ssh_private_key_file": "/first",
			"ansible_become_pass": "other", "ansible_sudo_pass": "elevated",
		}, want: types.Host{Address: "192.0.2.1", User: "deploy", Port: 2201, Password: "first", KeyFile: "/first", BecomePassword: "elevated"}},
		{name: "extra names", vars: map[string]any{"onigirazu_password": "inventory", "onigirazu_become_password": "inventory"},
			extra: map[string]any{"ansible_password": "other", "ansible_ssh_pass": "first", "ansible_become_password": "other", "ansible_become_pass": "elevated"},
			want:  types.Host{Password: "first", BecomePassword: "elevated"}},
		{name: "play context", vars: map[string]interface{}{"ansible_user": "{{ login }}"}, play: map[string]interface{}{"login": "play-user"}, want: types.Host{User: "play-user"}},
		{name: "extra alias beats inventory alias", vars: map[string]interface{}{"onigirazu_user": "inventory-user"}, extra: map[string]interface{}{"ansible_user": "extra-user"}, want: types.Host{User: "extra-user"}},
		{name: "chained templates", vars: map[string]interface{}{"ansible_user": "{{ login }}", "login": "{{ deploy_user }}", "deploy_user": "deploy"}, want: types.Host{User: "deploy"}},
		{name: "extra user", vars: map[string]interface{}{"ansible_user": "inventory-user"}, extra: map[string]interface{}{"ansible_user": "extra-user"}, want: types.Host{User: "extra-user"}},
		{name: "statement template", vars: map[string]interface{}{"ansible_user": "{% if flag %}deploy{% else %}fallback{% endif %}"}, play: map[string]interface{}{"flag": true}, want: types.Host{User: "deploy"}},
		{name: "plain user ignored", play: map[string]interface{}{"user": "play-user"}},
		{name: "runtime from earlier play", vars: map[string]interface{}{"ansible_user": "inventory-user"}, runtime: map[string]interface{}{"ansible_user": "runtime-user"}, want: types.Host{User: "runtime-user"}},
		{name: "first alias even empty", vars: map[string]interface{}{"onigirazu_user": "", "ansible_user": "ignored"}},
		{name: "render failure", vars: map[string]interface{}{"ansible_ssh_common_args": "{{ undefined_var.x }}"}, err: "host dtl: ansible_ssh_common_args:"},
		{name: "bad port", vars: map[string]interface{}{"ansible_port": "x"}, err: `ansible_port "x" is not a port`},
		{name: "zero port", vars: map[string]interface{}{"ansible_port": 0}, err: `ansible_port "0" is not a port`},
		{name: "strict checking disabled", vars: map[string]interface{}{"ansible_ssh_common_args": "-o StrictHostKeyChecking=no"}, want: types.Host{SSHArgs: "-o StrictHostKeyChecking=no", InsecureIgnoreHostKey: true}},
		{name: "strict checking disabled for the bastion only", vars: map[string]interface{}{"ansible_ssh_common_args": `-o ProxyCommand="ssh -o StrictHostKeyChecking=no -W %h:%p bastion"`}, want: types.Host{SSHArgs: `-o ProxyCommand="ssh -o StrictHostKeyChecking=no -W %h:%p bastion"`}},
		{name: "raw args reset", host: types.Host{SSHArgs: "-o StrictHostKeyChecking=no", InsecureIgnoreHostKey: true}, vars: map[string]interface{}{"ansible_ssh_common_args": "{{ '' }}"}},
		{name: "explicit insecure kept", host: types.Host{SSHArgs: "-o StrictHostKeyChecking=no", InsecureIgnoreHostKey: true}, vars: map[string]interface{}{"ansible_ssh_common_args": "{{ '' }}", "ansible_ssh_host_key_checking": false}, want: types.Host{InsecureIgnoreHostKey: true}},
		{name: "insecure var kept", host: types.Host{SSHArgs: "-o StrictHostKeyChecking=no", InsecureIgnoreHostKey: true}, vars: map[string]interface{}{"ansible_ssh_common_args": "{{ '' }}", "insecure_ignore_host_key": true}, want: types.Host{InsecureIgnoreHostKey: true}},
		{name: "independent insecure kept", host: types.Host{InsecureIgnoreHostKey: true}, vars: map[string]interface{}{"ansible_ssh_common_args": "{{ '' }}"}, want: types.Host{InsecureIgnoreHostKey: true}},
		{name: "join args", vars: map[string]interface{}{"ansible_ssh_common_args": "  -J bastion  ", "ansible_ssh_extra_args": " -o BatchMode=yes "}, want: types.Host{SSHArgs: "-J bastion -o BatchMode=yes"}},
		{name: "local resolved", vars: map[string]interface{}{"ansible_connection": "local", "ansible_user": "{{ 'local-user' }}"}, want: types.Host{User: "local-user"}},
		{name: "password failure redacted", vars: map[string]interface{}{"ansible_password": "{{ 'secret-value' | missing_filter }}"}, err: "host dtl: ansible_password: template rendering failed"},
		{name: "become failure redacted", vars: map[string]interface{}{"ansible_become_password": "{{ 'secret-value' | missing_filter }}"}, err: "host dtl: ansible_become_password: template rendering failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, _, _, _, _, _ := createTestEngine()
			e.templateEngine = template.NewEngine()
			e.extraVars = tt.extra
			e.hostVars["dtl"] = tt.runtime
			e.facts["dtl"] = map[string]interface{}{"ansible_user": "fact-user", "onigirazu_host": "192.0.2.99"}
			h := tt.host
			h.Name, h.Vars = "dtl", tt.vars
			got, err := e.resolveConnection(context.Background(), h, tt.play)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				require.NotContains(t, err.Error(), "secret-value")
				return
			}
			require.NoError(t, err)
			got.Name, got.Vars = "", nil
			require.Equal(t, tt.want, got)
		})
	}
}

func TestConnectionFailureExcludesOnlyFailedHost(t *testing.T) {
	e, _, calls := perHostEngine(t, types.TaskResult{Success: true})
	// Keep task rendering mocked while using the real renderer for connection variables.
	renderer := template.NewEngine()
	original := e.templateEngine
	e.templateEngine = &connectionTestTemplate{TemplateEngine: original, render: renderer.Render}
	hosts := []types.Host{
		{Name: "bad", Address: "192.0.2.10", Vars: map[string]interface{}{"ansible_ssh_common_args": "{{ undefined_var.x }}"}},
		{Name: "good", Address: "192.0.2.11"},
	}
	result, err := e.executePlayOn(context.Background(), &types.Play{Name: "connection test", Tasks: []types.Task{{Name: "continues", Module: "debug"}}}, hosts)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Len(t, *calls, 1)
	require.Equal(t, "good", (*calls)[0]["host"])
	require.Equal(t, "bad", result.Hosts[0].Host)
	require.Contains(t, result.Hosts[0].Tasks[0].Error, "connection variables:")
}

type connectionTestTemplate struct {
	interfaces.TemplateEngine
	render func(context.Context, string, map[string]interface{}) (string, error)
}

func (t *connectionTestTemplate) Render(ctx context.Context, s string, v map[string]interface{}) (string, error) {
	return t.render(ctx, s, v)
}

func TestDelegateConnectionUsesDelegateVars(t *testing.T) {
	e, config, _, inv, registry, mockTemplate := createTestEngine()
	config.On("GetDryRun").Return(false)
	mockTemplate.On("RenderTaskArgs", mock.Anything, mock.Anything, mock.Anything).Return(nil, nil)
	e.templateEngine = &connectionTestTemplate{TemplateEngine: mockTemplate, render: template.NewEngine().Render}
	inv.hosts = []types.Host{{Name: "delegate", Address: "delegate", Vars: map[string]interface{}{"ansible_host": "{{ endpoint }}", "endpoint": "192.0.2.20"}}}
	inv.On("GetHosts", mock.Anything).Return(nil, nil)
	var target types.Host
	registry.On("ExecuteTask", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Run(func(args mock.Arguments) { target = args.Get(2).(types.Host) }).Return(types.TaskResult{Success: true}, nil)
	host := types.Host{Name: "source", Address: "192.0.2.10", Vars: map[string]interface{}{"endpoint": "192.0.2.30"}}
	for _, kind := range []string{"docker", "local", "winrm"} {
		host.Vars["ansible_connection"] = kind
		err := e.executeTaskOnHost(context.Background(), &types.Task{Name: "delegated", Module: "command", DelegateTo: "delegate"}, &host, nil, &types.PlayResult{})
		require.NoError(t, err)
		require.Equal(t, "192.0.2.20", target.Address)
		require.False(t, ssh.IsLocal(target))
		_, _, container := ssh.Container(target)
		require.False(t, container)
		require.False(t, winrm.IsWinRM(target))
	}
}

func TestConnectionPreparationFatal(t *testing.T) {
	for _, tt := range []struct {
		name           string
		fatal, onlyBad bool
	}{
		{name: "any errors fatal", fatal: true}, {name: "all hosts failed", onlyBad: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, _, calls := perHostEngine(t, types.TaskResult{Success: true})
			e.templateEngine = &connectionTestTemplate{TemplateEngine: e.templateEngine, render: template.NewEngine().Render}
			hosts := []types.Host{{Name: "bad", Address: "192.0.2.10", Vars: map[string]interface{}{"ansible_port": "not-a-port"}}}
			if !tt.onlyBad {
				hosts = append(hosts, types.Host{Name: "good", Address: "192.0.2.11"})
			}
			result, err := e.executePlayOn(context.Background(), &types.Play{Name: "connection test", AnyErrorsFatal: tt.fatal, GatherFacts: true, Tasks: []types.Task{{Name: "must not run", Module: "debug"}}}, hosts)
			require.ErrorContains(t, err, "is not a port")
			require.False(t, result.Success)
			require.Empty(t, *calls)
			require.Equal(t, "Connection variables", result.Hosts[0].Tasks[0].TaskName)
		})
	}
}

func TestResolveConnectionAbsentFields(t *testing.T) {
	e, _, _, _, _, _ := createTestEngine()
	h := types.Host{Name: "dtl", Address: "192.0.2.10", User: "deploy", Port: 2222, KeyFile: "/tmp/example-key", SSHArgs: "-J bastion", Password: "example-password", BecomePassword: "example-become"}
	got, err := e.resolveConnection(context.Background(), h, nil)
	require.NoError(t, err)
	require.Equal(t, h, got)
}

func TestConnectionIsFrozenAtPlayStart(t *testing.T) {
	e, config, _, _, registry, mockTemplate := createTestEngine()
	config.On("GetDryRun").Return(false)
	mockTemplate.On("RenderTaskArgs", mock.Anything, mock.Anything, mock.Anything).Return(nil, nil)
	e.templateEngine = &connectionTestTemplate{TemplateEngine: mockTemplate, render: template.NewEngine().Render}
	var targets []string
	registry.On("ExecuteTask", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Run(func(args mock.Arguments) {
		targets = append(targets, args.Get(2).(types.Host).User)
		e.setHostVar("dtl", "ansible_user", "later-user")
	}).Return(types.TaskResult{Success: true}, nil)
	host := types.Host{Name: "dtl", Address: "192.0.2.10", Vars: map[string]interface{}{"ansible_user": "{{ login }}", "login": "initial-user"}}
	_, err := e.executePlayOn(context.Background(), &types.Play{Name: "frozen", Tasks: []types.Task{
		{Name: "first", Module: "debug", Vars: map[string]interface{}{"ansible_user": "task-user"}},
		{Name: "second", Module: "debug"},
	}}, []types.Host{host})
	require.NoError(t, err)
	require.Equal(t, []string{"initial-user", "initial-user"}, targets)
}

func TestResolveConnectionKeyHomeExpansion(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	for _, key := range []string{"~/.ssh/example-key", "{{ '~/.ssh/example-key' }}"} {
		e, _, _, _, _, _ := createTestEngine()
		e.templateEngine = template.NewEngine()
		got, err := e.resolveConnection(context.Background(), types.Host{Name: "dtl", KeyFile: filepath.Join(home, ".ssh/example-key"), Vars: map[string]interface{}{"onigirazu_ssh_private_key_file": key}}, nil)
		require.NoError(t, err)
		require.Equal(t, filepath.Join(home, ".ssh/example-key"), got.KeyFile)
	}
}

func TestConnectionLiteralHostSecretsBeatGroupSecrets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "inventory.yml")
	require.NoError(t, os.WriteFile(path, []byte(`all:
  vars:
    ansible_password: group-password
    ansible_become_password: group-become
  hosts:
    dtl:
      ansible_host: 192.0.2.10
      ansible_password: host-password
      ansible_become_password: host-become
`), 0600))
	p := parser.NewEnhancedParser(nil, logger.New(false))
	inv, err := p.ParseInventory(context.Background(), path)
	require.NoError(t, err)
	m := inventory.NewManager(p, logger.New(false), nil)
	require.NoError(t, m.SetInventory(inv))
	hosts, err := m.GetHosts("dtl")
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	for _, extra := range []bool{false, true} {
		e, _, _, _, _, _ := createTestEngine()
		if extra {
			e.extraVars = map[string]interface{}{"ansible_password": "extra-password", "ansible_become_password": "extra-become"}
		}
		got, err := e.resolveConnection(context.Background(), hosts[0], nil)
		require.NoError(t, err)
		if extra {
			require.Equal(t, "extra-password", got.Password)
			require.Equal(t, "extra-become", got.BecomePassword)
		} else {
			require.Equal(t, "host-password", got.Password)
			require.Equal(t, "host-become", got.BecomePassword)
		}
	}
}

func TestConnectionControllerChain(t *testing.T) {
	e, _ := becomeExprEngine(t)
	h := types.Host{Name: "example.com", Vars: map[string]any{
		"ansible_port": "{{ selected_port }}", "inventory_port": "22",
		"ansible_user": "{{ login }}", "inventory_user": "deploy",
		"ansible_host": "{{ selected_host }}", "inventory_host": "192.0.2.1",
	}}
	e.SetExtraVars(map[string]any{"selected_port": "{{ inventory_port }}", "login": "{{ intermediate }}", "intermediate": "{{ inventory_user }}", "selected_host": "{{ inventory_host }}"})
	for _, data := range []map[string]bool{nil, {"intermediate": false}, {"intermediate": true}} {
		e.SetJobData(data)
		got, err := e.resolveConnection(t.Context(), h, nil)
		require.NoError(t, err)
		require.Equal(t, 22, got.Port)
		require.Equal(t, "192.0.2.1", got.Address)
		want := "deploy"
		if data["intermediate"] {
			want = "{{ inventory_user }}"
		}
		require.Equal(t, want, got.User)
	}
}

func TestRunRollbackTargets(t *testing.T) {
	e, config, _, _, registry, _ := createTestEngine()
	config.On("GetDryRun").Return(false)
	e.templateEngine = template.NewEngine()
	e.SetSafeApply(SafeApply{Scope: "run", AutoRollback: true})
	var targets []string
	e.SetRestorer(func(_ context.Context, changes []types.TaskResult) rollback.RestoreReport {
		for _, change := range changes {
			targets = append(targets, change.Target.ConnectionType())
		}
		return rollback.RestoreReport{}
	})
	hosts := []types.Host{{Name: "app", Address: "192.0.2.10"}}
	call := func(r types.TaskResult) *mock.Call {
		return registry.On("ExecuteTask", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(r, nil).Once()
	}
	for _, kind := range []string{"local", "ssh"} {
		play := &types.Play{Connection: kind, Tasks: []types.Task{{Name: "write", Module: "copy"}}}
		call(types.TaskResult{Changed: true, Success: true})
		if kind == "ssh" {
			play.HealthCheck = []types.Task{{Module: "command"}}
			call(types.TaskResult{Failed: true, Error: "down"})
			call(types.TaskResult{Success: true}).Run(func(a mock.Arguments) { targets = append(targets, a.Get(2).(types.Host).ConnectionType()) })
		}
		_, err := e.executeRollout(t.Context(), play, hosts, []int{1}, false)
		if kind == "local" {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, ErrRolledBack)
		}
	}
	require.Equal(t, []string{"local", "ssh", "ssh"}, targets)
}

func TestUnresolvedAfterRollback(t *testing.T) {
	e, config, _, _, registry, _ := createTestEngine()
	config.On("GetDryRun").Return(false)
	e.templateEngine = template.NewEngine()
	e.SetRestorer(func(context.Context, []types.TaskResult) rollback.RestoreReport { return rollback.RestoreReport{} })
	hosts := []types.Host{{Name: "app", Address: "192.0.2.10"}, {Name: "bad", Vars: map[string]any{"ansible_port": "bad"}}}
	_, err := e.executePlayOn(t.Context(), &types.Play{Vars: map[string]any{"previous": "old"}}, hosts[:1])
	require.NoError(t, err)
	var checked []string
	registry.On("ExecuteTask", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Run(func(a mock.Arguments) {
		checked = append(checked, a.Get(2).(types.Host).Name)
		require.NotContains(t, a.Get(3), "previous")
	}).Return(types.TaskResult{Success: true}, nil)
	play := &types.Play{AnyErrorsFatal: true, HealthCheck: []types.Task{{Module: "command"}}}
	_, err = e.executeRollout(t.Context(), play, hosts, []int{2}, false)
	require.ErrorIs(t, err, ErrRolledBack)
	require.Equal(t, []string{"app"}, checked)
	require.False(t, *e.RolloutReports()[0].HealthyAfterRollback)
}

func TestHandlerLoopTargets(t *testing.T) {
	e, hosts := roleTestEngine(t)
	handler := types.Task{Name: "check", Module: "debug", Args: map[string]any{"msg": "ok"}, DelegateTo: "{{ item }}", Loop: &types.Loop{Expr: "targets"}}
	e.startPlayHandlers(hosts[:1], []types.Task{handler}, map[string]any{"targets": []any{"localhost", "u26"}})
	e.notifyHandlers([]string{handler.Name}, hosts[0].Name)
	result := &types.PlayResult{Success: true}
	require.NoError(t, e.flushHandlers(t.Context(), hosts[:1], result))
	tasks := result.Hosts[0].Tasks
	require.Len(t, tasks, 2)
	require.Equal(t, "localhost", tasks[0].Target.Name)
	require.Equal(t, "u26", tasks[1].Target.Name)
}

func TestWinRMPlayPort(t *testing.T) {
	vars := map[string]any{"ansible_connection": "winrm"}
	for _, tt := range []struct {
		extra, play    map[string]any
		keyword        string
		original, want int
	}{
		{vars, nil, "", 0, 5986}, {nil, vars, "", 0, 5986}, {nil, nil, "winrm", 0, 5986},
		{nil, nil, "winrm", 22, 22}, {map[string]any{"ansible_port": 5985}, nil, "winrm", 0, 5985},
	} {
		e := NewAdhocEngine(template.NewEngine(), nil, tt.extra)
		h, err := e.resolvePlayConnection(t.Context(), types.Host{Name: "app", Port: 22, User: "admin", Password: "example", Vars: map[string]any{"_original_port": tt.original}}, tt.play, tt.keyword)
		require.NoError(t, err)
		settings, err := winrm.SettingsFor(h)
		require.NoError(t, err)
		require.Equal(t, tt.want, settings.Port)
		require.Equal(t, tt.want, h.Port)
	}
	for _, kind := range []string{"local", "ansible.builtin.local", "ssh"} {
		h := types.Host{Address: "192.0.2.10", Vars: map[string]any{"ansible_connection": kind, "ansible_shell_type": "powershell"}}
		require.Equal(t, kind == "ssh", winrm.IsWindowsSSH(h))
	}
}

func TestUndoConnection(t *testing.T) {
	e := NewAdhocEngine(template.NewEngine(), nil, map[string]any{"ansible_connection": "ssh", "ansible_user": "{{ ansible_connection }}"})
	h := types.Host{Name: "localhost", Port: 22, Vars: map[string]any{"_original_port": 0, "onigirazu_connection": "{{ missing }}"}}
	got, err := e.ResolveUndoConnection(t.Context(), h, "winrm")
	require.NoError(t, err)
	require.Equal(t, "winrm", got.User)
	require.Equal(t, 5986, got.Port)
	e.extraVars["ansible_user"] = "deploy"
	got, err = e.ResolveUndoConnection(t.Context(), h, "")
	require.NoError(t, err)
	require.Equal(t, "deploy", got.User)
	require.Equal(t, "{{ missing }}", got.Vars["onigirazu_connection"])
	require.Equal(t, "ssh", got.ConnectionType())
	require.Equal(t, 22, got.Port)
	h.Vars["ansible_password"] = "{{ missing.login }}"
	_, err = e.ResolveUndoConnection(t.Context(), h, "local")
	require.NoError(t, err)
	_, err = e.ResolveUndoConnection(t.Context(), h, "ssh")
	require.Error(t, err)
}

func TestPlayLoginDefaults(t *testing.T) {
	for _, tt := range []struct {
		name, user, override string
		port                 int
		extra                map[string]any
		wantUser             string
		wantPort             int
	}{
		{"defaults", "", "", 0, nil, "deploy", 2222},
		{"inventory", "inventory", "", 22, nil, "inventory", 22},
		{"user flag", "", "cli", 0, nil, "cli", 2222},
		{"extra", "inventory", "", 22, map[string]any{"ansible_user": "extra", "ansible_port": 2223}, "extra", 2223},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := inventory.NewManager(nil, logger.New(false), nil)
			h := &types.Host{Name: "example.com", Address: "192.0.2.1", User: tt.user, Port: tt.port}
			all := &types.Group{Name: "all", Hosts: map[string]*types.Host{h.Name: h}}
			require.NoError(t, m.SetInventory(&types.Inventory{Groups: map[string]*types.Group{"all": all}}))
			m.ApplyHostOverrides(tt.override, "")
			hosts, err := m.GetHosts("all")
			require.NoError(t, err)
			require.Len(t, hosts, 1)
			e := NewAdhocEngine(template.NewEngine(), m, tt.extra)
			play := &types.Play{RemoteUser: "{{ login }}", Port: "{{ endpoint }}"}
			got, err := e.resolveHostConnection(t.Context(), hosts[0], map[string]any{"login": "deploy", "endpoint": 2222}, play, false)
			require.NoError(t, err)
			require.Equal(t, tt.wantUser, got.User)
			require.Equal(t, tt.wantPort, got.Port)
		})
	}
}
