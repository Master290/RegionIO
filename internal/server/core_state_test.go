package server

import (
	"sync"
	"testing"

	"regionio/internal/world"
)

func TestServerCoreStateIsolationAndCloseCleanup(t *testing.T) {
	newSrv := func() *Server {
		cfg := DefaultConfig()
		cfg.WorldDir = ""
		cfg.CompressionThreshold = -1
		s, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
		if err != nil {
			t.Fatalf("NewWithCache: %v", err)
		}
		return s
	}

	s1 := newSrv()
	s2 := newSrv()
	defer s2.Close()

	// Exercise all 18 migrated per-Server core state subsystems independently on s1 and s2.
	_ = s1.dimState()
	_ = s2.dimState()

	s1.SetDifficulty(DifficultyHard)
	s2.SetDifficulty(DifficultyPeaceful)

	s1.SetSimulationDistance(6)
	s2.SetSimulationDistance(14)

	s1.SetServerLinks([]ServerLinkEntry{{CustomLabel: TextComponent("S1"), URL: "https://s1.example"}})
	s2.SetServerLinks([]ServerLinkEntry{{CustomLabel: TextComponent("S2"), URL: "https://s2.example"}})

	s1.WorldBorder().SetSize(250)
	s2.WorldBorder().SetSize(750)

	s1.SetWorldSpawn(10, 64, 20, 90)
	s2.SetWorldSpawn(-30, 70, 40, 180)

	_ = s1.entityTracker()
	_ = s2.entityTracker()

	s1.AddChunkTicket(world.DimensionOverworld, 1, 2, TicketTypeForced, 0, 0)
	s2.AddChunkTicket(world.DimensionOverworld, 9, 8, TicketTypeForced, 0, 0)

	s1.recordCorruptedChunkRecovery()
	s2.recordCorruptedChunkRecovery()

	_ = s1.scoreboard()
	_ = s2.scoreboard()

	_ = s1.bossBars()
	_ = s2.bossBars()

	_ = s1.tabListState()
	_ = s2.tabListState()

	s1.SetTickRate(30)
	s2.SetTickRate(15)

	_ = s1.hungerRules()
	_ = s2.hungerRules()

	_ = s1.entityEffectState()
	_ = s2.entityEffectState()

	_ = s1.portalManager()
	_ = s2.portalManager()

	_ = s1.raidManager()
	_ = s2.raidManager()

	_ = s1.xpOrbState()
	_ = s2.xpOrbState()

	// Verify strict isolation between s1 and s2 before Close.
	if s1.Difficulty() != DifficultyHard || s2.Difficulty() != DifficultyPeaceful {
		t.Fatalf("difficulty isolation failed: s1=%v s2=%v", s1.Difficulty(), s2.Difficulty())
	}
	if s1.SimulationDistance() != 6 || s2.SimulationDistance() != 14 {
		t.Fatalf("simulation distance isolation failed: s1=%d s2=%d", s1.SimulationDistance(), s2.SimulationDistance())
	}
	if s1.WorldBorder().Size() != 250 || s2.WorldBorder().Size() != 750 {
		t.Fatalf("world border isolation failed: s1=%v s2=%v", s1.WorldBorder().Size(), s2.WorldBorder().Size())
	}
	if r1, _, _, _ := s1.TickState(); r1 != 30 {
		t.Fatalf("s1 tick rate = %v, want 30", r1)
	}
	if r2, _, _, _ := s2.TickState(); r2 != 15 {
		t.Fatalf("s2 tick rate = %v, want 15", r2)
	}

	// Close s1: every single core slot on s1 must be released, while s2 stays 100% intact.
	s1.Close()

	checkReset := func(name string, cleared bool, siblingLive bool) {
		t.Helper()
		if !cleared {
			t.Errorf("s1.Close() failed to clear core.%s", name)
		}
		if !siblingLive {
			t.Errorf("s1.Close() unexpectedly cleared sibling s2.core.%s", name)
		}
	}
	checkReset("dimensions", s1.core.dimensions.Load() == nil, s2.core.dimensions.Load() != nil)
	checkReset("worldSettings", s1.core.worldSettings.Load() == nil, s2.core.worldSettings.Load() != nil)
	checkReset("simulationDistance", s1.core.simulationDistance.Load() == 0, s2.core.simulationDistance.Load() == 14)
	checkReset("serverLinks", s1.core.serverLinks.Load() == nil, s2.core.serverLinks.Load() != nil)
	checkReset("worldBorders", s1.core.worldBorders.Load() == nil, s2.core.worldBorders.Load() != nil)
	checkReset("worldSpawns", s1.core.worldSpawns.Load() == nil, s2.core.worldSpawns.Load() != nil)
	checkReset("entityTracker", s1.core.entityTracker.Load() == nil, s2.core.entityTracker.Load() != nil)
	checkReset("chunkTickets", s1.core.chunkTickets.Load() == nil, s2.core.chunkTickets.Load() != nil)
	checkReset("resilience", s1.core.resilience.Load() == nil, s2.core.resilience.Load() != nil)
	checkReset("scoreboards", s1.core.scoreboards.Load() == nil, s2.core.scoreboards.Load() != nil)
	checkReset("bossBars", s1.core.bossBars.Load() == nil, s2.core.bossBars.Load() != nil)
	checkReset("tabStates", s1.core.tabStates.Load() == nil, s2.core.tabStates.Load() != nil)
	checkReset("auxStates", s1.core.auxStates.Load() == nil, s2.core.auxStates.Load() != nil)
	checkReset("hungerRules", s1.core.hungerRules.Load() == nil, s2.core.hungerRules.Load() != nil)
	checkReset("entityEffects", s1.core.entityEffects.Load() == nil, s2.core.entityEffects.Load() != nil)
	checkReset("portalManagers", s1.core.portalManagers.Load() == nil, s2.core.portalManagers.Load() != nil)
	checkReset("raids", s1.core.raids.Load() == nil, s2.core.raids.Load() != nil)
	checkReset("xpOrbs", s1.core.xpOrbs.Load() == nil, s2.core.xpOrbs.Load() != nil)
}

