package server

import (
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"sync"
	"testing"
	"time"

	"regionio/internal/world"
)

func newConcurrencyAuditTestServer(t *testing.T, worldDir string) *Server {
	t.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = worldDir
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	t.Cleanup(func() {
		srv.Close()
	})
	return srv
}

func TestConcurrencyAuditAdvancementRegistryRaceFree(t *testing.T) {
	// 1. Exercise concurrent registerIfAbsent + All/ByID/Children on a fresh registry
	// so writes and reads always collide under -race regardless of package-level sync.Once state.
	reg := &AdvancementRegistry{
		byID:     make(map[string]*AdvancementDef),
		children: make(map[string][]*AdvancementDef),
	}
	reg.registerIfAbsent(&AdvancementDef{
		ID:           "minecraft:test/root",
		Criteria:     []string{"root"},
		Requirements: [][]string{{"root"}},
	})

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		workerID := g
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				id := fmt.Sprintf("minecraft:test/w%d_%d", workerID, i)
				reg.registerIfAbsent(&AdvancementDef{
					ID:           id,
					ParentID:     "minecraft:test/root",
					Criteria:     []string{"c"},
					Requirements: [][]string{{"c"}},
				})
				_ = reg.All()
				_, _ = reg.ByID(id)
				_ = reg.Children("minecraft:test/root")
			}
		}()
	}
	wg.Wait()

	if got := len(reg.All()); got != 1+8*40 {
		t.Fatalf("fresh AdvancementRegistry count = %d, want %d", got, 1+8*40)
	}
	if got := len(reg.Children("minecraft:test/root")); got != 8*40 {
		t.Fatalf("fresh AdvancementRegistry root children = %d, want %d", got, 8*40)
	}

	// 2. Exercise DefaultAdvancementRegistry and all 5 lazy advancement registrars concurrently.
	srv := newConcurrencyAuditTestServer(t, "")
	sess, err := srv.RegisterPlayer(Profile{UUID: OfflineUUID("AdvRace"), Name: "AdvRace"}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	defer srv.UnregisterPlayer(sess)

	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ensureArchaeologyAdvancementsRegistered()
			ensureBeeAdvancementsRegistered()
			ensurePiglinAdvancementsRegistered()
			ensureItemUseAdvancementsRegistered()
			srv.TriggerFeedSnifflet(sess)
			_ = DefaultAdvancementRegistry().All()
			_, _ = DefaultAdvancementRegistry().ByID(AdvancementSafelyHarvestHoney)
			_, _ = DefaultAdvancementRegistry().ByID("minecraft:husbandry/feed_snifflet")
			_, _ = DefaultAdvancementRegistry().ByID("minecraft:adventure/salvage_sherd")
			_ = DefaultAdvancementRegistry().Children("minecraft:husbandry/root")
			_ = getAdvancementTracker(sess)
		}()
	}
	wg.Wait()

	for _, id := range []string{
		AdvancementSafelyHarvestHoney,
		AdvancementSilkTouchNest,
		"minecraft:nether/distract_piglin",
		"minecraft:husbandry/feed_snifflet",
		"minecraft:adventure/salvage_sherd",
		"minecraft:adventure/totem_of_undying",
	} {
		if _, ok := DefaultAdvancementRegistry().ByID(id); !ok {
			t.Errorf("DefaultAdvancementRegistry missing lazily registered advancement %q", id)
		}
	}
}

