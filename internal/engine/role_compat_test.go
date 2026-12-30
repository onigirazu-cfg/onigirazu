package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/cache"
	"github.com/onigirazu-cfg/onigirazu/internal/facts"
	"github.com/onigirazu-cfg/onigirazu/internal/modules"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func roleTestEngine(t *testing.T) (*ExecutionEngine, []types.Host) {
	t.Helper()
	e, _ := becomeExprEngine(t)
	hosts := []types.Host{{Name: "u24", Address: "192.0.2.24", Port: 2224}, {Name: "u26", Address: "192.0.2.26", Port: 2226}}
	e.inventoryMgr.(*MockInventoryManager).hosts = hosts
	return e, hosts
}

func TestIndirectTaskValues(t *testing.T) {
	e, hosts := roleTestEngine(t)
	vars := map[string]any{"color": "blue", "lab": "{{ color }}"}
	for _, want := range []string{"green", "{{ literal }}"} {
		var task types.Task
		require.NoError(t, yaml.Unmarshal([]byte(`set_fact: {saved: "{{ lab }}", outside: "{{ hostvars.u24.lab }}"}
vars: {color: green}`), &task))
		if want != "green" {
			require.NoError(t, e.executeTask(t.Context(), &types.Task{Module: "set_fact", Args: map[string]any{"color": "{{ source }}"}}, hosts[:1], map[string]any{"source": "{{ '{{ literal }}' }}"}, &types.PlayResult{}))
		}
		require.NoError(t, e.executeTask(t.Context(), &task, hosts[:1], vars, &types.PlayResult{}))
		require.Equal(t, want, e.getHostVar("u24", "saved"))
		outside := "blue"
		if want != "green" {
			outside = want
		}
		require.Equal(t, outside, e.getHostVar("u24", "outside"))
	}
}

func TestEnvironmentLayers(t *testing.T) {
	e, hosts := roleTestEngine(t)
	t.Setenv("TEST_ENV_JSON", `{"LOOKUP":"{{ literal }}"}`)
	var play types.Play
	require.NoError(t, yaml.Unmarshal([]byte(`environment: "{{ base }}"
vars: {base: {A: play, B: play}}
tasks:
- become_probe: {}
  environment:
    - "{{ lookup('env', 'TEST_ENV_JSON') | from_json }}"
    - "{{ data }}"
    - {"{{ key }}": true, A: literal, N: 5, X: "{{ omit }}"}
  vars: {key: A}
`), &play))
	e.playEnvironment = play.Environment
	e.setHostVar("u24", "data", map[string]any{"B": "{{ literal }}"})
	vars := e.mergeVariables(e.hostVariables(&hosts[0], play.Vars), play.Tasks[0].Vars)
	ctx := e.lazyHostContext(t.Context(), &hosts[0], vars, play.Vars, play.Tasks[0].Vars)
	env, err := e.resolveEnvironment(ctx, play.Tasks[0].Environment, vars)
	require.NoError(t, err)
	require.Equal(t, map[string]any{"A": "literal", "{{ key }}": "True", "B": "{{ literal }}", "N": "5", "LOOKUP": "{{ literal }}"}, env)
	require.NoError(t, e.executeTask(t.Context(), &play.Tasks[0], hosts[:1], play.Vars, &types.PlayResult{}))
	var task types.Task
	require.NoError(t, yaml.Unmarshal([]byte(`become_probe: {}
environment: "{{ missing }}"`), &task))
	require.ErrorContains(t, e.executeTask(t.Context(), &task, hosts[:1], play.Vars, &types.PlayResult{}), "environment")
}

func TestClearGatheredFacts(t *testing.T) {
	e, hosts := roleTestEngine(t)
	require.Equal(t, map[string]any{}, e.hostVariables(&hosts[0], nil)["ansible_facts"])
	for _, src := range []string{"set_fact: {keep: yesval}", "set_fact: {drop: value, cacheable: true}", "meta: clear_facts"} {
		var task types.Task
		require.NoError(t, yaml.Unmarshal([]byte(src), &task))
		require.NoError(t, e.executeTask(t.Context(), &task, hosts[:1], nil, &types.PlayResult{}))
	}
	got := e.hostVariables(&hosts[0], nil)
	require.Equal(t, "yesval", got["keep"])
	require.Equal(t, "value", got["drop"])
	require.Empty(t, got["ansible_facts"])
}

