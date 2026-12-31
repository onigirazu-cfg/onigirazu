package ssh

import (
	"context"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	"github.com/onigirazu-cfg/onigirazu/internal/logger"
	"github.com/onigirazu-cfg/onigirazu/pkg/types"
)

// ConnectionWrapper wraps an SSH client with metadata
type ConnectionWrapper struct {
	client     *Client
	lastUsed   time.Time
	inUse      bool
	host       types.Host
	createdAt  time.Time
	usageCount int64
}

// ConnectionPool manages a pool of SSH connections
type ConnectionPool struct {
	connections map[string]*ConnectionWrapper
	dialing     map[string]*pendingDial // one connect at a time per host
	mutex       sync.RWMutex
	maxIdle     time.Duration
	maxLifetime time.Duration
	cleanupTick time.Duration
	stopCleanup chan struct{}
	hostKeyMgr  *HostKeyManager
	logger      Logger
	// dialTimeout limits connecting to a host (ssh_timeout in the config)
	dialTimeout time.Duration
}

// PoolConfig holds configuration for the connection pool
type PoolConfig struct {
	MaxIdle     time.Duration // Maximum idle time before closing connection
	MaxLifetime time.Duration // Maximum lifetime of a connection
	CleanupTick time.Duration // How often to run cleanup
}

// DefaultPoolConfig returns default pool configuration
func DefaultPoolConfig() PoolConfig {
	return PoolConfig{
		MaxIdle:     5 * time.Minute,
		MaxLifetime: 30 * time.Minute,
		CleanupTick: 1 * time.Minute,
	}
}

// NewConnectionPool creates a new SSH connection pool
func NewConnectionPool(config PoolConfig) *ConnectionPool {
	return NewConnectionPoolWithLogger(config, logger.New(false))
}

// NewConnectionPoolWithLogger creates a new SSH connection pool with custom logger
func NewConnectionPoolWithLogger(config PoolConfig, lg Logger) *ConnectionPool {
	return NewConnectionPoolWithHostKeyManagerAndLogger(config, NewHostKeyManager("", false), lg)
}

// NewConnectionPoolWithHostKeyManager creates a new SSH connection pool with custom host key manager (deprecated)
func NewConnectionPoolWithHostKeyManager(config PoolConfig, hostKeyMgr *HostKeyManager) *ConnectionPool {
	return NewConnectionPoolWithHostKeyManagerAndLogger(config, hostKeyMgr, logger.New(false))
}

// NewConnectionPoolWithHostKeyManagerAndLogger creates a new SSH connection pool with custom host key manager and logger
func NewConnectionPoolWithHostKeyManagerAndLogger(config PoolConfig, hostKeyMgr *HostKeyManager, lg Logger) *ConnectionPool {
	if lg == nil {
		lg = logger.New(false)
	}

	if config.MaxIdle == 0 {
		config.MaxIdle = 5 * time.Minute
	}
	if config.MaxLifetime == 0 {
		config.MaxLifetime = 30 * time.Minute
	}
	if config.CleanupTick == 0 {
		config.CleanupTick = 1 * time.Minute
	}

	pool := &ConnectionPool{
		connections: make(map[string]*ConnectionWrapper),
		dialing:     make(map[string]*pendingDial),
		maxIdle:     config.MaxIdle,
		maxLifetime: config.MaxLifetime,
		cleanupTick: config.CleanupTick,
		stopCleanup: make(chan struct{}),
		hostKeyMgr:  hostKeyMgr,
		logger:      lg,
		dialTimeout: DefaultDialTimeout,
	}

	go pool.cleanupLoop()

	return pool
}

// pendingDial is a connect in progress; done is closed when it ended
type pendingDial struct {
	host types.Host
	done chan struct{}
	err  error
}

// GetConnection gets or creates a connection for the given host. The pool
// lock covers only the map: hosts connect in parallel, one dial per host. A
// pooled connection is not probed on every use; a dead one is replaced when
// opening a session on it fails (Reconnect).
func (p *ConnectionPool) GetConnection(host types.Host) (*Client, error) {
	return p.GetConnectionContext(context.Background(), host)
}

