package cli

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type metaMap = map[string]any

type metaPlay struct {
	hosts []string
	tasks []metaMap
	vars  metaMap
	rich  bool
}

func generateMetaPlay(seed int64, relation string) metaPlay {
	r := rand.New(rand.NewSource(seed))
	p := metaPlay{vars: metaMap{"color": []string{"blue", "green", "red"}[r.Intn(3)], "serial_number": 1 + r.Intn(1000)}}
	for i := range 2 + r.Intn(3) {
		p.hosts = append(p.hosts, fmt.Sprintf("h%d", i))
	}
	const root = "ROOT/data/{{ inventory_hostname }}/"
	mode := []string{"0600", "0640"}[r.Intn(2)]
	p.tasks = []metaMap{
		{"name": "write", "copy": metaMap{"dest": root + "text", "content": "{{ color }} {{ inventory_hostname }}", "mode": mode}},
		{"name": "render", "template": metaMap{"src": root + "source.j2", "dest": root + "result", "mode": mode}},
		{"name": "directory", "file": metaMap{"path": root + "dir", "state": "directory", "mode": "0750"}},
		{"name": "stamp", "file": metaMap{"path": root + "stamp", "state": "touch", "access_time": "preserve", "modification_time": "preserve"}},
		{"name": "remove", "file": metaMap{"path": root + "old", "state": "absent"}},
		{"name": "line", "lineinfile": metaMap{"path": root + "lines", "line": "color={{ color }}", "create": true}},
	}
	// P9 needs independent file operations. A command need not predict its effects.
	if relation != "P9-check" {
		p.tasks = append(p.tasks, metaMap{"name": "create", "command": metaMap{"cmd": "touch " + root + "marker", "creates": root + "marker"}})
	}
	r.Shuffle(len(p.tasks), func(i, j int) { p.tasks[i], p.tasks[j] = p.tasks[j], p.tasks[i] })
	// P5 cannot split producers from consumers. P8 notifications and register
	// results can legitimately differ after convergence.
	p.rich = relation != "P5-tags" && relation != "P8-idempotent" && relation != "P9-check"
	if p.rich {
		for _, task := range p.tasks {
			if task["name"] == "write" {
				task["notify"] = "announce"
			}
		}
		p.tasks = append(p.tasks,
			metaMap{"name": "remember", "set_fact": metaMap{"label": "{{ color }}-{{ inventory_hostname }}"}},
			metaMap{"name": "report", "debug": metaMap{"msg": "label {{ label }}"}, "register": "reported"},
			metaMap{"name": "verify", "assert": metaMap{"that": []string{"reported.msg == 'label ' ~ label"}}},
			metaMap{"name": "items", "debug": metaMap{"msg": "{{ inventory_hostname }} item {{ item }}"}, "loop": r.Perm(2 + r.Intn(3)), "when": fmt.Sprintf("inventory_hostname != '%s'", p.hosts[r.Intn(len(p.hosts))])},
			metaMap{"name": "recover", "block": []metaMap{{"name": "reject", "assert": metaMap{"that": []string{"false"}}}},
				"rescue": []metaMap{{"name": "recovered", "debug": metaMap{"msg": "rescued {{ label }}"}}},
				"always": []metaMap{{"name": "finish", "debug": metaMap{"msg": "done {{ serial_number }}"}}}},
		)
	}
	for i, task := range p.tasks {
		if i == 0 || i > 1 && r.Intn(2) == 0 {
			task["tags"] = []string{"x"}
		} else if i%2 == 1 {
			task["tags"] = []string{"y"}
		}
	}
	return p
}

func playYAML(t *testing.T, v any, r *rand.Rand) string {
	var node yaml.Node
	require.NoError(t, node.Encode(v))
	var shuffle func(*yaml.Node)
	shuffle = func(n *yaml.Node) {
		for _, c := range n.Content {
			shuffle(c)
		}
		if n.Kind == yaml.MappingNode {
			r.Shuffle(len(n.Content)/2, func(i, j int) {
				for k := range 2 {
					a, b := 2*i+k, 2*j+k
					n.Content[a], n.Content[b] = n.Content[b], n.Content[a]
				}
			})
		}
	}
	if r != nil {
		shuffle(&node)
	}
	data, err := yaml.Marshal(&node)
	require.NoError(t, err)
	return string(data)
}

type metaInput struct {
	files map[string]string
	flags []string
}

