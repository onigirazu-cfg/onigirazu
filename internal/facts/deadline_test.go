package facts

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/cache"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestGatherStopsAtDeadline(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "slow.fact"), []byte("#!/bin/sh\nsleep 5\necho '{}'\n"), 0o700); err != nil { // #nosec G306 -- a fact script is executable
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	start := time.Now()
	host := types.Host{Name: "localhost", Vars: map[string]any{"ansible_connection": "local"}}
	_, err := NewGathererWithCache(cache.NewFactsCache(time.Minute)).Regather(ctx, host, dir)
	if err == nil || time.Since(start) > 4*time.Second {
		t.Errorf("got %v after %s", err, time.Since(start))
	}
}
