package engine

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/internal/cache"
	"github.com/onigirazu-cfg/onigirazu/internal/inventory"
	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/internal/parser"
)

// host_vars must not stay in the cached output of an inventory script.
func TestHostVarsOutOfDynamicCache(t *testing.T) {
	dir := t.TempDir()
	script, vars := filepath.Join(dir, "inv.sh"), filepath.Join(dir, "host_vars", "app.yml")
	require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\necho '{\"web\":{\"hosts\":[\"app\"]},\"_meta\":{\"hostvars\":{\"app\":{\"ansible_password\":\"original\",\"tier\":\"original\"}}}}'\n"), 0o700)) // #nosec G306
	require.NoError(t, os.MkdirAll(filepath.Dir(vars), 0o700))
	require.NoError(t, os.WriteFile(vars, []byte("ansible_password: override\ntier: override\n"), 0o600))
	extra := filepath.Join(dir, "extra.json")
	require.NoError(t, os.WriteFile(extra, []byte(`{"hosts":[{"name":"app","vars":{"color":"blue"}}]}`), 0o600))
	log, c := logger.New(false), cache.NewManager(time.Minute)
	for _, want := range []string{"override", "original"} {
		p := parser.NewEnhancedParser(nil, log)
		inv, err := inventory.NewMultiSourceLoader(p, log, c, time.Minute).LoadFromMultipleSources(t.Context(), []string{script, extra})
		require.NoError(t, err)
		m := inventory.NewManager(p, log, nil)
		require.NoError(t, m.SetInventory(inv))
		hosts, err := m.GetHosts("web")
		require.NoError(t, err)
		require.Len(t, hosts, 1)
		e, _, _, _, _, _ := createTestEngine()
		got, err := e.resolveConnection(t.Context(), hosts[0], nil)
		require.NoError(t, err)
		require.Equal(t, []any{want, want, "blue"}, []any{got.Password, hosts[0].Vars["tier"], hosts[0].Vars["color"]})
		_ = os.Remove(vars)
	}
}
