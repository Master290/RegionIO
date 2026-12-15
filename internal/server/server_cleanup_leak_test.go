package server

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"regionio/internal/world"
)

func newTestCleanupServer(t *testing.T, worldDir string) *Server {
	t.Helper()
	cfg := DefaultConfig()
	cfg.WorldDir = worldDir
	chunks := world.NewCache(-1, world.GenerateFlat)
	srv, err := NewWithCache(cfg, chunks)
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	return srv
}

func TestServerCloseNilAndIdempotent(t *testing.T) {
	// Nil receiver must not panic.
	var nilSrv *Server
	nilSrv.Close()

	// Zero-value struct with nil channels/maps must not panic.
	(&Server{}).Close()

	// Double-close and concurrent close must be race-free and invoke stopFunc once.
	srv := newTestCleanupServer(t, "")
	var stopCalls atomic.Int32
	srv.SetStopFunc(func() {
		stopCalls.Add(1)
	})

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			srv.Close()
		}()
	}
	wg.Wait()
	srv.Close()

	if got := stopCalls.Load(); got != 1 {
		t.Fatalf("stopFunc calls = %d, want 1", got)
	}
	select {
	case <-srv.StopCh():
	default:
		t.Fatalf("expected StopCh to be closed after Close()")
	}
}

func TestServerClosePurgesGlobalMapsWithoutAffectingSibling(t *testing.T) {
	s1 := newTestCleanupServer(t, "")
	s2 := newTestCleanupServer(t, "")
	defer s2.Close()

	// Populate representative *Server-keyed sync.Maps on both servers.
	s1.SetDifficulty(DifficultyHard)
	s2.SetDifficulty(DifficultyEasy)
	s1.SetSimulationDistance(8)
	s2.SetSimulationDistance(12)
	s1.SetServerLinks([]ServerLinkEntry{{CustomLabel: TextComponent("s1"), URL: "https://example.com/1"}})
	s2.SetServerLinks([]ServerLinkEntry{{CustomLabel: TextComponent("s2"), URL: "https://example.com/2"}})
	_ = s1.WorldBorder()
	_ = s2.WorldBorder()
	_ = s1.wardenManager()
	_ = s2.wardenManager()
	_ = s1.bossBars()
	_ = s2.bossBars()
	_ = s1.entityTracker()
	_ = s2.entityTracker()
	_ = s1.vehicleManager()
	_ = s2.vehicleManager()
	_ = s1.sculkState()
	_ = s2.sculkState()
	_ = s1.mapStore()
	_ = s2.mapStore()

	// Populate lazily created Nether & End caches via serverDimensions.
	s1Nether := world.NewCache(-1, world.GenerateFlat)
	s1End := world.NewCache(-1, world.GenerateFlat)
	s2Nether := world.NewCache(-1, world.GenerateFlat)
	s1Dim := s1.dimState()
	s1Dim.mu.Lock()
	s1Dim.caches[world.DimensionNether] = s1Nether
	s1Dim.caches[world.DimensionEnd] = s1End
	s1Dim.mu.Unlock()
	s2Dim := s2.dimState()
	s2Dim.mu.Lock()
	s2Dim.caches[world.DimensionNether] = s2Nether
	s2Dim.mu.Unlock()

	// Verify Cache.Close propagation via world.Cache PortalPOI registry (purged by Cache.Close).
	poiPos := world.BlockPos{X: 1, Y: 64, Z: 1}
	s1.Chunks().RegisterPortalPOI(poiPos, world.PortalAxisX)
	s1Nether.RegisterPortalPOI(poiPos, world.PortalAxisX)
	s1End.RegisterPortalPOI(poiPos, world.PortalAxisX)
	s2.Chunks().RegisterPortalPOI(poiPos, world.PortalAxisX)
	s2Nether.RegisterPortalPOI(poiPos, world.PortalAxisX)

	// Populate mutex-protected *Server global maps on both servers.
	_ = s1.BeeStates()
	_ = s2.BeeStates()
	_ = s1.pistonVelocityState()
	_ = s2.pistonVelocityState()
	_ = s1.villagerPolish()
	_ = s2.villagerPolish()
	s1.SetEndGatewayBlockEntityAt(world.StructureBlockEntity{X: 1, Y: 64, Z: 1})
	s2.SetEndGatewayBlockEntityAt(world.StructureBlockEntity{X: 2, Y: 64, Z: 2})

	// Populate composite serverEntityKey maps using the SAME entityID on both servers
	// to prove server isolation and cleanup.
	const sharedEntID int32 = 42
	spiderClimbingFlags.Store(serverEntityKey{srv: s1, entityID: sharedEntID}, true)
	spiderClimbingFlags.Store(serverEntityKey{srv: s2, entityID: sharedEntID}, true)
	s1.SetCreeperCharged(sharedEntID, true)
	s2.SetCreeperCharged(sharedEntID, true)
	boatBubbleColumnTicks.Store(serverEntityKey{srv: s1, entityID: sharedEntID}, 15)
	boatBubbleColumnTicks.Store(serverEntityKey{srv: s2, entityID: sharedEntID}, 25)
	s1.SetEntityTicksFrozen(sharedEntID, 50)
	s2.SetEntityTicksFrozen(sharedEntID, 70)
	slimeSplitPropsMu.Lock()
	slimeSplitPropsByEntity[serverEntityKey{srv: s1, entityID: sharedEntID}] = slimeInheritedProps2612{CustomName: "s1"}
	slimeSplitPropsByEntity[serverEntityKey{srv: s2, entityID: sharedEntID}] = slimeInheritedProps2612{CustomName: "s2"}
	slimeSplitPropsMu.Unlock()

	// Register one online player on each server without explicitly calling UnregisterPlayer on s1.
	p1, err := s1.RegisterPlayer(Profile{UUID: OfflineUUID("Alice"), Name: "Alice"}, nil)
	if err != nil {
		t.Fatalf("s1.RegisterPlayer: %v", err)
	}
	p2, err := s2.RegisterPlayer(Profile{UUID: OfflineUUID("Bob"), Name: "Bob"}, nil)
	if err != nil {
		t.Fatalf("s2.RegisterPlayer: %v", err)
	}
	_ = s1.getPlayerDiggingState(p1)
	_ = s2.getPlayerDiggingState(p2)
	_ = s1.AddPlayerExperience(p1, 25)
	_ = s2.AddPlayerExperience(p2, 50)
	SetSlotArmorTrim(p1, 5, ArmorTrim{Material: "minecraft:gold", Pattern: "minecraft:sentry"})
	SetSlotArmorTrim(p2, 5, ArmorTrim{Material: "minecraft:diamond", Pattern: "minecraft:dune"})

	// Close s1; s2 must remain completely untouched.
	s1.Close()

	// Check remaining *Server sync.Maps purged for s1 and preserved for s2.
	serverSyncChecks := []struct {
		name string
		m    *sync.Map
	}{
		{"serverWardens", &serverWardens},
		{"serverVehicleManagers", &serverVehicleManagers},
	}
	for _, tc := range serverSyncChecks {
		if _, ok := tc.m.Load(s1); ok {
			t.Errorf("%s still holds entry for closed s1", tc.name)
		}
		if _, ok := tc.m.Load(s2); !ok {
			t.Errorf("%s lost entry for live sibling s2", tc.name)
		}
	}
	if s1.blockEntities.sculkStates.Load() != nil || s2.blockEntities.sculkStates.Load() == nil {
		t.Errorf("blockEntities.sculkStates: s1=%v s2=%v", s1.blockEntities.sculkStates.Load() != nil, s2.blockEntities.sculkStates.Load() != nil)
	}
	if s1.blockEntities.mapsRegistry.Load() != nil || s2.blockEntities.mapsRegistry.Load() == nil {
		t.Errorf("blockEntities.mapsRegistry: s1=%v s2=%v", s1.blockEntities.mapsRegistry.Load() != nil, s2.blockEntities.mapsRegistry.Load() != nil)
	}

	// Check per-Server core state slots reset for s1 and preserved for s2.
	if s1.core.worldSettings.Load() != nil || s2.core.worldSettings.Load() == nil {
		t.Errorf("core.worldSettings: s1=%v s2=%v", s1.core.worldSettings.Load() != nil, s2.core.worldSettings.Load() != nil)
	}
	if s1.core.simulationDistance.Load() != 0 || s2.core.simulationDistance.Load() != 12 {
		t.Errorf("core.simulationDistance: s1=%d s2=%d", s1.core.simulationDistance.Load(), s2.core.simulationDistance.Load())
	}
	if s1.core.serverLinks.Load() != nil || s2.core.serverLinks.Load() == nil {
		t.Errorf("core.serverLinks: s1=%v s2=%v", s1.core.serverLinks.Load() != nil, s2.core.serverLinks.Load() != nil)
	}
	if s1.core.worldBorders.Load() != nil || s2.core.worldBorders.Load() == nil {
		t.Errorf("core.worldBorders: s1=%v s2=%v", s1.core.worldBorders.Load() != nil, s2.core.worldBorders.Load() != nil)
	}
	if s1.core.bossBars.Load() != nil || s2.core.bossBars.Load() == nil {
		t.Errorf("core.bossBars: s1=%v s2=%v", s1.core.bossBars.Load() != nil, s2.core.bossBars.Load() != nil)
	}
	if s1.core.entityTracker.Load() != nil || s2.core.entityTracker.Load() == nil {
		t.Errorf("core.entityTracker: s1=%v s2=%v", s1.core.entityTracker.Load() != nil, s2.core.entityTracker.Load() != nil)
	}
	if s1.core.dimensions.Load() != nil || s2.core.dimensions.Load() == nil {
		t.Errorf("core.dimensions: s1=%v s2=%v", s1.core.dimensions.Load() != nil, s2.core.dimensions.Load() != nil)
	}

	// Check mutex-protected *Server maps.
	beeManagersMu.Lock()
	_, s1Bee := beeManagers[s1]
	_, s2Bee := beeManagers[s2]
	beeManagersMu.Unlock()
	if s1Bee || !s2Bee {
		t.Errorf("beeManagers: s1=%v (want false), s2=%v (want true)", s1Bee, s2Bee)
	}

	pistonVelMu.Lock()
	_, s1Piston := pistonVels[s1]
	_, s2Piston := pistonVels[s2]
	pistonVelMu.Unlock()
	if s1Piston || !s2Piston {
		t.Errorf("pistonVels: s1=%v (want false), s2=%v (want true)", s1Piston, s2Piston)
	}

	villagerPolishRegMu.Lock()
	_, s1Vil := villagerPolishReg[s1]
	_, s2Vil := villagerPolishReg[s2]
	villagerPolishRegMu.Unlock()
	if s1Vil || !s2Vil {
		t.Errorf("villagerPolishReg: s1=%v (want false), s2=%v (want true)", s1Vil, s2Vil)
	}

	endGatewayBERegMu.Lock()
	_, s1Gate := endGatewayBEReg[s1]
	_, s2Gate := endGatewayBEReg[s2]
	endGatewayBERegMu.Unlock()
	if s1Gate || !s2Gate {
		t.Errorf("endGatewayBEReg: s1=%v (want false), s2=%v (want true)", s1Gate, s2Gate)
	}

	// Check composite serverEntityKey & playerDigKey maps.
	if _, ok := playerDiggingStates.Load(playerDigKey{srv: s1, uuid: p1.Profile.UUID}); ok {
		t.Errorf("playerDiggingStates still holds s1 entry")
	}
	if _, ok := playerDiggingStates.Load(playerDigKey{srv: s2, uuid: p2.Profile.UUID}); !ok {
		t.Errorf("playerDiggingStates lost s2 entry")
	}
	if s1.IsSpiderClimbing(sharedEntID) || !s2.IsSpiderClimbing(sharedEntID) {
		t.Errorf("spiderClimbingFlags: s1=%v s2=%v", s1.IsSpiderClimbing(sharedEntID), s2.IsSpiderClimbing(sharedEntID))
	}
	if s1.IsCreeperCharged(sharedEntID) || !s2.IsCreeperCharged(sharedEntID) {
		t.Errorf("creeperChargedMap: s1=%v s2=%v", s1.IsCreeperCharged(sharedEntID), s2.IsCreeperCharged(sharedEntID))
	}
	if _, ok := boatBubbleColumnTicks.Load(serverEntityKey{srv: s1, entityID: sharedEntID}); ok {
		t.Errorf("boatBubbleColumnTicks still holds s1 entry")
	}
	if _, ok := boatBubbleColumnTicks.Load(serverEntityKey{srv: s2, entityID: sharedEntID}); !ok {
		t.Errorf("boatBubbleColumnTicks lost s2 entry")
	}
	if _, ok := serverEntityPowderSnowStates.Load(serverEntityKey{srv: s1, entityID: sharedEntID}); ok {
		t.Errorf("serverEntityPowderSnowStates still holds s1 entry")
	}
	if got := s2.EntityTicksFrozen(sharedEntID); got != 70 {
		t.Errorf("s2 EntityTicksFrozen = %d, want 70", got)
	}
	if name, _, _, _ := s1.GetSlimeOrMagmaCubeCustomProps2612(sharedEntID); name != "" {
		t.Errorf("slimeSplitPropsByEntity still holds s1 entry: %q", name)
	}
	if name, _, _, _ := s2.GetSlimeOrMagmaCubeCustomProps2612(sharedEntID); name != "s2" {
		t.Errorf("slimeSplitPropsByEntity lost s2 entry: got %q, want %q", name, "s2")
	}

	// Check remaining player p1 was cleaned up by s1.Close(), while p2 remains intact.
	if _, ok := playerXPStates.Load(p1); ok {
		t.Errorf("playerXPStates still holds p1 after s1.Close()")
	}
	if _, ok := playerXPStates.Load(p2); !ok {
		t.Errorf("playerXPStates lost p2 after s1.Close()")
	}
	playerArmorTrimMu.Lock()
	_, p1Trim := playerArmorTrims[p1]
	_, p2Trim := playerArmorTrims[p2]
	playerArmorTrimMu.Unlock()
	if p1Trim || !p2Trim {
		t.Errorf("playerArmorTrims: p1=%v (want false), p2=%v (want true)", p1Trim, p2Trim)
	}

	// Verify Overworld, Nether, and End caches on s1 were closed while s2's caches remain intact.
	if s1.Chunks().HasPortalPOI(poiPos) {
		t.Errorf("s1 Overworld cache was not closed by s1.Close()")
	}
	if s1Nether.HasPortalPOI(poiPos) {
		t.Errorf("s1 Nether cache was not closed by s1.Close()")
	}
	if s1End.HasPortalPOI(poiPos) {
		t.Errorf("s1 End cache was not closed by s1.Close()")
	}
	if !s2.Chunks().HasPortalPOI(poiPos) {
		t.Errorf("s2 Overworld cache lost state after s1.Close()")
	}
	if !s2Nether.HasPortalPOI(poiPos) {
		t.Errorf("s2 Nether cache lost state after s1.Close()")
	}
}

