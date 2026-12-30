package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
	"github.com/stretchr/testify/require"
)

// TestInventoryLikeAnsible compares inventories and host patterns with what ansible-core makes of
// them. compat/inventory/run.sh writes the cases and runs it.
func TestInventoryLikeAnsible(t *testing.T) {
	path := os.Getenv("ONIGIRAZU_INVENTORY_CASES")
	if path == "" {
		t.Skip("run compat/inventory/run.sh")
	}
	data, err := os.ReadFile(path) // #nosec G304 G703 -- a test file given by the script
	require.NoError(t, err)
	var cases []struct {
		Files    [][2]string
		Sources  []string
		Want     map[string]map[string]any
		Hosts    map[string][]string
		Patterns map[string][]string
	}
	require.NoError(t, json.Unmarshal(data, &cases))
	require.NotEmpty(t, cases)
	log := logger.New(false)
	e, _, _, _, _, _ := createTestEngine()
	e.templateEngine = template.NewEngine()
	wrong := 0
	for i, c := range cases {
		dir := t.TempDir()
		var paths []string
		for _, f := range c.Files {
			p := filepath.Join(dir, f[0])
			require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
			require.NoError(t, os.WriteFile(p, []byte(f[1]), 0o600))
		}
		for _, name := range c.Sources {
			paths = append(paths, filepath.Join(dir, name))
		}
		var diffs []string
		differ := func(format string, args ...any) { diffs = append(diffs, fmt.Sprintf(format, args...)) }
		p := parser.NewEnhancedParser(nil, log)
		loader := inventory.NewMultiSourceLoader(p, log, nil, 0)
		loader.AddVarsDir(filepath.Join(dir, "play"))
		inv, err := loader.LoadFromMultipleSources(t.Context(), paths)
		require.NoError(t, err, "case %d: %q", i, c.Files)
		m := inventory.NewManager(p, log, nil)
		require.NoError(t, m.SetInventory(inv), "case %d: %q", i, c.Files)
		for _, group := range []string{"all", "ungrouped", "site", "web", "db", "edge"} {
			hosts, err := m.GetHosts(group)
			require.NoError(t, err, "case %d: group %s", i, group)
			names := []string{}
			for _, listed := range hosts {
				names = append(names, listed.Name)
				if c.Want[listed.Name] == nil {
					differ("%s in %s is not a host in Ansible", listed.Name, group)
					continue
				}
				h, err := e.resolveConnection(t.Context(), listed, nil)
				require.NoError(t, err, "case %d: %q", i, c.Files)
				port := fmt.Sprint(h.Port)
				if h.Port == 22 {
					port = ""
				}
				got := map[string]any{"address": h.Address, "port": port, "user": h.User, "password": h.Password,
					"key": h.KeyFile, "become": h.BecomePassword, "tier": "", "value": "unset"}
				for _, name := range []string{"tier", "value"} {
					if v, ok := listed.Vars[name]; ok {
						got[name] = v
					}
				}
				for name, have := range got {
					want := c.Want[h.Name][name]
					if name == "address" && want == "" {
						want = h.Name
					}
					haveText, err := json.Marshal(have)
					require.NoError(t, err)
					wantText, err := json.Marshal(want)
					require.NoError(t, err)
					if string(haveText) != string(wantText) {
						differ("%s in %s: %s is %s, Ansible has %s", h.Name, group, name, haveText, wantText)
					}
				}
			}
			slices.Sort(names) // the order is a known difference, see compat/README.md
			if !slices.Equal(names, c.Hosts[group]) {
				differ("hosts of %s: %v, Ansible has %v", group, names, c.Hosts[group])
			}
		}
		for pattern, want := range c.Patterns {
			hosts, err := m.GetHosts(pattern)
			if err != nil {
				differ("pattern %q: %v", pattern, err)
				continue
			}
			var names []string
			for _, h := range hosts {
				names = append(names, h.Name)
			}
			slices.Sort(names)
			if !slices.Equal(names, want) {
				differ("pattern %q: %v, Ansible has %v", pattern, names, want)
			}
		}
		if len(diffs) > 0 {
			if wrong++; wrong <= 5 {
				t.Errorf("case %d:\n%s\n%s", i, c.Files, diffs)
			}
		}
	}
	t.Logf("%d of %d inventories agree", len(cases)-wrong, len(cases))
}
