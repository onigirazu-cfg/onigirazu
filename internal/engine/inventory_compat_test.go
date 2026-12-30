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

// TestInventoryLikeAnsible compares inventories with what ansible-core makes of
// them. compat/inventory/run.sh writes the cases and runs it.
func TestInventoryLikeAnsible(t *testing.T) {
	path := os.Getenv("ONIGIRAZU_INVENTORY_CASES")
	if path == "" {
		t.Skip("run compat/inventory/run.sh")
	}
	data, err := os.ReadFile(path) // #nosec G304 G703 -- a test file given by the script
	require.NoError(t, err)
	var cases []struct {
		Files [][2]string
		Want  map[string]map[string]any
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
			require.NoError(t, os.WriteFile(p, []byte(f[1]), 0o600))
			paths = append(paths, p)
		}
		var diffs []string
		differ := func(format string, args ...any) { diffs = append(diffs, fmt.Sprintf(format, args...)) }
		p := parser.NewEnhancedParser(nil, log)
		inv, err := inventory.NewMultiSourceLoader(p, log, nil, 0).LoadFromMultipleSources(t.Context(), paths)
		require.NoError(t, err, "case %d: %q", i, c.Files)
		m := inventory.NewManager(p, log, nil)
		require.NoError(t, m.SetInventory(inv), "case %d: %q", i, c.Files)
		for _, group := range []string{"all", "web", "db", "edge"} {
			hosts, _ := m.GetHosts(group) // an error means no such group
			seen := make(map[string]bool)
			for _, listed := range hosts {
				seen[listed.Name] = true
				h, err := e.resolveConnection(t.Context(), listed, nil)
				require.NoError(t, err, "case %d: %q", i, c.Files)
				port := fmt.Sprint(h.Port)
				if h.Port == 22 {
					port = ""
				}
				vars, ok := m.AnsibleHostVars(h.Name)
				require.True(t, ok, h.Name)
				got := map[string]any{"address": h.Address, "port": port, "user": h.User, "password": h.Password,
					"key": h.KeyFile, "become": h.BecomePassword, "tier": "", "value": "unset"}
				for _, name := range []string{"tier", "value"} {
					if v, ok := vars[name]; ok {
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
			for name, want := range c.Want {
				groups, _ := want["groups"].([]any)
				if member := group == "all" || slices.Contains(groups, any(group)); member != seen[name] {
					differ("%s in %s: %v, Ansible has %v", name, group, seen[name], member)
				}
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
