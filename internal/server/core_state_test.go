package server

import (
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