func TestPlayerCleanupOnUnregisterWithoutAffectingSibling(t *testing.T) {
	srv := newTestCleanupServer(t, "")
	defer srv.Close()

	alice, err := srv.RegisterPlayer(Profile{UUID: OfflineUUID("Alice"), Name: "Alice"}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer Alice: %v", err)
	}
	bob, err := srv.RegisterPlayer(Profile{UUID: OfflineUUID("Bob"), Name: "Bob"}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer Bob: %v", err)
	}

	// Populate ALL 32 package-level *PlayerSession sync.Maps for both alice and bob
	// using each subsystem's real value types so SavePlayerData/UnregisterPlayer run cleanly.
	playerActiveBeds.Store(alice, bedOccupancyEntry{dim: world.DimensionOverworld, headPos: world.BlockPos{X: 1, Y: 64, Z: 1}})
	playerActiveBeds.Store(bob, bedOccupancyEntry{dim: world.DimensionOverworld, headPos: world.BlockPos{X: 5, Y: 64, Z: 5}})
	_ = getContainerTracker(alice)
	_ = getContainerTracker(bob)
	_ = getAdvancementTracker(alice)
	_ = getAdvancementTracker(bob)
	_ = getPlayerStatsState(alice)
	_ = getPlayerStatsState(bob)
	_ = getPlayerDimState(alice)
	_ = getPlayerDimState(bob)
	_ = getPlayerPortalState(alice)
	_ = getPlayerPortalState(bob)
	_ = getPlayerXPState(alice)
	_ = getPlayerXPState(bob)
	_ = getPlayerEffectTracker(alice)
	_ = getPlayerEffectTracker(bob)
	_ = getHungerState(alice)
	_ = getHungerState(bob)
	_ = getSurvivalState(alice)
	_ = getSurvivalState(bob)
	_ = getCombatState(alice)
	_ = getCombatState(bob)
	_ = getItemMetaTracker(alice)
	_ = getItemMetaTracker(bob)
	_ = getBannerMetaTracker(alice)
	_ = getBannerMetaTracker(bob)
	_ = getBookMetaTracker(alice)
	_ = getBookMetaTracker(bob)
	_ = getDyedColorTracker(alice)
	_ = getDyedColorTracker(bob)
	_ = getBundleTracker(alice)
	_ = getBundleTracker(bob)
	_ = getCarriedBookTracker(alice)
	_ = getCarriedBookTracker(bob)
	_ = getFireworkSlotState(alice)
	_ = getFireworkSlotState(bob)
	_ = getLodestoneSlotState(alice)
	_ = getLodestoneSlotState(bob)
	_ = getMapMetaTracker(alice)
	_ = getMapMetaTracker(bob)
	_ = getPotionMetaTracker(alice)
	_ = getPotionMetaTracker(bob)
	_ = getOminousBottleMeta(alice)
	_ = getOminousBottleMeta(bob)
	_ = getRecipeBookTracker(alice)
	_ = getRecipeBookTracker(bob)
	_ = getShulkerSlotTracker(alice)
	_ = getShulkerSlotTracker(bob)
	_ = getGoatHornTracker(alice)
	_ = getGoatHornTracker(bob)
	_ = getElytraState(alice)
	_ = getElytraState(bob)
	_ = srv.playerNetState(alice)
	_ = srv.playerNetState(bob)
	_ = getPlayerWardenTracker(alice)
	_ = getPlayerWardenTracker(bob)
	playerAirSupplyMap.Store(alice, int32(250))
	playerAirSupplyMap.Store(bob, int32(300))
	playerSwimmingMap.Store(alice, true)
	playerSwimmingMap.Store(bob, true)
	activePlayerEnderPearls.Store(alice, []int32{101})
	activePlayerEnderPearls.Store(bob, []int32{202})
	playerClientInfoStore.Store(alice, ClientInformationState{Language: "en_us"})
	playerClientInfoStore.Store(bob, ClientInformationState{Language: "en_gb"})

	allPlayerSyncMaps := []struct {
		name string
		m    *sync.Map
	}{
		{"playerAdvancements", &playerAdvancements},
		{"playerBannerMetas", &playerBannerMetas},
		{"playerActiveBeds", &playerActiveBeds},
		{"playerBookMetas", &playerBookMetas},
		{"playerDyedColors", &playerDyedColors},
		{"playerCombatStates", &playerCombatStates},
		{"playerContainers", &playerContainers},
		{"playerBundles", &playerBundles},
		{"playerCarriedBooks", &playerCarriedBooks},
		{"playerDimensions", &playerDimensions},
		{"playerEffects", &playerEffects},
		{"playerElytraStates", &playerElytraStates},
		{"playerItemMetas", &playerItemMetas},
		{"playerXPStates", &playerXPStates},
		{"playerFireworkSlots", &playerFireworkSlots},
		{"activePlayerEnderPearls", &activePlayerEnderPearls},
		{"playerClientInfoStore", &playerClientInfoStore},
		{"playerHungerStates", &playerHungerStates},
		{"playerLodestoneSlots", &playerLodestoneSlots},
		{"playerMapMetas", &playerMapMetas},
		{"playerCommonNetStates", &playerCommonNetStates},
		{"playerPortals", &playerPortals},
		{"playerPotionMetas", &playerPotionMetas},
		{"playerOminousBottles", &playerOminousBottles},
		{"playerRecipeBooks", &playerRecipeBooks},
		{"playerAirSupplyMap", &playerAirSupplyMap},
		{"playerWardenTrackers", &playerWardenTrackers},
		{"playerStatsMap", &playerStatsMap},
		{"playerSwimmingMap", &playerSwimmingMap},
		{"playerShulkerSlots", &playerShulkerSlots},
		{"playerSurvivalStates", &playerSurvivalStates},
		{"playerGoatHorns", &playerGoatHorns},
	}
	for _, entry := range allPlayerSyncMaps {
		if _, ok := entry.m.Load(alice); !ok {
			t.Fatalf("setup failed: %s missing alice", entry.name)
		}
		if _, ok := entry.m.Load(bob); !ok {
			t.Fatalf("setup failed: %s missing bob", entry.name)
		}
	}

	// Package-level mutex-protected playerArmorTrims & composite playerDiggingStates.
	SetSlotArmorTrim(alice, 5, ArmorTrim{Material: "minecraft:gold", Pattern: "minecraft:sentry"})
	SetSlotArmorTrim(bob, 5, ArmorTrim{Material: "minecraft:iron", Pattern: "minecraft:vex"})
	_ = srv.getPlayerDiggingState(alice)
	_ = srv.getPlayerDiggingState(bob)

	// Populate ALL 17 per-server manager player sub-maps for both alice and bob.
	aqMgr := srv.aquaticManager()
	aqMgr.mu.Lock()
	aqMgr.bucketedFish[alice] = bucketedFishInfo{FishType: "minecraft:cod"}
	aqMgr.bucketedFish[bob] = bucketedFishInfo{FishType: "minecraft:salmon"}
	aqMgr.mu.Unlock()

	axMgr := srv.axolotlManager()
	axMgr.mu.Lock()
	axMgr.bucketedMap[alice] = bucketedAxolotlInfo{Variant: 1}
	axMgr.bucketedMap[bob] = bucketedAxolotlInfo{Variant: 2}
	axMgr.mu.Unlock()

	bb := srv.bossBars()
	barID := [16]byte{1, 2, 3}
	bb.mu.Lock()
	bb.runtimeBars[barID] = &RuntimeBossBar{
		UUID: barID,
		viewers: map[*PlayerSession]struct{}{
			alice: {},
			bob:   {},
		},
	}
	bb.mu.Unlock()

	srv.SetPlayerFireTicks(alice, 40)
	srv.SetPlayerFireTicks(bob, 60)

	dp := srv.decoratedPotStore()
	dp.mu.Lock()
	dp.slotSherds[alice] = map[int][4]string{0: DefaultDecoratedPotSherds()}
	dp.slotSherds[bob] = map[int][4]string{0: DefaultDecoratedPotSherds()}
	dp.mu.Unlock()

	ft := srv.fishingTracker()
	ft.mu.Lock()
	ft.byOwner[alice] = &FishingBobberState{EntityID: 1001, Owner: alice}
	ft.byOwner[bob] = &FishingBobberState{EntityID: 1002, Owner: bob}
	ft.lastCatch[alice] = FishingLootDrop{Stack: world.NewNamedItemStack("minecraft:cod", 1)}
	ft.lastCatch[bob] = FishingLootDrop{Stack: world.NewNamedItemStack("minecraft:salmon", 1)}
	ft.mu.Unlock()

	gm := srv.goatManager()
	gm.mu.Lock()
	gm.playerHornTick[alice] = 10
	gm.playerHornTick[bob] = 20
	gm.mu.Unlock()

	sm := srv.shulkerMgr()
	sm.mu.Lock()
	sm.levitationStartY[alice] = 64.0
	sm.levitationStartY[bob] = 70.0
	sm.mu.Unlock()

	ls := srv.lecternStore()
	ls.mu.Lock()
	ls.openBy[alice] = openLecternSessionState{containerID: 1}
	ls.openBy[bob] = openLecternSessionState{containerID: 2}
	ls.mu.Unlock()

	ms := srv.mapStore()
	ms.mu.Lock()
	ms.holding[alice] = map[int32]*mapHoldingProgress{1: {}}
	ms.holding[bob] = map[int32]*mapHoldingProgress{2: {}}
	ms.mu.Unlock()

	rm := srv.rangedManager()
	rm.mu.Lock()
	rm.players[alice] = &playerRangedDrawState{drawTicks: 5}
	rm.players[bob] = &playerRangedDrawState{drawTicks: 10}
	rm.mu.Unlock()

	tm := srv.tadpoleManager()
	tm.mu.Lock()
	tm.bucketedAge[alice] = 100
	tm.bucketedAge[bob] = 200
	tm.mu.Unlock()

	vm := srv.vehicleManager()
	vm.mu.Lock()
	vm.byPassengerPlayer[alice] = 500
	vm.byPassengerPlayer[bob] = 501
	vm.playerInputs[alice] = PlayerInput{Forward: true}
	vm.playerInputs[bob] = PlayerInput{Backward: true}
	vm.mu.Unlock()

	wm := srv.wardenManager()
	wm.mu.Lock()
	wm.shieldLocks[alice] = 100
	wm.shieldLocks[bob] = 100
	wm.mu.Unlock()

	wb := srv.worldBorderState()
	wb.damageTick.Store(alice, 12)
	wb.damageTick.Store(bob, 24)

	// Unregister Alice; Bob must remain unaffected.
	srv.UnregisterPlayer(alice)
	// Double unregister and nil unregister must be safe.
	srv.UnregisterPlayer(alice)
	srv.UnregisterPlayer(nil)

	for _, entry := range allPlayerSyncMaps {
		if _, ok := entry.m.Load(alice); ok {
			t.Errorf("%s still holds entry for unregistered alice", entry.name)
		}
		if _, ok := entry.m.Load(bob); !ok {
			t.Errorf("%s lost entry for online bob", entry.name)
		}
	}

	playerArmorTrimMu.Lock()
	_, aliceTrim := playerArmorTrims[alice]
	_, bobTrim := playerArmorTrims[bob]
	playerArmorTrimMu.Unlock()
	if aliceTrim || !bobTrim {
		t.Errorf("playerArmorTrims: alice=%v (want false), bob=%v (want true)", aliceTrim, bobTrim)
	}

	if _, ok := playerDiggingStates.Load(playerDigKey{srv: srv, uuid: alice.Profile.UUID}); ok {
		t.Errorf("playerDiggingStates still holds alice")
	}
	if _, ok := playerDiggingStates.Load(playerDigKey{srv: srv, uuid: bob.Profile.UUID}); !ok {
		t.Errorf("playerDiggingStates lost bob")
	}

	// Verify all 17 per-server manager sub-maps purged alice and preserved bob.
	aqMgr.mu.RLock()
	_, aFish := aqMgr.bucketedFish[alice]
	_, bFish := aqMgr.bucketedFish[bob]
	aqMgr.mu.RUnlock()
	if aFish || !bFish {
		t.Errorf("aquaticManagers.bucketedFish: alice=%v bob=%v", aFish, bFish)
	}

	axMgr.mu.RLock()
	_, aAx := axMgr.bucketedMap[alice]
	_, bAx := axMgr.bucketedMap[bob]
	axMgr.mu.RUnlock()
	if aAx || !bAx {
		t.Errorf("axolotlManagers.bucketedMap: alice=%v bob=%v", aAx, bAx)
	}

	bb.mu.RLock()
	_, aBB := bb.runtimeBars[barID].viewers[alice]
	_, bBB := bb.runtimeBars[barID].viewers[bob]
	bb.mu.RUnlock()
	if aBB || !bBB {
		t.Errorf("bossBarStores.runtimeBars.viewers: alice=%v bob=%v", aBB, bBB)
	}

	fs := srv.fireState()
	fs.mu.Lock()
	_, aFire := fs.playerTicks[alice]
	_, bFire := fs.playerTicks[bob]
	fs.mu.Unlock()
	if aFire || !bFire {
		t.Errorf("serverFireStates.playerTicks: alice=%v bob=%v", aFire, bFire)
	}

	dp.mu.Lock()
	_, aDP := dp.slotSherds[alice]
	_, bDP := dp.slotSherds[bob]
	dp.mu.Unlock()
	if aDP || !bDP {
		t.Errorf("serverDecoratedPots.slotSherds: alice=%v bob=%v", aDP, bDP)
	}

	ft.mu.Lock()
	_, aFishOwn := ft.byOwner[alice]
	_, bFishOwn := ft.byOwner[bob]
	_, aFishCatch := ft.lastCatch[alice]
	_, bFishCatch := ft.lastCatch[bob]
	ft.mu.Unlock()
	if aFishOwn || !bFishOwn || aFishCatch || !bFishCatch {
		t.Errorf("serverFishingStates: byOwner(a=%v,b=%v) lastCatch(a=%v,b=%v)", aFishOwn, bFishOwn, aFishCatch, bFishCatch)
	}

	gm.mu.RLock()
	_, aGoat := gm.playerHornTick[alice]
	_, bGoat := gm.playerHornTick[bob]
	gm.mu.RUnlock()
	if aGoat || !bGoat {
		t.Errorf("goatManagers.playerHornTick: alice=%v bob=%v", aGoat, bGoat)
	}

	sm.mu.RLock()
	_, aShulker := sm.levitationStartY[alice]
	_, bShulker := sm.levitationStartY[bob]
	sm.mu.RUnlock()
	if aShulker || !bShulker {
		t.Errorf("serverShulkerManagers.levitationStartY: alice=%v bob=%v", aShulker, bShulker)
	}

	ls.mu.RLock()
	_, aLec := ls.openBy[alice]
	_, bLec := ls.openBy[bob]
	ls.mu.RUnlock()
	if aLec || !bLec {
		t.Errorf("lecternStores.openBy: alice=%v bob=%v", aLec, bLec)
	}

	ms.mu.RLock()
	_, aMap := ms.holding[alice]
	_, bMap := ms.holding[bob]
	ms.mu.RUnlock()
	if aMap || !bMap {
		t.Errorf("serverMapsRegistry.holding: alice=%v bob=%v", aMap, bMap)
	}

	rm.mu.Lock()
	_, aRanged := rm.players[alice]
	_, bRanged := rm.players[bob]
	rm.mu.Unlock()
	if aRanged || !bRanged {
		t.Errorf("serverRangedManagers.players: alice=%v bob=%v", aRanged, bRanged)
	}

	tm.mu.RLock()
	_, aTad := tm.bucketedAge[alice]
	_, bTad := tm.bucketedAge[bob]
	tm.mu.RUnlock()
	if aTad || !bTad {
		t.Errorf("tadpoleManagers.bucketedAge: alice=%v bob=%v", aTad, bTad)
	}

	vm.mu.Lock()
	_, aVehPass := vm.byPassengerPlayer[alice]
	_, bVehPass := vm.byPassengerPlayer[bob]
	_, aVehIn := vm.playerInputs[alice]
	_, bVehIn := vm.playerInputs[bob]
	vm.mu.Unlock()
	if aVehPass || !bVehPass || aVehIn || !bVehIn {
		t.Errorf("serverVehicleManagers: pass(a=%v,b=%v) inputs(a=%v,b=%v)", aVehPass, bVehPass, aVehIn, bVehIn)
	}

	wm.mu.RLock()
	_, aWarden := wm.shieldLocks[alice]
	_, bWarden := wm.shieldLocks[bob]
	wm.mu.RUnlock()
	if aWarden || !bWarden {
		t.Errorf("serverWardens.shieldLocks: alice=%v bob=%v", aWarden, bWarden)
	}

	_, aWB := wb.damageTick.Load(alice)
	_, bWB := wb.damageTick.Load(bob)
	if aWB || !bWB {
		t.Errorf("serverWorldBorders.damageTick: alice=%v bob=%v", aWB, bWB)
	}
}