func TestCacheableWords(t *testing.T) {
	for word, want := range map[string]bool{"off": false, "'no'": false, "'off'": false, "0": false, "on": true, "'yes'": true, "1": true} {
		e, hosts := roleTestEngine(t)
		var task types.Task
		require.NoError(t, yaml.Unmarshal([]byte("set_fact: {f: value, cacheable: "+word+"}"), &task))
		require.NoError(t, e.executeTask(t.Context(), &task, hosts[:1], nil, &types.PlayResult{}))
		facts, _ := e.hostVariables(&hosts[0], nil)["ansible_facts"].(map[string]any)
		_, cached := facts["f"]
		require.Equal(t, want, cached, word)
	}
}

type gatherProbe struct{ *facts.Gatherer }

func (g gatherProbe) Regather(_ context.Context, h types.Host, _ string) (*cache.SystemFacts, error) {
	return &cache.SystemFacts{Hostname: "prt-" + h.Name[1:], OSVersion: h.Name[1:] + ".04", Local: map[string]any{"data": "{{ literal }}"}, CPUCores: h.Port}, nil
}

func TestDelegatedSetup(t *testing.T) {
	e, hosts := roleTestEngine(t)
	e.factsGatherer = gatherProbe{facts.NewGatherer()}
	run := func(src string) {
		t.Helper()
		var task types.Task
		require.NoError(t, yaml.Unmarshal([]byte(src), &task))
		require.NoError(t, e.executeTask(t.Context(), &task, hosts, nil, &types.PlayResult{}))
	}
	check := func(left, right string) {
		t.Helper()
		run(`set_fact: {seen: "{{ ansible_facts.hostname }} {{ ansible_hostname }} {{ ansible_distribution_version }} {{ hostvars.u24.ansible_facts.hostname }} {{ hostvars.u26.ansible_hostname }} {{ ansible_local.data }}"}`)
		for i, h := range hosts {
			name := []string{left, right}[i]
			vars := e.hostVariables(&h, nil)
			require.Equal(t, "prt-"+name+" prt-"+name+" "+name+".04 prt-"+left+" prt-"+right+" {{ literal }}", vars["seen"])
			require.Equal(t, h.Port, vars["onigirazu_port"])
			require.Equal(t, h.Name, vars["onigirazu_hostname"])
			require.NotContains(t, vars["ansible_facts"], "ansible_hostname")
		}
	}
	run(`set_fact: {initial: "{{ ansible_facts | length }} {{ hostvars.u26.ansible_facts | length }}"}`)
	for _, h := range hosts {
		require.Equal(t, "0 0", e.getHostVar(h.Name, "initial"))
	}
	run("setup: {filter: [ansible_hostname, ansible_distribution_version]}\ndelegate_to: u26\nregister: reg")
	check("26", "26")
	for _, h := range hosts {
		require.Equal(t, 2226, e.hostVariables(&h, nil)["ansible_processor_cores"])
		require.Equal(t, map[string]any{"ansible_hostname": "prt-26", "ansible_distribution_version": "26.04"}, e.getHostVar(h.Name, "reg").(map[string]any)["ansible_facts"])
	}
	run("setup: {}\ndelegate_to: u26\ndelegate_facts: true")
	check("26", "26")
	run("setup: {}\ndelegate_to: '{{ item }}'\ndelegate_facts: true\nrun_once: true\nloop: [u24,u26]")
	check("24", "26")
	run("gather_facts: {}\ndelegate_to: u24")
	check("24", "24")
	run("set_fact: {myf: '{{ inventory_hostname }}'}\ndelegate_to: u26\ndelegate_facts: true")
	require.Nil(t, e.getHostVar("u24", "myf"))
	require.Equal(t, "u26", e.getHostVar("u26", "myf"))
	run(`set_fact: {owners: "{{ myf | default('-') }} {{ hostvars.u24.myf | default('-') }} {{ hostvars.u26.myf }}"}`)
	require.Equal(t, "- - u26", e.getHostVar("u24", "owners"))
	require.Equal(t, "u26 - u26", e.getHostVar("u26", "owners"))
	run("setup: {}")
	check("24", "26")
	run("action: {module: \"{{ 'setup' }}\"}\ndelegate_to: u24")
	check("24", "24")
	run("setup: {}\ndelegate_to: '{{ inventory_hostname }}'\ndelegate_facts: true")
	check("24", "26")
	run("meta: clear_facts")
	for _, h := range hosts {
		require.NotContains(t, e.hostVariables(&h, nil), "ansible_hostname")
	}
}

