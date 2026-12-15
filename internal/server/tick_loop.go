package server

import (
	"math/rand"
	"time"

	"regionio/internal/protocol"
)

type tickOnceOptions struct {
	tracker            *EntityTracker
	onPeriodicAutosave func(reason string)
	// includeWorldBlocks enables block-entity / world-border / cauldron / ender-pearl
	// passes owned by standalone StepServerTick. While Wave 0 keeps network.runServerTickLoop
	// active alongside StartSpawning, entityTickLoop leaves those passes to runServerTickLoop
	// to avoid double-ticking until Wave 1 removes runServerTickLoop.
	includeWorldBlocks bool
}

// tickOnce executes one complete server tick in deterministic phase order
// (TickPhaseOrder) and records total MSPT, phase timings, and (when /debug is
// active) per-subsystem durations including block_updates and random_ticks into
// the server's single unified serverAntiCheatProfiler.
func (s *Server) tickOnce(rng *rand.Rand) TickPhaseDurations {
	return s.tickOnceWithOptions(rng, tickOnceOptions{
		includeWorldBlocks: true,
	})
}

func (s *Server) tickOnceWithOptions(rng *rand.Rand, opts tickOnceOptions) TickPhaseDurations {
	if s == nil {
		return TickPhaseDurations{}
	}
	if rng == nil {
		gt, _ := s.WorldTime()
		rng = rand.New(rand.NewSource(gt + 0x5E27E2))
	}
	tracker := opts.tracker
	if tracker == nil {
		tracker = s.entityTracker()
	}
	prof := s.antiCheatProfiler()
	profiling := prof.debugActive.Load()

	tickStart := time.Now()
	var phases TickPhaseDurations

	// Phase 1: time_weather (world clock, weather cycle, sleep night-skip).
	t0 := tickStart
	gameTime, _ := s.advanceWorldTime()
	if gameTime%timeSyncTicks == 0 {
		s.Broadcast(protocol.PlaySetTime, s.SetTimePacket())
		s.TickAllPlayerLodestoneCompasses()
		if opts.onPeriodicAutosave != nil && gameTime%timePersistTicks == 0 {
			opts.onPeriodicAutosave("periodic autosave")
		}
	}
	s.TickWeather(rng)
	s.TrySkipNightBySleep()
	phases.TimeWeather = time.Since(t0)
	if profiling {
		prof.recordSubsystem(TickSubsystemWorldEvents, phases.TimeWeather)
	}

	// Phase 2: chunk_tickets (ticket TTL expiry and thunderstorm lightning).
	t1 := time.Now()
	if _, ok := serverChunkTickets.Load(s); ok {
		s.TickChunkTickets()
	}
	if s.IsRaining() && s.IsThundering() {
		s.tickThunderstormLightning(rng)
	}
	phases.ChunkTickets = time.Since(t1)
	if profiling {
		prof.recordSubsystem(TickSubsystemWorldEvents, phases.ChunkTickets)
	}

	// Phase 3: block_ticks (scheduled block updates, spawners/vaults, dried ghasts, random ticks).
	t2 := time.Now()
	s.TickAllBlockUpdates()
	s.TickTrialSpawnersAndVaults()
	s.TickAllMobSpawners(rng)
	s.TickDriedGhasts()
	if opts.includeWorldBlocks {
		s.TickCauldrons(rng)
	}
	blockUpdateDur := time.Since(t2)
	if profiling {
		prof.recordSubsystem(TickSubsystemBlockUpdates, blockUpdateDur)
	}

	tRand := time.Now()
	_ = s.TickRandomBlocks()
	randomTickDur := time.Since(tRand)
	if profiling {
		prof.recordSubsystem(TickSubsystemRandomTicks, randomTickDur)
	}
	phases.BlockTicks = blockUpdateDur + randomTickDur

	// Phase 4: block_entities (workstations and containers; furnaces already ticked in Phase 1).
	t3 := time.Now()
	s.TickBrewingStands()
	if _, ok := serverBrushables.Load(s); ok {
		s.tickUntrackedBrushableBlocks()
	}
	if _, ok := lecternStores.Load(s); ok {
		s.TickLecterns()
	}
	if opts.includeWorldBlocks {
		s.TickHoppers()
		s.TickCrafters()
		s.TickCampfires()
		s.TickJukeboxes()
		s.TickBeacons()
		s.TickConduits()
		s.TickAllSculk()
	}
	phases.BlockEntities = time.Since(t3)
	if profiling {
		prof.recordSubsystem(TickSubsystemContainersWorkstations, phases.BlockEntities)
	}

	// Phase 5: entities (players, world events, datapacks, entity AI & broadcast).
	t4 := time.Now()
	subStart := t4
	s.TickAllPlayersHunger()
	s.TickAllPlayersEnvironment()
	s.TickAllPlayersBlockBreaking()
	if s.PlayerCount() > 0 {
		s.TickElytraPlayers()
		s.TickAllPlayersAntiFlight()
	}
	if profiling {
		prof.recordSubsystem(TickSubsystemPlayers, time.Since(subStart))
		subStart = time.Now()
	}

	s.TickRaids()
	s.TickMaps()
	if _, ok := serverBells.Load(s); ok {
		s.TickBells("")
	}
	if s.PlayerCount() > 0 {
		s.StepWanderingTraderSpawner2612(rng, 1)
	} else if _, ok := happyGhastParchedManagers.Load(s); ok {
		s.StepWanderingTraderSpawner2612(rng, 1)
	}
	if profiling {
		prof.recordSubsystem(TickSubsystemWorldEvents, time.Since(subStart))
		subStart = time.Now()
	}

	s.TickDatapackFunctions()
	if profiling {
		prof.recordSubsystem(TickSubsystemDatapacks, time.Since(subStart))
		subStart = time.Now()
	}

	s.TickLingeringClouds()
	s.TickVillagers()
	s.TickExperienceOrbs()
	// Note: TickMobsInCauldrons is executed via the pooled fast-path
	// s.tickMobsInCauldronsFast() inside tracker.TickAndBroadcast.
	tracker.TickAndBroadcast(s, rng)
	if opts.includeWorldBlocks {
		s.TickInFlightEnderPearls()
	}
	if profiling {
		prof.recordSubsystem(TickSubsystemEntitiesAI, time.Since(subStart))
	}
	phases.Entities = time.Since(t4)

	// Phase 6: world_border.
	t5 := time.Now()
	if opts.includeWorldBlocks {
		s.TickWorldBorder()
	}
	phases.WorldBorder = time.Since(t5)
	if profiling && opts.includeWorldBlocks {
		prof.recordSubsystem(TickSubsystemWorldEvents, phases.WorldBorder)
	}

	phases.Total = time.Since(tickStart)
	if phases.Total <= 0 {
		phases.Total = time.Nanosecond
	}

	prof.recordTickDuration(phases.Total)
	prof.recordTickPhases(TickPhaseOrder, phases)
	if profiling {
		prof.debugTicks.Add(1)
	}
	return phases
}
