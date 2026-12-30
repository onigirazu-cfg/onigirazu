package modules

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func TestInstallScriptForeignGroup(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	const login = 65534
	dir := t.TempDir()
	dest := filepath.Join(dir, "f")
	require.NoError(t, os.WriteFile(dest, []byte("old"), 0o640))
	require.NoError(t, os.Chmod(filepath.Dir(dir), 0o755)) // the login must get in
	require.NoError(t, os.Chown(dir, login, login))
	require.NoError(t, os.Chown(dest, login, 0))
	cmd := exec.Command("sh", "-c", inlineInstallScript(filepath.Join(dir, "tmp"), dest, "-o nobody -g root ", []byte("new"), 0o640))
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: login, Gid: login}}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	got, _ := os.ReadFile(dest)
	require.Equal(t, "new", string(got))
}

// The remote path of copy: without mode a file keeps its own.
func TestCopyKeepsMode(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "f")
	require.NoError(t, os.WriteFile(dest, []byte("old"), 0o600))
	host := types.Host{Name: "localhost", Address: "127.0.0.1", Vars: map[string]any{"onigirazu_connection": "local"}}
	for mode, want := range map[string]os.FileMode{"": 0o600, "0640": 0o640} {
		require.NoError(t, os.Chmod(dest, 0o600))
		_, err := (&CopyModule{}).executeRemote(t.Context(), host, map[string]any{}, dest, []byte("new"+mode), false, true, false, mode, "", "x"+mode, types.TaskResult{Output: map[string]any{}})
		require.NoError(t, err)
		st, _ := os.Stat(dest)
		require.Equal(t, want, st.Mode().Perm())
	}
}
