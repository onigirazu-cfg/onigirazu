package ssh

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	sshconfig "github.com/kevinburke/ssh_config"
	"golang.org/x/crypto/ssh"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// dialHost connects to the host directly, through ProxyJump hosts or through
// a ProxyCommand. jumps are the clients of the jump hosts, to be closed with
// the connection.
func dialHost(host types.Host, address string, config *ssh.ClientConfig, auth []ssh.AuthMethod,
	m *HostKeyManager, opts sshOptions) (*ssh.Client, []*ssh.Client, error) {
	switch {
	case opts.ProxyCommand != "":
		conn, err := proxyCommandConn(opts.ProxyCommand, host, address)
		if err != nil {
			return nil, nil, err
		}
		cfg := *config
		if cfg.Timeout > 0 {
			// the command may ask a person for a password of its own
			cfg.Timeout = max(cfg.Timeout, authTimeout)
		}
		client, err := clientOver(conn, address, &cfg)
		return client, nil, err
	case opts.ProxyJump != "":
		var jumps []*ssh.Client
		var via *ssh.Client
		for _, hop := range strings.Split(opts.ProxyJump, ",") {
			jumpHost, jumpAddr, jumpCfg, err := jumpConfig(strings.TrimSpace(hop), host, auth, m, config.Timeout)
			if err != nil {
				closeAll(jumps)
				return nil, nil, err
			}
			var next *ssh.Client
			if via == nil {
				next, err = DialDirect(jumpAddr, jumpCfg)
			} else {
				next, err = dialThrough(via, jumpAddr, jumpCfg)
			}
			if err != nil {
				closeAll(jumps)
				return nil, nil, fmt.Errorf("jump host %s: %w", jumpHost, err)
			}
			jumps = append(jumps, next)
			via = next
		}
		client, err := dialThrough(via, address, config)
		if err != nil {
			closeAll(jumps)
			return nil, nil, err
		}
		return client, jumps, nil
	}
	client, err := dialRetrying(address, config)
	return client, nil, err
}

// authTimeout is how long logging in may take: a person may have to touch a
// security key or type a password
const authTimeout = 2 * time.Minute

// agentTimeout is the same for one answer of an ssh-agent; tests shorten it
var agentTimeout = authTimeout

// DialDirect opens a single SSH connection without retries.
func DialDirect(address string, config *ssh.ClientConfig) (*ssh.Client, error) {
	conn, err := net.DialTimeout("tcp", address, max(0, config.Timeout))
	if err != nil {
		return nil, err
	}
	return clientOver(conn, address, config)
}

func dialThrough(via *ssh.Client, address string, config *ssh.ClientConfig) (*ssh.Client, error) {
	ctx := context.Background()
	if config.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, config.Timeout)
		defer cancel()
	}
	conn, err := via.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	return clientOver(&jumpConn{conn, via}, address, config)
}

// Closing an SSH channel alone waits for the peer to close its end.
// Each jump belongs to this connection alone.
type jumpConn struct {
	net.Conn
	via *ssh.Client
}

func (c *jumpConn) Close() error {
	return c.via.Close()
}

// clientOver makes the SSH handshake over conn. config.Timeout covers the key
// exchange (ssh itself limits only the TCP connect, so a host that accepts
// and says nothing would block for ever), authTimeout the login after it.
func clientOver(conn net.Conn, address string, config *ssh.ClientConfig) (*ssh.Client, error) {
	cfg := *config
	limit := cfg.Timeout
	var timer *time.Timer
	var mu sync.Mutex
	if limit > 0 {
		timer = time.AfterFunc(limit, func() { _ = conn.Close() })
		if check := cfg.HostKeyCallback; check != nil {
			extended := false
			cfg.HostKeyCallback = func(host string, remote net.Addr, key ssh.PublicKey) error {
				if err := check(host, remote, key); err != nil {
					return err
				}
				// Authentication may wait for a person. Never restart a
				// fired timer or a stopped one during a later rekey.
				mu.Lock()
				if !extended && timer.Stop() {
					extended = true
					limit = max(cfg.Timeout, authTimeout)
					timer.Reset(limit)
				}
				mu.Unlock()
				return nil
			}
		}
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, address, &cfg)
	if timer != nil {
		mu.Lock()
		stopped := timer.Stop()
		elapsed := limit
		mu.Unlock()
		if !stopped {
			_ = conn.Close()
			return nil, fmt.Errorf("no answer within %s (SSH handshake)", elapsed)
		}
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return ssh.NewClient(c, chans, reqs), nil
}

func closeAll(clients []*ssh.Client) {
	for i := len(clients) - 1; i >= 0; i-- {
		_ = clients[i].Close()
	}
}

// jumpConfig resolves a jump host ([user@]host[:port]) the way ssh does: an
// alias from ~/.ssh/config gives HostName, User, Port and IdentityFile. The
// jump host's key is checked like the target's.
func jumpConfig(hop string, target types.Host, auth []ssh.AuthMethod, m *HostKeyManager,
	timeout time.Duration) (string, string, *ssh.ClientConfig, error) {
	user, hostPort := "", hop
	if at := strings.LastIndex(hop, "@"); at >= 0 {
		user, hostPort = hop[:at], hop[at+1:]
	}
	name, port := hostPort, ""
	if h, p, err := net.SplitHostPort(hostPort); err == nil {
		name, port = h, p
	}
	address := name
	if v := sshconfig.Get(name, "HostName"); v != "" {
		address = v
	}
	if port == "" {
		port = sshconfig.Get(name, "Port")
	}
	if port == "" {
		port = "22"
	}
	if user == "" {
		user = sshconfig.Get(name, "User")
	}
	if user == "" {
		user = target.User
	}
	methods := auth
	if key := sshconfig.Get(name, "IdentityFile"); key != "" && key != "~/.ssh/identity" {
		if signer, err := readSigner(ExpandHome(key)); err == nil {
			methods = append([]ssh.AuthMethod{ssh.PublicKeys(signer)}, auth...)
		}
	}
	portN, _ := strconv.Atoi(port)
	jump := types.Host{Name: name, Address: address, Port: portN, User: user, InsecureIgnoreHostKey: target.InsecureIgnoreHostKey}
	cfg := &ssh.ClientConfig{User: user, Auth: methods, HostKeyCallback: hostKeyCallback(jump, m), Timeout: timeout}
	if !jump.InsecureIgnoreHostKey {
		cfg.HostKeyAlgorithms = m.HostKeyAlgorithms(net.JoinHostPort(address, port))
	}
	return name, net.JoinHostPort(address, port), cfg, nil
}

func readSigner(path string) (ssh.Signer, error) {
	key, err := os.ReadFile(path) // #nosec G304 -- IdentityFile from the user's ssh config
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return nil, err
	}
	return withCertificate(signer, path, types.Host{})
}