type environmentProbe struct{ *modules.BaseModule }

func (p environmentProbe) Execute(_ context.Context, h types.Host, _ map[string]any) (types.TaskResult, error) {
	return types.TaskResult{Success: true, Output: map[string]any{"ansible_facts": map[string]any{"received": h.Environment, "payload": "{{ literal }}"}}}, nil
}

func parseRolePlay(t *testing.T, e *ExecutionEngine, files map[string]string) *types.Play {
	t.Helper()
	dir := t.TempDir()
	for path, src := range files {
		file := filepath.Join(dir, path)
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0755))
		require.NoError(t, os.WriteFile(file, []byte(src), 0600))
	}
	book, err := parser.NewEnhancedParser(e.templateEngine, e.logger).ParsePlaybook(t.Context(), filepath.Join(dir, "play.yml"))
	require.NoError(t, err)
	return &book.Plays[0]
}

func TestRoleEnvironmentAndDelegatedModuleFacts(t *testing.T) {
	e, hosts := roleTestEngine(t)
	require.NoError(t, e.moduleRegistry.(*modules.Registry).Register("env_probe", environmentProbe{modules.NewBaseModule("env_probe")}))
	play := parseRolePlay(t, e, map[string]string{
		"play.yml": `- hosts: all
  gather_facts: false
  environment: {OUTER: play}
  vars: {base: {B: "{{ inventory_hostname }}"}}
  tasks:
    - include_role:
        name: parent
        apply:
          environment: "{{ base }}"
      vars: {color: green}`,
		"roles/parent/meta/main.yml":  "dependencies: [child]",
		"roles/parent/tasks/main.yml": "- debug: {msg: done}",
		"roles/child/tasks/main.yml":  "- include_tasks: nested.yml",
		"roles/child/tasks/nested.yml": `- block:
    - env_probe: {}
      environment: ["{{ data }}", {ITEM: "{{ item }}", INNER: task}]
      loop: "{{ items }}"
      delegate_to: u26
      delegate_facts: true
      register: probe
    - set_fact: {saved: "{{ probe.results[0].ansible_facts.payload }}"}
  environment: {INNER: block, BLOCK: true}`,
	})
	defer e.enterPlay(play)()
	e.setHostVar("u24", "data", map[string]any{"D": "{{ literal }}"})
	e.setHostVar("u24", "items", []any{"{{ item_data }}"})
	require.NoError(t, e.executeTask(t.Context(), &play.Tasks[0], hosts[:1], play.Vars, &types.PlayResult{}))
	require.Equal(t, "{{ literal }}", e.getHostVar("u24", "saved"))
	require.NotContains(t, e.hostVariables(&hosts[0], nil), "received")
	expected := map[string]string{"OUTER": "play", "B": "u24", "D": "{{ literal }}", "ITEM": "{{ item_data }}", "INNER": "task", "BLOCK": "True"}
	require.Equal(t, expected, e.hostVariables(&hosts[1], nil)["received"])
	e.mergeFacts(t.Context(), "u26", map[string]any{"ansible_hostname": "refreshed"})
	require.Contains(t, e.hostVariables(&hosts[1], nil)["ansible_facts"], "received")
}