func TestUnregisterPlayerSavesBeforeCleanup(t *testing.T) {
	dir := t.TempDir()
	srv := newTestCleanupServer(t, dir)
	defer srv.Close()

	prof := Profile{UUID: OfflineUUID("Saver"), Name: "Saver"}
	sess1, err := srv.RegisterPlayer(prof, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer #1: %v", err)
	}
	_ = srv.AddPlayerExperience(sess1, 100)
	srv.AwardCustomStat(sess1, StatJump, 7)
	srv.GrantAdvancement(sess1, "minecraft:story/root")

	srv.UnregisterPlayer(sess1)

	// In-memory maps must be purged for sess1.
	if _, ok := playerXPStates.Load(sess1); ok {
		t.Fatalf("playerXPStates was not cleaned up for disconnected sess1")
	}
	if _, ok := playerStatsMap.Load(sess1); ok {
		t.Fatalf("playerStatsMap was not cleaned up for disconnected sess1")
	}
	if _, ok := playerAdvancements.Load(sess1); ok {
		t.Fatalf("playerAdvancements was not cleaned up for disconnected sess1")
	}

	// Reconnecting must restore the data that was persisted before cleanup.
	sess2, err := srv.RegisterPlayer(prof, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer #2: %v", err)
	}
	defer srv.UnregisterPlayer(sess2)

	if got := sess2.TotalExperience(); got != 100 {
		t.Errorf("restored TotalExperience = %d, want 100", got)
	}
	if got := srv.GetPlayerStat(sess2, StatTypeCustom, StatJump); got != 7 {
		t.Errorf("restored StatJump = %d, want 7", got)
	}
	if !sess2.HasCompletedAdvancement("minecraft:story/root") {
		t.Errorf("expected advancement minecraft:story/root to survive disconnect save")
	}
}

