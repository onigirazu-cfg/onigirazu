package ssh

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

func listenSSH(t *testing.T) *net.TCPListener {
	t.Helper()
	ln, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func TestHandshakeTimeout(t *testing.T) {
	cfg := &ssh.ClientConfig{Timeout: 100 * time.Millisecond, HostKeyCallback: ssh.InsecureIgnoreHostKey()} // #nosec G106 -- silent test peer
	check := func(t *testing.T, start time.Time, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "no answer within 100ms (SSH handshake)") || isTransientDialError(err) {
			t.Fatalf("unexpected handshake error: %v", err)
		}
		if elapsed := time.Since(start); elapsed < cfg.Timeout || elapsed > time.Second {
			t.Fatalf("handshake took %v", elapsed)
		}
	}
	t.Run("direct", func(t *testing.T) {
		ln := listenSSH(t)
		go func() {
			if c, err := ln.Accept(); err == nil {
				time.AfterFunc(2*time.Second, func() { _ = c.Close() })
			}
		}()
		start := time.Now()
		_, err := dialRetrying(ln.Addr().String(), cfg)
		check(t, start, err)
	})
	t.Run("ProxyCommand", func(t *testing.T) {
		for _, name := range []string{"sh", "sleep"} {
			if _, err := exec.LookPath(name); err != nil {
				t.Skip(err)
			}
		}
		addr := "example.com:22"
		conn, err := proxyCommandConn("sleep 60", types.Host{}, addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		start := time.Now()
		_, err = clientOver(conn, addr, cfg)
		check(t, start, err)
		if conn.(*cmdConn).cmd.ProcessState == nil {
			t.Fatal("ProxyCommand was not reaped")
		}
	})
}

// Start a dial and leave the server silent until the test finishes the handshake.
func pendingConnection(t *testing.T) (*ConnectionPool, types.Host, net.Conn, <-chan error) {
	t.Helper()
	t.Setenv("SSH_AUTH_SOCK", "")
	t.Setenv("HOME", t.TempDir())
	ln := listenSSH(t)
	addr := ln.Addr().(*net.TCPAddr)
	host := types.Host{Name: "example.com", Address: addr.IP.String(), Port: addr.Port, User: "test", Password: "test", InsecureIgnoreHostKey: true}
	pool := NewConnectionPool(DefaultPoolConfig())
	t.Cleanup(func() {
		select {
		case <-pool.stopCleanup:
		default:
			_ = pool.CloseAll()
		}
	})
	pool.dialTimeout = 3 * time.Second

	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	t.Cleanup(cancel)
	first := make(chan error, 1)
	go func() {
		_, err := pool.GetConnectionContext(ctx, host)
		first <- err
	}()
	_ = ln.SetDeadline(time.Now().Add(time.Second))
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	// A second dial would now be refused.
	_ = ln.Close()
	return pool, host, conn, first
}

func waitForDeadline(t *testing.T, first <-chan error, host types.Host) {
	t.Helper()
	select {
	case err := <-first:
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), host.Name) {
			t.Fatalf("first caller: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("first caller waited for the handshake")
	}
}

func finishHandshake(t *testing.T, conn net.Conn) *ssh.ServerConn {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	server := &ssh.ServerConfig{NoClientAuth: true}
	server.AddHostKey(key)
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	s, _, _, err := ssh.NewServerConn(conn, server)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestGetConnectionContextSharesDial(t *testing.T) {
	pool, host, conn, first := pendingConnection(t)
	second := make(chan error, 1)
	go func() {
		_, err := pool.GetConnectionContext(t.Context(), host)
		second <- err
	}()
	waitForDeadline(t, first, host)
	finishHandshake(t, conn)
	select {
	case err := <-second:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("second caller did not reuse the dial")
	}
	if stats := pool.GetStats(); stats.TotalUsageCount != 1 {
		t.Fatalf("unexpected usage: %+v", stats)
	}
}

func TestAbandonedDial(t *testing.T) {
	for _, closePool := range []bool{false, true} {
		name := "idle"
		if closePool {
			name = "closed"
		}
		t.Run(name, func(t *testing.T) {
			pool, host, conn, first := pendingConnection(t)
			waitForDeadline(t, first, host)
			pool.mutex.RLock()
			dial := pool.dialing[pool.getConnectionKey(host)]
			pool.mutex.RUnlock()
			if dial == nil {
				t.Fatal("dial stopped with the caller")
			}
			if closePool {
				_ = pool.CloseAll()
			}
			server := finishHandshake(t, conn)
			select {
			case <-dial.done:
			case <-time.After(time.Second):
				t.Fatal("dial did not finish")
			}
			stats := pool.GetStats()
			if closePool {
				if stats.TotalConnections != 0 || !errors.Is(dial.err, ErrClosed) {
					t.Fatalf("closed pool: %+v, %v", stats, dial.err)
				}
				if err, ok := server.Wait().(net.Error); ok && err.Timeout() {
					t.Fatal("late connection left open")
				}
				return
			}
			if stats.IdleConnections != 1 || stats.TotalUsageCount != 0 {
				t.Fatalf("abandoned connection: %+v", stats)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if _, err := pool.GetConnectionContext(ctx, host); err != nil {
				t.Fatal(err)
			}
		})
	}
}