func TestIndirectParameterPrecedence(t *testing.T) {
	e, hosts := roleTestEngine(t)
	play := parseRolePlay(t, e, map[string]string{
		"play.yml": `- hosts: all
  gather_facts: false
  vars: {color: blue, lab: "{{ color }}"}
  tasks:
    - set_fact: {play_seen: "{{ lab }}"}
    - set_fact: {color: fact}
    - include_tasks: nested.yml
      vars: {color: "{{ shade }}"}
    - include_role: {name: sample}
      vars: {color: "{{ shade }}"}
    - set_fact: {loop_seen: "{{ lab }}"}
      loop: "{{ items }}"
      loop_control: {loop_var: color}`,
		"nested.yml": `- block:
    - set_fact: {include_seen: "{{ lab }}"}
      when: lab == shade`,
		"roles/sample/tasks/main.yml": `- set_fact: {role_seen: "{{ lab }}"}`,
	})

	hosts[0].Vars = map[string]any{"color": "inventory"}
	e.setHostVar("u24", "shade", "{{ literal }}")
	e.setHostVar("u24", "items", []any{"{{ item_data }}"})
	_, err := e.executePlayOn(t.Context(), play, hosts[:1])
	require.NoError(t, err)
	got := e.hostVariables(&hosts[0], play.Vars)
	for key, want := range map[string]string{"play_seen": "blue", "include_seen": "{{ literal }}", "role_seen": "{{ literal }}", "loop_seen": "{{ item_data }}"} {
		if got[key] != want {
			t.Errorf("%s = %v, want %s", key, got[key], want)
		}
	}
}

func TestListedRoleEnvironment(t *testing.T) {
	e, hosts := roleTestEngine(t)
	require.NoError(t, e.moduleRegistry.(*modules.Registry).Register("env_probe", environmentProbe{modules.NewBaseModule("env_probe")}))
	play := parseRolePlay(t, e, map[string]string{
		"play.yml": `- hosts: all
  gather_facts: false
  environment: {A: play}
  roles:
    - role: sample
      environment: "{{ {'B': inventory_hostname} }}"`,
		"roles/sample/tasks/main.yml": `- env_probe: {}`,
	})
	_, err := e.executePlayOn(t.Context(), play, hosts)
	require.NoError(t, err)
	for _, h := range hosts {
		require.Equal(t, map[string]string{"A": "play", "B": h.Name}, e.hostVariables(&h, nil)["received"])
	}
}

func TestPlayAndInventoryViews(t *testing.T) {
	e, hosts := roleTestEngine(t)
	hosts[0].Vars = map[string]any{"x": "inventory"}
	play := parseRolePlay(t, e, map[string]string{"play.yml": `- hosts: all
  gather_facts: false
  vars: {x: play, indirect: "{{ x }}"}
  tasks:
    - set_fact: {own: "{{ indirect }}", outside: "{{ hostvars.u24.x }}"}`})
	_, err := e.executePlay(t.Context(), play)
	require.NoError(t, err)
	require.Equal(t, "play", e.getHostVar("u24", "own"))
	require.Equal(t, "inventory", e.getHostVar("u24", "outside"))
}

func TestSkippedRoleDependencyInclude(t *testing.T) {
	e, _ := roleTestEngine(t)
	play := parseRolePlay(t, e, map[string]string{
		"play.yml": `- hosts: all
  gather_facts: false
  tasks:
    - include_role: {name: parent}
      when: false
    - set_fact: {healthy: true}`,
		"roles/parent/meta/main.yml":  "dependencies: [dep]",
		"roles/parent/tasks/main.yml": "- debug: {msg: parent}",
		"roles/dep/tasks/main.yml":    "- include_tasks: missing.yml",
	})
	_, err := e.executePlay(t.Context(), play)
	require.NoError(t, err)
	require.Equal(t, true, e.getHostVar("u24", "healthy"))
	play.Tasks[0].When = "true"
	_, err = e.executePlay(t.Context(), play)
	require.ErrorContains(t, err, "missing.yml")
}

func TestHealthCheckOwnership(t *testing.T) {
	e, _ := becomeExprEngine(t)
	e.inventoryMgr.(*MockInventoryManager).hosts = []types.Host{{Name: "localhost", Address: "localhost"}}
	dest := filepath.Join(t.TempDir(), "owned")
	play := &types.Play{Hosts: "all", HealthCheck: []types.Task{{Name: "write", Module: "copy", Args: map[string]any{"content": "ok", "dest": dest}}}}
	result, err := e.executePlay(t.Context(), play)
	require.NoError(t, err)
	require.Len(t, result.Hosts, 1)
	require.Len(t, result.Hosts[0].Tasks, 1)
	check := result.Hosts[0].Tasks[0]
	require.True(t, e.ManagedScopes().Keys[check.TaskKey])
	require.Len(t, check.Resources, 1)
	require.Equal(t, dest, check.Resources[0].ID)
}

