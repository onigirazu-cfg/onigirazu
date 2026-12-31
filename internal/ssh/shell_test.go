package ssh

import (
	"bufio"
	"context"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// the shell script and its framing, run by a local sh
func TestRemoteShellProtocol(t *testing.T) { forEachServer(t, checkRemoteShellProtocol) }

func checkRemoteShellProtocol(t *testing.T, script string) {
	cmd := exec.Command("sh", "-c", script)
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	s := &remoteShell{stdin: stdin, stdout: bufio.NewReader(out)}
	ready, err := s.stdout.ReadString('\n')
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(ready, "ONIGIRAZU-READY"), "%q", ready)

	o, e, rc, err := s.run("echo out; echo err >&2; exit 3", false)
	require.NoError(t, err)
	assert.Equal(t, "out\n", string(o))
	assert.Equal(t, "err\n", string(e))
	assert.Equal(t, 3, rc)

	o, e, rc, err = s.run("echo a; echo b >&2; echo c", true)
	require.NoError(t, err)
	assert.Equal(t, "a\nb\nc\n", string(o))
	assert.Empty(t, e)
	assert.Equal(t, 0, rc)

	// any bytes, quotes, no trailing newline, a command reading stdin
	o, _, rc, err = s.run("printf '%s' \"x'y\\\"z\"; printf '\\001\\377'; cat", false)
	require.NoError(t, err)
	assert.Equal(t, "x'y\"z\x01\xff", string(o))
	assert.Equal(t, 0, rc)

	big := strings.Repeat("0123456789", 20000)
	o, _, _, err = s.run("printf '%s' "+quote(big), false)
	require.NoError(t, err)
	assert.Equal(t, big, string(o))

	// the shell survives a failing command and keeps going
	_, _, rc, err = s.run("false", false)
	require.NoError(t, err)
	assert.Equal(t, 1, rc)
	o, _, _, err = s.run("echo still", false)
	require.NoError(t, err)
	assert.Equal(t, "still\n", string(o))
}

func TestExitStatusError(t *testing.T) {
	var e error = &ExitStatusError{Status: 2}
	assert.Equal(t, "Process exited with status 2", e.Error())
	var es interface{ ExitStatus() int }
	assert.ErrorAs(t, e, &es)
	assert.Equal(t, 2, es.ExitStatus())
}

func TestRemoteShellBackgroundChild(t *testing.T) { forEachServer(t, checkRemoteShellBackgroundChild) }

func checkRemoteShellBackgroundChild(t *testing.T, script string) {
	cmd := exec.Command("sh", "-c", script)
	stdin, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	require.NoError(t, cmd.Start())
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	s := &remoteShell{stdin: stdin, stdout: bufio.NewReader(out)}
	_, _ = s.stdout.ReadString('\n')
	_, _, _, err := s.run("(sleep 0.3; echo late) &", false)
	require.NoError(t, err)
	o, _, _, err := s.run("sleep 0.6; echo mine", false)
	require.NoError(t, err)
	assert.Equal(t, "mine\n", string(o))
}

// A run that is stopped closes the connections: a command still running
// then fails with ErrClosed, not with the bare EOF of the dead shell
func TestExecOnClosedClient(t *testing.T) {
	cmd := exec.Command("sh", "-c", shellScript)
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	s := &remoteShell{stdin: stdin, stdout: bufio.NewReader(out)}
	_, err = s.stdout.ReadString('\n')
	require.NoError(t, err)

	c := &Client{}
	c.shells.idle = []*remoteShell{s}
	done := make(chan error, 1)
	go func() {
		_, _, _, err := c.Exec(context.Background(), "sleep 10", true)
		done <- err
	}()
	time.Sleep(300 * time.Millisecond)
	require.NoError(t, c.Close())
	_ = cmd.Process.Kill() // what closing the connection does to the shell
	_ = cmd.Wait()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, ErrClosed)
	case <-time.After(5 * time.Second):
		t.Fatal("Exec did not return")
	}
}

// the work files live under ~/.onigirazu/tmp, not in /tmp, and a command
// that removes them does not break the next one
func TestRemoteShellWorkDir(t *testing.T) { forEachServer(t, checkRemoteShellWorkDir) }

func checkRemoteShellWorkDir(t *testing.T, script string) {
	home := t.TempDir()
	cmd := exec.Command("sh", "-c", script)
	cmd.Env = append(cmd.Environ(), "HOME="+home)
	stdin, err := cmd.StdinPipe()
	require.NoError(t, err)
	out, err := cmd.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, cmd.Start())
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	s := &remoteShell{stdin: stdin, stdout: bufio.NewReader(out)}
	_, err = s.stdout.ReadString('\n')
	require.NoError(t, err)

	o, _, _, err := s.run("ls \"$HOME/.onigirazu/tmp\" | grep -cE '^(sh|py)\\.'", false)
	require.NoError(t, err)
	assert.Equal(t, "1\n", string(o))

	_, _, rc, err := s.run("rm -rf \"$HOME/.onigirazu\"", false)
	require.NoError(t, err)
	assert.Equal(t, 0, rc)
	o, _, rc, err = s.run("echo after", false)
	require.NoError(t, err)
	assert.Equal(t, 0, rc)
	assert.Equal(t, "after\n", string(o))
}