func TestPlayerCleanupDoesNotLazilyAllocateManagers(t *testing.T) {
	srv := newTestCleanupServer(t, "")
	defer srv.Close()

	sess, err := srv.RegisterPlayer(Profile{UUID: OfflineUUID("Idle"), Name: "Idle"}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer: %v", err)
	}
	srv.UnregisterPlayer(sess)

	// None of these unused subsystem managers should have been allocated by UnregisterPlayer.
	for _, tc := range []struct {
		name string
		m    *sync.Map
	}{
		{"serverRangedManagers", &serverRangedManagers},
		{"tadpoleManagers", &tadpoleManagers},
		{"serverWardens", &serverWardens},
	} {
		if _, ok := tc.m.Load(srv); ok {
			t.Errorf("UnregisterPlayer lazily allocated unused subsystem %s", tc.name)
		}
	}
	if srv.mobManagers.aquatic.Load() != nil {
		t.Errorf("UnregisterPlayer lazily allocated unused subsystem mobManagers.aquatic")
	}
	if srv.mobManagers.axolotls.Load() != nil {
		t.Errorf("UnregisterPlayer lazily allocated unused subsystem mobManagers.axolotls")
	}
	if srv.mobManagers.fishing.Load() != nil {
		t.Errorf("UnregisterPlayer lazily allocated unused subsystem mobManagers.fishing")
	}
	if srv.mobManagers.goats.Load() != nil {
		t.Errorf("UnregisterPlayer lazily allocated unused subsystem mobManagers.goats")
	}
	if srv.mobManagers.shulkers.Load() != nil {
		t.Errorf("UnregisterPlayer lazily allocated unused subsystem mobManagers.shulkers")
	}
	if srv.core.bossBars.Load() != nil {
		t.Errorf("UnregisterPlayer lazily allocated unused subsystem core.bossBars")
	}
	if srv.core.worldBorders.Load() != nil {
		t.Errorf("UnregisterPlayer lazily allocated unused subsystem core.worldBorders")
	}
	if srv.blockEntities.fireStates.Load() != nil {
		t.Errorf("UnregisterPlayer lazily allocated unused subsystem blockEntities.fireStates")
	}
	if srv.blockEntities.decoratedPots.Load() != nil {
		t.Errorf("UnregisterPlayer lazily allocated unused subsystem blockEntities.decoratedPots")
	}
	if srv.blockEntities.lecterns.Load() != nil {
		t.Errorf("UnregisterPlayer lazily allocated unused subsystem blockEntities.lecterns")
	}
	if srv.blockEntities.mapsRegistry.Load() != nil {
		t.Errorf("UnregisterPlayer lazily allocated unused subsystem blockEntities.mapsRegistry")
	}
}