func TestPlayMagicPrecedence(t *testing.T) {
	e, _ := roleTestEngine(t)
	play := parseRolePlay(t, e, map[string]string{"play.yml": `- hosts: all
  gather_facts: false
  vars: {ansible_play_batch: [wrong], ansible_play_hosts_all: [wrong]}
  tasks:
    - set_fact: {seen: "{{ ansible_play_batch | first }} {{ ansible_play_hosts_all | first }}"}`})
	_, err := e.executePlay(t.Context(), play)
	require.NoError(t, err)
	require.Equal(t, "u24 u24", e.getHostVar("u24", "seen"))
}

func TestStaticDependencyInclude(t *testing.T) {
	for _, tc := range []struct {
		parent, dep string
		wantErr     bool
	}{
		{"true", "false", false}, {"false", "true", false}, {"true", "true", true},
	} {
		e, _ := roleTestEngine(t)
		play := parseRolePlay(t, e, map[string]string{
			"play.yml": `- hosts: all
  gather_facts: false
  roles:
    - role: parent
      when: ` + tc.parent,
			"roles/parent/meta/main.yml":  "dependencies: [dep]",
			"roles/parent/tasks/main.yml": "- set_fact: {ran: true}",
			"roles/dep/tasks/main.yml":    "- include_tasks: missing.yml\n  when: " + tc.dep,
		})
		_, err := e.executePlay(t.Context(), play)
		if tc.wantErr {
			require.ErrorContains(t, err, "missing.yml")
			continue
		}
		require.NoError(t, err)
		require.Equal(t, tc.parent == "true", e.getHostVar("u24", "ran") == true)
	}
}

func TestNestedDependencyEnvironment(t *testing.T) {
	e, hosts := roleTestEngine(t)
	require.NoError(t, e.moduleRegistry.(*modules.Registry).Register("env_probe", environmentProbe{modules.NewBaseModule("env_probe")}))
	play := parseRolePlay(t, e, map[string]string{
		"play.yml": `- hosts: all
  gather_facts: false
  roles:
    - role: grand
      environment: {GRAND: g}`,
		"roles/grand/tasks/main.yml":  "[]",
		"roles/grand/meta/main.yml":   "dependencies: [{role: middle, environment: {MIDDLE: m}}]",
		"roles/middle/tasks/main.yml": "[]",
		"roles/middle/meta/main.yml":  "dependencies: [{role: leaf, environment: {LEAF: l}}]",
		"roles/leaf/tasks/main.yml":   "- env_probe: {}",
	})
	_, err := e.executePlayOn(t.Context(), play, hosts)
	require.NoError(t, err)
	for _, h := range hosts {
		require.Equal(t, map[string]string{"GRAND": "g", "MIDDLE": "m", "LEAF": "l"}, e.hostVariables(&h, nil)["received"])
	}
}

type cachedProbe struct {
	*facts.Gatherer
	cached *cache.SystemFacts
	calls  int
}

func (p *cachedProbe) GatherFacts(ctx context.Context, h types.Host) (*cache.SystemFacts, error) {
	if p.cached == nil {
		return p.Regather(ctx, h, "")
	}
	return p.cached, nil
}

func (p *cachedProbe) Regather(_ context.Context, h types.Host, _ string) (*cache.SystemFacts, error) {
	p.calls++
	p.cached = &cache.SystemFacts{Hostname: h.ConnectionType() + h.Address}
	return p.cached, nil
}

func TestFactsAcrossPlays(t *testing.T) {
	e, hosts := roleTestEngine(t)
	p := &cachedProbe{Gatherer: facts.NewGatherer()}
	e.factsGatherer = p
	for _, tt := range []struct {
		kind, address string
		calls         int
	}{
		{"local", "192.0.2.10", 1}, {"ssh", "192.0.2.10", 2}, {"ssh", "192.0.2.10", 2}, {"ssh", "192.0.2.11", 3},
	} {
		play := &types.Play{Connection: tt.kind, GatherFacts: true, Vars: map[string]any{"ansible_host": tt.address}}
		_, err := e.executePlayOn(t.Context(), play, hosts[:1])
		require.NoError(t, err)
		require.Equal(t, tt.calls, p.calls)
		require.Equal(t, tt.kind+tt.address, e.hostVariables(&hosts[0], nil)["ansible_nodename"])
	}
}
