package network

import (
	"log/slog"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/server"
	"regionio/internal/world"
)

func TestNetworkConfigFunctionPermissionLevelEnforcement(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	cfg.FunctionPermissionLevel = 2
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	// Register a function that tries both a level-3 admin command (op) and a level-2 command (scoreboard).
	srv.RegisterFunction("demo:perm_check", []string{
		"op Victim",
		"scoreboard objectives add fn_ok dummy",
		"scoreboard players set #x fn_ok 7",
	})
	op, err := srv.RegisterPlayer(server.Profile{Name: "OpRunner", UUID: server.OfflineUUID("OpRunner")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.GrantOp(op.Profile)

	_ = ExecuteCommand(srv, op, "/function demo:perm_check")
	if srv.IsOp("Victim") {
		t.Fatal("function at FunctionPermissionLevel=2 must NOT execute /op (level 3)")
	}
	if score, ok := srv.GetScore("#x", "fn_ok"); !ok || score != 7 {
		t.Fatalf("function at FunctionPermissionLevel=2 should still run level-2 scoreboard, got ok=%v score=%d", ok, score)
	}
}

func TestNetworkConfigSpawnProtectionBlocksUseItemOnPlacement(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	cfg.SpawnProtection = 8
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	op, err := srv.RegisterPlayer(server.Profile{Name: "SpawnOp", UUID: server.OfflineUUID("SpawnOp")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(op): %v", err)
	}
	if err := srv.GrantOp(op.Profile); err != nil {
		t.Fatalf("GrantOp: %v", err)
	}

	rec := &recordingConn{}
	guest, err := srv.RegisterPlayer(server.Profile{Name: "SpawnGuest", UUID: server.OfflineUUID("SpawnGuest")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(guest): %v", err)
	}
	sx, sy, sz, _ := srv.WorldSpawn()
	srv.SetPlayerTransform(guest, float64(sx)+0.5, float64(sy)+1, float64(sz)+0.5, 0, 0, true)
	guest.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:stone", 16))

	h := &handler{
		conn:    NewConn(rec),
		srv:     srv,
		session: guest,
		log:     slog.Default(),
	}

	// Build ServerboundUseItemOn packet placing against top of (sx, sy-1, sz) -> target (sx, sy, sz).
	w := protocol.NewWriter(64)
	w.VarInt(server.HandMain)
	w.Position(int(sx), int(sy)-1, int(sz))
	w.VarInt(1) // UP
	w.Float32(0.5).Float32(1.0).Float32(0.5)
	w.Bool(false) // inside
	w.Bool(false) // worldBorderHit
	w.VarInt(1)   // sequence
	if err := h.handleUseItemOn(protocol.Packet{ID: protocol.PlayUseItemOn, Data: w.Bytes()}); err != nil {
		t.Fatalf("handleUseItemOn: %v", err)
	}
	if got := srv.Chunks().GetBlock(int(sx), int(sy), int(sz)); got != world.StateAir {
		t.Fatalf("non-op placed block inside spawn protection: state=%d want air", got)
	}
}

func TestNetworkConfigPlayerIdleTimeoutActivityReset(t *testing.T) {
	cfg := server.DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	cfg.PlayerIdleTimeout = 1 // 1 minute
	srv, err := server.NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	session, err := srv.RegisterPlayer(server.Profile{Name: "Mover", UUID: server.OfflineUUID("Mover")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	oldTime := time.Now().Add(-2 * time.Minute)
	session.SetLastActivityAt(oldTime)
	if !srv.IsPlayerIdleTimedOut(session, time.Now()) {
		t.Fatal("expected player to be timed out before moving")
	}

	h := &handler{srv: srv, session: session, log: slog.Default()}
	if err := h.onPlayerMove(1.5, float64(world.FlatSurfaceY+1), 1.5, 45, 0, true); err != nil {
		t.Fatalf("onPlayerMove: %v", err)
	}
	if srv.IsPlayerIdleTimedOut(session, time.Now()) {
		t.Fatal("expected onPlayerMove to reset player idle timeout")
	}
}
