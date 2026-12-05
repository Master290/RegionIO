package server

import (
	"context"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

func newAntiCheatTestServer(t *testing.T, modifyCfg func(*Config)) *Server {
	t.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	if modifyCfg != nil {
		modifyCfg(&cfg)
	}
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	t.Cleanup(func() { srv.Close() })
	return srv
}

func TestAntiCheatFlightDetectionAndExemptions(t *testing.T) {
	srv := newAntiCheatTestServer(t, nil)
	var disconnectCount int
	var lastDisconnectBody []byte
	send := func(id int32, body []byte) error {
		if id == protocol.PlayDisconnect {
			disconnectCount++
			lastDisconnectBody = append([]byte(nil), body...)
		}
		return nil
	}
	player, err := srv.RegisterPlayer(Profile{Name: "Hoverer", UUID: OfflineUUID("Hoverer")}, send)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	hoverY := float64(world.FlatSurfaceY + 12)
	srv.SetPlayerTransform(player, 8.5, hoverY, 8.5, 0, 0, false)

	// 1. Hovering 79 ticks must NOT trigger kick; 80th tick MUST trigger kick.
	for i := 1; i < MaxFloatingTicks; i++ {
		res := srv.StepPlayerAntiFlight(player, hoverY, hoverY, false)
		if !res.Floating || res.FloatingTicks != i || res.ShouldKickForFlying {
			t.Fatalf("tick %d: got %+v, want Floating=true FloatingTicks=%d ShouldKick=false", i, res, i)
		}
	}
	res80 := srv.StepPlayerAntiFlight(player, hoverY, hoverY, false)
	if !res80.ShouldKickForFlying || res80.FloatingTicks != MaxFloatingTicks {
		t.Fatalf("tick %d: got %+v, want ShouldKickForFlying=true FloatingTicks=%d", MaxFloatingTicks, res80, MaxFloatingTicks)
	}

	// 2. Landing resets immediately.
	landRes := srv.StepPlayerAntiFlight(player, hoverY, hoverY, true)
	if landRes.Floating || landRes.FloatingTicks != 0 || landRes.ShouldKickForFlying {
		t.Fatalf("landing should reset floating ticks, got %+v", landRes)
	}

	// 3. Falling faster than HoverMinDeltaY (-0.03125) resets floating ticks.
	_ = srv.StepPlayerAntiFlight(player, hoverY, hoverY, false)
	if got := srv.PlayerFloatingTicks(player); got != 1 {
		t.Fatalf("expected 1 floating tick before fall, got %d", got)
	}
	fallRes := srv.StepPlayerAntiFlight(player, hoverY, hoverY-0.1, false)
	if fallRes.Floating || fallRes.FloatingTicks != 0 {
		t.Fatalf("falling should reset floating ticks, got %+v", fallRes)
	}

	// 4. Teleport acknowledgement resets floating ticks immediately.
	for i := 0; i < 40; i++ {
		_ = srv.StepPlayerAntiFlight(player, hoverY, hoverY, false)
	}
	if srv.PlayerFloatingTicks(player) != 40 {
		t.Fatalf("expected 40 floating ticks, got %d", srv.PlayerFloatingTicks(player))
	}
	tpID := player.NextTeleportID()
	player.AcknowledgeTeleport(tpID)
	afterAck := srv.StepPlayerAntiFlight(player, hoverY, hoverY, false)
	if afterAck.FloatingTicks != 0 || afterAck.ShouldKickForFlying {
		t.Fatalf("teleport ack should reset floating ticks, got %+v", afterAck)
	}

	// 5. Creative and Spectator modes exempt.
	_ = srv.SetPlayerGameMode(player, GameModeCreative)
	for i := 0; i < 90; i++ {
		if r := srv.StepPlayerAntiFlight(player, hoverY, hoverY, false); r.ShouldKickForFlying || r.FloatingTicks != 0 {
			t.Fatalf("creative player must be exempt, got %+v", r)
		}
	}
	_ = srv.SetPlayerGameMode(player, GameModeSpectator)
	for i := 0; i < 90; i++ {
		if r := srv.StepPlayerAntiFlight(player, hoverY, hoverY, false); r.ShouldKickForFlying || r.FloatingTicks != 0 {
			t.Fatalf("spectator player must be exempt, got %+v", r)
		}
	}
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)

	// 6. Elytra gliding, Levitation, and Slow Falling exempt.
	player.SetInventorySlot(ArmorSlotChest, world.NewNamedItemStack("minecraft:elytra", 1))
	if !srv.StartPlayerFallFlying(player) {
		t.Fatal("StartPlayerFallFlying failed")
	}
	for i := 0; i < 90; i++ {
		if r := srv.StepPlayerAntiFlight(player, hoverY, hoverY, false); r.ShouldKickForFlying {
			t.Fatalf("elytra player must be exempt, got %+v", r)
		}
	}
	srv.StopPlayerFallFlying(player)
	player.SetInventorySlot(ArmorSlotChest, world.ItemStack{})

	srv.ApplyPlayerEffect(player, NewStatusEffectInstance(EffectLevitation, 200, 0))
	for i := 0; i < 90; i++ {
		if r := srv.StepPlayerAntiFlight(player, hoverY, hoverY+0.05, false); r.ShouldKickForFlying {
			t.Fatalf("levitation player must be exempt, got %+v", r)
		}
	}
	srv.RemovePlayerEffect(player, EffectLevitation)

	srv.ApplyPlayerEffect(player, NewStatusEffectInstance(EffectSlowFalling, 200, 0))
	for i := 0; i < 90; i++ {
		if r := srv.StepPlayerAntiFlight(player, hoverY, hoverY-0.01, false); r.ShouldKickForFlying {
			t.Fatalf("slow falling player must be exempt, got %+v", r)
		}
	}
	srv.RemovePlayerEffect(player, EffectSlowFalling)

	// 7. Exempt blocks/fluids (water, lava, cobweb, ladder, vine, scaffolding, bubble column).
	cache := srv.PlayerChunks(player)
	exemptBlocks := []string{
		"minecraft:water",
		"minecraft:lava",
		"minecraft:cobweb",
		"minecraft:ladder",
		"minecraft:vine",
		"minecraft:scaffolding",
		"minecraft:bubble_column",
	}
	bx, by, bz := 8, int(hoverY), 8
	for _, blockName := range exemptBlocks {
		st, ok := world.BlockStateByName(blockName, nil)
		if !ok {
			t.Fatalf("BlockStateByName(%q) not found", blockName)
		}
		cache.SetBlock(bx, by, bz, st)
		for i := 0; i < 90; i++ {
			if r := srv.StepPlayerAntiFlight(player, hoverY, hoverY, false); r.ShouldKickForFlying {
				t.Fatalf("player in %s must be exempt, got %+v", blockName, r)
			}
		}
		cache.SetBlock(bx, by, bz, world.StateAir)
	}

	// 8. Mounted in a vehicle (boat) is exempt.
	boatID, boat := srv.SpawnVehicle(world.DimensionOverworld, EntityTypeOakBoat, 8.5, hoverY, 8.5, 0)
	if boat == nil || boatID <= 0 {
		t.Fatal("SpawnVehicle returned nil")
	}
	if _, ok := srv.MountPlayerOnVehicle(player, boatID); !ok {
		t.Fatal("MountPlayerOnVehicle failed")
	}
	for i := 0; i < 90; i++ {
		if r := srv.StepPlayerAntiFlight(player, hoverY, hoverY, false); r.ShouldKickForFlying {
			t.Fatalf("mounted boat player must be exempt, got %+v", r)
		}
	}
	srv.DismountPlayerVehicle(player)

	// 9. allow-flight=true exempts and resets.
	for i := 0; i < 20; i++ {
		_ = srv.StepPlayerAntiFlight(player, hoverY, hoverY, false)
	}
	srv.SetAllowFlight(true)
	if srv.PlayerFloatingTicks(player) != 0 {
		t.Fatalf("SetAllowFlight(true) should reset floating ticks, got %d", srv.PlayerFloatingTicks(player))
	}
	for i := 0; i < 90; i++ {
		if r := srv.StepPlayerAntiFlight(player, hoverY, hoverY, false); r.ShouldKickForFlying {
			t.Fatalf("allow-flight=true must not kick, got %+v", r)
		}
	}
	srv.SetAllowFlight(false)

	// 10. 20-TPS TickAllPlayersAntiFlight kicks stationary hovering player at 80 ticks.
	srv.SetPlayerTransform(player, 8.5, hoverY, 8.5, 0, 0, false)
	_ = srv.StepPlayerAntiFlight(player, hoverY, hoverY, false) // tick 1 (sets clientIsFloating=true, movedSinceLastTick=true)
	if kicked := srv.TickAllPlayersAntiFlight(); kicked != 0 {
		t.Fatalf("first tick after move should not double-count or kick, kicked=%d", kicked)
	}
	for tick := 2; tick < MaxFloatingTicks; tick++ {
		if kicked := srv.TickAllPlayersAntiFlight(); kicked != 0 {
			t.Fatalf("unexpected kick at tick %d", tick)
		}
	}
	if kicked := srv.TickAllPlayersAntiFlight(); kicked != 1 {
		t.Fatalf("expected kick on tick %d, got kicked=%d", MaxFloatingTicks, kicked)
	}
	if disconnectCount != 1 || !strings.Contains(string(lastDisconnectBody), "multiplayer.disconnect.flying") {
		t.Fatalf("expected 1 PlayDisconnect(multiplayer.disconnect.flying), got count=%d body=%q", disconnectCount, string(lastDisconnectBody))
	}
}

