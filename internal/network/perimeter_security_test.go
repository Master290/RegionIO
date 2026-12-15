package network

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func newMinimalTestServer(t *testing.T, maxPlayers int) *server.Server {
	t.Helper()
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.MaxPlayers = maxPlayers
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	t.Cleanup(func() { srv.Close() })
	return srv
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestListenerEffectiveMaxConnsDefaultAndScaling(t *testing.T) {
	srvSmall := newMinimalTestServer(t, 10)
	lnSmall := NewListener(srvSmall, discardLogger())
	if got := lnSmall.effectiveMaxConns(); got != 64 {
		t.Fatalf("effectiveMaxConns(MaxPlayers=10) = %d, want 64", got)
	}
	if got := lnSmall.effectiveMaxConnsPerIP(); got != 16 {
		t.Fatalf("effectiveMaxConnsPerIP() = %d, want 16", got)
	}

	srvMedium := newMinimalTestServer(t, 20)
	lnMedium := NewListener(srvMedium, discardLogger())
	if got := lnMedium.effectiveMaxConns(); got != 80 {
		t.Fatalf("effectiveMaxConns(MaxPlayers=20) = %d, want 80", got)
	}

	srvLarge := newMinimalTestServer(t, 50)
	lnLarge := NewListener(srvLarge, discardLogger())
	if got := lnLarge.effectiveMaxConns(); got != 200 {
		t.Fatalf("effectiveMaxConns(MaxPlayers=50) = %d, want 200", got)
	}
}

func waitConnCount(t *testing.T, l *Listener, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		l.mu.Lock()
		got := len(l.conns)
		l.mu.Unlock()
		if got == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	l.mu.Lock()
	got := len(l.conns)
	l.mu.Unlock()
	t.Fatalf("active listener conns = %d, want %d", got, want)
}

func expectConnClosed(t *testing.T, c net.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	var buf [1]byte
	_, err := c.Read(buf[:])
	if err == nil {
		t.Fatal("expected rejected connection to be closed, but Read succeeded")
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatalf("expected immediate close on rejected connection, got timeout: %v", err)
	}
}

func TestListenerGlobalAndPerIPConnectionLimits(t *testing.T) {
	srv := newMinimalTestServer(t, 10)

	t.Run("global_cap_enforced_and_released", func(t *testing.T) {
		listener := NewListener(srv, discardLogger())
		listener.maxConns = 2
		listener.maxConnsPerIP = 10

		tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("net.Listen: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- listener.ServeListener(ctx, tcpLn) }()
		defer func() {
			cancel()
			<-done
		}()

		c1, err := net.DialTimeout("tcp", tcpLn.Addr().String(), time.Second)
		if err != nil {
			t.Fatalf("dial c1: %v", err)
		}
		defer c1.Close()
		c2, err := net.DialTimeout("tcp", tcpLn.Addr().String(), time.Second)
		if err != nil {
			t.Fatalf("dial c2: %v", err)
		}
		defer c2.Close()
		waitConnCount(t, listener, 2)

		// 3rd connection exceeds global cap and must be closed immediately.
		c3, err := net.DialTimeout("tcp", tcpLn.Addr().String(), time.Second)
		if err != nil {
			t.Fatalf("dial c3: %v", err)
		}
		defer c3.Close()
		expectConnClosed(t, c3)

		// Closing c1 must free a slot for a new connection.
		_ = c1.Close()
		waitConnCount(t, listener, 1)

		c4, err := net.DialTimeout("tcp", tcpLn.Addr().String(), time.Second)
		if err != nil {
			t.Fatalf("dial c4: %v", err)
		}
		defer c4.Close()
		waitConnCount(t, listener, 2)
	})

	t.Run("per_ip_cap_enforced_and_cleaned", func(t *testing.T) {
		listener := NewListener(srv, discardLogger())
		listener.maxConns = 10
		listener.maxConnsPerIP = 2

		tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("net.Listen: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- listener.ServeListener(ctx, tcpLn) }()
		defer func() {
			cancel()
			<-done
		}()

		c1, err := net.DialTimeout("tcp", tcpLn.Addr().String(), time.Second)
		if err != nil {
			t.Fatalf("dial c1: %v", err)
		}
		c2, err := net.DialTimeout("tcp", tcpLn.Addr().String(), time.Second)
		if err != nil {
			t.Fatalf("dial c2: %v", err)
		}
		waitConnCount(t, listener, 2)

		c3, err := net.DialTimeout("tcp", tcpLn.Addr().String(), time.Second)
		if err != nil {
			t.Fatalf("dial c3: %v", err)
		}
		defer c3.Close()
		expectConnClosed(t, c3)

		_ = c1.Close()
		_ = c2.Close()
		waitConnCount(t, listener, 0)

		listener.mu.Lock()
		ipEntries := len(listener.ipConns)
		listener.mu.Unlock()
		if ipEntries != 0 {
			t.Fatalf("ipConns map not cleaned up after all connections closed: %d entries", ipEntries)
		}
	})
}

type stubAddrConn struct {
	net.Conn
	addr net.Addr
}

func (s stubAddrConn) RemoteAddr() net.Addr { return s.addr }

func TestListenerTryAcquireConcurrentMultiIP(t *testing.T) {
	srv := newMinimalTestServer(t, 10)
	l := NewListener(srv, discardLogger())
	l.maxConns = 8
	l.maxConnsPerIP = 2

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			c1, c2 := net.Pipe()
			defer c1.Close()
			defer c2.Close()
			raw := stubAddrConn{
				Conn: c1,
				addr: &net.TCPAddr{IP: net.IPv4(192, 0, 2, byte(idx%4+1)), Port: 10000 + idx},
			}
			if ip, ok := l.tryAcquireConn(raw); ok {
				time.Sleep(5 * time.Millisecond)
				l.releaseConn(raw, ip)
			}
		}(i)
	}
	wg.Wait()

	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.conns) != 0 || len(l.ipConns) != 0 {
		t.Fatalf("leaked entries after concurrent acquire/release: conns=%d ipConns=%d", len(l.conns), len(l.ipConns))
	}
}