func TestServerBlockEntityStateIsolationAndCloseCleanup(t *testing.T) {
	newSrv := func() *Server {
		cfg := DefaultConfig()
		cfg.WorldDir = ""
		cfg.CompressionThreshold = -1
		s, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
		if err != nil {
			t.Fatalf("NewWithCache: %v", err)
		}
		return s
	}

	s1 := newSrv()
	s2 := newSrv()
	defer s2.Close()

	// Exercise all 25 migrated per-Server block-entity state slots on both servers.
	for _, s := range []*Server{s1, s2} {
		_ = s.brushableStore()
		_ = s.bannerStore()
		_ = s.beaconState()
		_ = s.bellStore()
		_ = s.brewingState()
		_ = s.campfireState()
		_ = s.fireState()
		_ = s.mobSpawnerStore()
		_ = s.conduitState()
		_ = s.chestState()
		_ = s.droppedBundleStore()
		_ = s.copperBlockEntityStore()
		_ = s.crafterTimers()
		_ = s.decoratedPotStore()
		_ = s.dispenserState()
		_ = s.furnaceState()
		_ = s.hopperState()
		_ = s.jukeboxStore()
		_ = s.lecternStore()
		_ = s.mapStore()
		_ = s.skullSoundStore()
		_ = s.sculkState()
		_ = s.signStore()
	}

	var s1BellCalls, s2BellCalls int
	s1.SetBellRungHook(func(dim string, x, y, z int, direction string, ringerEntityID int32) { s1BellCalls++ })
	s2.SetBellRungHook(func(dim string, x, y, z int, direction string, ringerEntityID int32) { s2BellCalls++ })

	s1.SetCustomCommandBlockDispatcher(func(dim string, x, y, z int, cmd string) (int, string, bool) { return 1, "s1", true })
	s2.SetCustomCommandBlockDispatcher(func(dim string, x, y, z int, cmd string) (int, string, bool) { return 2, "s2", true })

	// Verify strict pointer & behavior isolation between s1 and s2.
	if s1.furnaceState() == s2.furnaceState() || s1.hopperState() == s2.hopperState() || s1.mapStore() == s2.mapStore() {
		t.Fatal("s1 and s2 unexpectedly share blockEntities store pointers")
	}
	if fn := s1.bellRungHook(); fn != nil {
		fn(world.DimensionOverworld, 0, 64, 0, "north", 0)
	}
	if s1BellCalls != 1 || s2BellCalls != 0 {
		t.Fatalf("bellRungHook isolation failed: s1=%d s2=%d", s1BellCalls, s2BellCalls)
	}
	if sc, out := s1.ExecuteCommandBlockCommand(world.DimensionOverworld, 0, 64, 0, "custom", ""); sc != 1 || out != "s1" {
		t.Fatalf("s1 custom cmd block = (%d,%q), want (1,s1)", sc, out)
	}
	if sc, out := s2.ExecuteCommandBlockCommand(world.DimensionOverworld, 0, 64, 0, "custom", ""); sc != 2 || out != "s2" {
		t.Fatalf("s2 custom cmd block = (%d,%q), want (2,s2)", sc, out)
	}

	// Close s1: every single blockEntities slot on s1 must clear while s2 stays intact.
	s1.Close()

	checkReset := func(name string, cleared bool, siblingLive bool) {
		t.Helper()
		if !cleared {
			t.Errorf("s1.Close() failed to clear blockEntities.%s", name)
		}
		if !siblingLive {
			t.Errorf("s1.Close() unexpectedly cleared sibling s2.blockEntities.%s", name)
		}
	}
	checkReset("brushables", s1.blockEntities.brushables.Load() == nil, s2.blockEntities.brushables.Load() != nil)
	checkReset("banners", s1.blockEntities.banners.Load() == nil, s2.blockEntities.banners.Load() != nil)
	checkReset("beacons", s1.blockEntities.beacons.Load() == nil, s2.blockEntities.beacons.Load() != nil)
	checkReset("bells", s1.blockEntities.bells.Load() == nil, s2.blockEntities.bells.Load() != nil)
	checkReset("bellRungHook", s1.blockEntities.bellRungHook.Load() == nil, s2.blockEntities.bellRungHook.Load() != nil)
	checkReset("brewingStands", s1.blockEntities.brewingStands.Load() == nil, s2.blockEntities.brewingStands.Load() != nil)
	checkReset("campfires", s1.blockEntities.campfires.Load() == nil, s2.blockEntities.campfires.Load() != nil)
	checkReset("fireStates", s1.blockEntities.fireStates.Load() == nil, s2.blockEntities.fireStates.Load() != nil)
	checkReset("mobSpawners", s1.blockEntities.mobSpawners.Load() == nil, s2.blockEntities.mobSpawners.Load() != nil)
	checkReset("customCmdBlockHook", s1.blockEntities.customCmdBlockHook.Load() == nil, s2.blockEntities.customCmdBlockHook.Load() != nil)
	checkReset("conduits", s1.blockEntities.conduits.Load() == nil, s2.blockEntities.conduits.Load() != nil)
	checkReset("chests", s1.blockEntities.chests.Load() == nil, s2.blockEntities.chests.Load() != nil)
	checkReset("droppedBundles", s1.blockEntities.droppedBundles.Load() == nil, s2.blockEntities.droppedBundles.Load() != nil)
	checkReset("copperBlockEntities", s1.blockEntities.copperBlockEntities.Load() == nil, s2.blockEntities.copperBlockEntities.Load() != nil)
	checkReset("crafterVisualTimers", s1.blockEntities.crafterVisualTimers.Load() == nil, s2.blockEntities.crafterVisualTimers.Load() != nil)
	checkReset("decoratedPots", s1.blockEntities.decoratedPots.Load() == nil, s2.blockEntities.decoratedPots.Load() != nil)
	checkReset("dispensers", s1.blockEntities.dispensers.Load() == nil, s2.blockEntities.dispensers.Load() != nil)
	checkReset("furnaces", s1.blockEntities.furnaces.Load() == nil, s2.blockEntities.furnaces.Load() != nil)
	checkReset("hoppers", s1.blockEntities.hoppers.Load() == nil, s2.blockEntities.hoppers.Load() != nil)
	checkReset("jukeboxes", s1.blockEntities.jukeboxes.Load() == nil, s2.blockEntities.jukeboxes.Load() != nil)
	checkReset("lecterns", s1.blockEntities.lecterns.Load() == nil, s2.blockEntities.lecterns.Load() != nil)
	checkReset("mapsRegistry", s1.blockEntities.mapsRegistry.Load() == nil, s2.blockEntities.mapsRegistry.Load() != nil)
	checkReset("skullSounds", s1.blockEntities.skullSounds.Load() == nil, s2.blockEntities.skullSounds.Load() != nil)
	checkReset("sculkStates", s1.blockEntities.sculkStates.Load() == nil, s2.blockEntities.sculkStates.Load() != nil)
	checkReset("signs", s1.blockEntities.signs.Load() == nil, s2.blockEntities.signs.Load() != nil)
}

