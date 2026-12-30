package ssh

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestKeyFileInHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	require.NoError(t, os.WriteFile(filepath.Join(home, "app_key"), []byte("not a key"), 0o600))
	host := types.Host{Name: "app", Address: "192.0.2.1", Port: 22, User: "deploy", KeyFile: "~/app_key"}
	_, err := NewClient(host)
	require.ErrorContains(t, err, "unable to parse private key") // so the file was found
	host.KeyFile = "~/missing"
	_, err = NewClient(host)
	require.ErrorContains(t, err, "unable to read private key")
}
