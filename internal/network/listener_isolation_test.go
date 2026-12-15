package network

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func startIsolatedTestListener(t *testing.T, seed int64) (*server.Server, *Listener, string, context.CancelFunc, <-chan error) {
	t.Helper()
	port := freeLocalPort(t)
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.Host = "127.0.0.1"
	cfg.Port = port
	cfg.WorldSeed = seed
	cfg.CompressionThreshold = -1
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("server.NewWithCache: %v", err)
	}
	t.Cleanup(func() { srv.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	ln := NewListener(srv, slog.New(slog.NewTextHandler(io.Discard, nil)))
	errCh := make(chan error, 1)
	go func() {
		errCh <- ln.ListenAndServe(ctx)
	}()

	addr := fmt.Sprintf("127.0.0.1:%d", port)
	return srv, ln, addr, cancel, errCh
}

func joinIsolatedClient(t *testing.T, addr, name string) *Conn {
	t.Helper()
	c := dialServerWithRetry(t, addr)
	_ = runE2ELoginAndConfiguration(t, c, name, 2)

	var sawLogin, sawCommands bool
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && (!sawLogin || !sawCommands) {
		pkt, err := c.ReadPacket()
		if err != nil {
			_ = c.Close()
			t.Fatalf("join %s: read initial play packet: %v", name, err)
		}
		switch pkt.ID {
		case protocol.PlayLogin:
			sawLogin = true
		case protocol.PlayCommands:
			sawCommands = true
		}
	}
	if !sawLogin || !sawCommands {
		_ = c.Close()
		t.Fatalf("join %s incomplete: login=%v commands=%v", name, sawLogin, sawCommands)
	}
	return c
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestMultiListenerConcurrentIsolation(t *testing.T) {
	srv1, ln1, addr1, cancel1, errCh1 := startIsolatedTestListener(t, 1001)
	defer cancel1()
	srv2, ln2, addr2, cancel2, errCh2 := startIsolatedTestListener(t, 2002)
	defer cancel2()

	// 1. Per-Listener RSA keypairs are generated independently without sharing state.
	var (
		pub1, pub2 []byte
		err1, err2 error
		keyWG      sync.WaitGroup
	)
	keyWG.Add(2)
	go func() {
		defer keyWG.Done()
		_, pub1, err1 = ln1.serverKeyPair()
	}()
	go func() {
		defer keyWG.Done()
		_, pub2, err2 = ln2.serverKeyPair()
	}()
	keyWG.Wait()
	if err1 != nil || err2 != nil {
		t.Fatalf("serverKeyPair errors: ln1=%v ln2=%v", err1, err2)
	}
	if bytes.Equal(pub1, pub2) {
		t.Fatal("expected distinct per-Listener RSA public keys, got identical keys")
	}

	// 2. Connect real clients concurrently to both independent Listeners.
	var (
		c1, c2 *Conn
		joinWG sync.WaitGroup
	)
	joinWG.Add(2)
	go func() {
		defer joinWG.Done()
		c1 = joinIsolatedClient(t, addr1, "Alice1")
	}()
	go func() {
		defer joinWG.Done()
		c2 = joinIsolatedClient(t, addr2, "Bob2")
	}()
	joinWG.Wait()
	defer func() {
		if c1 != nil {
			_ = c1.Close()
		}
		if c2 != nil {
			_ = c2.Close()
		}
	}()

	sess1 := srv1.PlayerByName("Alice1")
	sess2 := srv2.PlayerByName("Bob2")
	if sess1 == nil || sess2 == nil {
		t.Fatalf("missing player sessions: sess1=%v sess2=%v", sess1, sess2)
	}

	// 3. Horizontal collision state is isolated per handler/Listener/server.
	if err := c1.SendWriter(protocol.PlayMoveStatusOnly, protocol.NewWriter(1).Byte(MovePlayerFlagHorizontalCollision)); err != nil {
		t.Fatalf("c1 PlayMoveStatusOnly: %v", err)
	}
	if err := c2.SendWriter(protocol.PlayMoveStatusOnly, protocol.NewWriter(1).Byte(MovePlayerFlagOnGround)); err != nil {
		t.Fatalf("c2 PlayMoveStatusOnly: %v", err)
	}
	waitUntil(t, 3*time.Second, "sess1 horizontalCollision=true", func() bool {
		return ln1.PlayerHorizontalCollision(sess1) && PlayerHorizontalCollision(sess1)
	})
	if ln2.PlayerHorizontalCollision(sess2) || PlayerHorizontalCollision(sess2) {
		t.Fatal("expected sess2 horizontalCollision to remain false")
	}
	if ln2.PlayerHorizontalCollision(sess1) || ln1.PlayerHorizontalCollision(sess2) {
		t.Fatal("cross-listener PlayerHorizontalCollision lookup leaked across listeners")
	}

	// 4. Concurrent per-server command state (autosave, stopwatch, random, waypoint)
	// never leaks or contends across independent servers.
	wpID := [16]byte{1, 2, 3, 4}

	var stateWG sync.WaitGroup
	stateWG.Add(2)
	go func() {
		defer stateWG.Done()
		for i := 0; i < 20; i++ {
			SetServerAutoSaveEnabled(srv1, false)
			setWaypointIcon(srv1, wpID, WaypointIcon{Style: "custom:srv1", HasColor: true, ColorRGB: 0x112233})
			_ = ExecuteCommand(srv1, nil, "/random reset minecraft:iso 42 false false")
			_ = ExecuteCommand(srv1, nil, "/random value 1..1000 minecraft:iso")
		}
		_ = ExecuteCommand(srv1, nil, "/stopwatch create iso:lap")
	}()
	go func() {
		defer stateWG.Done()
		for i := 0; i < 20; i++ {
			_ = IsServerAutoSaveEnabled(srv2)
			_ = getWaypointIcon(srv2, wpID)
			_ = ExecuteCommand(srv2, nil, "/random reset minecraft:iso 99 false false")
			_ = ExecuteCommand(srv2, nil, "/random value 1..1000 minecraft:iso")
		}
	}()
	stateWG.Wait()

	if IsServerAutoSaveEnabled(srv1) {
		t.Fatal("expected srv1 autosave disabled")
	}
	if !IsServerAutoSaveEnabled(srv2) {
		t.Fatal("expected srv2 autosave to remain enabled")
	}
	if got := getWaypointIcon(srv1, wpID); got.Style != "custom:srv1" || got.ColorRGB != 0x112233 {
		t.Fatalf("srv1 waypoint icon = %+v, want custom:srv1/#112233", got)
	}
	if got := getWaypointIcon(srv2, wpID); got.Style != DefaultWaypointStyle || got.HasColor {
		t.Fatalf("srv2 waypoint icon = %+v, want default (isolated from srv1)", got)
	}
	if got := ExecuteCommand(srv2, nil, "/stopwatch query iso:lap"); got != "Stopwatch iso:lap does not exist" {
		t.Fatalf("srv2 saw srv1 stopwatch: %q", got)
	}

	// 5. Reconfiguring srv1 only transitions ln1's player, not ln2's player.
	if got := ReconfigureServerPlayers(srv1); got != 1 {
		t.Fatalf("ReconfigureServerPlayers(srv1) = %d, want 1", got)
	}
	sawStartConfig1 := false
	deadline1 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline1) && !sawStartConfig1 {
		pkt, err := c1.ReadPacket()
		if err != nil {
			t.Fatalf("c1 awaiting PlayStartConfiguration: %v", err)
		}
		if pkt.ID == protocol.PlayStartConfiguration {
			sawStartConfig1 = true
		}
	}
	if !sawStartConfig1 {
		t.Fatal("c1 did not receive PlayStartConfiguration")
	}

	// Verify ln2's handler is NOT reconfiguring.
	for _, h := range ln2.snapshotPlayHandlers() {
		if h.isReconfiguring() || h.IsReconfigurationPending() {
			t.Fatal("ln2 handler unexpectedly marked reconfiguring after srv1 reconfigure")
		}
	}

	// 6. Shutting down ln1 cleans up ln1's active handlers and session collision state
	// while ln2 continues serving normally.
	_ = c1.Close()
	c1 = nil
	cancel1()
	if err := <-errCh1; err != nil {
		t.Fatalf("ln1 shutdown error: %v", err)
	}
	if got := len(ln1.snapshotPlayHandlers()); got != 0 {
		t.Fatalf("ln1 still tracks %d play handlers after shutdown", got)
	}
	if PlayerHorizontalCollision(sess1) {
		t.Fatal("sess1 horizontalCollision leaked after ln1 shutdown")
	}

	// ln2 must still process packets and reconfigure cleanly.
	if err := c2.SendWriter(protocol.PlayMoveStatusOnly, protocol.NewWriter(1).Byte(MovePlayerFlagHorizontalCollision)); err != nil {
		t.Fatalf("c2 PlayMoveStatusOnly after ln1 shutdown: %v", err)
	}
	waitUntil(t, 3*time.Second, "sess2 horizontalCollision=true after ln1 shutdown", func() bool {
		return ln2.PlayerHorizontalCollision(sess2) && PlayerHorizontalCollision(sess2)
	})
	if got := ReconfigureServerPlayers(srv2); got != 1 {
		t.Fatalf("ReconfigureServerPlayers(srv2) = %d, want 1", got)
	}

	_ = c2.Close()
	c2 = nil
	cancel2()
	if err := <-errCh2; err != nil {
		t.Fatalf("ln2 shutdown error: %v", err)
	}
	if got := len(ln2.snapshotPlayHandlers()); got != 0 {
		t.Fatalf("ln2 still tracks %d play handlers after shutdown", got)
	}
}

func TestServerNetStatePrunedOnListenerShutdown(t *testing.T) {
	srv, ln, addr, cancel, errCh := startIsolatedTestListener(t, 3003)
	c := joinIsolatedClient(t, addr, "PruneTester")

	if peekServerNetState(srv) == nil {
		t.Fatal("expected serverNetState to exist while listener is active")
	}
	if err := c.SendWriter(protocol.PlayMoveStatusOnly, protocol.NewWriter(1).Byte(MovePlayerFlagHorizontalCollision)); err != nil {
		t.Fatalf("send PlayMoveStatusOnly: %v", err)
	}
	sess := srv.PlayerByName("PruneTester")
	if sess == nil {
		t.Fatal("PruneTester session missing")
	}
	waitUntil(t, 3*time.Second, "PruneTester horizontalCollision=true", func() bool {
		return ln.PlayerHorizontalCollision(sess)
	})

	_ = c.Close()
	cancel()
	if err := <-errCh; err != nil {
		t.Fatalf("listener shutdown error: %v", err)
	}
	if st := peekServerNetState(srv); st != nil {
		t.Fatalf("expected serverNetState to be pruned after clean listener shutdown, still present: %+v", st)
	}
}
