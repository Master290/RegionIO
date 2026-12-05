package server

import (
	"context"
	"log/slog"
	"math"
	"math/bits"
	"math/rand"
	"sync"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

const (
	// maxEntityTrackingChunks caps entity tracking radius in chunks (4 chunks = 64 blocks,
	// matching vanilla's default mob tracking range).
	maxEntityTrackingChunks = 4
	fixedPointScale         = 4096.0

	// Light-level thresholds for mob spawning (vanilla 1.18+ / 26.1.2 rules).
	HostileMaxSkyLight   byte = 7
	PassiveMinLightLevel byte = 9
)

var serverTrackers sync.Map // map[*Server]*EntityTracker

func (s *Server) entityTracker() *EntityTracker {
	if tr, ok := serverTrackers.Load(s); ok {
		return tr.(*EntityTracker)
	}
	actual, _ := serverTrackers.LoadOrStore(s, NewEntityTracker())
	return actual.(*EntityTracker)
}

// StartSpawning begins the entity tick and spawn loops. log matches
// Cache.StartAutosave's convention: these are background loops that have to be
// able to report a failure nobody is waiting on.
func (s *Server) StartSpawning(ctx context.Context, log *slog.Logger) {
	if !s.startupLoaded.Swap(true) {
		_ = s.LoadAllMaps()
		_ = s.LoadScoreboardFile()
		_ = s.LoadBossBarsFile()
		_ = s.LoadSignsAndLecternsFile()
		_ = s.LoadBannersFile()
		_ = s.LoadDragonFightFile()
		_ = s.LoadRaids()
		_ = s.LoadBrewingStands()
	}
	s.spawningActive.Add(1)
	go s.entityTickLoop(ctx, log)
	go s.mobSpawnLoop(ctx)
}

func (s *Server) entityTickLoop(ctx context.Context, log *slog.Logger) {
	defer s.spawningActive.Add(-1)
	stopCh := s.StopCh()
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	saveAll := func(reason string) {
		if s.closed.Load() {
			return
		}
		if err := s.SaveAll(); err != nil && log != nil {
			log.Warn(reason, "err", err)
		}
	}
	saveOnStop := func() {
		saveAll("saving world on stop")
	}
	select {
	case <-ctxDone:
		saveOnStop()
		return
	case <-stopCh:
		saveOnStop()
		return
	default:
	}
	ticker := time.NewTicker(50 * time.Millisecond) // 20 TPS
	defer ticker.Stop()
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	tracker := s.entityTracker()
	prof := s.antiCheatProfiler()
	for {
		select {
		case <-ctxDone:
			saveOnStop()
			return
		case <-stopCh:
			saveOnStop()
			return
		case <-ticker.C:
			if s.closed.Load() {
				return
			}
			tickStart := time.Now()
			profiling := prof.debugActive.Load()
			var subStart time.Time

			// world_events: world clock, weather cycle, and sleep check.
			if profiling {
				subStart = tickStart
			}
			// The world clock, weather cycle, and sleep check ride this 20 TPS loop.
			if gameTime, _ := s.advanceWorldTime(); gameTime%timeSyncTicks == 0 {
				s.Broadcast(protocol.PlaySetTime, s.SetTimePacket())
				s.TickAllPlayerLodestoneCompasses()
				if gameTime%timePersistTicks == 0 {
					saveAll("periodic autosave")
				}
			}
			s.TickWeather(rng)
			s.TrySkipNightBySleep()
			if profiling {
				prof.recordSubsystem(TickSubsystemWorldEvents, time.Since(subStart))
				subStart = time.Now()
			}

			// players: hunger, environment, block breaking, elytra, anti-flight.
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

			// containers_workstations: brewing stands, brushables, lecterns.
			s.TickBrewingStands()
			if _, ok := serverBrushables.Load(s); ok {
				s.TickBrushableBlocks()
			}
			if _, ok := lecternStores.Load(s); ok {
				s.TickLecterns()
			}
			if profiling {
				prof.recordSubsystem(TickSubsystemContainersWorkstations, time.Since(subStart))
				subStart = time.Now()
			}

			// world_events (continued): raids, maps, bells, chunk tickets, lightning, wandering trader.
			s.TickRaids()
			s.TickMaps()
			if _, ok := serverBells.Load(s); ok {
				s.TickBells("")
			}
			if _, ok := serverChunkTickets.Load(s); ok {
				s.TickChunkTickets()
			}
			if s.IsRaining() && s.IsThundering() {
				s.tickThunderstormLightning(rng)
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

			// block_updates: trial spawners/vaults, mob spawners, dried ghasts.
			s.TickTrialSpawnersAndVaults()
			s.TickAllMobSpawners(rng)
			s.TickDriedGhasts()
			if profiling {
				prof.recordSubsystem(TickSubsystemBlockUpdates, time.Since(subStart))
				prof.recordSubsystem(TickSubsystemRandomTicks, 0)
				subStart = time.Now()
			}

			// datapacks: #minecraft:tick functions.
			s.TickDatapackFunctions()
			if profiling {
				prof.recordSubsystem(TickSubsystemDatapacks, time.Since(subStart))
				subStart = time.Now()
			}

			// entities_ai: clouds, villagers, XP orbs, and entity physics/AI/broadcast.
			s.TickLingeringClouds()
			s.TickVillagers()
			s.TickExperienceOrbs()
			// Note: TickMobsInCauldrons is executed via the pooled fast-path
			// s.tickMobsInCauldronsFast() inside tracker.TickAndBroadcast.
			tracker.TickAndBroadcast(s, rng)
			if profiling {
				prof.recordSubsystem(TickSubsystemEntitiesAI, time.Since(subStart))
			}

			prof.recordTickDuration(time.Since(tickStart))
			if profiling {
				prof.debugTicks.Add(1)
			}
		}
	}
}

// TickAllMobSpawners advances all registered active `minecraft:spawner` block
// entities near online players by one server tick via TickMobSpawnerAt.
func (s *Server) TickAllMobSpawners(rng *rand.Rand) int {
	if s == nil || s.PlayerCount() == 0 {
		return 0
	}
	raw, ok := serverMobSpawnerStores.Load(s)
	if !ok {
		return 0
	}
	st := raw.(*mobSpawnerRuntimeStore)
	st.mu.Lock()
	if len(st.spawners) == 0 {
		st.mu.Unlock()
		return 0
	}
	keys := make([]hopperBlockKey, 0, len(st.spawners))
	for k := range st.spawners {
		keys = append(keys, k)
	}
	st.mu.Unlock()

	ticked := 0
	for _, k := range keys {
		if _, ok := s.TickMobSpawnerAt(k.dim, k.x, k.y, k.z, rng); ok {
			ticked++
		}
	}
	return ticked
}

// TickAllPlayerLodestoneCompasses ticks tracked lodestone compasses for all
// online players that currently hold at least one tracked compass.
func (s *Server) TickAllPlayerLodestoneCompasses() int {
	if s == nil || s.PlayerCount() == 0 {
		return 0
	}
	players := s.onlinePlayersSnapshot()
	updated := 0
	for _, p := range players {
		if p == nil {
			continue
		}
		if _, ok := playerLodestoneSlots.Load(p); ok {
			updated += s.TickPlayerLodestoneCompasses(p)
		}
	}
	return updated
}

// tickThunderstormLightning rolls vanilla's 1/100000 per-chunk lightning strike
// chance across active ticketed Overworld chunks and online Overworld players'
// chunks whenever it is raining and thundering.
func (s *Server) tickThunderstormLightning(rng *rand.Rand) int {
	if s == nil || !s.IsRaining() || !s.IsThundering() {
		return 0
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	seen := make(map[[2]int32]struct{}, 16)
	var chunks [][2]int32
	if _, ok := serverChunkTickets.Load(s); ok {
		for _, c := range s.ActiveTicketedChunks(world.DimensionOverworld) {
			if _, dup := seen[c]; !dup {
				seen[c] = struct{}{}
				chunks = append(chunks, c)
			}
		}
	}
	if s.PlayerCount() > 0 {
		for _, p := range s.onlinePlayersSnapshot() {
			if p == nil || p.IsDead() {
				continue
			}
			snap := p.Snapshot()
			if world.NormalizeDimension(snap.Dimension) != world.DimensionOverworld {
				continue
			}
			c := [2]int32{int32(int64(math.Floor(snap.X)) >> 4), int32(int64(math.Floor(snap.Z)) >> 4)}
			if _, dup := seen[c]; !dup {
				seen[c] = struct{}{}
				chunks = append(chunks, c)
			}
		}
	}
	strikes := 0
	for _, c := range chunks {
		if rng.Intn(100000) == 0 {
			if _, _, struck := s.TickThunderstormChunkLightning(c[0], c[1], rng); struck {
				strikes++
			}
		}
	}
	return strikes
}

// TickEntities advances entity physics/AI by one tick and broadcasts visibility
// and delta-movement updates to connected players.
func (s *Server) TickEntities(rng *rand.Rand) {
	s.entityTracker().TickAndBroadcast(s, rng)
}

// BroadcastEntities synchronizes entity spawns, delta movements, teleports, and
// batched despawns to all players within each entity's tracking range.
func (s *Server) BroadcastEntities() {
	s.entityTracker().Sync(s)
}

// Bitmask of entity families present in the current tick's entity snapshot.
// Gates specialized Server.Tick* passes that otherwise scan all entities via
// AppendAll(nil) only to return immediately when no entities of that family exist.
const (
	tickPresIronGolem uint32 = 1 << iota
	tickPresSnowGolem
	tickPresBat
	tickPresNautilus
	tickPresSniffer
	tickPresArmadillo
	tickPresCamel
	tickPresBreeze
	tickPresAllay
	tickPresFrog
	tickPresTadpole
	tickPresAxolotl
	tickPresGoat
	tickPresBee
	tickPresUndeadOrSilverfish
	tickPresVillagerGolemPanic
)

func (s *Server) chunksForDim(dim string) *world.Cache {
	if s == nil {
		return nil
	}
	if (dim == "" || dim == world.DimensionOverworld) && s.chunks != nil {
		return s.chunks
	}
	return s.DimensionChunks(dim)
}

func canonicalNameFast(name string) string {
	if len(name) > 10 && name[:10] == "minecraft:" {
		for i := 10; i < len(name); i++ {
			c := name[i]
			if (c >= 'A' && c <= 'Z') || c <= ' ' {
				return canonicalResourceName(name)
			}
		}
		return name
	}
	return canonicalResourceName(name)
}

// TickAndBroadcast steps all entities in s and broadcasts resulting visibility
// and delta-movement packets.
func (t *EntityTracker) TickAndBroadcast(s *Server, rng *rand.Rand) {
	if s != nil {
		s.tickAllPlayersInvulnForEntities()
	}
	t.mu.Lock()
	projHits, creeperExplosions, present := t.stepEntitiesLocked(s, rng)
	t.mu.Unlock()

	if s != nil {
		for _, exp := range creeperExplosions {
			s.TriggerCreeperExplosion(exp.id, exp.x, exp.y, exp.z)
		}
		for _, h := range projHits {
			switch h.kind {
			case 1:
				s.OnBlazeHitBySnowball(h.targetID, nil)
				s.despawnHostileEntityByID(h.projectileID)
			case 2:
				s.DeflectGhastFireballByProjectile2612(h.targetID, nil, h.vx, h.vy, h.vz)
				if h.consumeProjectile {
					s.despawnHostileEntityByID(h.projectileID)
				}
			case 3:
				if projEnt := s.entities.Get(h.projectileID); projEnt != nil {
					if ox, oy, oz, defl := s.TryDeflectProjectileByBreeze(h.targetID, projEnt.TypeName, h.vx, h.vy, h.vz); defl {
						s.entities.Update(h.projectileID, func(e *world.Entity) {
							e.VelocityX = clampVelocityShort(ox)
							e.VelocityY = clampVelocityShort(oy)
							e.VelocityZ = clampVelocityShort(oz)
						})
						cp := projEnt.ChunkPos()
						s.BroadcastDimensionChunk(projEnt.EffectiveDimension(), cp.X, cp.Z, protocol.PlaySetEntityMotion,
							EncodeSetEntityMotionPacket(h.projectileID, ox, oy, oz))
					}
				}
			case 4:
				s.DestroyShulkerBullet(h.targetID)
				if h.consumeProjectile {
					s.despawnHostileEntityByID(h.projectileID)
				}
			}
		}
		s.TickWithers(rng)
		s.TickEnderDragons(rng)
		s.TickWardens(rng)
		s.TickFireworkRockets()
		s.TickBabyMobs()
		s.TickTamedMobs(rng)
		if present&tickPresIronGolem != 0 {
			s.TickIronGolems(rng)
		}
		if present&tickPresSnowGolem != 0 {
			s.TickSnowGolems(rng)
		}
		s.TickCopperGolems(rng)
		if present&tickPresBat != 0 {
			s.TickBats(rng)
		}
		if present&tickPresNautilus != 0 {
			s.TickNautiluses(rng)
		}
		s.TickHappyGhasts(rng)
		s.TickPillagerPatrolSpawner(rng)
		if present&tickPresVillagerGolemPanic != 0 {
			s.TickVillagerGolemSpawning(rng)
		}
		s.TickPhantomSpawner(rng)
		s.TickPhantoms(rng)
		if present&tickPresSniffer != 0 {
			s.TickSniffers(rng)
		}
		s.TickSnifferEggs(rng)
		if present&tickPresArmadillo != 0 {
			s.TickArmadillos(rng)
		}
		if present&tickPresCamel != 0 {
			s.TickCamels(rng)
		}
		if present&tickPresBreeze != 0 {
			s.TickBreezes(rng)
		}
		s.TickWindCharges()
		if present&tickPresAllay != 0 {
			s.TickAllays(rng)
		}
		if present&tickPresFrog != 0 {
			s.TickFrogs(rng)
		}
		if present&tickPresTadpole != 0 {
			s.TickTadpoles(rng)
		}
		if present&tickPresAxolotl != 0 {
			s.TickAxolotls(rng)
		}
		if present&tickPresGoat != 0 {
			s.TickGoats(rng)
		}
		s.TickEquinesAndLlamas(rng)
		s.TickLlamaSpits()
		if present&tickPresBee != 0 {
			s.TickBees(rng)
		}
		s.TickBeehives(rng)
		s.TickFoxesPandasAndOcelots(rng)
		s.TickRabbits(rng)
		s.TickCreakingsAndHearts(rng)
		s.TickPiglinsHoglinsAndStriders(rng)
		s.TickAquaticMobs(rng)
		s.TickShulkersAndBullets(rng)
		s.TickIllagersWitchesRavagersAndVexes(rng)
		if present&tickPresUndeadOrSilverfish != 0 {
			s.TickUndeadAndSilverfish(rng)
		}
		s.TickEndermenAndEndermites(rng)
		s.TickBlazesGhastsAndMagmaCubes(rng)
		s.tickMobsInCauldronsFast()
		s.tickMobEnvironmentAndBehaviorFast(present)
	}

	t.mu.Lock()
	t.syncLocked(s)
	t.mu.Unlock()
}

// tickMobEnvironmentAndBehaviorFast dispatches per-mob vanilla environment and
// behavior ticks (powder snow freezing/melting, snow golem biome heat/trail,
// spider wall-climbing, wolf water-shaking, pig carrot-on-a-stick boost, and
// goat ram preparation) using pooled snapshots and O(1) fast-path skips.
func (s *Server) tickMobEnvironmentAndBehaviorFast(present uint32) {
	if s == nil || s.entities == nil {
		return
	}
	// 1. O(1) active-map ticks for Pig boosts and Goat ram preparation.
	if raw, ok := serverFarmPolishManagers.Load(s); ok {
		fm := raw.(*farmMobPolishManager)
		var pigBuf [8]int32
		var goatBuf [8]int32
		pigs := pigBuf[:0]
		goats := goatBuf[:0]
		fm.mu.RLock()
		for id, st := range fm.farmAnimals {
			if st != nil && st.pigBoostTotal > 0 {
				pigs = append(pigs, id)
			}
		}
		for id, st := range fm.goats {
			if st != nil && (st.preparingRam || st.lowerHeadTick > 0) {
				goats = append(goats, id)
			}
		}
		fm.mu.RUnlock()
		for _, id := range pigs {
			s.TickPigBoost(id)
		}
		for _, id := range goats {
			s.TickGoatPrepareRam(id)
		}
	}

	// 2. Single pooled entity pass for Powder Snow, Snow Golem biome heat/trail,
	// Spider climbing, and Wolf water shaking.
	bufPtr := cauldronEntitiesPool.Get().(*[]world.Entity)
	allEnts := s.entities.AppendAll((*bufPtr)[:0])
	defer func() {
		clear(allEnts)
		*bufPtr = allEnts[:0]
		cauldronEntitiesPool.Put(bufPtr)
	}()
	if len(allEnts) == 0 {
		return
	}

	var fm *farmMobPolishManager
	if raw, ok := serverFarmPolishManagers.Load(s); ok {
		fm = raw.(*farmMobPolishManager)
	}

	for i := range allEnts {
		mob := &allEnts[i]
		if mob.IsItem() || mob.IsExperienceOrb() || mob.TypeName == EntityTypeFishingBobber ||
			IsDecorationEntity(mob.TypeName) || IsStandardProjectileEntityType(mob.TypeName) ||
			IsWindChargeEntityType(mob.TypeName) || mob.TypeName == EntityTypeLlamaSpit ||
			mob.TypeName == EntityTypeLightning || IsVehicleEntity(mob.TypeName) {
			continue
		}
		dim := mob.EffectiveDimension()
		cache := s.chunksForDim(dim)
		bx := int(math.Floor(mob.X))
		by := int(math.Floor(mob.Y))
		bz := int(math.Floor(mob.Z))

		// Powder snow freezing/damage/extinguish: O(1) skip unless inside powder snow
		// or already thawing from non-zero freeze ticks.
		inPowderSnow := cache != nil && by >= world.MinY && by < world.MinY+world.WorldHeight &&
			cache.GetBlock(bx, by, bz) == world.StatePowderSnow
		hasFreezeState := false
		if !inPowderSnow {
			if raw, ok := serverEntityPowderSnowStates.Load(serverEntityKey{srv: s, entityID: mob.ID}); ok {
				ps := raw.(*entityPowderSnowState)
				ps.mu.Lock()
				hasFreezeState = ps.ticksFrozen > 0
				ps.mu.Unlock()
			}
		}
		if inPowderSnow || hasFreezeState {
			s.StepEntityPowderSnow(mob.ID, false)
		}

		norm := canonicalNameFast(mob.TypeName)
		switch norm {
		case MobTypeSnowGolem:
			// TickSnowGolems already applies Nether melt damage; invoke
			// StepSnowGolemTrailAndHeat for real Overworld/End biome heat & snow trails.
			if present&tickPresSnowGolem != 0 && dim != world.DimensionNether {
				biomeName := s.naturalSpawnBiomeNameAt(dim, cache, bx, by, bz)
				s.StepSnowGolemTrailAndHeat(mob.ID, biomeName)
			}
		case MobTypeSpider, MobTypeCaveSpider:
			horizontalCollision := false
			if cache != nil && by >= world.MinY && by < world.MinY+world.WorldHeight {
				rad := float64(mob.Yaw) * math.Pi / 180.0
				wx := int(math.Floor(mob.X - math.Sin(rad)*0.8))
				wz := int(math.Floor(mob.Z + math.Cos(rad)*0.8))
				if (wx != bx || wz != bz) && !isPassableBlock(cache.GetBlock(wx, by, wz)) {
					horizontalCollision = true
				}
			}
			if horizontalCollision || s.IsSpiderClimbing(mob.ID) {
				vx := float64(mob.VelocityX) / 8000.0
				vy := float64(mob.VelocityY) / 8000.0
				vz := float64(mob.VelocityZ) / 8000.0
				ovx, ovy, ovz, climbing := s.StepSpiderClimbMovement2612(mob.ID, vx, vy, vz, horizontalCollision, false)
				if climbing {
					canAscend := cache == nil
					if cache != nil {
						nextHeadY := int(math.Floor(mob.Y + ovy + 0.9))
						if nextHeadY >= world.MinY && nextHeadY < world.MinY+world.WorldHeight {
							canAscend = isPassableBlock(cache.GetBlock(bx, nextHeadY, bz))
						}
					}
					s.entities.Update(mob.ID, func(e *world.Entity) {
						e.VelocityX = clampVelocityShort(ovx)
						e.VelocityY = clampVelocityShort(ovy)
						e.VelocityZ = clampVelocityShort(ovz)
						if canAscend {
							e.Y += ovy
							e.OnGround = false
						}
					})
				}
			}
		case MobTypeWolf:
			inFluid := cache != nil && by >= world.MinY && by < world.MinY+world.WorldHeight &&
				cache.FluidHeightAt(bx, by, bz) > 0
			wetOrShaking := false
			if !inFluid && fm != nil {
				fm.mu.RLock()
				if ws := fm.wolves[mob.ID]; ws != nil && (ws.isWet || ws.isShaking) {
					wetOrShaking = true
				}
				fm.mu.RUnlock()
			}
			if inFluid || wetOrShaking {
				s.TickWolfWaterShake(mob.ID)
			}
		}
	}
}

func (s *Server) mobSpawnLoop(ctx context.Context) {
	stopCh := s.StopCh()
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	select {
	case <-ctxDone:
		return
	case <-stopCh:
		return
	default:
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))

	for {
		select {
		case <-ctxDone:
			return
		case <-stopCh:
			return
		case <-ticker.C:
			if s.closed.Load() {
				return
			}
			s.TickNaturalMobSpawning(rng)
		}
	}
}

// LightAt returns the stored sky light (0..15) and block light (0..15) at world
// block coordinates (x, y, z).
func (s *Server) LightAt(x, y, z int) (skyLight, blockLight byte) {
	if s == nil || s.chunks == nil || y < world.MinY || y >= world.MinY+world.WorldHeight {
		return 0, 0
	}
	return s.chunks.EnsureLightAt(x, y, z)
}

// EffectiveLightAt returns the raw sky light, raw block light, and the effective
// internal light level at (x, y, z) after applying time-of-day and weather sky
// darkening.
func (s *Server) EffectiveLightAt(x, y, z int) (skyLight, blockLight, internalLight byte) {
	skyLight, blockLight = s.LightAt(x, y, z)
	darken := s.SkyDarkening()
	var skyEffective byte
	if skyLight > darken {
		skyEffective = skyLight - darken
	}
	internalLight = skyEffective
	if blockLight > internalLight {
		internalLight = blockLight
	}
	return skyLight, blockLight, internalLight
}

// CanSpawnHostileMobAt reports whether a hostile mob (e.g. zombie) can spawn
// with its feet at (x, y, z): requires a solid supporting floor at (x, y-1, z),
// two passable blocks at (y, y+1), zero artificial block light (blockLight == 0),
// and darkness (skyLight <= 7 or night/thunderstorm).
func (s *Server) CanSpawnHostileMobAt(x, y, z int) bool {
	if s == nil || s.chunks == nil || y <= world.MinY || y >= world.MinY+world.WorldHeight-1 {
		return false
	}
	floor := s.chunks.GetBlock(x, y-1, z)
	if !isSolidGroundBlock(floor) || !isColumnPassableAt(s.chunks, x, y, z) {
		return false
	}
	skyLight, blockLight := s.LightAt(x, y, z)
	if blockLight > 0 {
		return false
	}
	darken := s.SkyDarkening()
	var skyEffective byte
	if skyLight > darken {
		skyEffective = skyLight - darken
	}
	return skyEffective <= HostileMaxSkyLight
}

// CanSpawnPassiveMobAt reports whether a passive animal (e.g. pig) can spawn
// with its feet at (x, y, z): requires a grass_block floor at (x, y-1, z), two
// passable blocks at (y, y+1), and effective light >= PassiveMinLightLevel (9).
func (s *Server) CanSpawnPassiveMobAt(x, y, z int) bool {
	if s == nil || s.chunks == nil || y <= world.MinY || y >= world.MinY+world.WorldHeight-1 {
		return false
	}
	floor := s.chunks.GetBlock(x, y-1, z)
	if floor != world.StateGrass || !isColumnPassableAt(s.chunks, x, y, z) {
		return false
	}
	_, _, internalLight := s.EffectiveLightAt(x, y, z)
	return internalLight >= PassiveMinLightLevel
}

func (s *Server) resolveSpawnColumn(x, z int) (spawnY int, canPig, canZombie bool) {
	topY, ok := s.chunks.SafeSpawnY(x, z)
	if !ok {
		return 0, false, false
	}
	canPig = s.CanSpawnPassiveMobAt(x, topY, z)
	canZombie = s.CanSpawnHostileMobAt(x, topY, z)
	if canPig || canZombie {
		return topY, canPig, canZombie
	}
	// If the top surface is unsuitable (e.g. a sunlit stone roof above an
	// enclosed dark chamber), scan below for a valid interior spawn floor.
	for y := topY - 2; y > world.MinY; y-- {
		if !isSolidGroundBlock(s.chunks.GetBlock(x, y-1, z)) {
			continue
		}
		if !isColumnPassableAt(s.chunks, x, y, z) {
			continue
		}
		cp := s.CanSpawnPassiveMobAt(x, y, z)
		cz := s.CanSpawnHostileMobAt(x, y, z)
		if cp || cz {
			return y, cp, cz
		}
	}
	return 0, false, false
}

func (s *Server) spawnMobNearPlayer(rng *rand.Rand, pigType, zombieType int) bool {
	players := s.PlayerSnapshots()
	if len(players) == 0 {
		return false
	}
	player := players[rng.Intn(len(players))]
	for attempt := 0; attempt < 8; attempt++ {
		angle := rng.Float64() * 2 * math.Pi
		distance := 16.0 + rng.Float64()*16.0
		x := int(math.Floor(player.X + math.Cos(angle)*distance))
		z := int(math.Floor(player.Z + math.Sin(angle)*distance))
		y, canPig, canZombie := s.resolveSpawnColumn(x, z)
		if !canPig && !canZombie {
			continue
		}

		typeID := pigType
		typeName := MobTypePig
		if canZombie && canPig {
			if rng.Float32() < 0.5 {
				typeID = zombieType
				typeName = MobTypeZombie
			}
		} else if canZombie {
			typeID = zombieType
			typeName = MobTypeZombie
		}

		s.entities.Add(&world.Entity{
			TypeID:   typeID,
			TypeName: typeName,
			X:        float64(x) + 0.5,
			Y:        float64(y),
			Z:        float64(z) + 0.5,
			OnGround: true,
		})
		return true
	}
	return false
}

func decodeLightFromUpdate(raw []byte, x, y, z int) (skyLight, blockLight byte, ok bool) {
	if y < world.MinY || y >= world.MinY+world.WorldHeight {
		return 0, 0, false
	}
	r := protocol.NewReader(raw)
	if _, err := r.VarInt(); err != nil {
		return 0, 0, false
	}
	if _, err := r.VarInt(); err != nil {
		return 0, 0, false
	}
	skyMask, err := readBitSetMask(r)
	if err != nil {
		return 0, 0, false
	}
	blockMask, err := readBitSetMask(r)
	if err != nil {
		return 0, 0, false
	}
	if _, err := readBitSetMask(r); err != nil {
		return 0, 0, false
	}
	if _, err := readBitSetMask(r); err != nil {
		return 0, 0, false
	}

	si := (y - world.MinY) >> 4
	targetBit := uint(si + 1)
	nibbleIdx := ((y & 15) << 8) | ((z & 15) << 4) | (x & 15)

	skyVal, err := readSectionNibble(r, skyMask, targetBit, nibbleIdx)
	if err != nil {
		return 0, 0, false
	}
	blockVal, err := readSectionNibble(r, blockMask, targetBit, nibbleIdx)
	if err != nil {
		return 0, 0, false
	}
	return skyVal, blockVal, true
}

func readBitSetMask(r *protocol.Reader) (uint64, error) {
	n, err := r.VarInt()
	if err != nil {
		return 0, err
	}
	var mask uint64
	for i := int32(0); i < n; i++ {
		v, err := r.Int64()
		if err != nil {
			return 0, err
		}
		if i == 0 {
			mask = uint64(v)
		}
	}
	return mask, nil
}

func readSectionNibble(r *protocol.Reader, mask uint64, targetBit uint, nibbleIdx int) (byte, error) {
	count, err := r.VarInt()
	if err != nil {
		return 0, err
	}
	targetIdx := -1
	if (mask & (1 << targetBit)) != 0 {
		targetIdx = bits.OnesCount64(mask & ((1 << targetBit) - 1))
	}
	var val byte
	targetByteOffset := nibbleIdx >> 1
	for i := 0; i < int(count); i++ {
		arrLen, err := r.VarInt()
		if err != nil {
			return 0, err
		}
		for j := 0; j < int(arrLen); j++ {
			b, err := r.ReadByte()
			if err != nil {
				return 0, err
			}
			if i == targetIdx && int(arrLen) == 2048 && j == targetByteOffset {
				if nibbleIdx&1 == 0 {
					val = b & 0x0f
				} else {
					val = b >> 4
				}
			}
		}
	}
	return val, nil
}
