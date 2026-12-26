package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/interfaces"
	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/stretchr/testify/mock"

	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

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
		{name: "checking template", vars: map[string]any{"ansible_host_key_checking": "{{ check }}", "check": false}, want: types.Host{InsecureIgnoreHostKey: true}},
		{name: "ignore without args", vars: map[string]any{"onigirazu_insecure_ignore_host_key": "yes"}, want: types.Host{InsecureIgnoreHostKey: true}},
		{name: "extra requires checking", host: types.Host{InsecureIgnoreHostKey: true}, vars: map[string]any{"insecure_ignore_host_key": true}, extra: map[string]any{"ansible_ssh_host_key_checking": true}},
		{name: "checking overrides args", vars: map[string]any{"insecure_ignore_host_key": false, "ansible_ssh_common_args": "-o StrictHostKeyChecking=no"}, want: types.Host{SSHArgs: "-o StrictHostKeyChecking=no"}},
		{name: "strict checking disabled", vars: map[string]interface{}{"ansible_ssh_common_args": "-o StrictHostKeyChecking=no"}, want: types.Host{SSHArgs: "-o StrictHostKeyChecking=no", InsecureIgnoreHostKey: true}},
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
	err := e.executeTaskOnHost(context.Background(), &types.Task{Name: "delegated", Module: "command", DelegateTo: "delegate"}, &host, nil, &types.PlayResult{})
	require.NoError(t, err)
	require.Equal(t, "192.0.2.20", target.Address)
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

func TestHostKeyCheckingPrecedence(t *testing.T) {
	e, _ := becomeExprEngine(t)
	values := []any{nil, false, true}
	for _, alias := range []string{"ansible_host_key_checking", "ansible_ssh_host_key_checking"} {
		for _, native := range values {
			for _, group := range values {
				h := &types.Host{Name: "node", Vars: map[string]any{}}
				want := group == false
				if native != nil {
					h.InventoryFields = map[string]bool{"insecure_ignore_host_key": true}
					h.InsecureIgnoreHostKey = native == true
					want = native == true
				}
				vars := map[string]any{}
				if group != nil {
					vars[alias] = group
				}
				view := webHost(t, h, vars)
				for _, play := range values {
					playVars := map[string]any{}
					if play != nil {
						playVars[alias] = play
					}
					for _, extra := range values {
						overrides := map[string]any{}
						expected := want
						if native == nil && group == nil {
							expected = play == false
						}
						if extra != nil {
							overrides["ansible_ssh_host_key_checking"] = extra
							expected = extra == false
						}
						e.SetExtraVars(overrides)
						got, err := e.resolveConnection(t.Context(), view, playVars)
						require.NoError(t, err)
						require.Equal(t, expected, got.InsecureIgnoreHostKey, "%s native=%v group=%v play=%v extra=%v", alias, native, group, play, extra)
					}
				}
			}
		}
	}
	e.SetExtraVars(nil)
	for _, h := range []*types.Host{
		{Name: "node", InventoryFields: map[string]bool{"insecure_ignore_host_key": true}},
		{Name: "node", Vars: map[string]any{"ansible_ssh_host_key_checking": true}},
	} {
		view := webHost(t, h, map[string]any{"ansible_host_key_checking": false, "ansible_ssh_common_args": "-o StrictHostKeyChecking=no"})
		got, err := e.resolveConnection(t.Context(), view, nil)
		require.NoError(t, err)
		require.False(t, got.InsecureIgnoreHostKey)
	}
}

func webHost(t *testing.T, h *types.Host, vars map[string]any) types.Host {
	t.Helper()
	m := inventory.NewManager(nil, logger.New(false), nil)
	require.NoError(t, m.SetInventory(&types.Inventory{Groups: map[string]*types.Group{
		"web": {Name: "web", Hosts: map[string]*types.Host{"node": h}, Vars: vars},
	}}))
	hosts, err := m.GetHosts("web")
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	return hosts[0]
}

