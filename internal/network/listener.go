package network

import (
	"context"
	"crypto/rsa"
	"fmt"
	"log/slog"
	"net"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/server"
)

const (
	minGlobalMaxConns    = 64
	defaultMaxConnsPerIP = 16
)

// Listener accepts TCP connections and serves each in its own goroutine.
type Listener struct {
	srv           *server.Server
	log           *slog.Logger
	maxConns      int // 0 => max(64, srv.Config().MaxPlayers*4)
	maxConnsPerIP int // 0 => defaultMaxConnsPerIP (16)
	mu            sync.Mutex
	conns         map[net.Conn]struct{}
	ipConns       map[string]int
	wg            sync.WaitGroup

	playMu          sync.RWMutex
	playHandlers    map[*handler]struct{}
	sessionHandlers map[*server.PlayerSession]*handler

	rsaKeyOnce sync.Once
	rsaPrivKey *rsa.PrivateKey
	rsaPubDER  []byte
	rsaKeyErr  error
}

// NewListener constructs a Listener bound to srv.
func NewListener(srv *server.Server, log *slog.Logger) *Listener {
	return &Listener{
		srv:             srv,
		log:             log,
		conns:           make(map[net.Conn]struct{}),
		ipConns:         make(map[string]int),
		playHandlers:    make(map[*handler]struct{}),
		sessionHandlers: make(map[*server.PlayerSession]*handler),
	}
}

// serverKeyPair returns this Listener's own 1024-bit RSA keypair and X.509
// SubjectPublicKeyInfo (DER) public key, isolating online-mode identity across
// concurrent Listener instances in the same process.
func (l *Listener) serverKeyPair() (*rsa.PrivateKey, []byte, error) {
	l.rsaKeyOnce.Do(func() {
		l.rsaPrivKey, l.rsaPubDER, l.rsaKeyErr = generateRSAKeyPair()
	})
	return l.rsaPrivKey, l.rsaPubDER, l.rsaKeyErr
}

func (l *Listener) registerPlayHandler(h *handler) {
	if l == nil || h == nil {
		return
	}
	l.playMu.Lock()
	if l.playHandlers == nil {
		l.playHandlers = make(map[*handler]struct{})
	}
	l.playHandlers[h] = struct{}{}
	if h.session != nil {
		if l.sessionHandlers == nil {
			l.sessionHandlers = make(map[*server.PlayerSession]*handler)
		}
		l.sessionHandlers[h.session] = h
	}
	l.playMu.Unlock()
}

func (l *Listener) unregisterPlayHandler(h *handler) {
	if l == nil || h == nil {
		return
	}
	l.playMu.Lock()
	delete(l.playHandlers, h)
	if h.session != nil {
		if cur, ok := l.sessionHandlers[h.session]; ok && cur == h {
			delete(l.sessionHandlers, h.session)
		}
	}
	l.playMu.Unlock()
}

func (l *Listener) snapshotPlayHandlers() []*handler {
	if l == nil {
		return nil
	}
	l.playMu.RLock()
	out := make([]*handler, 0, len(l.playHandlers))
	for h := range l.playHandlers {
		out = append(out, h)
	}
	l.playMu.RUnlock()
	return out
}

// ReconfigurePlayers triggers Play -> Configuration reconfiguration for every
// active Play-phase connection served by this Listener.
func (l *Listener) ReconfigurePlayers() int {
	handlers := l.snapshotPlayHandlers()
	triggered := 0
	for _, h := range handlers {
		if h != nil && h.conn != nil && h.conn.State() == protocol.StatePlay && !h.isReconfiguring() {
			if err := h.BeginReconfiguration(); err == nil {
				triggered++
			}
		}
	}
	return triggered
}

// PlayerHorizontalCollision reports the latest protocol 775 horizontalCollision
// flag for session on this Listener.
func (l *Listener) PlayerHorizontalCollision(session *server.PlayerSession) bool {
	if l == nil || session == nil {
		return false
	}
	l.playMu.RLock()
	h := l.sessionHandlers[session]
	l.playMu.RUnlock()
	if h == nil {
		return false
	}
	return h.horizontalCollision()
}

