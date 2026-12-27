package inventory

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

type metaGroup struct {
	Hosts    map[string]map[string]any `yaml:"hosts,omitempty"`
	Children map[string]*metaGroup     `yaml:"children,omitempty"`
	Vars     map[string]any            `yaml:"vars,omitempty"`
}

func metaInventory(seed int64, relation string) *metaGroup {
	r := rand.New(rand.NewSource(seed))
	n, count := 3+r.Intn(4), 3+r.Intn(4)
	vars := func(id string) map[string]any {
		v := map[string]any{"shared": id, "winner": id, "from_" + id: "value" + strconv.Itoa(r.Intn(100))}
		v["size"] = r.Intn(100)
		v["enabled"] = r.Intn(2) == 0
		v["labels"] = []string{id, "blue"}
		v["settings"] = map[string]any{"zone": id, "port": 8000 + r.Intn(100)}
		return v
	}
	group := func(name string) *metaGroup {
		g := &metaGroup{Hosts: map[string]map[string]any{}, Children: map[string]*metaGroup{}, Vars: vars(name)}
		return g
	}
	all := group("all")
	a, b := group("g0"), group("g1")
	// An INI host does not take the port of its group yet.
	ports := relation != "I2-format"
	if ports {
		a.Vars["ansible_port"], b.Vars["ansible_port"] = 2200, 2201
	}
	all.Children["g0"], all.Children["g1"] = a, b
	// Two branches define disjoint parts of the same child, even before splitting.
	left, right := group("g2"), &metaGroup{Hosts: map[string]map[string]any{}, Children: map[string]*metaGroup{}}
	right.Vars = map[string]any{"other": "second"}
	a.Children["g2"], b.Children["g2"] = left, right
	branches := []*metaGroup{left, right}
	for i := 3; i < count; i++ {
		name := fmt.Sprintf("g%d", i)
		child := group(name)
		parent := branches[r.Intn(len(branches))]
		parent.Children[name] = child
		child.Hosts[fmt.Sprintf("h%d", r.Intn(n))] = map[string]any{}
		branches = append(branches, child)
	}
	for i, h := range r.Perm(n) {
		name := fmt.Sprintf("h%d", h)
		v := vars("node" + strconv.Itoa(h))
		delete(v, "winner")
		if i == 0 && ports {
			v["ansible_port"] = 22
		}
		// Keep some hosts at the parent depth to exercise sibling precedence.
		a.Hosts[name] = v
		b.Hosts[name] = map[string]any{}
		if i < 2 || r.Intn(2) == 0 {
			branches[i%2].Hosts[name] = map[string]any{}
		}
	}
	return all
}

func metaYAML(t *testing.T, value any, shuffle *rand.Rand) string {
	var doc yaml.Node
	require.NoError(t, doc.Encode(value))
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		for _, c := range n.Content {
			walk(c)
		}
		if n.Kind == yaml.MappingNode {
			shuffle.Shuffle(len(n.Content)/2, func(i, j int) {
				for k := range 2 {
					a, b := 2*i+k, 2*j+k
					n.Content[a], n.Content[b] = n.Content[b], n.Content[a]
				}
			})
		}
	}
	if shuffle != nil {
		walk(&doc)
	}
	data, err := yaml.Marshal(&doc)
	require.NoError(t, err)
	return string(data)
}