// GetConnectionContext is GetConnection that waits only as long as ctx
// allows. The dial itself goes on within its own limits, and its connection
// is there for the next task.
func (p *ConnectionPool) GetConnectionContext(ctx context.Context, host types.Host) (*Client, error) {
	key := p.getConnectionKey(host)
	name := host.Name
	if name == "" {
		name = host.Address
	}
	for {
		p.mutex.Lock()
		if err := ctx.Err(); err != nil {
			p.mutex.Unlock()
			return nil, fmt.Errorf("connecting to %s: %w", name, err)
		}
		select {
		case <-p.stopCleanup:
			p.mutex.Unlock()
			return nil, ErrClosed
		default:
		}
		if client := p.pooled(key); client != nil {
			p.mutex.Unlock()
			return client, nil
		}
		dial := p.dialing[key]
		if dial == nil {
			dial = &pendingDial{host: host, done: make(chan struct{})}
			p.dialing[key] = dial
			go p.connect(key, host, dial)
		}
		p.mutex.Unlock()

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("connecting to %s: %w", name, ctx.Err())
		case <-p.stopCleanup:
			return nil, ErrClosed
		case <-dial.done:
			// a dial with another password (of a run that was stopped) says
			// nothing about this one: the next turn makes an own dial
			own := dial.host.Password == host.Password && dial.host.InsecureIgnoreHostKey == host.InsecureIgnoreHostKey
			if dial.err != nil && own {
				return nil, dial.err
			}
			// Claim the client under the lock in case it was dropped.
		}
	}
}

func (p *ConnectionPool) connect(key string, host types.Host, dial *pendingDial) {
	client, err := newClient(host, p.hostKeyMgr, p.logger, p.DialTimeout())
	p.mutex.Lock()
	delete(p.dialing, key)
	select {
	case <-p.stopCleanup:
		dial.err = ErrClosed
	default:
		if err != nil {
			dial.err = fmt.Errorf("failed to create SSH connection: %w", err)
		} else {
			// Leave it idle until a caller claims it.
			now := time.Now()
			p.connections[key] = &ConnectionWrapper{client: client, lastUsed: now, host: host, createdAt: now}
		}
	}
	close(dial.done)
	p.mutex.Unlock()
	if dial.err != nil && client != nil {
		_ = client.Close()
	}
}

// pooled claims a usable connection with p.mutex held.
func (p *ConnectionPool) pooled(key string) *Client {
	wrapper, exists := p.connections[key]
	if !exists {
		return nil
	}
	if p.isConnectionValid(wrapper) {
		wrapper.lastUsed = time.Now()
		wrapper.inUse = true
		wrapper.usageCount++
		return wrapper.client
	}
	go func(c *Client) { _ = c.Close() }(wrapper.client) // closing may wait on the network
	delete(p.connections, key)
	return nil
}

// Reconnect drops the pooled connection of the host (it failed) and makes a
// new one
func (p *ConnectionPool) Reconnect(host types.Host) (*Client, error) {
	return p.ReconnectContext(context.Background(), host)
}

func (p *ConnectionPool) ReconnectContext(ctx context.Context, host types.Host) (*Client, error) {
	p.Drop(host)
	return p.GetConnectionContext(ctx, host)
}

// ReleaseConnection marks a connection as no longer in use
func (p *ConnectionPool) ReleaseConnection(host types.Host) {
	key := p.getConnectionKey(host)

	p.mutex.Lock()
	defer p.mutex.Unlock()

	if wrapper, exists := p.connections[key]; exists {
		wrapper.inUse = false
		wrapper.lastUsed = time.Now()
	}
}

// Drop removes the pooled connection of the host without waiting for it to
// close: closing a dead connection may wait on the network
func (p *ConnectionPool) Drop(host types.Host) {
	key := p.getConnectionKey(host)
	p.mutex.Lock()
	defer p.mutex.Unlock()
	if wrapper, ok := p.connections[key]; ok {
		go func(c *Client) { _ = c.Close() }(wrapper.client)
		delete(p.connections, key)
	}
}

// CloseConnection closes and removes a specific connection
func (p *ConnectionPool) CloseConnection(host types.Host) error {
	key := p.getConnectionKey(host)

	p.mutex.Lock()
	defer p.mutex.Unlock()

	if wrapper, exists := p.connections[key]; exists {
		err := wrapper.client.Close()
		delete(p.connections, key)
		return err
	}

	return nil
}