func TestConcurrencyAuditLazyInitTablesRaceFree(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		workerID := g
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = DefaultRecipeBook()
			_ = DefaultBrewingRegistry()
			_ = DefaultSmeltingBook()
			_ = DefaultSmithingBook()
			_ = DefaultStonecutterBook()
			_ = DefaultTradeBook()
			_ = DefaultMobEffectRegistry()
			_ = DefaultEnchantmentRegistry()
			_ = DefaultPotionRegistry()
			_ = getRecipeDisplayIndex()
			_ = currentWorldGeneratorVersion()

			_ = EmptyCauldronBlockState()
			_ = CauldronLavaBlockState()
			_ = CauldronWaterBlockState(2)
			_ = CauldronPowderSnowBlockState(3)
			_, _, _ = ParseCauldronState(CauldronWaterBlockState(1))
			_ = FindDripstoneFluidAboveCauldron(func(_, _, _ int) uint16 { return world.StateAir }, 0, 64, 0)

			_ = IsConduitWaterBlockState(world.StateWater)
			if st, ok := world.BlockStateIDByProperties("minecraft:conduit", map[string]string{"waterlogged": "false"}); ok {
				_ = IsConduitWaterBlockState(st)
			}

			_ = IsGolemPumpkinBlockState(world.StateStone)
			_ = IsIronBlockState(world.StateStone)
			_ = IsSnowBlockState(world.StateStone)

			_ = JukeboxBlockState(true)
			_ = JukeboxBlockState(false)
			_, _ = JukeboxSongForItem("minecraft:music_disc_cat")
			_, _ = JukeboxSongByID("minecraft:cat")

			_, _ = loadEndSpikeIronBarsStates2612()
			_ = FlattenedBlockNamesInTag2612("minecraft:enderman_holdable")
			_ = HasFlattenedBlockNameTag2612("minecraft:dirt", "minecraft:enderman_holdable")

			for s := uint16(workerID); s < 512; s += 16 {
				_ = BlockStateMapColor(s)
			}
		}()
	}
	wg.Wait()
}

func TestConcurrencyAuditEscapedRNGAndAITickIDRaceFree(t *testing.T) {
	srv := newConcurrencyAuditTestServer(t, "")
	p1, err := srv.RegisterPlayer(Profile{UUID: OfflineUUID("RngP1"), Name: "RngP1"}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer p1: %v", err)
	}
	defer srv.UnregisterPlayer(p1)
	p2, err := srv.RegisterPlayer(Profile{UUID: OfflineUUID("RngP2"), Name: "RngP2"}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer p2: %v", err)
	}
	defer srv.UnregisterPlayer(p2)

	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(p1, 4.5, feetY, 4.5, 0, 0, true)
	srv.SetPlayerTransform(p2, 12.5, feetY, 4.5, 0, 0, true)
	p1.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack(FishingRodItemID, 1))
	p2.SetInventorySlot(world.HotbarContainerOffset, world.NewNamedItemStack(FishingRodItemID, 1))

	// Place two dispensers with arrows so DispenseFromDispenser exercises ds.rng concurrently.
	dispState, ok := world.BlockStateIDByProperties("minecraft:dispenser", map[string]string{
		"facing":    "north",
		"triggered": "false",
	})
	if ok {
		srv.Chunks().SetBlock(2, world.FlatSurfaceY+1, 2, dispState)
		srv.Chunks().SetBlock(6, world.FlatSurfaceY+1, 2, dispState)
		_ = srv.SetDispenserSlotInDimension(world.DimensionOverworld, 2, world.FlatSurfaceY+1, 2, 0, world.NewNamedItemStack("minecraft:arrow", 64))
		_ = srv.SetDispenserSlotInDimension(world.DimensionOverworld, 6, world.FlatSurfaceY+1, 2, 0, world.NewNamedItemStack("minecraft:arrow", 64))
	}

	// Place an armor stand and a zombie to exercise aiTickID concurrently.
	standID, _ := srv.SpawnArmorStand(world.DimensionOverworld, 8.5, feetY, 8.5, 0)
	_, _ = srv.SpawnMob(10.5, feetY, 10.5, "minecraft:zombie")

	// Place a sculk catalyst with an active cursor to exercise be.rng concurrently.
	if catState, ok := world.BlockStateIDByProperties("minecraft:sculk_catalyst", map[string]string{"bloom": "false"}); ok {
		srv.Chunks().SetBlock(14, world.FlatSurfaceY+1, 14, catState)
		srv.TriggerSculkCatalystOnMobDeath(world.DimensionOverworld, 14.5, feetY, 14.5, 10, p1)
	}

	var wg sync.WaitGroup
	wg.Add(6)
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			srv.UseFishingRod(p1, 0)
			srv.TickFishingBobbers(nil)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			srv.UseFishingRod(p2, 0)
			srv.TickFishingBobbers(nil)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			_ = srv.DispenseFromDispenser(world.DimensionOverworld, 2, world.FlatSurfaceY+1, 2)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			_ = srv.DispenseFromDispenser(world.DimensionOverworld, 6, world.FlatSurfaceY+1, 2)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			srv.TickEntities(rand.New(rand.NewSource(int64(i) + 1)))
			srv.TickAllSculk()
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			srv.TickUndeadAndSilverfish(nil)
			srv.AttackArmorStand(p1, standID)
			srv.TickAllSculk()
			srv.TickRaids()
		}
	}()
	wg.Wait()
}