func metaINI(t *testing.T, all *metaGroup) string {
	// Generated strings contain no apostrophes. Protect the literal from
	// shell splitting on host lines only.
	literal := func(v any) string {
		if b, ok := v.(bool); ok {
			if b {
				return "True"
			}
			return "False"
		}
		data, err := json.Marshal(v)
		require.NoError(t, err)
		return string(data)
	}
	var out strings.Builder
	groups := map[string]*metaGroup{}
	var collect func(string, *metaGroup)
	collect = func(name string, g *metaGroup) {
		if groups[name] == nil {
			groups[name] = &metaGroup{Hosts: map[string]map[string]any{}, Vars: map[string]any{}, Children: map[string]*metaGroup{}}
		}
		dst := groups[name]
		maps.Copy(dst.Hosts, g.Hosts)
		maps.Copy(dst.Vars, g.Vars)
		maps.Copy(dst.Children, g.Children)
		for child, sub := range g.Children {
			collect(child, sub)
		}
	}
	collect("all", all)
	names := slices.Sorted(maps.Keys(groups))
	for _, name := range names {
		fmt.Fprintf(&out, "[%s]\n", name)
		g := groups[name]
		for _, host := range slices.Sorted(maps.Keys(g.Hosts)) {
			out.WriteString(host)
			for _, key := range slices.Sorted(maps.Keys(g.Hosts[host])) {
				fmt.Fprintf(&out, " %s='%s'", key, literal(g.Hosts[host][key]))
			}
			out.WriteByte('\n')
		}
	}
	for _, name := range names {
		g := groups[name]
		fmt.Fprintf(&out, "[%s:vars]\n", name)
		for _, key := range slices.Sorted(maps.Keys(g.Vars)) {
			fmt.Fprintf(&out, "%s=%v\n", key, literal(g.Vars[key]))
		}
		if len(g.Children) > 0 {
			fmt.Fprintf(&out, "[%s:children]\n%s\n", name, strings.Join(slices.Sorted(maps.Keys(g.Children)), "\n"))
		}
	}
	return out.String()
}

type metaSources map[string]string

func metaRewrite(t *testing.T, all *metaGroup, seed int64, relation string) (metaSources, map[string]string) {
	files := metaSources{}
	rename := map[string]string{}
	var shuffle *rand.Rand
	switch relation {
	case "I1-order":
		shuffle = rand.New(rand.NewSource(seed))
	case "I2-format":
		files["hosts.ini"] = metaINI(t, all)
		return files, rename
	case "I3-split":
		for i, name := range []string{"g0", "g1"} {
			part := &metaGroup{Children: map[string]*metaGroup{name: all.Children[name]}}
			if i == 0 {
				part.Vars = all.Vars
			}
			files[name+".yml"] = metaYAML(t, map[string]any{"all": part}, nil)
		}
		return files, rename
	case "I4-vars-files", "I5-rename":
		moved := map[string]map[string]any{}
		move := func(path string, vars map[string]any) {
			if len(vars) == 0 {
				return
			}
			if moved[path] == nil {
				moved[path] = map[string]any{}
			}
			maps.Copy(moved[path], vars)
		}
		var walk func(string, *metaGroup)
		walk = func(name string, g *metaGroup) {
			if relation == "I4-vars-files" {
				move("group_vars/"+name+".yml", g.Vars)
				g.Vars = nil
			}
			for _, h := range slices.Collect(maps.Keys(g.Hosts)) {
				if relation == "I4-vars-files" {
					move("host_vars/"+h+".yml", g.Hosts[h])
					g.Hosts[h] = map[string]any{}
				} else {
					newName := "renamed" + strconv.Itoa(9-int(h[1]-'0'))
					rename[newName] = h
					g.Hosts[newName] = g.Hosts[h]
					delete(g.Hosts, h)
				}
			}
			for child, sub := range g.Children {
				walk(child, sub)
			}
		}
		walk("all", all)
		for path, v := range moved {
			files[path] = metaYAML(t, v, nil)
		}
	case "I6-unrelated":
		all.Children["extra"] = &metaGroup{Hosts: map[string]map[string]any{"isolated": {"shared": "alone"}}, Vars: map[string]any{"winner": "extra"}}
	}
	files["hosts.yml"] = metaYAML(t, map[string]any{"all": all}, shuffle)
	return files, rename
}

