package modules

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestLocalFilesGetTheSpecialModeBits(t *testing.T) {
	const special = os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky
	host := types.Host{Name: "h", Vars: map[string]any{"ansible_connection": "local"}}
	for _, module := range []string{"copy", "template"} {
		for _, existing := range []string{"", "old", "new"} {
			for mode, want := range map[string]os.FileMode{"4755": 0o755 | os.ModeSetuid, "0664": 0o664} {
				t.Run(module+" over "+existing+" "+mode, func(t *testing.T) {
					dest := filepath.Join(t.TempDir(), "f")
					if existing != "" {
						require.NoError(t, os.WriteFile(dest, []byte(existing), 0o600))
					}
					for _, changed := range []bool{true, false} {
						r, err := NewRegistry().ExecuteTask(t.Context(), &types.Task{Name: "c", Module: module,
							Args: map[string]any{"content": "new", "dest": dest, "mode": mode}}, host, nil)
						require.NoError(t, err)
						assert.Equal(t, changed, r.Changed)
						info, err := os.Stat(dest)
						require.NoError(t, err)
						assert.Equal(t, want, info.Mode()&special)
					}
				})
			}
		}
	}
}

func TestANewOwnerKeepsTheSpecialModeBits(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	host := types.Host{Name: "h", Vars: map[string]any{"ansible_connection": "local"}}
	src := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(src, "a"), []byte("new"), 0o600))
	for module, args := range map[string]map[string]any{
		"copy": {"content": "new"}, "template": {"content": "new"}, "file": {"state": "file"},
		"assemble": {"src": src, "remote_src": true},
	} {
		t.Run(module, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "f")
			require.NoError(t, os.WriteFile(dest, []byte("new"), 0o600))
			args["dest"], args["mode"], args["owner"] = dest, "4755", "65534"
			for _, changed := range []bool{true, false} {
				r, err := NewRegistry().ExecuteTask(t.Context(), &types.Task{Name: "c", Module: module, Args: args}, host, nil)
				require.NoError(t, err)
				require.Empty(t, r.Error)
				assert.Equal(t, changed, r.Changed)
				info, err := os.Stat(dest)
				require.NoError(t, err)
				assert.Equal(t, 0o755|os.ModeSetuid, info.Mode())
			}
		})
	}
}

func TestAssembleRefusesAModeThatIsNotOctal(t *testing.T) {
	host := types.Host{Name: "h", Vars: map[string]any{"ansible_connection": "local"}}
	src, dest := t.TempDir(), filepath.Join(t.TempDir(), "f")
	require.NoError(t, os.WriteFile(filepath.Join(src, "a"), []byte("new"), 0o600))
	require.NoError(t, os.WriteFile(dest, []byte("new\n"), 0o600))
	for mode, want := range map[any]os.FileMode{"0648": 0o600, "": 0o600, "0o640": 0o640, 0o644: 0o644} {
		r, _ := NewRegistry().ExecuteTask(t.Context(), &types.Task{Name: "c", Module: "assemble",
			Args: map[string]any{"src": src, "remote_src": true, "dest": dest, "mode": mode}}, host, nil)
		assert.Equal(t, mode == "0648", r.Failed, mode)
		info, err := os.Stat(dest)
		require.NoError(t, err)
		assert.Equal(t, want, info.Mode(), mode)
		require.NoError(t, os.Chmod(dest, 0o600))
	}
}