func TestAntiCheatReachAndMoveStepValidation(t *testing.T) {
	srv := newAntiCheatTestServer(t, nil)
	player, err := srv.RegisterPlayer(Profile{Name: "Validator", UUID: OfflineUUID("Validator")}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	srv.SetPlayerTransform(player, 10.0, 65.0, 10.0, 0, 0, true)

	// Reach validation: Survival = 6.0 + 0.5 margin; Creative = 7.0 + 0.5 margin.
	if !srv.ValidatePlayerInteractReach(player, 16.0, 65.0, 10.0) {
		t.Fatal("expected 6.0-block survival reach to be valid")
	}
	if srv.ValidatePlayerInteractReach(player, 17.0, 65.0, 10.0) {
		t.Fatal("expected 7.0-block survival reach to be rejected")
	}
	if srv.ValidatePlayerInteractReach(player, math.NaN(), 65.0, 10.0) {
		t.Fatal("expected NaN target reach to be rejected")
	}
	_ = srv.SetPlayerGameMode(player, GameModeCreative)
	if !srv.ValidatePlayerInteractReach(player, 17.0, 65.0, 10.0) {
		t.Fatal("expected 7.0-block creative reach to be valid")
	}
	if srv.ValidatePlayerInteractReach(player, 18.0, 65.0, 10.0) {
		t.Fatal("expected 8.0-block creative reach to be rejected")
	}

	// Move step validation: Survival caps at 100 blocks/step; Elytra up to 300; Creative exempt.
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	if !srv.ValidatePlayerMoveStep(player, 10, 65, 10, 15, 65, 10) {
		t.Fatal("expected normal 5-block step to be valid")
	}
	if srv.ValidatePlayerMoveStep(player, 10, 65, 10, 200, 65, 10) {
		t.Fatal("expected 190-block survival jump to be rejected")
	}
	if srv.ValidatePlayerMoveStep(player, 10, 65, 10, math.Inf(1), 65, 10) {
		t.Fatal("expected +Inf move to be rejected")
	}
	player.SetInventorySlot(ArmorSlotChest, world.NewNamedItemStack("minecraft:elytra", 1))
	srv.SetPlayerTransform(player, 10.0, 65.0, 10.0, 0, 0, false)
	if !srv.StartPlayerFallFlying(player) {
		t.Fatal("StartPlayerFallFlying failed")
	}
	if !srv.ValidatePlayerMoveStep(player, 10, 65, 10, 200, 65, 10) {
		t.Fatal("expected 190-block elytra step to be allowed")
	}
	srv.StopPlayerFallFlying(player)

	srv.SetDisablePlayerMovementCheck(true)
	if !srv.ValidatePlayerMoveStep(player, 10, 65, 10, 500, 65, 10) {
		t.Fatal("expected disablePlayerMovementCheck=true to bypass step check")
	}
	srv.SetDisablePlayerMovementCheck(false)
}

func TestPropertiesGeneratorSettingsAndDefaultFile(t *testing.T) {
	dir := t.TempDir()
	propsPath := filepath.Join(dir, "server.properties")

	created, err := EnsureDefaultPropertiesFile(propsPath)
	if err != nil || !created {
		t.Fatalf("first EnsureDefaultPropertiesFile = (created=%v, err=%v), want (true, nil)", created, err)
	}
	data, err := os.ReadFile(propsPath)
	if err != nil {
		t.Fatalf("ReadFile default server.properties: %v", err)
	}
	if !strings.Contains(string(data), "generator-settings=") || !strings.Contains(string(data), "allow-flight=false") {
		t.Fatalf("default server.properties missing expected keys:\n%s", string(data))
	}

	// Second call must not overwrite an existing file.
	customContent := "server-port=25599\nlevel-type=minecraft:flat\ngenerator-settings={\"biome\":\"minecraft:desert\",\"layers\":[{\"block\":\"minecraft:bedrock\",\"height\":1},{\"block\":\"minecraft:sandstone\",\"height\":3}]}\nallow-nether=false\nspawn-animals=false\nspawn-monsters=false\npvp=false\nallow-flight=true\n"
	if err := os.WriteFile(propsPath, []byte(customContent), 0o644); err != nil {
		t.Fatalf("WriteFile custom: %v", err)
	}
	created2, err := EnsureDefaultPropertiesFile(propsPath)
	if err != nil || created2 {
		t.Fatalf("second EnsureDefaultPropertiesFile = (created=%v, err=%v), want (false, nil)", created2, err)
	}

	cfg, err := LoadPropertiesFile(propsPath, DefaultConfig())
	if err != nil {
		t.Fatalf("LoadPropertiesFile: %v", err)
	}
	wantGS := `{"biome":"minecraft:desert","layers":[{"block":"minecraft:bedrock","height":1},{"block":"minecraft:sandstone","height":3}]}`
	if cfg.GeneratorSettings != wantGS {
		t.Fatalf("GeneratorSettings = %q, want %q", cfg.GeneratorSettings, wantGS)
	}
	if cfg.PvP || !cfg.AllowFlight || cfg.Port != 25599 {
		t.Fatalf("unexpected parsed cfg: PvP=%v AllowFlight=%v Port=%d", cfg.PvP, cfg.AllowFlight, cfg.Port)
	}

	// ApplyPropertiesFile propagates allow-nether, spawn-animals, spawn-monsters, pvp, allow-flight onto Server.
	srv := newAntiCheatTestServer(t, nil)
	if err := srv.ApplyPropertiesFile(propsPath); err != nil {
		t.Fatalf("ApplyPropertiesFile: %v", err)
	}
	if srv.AllowNether() {
		t.Fatal("expected AllowNether()=false after ApplyPropertiesFile")
	}
	if srv.SpawnAnimals() {
		t.Fatal("expected SpawnAnimals()=false after ApplyPropertiesFile")
	}
	if srv.SpawnMonsters() {
		t.Fatal("expected SpawnMonsters()=false after ApplyPropertiesFile")
	}
	if srv.PVP() {
		t.Fatal("expected PVP()=false after ApplyPropertiesFile")
	}
	if !srv.AllowFlight() {
		t.Fatal("expected AllowFlight()=true after ApplyPropertiesFile")
	}
}

func TestPVPEnforcementInCombatMelee(t *testing.T) {
	srv := newAntiCheatTestServer(t, func(cfg *Config) {
		cfg.PvP = false
	})
	alice, err := srv.RegisterPlayer(Profile{Name: "Alice", UUID: OfflineUUID("Alice")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := srv.RegisterPlayer(Profile{Name: "Bob", UUID: OfflineUUID("Bob")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.SetPlayerGameMode(alice, GameModeSurvival)
	_ = srv.SetPlayerGameMode(bob, GameModeSurvival)
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(alice, 8.5, feetY, 8.5, 0, 0, true)
	srv.SetPlayerTransform(bob, 8.5, feetY, 10.0, 180, 0, true)
	alice.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack("minecraft:diamond_sword", 1))
	alice.SetAttackStrengthTicks(40)

	if srv.PVP() {
		t.Fatal("expected PVP()=false when cfg.PvP=false")
	}
	dealt, killed := srv.AttackEntity(alice, bob.EntityID)
	if dealt != 0 || killed || bob.Health() != 20.0 {
		t.Fatalf("expected 0 PvP damage when pvp=false, got dealt=%v killed=%v bobHP=%v", dealt, killed, bob.Health())
	}

	srv.SetPVP(true)
	alice.SetAttackStrengthTicks(40)
	dealt2, _ := srv.AttackEntity(alice, bob.EntityID)
	if dealt2 <= 0 || bob.Health() >= 20.0 {
		t.Fatalf("expected positive PvP damage after SetPVP(true), got dealt=%v bobHP=%v", dealt2, bob.Health())
	}

	// Disabling via gamerule SetPvP(false) also blocks melee PvP.
	srv.HealPlayer(bob, 20.0)
	srv.SetPvP(false)
	alice.SetAttackStrengthTicks(40)
	if d3, _ := srv.AttackEntity(alice, bob.EntityID); d3 != 0 || bob.Health() != 20.0 {
		t.Fatalf("expected 0 PvP damage after SetPvP(false), got d3=%v bobHP=%v", d3, bob.Health())
	}
}

func TestAllowNetherEnforcementInPortal(t *testing.T) {
	srv := newAntiCheatTestServer(t, nil)
	player, err := srv.RegisterPlayer(Profile{Name: "PortalWalker", UUID: OfflineUUID("PortalWalker")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	srv.SetPlayerTransform(player, 8.5, float64(world.FlatSurfaceY+1), 8.5, 0, 0, true)

	srv.SetAllowNether(false)
	res, err := srv.TravelThroughNetherPortal(player)
	if err != nil {
		t.Fatalf("TravelThroughNetherPortal with allow-nether=false: %v", err)
	}
	if res.Travelled || player.Dimension() != world.DimensionOverworld {
		t.Fatalf("expected Nether travel blocked when allow-nether=false, got res=%+v dim=%q", res, player.Dimension())
	}

	srv.SetAllowNether(true)
	res2, err := srv.TravelThroughNetherPortal(player)
	if err != nil {
		t.Fatalf("TravelThroughNetherPortal with allow-nether=true: %v", err)
	}
	if !res2.Travelled || player.Dimension() != world.DimensionNether {
		t.Fatalf("expected Nether travel to succeed when allow-nether=true, got res=%+v dim=%q", res2, player.Dimension())
	}
}

func TestSpawnAnimalsEnforcementInNaturalSpawner(t *testing.T) {
	srv := newAntiCheatTestServer(t, nil)
	srv.SetWorldTime(1000, 6000) // bright midday
	srv.SetSpawnMonsters(false)
	srv.SetSpawnAnimals(false)

	player, err := srv.RegisterPlayer(Profile{Name: "Rancher", UUID: OfflineUUID("Rancher")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.SetPlayerGameMode(player, GameModeSurvival)
	srv.SetPlayerTransform(player, 0.5, float64(world.FlatSurfaceY+1), 0.5, 0, 0, true)

	rng := rand.New(rand.NewSource(42))
	for i := 0; i < 20; i++ {
		if spawned := srv.TickNaturalMobSpawning(rng); spawned != 0 {
			t.Fatalf("expected 0 natural spawns with spawn-animals=false & spawn-monsters=false, got %d", spawned)
		}
	}

	srv.SetSpawnAnimals(true)
	totalAnimals := 0
	for i := 0; i < 25 && totalAnimals == 0; i++ {
		totalAnimals += srv.TickNaturalMobSpawning(rng)
	}
	if totalAnimals == 0 {
		t.Fatal("expected passive animals to spawn once SetSpawnAnimals(true) is enabled")
	}
}

func TestProfilerMSPTAndDebugSession(t *testing.T) {
	srv := newAntiCheatTestServer(t, nil)

	// Idle defaults.
	idle := srv.MSPTStats()
	if idle.Samples != 0 || idle.EstimatedTPS != 20.0 {
		t.Fatalf("idle MSPTStats = %+v, want Samples=0 EstimatedTPS=20.0", idle)
	}

	// Record 120 ticks to test ring buffer wrap-around (window = 100: durations 21ms..120ms).
	for i := 1; i <= 120; i++ {
		srv.RecordTickDuration(time.Duration(i) * time.Millisecond)
	}
	stats := srv.MSPTStats()
	if stats.Samples != MSPTWindowSize {
		t.Fatalf("Samples = %d, want %d", stats.Samples, MSPTWindowSize)
	}
	if math.Abs(stats.MinMSPT-21.0) > 1e-6 {
		t.Fatalf("MinMSPT = %.3f, want 21.0", stats.MinMSPT)
	}
	if math.Abs(stats.MaxMSPT-120.0) > 1e-6 {
		t.Fatalf("MaxMSPT = %.3f, want 120.0", stats.MaxMSPT)
	}
	// Mean of 21..120 is 70.5ms -> EstimatedTPS = 1000 / 70.5 = 14.184...
	if math.Abs(stats.MeanMSPT-70.5) > 1e-6 {
		t.Fatalf("MeanMSPT = %.3f, want 70.5", stats.MeanMSPT)
	}
	if math.Abs(stats.P95MSPT-115.0) > 1e-6 {
		t.Fatalf("P95MSPT = %.3f, want 115.0", stats.P95MSPT)
	}
	wantTPS := 1000.0 / 70.5
	if math.Abs(stats.EstimatedTPS-wantTPS) > 1e-3 {
		t.Fatalf("EstimatedTPS = %.4f, want %.4f", stats.EstimatedTPS, wantTPS)
	}

	// Debug profiler lifecycle & zero-overhead no-op when stopped.
	srv.RecordProfilerSubsystem(TickSubsystemPlayers, 5*time.Millisecond)
	if _, ok := srv.StopDebugProfiler(); ok {
		t.Fatal("StopDebugProfiler should fail when not running")
	}
	if !srv.StartDebugProfiler() {
		t.Fatal("StartDebugProfiler should succeed")
	}
	if srv.StartDebugProfiler() {
		t.Fatal("second StartDebugProfiler while active should return false")
	}
	srv.RecordProfilerSubsystem(TickSubsystemPlayers, 4*time.Millisecond)
	srv.RecordProfilerSubsystem(TickSubsystemEntitiesAI, 6*time.Millisecond)
	srv.RecordProfilerSubsystem(TickSubsystemDatapacks, 2*time.Millisecond)

	// Also let the real 20-TPS tick loop run briefly to verify live subsystem recording.
	ctx, cancel := context.WithCancel(context.Background())
	srv.StartSpawning(ctx, nil)
	time.Sleep(130 * time.Millisecond)
	cancel()
	srv.StopSpawning()

	report, ok := srv.StopDebugProfiler()
	if !ok {
		t.Fatal("StopDebugProfiler should succeed")
	}
	if report.Ticks < 1 {
		t.Fatalf("expected live profiler to record >= 1 tick, got %d", report.Ticks)
	}
	for _, name := range []string{
		"players", "entities_ai", "block_updates", "random_ticks",
		"containers_workstations", "world_events", "datapacks",
	} {
		if _, found := report.ByName[name]; !found {
			t.Errorf("DebugProfileReport missing subsystem %q", name)
		}
	}
	if report.ByName["entities_ai"].TotalTime < 6*time.Millisecond {
		t.Fatalf("expected entities_ai >= 6ms, got %v", report.ByName["entities_ai"].TotalTime)
	}
	if srv.IsDebugProfilerRunning() {
		t.Fatal("expected IsDebugProfilerRunning()=false after StopDebugProfiler")
	}
}
