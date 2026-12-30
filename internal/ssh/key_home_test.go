package ssh

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestProxyCommandRefusesShellCode(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "ran")
	for _, bad := range []string{"$(touch " + mark + ")", "x;touch " + mark, "-oProxyCommand=x", "a b", "a\nb", "`id`", `end\`, `\-oProxyCommand=x`} {
		_, err := proxyCommandConn("echo %r", types.Host{Name: "app", User: bad}, "192.0.2.1:22")
		require.ErrorContains(t, err, "%r", bad)
		_, err = proxyCommandConn("echo %h", types.Host{Name: "app"}, "["+bad+"]:22")
		require.ErrorContains(t, err, "%h", bad)
	}
	require.NoFileExists(t, mark)
	for _, good := range []string{"deploy", "user@example.com", "svc-1.a_b+c", `DOMAIN\admin`} {
		conn, err := proxyCommandConn("echo %r %h", types.Host{Name: "app", User: good}, "[2001:db8::1%eth0]:22")
		require.NoError(t, err, good)
		require.NoError(t, conn.Close())
	}
	// a login that the command does not use is not checked
	conn, err := proxyCommandConn("echo %h %%r", types.Host{Name: "app", User: "a b"}, "192.0.2.1:22")
	require.NoError(t, err)
	require.NoError(t, conn.Close())
}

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