func (p metaPlay) input(t *testing.T, seed int64, variant string) metaInput {
	in := metaInput{files: map[string]string{}}
	play := metaMap{"hosts": "all", "gather_facts": false, "tasks": p.tasks, "vars": p.vars}
	if p.rich {
		play["handlers"] = []metaMap{{"name": "announce", "debug": metaMap{"msg": "updated {{ inventory_hostname }}"}}}
	}
	hosts := slices.Clone(p.hosts)
	var shuffle *rand.Rand
	switch variant {
	case "one", "ten":
		in.flags = []string{"-f", map[string]string{"one": "1", "ten": "10"}[variant]}
	case "reorder":
		r := rand.New(rand.NewSource(seed))
		r.Shuffle(len(hosts), func(i, j int) { hosts[i], hosts[j] = hosts[j], hosts[i] })
		if slices.Equal(hosts, p.hosts) {
			slices.Reverse(hosts)
		}
	case "inventory", "reverse_inventory", "sorted", "reverse_sorted", "shuffle":
		play["order"] = variant
	case "keys":
		shuffle = rand.New(rand.NewSource(seed))
	case "block":
		play["tasks"] = []metaMap{{"block": p.tasks}}
	case "import":
		in.files["tasks.yml"] = playYAML(t, p.tasks, nil)
		play["tasks"] = []metaMap{{"import_tasks": "tasks.yml"}}
	case "serial":
		play["serial"] = 1
	case "file", "extra":
		delete(play, "vars")
		if variant == "file" {
			in.files["vars.yml"] = playYAML(t, p.vars, nil)
			play["vars_files"] = []string{"vars.yml"}
		} else {
			data, err := json.Marshal(p.vars)
			require.NoError(t, err)
			in.flags = []string{"-e", string(data)}
		}
	}
	inv := "all:\n  hosts:\n"
	for _, name := range hosts {
		inv += "    " + name + ": {ansible_connection: local}\n"
	}
	in.files["hosts.yml"] = inv
	in.files["site.yml"] = playYAML(t, []metaMap{play}, shuffle)
	return in
}

type metaEvent struct{ name, status, msg string }
type metaTrace map[string][]metaEvent
type metaTree map[string]string

func (p metaPlay) setup(t *testing.T, in metaInput) string {
	root := t.TempDir()
	for name, data := range in.files {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(strings.ReplaceAll(data, "ROOT", root)), 0o600))
	}
	for i, h := range p.hosts {
		dir := filepath.Join(root, "data", h)
		require.NoError(t, os.MkdirAll(dir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "source.j2"), []byte("{{ inventory_hostname }}: {{ color }} {{ serial_number }}\n"), 0o600))
		// Both existing and missing targets exercise changed and ok predictions.
		if i%2 == 0 {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "old"), []byte("old"), 0o600))
		} else {
			require.NoError(t, os.Mkdir(filepath.Join(dir, "dir"), 0o750))
		}
	}
	return root
}

func metaFiles(t *testing.T, root string) metaTree {
	tree := metaTree{}
	dir := filepath.Join(root, "data")
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		var content []byte
		if !d.IsDir() {
			content, err = os.ReadFile(path)
			if err != nil {
				return err
			}
		}
		tree[strings.TrimPrefix(path, dir)] = fmt.Sprintf("%o %q", info.Mode(), content)
		return nil
	})
	require.NoError(t, err)
	return tree
}

func (in metaInput) run(t *testing.T, root string, flags ...string) metaTrace {
	t.Helper()
	args := []string{filepath.Join(root, "site.yml"), "-i", filepath.Join(root, "hosts.yml"), "--state", filepath.Join(root, "state.json")}
	args = append(args, in.flags...)
	res, err := runPlaybook(append(args, flags...))
	require.NoError(t, err)
	require.NotNil(t, res)
	trace := metaTrace{}
	for _, play := range res.Plays {
		for _, host := range play.Hosts {
			for _, task := range host.Tasks {
				e := metaEvent{name: task.TaskName, status: "ok"}
				switch {
				case task.Ignored:
					e.status = "rescued"
				case task.Failed:
					e.status = "failed"
				case task.Skipped:
					e.status = "skipped"
				case task.Changed:
					e.status = "changed"
				}
				if task.Module == "debug" {
					e.msg = fmt.Sprint(task.Output["msg"])
				}
				trace[host.Host] = append(trace[host.Host], e)
				if e.status == "failed" {
					t.Fatalf("%s %s failed: %s", host.Host, e.name, task.Error)
				}
			}
		}
	}
	return trace
}

func compareMetaTrace(t *testing.T, want, got metaTrace) {
	t.Helper()
	keys := maps.Clone(want)
	maps.Copy(keys, got)
	for _, h := range slices.Sorted(maps.Keys(keys)) {
		a, b := want[h], got[h]
		for i := range max(len(a), len(b)) {
			if i >= len(a) {
				t.Fatalf("%s extra task %d: %+v", h, i, b[i])
			}
			if i >= len(b) {
				t.Fatalf("%s missing task %d: %+v", h, i, a[i])
			}
			if a[i] != b[i] {
				t.Fatalf("%s task %d: %+v != %+v", h, i, a[i], b[i])
			}
		}
	}
}