// CloseAll closes all connections in the pool
func (p *ConnectionPool) CloseAll() error {
	p.mutex.Lock()
	defer p.mutex.Unlock()

	// Stop cleanup goroutine
	close(p.stopCleanup)

	var lastErr error
	for key, wrapper := range p.connections {
		if err := wrapper.client.Close(); err != nil {
			lastErr = err
		}
		delete(p.connections, key)
	}

	return lastErr
}

// GetStats returns statistics about the connection pool
func (p *ConnectionPool) GetStats() PoolStats {
	p.mutex.RLock()
	defer p.mutex.RUnlock()

	stats := PoolStats{
		TotalConnections:  len(p.connections),
		ActiveConnections: 0,
		IdleConnections:   0,
	}

	for _, wrapper := range p.connections {
		if wrapper.inUse {
			stats.ActiveConnections++
		} else {
			stats.IdleConnections++
		}
		stats.TotalUsageCount += wrapper.usageCount
	}

	return stats
}

// PoolStats holds statistics about the connection pool
type PoolStats struct {
	TotalConnections  int
	ActiveConnections int
	IdleConnections   int
	TotalUsageCount   int64
}

// getConnectionKey generates a unique key for a host
func (p *ConnectionPool) getConnectionKey(host types.Host) string {
	port := host.Port
	if port == 0 {
		port = 22
	}
	key := fmt.Sprintf("%s@%s:%d", host.User, host.Address, port)
	// A default 22 may connect to another port from SSH config.
	if host.Port == 22 && explicitPort(host) {
		key += "|explicit"
	}
	if host.KeyFile != "" || host.SSHArgs != "" {
		sum := sha256.Sum256([]byte(host.SSHArgs + "\x00" + host.KeyFile))
		key += fmt.Sprintf("|%x", sum[:8])
	}
	return key
}

// isConnectionValid checks if a connection is still valid
func (p *ConnectionPool) isConnectionValid(wrapper *ConnectionWrapper) bool {
	now := time.Now()

	// Check if connection exceeded max lifetime
	if now.Sub(wrapper.createdAt) > p.maxLifetime {
		return false
	}

	// Check if connection is idle for too long
	if !wrapper.inUse && now.Sub(wrapper.lastUsed) > p.maxIdle {
		return false
	}

	// a dead connection is found when a session cannot be opened on it
	// (executor Reconnect); probing here cost a round trip per command
	return wrapper.client == nil || wrapper.client.GetClient() != nil
}

// cleanupLoop periodically cleans up stale connections
func (p *ConnectionPool) cleanupLoop() {
	ticker := time.NewTicker(p.cleanupTick)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			p.cleanup()
		case <-p.stopCleanup:
			return
		}
	}
}

// cleanup removes stale connections from the pool
func (p *ConnectionPool) cleanup() {
	p.mutex.Lock()
	defer p.mutex.Unlock()

	now := time.Now()
	toRemove := make([]string, 0)

	for key, wrapper := range p.connections {
		// Skip connections that are currently in use
		if wrapper.inUse {
			continue
		}

		// Check if connection should be removed
		shouldRemove := false

		// Remove if exceeded max lifetime
		if now.Sub(wrapper.createdAt) > p.maxLifetime {
			shouldRemove = true
		}

		// Remove if idle for too long
		if now.Sub(wrapper.lastUsed) > p.maxIdle {
			shouldRemove = true
		}

		if shouldRemove {
			toRemove = append(toRemove, key)
		}
	}

	// Close and remove stale connections
	for _, key := range toRemove {
		if wrapper, exists := p.connections[key]; exists {
			_ = wrapper.client.Close() // Ignore close error during cleanup
			delete(p.connections, key)
		}
	}
}

// DefaultDialTimeout limits connecting to a host when the configuration
// says nothing (ssh_timeout)
const DefaultDialTimeout = 30 * time.Second

// DialTimeout is how long this pool waits for a connection
func (p *ConnectionPool) DialTimeout() time.Duration {
	p.mutex.RLock()
	defer p.mutex.RUnlock()
	if p.dialTimeout <= 0 {
		return DefaultDialTimeout
	}
	return p.dialTimeout
}