func TestHandshakeRejectsLongAddressAndTrailingBytes(t *testing.T) {
	srv := newMinimalTestServer(t, 10)

	// 255-byte address must succeed.
	hOK := &handler{conn: NewConn(&recordingConn{}), srv: srv, log: discardLogger()}
	defer hOK.conn.Close()
	wOK := protocol.NewWriter(270).
		VarInt(protocol.ProtocolVersion).
		String(strings.Repeat("a", 255)).
		Uint16(25565).
		VarInt(protocol.NextStateStatus)
	if err := hOK.handleHandshake(protocol.Packet{ID: protocol.HandshakeID, Data: wOK.Bytes()}); err != nil {
		t.Fatalf("255-byte handshake address rejected: %v", err)
	}

	// 256-byte address must be rejected.
	hLong := &handler{conn: NewConn(&recordingConn{}), srv: srv, log: discardLogger()}
	defer hLong.conn.Close()
	wLong := protocol.NewWriter(280).
		VarInt(protocol.ProtocolVersion).
		String(strings.Repeat("a", 256)).
		Uint16(25565).
		VarInt(protocol.NextStateStatus)
	if err := hLong.handleHandshake(protocol.Packet{ID: protocol.HandshakeID, Data: wLong.Bytes()}); err == nil {
		t.Fatal("expected 256-byte handshake address to be rejected")
	}

	// Trailing bytes after next state must be rejected.
	hTrail := &handler{conn: NewConn(&recordingConn{}), srv: srv, log: discardLogger()}
	defer hTrail.conn.Close()
	wTrail := protocol.NewWriter(32).
		VarInt(protocol.ProtocolVersion).
		String("localhost").
		Uint16(25565).
		VarInt(protocol.NextStateStatus).
		Byte(0x42)
	if err := hTrail.handleHandshake(protocol.Packet{ID: protocol.HandshakeID, Data: wTrail.Bytes()}); err == nil {
		t.Fatal("expected handshake with trailing bytes to be rejected")
	}
}

