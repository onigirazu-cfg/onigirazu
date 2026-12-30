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
	args := map[string]any{"_before": map[string]any{"path": dest}, "group": "root"}
	for _, asked := range []bool{true, false} { // the group of the task must be set
		tmp := filepath.Join(dir, "tmp")
		cmd := exec.Command("sh", "-c", inlineInstallScript(tmp, installScript(args, tmp, dest, remoteFile{Exists: true, Owner: "nobody", Group: "root"}, 0o2750), []byte("new")))
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: login, Gid: login}}
		out, err := cmd.CombinedOutput()
		require.Equal(t, asked, err != nil, string(out))
		if got, _ := os.ReadFile(dest); asked {
			require.Equal(t, "old", string(got), "a refusal leaves the file as it was")
		}
		delete(args, "group")
	}
	got, _ := os.ReadFile(dest)
	require.Equal(t, "new", string(got))
	st, _ := os.Stat(dest)
	require.Equal(t, 0o750|os.ModeSetgid, st.Mode())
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
	// written over a link the file has the mode of the target, not 0777
	link := dest + "-link"
	require.NoError(t, os.Symlink(dest, link))
	require.NoError(t, os.Chmod(dest, 0o600))
	_, err := (&CopyModule{}).executeRemote(t.Context(), host, map[string]any{}, link, []byte("newer"), false, true, false, "", "", "y", types.TaskResult{Output: map[string]any{}})
	require.NoError(t, err)
	st, _ := os.Stat(link)
	require.Equal(t, os.FileMode(0o600), st.Mode().Perm())
}