// The global pool is shared by every run in the process: its settings
// (strict host key checking, known_hosts file, dial timeout, remote server)
// come from the first run and are not changed afterwards. A later
// run asking for different settings keeps the pool it found and gets one
// warning naming the setting: connections are shared, so the settings
// cannot differ per run.
var (
	poolMu       sync.Mutex
	globalPool   *ConnectionPool
	poolSettings *globalPoolSettings
)

// globalPoolSettings are the settings the global pool was initialized with
type globalPoolSettings struct {
	strictMode     bool
	knownHostsFile string
	dialTimeout    time.Duration
	remoteServer   string
}

// GetGlobalPool returns the global connection pool instance
func GetGlobalPool() *ConnectionPool {
	poolMu.Lock()
	defer poolMu.Unlock()
	if globalPool == nil {
		globalPool = NewConnectionPool(DefaultPoolConfig())
	}
	return globalPool
}

// SetGlobalPool sets a custom global connection pool; GetGlobalPool keeps
// it (it used to replace a pool set before its first call)
func SetGlobalPool(pool *ConnectionPool) {
	poolMu.Lock()
	defer poolMu.Unlock()
	globalPool = pool
	poolSettings = nil
}

// InitializeGlobalPool initializes the global pool with config-based host key manager
func InitializeGlobalPool(cfg interface{}) {
	InitializeGlobalPoolWithLogger(cfg, logger.New(false))
}

// InitializeGlobalPoolWithLogger initializes the global pool once per
// process from cfg. A later call with the same settings does nothing; a
// later call with different settings keeps the existing pool and warns.
func InitializeGlobalPoolWithLogger(cfg interface{}, lg Logger) {
	want := globalPoolSettings{dialTimeout: DefaultDialTimeout, remoteServer: "auto"}

	type SSHConfig interface {
		IsSSHStrictHostKeyEnabled() bool
		GetSSHKnownHostsFile() string
	}

	if sshCfg, ok := cfg.(SSHConfig); ok {
		want.strictMode = sshCfg.IsSSHStrictHostKeyEnabled()
		want.knownHostsFile = sshCfg.GetSSHKnownHostsFile()
	}
	if r, ok := cfg.(interface{ GetRemoteServer() string }); ok {
		if mode := r.GetRemoteServer(); mode != "" {
			want.remoteServer = mode
		}
	}
	if t, ok := cfg.(interface{ GetSSHTimeout() time.Duration }); ok && t.GetSSHTimeout() > 0 {
		want.dialTimeout = t.GetSSHTimeout()
	}

	if lg == nil {
		lg = logger.New(false)
	}

	poolMu.Lock()
	defer poolMu.Unlock()
	if globalPool != nil && poolSettings != nil {
		for _, d := range poolSettings.differences(want) {
			lg.Warn("SSH connection pool: %s is shared by every run in this process; keeping %s", d.name, d.kept)
		}
		return
	}

	SetRemoteServer(want.remoteServer)
	hostKeyMgr := NewHostKeyManager(want.knownHostsFile, want.strictMode)
	pool := NewConnectionPoolWithHostKeyManagerAndLogger(DefaultPoolConfig(), hostKeyMgr, lg)
	pool.dialTimeout = want.dialTimeout
	globalPool, poolSettings = pool, &want
}

// difference is one setting a later initialization asked to change
type difference struct{ name, kept string }

// differences names the settings of want the pool cannot take any more
func (s *globalPoolSettings) differences(want globalPoolSettings) []difference {
	var out []difference
	if s.strictMode != want.strictMode {
		out = append(out, difference{"strict host key checking", fmt.Sprintf("%v", s.strictMode)})
	}
	if s.knownHostsFile != want.knownHostsFile {
		kept := s.knownHostsFile
		if kept == "" {
			kept = "the default known_hosts file"
		}
		out = append(out, difference{"known_hosts file", kept})
	}
	if s.dialTimeout != want.dialTimeout {
		out = append(out, difference{"ssh_timeout", s.dialTimeout.String()})
	}
	if s.remoteServer != want.remoteServer {
		out = append(out, difference{"remote_server", s.remoteServer})
	}
	return out
}