// ExpandHome replaces ~/ at the start of a path with the home directory.
func ExpandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return home + "/" + rest // not cleaned: ".." after a symlink
		}
	}
	return p
}

// proxyCommandConn runs a ProxyCommand (%h, %p, %r replaced) and speaks SSH
// over its stdin and stdout
func proxyCommandConn(command string, host types.Host, address string) (net.Conn, error) {
	h, p, _ := net.SplitHostPort(address)
	for name, value := range map[string]string{"%h": h, "%r": host.User} {
		// %%h is a literal %h
		if strings.Contains(strings.ReplaceAll(command, "%%", ""), name) && !safeInCommand(value) {
			return nil, fmt.Errorf("ProxyCommand: host %s: the value of %s has characters that a shell would run", host.Name, name)
		}
	}
	r := strings.NewReplacer("%h", h, "%p", p, "%r", host.User, "%%", "%")
	// #nosec G204 -- the ProxyCommand comes from the inventory, as in ssh
	cmd := exec.Command("sh", "-c", r.Replace(command))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("ProxyCommand: %w", err)
	}
	return &cmdConn{cmd: cmd, in: stdin, out: stdout, addr: pipeAddr(address)}, nil
}

// safeInCommand reports whether a host or login can stand in a shell command
// as one word. ssh refuses such names too. A backslash (DOMAIN\login) is
// harmless in the middle; "\-o" would be an option again.
func safeInCommand(s string) bool {
	return !strings.HasPrefix(s, "-") && !strings.HasPrefix(s, `\`) && !strings.HasSuffix(s, `\`) && !strings.ContainsAny(s, "'`\"$;&<>|(){}*?[]#~!") &&
		!strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

// cmdConn is a net.Conn over a command's stdin and stdout
type cmdConn struct {
	once sync.Once
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  io.ReadCloser
	addr pipeAddr
}

func (c *cmdConn) Read(b []byte) (int, error)  { return c.out.Read(b) }
func (c *cmdConn) Write(b []byte) (int, error) { return c.in.Write(b) }
func (c *cmdConn) Close() error {
	c.once.Do(func() {
		_ = c.in.Close()
		_ = c.out.Close()
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		_ = c.cmd.Wait()
	})
	return nil
}
func (c *cmdConn) LocalAddr() net.Addr                { return c.addr }
func (c *cmdConn) RemoteAddr() net.Addr               { return c.addr }
func (c *cmdConn) SetDeadline(t time.Time) error      { return nil }
func (c *cmdConn) SetReadDeadline(t time.Time) error  { return nil }
func (c *cmdConn) SetWriteDeadline(t time.Time) error { return nil }

// pipeAddr reports the target host:port, which known_hosts checks need
type pipeAddr string

func (a pipeAddr) Network() string { return "tcp" }
func (a pipeAddr) String() string  { return string(a) }

// dialRetrying dials like ssh.Dial, trying again a few times when the host
// refuses or resets the connection: sshd restarted by the previous task
// (hardening roles) is back within seconds, and Ansible retries as well
func dialRetrying(address string, config *ssh.ClientConfig) (*ssh.Client, error) {
	var client *ssh.Client
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
		}
		client, err = DialDirect(address, config)
		if err == nil || !isTransientDialError(err) {
			return client, err
		}
	}
	return client, err
}

func isTransientDialError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "connection refused") || strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "unexpected EOF") || strings.Contains(msg, "handshake failed: EOF")
}