func TestStatusRejectsDuplicateRequestAndClosesAfterPing(t *testing.T) {
	srv := newMinimalTestServer(t, 10)

	t.Run("duplicate_status_and_trailing_bytes", func(t *testing.T) {
		rec := &recordingConn{}
		h := &handler{conn: NewConn(rec), srv: srv, log: discardLogger()}
		defer h.conn.Close()
		h.conn.SetState(protocol.StateStatus)

		if err := h.handleStatus(protocol.Packet{ID: protocol.StatusRequestID, Data: []byte{0x01}}); err == nil {
			t.Fatal("expected trailing bytes in StatusRequest to be rejected")
		}
		if err := h.handleStatus(protocol.Packet{ID: protocol.StatusRequestID}); err != nil {
			t.Fatalf("first StatusRequest failed: %v", err)
		}
		if err := h.handleStatus(protocol.Packet{ID: protocol.StatusRequestID}); err == nil {
			t.Fatal("expected duplicate StatusRequest to be rejected")
		}
		badPing := protocol.NewWriter(10).Int64(123).Byte(0x99)
		if err := h.handleStatus(protocol.Packet{ID: protocol.PingRequestID, Data: badPing.Bytes()}); err == nil {
			t.Fatal("expected trailing bytes in PingRequest to be rejected")
		}
	})

	t.Run("serve_closes_connection_after_ping", func(t *testing.T) {
		cServer, cClient := net.Pipe()
		defer cClient.Close()

		h := &handler{conn: NewConn(cServer), srv: srv, log: discardLogger()}
		done := make(chan struct{})
		go func() {
			h.serve()
			close(done)
		}()

		hs := protocol.NewWriter(32).
			VarInt(protocol.ProtocolVersion).
			String("localhost").
			Uint16(25565).
			VarInt(protocol.NextStateStatus)
		if err := protocol.WritePacket(cClient, -1, protocol.HandshakeID, hs.Bytes()); err != nil {
			t.Fatalf("write handshake: %v", err)
		}
		if err := protocol.WritePacket(cClient, -1, protocol.StatusRequestID, nil); err != nil {
			t.Fatalf("write status request: %v", err)
		}
		br := bufio.NewReader(cClient)
		pkt, err := protocol.ReadPacket(br, -1)
		if err != nil || pkt.ID != protocol.StatusResponseID {
			t.Fatalf("read status response = (%+v, %v)", pkt, err)
		}

		pingW := protocol.NewWriter(8).Int64(424242)
		if err := protocol.WritePacket(cClient, -1, protocol.PingRequestID, pingW.Bytes()); err != nil {
			t.Fatalf("write ping: %v", err)
		}
		pong, err := protocol.ReadPacket(br, -1)
		if err != nil || pong.ID != protocol.PongResponseID {
			t.Fatalf("read pong = (%+v, %v)", pong, err)
		}

		// Server must close the connection right after sending Pong.
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("handler.serve did not exit after PingRequest/PongResponse")
		}
		expectConnClosed(t, cClient)
	})
}

func TestPhaseDeadlinesAbortStalledConnections(t *testing.T) {
	srv := newMinimalTestServer(t, 10)

	t.Run("handshake_status_slowloris_aborted", func(t *testing.T) {
		cServer, cClient := net.Pipe()
		defer cClient.Close()

		h := &handler{
			conn:                  NewConn(cServer),
			srv:                   srv,
			log:                   discardLogger(),
			handshakePhaseTimeout: 60 * time.Millisecond,
		}
		done := make(chan struct{})
		go func() {
			h.serve()
			close(done)
		}()

		// Send valid handshake to enter Status, then stall without finishing.
		hs := protocol.NewWriter(32).
			VarInt(protocol.ProtocolVersion).
			String("localhost").
			Uint16(25565).
			VarInt(protocol.NextStateStatus)
		if err := protocol.WritePacket(cClient, -1, protocol.HandshakeID, hs.Bytes()); err != nil {
			t.Fatalf("write handshake: %v", err)
		}
		// Trickle 1 byte (partial frame length) to simulate slowloris.
		time.Sleep(20 * time.Millisecond)
		_, _ = cClient.Write([]byte{0x05})

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("handshake/status slowloris connection was not aborted by phase deadline")
		}
	})

	t.Run("login_phase_deadline_aborted", func(t *testing.T) {
		cServer, cClient := net.Pipe()
		defer cClient.Close()

		h := &handler{
			conn:                  NewConn(cServer),
			srv:                   srv,
			log:                   discardLogger(),
			handshakePhaseTimeout: time.Second,
			loginPhaseTimeout:     60 * time.Millisecond,
		}
		done := make(chan struct{})
		go func() {
			h.serve()
			close(done)
		}()

		hs := protocol.NewWriter(32).
			VarInt(protocol.ProtocolVersion).
			String("localhost").
			Uint16(25565).
			VarInt(protocol.NextStateLogin)
		if err := protocol.WritePacket(cClient, -1, protocol.HandshakeID, hs.Bytes()); err != nil {
			t.Fatalf("write handshake: %v", err)
		}

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("stalled login connection was not aborted by login phase deadline")
		}
	})

	t.Run("config_phase_deadline_aborted", func(t *testing.T) {
		cServer, cClient := net.Pipe()
		defer cClient.Close()

		h := &handler{
			conn:                  NewConn(cServer),
			srv:                   srv,
			log:                   discardLogger(),
			handshakePhaseTimeout: time.Second,
			loginPhaseTimeout:     time.Second,
			configPhaseTimeout:    60 * time.Millisecond,
		}
		h.conn.SetState(protocol.StateConfiguration)
		done := make(chan struct{})
		go func() {
			h.serve()
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("stalled configuration connection was not aborted by config phase deadline")
		}
	})

	t.Run("play_state_stops_phase_timer", func(t *testing.T) {
		cServer, cClient := net.Pipe()
		defer cClient.Close()

		h := &handler{
			conn:                  NewConn(cServer),
			srv:                   srv,
			log:                   discardLogger(),
			handshakePhaseTimeout: 50 * time.Millisecond,
			configPhaseTimeout:    50 * time.Millisecond,
		}
		h.updatePhaseDeadline(protocol.StateConfiguration)
		if h.phaseTimer == nil {
			t.Fatal("expected phase timer to be armed in StateConfiguration")
		}
		h.updatePhaseDeadline(protocol.StatePlay)
		if h.phaseTimer != nil || h.phaseTimerGroup != phaseGroupNone {
			t.Fatal("expected phase timer to be cleared on entering StatePlay")
		}
		time.Sleep(80 * time.Millisecond)
		select {
		case <-h.conn.done:
			t.Fatal("connection was unexpectedly aborted after entering StatePlay")
		default:
		}
		_ = h.conn.Close()
	})
}