func waitClosedWithin(t *testing.T, ch <-chan struct{}, label string, timeout time.Duration) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(timeout):
		t.Fatalf("%s did not exit within %v", label, timeout)
	}
}

func TestConcurrencyAuditStartTickersShutdownOnRequestStopAndClose(t *testing.T) {
	// 1. Nil receiver must return immediately closed channels without panicking.
	var nilSrv *Server
	for _, tc := range []struct {
		name string
		done <-chan struct{}
	}{
		{"nil StartBeaconTicker", nilSrv.StartBeaconTicker(context.Background())},
		{"nil StartBrewingStandTicker", nilSrv.StartBrewingStandTicker(context.Background())},
		{"nil StartConduitTicker", nilSrv.StartConduitTicker(context.Background())},
		{"nil StartFurnaceTicker", nilSrv.StartFurnaceTicker(context.Background())},
		{"nil StartSculkTicker", nilSrv.StartSculkTicker(context.Background())},
	} {
		waitClosedWithin(t, tc.done, tc.name, time.Second)
	}

	// 2. RequestStop must cleanly terminate all 5 tickers and StartSpawning even with context.Background().
	srvStop := newConcurrencyAuditTestServer(t, t.TempDir())
	doneBeacon := srvStop.StartBeaconTicker(context.Background())
	doneBrewing := srvStop.StartBrewingStandTicker(context.Background())
	doneConduit := srvStop.StartConduitTicker(context.Background())
	doneFurnace := srvStop.StartFurnaceTicker(context.Background())
	doneSculk := srvStop.StartSculkTicker(context.Background())
	srvStop.StartSpawning(context.Background(), nil)

	if err := srvStop.RequestStop(); err != nil {
		t.Fatalf("RequestStop: %v", err)
	}
	waitClosedWithin(t, doneBeacon, "StartBeaconTicker(RequestStop)", 2*time.Second)
	waitClosedWithin(t, doneBrewing, "StartBrewingStandTicker(RequestStop)", 2*time.Second)
	waitClosedWithin(t, doneConduit, "StartConduitTicker(RequestStop)", 2*time.Second)
	waitClosedWithin(t, doneFurnace, "StartFurnaceTicker(RequestStop)", 2*time.Second)
	waitClosedWithin(t, doneSculk, "StartSculkTicker(RequestStop)", 2*time.Second)

	deadline := time.Now().Add(2 * time.Second)
	for srvStop.IsSpawningActive() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if srvStop.IsSpawningActive() {
		t.Fatal("StartSpawning did not stop after RequestStop()")
	}

	// 3. Close() must cleanly terminate all 5 tickers (including with nil ctx) and must NOT leave
	// the closed server re-inserted into any ticker's global sync.Map.
	cfg := DefaultConfig()
	cfg.WorldDir = ""
	srvClose, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	d1 := srvClose.StartBeaconTicker(nil)
	d2 := srvClose.StartBrewingStandTicker(nil)
	d3 := srvClose.StartConduitTicker(nil)
	d4 := srvClose.StartFurnaceTicker(nil)
	d5 := srvClose.StartSculkTicker(nil)
	srvClose.StartSpawning(nil, nil)

	srvClose.Close()

	waitClosedWithin(t, d1, "StartBeaconTicker(Close/nil ctx)", 2*time.Second)
	waitClosedWithin(t, d2, "StartBrewingStandTicker(Close/nil ctx)", 2*time.Second)
	waitClosedWithin(t, d3, "StartConduitTicker(Close/nil ctx)", 2*time.Second)
	waitClosedWithin(t, d4, "StartFurnaceTicker(Close/nil ctx)", 2*time.Second)
	waitClosedWithin(t, d5, "StartSculkTicker(Close/nil ctx)", 2*time.Second)

	deadline = time.Now().Add(2 * time.Second)
	for srvClose.IsSpawningActive() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if srvClose.IsSpawningActive() {
		t.Fatal("StartSpawning did not stop after Close()")
	}

	// Calling Close() again after tickers have exited guarantees any in-flight tick cleanup is purged;
	// and crucially the tickers' shutdown path did not re-insert entries via Save*().
	for _, tc := range []struct {
		name      string
		allocated bool
	}{
		{"blockEntities.beacons", srvClose.blockEntities.beacons.Load() != nil},
		{"blockEntities.brewingStands", srvClose.blockEntities.brewingStands.Load() != nil},
		{"blockEntities.conduits", srvClose.blockEntities.conduits.Load() != nil},
		{"blockEntities.furnaces", srvClose.blockEntities.furnaces.Load() != nil},
		{"blockEntities.sculkStates", srvClose.blockEntities.sculkStates.Load() != nil},
	} {
		if tc.allocated {
			t.Errorf("%s still populated on closed server after Start*Ticker exited on Close()", tc.name)
		}
	}

	// 4. Starting tickers on an already-closed server must exit immediately.
	waitClosedWithin(t, srvClose.StartBeaconTicker(context.Background()), "already-closed beacon", time.Second)
	waitClosedWithin(t, srvClose.StartBrewingStandTicker(context.Background()), "already-closed brewing", time.Second)
	waitClosedWithin(t, srvClose.StartConduitTicker(context.Background()), "already-closed conduit", time.Second)
	waitClosedWithin(t, srvClose.StartFurnaceTicker(context.Background()), "already-closed furnace", time.Second)
	waitClosedWithin(t, srvClose.StartSculkTicker(context.Background()), "already-closed sculk", time.Second)
}