func compareMetaFiles(t *testing.T, want, got metaTree) {
	t.Helper()
	keys := maps.Clone(want)
	maps.Copy(keys, got)
	for _, path := range slices.Sorted(maps.Keys(keys)) {
		if want[path] != got[path] {
			t.Fatalf("%s: %s != %s", path, want[path], got[path])
		}
	}
}

func (p metaPlay) check(t *testing.T, seed int64, relation, variant string) {
	base := ""
	if relation == "P1-forks" {
		base = "one"
	}
	a, b := p.input(t, seed, base), p.input(t, seed, variant)
	t.Logf("seed=%d %s %s\noriginal: %s %q\nrewrite: %s %q", seed, relation, variant, a.files, a.flags, b.files, b.flags)
	root := p.setup(t, a)
	if relation == "P9-check" {
		before := metaFiles(t, root)
		predicted := a.run(t, root, "--check")
		compareMetaFiles(t, before, metaFiles(t, root))
		if p.rich {
			for _, h := range p.hosts {
				if len(predicted[h]) == 0 {
					t.Fatalf("%s: no check results", h)
				}
			}
			return
		}
		actual := a.run(t, root)
		for _, h := range p.hosts {
			if len(actual[h]) != len(p.tasks) {
				t.Fatalf("%s: got %d results for %d tasks", h, len(actual[h]), len(p.tasks))
			}
			for _, e := range actual[h] {
				if e.status != "changed" && e.status != "ok" {
					t.Fatalf("%s %s: %s", h, e.name, e.status)
				}
			}
		}
		compareMetaTrace(t, actual, predicted)
		return
	}
	want := a.run(t, root)
	for _, h := range p.hosts {
		if len(want[h]) < len(p.tasks) {
			t.Fatalf("%s: only %d results for %d tasks", h, len(want[h]), len(p.tasks))
		}
	}
	tree := metaFiles(t, root)
	if relation == "P8-idempotent" {
		for _, events := range want {
			for i := range events {
				events[i].status = "ok"
			}
		}
		compareMetaTrace(t, want, a.run(t, root))
		compareMetaFiles(t, tree, metaFiles(t, root))
		return
	}
	other := p.setup(t, b)
	switch relation {
	case "P5-tags":
		tagged := map[string]bool{}
		for _, task := range p.tasks {
			tags, _ := task["tags"].([]string)
			tagged[task["name"].(string)] = slices.Contains(tags, "x")
		}
		for h, events := range want {
			seen := map[string]bool{}
			for _, e := range events {
				if _, exists := tagged[e.name]; !exists || seen[e.name] || e.status == "skipped" {
					t.Fatalf("%s: expected one execution per task, got %+v (already seen: %t)", h, e, seen[e.name])
				}
				seen[e.name] = true
			}
		}
		for _, flag := range []string{"--tags", "--skip-tags"} {
			subset := metaTrace{}
			for h, events := range want {
				for _, e := range events {
					if tagged[e.name] == (flag == "--tags") {
						subset[h] = append(subset[h], e)
					}
				}
			}
			compareMetaTrace(t, subset, b.run(t, other, flag, "x"))
		}
	case "P6-limit":
		for _, h := range p.hosts {
			compareMetaTrace(t, metaTrace{h: want[h]}, b.run(t, other, "--limit", h))
		}
	default:
		compareMetaTrace(t, want, b.run(t, other))
	}
	compareMetaFiles(t, tree, metaFiles(t, other))
}

// apply initializes the global SSH pool, so runPlaybook calls stay sequential.
func TestMetamorphicPlaybook(t *testing.T) {
	count := 10
	if raw := os.Getenv("ONIGIRAZU_META_SEEDS"); raw != "" {
		n, err := strconv.Atoi(raw)
		require.NoError(t, err)
		require.Positive(t, n)
		count = n
	}
	for i := range count {
		seed := int64(1000 + i)
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			for _, tc := range []struct {
				name     string
				variants []string
			}{
				{"P1-forks", []string{"ten"}},
				{"P2-order", []string{"reorder", "inventory", "reverse_inventory", "sorted", "reverse_sorted", "shuffle"}},
				{"P3-keys", []string{"keys"}},
				{"P4-wrap", []string{"block", "import"}},
				{"P5-tags", []string{"--tags x + --skip-tags x"}},
				{"P6-limit", []string{"--limit per host"}},
				{"P7-serial", []string{"serial"}},
				{"P8-idempotent", []string{"repeat"}},
				{"P9-check", []string{"--check full", "--check then apply"}},
				{"P10-vars", []string{"file", "extra"}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					for _, v := range tc.variants {
						generator := tc.name
						if v == "--check full" {
							generator = "full"
						}
						p := generateMetaPlay(seed, generator)
						if len(tc.variants) == 1 {
							p.check(t, seed, tc.name, v)
						} else {
							t.Run(v, func(t *testing.T) { p.check(t, seed, tc.name, v) })
						}
					}
				})
			}
		})
	}
}
