package ssh

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// A login that cannot keep the group of its file still writes it, but not
// when the group was asked for.
func TestPythonServerForeignGroup(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil || os.Getuid() != 0 {
		t.Skip("needs root and python3")
	}
	const login = 65534
	home := t.TempDir()
	p := filepath.Join(home, "f")
	require.NoError(t, os.WriteFile(p, []byte("old\n"), 0o640))
	require.NoError(t, os.Chmod(filepath.Dir(home), 0o755)) // the login must get in
	require.NoError(t, os.Chown(home, login, login))
	require.NoError(t, os.Chown(p, login, 0))
	cmd := exec.Command("sh", "-c", shellScript)
	cmd.Dir = home
	cmd.Env = append(cmd.Environ(), "HOME="+home)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: login, Gid: login}}
	stdin, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	require.NoError(t, cmd.Start())
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	s := &remoteShell{stdin: stdin, stdout: bufio.NewReader(out)}
	ready, _ := s.stdout.ReadString('\n')
	require.Contains(t, ready, " W")
	for _, tt := range []struct {
		head, content string
		rc            int
		gid           uint32
	}{{"- - 0", "old\n", 1, 0}, {"- - -", "new\n", 0, login}} {
		_, e, rc, err := s.request("W", tt.head+"\n"+p+"\nnew\n")
		require.NoError(t, err)
		require.Equal(t, tt.rc, rc, string(e))
		b, _ := os.ReadFile(p)
		require.Equal(t, tt.content, string(b))
		st, _ := os.Stat(p)
		require.Equal(t, os.FileMode(0o640), st.Mode().Perm())
		require.Equal(t, tt.gid, st.Sys().(*syscall.Stat_t).Gid)
	}
}