// forEachServer runs a check against the POSIX server and, when this
// machine has python3, the Python one
func forEachServer(t *testing.T, check func(*testing.T, string)) {
	t.Run("posix", func(t *testing.T) { check(t, posixServer) })
	t.Run("python", func(t *testing.T) {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("no python3")
		}
		check(t, shellScript)
	})
}

// the Python server is the one that starts when python3 is there
func TestShellScriptPrefersPython(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	home := t.TempDir()
	cmd := exec.Command("sh", "-c", shellScript)
	cmd.Env = append(cmd.Environ(), "HOME="+home)
	stdin, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	require.NoError(t, cmd.Start())
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	s := &remoteShell{stdin: stdin, stdout: bufio.NewReader(out)}
	_, _ = s.stdout.ReadString('\n')
	o, _, _, err := s.run("ls \"$HOME/.onigirazu/tmp\"", false)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(string(o), "py."), "work dir %q", o)
}

// the Python server describes a file without a process, as the shell probe
// of the capture prints it
func TestPythonServerProbe(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	cmd := exec.Command("sh", "-c", shellScript)
	cmd.Env = append(cmd.Environ(), "HOME="+home)
	stdin, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	require.NoError(t, cmd.Start())
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	s := &remoteShell{stdin: stdin, stdout: bufio.NewReader(out)}
	ready, _ := s.stdout.ReadString('\n')
	assert.Equal(t, "ONIGIRAZU-READY P W\n", ready)

	p := filepath.Join(home, "f")
	require.NoError(t, os.WriteFile(p, []byte("v1\n"), 0o640))
	require.NoError(t, os.Chmod(p, 0o640))
	o, _, rc, err := s.request("P", "100 "+p)
	require.NoError(t, err)
	assert.Equal(t, 0, rc)
	lines := strings.Split(string(o), "\n")
	f := strings.Fields(lines[0])
	require.Len(t, f, 6, "%q", o)
	assert.Equal(t, []string{"file", "640"}, f[:2])
	assert.Equal(t, []string{"3", "+"}, f[4:])
	assert.Equal(t, "C:djEK", lines[1])

	o, _, _, _ = s.request("P", "2 "+p)
	// over the limit: the sha256 instead of the content
	f = strings.Fields(strings.SplitN(string(o), "\n", 2)[0])
	require.Len(t, f, 6, "%q", o)
	assert.Len(t, f[5], 64, "sha256 %q", o)

	o, _, _, _ = s.request("P", "100 "+filepath.Join(home, "none"))
	assert.Equal(t, "absent\nR:"+base64.StdEncoding.EncodeToString([]byte(home))+"\n", string(o))
	o, _, _, _ = s.request("P", "100 "+home)
	assert.True(t, strings.HasPrefix(string(o), "directory "), "%q", o)

	// commands still work after probes
	o, _, rc, _ = s.run("echo ok", false)
	assert.Equal(t, "ok\n", string(o))
	assert.Equal(t, 0, rc)
}

func TestServerScriptNoPython(t *testing.T) {
	t.Setenv("ONIGIRAZU_NO_PYTHON", "1")
	assert.Equal(t, posixServer, serverScript())
	t.Setenv("ONIGIRAZU_NO_PYTHON", "")
	assert.Equal(t, shellScript, serverScript())
}

// the work directory may have spaces and glob characters in its path
func TestPosixServerOddHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "a b*c")
	require.NoError(t, os.MkdirAll(home, 0o700))
	cmd := exec.Command("sh", "-c", posixServer)
	cmd.Env = append(cmd.Environ(), "HOME="+home)
	stdin, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	require.NoError(t, cmd.Start())
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	s := &remoteShell{stdin: stdin, stdout: bufio.NewReader(out)}
	_, _ = s.stdout.ReadString('\n')
	for i := 0; i < 70; i++ { // past a batch of removals
		o, e, rc, err := s.run("printf out; printf errr >&2; exit 4", false)
		require.NoError(t, err)
		assert.Equal(t, "out", string(o))
		assert.Equal(t, "errr", string(e))
		assert.Equal(t, 4, rc)
	}
	// a command that removes its own output files
	o, e, rc, err := s.run("rm -rf \"$HOME/.onigirazu\"; echo gone", false)
	require.NoError(t, err)
	assert.Equal(t, 0, rc)
	assert.Empty(t, string(o)+string(e))
	o, _, _, err = s.run("echo after", false)
	require.NoError(t, err)
	assert.Equal(t, "after\n", string(o))
}