func TestRCONConnectionCapAndCloseOnAuthFailure(t *testing.T) {
	srv := newMinimalTestServer(t, 10)
	rconSrv, err := NewRCONServer(srv, "secret-pass", discardLogger())
	if err != nil {
		t.Fatalf("NewRCONServer: %v", err)
	}
	rconSrv.maxConns = 3
	rconSrv.maxConnsPerIP = 2
	rconSrv.authTimeout = 80 * time.Millisecond

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- rconSrv.ServeListener(ctx, ln) }()
	defer func() {
		cancel()
		<-done
	}()

	// 1. Per-IP cap (2) must reject the 3rd concurrent RCON connection immediately.
	c1, err := DialRCON(ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("DialRCON c1: %v", err)
	}
	if err := c1.Authenticate("secret-pass"); err != nil {
		t.Fatalf("c1 Authenticate: %v", err)
	}
	c2, err := DialRCON(ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("DialRCON c2: %v", err)
	}
	if err := c2.Authenticate("secret-pass"); err != nil {
		t.Fatalf("c2 Authenticate: %v", err)
	}

	raw3, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("dial raw3: %v", err)
	}
	defer raw3.Close()
	expectConnClosed(t, raw3)

	// Close c1 and c2 to free slots.
	_ = c1.Close()
	_ = c2.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rconSrv.mu.Lock()
		n := len(rconSrv.conns)
		rconSrv.mu.Unlock()
		if n == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// 2. Unauthenticated command execution must return ErrRCONAuthFailed AND close connection.
	unauth, err := DialRCON(ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("DialRCON unauth: %v", err)
	}
	defer unauth.Close()
	if _, err := unauth.Execute("list"); !errors.Is(err, ErrRCONAuthFailed) {
		t.Fatalf("unauth Execute = %v, want ErrRCONAuthFailed", err)
	}
	expectConnClosed(t, unauth.conn)

	// 3. Wrong password must return ErrRCONAuthFailed AND close connection.
	badAuth, err := DialRCON(ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("DialRCON badAuth: %v", err)
	}
	defer badAuth.Close()
	if err := badAuth.Authenticate("wrong"); !errors.Is(err, ErrRCONAuthFailed) {
		t.Fatalf("badAuth Authenticate = %v, want ErrRCONAuthFailed", err)
	}
	expectConnClosed(t, badAuth.conn)

	// 4. Idle unauthenticated RCON connection must be closed by authTimeout.
	idleRaw, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("dial idleRaw: %v", err)
	}
	defer idleRaw.Close()
	expectConnClosed(t, idleRaw)
}
