package server

import (
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

func TestConfigOpPermissionLevel(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	cfg.OpPermissionLevel = 2
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	if got := srv.OpPermissionLevel(); got != 2 {
		t.Fatalf("OpPermissionLevel() = %d, want 2", got)
	}
	if err := srv.GrantOp(Profile{Name: "Alice", UUID: OfflineUUID("Alice")}); err != nil {
		t.Fatalf("GrantOp: %v", err)
	}
	ops := srv.Ops()
	if len(ops) != 1 || ops[0].Level != 2 {
		t.Fatalf("Ops() after GrantOp = %+v, want Level=2", ops)
	}

	// Level-0 entries in SetOps also inherit OpPermissionLevel.
	srv.SetOps([]OpEntry{{Name: "Bob", Level: 0}, {Name: "Carol", Level: 4}})
	opsByName := make(map[string]int)
	for _, e := range srv.Ops() {
		opsByName[e.Name] = e.Level
	}
	if opsByName["Bob"] != 2 || opsByName["Carol"] != 4 {
		t.Fatalf("SetOps levels = %+v, want Bob=2 Carol=4", opsByName)
	}
}

func TestConfigForceGamemode(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.WorldDir = dir
	cfg.CompressionThreshold = -1
	cfg.Gamemode = "adventure"
	cfg.ForceGamemode = false

	srv1, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache(1): %v", err)
	}
	prof := Profile{Name: "ModeTester", UUID: OfflineUUID("ModeTester")}
	s1, err := srv1.RegisterPlayer(prof, nil)
	if err != nil {
		srv1.Close()
		t.Fatalf("RegisterPlayer(1): %v", err)
	}
	if err := srv1.SetPlayerGameMode(s1, GameModeCreative); err != nil {
		srv1.Close()
		t.Fatalf("SetPlayerGameMode: %v", err)
	}
	// Save playerdata with Creative mode and close.
	srv1.UnregisterPlayer(s1)
	srv1.Close()

	// Rejoin with ForceGamemode=false -> preserves Creative from playerdata.
	srv2, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache(2): %v", err)
	}
	s2, err := srv2.RegisterPlayer(prof, nil)
	if err != nil {
		srv2.Close()
		t.Fatalf("RegisterPlayer(2): %v", err)
	}
	if got := s2.Snapshot().GameMode; got != GameModeCreative {
		srv2.Close()
		t.Fatalf("ForceGamemode=false: got gamemode %d, want Creative (%d)", got, GameModeCreative)
	}
	srv2.UnregisterPlayer(s2)
	srv2.Close()

	// Rejoin with ForceGamemode=true -> forces DefaultGameMode (Adventure).
	cfg.ForceGamemode = true
	srv3, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache(3): %v", err)
	}
	defer srv3.Close()
	s3, err := srv3.RegisterPlayer(prof, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(3): %v", err)
	}
	if got := s3.Snapshot().GameMode; got != GameModeAdventure {
		t.Fatalf("ForceGamemode=true: got gamemode %d, want Adventure (%d)", got, GameModeAdventure)
	}
}