// several probes in one request
func TestPythonServerProbeMany(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	cmd := exec.Command("sh", "-c", shellScript)
	cmd.Env = append(cmd.Environ(), "HOME="+home)
	stdin, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	require.NoError(t, cmd.Start())
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	s := &remoteShell{stdin: stdin, stdout: bufio.NewReader(out)}
	_, _ = s.stdout.ReadString('\n')
	p := filepath.Join(home, "f")
	require.NoError(t, os.WriteFile(p, []byte("v1\n"), 0o600))
	o, _, rc, err := s.request("Q", "100\n"+p+"\n"+filepath.Join(home, "none")+"\n"+home)
	require.NoError(t, err)
	assert.Equal(t, 0, rc)
	records := strings.Split(string(o), "\x1e\n")
	require.Len(t, records, 4, "%q", o)
	assert.True(t, strings.HasPrefix(records[0], "file 600 "), records[0])
	assert.Contains(t, records[0], "\nC:djEK")
	assert.Equal(t, "absent\nR:"+base64.StdEncoding.EncodeToString([]byte(home))+"\n", records[1])
	assert.True(t, strings.HasPrefix(records[2], "directory "), records[2])
	assert.Equal(t, "", records[3])

	link := home + "/-it's here"
	require.NoError(t, os.Symlink(home, link))
	o, _, rc, err = s.request("Q", "100\n"+link+"/f\n"+link+"/x/y/f\n"+link+"/.")
	require.NoError(t, err)
	require.Zero(t, rc)
	records = strings.Split(string(o), "\x1e\n")
	require.Len(t, records, 4)
	assert.True(t, strings.HasSuffix(records[0], "\nC:djEK\nR:"+base64.StdEncoding.EncodeToString([]byte(home))+"\n"))
	assert.Equal(t, "absent\nR:"+base64.StdEncoding.EncodeToString([]byte(home+"/x/y"))+"\n", records[1])
	assert.NotContains(t, records[2], "R:")
	require.NoError(t, os.Symlink(home+"/missing", home+"/broken"))
	raw := home + "/raw"
	target := "-it's here\xff"
	require.NoError(t, os.Symlink(target, raw))
	o, _, rc, err = s.request("P", "100 "+raw)
	require.NoError(t, err)
	require.Zero(t, rc)
	assert.Contains(t, string(o), "\nL:"+base64.StdEncoding.EncodeToString([]byte(target))+"\nR:")
	cwd, err := os.Getwd()
	require.NoError(t, err)
	cwd, err = filepath.EvalSymlinks(cwd)
	require.NoError(t, err)
	for name, parent := range map[string]string{
		"none": cwd, "new/f": cwd + "/new", ".": "",
		link: home, link + "///": "", link + "/.//": "", link + "/../": "", home + "/broken/f": "",
		link + "/../f": filepath.Dir(home), p: home,
	} {
		o, _, rc, err := s.request("P", "100 "+name)
		require.NoError(t, err)
		require.Zero(t, rc)
		_, line, _ := strings.Cut(string(o), "\nR:")
		want := ""
		if parent != "" {
			want = base64.StdEncoding.EncodeToString([]byte(parent)) + "\n"
		}
		assert.Equal(t, want, line, name)
	}
}

// the Python server writes a file itself
func TestPythonServerWrite(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("no python3")
	}
	home := t.TempDir()
	cmd := exec.Command("sh", "-c", shellScript)
	cmd.Env = append(cmd.Environ(), "HOME="+home)
	stdin, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	require.NoError(t, cmd.Start())
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	s := &remoteShell{stdin: stdin, stdout: bufio.NewReader(out)}
	ready, _ := s.stdout.ReadString('\n')
	require.Contains(t, ready, " W")
	p := filepath.Join(home, "a", "b", "f")
	_, e, rc, err := s.request("W", "0600 - -\n"+p+"\nv1\n")
	require.NoError(t, err)
	require.Equal(t, 0, rc, string(e))
	b, _ := os.ReadFile(p)
	assert.Equal(t, "v1\n", string(b))
	st, _ := os.Stat(p)
	assert.Equal(t, os.FileMode(0o600), st.Mode().Perm())
	_, _, rc, _ = s.request("W", "- - -\n"+p+"\nv2\n")
	assert.Equal(t, 0, rc)
	st, _ = os.Stat(p)
	assert.Equal(t, os.FileMode(0o600), st.Mode().Perm(), "mode kept")
	entries, _ := os.ReadDir(filepath.Dir(p))
	assert.Len(t, entries, 1, "no temporary file left")
}
