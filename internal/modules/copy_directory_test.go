package modules

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestCopyIntoADirectoryClaimsTheFile(t *testing.T) {
	host := types.Host{Name: "h", Vars: map[string]any{"ansible_connection": "local"}}
	for _, module := range []string{"copy", "template"} {
		for _, form := range []string{"/", "", "link"} {
			t.Run(module+form, func(t *testing.T) {
				dir := t.TempDir()
				src, dest := filepath.Join(dir, "a.conf"), filepath.Join(dir, "d")
				require.NoError(t, os.WriteFile(src, []byte("new"), 0o600))
				require.NoError(t, os.Mkdir(dest, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(dest, "a.conf"), []byte("old"), 0o600))
				if form == "link" {
					require.NoError(t, os.Symlink(dest, filepath.Join(dir, "l")))
					dest = filepath.Join(dir, "l")
				} else {
					dest += form
				}
				r, err := NewRegistry().ExecuteTask(t.Context(), &types.Task{Name: "c", Module: module,
					Args: map[string]any{"src": src, "dest": dest}}, host, nil)
				require.NoError(t, err)
				require.Len(t, r.Resources, 1)
				assert.Equal(t, filepath.Join(dest, "a.conf"), r.Resources[0].ID)
				assert.Equal(t, "old", r.Before["content"])
				got, err := os.ReadFile(filepath.Join(dir, "d", "a.conf"))
				require.NoError(t, err)
				assert.Equal(t, "new", string(got))
			})
		}
	}
}