func TestConfigSpawnProtection(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	cfg.SpawnProtection = 8
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	sx, sy, sz, _ := srv.WorldSpawn()
	guest, err := srv.RegisterPlayer(Profile{Name: "Guest", UUID: OfflineUUID("Guest")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(Guest): %v", err)
	}
	op, err := srv.RegisterPlayer(Profile{Name: "Admin", UUID: OfflineUUID("Admin")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(Admin): %v", err)
	}

	// Vanilla rule: with no ops configured, spawn protection is inactive.
	if srv.IsBlockSpawnProtected(guest, world.DimensionOverworld, int(sx), int(sz)) {
		t.Fatal("expected spawn protection inactive when no ops are configured")
	}

	// Grant op to Admin -> spawn protection activates for non-ops in Overworld.
	if err := srv.GrantOp(op.Profile); err != nil {
		t.Fatalf("GrantOp: %v", err)
	}
	if !srv.IsBlockSpawnProtected(guest, world.DimensionOverworld, int(sx)+8, int(sz)-8) {
		t.Fatal("expected block on spawn protection boundary to be protected for non-op")
	}
	if srv.IsBlockSpawnProtected(guest, world.DimensionOverworld, int(sx)+9, int(sz)) {
		t.Fatal("expected block outside spawn protection radius to be editable")
	}
	if srv.IsBlockSpawnProtected(guest, world.DimensionNether, int(sx), int(sz)) {
		t.Fatal("expected spawn protection not to apply in the Nether")
	}
	if srv.IsBlockSpawnProtected(op, world.DimensionOverworld, int(sx), int(sz)) {
		t.Fatal("expected operator to bypass spawn protection")
	}

	// Verify HandlePlayerBlockBreakAction actually rejects non-op Creative break in spawn zone.
	stone, ok := world.BlockStateByName("minecraft:stone", nil)
	if !ok {
		t.Fatal("missing minecraft:stone block state")
	}
	bx, by, bz := int(sx), int(sy), int(sz)
	srv.Chunks().SetBlock(bx, by, bz, stone)
	srv.SetPlayerTransform(guest, float64(bx)+0.5, float64(by)+1, float64(bz)+0.5, 0, 0, true)
	srv.SetPlayerTransform(op, float64(bx)+0.5, float64(by)+1, float64(bz)+0.5, 0, 0, true)
	if broken, _ := srv.HandlePlayerBlockBreakAction(guest, bx, by, bz, PlayerActionStartDestroyBlock, 1); broken {
		t.Fatal("non-op broke block inside spawn protection")
	}
	if got := srv.Chunks().GetBlock(bx, by, bz); got != stone {
		t.Fatalf("protected block was modified: got %d want %d", got, stone)
	}
	if broken, _ := srv.HandlePlayerBlockBreakAction(op, bx, by, bz, PlayerActionStartDestroyBlock, 1); !broken {
		t.Fatal("op failed to break block inside spawn protection")
	}
}

func TestConfigMaxWorldSize(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	cfg.MaxWorldSize = 500
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	wb := srv.WorldBorder()
	if got := wb.AbsoluteMaxSize(); got != 500 {
		t.Fatalf("AbsoluteMaxSize() = %d, want 500", got)
	}
	if got := wb.Size(); got != 1000 {
		t.Fatalf("initial clamped border diameter = %v, want 1000", got)
	}
	wb.SetSize(5000)
	if got := wb.Size(); got != 1000 {
		t.Fatalf("SetSize(5000) = %v, want clamped 1000", got)
	}
	wb.SetCenter(2000, -2000)
	cx, cz := wb.Center()
	if cx != 500 || cz != -500 {
		t.Fatalf("SetCenter(2000,-2000) = (%v,%v), want (500,-500)", cx, cz)
	}
}

func TestConfigFunctionPermissionLevel(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	cfg.FunctionPermissionLevel = 2
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	if got := srv.FunctionPermissionLevel(); got != 2 {
		t.Fatalf("FunctionPermissionLevel() = %d, want 2", got)
	}
	if !srv.CanFunctionExecuteCommand("scoreboard players add #x test 1") {
		t.Fatal("level 2 function should allow scoreboard (level 2)")
	}
	if srv.CanFunctionExecuteCommand("op Alice") {
		t.Fatal("level 2 function must deny op (level 3)")
	}
	if srv.CanFunctionExecuteCommand("execute as @a run stop") {
		t.Fatal("level 2 function must deny execute ... run stop (level 4)")
	}

	cfgHigh := cfg
	cfgHigh.FunctionPermissionLevel = 4
	srvHigh, err := NewWithCache(cfgHigh, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache(high): %v", err)
	}
	defer srvHigh.Close()
	if !srvHigh.CanFunctionExecuteCommand("op Alice") || !srvHigh.CanFunctionExecuteCommand("stop") {
		t.Fatal("level 4 function should allow op and stop")
	}
}

func TestConfigPlayerIdleTimeout(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	cfg.CompressionThreshold = -1
	cfg.PlayerIdleTimeout = 5 // 5 minutes
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	if got := srv.PlayerIdleTimeout(); got != 5 {
		t.Fatalf("PlayerIdleTimeout() = %d, want 5", got)
	}

	var kicked bool
	session, err := srv.RegisterPlayer(Profile{Name: "IdleBob", UUID: OfflineUUID("IdleBob")}, func(id int32, _ []byte) error {
		if id == protocol.PlayDisconnect {
			kicked = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}

	now := time.Now()
	session.SetLastActivityAt(now.Add(-4 * time.Minute))
	if srv.IsPlayerIdleTimedOut(session, now) {
		t.Fatal("player idle 4m must not time out at 5m limit")
	}
	if srv.CheckAndKickIdlePlayer(session, now) {
		t.Fatal("CheckAndKickIdlePlayer must not kick before timeout")
	}

	session.SetLastActivityAt(now.Add(-6 * time.Minute))
	if !srv.IsPlayerIdleTimedOut(session, now) {
		t.Fatal("player idle 6m must time out at 5m limit")
	}
	if !srv.CheckAndKickIdlePlayer(session, now) {
		t.Fatal("CheckAndKickIdlePlayer returned false after timeout")
	}
	if !kicked {
		t.Fatal("expected PlayDisconnect packet on idle timeout kick")
	}
	if srv.PlayerCount() != 0 {
		t.Fatalf("expected kicked idle player to be unregistered, count=%d", srv.PlayerCount())
	}

	// Timeout <= 0 disables idle kicking.
	srv.SetPlayerIdleTimeout(0)
	s2, err := srv.RegisterPlayer(Profile{Name: "StayBob", UUID: OfflineUUID("StayBob")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer(2): %v", err)
	}
	s2.SetLastActivityAt(now.Add(-2 * time.Hour))
	if srv.CheckAndKickIdlePlayer(s2, now) {
		t.Fatal("disabled PlayerIdleTimeout (0) must not kick")
	}
}