func TestSelectedGroupConnectionFields(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "db.ini"), []byte("[db]\nnode ansible_host=192.0.2.1 ansible_user=first ansible_port=2201 ansible_private_key_file=first ansible_password='{{ old }}' ansible_become_password='{{ old }}'\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "web.yml"), []byte(`groups:
  web:
    hosts:
      node: {address: 192.0.2.2, user: second, port: 2202, key_file: second, password: sample, ansible_become_pass: sample}
`), 0600))
	log := logger.New(false)
	p := parser.NewEnhancedParser(nil, log)
	inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{dir})
	require.NoError(t, err)
	m := inventory.NewManager(p, log, nil)
	require.NoError(t, m.SetInventory(inv))
	hosts, err := m.GetHosts("web")
	require.NoError(t, err)
	require.Len(t, hosts, 1)
	e, _ := becomeExprEngine(t)
	got, err := e.resolveConnection(t.Context(), hosts[0], nil)
	require.NoError(t, err)
	require.Equal(t, "192.0.2.2", got.Address)
	require.Equal(t, "second", got.User)
	require.Equal(t, 2202, got.Port)
	require.Equal(t, "second", got.KeyFile)
	require.True(t, got.Password == "sample" && got.BecomePassword == "sample")
}

func TestConnectionReferencesInheritedAlias(t *testing.T) {
	e, _ := becomeExprEngine(t)
	for _, aliases := range [][2]string{{"ansible_user", "onigirazu_user"}, {"ansible_ssh_user", "ansible_user"}, {"onigirazu_user", "ansible_user"}} {
		inherited, own := aliases[0], aliases[1]
		h := webHost(t, &types.Host{Name: "node", Vars: map[string]any{own: "{{ " + inherited + " }}", "ansible_ssh_pass": "{{ onigirazu_password }}-host"}}, map[string]any{inherited: "deploy", "onigirazu_password": "example"})
		require.Equal(t, "deploy", h.Vars[inherited])
		require.Equal(t, "deploy", h.User)
		require.True(t, h.Password == "example-host")
		got, err := e.resolveConnection(t.Context(), h, nil)
		require.NoError(t, err)
		require.Equal(t, "deploy", got.User)
		require.True(t, got.Password == "example-host")
	}
}

func TestExplicitAddressEqualToName(t *testing.T) {
	h := webHost(t, &types.Host{Name: "node", Address: "node", InventoryFields: map[string]bool{"address": true}}, map[string]any{"ansible_host": "192.0.2.1"})
	require.Equal(t, "node", h.Address)
	e, _ := becomeExprEngine(t)
	got, err := e.resolveConnection(t.Context(), h, nil)
	require.NoError(t, err)
	require.Equal(t, "node", got.Address)
}

func TestHostVarsOverrideInlineSecrets(t *testing.T) {
	for path, data := range map[string]string{"hosts.ini": "[web]\nnode ansible_password=inline ansible_become_password=inline\n", "hosts.yml": "web:\n  hosts:\n    node: {ansible_password: inline, ansible_become_password: inline}\n"} {
		for _, keys := range [][2]string{{"ansible_password", "ansible_become_password"}, {"ansible_ssh_pass", "ansible_become_pass"}, {"ansible_ssh_password", "ansible_sudo_pass"}, {"onigirazu_password", "onigirazu_become_password"}} {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, path), []byte(data), 0600))
			require.NoError(t, os.Mkdir(filepath.Join(dir, "host_vars"), 0700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "host_vars", "node.yml"), []byte(keys[0]+": login-value\n"+keys[1]+": become-value\n"), 0600))
			log := logger.New(false)
			p := parser.NewEnhancedParser(nil, log)
			inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), []string{dir})
			require.NoError(t, err)
			m := inventory.NewManager(p, log, nil)
			require.NoError(t, m.SetInventory(inv))
			hosts, err := m.GetHosts("web")
			require.NoError(t, err)
			require.Len(t, hosts, 1)
			require.True(t, hosts[0].Password == "login-value" && hosts[0].BecomePassword == "become-value")
			e, _ := becomeExprEngine(t)
			got, err := e.resolveConnection(t.Context(), hosts[0], nil)
			require.NoError(t, err)
			require.True(t, got.Password == "login-value" && got.BecomePassword == "become-value")
			listed, ok := m.AnsibleHostVars("node")
			require.True(t, ok)
			for _, key := range []string{keys[0], keys[1], "ansible_password", "ansible_become_password"} {
				require.NotContains(t, listed, key)
			}
		}
	}
}