func (l *Listener) effectiveMaxConns() int {
	if l != nil && l.maxConns > 0 {
		return l.maxConns
	}
	limit := minGlobalMaxConns
	if l != nil && l.srv != nil {
		if scaled := l.srv.Config().MaxPlayers * 4; scaled > limit {
			limit = scaled
		}
	}
	return limit
}

func (l *Listener) effectiveMaxConnsPerIP() int {
	if l != nil && l.maxConnsPerIP > 0 {
		return l.maxConnsPerIP
	}
	return defaultMaxConnsPerIP
}

func connRemoteIP(conn net.Conn) string {
	if conn == nil || conn.RemoteAddr() == nil {
		return ""
	}
	addrStr := conn.RemoteAddr().String()
	if host, _, err := net.SplitHostPort(addrStr); err == nil {
		return host
	}
	return addrStr
}

func (l *Listener) tryAcquireConn(raw net.Conn) (string, bool) {
	ip := connRemoteIP(raw)
	maxGlobal := l.effectiveMaxConns()
	maxPerIP := l.effectiveMaxConnsPerIP()

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conns == nil {
		l.conns = make(map[net.Conn]struct{})
	}
	if l.ipConns == nil {
		l.ipConns = make(map[string]int)
	}
	if len(l.conns) >= maxGlobal {
		return ip, false
	}
	if ip != "" && l.ipConns[ip] >= maxPerIP {
		return ip, false
	}
	l.conns[raw] = struct{}{}
	if ip != "" {
		l.ipConns[ip]++
	}
	l.wg.Add(1)
	return ip, true
}

func (l *Listener) releaseConn(raw net.Conn, ip string) {
	l.mu.Lock()
	delete(l.conns, raw)
	if ip != "" {
		if n := l.ipConns[ip] - 1; n <= 0 {
			delete(l.ipConns, ip)
		} else {
			l.ipConns[ip] = n
		}
	}
	l.mu.Unlock()
	l.wg.Done()
}

// ListenAndServe binds the configured address and accepts connections until
// ctx is cancelled.
func (l *Listener) ListenAndServe(ctx context.Context) error {
	cfg := l.srv.Config()
	addr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	l.log.Info("RegionIO listening", "addr", addr, "version", "26.1.2")
	return l.ServeListener(ctx, ln)
}

// ServeListener accepts TCP connections on ln until ctx is cancelled or ln is
// closed, enforcing global and per-IP connection limits before wrapping sockets.
func (l *Listener) ServeListener(ctx context.Context, ln net.Listener) error {
	bindListenerServerState(l.srv, l)
	defer func() {
		_ = ln.Close()
		l.closeConnections()
		l.wg.Wait()
		unbindListenerServerState(l.srv, l)
	}()

	// Close the listener when the context is cancelled to unblock Accept.
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	for {
		raw, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil // graceful shutdown
			}
			l.log.Warn("accept failed", "err", err)
			continue
		}
		ip, ok := l.tryAcquireConn(raw)
		if !ok {
			if l.log != nil {
				l.log.Debug("connection rejected: connection limit reached", "peer", raw.RemoteAddr().String())
			}
			_ = raw.Close()
			continue
		}
		go l.serveConn(raw, ip)
	}
}

func (l *Listener) closeConnections() {
	l.mu.Lock()
	conns := make([]net.Conn, 0, len(l.conns))
	for conn := range l.conns {
		conns = append(conns, conn)
	}
	l.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

// serveConn wraps a raw connection and runs its state-machine handler.
func (l *Listener) serveConn(raw net.Conn, ip string) {
	defer l.releaseConn(raw, ip)
	conn := NewConn(raw)
	h := &handler{
		listener:              l,
		conn:                  conn,
		srv:                   l.srv,
		log:                   l.log.With("peer", raw.RemoteAddr().String()),
		chatRateLimit:         true,
		strictCookieResponses: true,
	}
	h.serve()
}
