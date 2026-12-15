package network

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func TestDispatchRateLimitsAcrossAllPhases(t *testing.T) {
	srv := newMinimalTestServer(t, 10)
	now := time.Now()

	t.Run("handshaking_cap_1", func(t *testing.T) {
		h := &handler{conn: NewConn(&recordingConn{}), srv: srv, log: discardLogger()}
		defer h.conn.Close()
		if err := h.checkPacketRateLimitForState(protocol.StateHandshaking, now); err != nil {
			t.Fatalf("1st handshake packet failed: %v", err)
		}
		if err := h.checkPacketRateLimitForState(protocol.StateHandshaking, now); !errors.Is(err, ErrPacketRateLimitExceeded) {
			t.Fatalf("2nd handshake packet err = %v, want ErrPacketRateLimitExceeded", err)
		}
	})

	t.Run("status_cap_2_resets_after_handshake", func(t *testing.T) {
		rec := &recordingConn{}
		h := &handler{conn: NewConn(rec), srv: srv, log: discardLogger()}
		defer h.conn.Close()
		// Handshake (1) -> Status (1, 2) must succeed; 3rd Status packet must fail.
		if err := h.checkPacketRateLimitForState(protocol.StateHandshaking, now); err != nil {
			t.Fatalf("handshake packet: %v", err)
		}
		for i := 0; i < statusRateLimitPerSec; i++ {
			if err := h.checkPacketRateLimitForState(protocol.StateStatus, now); err != nil {
				t.Fatalf("status packet %d: %v", i+1, err)
			}
		}
		if err := h.checkPacketRateLimitForState(protocol.StateStatus, now); !errors.Is(err, ErrPacketRateLimitExceeded) {
			t.Fatalf("3rd status packet err = %v, want ErrPacketRateLimitExceeded", err)
		}
	})

	t.Run("login_cap_8_sends_login_disconnect", func(t *testing.T) {
		rec := &recordingConn{}
		h := &handler{conn: NewConn(rec), srv: srv, log: discardLogger()}
		defer h.conn.Close()
		h.conn.SetState(protocol.StateLogin)
		for i := 0; i < loginRateLimitPerSec; i++ {
			if err := h.checkPacketRateLimitForState(protocol.StateLogin, now); err != nil {
				t.Fatalf("login packet %d: %v", i+1, err)
			}
		}
		if err := h.checkPacketRateLimitForState(protocol.StateLogin, now); !errors.Is(err, ErrPacketRateLimitExceeded) {
			t.Fatalf("9th login packet err = %v, want ErrPacketRateLimitExceeded", err)
		}
		pkts := rec.take(t)
		if countPackets(pkts, protocol.LoginDisconnectID) != 1 {
			t.Fatalf("expected LoginDisconnectID on login rate limit, got %+v", pkts)
		}
	})

	t.Run("config_cap_64_sends_config_disconnect", func(t *testing.T) {
		rec := &recordingConn{}
		h := &handler{conn: NewConn(rec), srv: srv, log: discardLogger()}
		defer h.conn.Close()
		h.conn.SetState(protocol.StateConfiguration)
		for i := 0; i < configRateLimitPerSec; i++ {
			if err := h.dispatch(protocol.Packet{ID: protocol.ConfigPong, Data: protocol.NewWriter(4).Int32(int32(i)).Bytes()}); err != nil {
				t.Fatalf("config packet %d: %v", i+1, err)
			}
		}
		err := h.dispatch(protocol.Packet{ID: protocol.ConfigPong, Data: protocol.NewWriter(4).Int32(999).Bytes()})
		if !errors.Is(err, ErrPacketRateLimitExceeded) {
			t.Fatalf("65th config packet err = %v, want ErrPacketRateLimitExceeded", err)
		}
		pkts := rec.take(t)
		if countPackets(pkts, protocol.ConfigDisconnect) != 1 {
			t.Fatalf("expected ConfigDisconnect on config rate limit, got %+v", pkts)
		}
	})

	t.Run("play_default_500_when_config_zero_and_disabled_when_negative", func(t *testing.T) {
		rec := &recordingConn{}
		h := &handler{conn: NewConn(rec), srv: srv, log: discardLogger()}
		defer h.conn.Close()
		h.conn.SetState(protocol.StatePlay)
		if got := h.effectivePlayRateLimit(); got != defaultPlayRateLimit {
			t.Fatalf("effectivePlayRateLimit() = %d, want %d", got, defaultPlayRateLimit)
		}
		for i := 0; i < defaultPlayRateLimit; i++ {
			if err := h.checkPacketRateLimitForState(protocol.StatePlay, now); err != nil {
				t.Fatalf("play packet %d: %v", i+1, err)
			}
		}
		if err := h.checkPacketRateLimitForState(protocol.StatePlay, now); !errors.Is(err, ErrPacketRateLimitExceeded) {
			t.Fatalf("501st play packet err = %v, want ErrPacketRateLimitExceeded", err)
		}
		pkts := rec.take(t)
		if countPackets(pkts, protocol.PlayDisconnect) != 1 {
			t.Fatalf("expected PlayDisconnect on play rate limit, got %+v", pkts)
		}

		// Negative limit explicitly disables packet rate limiting across all phases.
		hDisabled := &handler{conn: NewConn(&recordingConn{}), srv: srv, log: discardLogger(), rateLimitMaxPerSec: -1}
		defer hDisabled.conn.Close()
		for i := 0; i < 600; i++ {
			if err := hDisabled.checkPacketRateLimitForState(protocol.StatePlay, now); err != nil {
				t.Fatalf("disabled rate limit failed at %d: %v", i+1, err)
			}
		}
		for i := 0; i < 20; i++ {
			if err := hDisabled.checkPacketRateLimitForState(protocol.StateLogin, now); err != nil {
				t.Fatalf("disabled login rate limit failed at %d: %v", i+1, err)
			}
		}
	})
}