func TestConcurrencyAuditStepServerTickRaceFreeAndPhases(t *testing.T) {
	srv := newConcurrencyAuditTestServer(t, "")
	srv.SetDifficulty(DifficultyEasy)

	sess, err := srv.RegisterPlayer(Profile{UUID: OfflineUUID("StepTickP"), Name: "StepTickP"}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	defer srv.UnregisterPlayer(sess)
	_ = srv.SetPlayerGameMode(sess, GameModeSurvival)
	feetY := float64(world.FlatSurfaceY + 1)
	srv.SetPlayerTransform(sess, 0.5, feetY, 0.5, 0, 0, true)

	// Activate a raid so we confirm StepServerTick runs Phase 5 TickRaids().
	if _, err := srv.SpawnVillager(4.5, feetY, 4.5, VillagerProfessionFarmer, 1); err != nil {
		t.Fatalf("SpawnVillager: %v", err)
	}
	srv.ApplyPlayerEffect(sess, NewStatusEffectInstance(EffectRaidOmen, 1, 0))
	srv.TickRaids()
	raidsBefore := srv.ActiveRaids()
	if len(raidsBefore) != 1 {
		t.Fatalf("expected 1 active raid, got %d", len(raidsBefore))
	}
	raidTicksBefore := raidsBefore[0].TicksActive

	// Concurrently read TickMetrics while StepServerTick advances 5 ticks under -race.
	stopReaders := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stopReaders:
				return
			default:
				_ = srv.TickMetrics()
			}
		}
	}()

	var snap TickMetricsSnapshot
	rng := rand.New(rand.NewSource(42))
	for i := 0; i < 5; i++ {
		snap = srv.StepServerTick(rng)
	}
	close(stopReaders)
	wg.Wait()

	if snap.TotalTicks != 5 {
		t.Fatalf("TotalTicks = %d, want 5", snap.TotalTicks)
	}
	if !reflect.DeepEqual(snap.LastPhaseOrder, TickPhaseOrder) {
		t.Fatalf("LastPhaseOrder = %v, want %v", snap.LastPhaseOrder, TickPhaseOrder)
	}
	raidsAfter := srv.ActiveRaids()
	if len(raidsAfter) != 1 || raidsAfter[0].TicksActive != raidTicksBefore+5 {
		t.Fatalf("raid TicksActive after 5 StepServerTick = %+v, want %d", raidsAfter, raidTicksBefore+5)
	}
}