func TestServerMobManagerStateIsolationAndCloseCleanup(t *testing.T) {
	newSrv := func() *Server {
		cfg := DefaultConfig()
		cfg.WorldDir = ""
		cfg.CompressionThreshold = -1
		s, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
		if err != nil {
			t.Fatalf("NewWithCache: %v", err)
		}
		return s
	}

	s1 := newSrv()
	s2 := newSrv()
	defer s2.Close()

	// Exercise all 28 migrated per-Server mob-manager state slots on both servers.
	for _, s := range []*Server{s1, s2} {
		_ = s.allayManager()
		_ = s.aquaticManager()
		_ = s.armadilloManager()
		_ = s.axolotlManager()
		_ = s.batNautilusTracker()
		_ = s.netherHostileManager()
		_ = s.breezeManager()
		_ = s.camelManager()
		_ = s.creakingRabbitMgr()
		_ = s.dragonManager()
		_ = s.endermanManager()
		_ = s.farmPolish()
		_ = s.fireworkManager()
		_ = s.fishingTracker()
		_ = s.wildPetMgr()
		_ = s.frogManager()
		_ = s.goatManager()
		_ = s.golemManager()
		_ = s.copperGolemMgr()
		_ = s.shulkerMgr()
		_ = s.decorationTracker()
		_ = s.happyGhastParchedMgr()
		_ = s.equineManager()
		_ = s.illagerManager()
		_ = s.mobSystemsMgr()
		_ = s.leashManager()
		_ = s.phantomManager()
	}

	s1.SetCopperGolemStatueReviveHook(func(dim string, x, y, z int, facing string) (int32, bool) { return 101, true })
	s2.SetCopperGolemStatueReviveHook(func(dim string, x, y, z int, facing string) (int32, bool) { return 202, true })

	// Verify strict pointer & callback isolation between s1 and s2.
	if s1.aquaticManager() == s2.aquaticManager() || s1.dragonManager() == s2.dragonManager() || s1.illagerManager() == s2.illagerManager() {
		t.Fatal("s1 and s2 unexpectedly share mobManagers store pointers")
	}
	if fn := s1.copperGolemReviveHook(); fn == nil {
		t.Fatal("s1 copperGolemReviveHook unexpectedly nil")
	} else if id, ok := fn(world.DimensionOverworld, 0, 64, 0, "north"); !ok || id != 101 {
		t.Fatalf("s1 copperGolemReviveHook = (%d,%v), want (101,true)", id, ok)
	}
	if fn := s2.copperGolemReviveHook(); fn == nil {
		t.Fatal("s2 copperGolemReviveHook unexpectedly nil")
	} else if id, ok := fn(world.DimensionOverworld, 0, 64, 0, "north"); !ok || id != 202 {
		t.Fatalf("s2 copperGolemReviveHook = (%d,%v), want (202,true)", id, ok)
	}

	// Close s1: every single mobManagers slot on s1 must clear while s2 stays intact.
	s1.Close()

	checkReset := func(name string, cleared bool, siblingLive bool) {
		t.Helper()
		if !cleared {
			t.Errorf("s1.Close() failed to clear mobManagers.%s", name)
		}
		if !siblingLive {
			t.Errorf("s1.Close() unexpectedly cleared sibling s2.mobManagers.%s", name)
		}
	}
	checkReset("allays", s1.mobManagers.allays.Load() == nil, s2.mobManagers.allays.Load() != nil)
	checkReset("aquatic", s1.mobManagers.aquatic.Load() == nil, s2.mobManagers.aquatic.Load() != nil)
	checkReset("armadillos", s1.mobManagers.armadillos.Load() == nil, s2.mobManagers.armadillos.Load() != nil)
	checkReset("axolotls", s1.mobManagers.axolotls.Load() == nil, s2.mobManagers.axolotls.Load() != nil)
	checkReset("batNautilus", s1.mobManagers.batNautilus.Load() == nil, s2.mobManagers.batNautilus.Load() != nil)
	checkReset("netherHostiles", s1.mobManagers.netherHostiles.Load() == nil, s2.mobManagers.netherHostiles.Load() != nil)
	checkReset("breezes", s1.mobManagers.breezes.Load() == nil, s2.mobManagers.breezes.Load() != nil)
	checkReset("camels", s1.mobManagers.camels.Load() == nil, s2.mobManagers.camels.Load() != nil)
	checkReset("copperGolemReviveHook", s1.mobManagers.copperGolemReviveHook.Load() == nil, s2.mobManagers.copperGolemReviveHook.Load() != nil)
	checkReset("creakingRabbits", s1.mobManagers.creakingRabbits.Load() == nil, s2.mobManagers.creakingRabbits.Load() != nil)
	checkReset("dragons", s1.mobManagers.dragons.Load() == nil, s2.mobManagers.dragons.Load() != nil)
	checkReset("endermen", s1.mobManagers.endermen.Load() == nil, s2.mobManagers.endermen.Load() != nil)
	checkReset("farmPolish", s1.mobManagers.farmPolish.Load() == nil, s2.mobManagers.farmPolish.Load() != nil)
	checkReset("fireworks", s1.mobManagers.fireworks.Load() == nil, s2.mobManagers.fireworks.Load() != nil)
	checkReset("fishing", s1.mobManagers.fishing.Load() == nil, s2.mobManagers.fishing.Load() != nil)
	checkReset("wildPets", s1.mobManagers.wildPets.Load() == nil, s2.mobManagers.wildPets.Load() != nil)
	checkReset("frogs", s1.mobManagers.frogs.Load() == nil, s2.mobManagers.frogs.Load() != nil)
	checkReset("goats", s1.mobManagers.goats.Load() == nil, s2.mobManagers.goats.Load() != nil)
	checkReset("golems", s1.mobManagers.golems.Load() == nil, s2.mobManagers.golems.Load() != nil)
	checkReset("copperGolems", s1.mobManagers.copperGolems.Load() == nil, s2.mobManagers.copperGolems.Load() != nil)
	checkReset("shulkers", s1.mobManagers.shulkers.Load() == nil, s2.mobManagers.shulkers.Load() != nil)
	checkReset("decorations", s1.mobManagers.decorations.Load() == nil, s2.mobManagers.decorations.Load() != nil)
	checkReset("happyGhastParched", s1.mobManagers.happyGhastParched.Load() == nil, s2.mobManagers.happyGhastParched.Load() != nil)
	checkReset("equines", s1.mobManagers.equines.Load() == nil, s2.mobManagers.equines.Load() != nil)
	checkReset("illagers", s1.mobManagers.illagers.Load() == nil, s2.mobManagers.illagers.Load() != nil)
	checkReset("mobSystems", s1.mobManagers.mobSystems.Load() == nil, s2.mobManagers.mobSystems.Load() != nil)
	checkReset("leashes", s1.mobManagers.leashes.Load() == nil, s2.mobManagers.leashes.Load() != nil)
	checkReset("phantoms", s1.mobManagers.phantoms.Load() == nil, s2.mobManagers.phantoms.Load() != nil)
}