func TestListenerServeConnEnablesChatRateLimitAndExemptsOps(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.MaxPlayers = 10
	srv, err := server.NewWithCache(cfg, world.NewCache(int32(cfg.CompressionThreshold), world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	defer srv.Close()
	opProfile := server.Profile{Name: "OpPlayer", UUID: server.OfflineUUID("OpPlayer")}
	_ = srv.GrantOp(opProfile)

	listener := NewListener(srv, discardLogger())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- listener.ServeListener(ctx, ln) }()
	defer func() {
		cancel()
		<-done
	}()

	joinAndSpam := func(t *testing.T, name string, expectDisconnect bool) {
		t.Helper()
		raw, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatalf("dial %s: %v", name, err)
		}
		defer raw.Close()
		_ = raw.SetDeadline(time.Now().Add(5 * time.Second))

		c := NewConn(raw)
		defer c.Close()
		runE2ELoginAndConfiguration(t, c, name, 2)

		// Wait until PlayLogin arrives so session registration is complete.
		for {
			pkt, err := c.ReadPacket()
			if err != nil {
				t.Fatalf("%s waiting for PlayLogin: %v", name, err)
			}
			if pkt.ID == protocol.PlayLogin {
				break
			}
		}

		const burst = 12
		for i := 0; i < burst; i++ {
			msg := server.EncodeServerboundChatPacket(server.ServerboundChatMessage{
				Message: "spam-check",
			})
			if err := c.Send(protocol.PlayChatMessage, msg); err != nil {
				if expectDisconnect {
					return
				}
				t.Fatalf("%s send chat #%d failed: %v", name, i+1, err)
			}
		}

		seenEchoes := 0
		for {
			pkt, err := c.ReadPacket()
			if err != nil {
				if expectDisconnect {
					return
				}
				t.Fatalf("%s unexpectedly closed after %d echoes: %v", name, seenEchoes, err)
			}
			if pkt.ID == protocol.PlayDisconnect {
				if expectDisconnect {
					return
				}
				t.Fatalf("%s unexpectedly received PlayDisconnect", name)
			}
			if pkt.ID == protocol.PlaySystemChat && bytes.Contains(pkt.Data, []byte("spam-check")) {
				seenEchoes++
				if !expectDisconnect && seenEchoes >= burst {
					return
				}
			}
		}
	}

	joinAndSpam(t, "RegularUser", true)
	joinAndSpam(t, "OpPlayer", false)
}