func exprSource(fset *token.FileSet, e ast.Expr) string {
	var buf bytes.Buffer
	_ = printer.Fprint(&buf, fset, e)
	return buf.String()
}

// TestAllGlobalMapsHaveCleanupHooks parses every non-test source file in
// internal/server/ and verifies that 100% of package-level *Server / *PlayerSession
// maps (sync.Map and mutex-protected Go maps) and per-server manager
// map[*PlayerSession] sub-maps are referenced in cleanup.go.
func TestAllGlobalMapsHaveCleanupHooks(t *testing.T) {
	serverCleanupMu.RLock()
	nServerHooks := len(serverCleanupHooks)
	serverCleanupMu.RUnlock()
	playerCleanupMu.RLock()
	nPlayerHooks := len(playerCleanupHooks)
	playerCleanupMu.RUnlock()
	serverPlayerCleanupMu.RLock()
	nServerPlayerHooks := len(serverPlayerCleanupHooks)
	serverPlayerCleanupMu.RUnlock()
	if nServerHooks == 0 || nPlayerHooks == 0 || nServerPlayerHooks == 0 {
		t.Fatalf("expected non-zero cleanup hooks, got server=%d player=%d serverPlayer=%d",
			nServerHooks, nPlayerHooks, nServerPlayerHooks)
	}

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()

	// Collect all identifiers and selector field names referenced in cleanup.go.
	cleanupFile, err := parser.ParseFile(fset, "cleanup.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse cleanup.go: %v", err)
	}
	cleanupIdents := make(map[string]bool)
	cleanupFields := make(map[string]bool)
	ast.Inspect(cleanupFile, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			cleanupIdents[x.Name] = true
		case *ast.SelectorExpr:
			cleanupFields[x.Sel.Name] = true
		}
		return true
	})

	// Explicit allowlist for package-level sync.Maps whose API is intentionally
	// server-independent (no *Server or *PlayerSession key). Currently empty:
	// every package-level sync.Map must be scoped and purged by cleanup.go.
	allowedNonServerSyncMaps := map[string]bool{}

	var (
		parsedFiles         int
		syncMapCount        int
		goMapCount          int
		perServerSubMaps    int
		missingSyncMaps     []string
		missingGoMaps       []string
		missingSubMapFields []string
	)

	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsedFiles++
		f, err := parser.ParseFile(fset, filepath.Clean(name), nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			switch gd.Tok {
			case token.VAR:
				for _, spec := range gd.Specs {
					vs := spec.(*ast.ValueSpec)
					typStr := ""
					if vs.Type != nil {
						typStr = exprSource(fset, vs.Type)
					}
					for i, ident := range vs.Names {
						valStr := ""
						if i < len(vs.Values) {
							valStr = exprSource(fset, vs.Values[i])
						}
						if typStr == "sync.Map" {
							syncMapCount++
							if !allowedNonServerSyncMaps[ident.Name] && !cleanupIdents[ident.Name] {
								missingSyncMaps = append(missingSyncMaps, name+":"+ident.Name)
							}
							continue
						}
						isScopedGoMap := (strings.HasPrefix(typStr, "map[") || strings.Contains(valStr, "make(map[")) &&
							(strings.Contains(typStr, "*Server") || strings.Contains(typStr, "*PlayerSession") ||
								strings.Contains(typStr, "serverEntityKey") || strings.Contains(typStr, "playerDigKey") ||
								strings.Contains(valStr, "*Server") || strings.Contains(valStr, "*PlayerSession") ||
								strings.Contains(valStr, "serverEntityKey") || strings.Contains(valStr, "playerDigKey"))
						if isScopedGoMap {
							goMapCount++
							if !cleanupIdents[ident.Name] {
								missingGoMaps = append(missingGoMaps, name+":"+ident.Name)
							}
						}
					}
				}
			case token.TYPE:
				for _, spec := range gd.Specs {
					ts := spec.(*ast.TypeSpec)
					st, ok := ts.Type.(*ast.StructType)
					if !ok || st.Fields == nil {
						continue
					}
					for _, field := range st.Fields.List {
						tstr := exprSource(fset, field.Type)
						cstr := ""
						if field.Comment != nil {
							cstr = strings.TrimSpace(field.Comment.Text())
						}
						isPlayerMapField := strings.HasPrefix(tstr, "map[*PlayerSession]") ||
							(tstr == "sync.Map" && strings.Contains(cstr, "map[*PlayerSession]"))
						if !isPlayerMapField {
							continue
						}
						for _, fn := range field.Names {
							perServerSubMaps++
							if !cleanupFields[fn.Name] {
								missingSubMapFields = append(missingSubMapFields, name+":"+ts.Name.Name+"."+fn.Name)
							}
						}
					}
				}
			}
		}
	}

	if parsedFiles < 50 {
		t.Fatalf("parsed only %d files; expected full internal/server package", parsedFiles)
	}
	if syncMapCount < 55 {
		t.Fatalf("found only %d package-level sync.Maps; expected >= 55", syncMapCount)
	}
	if goMapCount < 6 {
		t.Fatalf("found only %d scoped package-level Go maps; expected >= 6", goMapCount)
	}
	if perServerSubMaps < 17 {
		t.Fatalf("found only %d per-server player sub-maps; expected >= 17", perServerSubMaps)
	}
	if len(missingSyncMaps) > 0 {
		t.Errorf("package-level sync.Maps missing cleanup hooks: %v", missingSyncMaps)
	}
	if len(missingGoMaps) > 0 {
		t.Errorf("package-level *Server/*PlayerSession Go maps missing cleanup hooks: %v", missingGoMaps)
	}
	if len(missingSubMapFields) > 0 {
		t.Errorf("per-server manager *PlayerSession sub-map fields missing cleanup hooks: %v", missingSubMapFields)
	}
}