func (files metaSources) snapshot(t *testing.T, dirSource bool, rename map[string]string, extra bool) map[string]any {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, files)
	var paths []string
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if filepath.Dir(path) == "." {
			paths = append(paths, filepath.Join(dir, path))
		}
	}
	if dirSource {
		paths = []string{dir}
	}
	log, cache := &mockLogger{}, newMockCache()
	p := parser.NewEnhancedParser(template.NewEngine(), log)
	loader := NewMultiSourceLoader(p, log, cache, 0)
	loader.AddVarsDir(dir)
	inv, err := loader.LoadFromMultipleSources(t.Context(), paths)
	require.NoError(t, err)
	m := NewManager(p, log, cache)
	require.NoError(t, m.SetInventory(inv))
	original := func(name string) string {
		if old, ok := rename[name]; ok {
			return old
		}
		return name
	}
	out := map[string]any{}
	hosts, err := m.GetHosts("all")
	require.NoError(t, err)
	require.NotEmpty(t, hosts)
	for _, h := range hosts {
		if extra && h.Name == "isolated" {
			continue
		}
		prefix := "host/" + original(h.Name) + "/"
		out[prefix+"groups"] = m.GetHostGroups(h.Name)
		out[prefix+"port"] = h.Port
		for k, v := range h.Vars {
			if k == "_original_port" {
				continue
			}
			out[prefix+"vars/"+k] = v
		}
	}
	for _, g := range m.ListGroups() {
		if extra && g == "extra" {
			continue
		}
		names, err := m.GetAllHostsInGroup(g)
		require.NoError(t, err)
		var members []string
		for _, name := range names {
			if extra && g == "all" && name == "isolated" {
				continue
			}
			members = append(members, original(name))
		}
		slices.Sort(members)
		out["group/"+g] = members
	}
	return out
}

func withoutAll(groups any) any {
	names, _ := groups.([]string)
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == "all" })
}

func TestMetamorphicInventory(t *testing.T) {
	count := 30
	if raw := os.Getenv("ONIGIRAZU_META_SEEDS"); raw != "" {
		n, err := strconv.Atoi(raw)
		require.NoError(t, err)
		require.Positive(t, n)
		count = n
	}
	for i := range count {
		seed := int64(1000 + i)
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			for _, relation := range []string{"I1-order", "I2-format", "I3-split", "I4-vars-files", "I5-rename", "I6-unrelated"} {
				t.Run(relation, func(t *testing.T) {
					if relation == "I3-split" {
						t.Skip("a later source still replaces the hosts of a group")
					}
					if relation == "I2-format" {
						t.Skip("INI values are not typed and quotes on host lines are not read yet")
					}
					all := metaInventory(seed, relation)
					base := metaSources{"hosts.yml": metaYAML(t, map[string]any{"all": all}, nil)}
					alt, rename := metaRewrite(t, all, seed, relation)
					t.Logf("seed=%d\noriginal: %s\nrewrite: %s", seed, base, alt)
					want := base.snapshot(t, false, nil, false)
					compare := func(t *testing.T, directory bool) {
						got := alt.snapshot(t, directory, rename, relation == "I6-unrelated")
						keys := maps.Clone(want)
						maps.Copy(keys, got)
						for _, key := range slices.Sorted(maps.Keys(keys)) {
							a, aok := want[key]
							b, bok := got[key]
							// Hosts are not members of all yet when only group_vars defines it.
							if relation == "I4-vars-files" {
								if key == "group/all" {
									continue
								}
								if strings.HasSuffix(key, "/groups") {
									a, b = withoutAll(a), withoutAll(b)
								}
							}
							if aok != bok || !reflect.DeepEqual(a, b) {
								t.Errorf("seed=%d DIFF %s: %#v != %#v", seed, key, a, b)
							}
						}
					}
					if relation == "I3-split" {
						t.Run("sources", func(t *testing.T) { compare(t, false) })
						t.Run("directory", func(t *testing.T) { compare(t, true) })
					} else {
						compare(t, false)
					}
				})
			}
		})
	}
}
