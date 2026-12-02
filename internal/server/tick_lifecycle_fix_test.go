package server

import (
	"context"
	"testing"
	"time"

	"regionio/internal/world"
)

func TestAdvanceWorldTimeDoesNotTickRaids(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	srv.SetDifficulty(DifficultyEasy)

	sess, err := srv.RegisterPlayer(Profile{
		UUID: OfflineUUID("RaidClockTester"),
		Name: "RaidClockTester",
	}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	defer srv.UnregisterPlayer(sess)
	_ = srv.SetPlayerGameMode(sess, GameModeSurvival)
	srv.SetPlayerTransform(sess, 0.5, float64(world.FlatSurfaceY+1), 0.5, 0, 0, true)

	if _, err := srv.SpawnVillager(4.5, float64(world.FlatSurfaceY+1), 4.5, VillagerProfessionFarmer, 1); err != nil {
		t.Fatalf("SpawnVillager: %v", err)
	}
	srv.ApplyPlayerEffect(sess, NewStatusEffectInstance(EffectRaidOmen, 1, 0))
	srv.TickRaids()

	raids := srv.ActiveRaids()
	if len(raids) != 1 {
		t.Fatalf("expected 1 active raid, got %d", len(raids))
	}
	beforeTicks := raids[0].TicksActive

	for i := 0; i < 10; i++ {
		srv.advanceWorldTime()
	}
	raids = srv.ActiveRaids()
	if len(raids) != 1 || raids[0].TicksActive != beforeTicks {
		t.Fatalf("advanceWorldTime unexpectedly ticked raids: before=%d after=%d", beforeTicks, raids[0].TicksActive)
	}

	srv.TickRaids()
	raids = srv.ActiveRaids()
	if len(raids) != 1 || raids[0].TicksActive != beforeTicks+1 {
		t.Fatalf("single TickRaids() TicksActive = %d, want %d", raids[0].TicksActive, beforeTicks+1)
	}
}

func TestTickAllPlayersHungerDoesNotTickLingeringCloudsOrDoubleTickCombatCooldown(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	sess, err := srv.RegisterPlayer(Profile{
		UUID: OfflineUUID("HungerTickTester"),
		Name: "HungerTickTester",
	}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	defer srv.UnregisterPlayer(sess)
	_ = srv.SetPlayerGameMode(sess, GameModeSurvival)
	srv.SetPlayerTransform(sess, 8.5, float64(world.FlatSurfaceY+1), 8.5, 0, 0, true)

	// Spawn a lingering cloud far from the player so it won't expire on contact.
	cloudID := srv.SpawnCreeperLingeringCloud(world.DimensionOverworld, 40.5, float64(world.FlatSurfaceY+1), 40.5, []StatusEffectInstance{
		NewStatusEffectInstance(EffectSpeed, 100, 0),
	})
	if cloudID <= 0 {
		t.Fatalf("SpawnCreeperLingeringCloud returned %d", cloudID)
	}
	cloudsBefore := srv.ActiveLingeringClouds()
	if len(cloudsBefore) != 1 || cloudsBefore[0].Age != 0 {
		t.Fatalf("initial lingering clouds = %+v, want 1 cloud at age 0", cloudsBefore)
	}

	// Set known combat cooldown state.
	cs := getCombatState(sess)
	cs.mu.Lock()
	cs.lastSelectedSlot = sess.SelectedSlot()
	cs.attackStrengthTicker = 0
	cs.invulnerableTicks = 10
	cs.mu.Unlock()

	srv.TickAllPlayersHunger()

	cloudsAfter := srv.ActiveLingeringClouds()
	if len(cloudsAfter) != 1 || cloudsAfter[0].Age != 0 {
		t.Fatalf("TickAllPlayersHunger ticked lingering clouds: age=%d, want 0", cloudsAfter[0].Age)
	}

	cs.mu.Lock()
	gotTicker := cs.attackStrengthTicker
	gotInvuln := cs.invulnerableTicks
	cs.mu.Unlock()
	if gotTicker != 1 || gotInvuln != 9 {
		t.Fatalf("combat cooldown after 1 TickAllPlayersHunger = (ticker=%d, invuln=%d), want (1, 9)", gotTicker, gotInvuln)
	}
}

func TestStartSpawningTicksOncePerTickAndRunsXPOrbsAndTrialSpawners(t *testing.T) {
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	srv.SetDifficulty(DifficultyEasy)

	sess, err := srv.RegisterPlayer(Profile{
		UUID: OfflineUUID("SpawnLoopTester"),
		Name: "SpawnLoopTester",
	}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	defer srv.UnregisterPlayer(sess)
	_ = srv.SetPlayerGameMode(sess, GameModeSurvival)
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(sess, 16.5, feetY, 16.5, 0, 0, true)

	// 1. Brewing stand primed to BrewTime = DefaultBrewingTime (400).
	bx, by, bz := 4, world.FlatSurfaceY+1, 4
	srv.Chunks().SetBlock(bx, by, bz, BrewingStandBlockState(false, false, false))
	srv.SetBrewingSlot(bx, by, bz, BrewingStandSlotBottle0, world.NewNamedItemStack("minecraft:potion", 1), PotionWater)
	srv.SetBrewingSlot(bx, by, bz, BrewingStandSlotIngredient, world.NewNamedItemStack("minecraft:nether_wart", 1), "")
	srv.SetBrewingSlot(bx, by, bz, BrewingStandSlotFuel, world.NewNamedItemStack("minecraft:blaze_powder", 1), "")
	srv.TickBrewingStandAt(bx, by, bz)
	standBefore, ok := srv.BrewingStandAt(bx, by, bz)
	if !ok || standBefore.BrewTime != DefaultBrewingTime {
		t.Fatalf("brewing stand start BrewTime = %d (ok=%v), want %d", standBefore.BrewTime, ok, DefaultBrewingTime)
	}

	// 2. Lingering potion cloud.
	cloudID := srv.SpawnCreeperLingeringCloud(world.DimensionOverworld, 40.5, feetY, 40.5, []StatusEffectInstance{
		NewStatusEffectInstance(EffectSpeed, 200, 0),
	})
	if cloudID <= 0 {
		t.Fatalf("SpawnCreeperLingeringCloud returned %d", cloudID)
	}

	// 3. Active raid.
	if _, err := srv.SpawnVillager(20.5, feetY, 20.5, VillagerProfessionFarmer, 1); err != nil {
		t.Fatalf("SpawnVillager: %v", err)
	}
	srv.ApplyPlayerEffect(sess, NewStatusEffectInstance(EffectRaidOmen, 1, 0))
	srv.TickRaids()
	raidsBefore := srv.ActiveRaids()
	if len(raidsBefore) != 1 {
		t.Fatalf("expected 1 active raid, got %d", len(raidsBefore))
	}
	raidTicksBefore := raidsBefore[0].TicksActive

	// 4. Experience orb far enough from player that it is not immediately picked up.
	orbID, _ := srv.SpawnExperienceOrb(80.5, feetY, 80.5, 5)
	if orbID <= 0 {
		t.Fatalf("SpawnExperienceOrb returned %d", orbID)
	}

	// 5. Trial spawner right next to the survival player.
	tx, ty, tz := 18, world.FlatSurfaceY+1, 16
	srv.Chunks().SetBlock(tx, ty, tz, MakeTrialSpawnerBlockState(TrialSpawnerStateInactive, false))
	_ = srv.EnsureTrialSpawnerAt(world.DimensionOverworld, tx, ty, tz)
	srv.SetTrialSpawnerMobSpawnHook(func(dimName string, sx, sy, sz int, entityTypeID, equipTable string, ominous bool, spawnX, spawnY, spawnZ float64) (int32, bool) {
		return 99001, true
	})
	srv.SetTrialSpawnerMobAliveHook(func(dimName string, entityID int32) bool {
		return true
	})

	if srv.IsSpawningActive() {
		t.Fatal("expected IsSpawningActive() = false before StartSpawning")
	}

	ctx, cancel := context.WithCancel(context.Background())
	srv.StartSpawning(ctx, nil)
	if !srv.IsSpawningActive() {
		cancel()
		t.Fatal("expected IsSpawningActive() = true immediately after StartSpawning")
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		gt, _ := srv.WorldTime()
		if gt >= 5 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("StartSpawning did not advance 5 ticks within 3s (gameTime=%d)", gt)
		}
		time.Sleep(15 * time.Millisecond)
	}
	cancel()

	stopDeadline := time.Now().Add(2 * time.Second)
	for srv.IsSpawningActive() {
		if time.Now().After(stopDeadline) {
			t.Fatal("IsSpawningActive() did not clear after context cancellation")
		}
		time.Sleep(10 * time.Millisecond)
	}

	ticksRun, _ := srv.WorldTime()
	if ticksRun < 5 {
		t.Fatalf("ticksRun = %d, want >= 5", ticksRun)
	}

	standAfter, _ := srv.BrewingStandAt(bx, by, bz)
	if brewDelta := int64(standBefore.BrewTime - standAfter.BrewTime); brewDelta != ticksRun {
		t.Errorf("brewing stand ticked %d times over %d server ticks (want exact 1:1)", brewDelta, ticksRun)
	}

	cloudsAfter := srv.ActiveLingeringClouds()
	if len(cloudsAfter) != 1 || int64(cloudsAfter[0].Age) != ticksRun {
		t.Errorf("lingering cloud age = %d over %d server ticks (want exact 1:1)", cloudsAfter[0].Age, ticksRun)
	}

	raidsAfter := srv.ActiveRaids()
	if len(raidsAfter) != 1 || raidsAfter[0].TicksActive-raidTicksBefore != ticksRun {
		t.Errorf("raid ticked %d times over %d server ticks (want exact 1:1)", raidsAfter[0].TicksActive-raidTicksBefore, ticksRun)
	}

	orb := srv.Entities().Get(orbID)
	if orb == nil {
		t.Fatalf("experience orb %d unexpectedly disappeared", orbID)
	}
	if int64(orb.Age) != ticksRun {
		t.Errorf("experience orb age = %d over %d server ticks (want exact 1:1)", orb.Age, ticksRun)
	}

	spawnerState, _, ok := ParseTrialSpawnerBlockState(srv.Chunks().GetBlock(tx, ty, tz))
	if !ok || spawnerState != TrialSpawnerStateActive {
		t.Errorf("trial spawner state = %q (ok=%v), want %q (proving TickTrialSpawnersAndVaults ran)", spawnerState, ok, TrialSpawnerStateActive)
	}
}

func TestStartupLoadsOnceAcrossStoreWorldDirAndStartSpawning(t *testing.T) {
	dir := t.TempDir()
	bx, by, bz := 6, world.FlatSurfaceY+1, 6

	// Seed disk with a brewing stand via an initial server and SaveAll.
	store1, err := world.NewStoreForSeed(dir, 42)
	if err != nil {
		t.Fatalf("NewStoreForSeed: %v", err)
	}
	cfg1 := DefaultConfig()
	cfg1.WorldDir = dir
	cfg1.WorldSeed = 42
	srv1, err := NewWithCacheAndStore(cfg1, world.NewCacheWithLimit(-1, world.GenerateFlat, store1, 0), store1)
	if err != nil {
		_ = store1.Close()
		t.Fatalf("NewWithCacheAndStore: %v", err)
	}
	srv1.Chunks().SetBlock(bx, by, bz, BrewingStandBlockState(false, false, false))
	srv1.SetBrewingSlot(bx, by, bz, BrewingStandSlotFuel, world.NewNamedItemStack("minecraft:blaze_powder", 3), "")
	if err := srv1.SaveAll(); err != nil {
		_ = store1.Close()
		t.Fatalf("SaveAll: %v", err)
	}
	if err := store1.Close(); err != nil {
		t.Fatalf("store1.Close: %v", err)
	}

	// 1. Construct server with ONLY WorldDir (store == nil) -> still loads persisted brewing stand.
	srvWorldDirOnly, err := NewWithCache(cfg1, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache(WorldDir only): %v", err)
	}
	standWD, ok := srvWorldDirOnly.BrewingStandAt(bx, by, bz)
	if !ok || standWD.Items[BrewingStandSlotFuel].Count != 3 {
		t.Fatalf("WorldDir-only server brewing stand fuel = %+v (ok=%v), want 3 blaze_powder", standWD.Items[BrewingStandSlotFuel], ok)
	}

	// 2. Construct server with ONLY store (WorldDir == "") -> still loads persisted brewing stand from store.
	store2, err := world.NewStoreForSeed(dir, 42)
	if err != nil {
		t.Fatalf("NewStoreForSeed(2): %v", err)
	}
	defer store2.Close()

	cfgStoreOnly := DefaultConfig()
	cfgStoreOnly.WorldDir = ""
	cfgStoreOnly.WorldSeed = 42
	srvStoreOnly, err := NewWithCacheAndStore(cfgStoreOnly, world.NewCacheWithLimit(-1, world.GenerateFlat, store2, 0), store2)
	if err != nil {
		t.Fatalf("NewWithCacheAndStore(store only): %v", err)
	}
	standStore, ok := srvStoreOnly.BrewingStandAt(bx, by, bz)
	if !ok || standStore.Items[BrewingStandSlotFuel].Count != 3 {
		t.Fatalf("store-only server brewing stand fuel = %+v (ok=%v), want 3 blaze_powder", standStore.Items[BrewingStandSlotFuel], ok)
	}

	// 3. Construct server with BOTH store and WorldDir -> loads once, and StartSpawning does NOT reload/clobber.
	srv2, err := NewWithCacheAndStore(cfg1, world.NewCacheWithLimit(-1, world.GenerateFlat, store2, 0), store2)
	if err != nil {
		t.Fatalf("NewWithCacheAndStore(2): %v", err)
	}
	if !srv2.startupLoaded.Load() {
		t.Fatal("expected startupLoaded to be true after newServerState")
	}
	stand, ok := srv2.BrewingStandAt(bx, by, bz)
	if !ok || stand.Items[BrewingStandSlotFuel].Count != 3 {
		t.Fatalf("loaded brewing stand fuel = %+v (ok=%v), want 3 blaze_powder", stand.Items[BrewingStandSlotFuel], ok)
	}

	// Mutate in memory without saving; StartSpawning must not overwrite it with a duplicate disk load.
	srv2.SetBrewingSlot(bx, by, bz, BrewingStandSlotFuel, world.NewNamedItemStack("minecraft:blaze_powder", 7), "")
	ctx, cancel := context.WithCancel(context.Background())
	srv2.StartSpawning(ctx, nil)
	cancel()
	stopDeadline := time.Now().Add(2 * time.Second)
	for srv2.IsSpawningActive() {
		if time.Now().After(stopDeadline) {
			t.Fatal("srv2 StartSpawning did not stop after cancel")
		}
		time.Sleep(10 * time.Millisecond)
	}
	standAfter, _ := srv2.BrewingStandAt(bx, by, bz)
	if standAfter.Items[BrewingStandSlotFuel].Count != 7 {
		t.Fatalf("StartSpawning redundantly reloaded brewing stands from disk: got count %d, want 7", standAfter.Items[BrewingStandSlotFuel].Count)
	}
}
