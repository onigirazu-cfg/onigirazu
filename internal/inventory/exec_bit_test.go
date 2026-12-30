//go:build !windows

package inventory

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/internal/parser"
	"github.com/onigirazu-cfg/onigirazu/internal/template"
)

// a plain inventory with the executable bit is read as a file, a broken
// script without a known extension is still an error
func TestExecutableBitOnPlainInventory(t *testing.T) {
	dir := t.TempDir()
	load := func(name, text string) (int, error) {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(text), 0o755))
		p := parser.NewEnhancedParser(template.NewEngine(), &mockLogger{})
		inv, err := NewMultiSourceLoader(p, &mockLogger{}, newMockCache(), 0).LoadFromMultipleSources(t.Context(), []string{path})
		if err != nil {
			return 0, err
		}
		return len(inv.Hosts), nil
	}
	n, err := load("hosts.ini", "[web]\nweb1\nweb2\n")
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	n, err = load("hosts.yml", "all: {hosts: {web1: {}}}\n")
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	_, err = load("script", "echo '{}'\n")
	require.Error(t, err)
}
