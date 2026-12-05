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
	saveOnStop := func() {
		if s.closed.Load() {
			return
		}
		_ = s.SaveFurnaces()
		_ = s.SaveBrewingStands()
		_ = s.SaveDecorationsFile()
		_ = s.SaveAllMaps()
		_ = s.SaveScoreboardFile()
		_ = s.SaveBossBarsFile()
		_ = s.SaveSignsAndLecternsFile()
		_ = s.SaveBannersFile()
		_ = s.SaveDragonFightFile()
		_ = s.SaveRaids()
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
			// The world clock, weather cycle, and sleep check ride this 20 TPS loop.
			if gameTime, _ := s.advanceWorldTime(); gameTime%timeSyncTicks == 0 {
				s.Broadcast(protocol.PlaySetTime, s.SetTimePacket())
				if gameTime%timePersistTicks == 0 {
					if err := s.SaveWorldTime(); err != nil && log != nil {
						log.Warn("saving world clock", "err", err)
					}
					_ = s.SaveBrewingStands()
					_ = s.SaveDecorationsFile()
					_ = s.SaveAllMaps()
					_ = s.SaveScoreboardFile()
					_ = s.SaveBossBarsFile()
					_ = s.SaveSignsAndLecternsFile()
					_ = s.SaveBannersFile()
					_ = s.SaveDragonFightFile()
					_ = s.SaveRaids()
				}
			}
			s.TickWeather(rng)
			s.TrySkipNightBySleep()
			s.TickAllPlayersHunger()
			s.TickAllPlayersEnvironment()
			s.TickAllPlayersBlockBreaking()
			s.TickBrewingStands()
			s.TickLingeringClouds()
			s.TickVillagers()
			s.TickRaids()
			s.TickMaps()
			s.TickExperienceOrbs()
			s.TickTrialSpawnersAndVaults()
			tracker.TickAndBroadcast(s, rng)
		}
	}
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
	}

	t.mu.Lock()
	t.syncLocked(s)
	t.mu.Unlock()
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