func TestServerWorldManagerAndPlayerStateIsolationAndCloseCleanup(t *testing.T) {
	newSrv := func() *Server {
		cfg := DefaultConfig()
		cfg.WorldDir = ""
		cfg.CompressionThreshold = -1
		s, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
		if err != nil {
			t.Fatalf("NewWithCache: %v", err)
		}
		return s
	}

	s1 := newSrv()
	s2 := newSrv()
	defer s2.Close()

	p1, err := s1.RegisterPlayer(Profile{UUID: OfflineUUID("W5P1"), Name: "W5P1"}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer p1: %v", err)
	}
	p2, err := s2.RegisterPlayer(Profile{UUID: OfflineUUID("W5P2"), Name: "W5P2"}, nil)
	if err != nil {
		t.Fatalf("RegisterPlayer p2: %v", err)
	}

	// Concurrently initialize all 20 Server.worldManagers + 13 PlayerSession.state slots on both servers
	// so -race verifies atomic.Pointer CAS initialization and strict isolation.
	var wg sync.WaitGroup
	for _, pair := range []struct {
		s *Server
		p *PlayerSession
	}{{s1, p1}, {s2, p2}} {
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func(s *Server, p *PlayerSession) {
				defer wg.Done()
				_ = s.netherMobs()
				_ = s.droppedPotionTracker()
				_ = s.lingeringCloudState()
				_ = s.rangedManager()
				_ = s.showcaseTracker()
				_ = s.snifferManager()
				_ = s.storageState()
				_ = s.droppedShulkerStore()
				_ = s.tadpoleManager()
				_ = s.tamedManager()
				_ = s.trialVaultState()
				_ = s.undeadManager()
				_ = s.vehicleManager()
				_ = s.villagerTracker()
				_ = s.villagerSocial()
				_ = s.wardenManager()
				_ = s.windChargeManager()
				_ = s.witherManager()
				_ = s.wildCatScareMgr()
				_ = s.petDetails()

				_ = getAdvancementTracker(p)
				_ = getBannerMetaTracker(p)
				_ = getBookMetaTracker(p)
				_ = getDyedColorTracker(p)
				_ = getCombatState(p)
				_ = getContainerTracker(p)
				_ = getBundleTracker(p)
				_ = getCarriedBookTracker(p)
				_ = getItemMetaTracker(p)
				_ = getPlayerEffectTracker(p)
				_ = getElytraState(p)
				_ = getPlayerXPState(p)
				_ = getFireworkSlotState(p)
			}(pair.s, pair.p)
		}
	}
	wg.Wait()

	if s1.wardenManager() == s2.wardenManager() || s1.vehicleManager() == s2.vehicleManager() || s1.villagerTracker() == s2.villagerTracker() {
		t.Fatal("s1 and s2 unexpectedly share worldManagers store pointers")
	}
	if getItemMetaTracker(p1) == getItemMetaTracker(p2) || getContainerTracker(p1) == getContainerTracker(p2) {
		t.Fatal("p1 and p2 unexpectedly share playerSessionState pointers")
	}

	// Close s1: all 20 worldManagers on s1 and all 13 state trackers on p1 must be released,
	// while s2 and p2 stay 100% intact.
	s1.Close()

	checkSrv := func(name string, cleared, siblingLive bool) {
		t.Helper()
		if !cleared {
			t.Errorf("s1.Close() failed to clear worldManagers.%s", name)
		}
		if !siblingLive {
			t.Errorf("s1.Close() unexpectedly cleared sibling s2.worldManagers.%s", name)
		}
	}
	checkSrv("netherMobs", s1.worldManagers.netherMobs.Load() == nil, s2.worldManagers.netherMobs.Load() != nil)
	checkSrv("droppedPotions", s1.worldManagers.droppedPotions.Load() == nil, s2.worldManagers.droppedPotions.Load() != nil)
	checkSrv("lingeringClouds", s1.worldManagers.lingeringClouds.Load() == nil, s2.worldManagers.lingeringClouds.Load() != nil)
	checkSrv("rangedWeapons", s1.worldManagers.rangedWeapons.Load() == nil, s2.worldManagers.rangedWeapons.Load() != nil)
	checkSrv("showcases", s1.worldManagers.showcases.Load() == nil, s2.worldManagers.showcases.Load() != nil)
	checkSrv("sniffers", s1.worldManagers.sniffers.Load() == nil, s2.worldManagers.sniffers.Load() != nil)
	checkSrv("storages", s1.worldManagers.storages.Load() == nil, s2.worldManagers.storages.Load() != nil)
	checkSrv("droppedShulkers", s1.worldManagers.droppedShulkers.Load() == nil, s2.worldManagers.droppedShulkers.Load() != nil)
	checkSrv("tadpoles", s1.worldManagers.tadpoles.Load() == nil, s2.worldManagers.tadpoles.Load() != nil)
	checkSrv("tamedMobs", s1.worldManagers.tamedMobs.Load() == nil, s2.worldManagers.tamedMobs.Load() != nil)
	checkSrv("trialVaults", s1.worldManagers.trialVaults.Load() == nil, s2.worldManagers.trialVaults.Load() != nil)
	checkSrv("undead", s1.worldManagers.undead.Load() == nil, s2.worldManagers.undead.Load() != nil)
	checkSrv("vehicles", s1.worldManagers.vehicles.Load() == nil, s2.worldManagers.vehicles.Load() != nil)
	checkSrv("villagers", s1.worldManagers.villagers.Load() == nil, s2.worldManagers.villagers.Load() != nil)
	checkSrv("villagerSocial", s1.worldManagers.villagerSocial.Load() == nil, s2.worldManagers.villagerSocial.Load() != nil)
	checkSrv("wardens", s1.worldManagers.wardens.Load() == nil, s2.worldManagers.wardens.Load() != nil)
	checkSrv("windCharges", s1.worldManagers.windCharges.Load() == nil, s2.worldManagers.windCharges.Load() != nil)
	checkSrv("withers", s1.worldManagers.withers.Load() == nil, s2.worldManagers.withers.Load() != nil)
	checkSrv("wildCatScares", s1.worldManagers.wildCatScares.Load() == nil, s2.worldManagers.wildCatScares.Load() != nil)
	checkSrv("petDetails", s1.worldManagers.petDetails.Load() == nil, s2.worldManagers.petDetails.Load() != nil)

	checkPlayer := func(name string, cleared, siblingLive bool) {
		t.Helper()
		if !cleared {
			t.Errorf("s1.Close() failed to clear p1.state.%s", name)
		}
		if !siblingLive {
			t.Errorf("s1.Close() unexpectedly cleared sibling p2.state.%s", name)
		}
	}
	checkPlayer("advancements", p1.state.advancements.Load() == nil, p2.state.advancements.Load() != nil)
	checkPlayer("bannerMetas", p1.state.bannerMetas.Load() == nil, p2.state.bannerMetas.Load() != nil)
	checkPlayer("bookMetas", p1.state.bookMetas.Load() == nil, p2.state.bookMetas.Load() != nil)
	checkPlayer("dyedColors", p1.state.dyedColors.Load() == nil, p2.state.dyedColors.Load() != nil)
	checkPlayer("combat", p1.state.combat.Load() == nil, p2.state.combat.Load() != nil)
	checkPlayer("containers", p1.state.containers.Load() == nil, p2.state.containers.Load() != nil)
	checkPlayer("bundles", p1.state.bundles.Load() == nil, p2.state.bundles.Load() != nil)
	checkPlayer("carriedBooks", p1.state.carriedBooks.Load() == nil, p2.state.carriedBooks.Load() != nil)
	checkPlayer("itemMetas", p1.state.itemMetas.Load() == nil, p2.state.itemMetas.Load() != nil)
	checkPlayer("effects", p1.state.effects.Load() == nil, p2.state.effects.Load() != nil)
	checkPlayer("elytra", p1.state.elytra.Load() == nil, p2.state.elytra.Load() != nil)
	checkPlayer("xp", p1.state.xp.Load() == nil, p2.state.xp.Load() != nil)
	checkPlayer("fireworkSlots", p1.state.fireworkSlots.Load() == nil, p2.state.fireworkSlots.Load() != nil)
}
