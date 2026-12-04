package server

import (
	"context"
	"encoding/binary"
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

type trackedEntity struct {
	id                  int32
	baseX, baseY, baseZ int64
	yaw, pitch          byte
	onGround            bool
	seenTick            uint64
}

const viewerDenseWindow = 4096

type viewerEntityState struct {
	tracked    []trackedEntity
	denseBase  int32
	denseIndex []int32       // idx+1 (0 = absent) for id in [denseBase, denseBase+len(denseIndex))
	overflow   map[int32]int // fallback for IDs outside dense window
	seenTick   uint64
}

func (st *viewerEntityState) lookup(id int32) (int, bool) {
	if off := int64(id) - int64(st.denseBase); off >= 0 && off < int64(len(st.denseIndex)) {
		if v := st.denseIndex[off]; v > 0 {
			return int(v - 1), true
		}
		return 0, false
	}
	if st.overflow != nil {
		idx, ok := st.overflow[id]
		return idx, ok
	}
	return 0, false
}

func (st *viewerEntityState) setIndex(id int32, idx int) {
	if len(st.tracked) == 0 && len(st.overflow) == 0 {
		if id >= 0 && id < viewerDenseWindow {
			st.denseBase = 0
		} else {
			st.denseBase = (id - viewerDenseWindow/4) &^ 63
		}
	}
	if off := int64(id) - int64(st.denseBase); off >= 0 && off < viewerDenseWindow {
		if int(off) >= len(st.denseIndex) {
			need := int(off) + 1
			newLen := len(st.denseIndex)
			if newLen < 64 {
				newLen = 64
			}
			for newLen < need {
				newLen *= 2
			}
			if newLen > viewerDenseWindow {
				newLen = viewerDenseWindow
			}
			grown := make([]int32, newLen)
			copy(grown, st.denseIndex)
			st.denseIndex = grown
		}
		st.denseIndex[off] = int32(idx + 1)
		return
	}
	if st.overflow == nil {
		st.overflow = make(map[int32]int, 8)
	}
	st.overflow[id] = idx
}

func (st *viewerEntityState) deleteIndex(id int32) {
	if off := int64(id) - int64(st.denseBase); off >= 0 && off < int64(len(st.denseIndex)) {
		st.denseIndex[off] = 0
		return
	}
	if st.overflow != nil {
		delete(st.overflow, id)
	}
}

type viewerTarget struct {
	uuid    [16]byte
	x, y, z float64
	cx, cz  int32
	radius  int32
	send    PacketSender
}

type tickSpatialRef struct {
	id      int32
	dim     string
	x, y, z float64
}

type preparedSyncEntity struct {
	id       int32
	entIdx   int32
	cx, cz   int32
	curX     int64
	curY     int64
	curZ     int64
	yaw      byte
	pitch    byte
	onGround bool
}

type syncChunkBucket struct {
	key    uint64
	cx, cz int32
	head   int32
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

// EntityTracker maintains per-viewer entity visibility and fixed-point base
// coordinates so movement updates use compact delta packets, despawns are
// batched, and steady-state ticks avoid heap allocations.
type EntityTracker struct {
	mu              sync.Mutex
	viewers         map[[16]byte]*viewerEntityState
	mobStates       map[int32]*mobMemory
	viewerBuf       []viewerTarget
	playerTargets   []playerTarget
	allEntitiesBuf  []world.Entity
	visibleBuf      []world.Entity
	felineBuf       []tickSpatialRef
	armadilloBuf    []tickSpatialRef
	syncEntitiesBuf []world.Entity
	syncPreparedBuf []preparedSyncEntity
	syncNext        []int32
	syncBuckets     []syncChunkBucket
	syncChunkMap    map[uint64]int32
	removeBuf       []int32
	pktBuf          []byte
	tickID          uint64
	aiTickID        uint64
}

// NewEntityTracker constructs an EntityTracker with preallocated scratch buffers.
func NewEntityTracker() *EntityTracker {
	return &EntityTracker{
		viewers:        make(map[[16]byte]*viewerEntityState),
		mobStates:      make(map[int32]*mobMemory),
		viewerBuf:      make([]viewerTarget, 0, 16),
		playerTargets:  make([]playerTarget, 0, 16),
		allEntitiesBuf: make([]world.Entity, 0, 64),
		visibleBuf:     make([]world.Entity, 0, 64),
		syncChunkMap:   make(map[uint64]int32, 64),
		removeBuf:      make([]int32, 0, 32),
		pktBuf:         make([]byte, 0, 128),
	}
}

type deferredProjectileHit2612 struct {
	kind              uint8 // 1 = snowball->blaze, 2 = projectile->fireball
	projectileID      int32
	targetID          int32
	vx, vy, vz        float64
	consumeProjectile bool
}

type deferredCreeperExplosion struct {
	id      int32
	x, y, z float64
}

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

var cauldronEntitiesPool = sync.Pool{
	New: func() any {
		buf := make([]world.Entity, 0, 128)
		return &buf
	},
}

func (s *Server) tickMobsInCauldronsFast() {
	if s == nil || s.entities == nil {
		return
	}
	bufPtr := cauldronEntitiesPool.Get().(*[]world.Entity)
	allEnts := s.entities.AppendAll((*bufPtr)[:0])
	defer func() {
		clear(allEnts)
		*bufPtr = allEnts[:0]
		cauldronEntitiesPool.Put(bufPtr)
	}()

	for i := range allEnts {
		mob := &allEnts[i]
		if mob.IsItem() || isBoatOrRaftEntityType(mob.TypeName) {
			s.StepEntityFluidAndBubbleColumn(mob.ID)
			continue
		}
		if mob.IsExperienceOrb() || mob.TypeName == EntityTypeFishingBobber || IsDecorationEntity(mob.TypeName) ||
			IsStandardProjectileEntityType(mob.TypeName) || IsWindChargeEntityType(mob.TypeName) ||
			mob.TypeName == EntityTypeLlamaSpit || mob.TypeName == EntityTypeLightning || IsVehicleEntity(mob.TypeName) {
			continue
		}
		s.StepEntityFluidAndBubbleColumn(mob.ID)
		dim := mob.EffectiveDimension()
		cache := s.chunksForDim(dim)
		if cache == nil {
			continue
		}
		bx := int(math.Floor(mob.X))
		by := int(math.Floor(mob.Y))
		bz := int(math.Floor(mob.Z))
		if by < world.MinY || by >= world.MinY+world.WorldHeight {
			continue
		}
		blk := cache.GetBlock(bx, by, bz)
		if blk != world.StateAir {
			if IsCauldronBlock(blk) {
				s.HandleEntityInsideCauldron(dim, mob.ID, bx, by, bz, s.IsEntityOnFire(mob.ID))
			}
			if world.BlockName(blk) == "minecraft:tripwire" {
				s.OnEntityStepTripwire(dim, bx, by, bz)
			}
		}
		if !IsFireImmuneMob(mob.TypeName) && !s.HasEntityEffect(mob.ID, EffectFireResistance) {
			if dmg, ok := s.CampfireContactDamageAt(dim, bx, by, bz); ok && dmg > 0 {
				s.applyEnvironmentalPanicDamageToMob(mob, dmg)
			} else if fDmg, fOK := s.FireDamageAtPosition(dim, mob.X, mob.Y, mob.Z, 0.6, 1.8); fOK && fDmg > 0 {
				s.applyEnvironmentalPanicDamageToMob(mob, fDmg)
			}
		}
	}
}

// Sync performs one visibility and movement broadcast pass across all players.
func (t *EntityTracker) Sync(s *Server) {
	t.mu.Lock()
	t.syncLocked(s)
	t.mu.Unlock()
}

func (t *EntityTracker) currentAITickID() uint64 {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	id := t.aiTickID
	t.mu.Unlock()
	return id
}

func (t *EntityTracker) findNearestFelineLocked(dim string, x, y, z, radius float64) (fx, fz float64, found bool) {
	if len(t.felineBuf) == 0 || radius <= 0 {
		return 0, 0, false
	}
	maxDistSq := radius * radius
	bestDistSq := maxDistSq + 1.0
	for i := range t.felineBuf {
		f := &t.felineBuf[i]
		if f.dim != dim {
			continue
		}
		dx := f.x - x
		dy := f.y - y
		dz := f.z - z
		dSq := dx*dx + dy*dy + dz*dz
		if dSq <= maxDistSq && dSq < bestDistSq {
			bestDistSq = dSq
			fx, fz = f.x, f.z
			found = true
		}
	}
	return fx, fz, found
}

func (t *EntityTracker) findNearestUnrolledArmadilloLocked(s *Server, dim string, x, y, z, radius float64) (ax, az float64, found bool) {
	if len(t.armadilloBuf) == 0 || radius <= 0 {
		return 0, 0, false
	}
	maxDistSq := radius * radius
	bestDistSq := maxDistSq + 1.0
	for i := range t.armadilloBuf {
		a := &t.armadilloBuf[i]
		if a.dim != dim {
			continue
		}
		if s.IsArmadilloRolledUp(a.id) {
			continue
		}
		dx := a.x - x
		dy := a.y - y
		dz := a.z - z
		dSq := dx*dx + dy*dy + dz*dz
		if dSq <= maxDistSq && dSq < bestDistSq {
			bestDistSq = dSq
			ax, az = a.x, a.z
			found = true
		}
	}
	return ax, az, found
}

func (t *EntityTracker) stepHostileSpiderFamilyLocked(
	s *Server,
	dimension string,
	spiderType string,
	chunks *world.Cache,
	rng *rand.Rand,
	mem *mobMemory,
	targets []playerTarget,
	x float64,
	feetY int,
	z float64,
	yaw float32,
) (nextX, nextY, nextZ float64, nextYaw float32, attackTarget *PlayerSession, leaped bool) {
	width, height, _ := SpiderDimensionsForType2612(spiderType)
	if mem.attackCooldown > 0 {
		mem.attackCooldown--
	}
	if mem.leapCooldown > 0 {
		mem.leapCooldown--
	}
	if mem.repathCooldown > 0 {
		mem.repathCooldown--
	}

	if s != nil && len(t.armadilloBuf) > 0 {
		if ax, az, armOK := t.findNearestUnrolledArmadilloLocked(s, dimension, x, float64(feetY), z, SpiderArmadilloAvoidRange); armOK {
			awayX := x - ax
			awayZ := z - az
			dist := math.Hypot(awayX, awayZ)
			if dist < 1e-4 {
				awayX, dist = 1.0, 1.0
			}
			tx := x + (awayX/dist)*SpiderChaseSpeed
			tz := z + (awayZ/dist)*SpiderChaseSpeed
			nextYaw = yawToward(awayX, awayZ)
			if chunks != nil {
				if nx, ny, nz, stepOK := tryApplyHorizontalStepSized2612(chunks, x, feetY, z, tx, tz, width, height); stepOK {
					return nx, float64(ny), nz, nextYaw, nil, false
				}
			}
			return tx, float64(feetY), tz, nextYaw, nil, false
		}
	}

	if mem.provoked && mem.state == mobStateChase && !s.IsSpiderHostile(x, feetY, z, false) {
		if rng != nil && rng.Intn(SpiderDaylightDeaggroDenominator) == 0 {
			mem.provoked = false
		}
	}
	if !s.IsSpiderHostile(x, feetY, z, mem.provoked) {
		if mem.state == mobStateChase {
			mem.state = mobStateIdle
			mem.stateTicks = 20
			mem.waypoints = mem.waypoints[:0]
			mem.waypointIdx = 0
		}
		nextX, nextY, nextZ, nextYaw = stepWanderAI(chunks, rng, mem, x, feetY, z, yaw, SpiderWanderSpeed)
		return nextX, nextY, nextZ, nextYaw, nil, false
	}

	target, found := selectTargetWithinRange(targets, x, float64(feetY), z, SpiderAggroRange)
	if !found {
		if mem.state == mobStateChase {
			mem.state = mobStateIdle
			mem.stateTicks = 20
			mem.waypoints = mem.waypoints[:0]
			mem.waypointIdx = 0
		}
		nextX, nextY, nextZ, nextYaw = stepWanderAI(chunks, rng, mem, x, feetY, z, yaw, SpiderWanderSpeed)
		return nextX, nextY, nextZ, nextYaw, nil, false
	}

	mem.state = mobStateChase
	dx := target.x - x
	dz := target.z - z
	horizDist := math.Hypot(dx, dz)

	speed := SpiderChaseSpeed
	if horizDist >= SpiderLeapMinDist && horizDist <= SpiderLeapMaxDist && mem.leapCooldown <= 0 {
		speed = SpiderLeapSpeed
		mem.leapCooldown = SpiderLeapCooldownTicks
		leaped = true
	}

	nextX, nextY, nextZ, nextYaw = stepHostileChaseTowardSized2612(
		chunks, mem, x, feetY, z, yaw,
		target.x, target.y, target.z,
		speed, SpiderAttackStopDist, width, height,
	)

	finalDX := target.x - nextX
	finalDY := math.Abs(target.y - nextY)
	finalDZ := target.z - nextZ
	finalHoriz := math.Hypot(finalDX, finalDZ)
	if finalHoriz <= SpiderAttackReach && finalDY <= SpiderAttackVerticalReach && mem.attackCooldown <= 0 {
		attackTarget = target.session
		mem.attackCooldown = SpiderAttackCooldownTicks
	}
	return nextX, nextY, nextZ, nextYaw, attackTarget, leaped
}

func (t *EntityTracker) stepEntitiesLocked(s *Server, rng *rand.Rand) ([]deferredProjectileHit2612, []deferredCreeperExplosion, uint32) {
	var projHits []deferredProjectileHit2612
	var creeperExplosions []deferredCreeperExplosion
	t.aiTickID++
	aiTick := t.aiTickID
	t.playerTargets = s.appendPlayerTargets(t.playerTargets[:0])
	t.allEntitiesBuf = s.entities.AppendAll(t.allEntitiesBuf[:0])
	t.felineBuf = t.felineBuf[:0]
	t.armadilloBuf = t.armadilloBuf[:0]

	var present uint32
	villagerCount := 0
	for i := range t.allEntitiesBuf {
		e := &t.allEntitiesBuf[i]
		norm := canonicalNameFast(e.TypeName)
		switch norm {
		case MobTypeIronGolem:
			present |= tickPresIronGolem
		case MobTypeSnowGolem:
			present |= tickPresSnowGolem
		case MobTypeBat:
			present |= tickPresBat
		case MobTypeNautilus, MobTypeZombieNautilus:
			present |= tickPresNautilus
		case MobTypeVillager:
			villagerCount++
		case MobTypeSniffer:
			present |= tickPresSniffer
		case MobTypeArmadillo:
			present |= tickPresArmadillo
			t.armadilloBuf = append(t.armadilloBuf, tickSpatialRef{
				id: e.ID, dim: e.EffectiveDimension(), x: e.X, y: e.Y, z: e.Z,
			})
		case MobTypeCamel, MobTypeCamelHusk:
			present |= tickPresCamel
		case MobTypeBreeze:
			present |= tickPresBreeze
		case MobTypeAllay:
			present |= tickPresAllay
		case MobTypeFrog:
			present |= tickPresFrog
		case MobTypeTadpole:
			present |= tickPresTadpole
		case MobTypeAxolotl:
			present |= tickPresAxolotl
		case MobTypeGoat:
			present |= tickPresGoat
		case MobTypeBee:
			present |= tickPresBee
		case MobTypeCat, MobTypeOcelot:
			t.felineBuf = append(t.felineBuf, tickSpatialRef{
				id: e.ID, dim: e.EffectiveDimension(), x: e.X, y: e.Y, z: e.Z,
			})
		case MobTypeHusk, MobTypeZombie, MobTypeDrowned, MobTypeSkeleton, MobTypeStray, MobTypeWitherSkeleton, MobTypeSilverfish:
			present |= tickPresUndeadOrSilverfish
		default:
			if IsStandardProjectileEntityType(norm) {
				present |= tickPresUndeadOrSilverfish
			}
		}
	}
	if villagerCount >= VillagerGolemPanicCount {
		present |= tickPresVillagerGolemPanic
	}

	for i := range t.allEntitiesBuf {
		snapshot := &t.allEntitiesBuf[i]

		if snapshot.IsItem() {
			yBelow := int(math.Floor(snapshot.Y - 0.1))
			blockBelow := s.chunks.GetBlock(int(math.Floor(snapshot.X)), yBelow, int(math.Floor(snapshot.Z)))
			dim := snapshot.EffectiveDimension()
			cache := s.chunksForDim(dim)
			bx, by, bz := int(math.Floor(snapshot.X)), int(math.Floor(snapshot.Y)), int(math.Floor(snapshot.Z))
			if cache != nil {
				curVX := float64(snapshot.VelocityX) / 8000.0
				curVY := float64(snapshot.VelocityY) / 8000.0
				curVZ := float64(snapshot.VelocityZ) / 8000.0
				if nvx, nvy, nvz, inBC := cache.BubbleColumnVelocityAt(bx, by, bz, curVX, curVY, curVZ); inBC {
					s.entities.Update(snapshot.ID, func(e *world.Entity) {
						e.OnGround = false
						e.VelocityX = clampVelocityShort(nvx)
						e.VelocityY = clampVelocityShort(nvy)
						e.VelocityZ = clampVelocityShort(nvz)
						e.Y += nvy
						if e.PickupDelay > 0 {
							e.PickupDelay--
						}
						e.Age++
					})
					continue
				}
			}
			s.entities.Update(snapshot.ID, func(e *world.Entity) {
				if isPassableBlock(blockBelow) || blockBelow == world.StateWater {
					e.OnGround = false
					if cache != nil && cache.FluidHeightAt(bx, by, bz) > 0 {
						// Items float upward gently when submerged in water.
						e.VelocityY += 40
						if e.VelocityY > 480 {
							e.VelocityY = 480
						}
					} else {
						e.VelocityY -= 80
						if e.VelocityY < -3000 {
							e.VelocityY = -3000
						}
					}
					e.Y += float64(e.VelocityY) / 8000.0
				} else {
					e.OnGround = true
					e.VelocityY = 0
					e.Y = float64(yBelow + 1)
				}
				if e.PickupDelay > 0 {
					e.PickupDelay--
				}
				e.Age++
			})
			continue
		}
		if snapshot.TypeName == EntityTypeFishingBobber || snapshot.IsExperienceOrb() || IsDecorationEntity(snapshot.TypeName) || IsWindChargeEntityType(snapshot.TypeName) || snapshot.TypeName == EntityTypeLlamaSpit || snapshot.TypeName == EntityTypeLightning || snapshot.TypeName == EntityTypeEvokerFangs || IsFireballEntityType(snapshot.TypeName) || snapshot.TypeName == EntityTypeShulkerBullet {
			continue
		}
		if IsStandardProjectileEntityType(snapshot.TypeName) && !s.IsDrownedThrownTrident2612(snapshot.ID) {
			if snapshot.VelocityX != 0 || snapshot.VelocityY != 0 || snapshot.VelocityZ != 0 {
				vx := float64(snapshot.VelocityX) / 8000.0
				vy := float64(snapshot.VelocityY) / 8000.0
				vz := float64(snapshot.VelocityZ) / 8000.0
				nx, ny, nz := snapshot.X+vx, snapshot.Y+vy, snapshot.Z+vz
				dim := snapshot.EffectiveDimension()
				hitProjectileTarget := false
				projCanon := canonicalNameFast(snapshot.TypeName)
				for j := range t.allEntitiesBuf {
					cand := &t.allEntitiesBuf[j]
					if cand.ID == snapshot.ID || cand.EffectiveDimension() != dim {
						continue
					}
					candCanon := canonicalNameFast(cand.TypeName)
					if candCanon == MobTypeEnderman {
						if math.Abs(cand.X-nx) <= 1.0 && ny >= cand.Y-0.2 && ny <= cand.Y+EndermanHeight && math.Abs(cand.Z-nz) <= 1.0 {
							s.TryEndermanDodgeProjectile(cand.ID, snapshot.TypeName, rng)
						}
					} else if candCanon == MobTypeBreeze && CanBreezeDeflectProjectile(projCanon) {
						if math.Abs(cand.X-nx) <= 0.7 && ny >= cand.Y-0.2 && ny <= cand.Y+BreezeHeight+0.2 && math.Abs(cand.Z-nz) <= 0.7 {
							projHits = append(projHits, deferredProjectileHit2612{
								kind:         3,
								projectileID: snapshot.ID,
								targetID:     cand.ID,
								vx:           vx,
								vy:           vy,
								vz:           vz,
							})
							hitProjectileTarget = true
							break
						}
					} else if candCanon == MobTypeBlaze && projCanon == "minecraft:snowball" {
						if math.Abs(cand.X-nx) <= 0.8 && ny >= cand.Y-0.2 && ny <= cand.Y+BlazeHeight2612 && math.Abs(cand.Z-nz) <= 0.8 {
							projHits = append(projHits, deferredProjectileHit2612{
								kind:         1,
								projectileID: snapshot.ID,
								targetID:     cand.ID,
							})
							hitProjectileTarget = true
							break
						}
					} else if candCanon == EntityTypeFireball {
						if math.Abs(cand.X-nx) <= 1.0 && ny >= cand.Y-1.0 && ny <= cand.Y+2.0 && math.Abs(cand.Z-nz) <= 1.0 {
							projHits = append(projHits, deferredProjectileHit2612{
								kind:              2,
								projectileID:      snapshot.ID,
								targetID:          cand.ID,
								vx:                vx,
								vy:                vy,
								vz:                vz,
								consumeProjectile: projCanon == "minecraft:snowball" || projCanon == "minecraft:egg",
							})
							hitProjectileTarget = true
							break
						}
					} else if candCanon == EntityTypeShulkerBullet {
						if math.Abs(cand.X-nx) <= 0.8 && ny >= cand.Y-0.5 && ny <= cand.Y+0.8 && math.Abs(cand.Z-nz) <= 0.8 {
							projHits = append(projHits, deferredProjectileHit2612{
								kind:              4,
								projectileID:      snapshot.ID,
								targetID:          cand.ID,
								consumeProjectile: projCanon != "minecraft:trident",
							})
							hitProjectileTarget = true
							break
						}
					}
				}
				if hitProjectileTarget {
					continue
				}
				if cache := s.chunksForDim(dim); cache != nil {
					bx, by, bz := int(math.Floor(nx)), int(math.Floor(ny)), int(math.Floor(nz))
					if by >= world.MinY && by < world.MinY+world.WorldHeight {
						blk := cache.GetBlock(bx, by, bz)
						if (!isPassableBlock(blk) && blk != world.StateWater) || world.IsWoodenButtonBlock(blk) || world.IsBellBlock(blk) || world.IsChorusFlowerBlock(blk) {
							_, _ = s.OnProjectileBlockImpact(dim, bx, by, bz, snapshot.X, snapshot.Y, snapshot.Z, nx, ny, nz, snapshot.ID, snapshot.TypeName)
							s.entities.Update(snapshot.ID, func(e *world.Entity) {
								e.X, e.Y, e.Z = nx, ny, nz
								e.VelocityX, e.VelocityY, e.VelocityZ = 0, 0, 0
								e.OnGround = true
							})
							continue
						}
					}
				}
				vy = (vy - 0.05) * 0.99
				vx *= 0.99
				vz *= 0.99
				s.entities.Update(snapshot.ID, func(e *world.Entity) {
					e.X, e.Y, e.Z = nx, ny, nz
					e.VelocityX = clampVelocityShort(vx)
					e.VelocityY = clampVelocityShort(vy)
					e.VelocityZ = clampVelocityShort(vz)
				})
			}
			continue
		}
		if IsBossOrBossSupportEntity(snapshot.TypeName) {
			if snapshot.TypeName == MobTypeWither || snapshot.TypeName == MobTypeEnderDragon {
				_ = t.mobStateFor(snapshot.ID, aiTick)
			}
			continue
		}
		if snapshot.TypeName == MobTypeWarden || snapshot.TypeName == MobTypeCreaking || snapshot.TypeName == MobTypeRabbit || snapshot.TypeName == MobTypePhantom || snapshot.TypeName == MobTypeBreeze || snapshot.TypeName == MobTypeAllay || snapshot.TypeName == MobTypeBee || snapshot.TypeName == MobTypeVex || snapshot.TypeName == MobTypeEnderman || snapshot.TypeName == MobTypeEndermite || snapshot.TypeName == MobTypeBlaze || snapshot.TypeName == MobTypeGhast || snapshot.TypeName == MobTypeMagmaCube || snapshot.TypeName == MobTypeSlime || snapshot.TypeName == MobTypeBat || snapshot.TypeName == MobTypeNautilus || snapshot.TypeName == MobTypeZombieNautilus || snapshot.TypeName == MobTypeHappyGhast || snapshot.TypeName == MobTypeParched || snapshot.TypeName == MobTypeCamelHusk || snapshot.TypeName == MobTypeGuardian || snapshot.TypeName == MobTypeElderGuardian || snapshot.TypeName == MobTypeShulker || snapshot.TypeName == MobTypeDrowned || snapshot.TypeName == MobTypeHusk || snapshot.TypeName == MobTypeStray || snapshot.TypeName == MobTypeWitherSkeleton || snapshot.TypeName == MobTypeSilverfish || snapshot.TypeName == MobTypeStrider {
			mem := t.mobStateFor(snapshot.ID, aiTick)
			if !mem.healthInit {
				mem.healthInit = true
				if snapshot.TypeName == MobTypeMagmaCube || snapshot.TypeName == MobTypeSlime {
					sz := s.SlimeSize(snapshot.ID)
					mem.health = float32(sz * sz)
				} else {
					mem.health = ResolveMobMaxHealth(snapshot.TypeName)
				}
				mem.lastHealth = mem.health
			}
			if mem.breedCooldown > 0 {
				mem.breedCooldown--
			}
			if mem.inLoveTicks > 0 {
				mem.inLoveTicks--
			}
			continue
		}

		mem := t.mobStateFor(snapshot.ID, aiTick)
		if !mem.healthInit {
			mem.healthInit = true
			if IsEquineOrLlamaMob(snapshot.TypeName) {
				mem.health = s.EquineMaxHealth(snapshot.ID)
			} else {
				mem.health = ResolveMobMaxHealth(snapshot.TypeName)
			}
			mem.lastHealth = mem.health
		} else if mem.health < mem.lastHealth {
			mem.lastHealth = mem.health
			if IsSpiderFamilyMob(snapshot.TypeName) {
				mem.provoked = true
			} else if IsPassiveAnimal(snapshot.TypeName) || snapshot.TypeName == MobTypeArmadillo || IsEquineOrLlamaMob(snapshot.TypeName) {
				mem.panicTicks = AnimalPanicDurationTicks
			}
		}
		if s.EntityMountedVehicle(snapshot.ID) > 0 {
			continue
		}
		yBelow := int(math.Floor(snapshot.Y - 0.1))
		blockBelow := s.chunks.GetBlock(int(math.Floor(snapshot.X)), yBelow, int(math.Floor(snapshot.Z)))
		if isPassableBlock(blockBelow) || blockBelow == world.StateWater {
			if snapshot.TypeName == MobTypeStrider && world.BlockName(blockBelow) == "minecraft:lava" {
				// Striders walk on top of lava without sinking!
				s.entities.Update(snapshot.ID, func(e *world.Entity) {
					e.OnGround = true
					e.VelocityY = 0
					e.Y = float64(yBelow + 1)
				})
			} else {
				if mem.attackCooldown > 0 {
					mem.attackCooldown--
				}
				dim := snapshot.EffectiveDimension()
				if cache := s.chunksForDim(dim); cache != nil {
					bx, by, bz := int(math.Floor(snapshot.X)), int(math.Floor(snapshot.Y)), int(math.Floor(snapshot.Z))
					curVX := float64(snapshot.VelocityX) / 8000.0
					curVY := float64(snapshot.VelocityY) / 8000.0
					curVZ := float64(snapshot.VelocityZ) / 8000.0
					if nvx, nvy, nvz, inBC := cache.BubbleColumnVelocityAt(bx, by, bz, curVX, curVY, curVZ); inBC {
						s.entities.Update(snapshot.ID, func(e *world.Entity) {
							e.OnGround = false
							e.VelocityX = clampVelocityShort(nvx)
							e.VelocityY = clampVelocityShort(nvy)
							e.VelocityZ = clampVelocityShort(nvz)
							e.Y += nvy
						})
						continue
					}
				}
				minFallVel := int16(-3000)
				if snapshot.TypeName == MobTypeChicken {
					minFallVel = ChickenMaxFallVelocity
				}
				s.entities.Update(snapshot.ID, func(e *world.Entity) {
					e.OnGround = false
					e.VelocityY -= 80
					if e.VelocityY < minFallVel {
						e.VelocityY = minFallVel
					}
					e.Y += float64(e.VelocityY) / 8000.0
				})
				continue
			}
		}

		feetY := yBelow + 1
		var (
			nextX        = snapshot.X
			nextY        = float64(feetY)
			nextZ        = snapshot.Z
			nextYaw      = snapshot.Yaw
			attackTarget *PlayerSession
			shootTarget  *PlayerSession
			attackDmg    = ZombieAttackDamage
			swellChanged bool
			swellDir     int8
			exploded     bool
			leaped       bool
		)
		switch snapshot.TypeName {
		case MobTypeZombie:
			nextX, nextY, nextZ, nextYaw, attackTarget = stepHostileZombieAI(
				s.chunks, rng, mem, t.playerTargets,
				snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
			)
			attackDmg = ZombieAttackDamage
		case MobTypeSkeleton:
			if !s.IsSkeletonHoldingBow(snapshot.ID) {
				nextX, nextY, nextZ, nextYaw, attackTarget = stepHostileZombieAI(
					s.chunks, rng, mem, t.playerTargets,
					snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
				)
				attackDmg = ZombieAttackDamage
			} else {
				nextX, nextY, nextZ, nextYaw, shootTarget = stepHostileSkeletonAI(
					s.chunks, rng, mem, t.playerTargets,
					snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
				)
				if shootTarget != nil && s.Difficulty() == DifficultyHard {
					mem.attackCooldown = SkeletonHardAttackIntervalTicks
				}
			}
		case MobTypeBogged:
			if !s.IsSkeletonHoldingBow(snapshot.ID) {
				nextX, nextY, nextZ, nextYaw, attackTarget = stepHostileZombieAI(
					s.chunks, rng, mem, t.playerTargets,
					snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
				)
				attackDmg = ZombieAttackDamage
			} else {
				nextX, nextY, nextZ, nextYaw, shootTarget = s.stepHostileBoggedAI(
					s.chunks, rng, mem, t.playerTargets,
					snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
				)
			}
		case MobTypeCreeper:
			if fx, fz, ok := t.findNearestFelineLocked(snapshot.EffectiveDimension(), snapshot.X, float64(feetY), snapshot.Z, CatCreeperRepelRange); ok {
				if mem.creeperFuseTicks > 0 {
					if mem.creeperSwellDir != -1 {
						mem.creeperSwellDir = -1
						swellChanged = true
					}
					mem.creeperFuseTicks--
					if mem.creeperFuseTicks <= 0 {
						mem.creeperFuseTicks = 0
						mem.creeperSwellDir = 0
						swellChanged = true
					}
					swellDir = mem.creeperSwellDir
				} else if mem.creeperSwellDir != 0 {
					mem.creeperSwellDir = 0
					swellChanged = true
					swellDir = 0
				}
				awayX := snapshot.X - fx
				awayZ := snapshot.Z - fz
				dist := math.Hypot(awayX, awayZ)
				if dist < 1e-4 {
					awayX = 1.0
					dist = 1.0
				}
				speedMod := CreeperAvoidCatWalkSpeedModifier
				if dist*dist < CreeperAvoidCatSprintDistSqThreshold {
					speedMod = CreeperAvoidCatSprintSpeedModifier
				}
				tx := snapshot.X + (awayX/dist)*(CreeperChaseSpeed*speedMod)
				tz := snapshot.Z + (awayZ/dist)*(CreeperChaseSpeed*speedMod)
				nextYaw = yawToward(awayX, awayZ)
				if s.chunks != nil {
					if nx, ny, nz, stepOK := tryApplyHorizontalStep(s.chunks, snapshot.X, feetY, snapshot.Z, tx, tz); stepOK {
						nextX, nextY, nextZ = nx, float64(ny), nz
					}
				} else {
					nextX, nextZ = tx, tz
				}
			} else {
				nextX, nextY, nextZ, nextYaw, swellChanged, exploded = stepHostileCreeperAI(
					s.chunks, rng, mem, t.playerTargets,
					snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
				)
				swellDir = mem.creeperSwellDir
			}
		case MobTypeSpider, MobTypeCaveSpider:
			dim := snapshot.EffectiveDimension()
			nextX, nextY, nextZ, nextYaw, attackTarget, leaped = t.stepHostileSpiderFamilyLocked(
				s, dim, snapshot.TypeName, s.chunksForDim(dim), rng, mem, t.playerTargets,
				snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
			)
			attackDmg = SpiderAttackDamage
		default:
			if snapshot.TypeName == MobTypeArmadillo && s.IsArmadilloRolledUp(snapshot.ID) {
				if mem.breedCooldown > 0 {
					mem.breedCooldown--
				}
				if mem.inLoveTicks > 0 {
					mem.inLoveTicks--
				}
			} else if snapshot.TypeName == MobTypeCamel && (s.IsCamelSitting(snapshot.ID) || len(s.CamelPassengers(snapshot.ID)) > 0) {
				if mem.breedCooldown > 0 {
					mem.breedCooldown--
				}
				if mem.inLoveTicks > 0 {
					mem.inLoveTicks--
				}
			} else if snapshot.TypeName == MobTypeSniffer {
				if sst, ok := s.GetSnifferState(snapshot.ID); ok && sst.State != SnifferStateIdling {
					if mem.breedCooldown > 0 {
						mem.breedCooldown--
					}
					if mem.inLoveTicks > 0 {
						mem.inLoveTicks--
					}
				} else {
					nextX, nextY, nextZ, nextYaw = s.stepPassiveAnimalAI(
						snapshot.ID, snapshot.TypeName, s.chunks, rng, mem, t.playerTargets,
						snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
					)
				}
			} else if IsTameableMob(snapshot.TypeName) && (s.IsMobSitting(snapshot.ID) || s.IsMobTamed(snapshot.ID)) {
				if mem.breedCooldown > 0 {
					mem.breedCooldown--
				}
				if mem.inLoveTicks > 0 {
					mem.inLoveTicks--
				}
			} else if snapshot.TypeName == MobTypeFox && s.IsFoxSleeping(snapshot.ID) {
				if mem.breedCooldown > 0 {
					mem.breedCooldown--
				}
				if mem.inLoveTicks > 0 {
					mem.inLoveTicks--
				}
			} else if snapshot.TypeName == MobTypePanda {
				if pst, ok := s.GetPandaState(snapshot.ID); ok && (pst.Flags&(PandaFlagSitting|PandaFlagRolling|PandaFlagOnBack) != 0 || pst.AngerTicks > 0) {
					if mem.breedCooldown > 0 {
						mem.breedCooldown--
					}
					if mem.inLoveTicks > 0 {
						mem.inLoveTicks--
					}
				} else {
					nextX, nextY, nextZ, nextYaw = s.stepPassiveAnimalAI(
						snapshot.ID, snapshot.TypeName, s.chunks, rng, mem, t.playerTargets,
						snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
					)
				}
			} else if snapshot.TypeName == MobTypePiglin || snapshot.TypeName == MobTypePiglinBrute || snapshot.TypeName == MobTypeHoglin || snapshot.TypeName == MobTypeZoglin {
				if mem.breedCooldown > 0 {
					mem.breedCooldown--
				}
				if mem.inLoveTicks > 0 {
					mem.inLoveTicks--
				}
			} else if snapshot.TypeName == MobTypeIronGolem {
				if gst, ok := s.GetIronGolemState(snapshot.ID); !ok || gst.TargetMobID == 0 {
					nextX, nextY, nextZ, nextYaw = s.stepPassiveAnimalAI(
						snapshot.ID, snapshot.TypeName, s.chunks, rng, mem, t.playerTargets,
						snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
					)
				}
			} else {
				nextX, nextY, nextZ, nextYaw = s.stepPassiveAnimalAI(
					snapshot.ID, snapshot.TypeName, s.chunks, rng, mem, t.playerTargets,
					snapshot.X, feetY, snapshot.Z, snapshot.Yaw,
				)
			}
		}

		if exploded {
			delete(t.mobStates, snapshot.ID)
			creeperExplosions = append(creeperExplosions, deferredCreeperExplosion{
				id: snapshot.ID, x: nextX, y: nextY, z: nextZ,
			})
			continue
		}

		targetOnGround := !leaped
		targetVelY := int16(0)
		if leaped {
			targetVelY = 3200
		}
		movedOrChanged := nextX != snapshot.X || nextY != snapshot.Y || nextZ != snapshot.Z ||
			nextYaw != snapshot.Yaw || snapshot.HeadYaw != nextYaw ||
			snapshot.OnGround != targetOnGround || snapshot.VelocityY != targetVelY

		var feetBlk uint16
		var feetBlkKnown bool
		var tbx, tby, tbz int
		if s.chunks != nil {
			tbx, tby, tbz = int(math.Floor(nextX)), int(math.Floor(nextY)), int(math.Floor(nextZ))
			if tby >= world.MinY && tby < world.MinY+world.WorldHeight {
				feetBlk = s.chunks.GetBlock(tbx, tby, tbz)
				feetBlkKnown = true
			}
		}

		if movedOrChanged || !feetBlkKnown || feetBlk != world.StateAir || snapshot.EffectiveDimension() != world.DimensionOverworld {
			s.entities.Update(snapshot.ID, func(e *world.Entity) {
				e.OnGround = targetOnGround
				e.VelocityY = targetVelY
				e.X = nextX
				e.Y = nextY
				e.Z = nextZ
				e.Yaw = nextYaw
				e.HeadYaw = nextYaw
			})
			if movedOrChanged {
				if len(t.felineBuf) > 0 && (snapshot.TypeName == MobTypeCat || snapshot.TypeName == MobTypeOcelot) {
					for fi := range t.felineBuf {
						if t.felineBuf[fi].id == snapshot.ID {
							t.felineBuf[fi].x = nextX
							t.felineBuf[fi].y = nextY
							t.felineBuf[fi].z = nextZ
							break
						}
					}
				} else if len(t.armadilloBuf) > 0 && snapshot.TypeName == MobTypeArmadillo {
					for ai := range t.armadilloBuf {
						if t.armadilloBuf[ai].id == snapshot.ID {
							t.armadilloBuf[ai].x = nextX
							t.armadilloBuf[ai].y = nextY
							t.armadilloBuf[ai].z = nextZ
							break
						}
					}
				}
			}
		}
		if feetBlkKnown && feetBlk != world.StateAir && world.BlockName(feetBlk) == "minecraft:tripwire" {
			s.OnEntityStepTripwire(snapshot.EffectiveDimension(), tbx, tby, tbz)
		}

		if swellChanged {
			cx := int32(int64(math.Floor(nextX)) >> 4)
			cz := int32(int64(math.Floor(nextZ)) >> 4)
			s.BroadcastChunk(cx, cz, PlaySetEntityDataCB,
				EncodeCreeperSwellDataPacket(snapshot.ID, int32(swellDir), swellDir > 0))
			if swellDir > 0 {
				s.BroadcastChunk(cx, cz, PlaySoundPacketID,
					EncodeSoundPacket("minecraft:entity.creeper.primed", SoundSourceHostile, nextX, nextY, nextZ, 1.0, 0.5, 0))
			}
		}

		if shootTarget != nil && !shootTarget.IsDead() {
			if snapshot.TypeName == MobTypeBogged {
				s.ShootBoggedArrowAtPlayer(snapshot.ID, nextX, nextY, nextZ, shootTarget)
			} else {
				s.ShootSkeletonArrowAtPlayer(snapshot.ID, nextX, nextY, nextZ, shootTarget)
			}
		}
		if attackTarget != nil && !attackTarget.IsDead() {
			if snapshot.TypeName == MobTypeCaveSpider {
				s.AttackPlayerFromCaveSpider(snapshot.ID, nextX, nextZ, attackTarget)
			} else {
				s.AttackPlayerFromMob(snapshot.ID, snapshot.TypeName, nextX, nextZ, attackTarget, attackDmg)
			}
		}
	}

	t.pruneMobStates(aiTick)
	s.TickFishingBobbers(rng)
	s.TickDecorations()
	return projHits, creeperExplosions, present
}

func (s *Server) appendViewerTargets(dst []viewerTarget) []viewerTarget {
	maxView := s.cfg.MaxViewDistance
	if maxView < 2 {
		maxView = 2
	}
	s.playersMu.RLock()
	for _, session := range s.players {
		if session == nil || !session.IsJoined() {
			continue
		}
		session.mu.RLock()
		pos := session.position
		vd := session.viewDist
		send := session.send
		uuid := session.Profile.UUID
		session.mu.RUnlock()

		radius := vd
		if radius < 2 {
			radius = 2
		}
		if radius > maxView {
			radius = maxView
		}
		if radius > maxEntityTrackingChunks {
			radius = maxEntityTrackingChunks
		}
		dst = append(dst, viewerTarget{
			uuid:   uuid,
			x:      pos[0],
			y:      pos[1],
			z:      pos[2],
			cx:     int32(int64(math.Floor(pos[0])) >> 4),
			cz:     int32(int64(math.Floor(pos[2])) >> 4),
			radius: int32(radius),
			send:   send,
		})
	}
	s.playersMu.RUnlock()
	return dst
}

func (t *EntityTracker) syncEntityForViewerLocked(
	s *Server,
	viewer *viewerTarget,
	state *viewerEntityState,
	tickID uint64,
	ent *world.Entity,
	curX, curY, curZ int64,
	curYaw, curPitch byte,
) {
	idx, exists := state.lookup(ent.ID)
	if !exists {
		state.setIndex(ent.ID, len(state.tracked))
		state.tracked = append(state.tracked, trackedEntity{
			id:       ent.ID,
			baseX:    curX,
			baseY:    curY,
			baseZ:    curZ,
			yaw:      curYaw,
			pitch:    curPitch,
			onGround: ent.OnGround,
			seenTick: tickID,
		})
		if viewer.send != nil {
			if ent.TypeName == EntityTypeFishingBobber {
				t.pktBuf = s.EncodeFishingBobberAddEntityPacket(t.pktBuf[:0], ent)
			} else if IsDecorationEntity(ent.TypeName) {
				t.pktBuf = s.EncodeDecorationAddEntityPacket(t.pktBuf[:0], ent)
			} else {
				t.pktBuf = encodeAddEntityPacket(t.pktBuf[:0], ent)
			}
			_ = viewer.send(protocol.PlayAddEntity, t.pktBuf)
			if ent.TypeName == MobTypeVillager {
				_ = viewer.send(PlaySetEntityDataCB, s.VillagerEntityDataPacket(ent.ID))
			} else if ent.TypeName == EntityTypeFishingBobber {
				if metaPkt := s.FishingBobberEntityDataPacket(ent.ID); len(metaPkt) > 0 {
					_ = viewer.send(PlaySetEntityDataCB, metaPkt)
				}
			} else if IsDecorationEntity(ent.TypeName) {
				if metaPkt := s.DecorationEntityDataPacket(ent.ID); len(metaPkt) > 0 {
					_ = viewer.send(PlaySetEntityDataCB, metaPkt)
				}
				if ent.TypeName == EntityTypeArmorStand {
					if eqPkt := s.ArmorStandEquipmentPacket(ent.ID); len(eqPkt) > 0 {
						_ = viewer.send(protocol.PlaySetEquipment, eqPkt)
					}
				}
			} else if IsBossOrBossSupportEntity(ent.TypeName) {
				if metaPkt := s.BossOrSupportEntityDataPacket(ent.ID, ent.TypeName); len(metaPkt) > 0 {
					_ = viewer.send(PlaySetEntityDataCB, metaPkt)
				}
			} else if IsTameableMob(ent.TypeName) {
				if metaPkt := s.TamedMobEntityDataPacket(ent.ID, ent.TypeName); len(metaPkt) > 0 {
					_ = viewer.send(PlaySetEntityDataCB, metaPkt)
				}
				if eqPkt := s.EquineBodyEquipmentPacket(ent.ID); len(eqPkt) > 0 {
					_ = viewer.send(protocol.PlaySetEquipment, eqPkt)
				}
			} else if ent.TypeName == MobTypeIronGolem {
				_ = viewer.send(PlaySetEntityDataCB, EncodeIronGolemDataPacket(ent.ID, s.IsIronGolemPlayerCreated(ent.ID)))
			}
			if mem := t.mobStates[ent.ID]; mem != nil && mem.ageTicks < 0 {
				_ = viewer.send(PlaySetEntityDataCB, EncodeAgeableMobDataPacket(ent.ID, true))
			}
		}
		return
	}

	tr := &state.tracked[idx]
	tr.seenTick = tickID
	if curX == tr.baseX && curY == tr.baseY && curZ == tr.baseZ &&
		curYaw == tr.yaw && curPitch == tr.pitch && ent.OnGround == tr.onGround {
		return
	}

	dx := curX - tr.baseX
	dy := curY - tr.baseY
	dz := curZ - tr.baseZ
	moved := dx != 0 || dy != 0 || dz != 0
	rotated := curYaw != tr.yaw || curPitch != tr.pitch

	if dx < math.MinInt16 || dx > math.MaxInt16 ||
		dy < math.MinInt16 || dy > math.MaxInt16 ||
		dz < math.MinInt16 || dz > math.MaxInt16 {
		tr.baseX = curX
		tr.baseY = curY
		tr.baseZ = curZ
		tr.yaw = curYaw
		tr.pitch = curPitch
		tr.onGround = ent.OnGround
		if viewer.send != nil {
			t.pktBuf = encodeTeleportEntityPacket(t.pktBuf[:0], ent)
			_ = viewer.send(protocol.PlayTeleportEntity, t.pktBuf)
		}
		return
	}

	if moved && rotated {
		tr.baseX = curX
		tr.baseY = curY
		tr.baseZ = curZ
		tr.yaw = curYaw
		tr.pitch = curPitch
		tr.onGround = ent.OnGround
		if viewer.send != nil {
			t.pktBuf = encodeMovePosRotPacket(t.pktBuf[:0], ent.ID, int16(dx), int16(dy), int16(dz), curYaw, curPitch, ent.OnGround)
			_ = viewer.send(protocol.PlayMoveEntityPosRot, t.pktBuf)
		}
	} else if moved {
		tr.baseX = curX
		tr.baseY = curY
		tr.baseZ = curZ
		tr.onGround = ent.OnGround
		if viewer.send != nil {
			t.pktBuf = encodeMovePosPacket(t.pktBuf[:0], ent.ID, int16(dx), int16(dy), int16(dz), ent.OnGround)
			_ = viewer.send(protocol.PlayMoveEntityPos, t.pktBuf)
		}
	} else {
		tr.yaw = curYaw
		tr.pitch = curPitch
		tr.onGround = ent.OnGround
		if viewer.send != nil {
			t.pktBuf = encodeMoveRotPacket(t.pktBuf[:0], ent.ID, curYaw, curPitch, ent.OnGround)
			_ = viewer.send(protocol.PlayMoveEntityRot, t.pktBuf)
		}
	}
}

func (t *EntityTracker) syncPreparedForViewerLocked(
	s *Server,
	viewer *viewerTarget,
	state *viewerEntityState,
	tickID uint64,
	pe *preparedSyncEntity,
) {
	idx, exists := state.lookup(pe.id)
	if !exists {
		t.syncEntityForViewerLocked(s, viewer, state, tickID, &t.syncEntitiesBuf[pe.entIdx], pe.curX, pe.curY, pe.curZ, pe.yaw, pe.pitch)
		return
	}

	tr := &state.tracked[idx]
	tr.seenTick = tickID
	if pe.curX == tr.baseX && pe.curY == tr.baseY && pe.curZ == tr.baseZ &&
		pe.yaw == tr.yaw && pe.pitch == tr.pitch && pe.onGround == tr.onGround {
		return
	}

	dx := pe.curX - tr.baseX
	dy := pe.curY - tr.baseY
	dz := pe.curZ - tr.baseZ
	moved := dx != 0 || dy != 0 || dz != 0
	rotated := pe.yaw != tr.yaw || pe.pitch != tr.pitch

	if dx < math.MinInt16 || dx > math.MaxInt16 ||
		dy < math.MinInt16 || dy > math.MaxInt16 ||
		dz < math.MinInt16 || dz > math.MaxInt16 {
		tr.baseX = pe.curX
		tr.baseY = pe.curY
		tr.baseZ = pe.curZ
		tr.yaw = pe.yaw
		tr.pitch = pe.pitch
		tr.onGround = pe.onGround
		if viewer.send != nil {
			t.pktBuf = encodeTeleportEntityPacket(t.pktBuf[:0], &t.syncEntitiesBuf[pe.entIdx])
			_ = viewer.send(protocol.PlayTeleportEntity, t.pktBuf)
		}
		return
	}

	if moved && rotated {
		tr.baseX = pe.curX
		tr.baseY = pe.curY
		tr.baseZ = pe.curZ
		tr.yaw = pe.yaw
		tr.pitch = pe.pitch
		tr.onGround = pe.onGround
		if viewer.send != nil {
			t.pktBuf = encodeMovePosRotPacket(t.pktBuf[:0], pe.id, int16(dx), int16(dy), int16(dz), pe.yaw, pe.pitch, pe.onGround)
			_ = viewer.send(protocol.PlayMoveEntityPosRot, t.pktBuf)
		}
	} else if moved {
		tr.baseX = pe.curX
		tr.baseY = pe.curY
		tr.baseZ = pe.curZ
		tr.onGround = pe.onGround
		if viewer.send != nil {
			t.pktBuf = encodeMovePosPacket(t.pktBuf[:0], pe.id, int16(dx), int16(dy), int16(dz), pe.onGround)
			_ = viewer.send(protocol.PlayMoveEntityPos, t.pktBuf)
		}
	} else {
		tr.yaw = pe.yaw
		tr.pitch = pe.pitch
		tr.onGround = pe.onGround
		if viewer.send != nil {
			t.pktBuf = encodeMoveRotPacket(t.pktBuf[:0], pe.id, pe.yaw, pe.pitch, pe.onGround)
			_ = viewer.send(protocol.PlayMoveEntityRot, t.pktBuf)
		}
	}
}

func (t *EntityTracker) flushDespawnsForViewerLocked(viewer *viewerTarget, state *viewerEntityState, tickID uint64) {
	t.removeBuf = t.removeBuf[:0]
	for k := 0; k < len(state.tracked); {
		if state.tracked[k].seenTick == tickID {
			k++
			continue
		}
		removedID := state.tracked[k].id
		t.removeBuf = append(t.removeBuf, removedID)
		state.deleteIndex(removedID)
		last := len(state.tracked) - 1
		if k != last {
			movedEntry := state.tracked[last]
			state.tracked[k] = movedEntry
			state.setIndex(movedEntry.id, k)
		}
		state.tracked = state.tracked[:last]
	}
	if len(t.removeBuf) > 0 && viewer.send != nil {
		t.pktBuf = encodeRemoveEntitiesPacket(t.pktBuf[:0], t.removeBuf)
		_ = viewer.send(protocol.PlayRemoveEntities, t.pktBuf)
	}
}

func (t *EntityTracker) syncLocked(s *Server) {
	t.tickID++
	tickID := t.tickID
	t.viewerBuf = s.appendViewerTargets(t.viewerBuf[:0])
	if len(t.viewerBuf) == 0 {
		if len(t.viewers) > 0 {
			clear(t.viewers)
		}
		return
	}

	totalEntities := s.entities.Count()
	useSharedSnapshot := len(t.viewerBuf) > 1 && totalEntities > 0 && totalEntities <= len(t.viewerBuf)*256

	if useSharedSnapshot {
		// Fetch entities ONCE for all viewers and precompute fixed-point coords,
		// angles, and intrusive chunk buckets with zero per-tick allocations.
		t.syncEntitiesBuf = s.entities.AppendAll(t.syncEntitiesBuf[:0])
		n := len(t.syncEntitiesBuf)
		if cap(t.syncPreparedBuf) < n {
			t.syncPreparedBuf = make([]preparedSyncEntity, n)
			t.syncNext = make([]int32, n)
		} else {
			t.syncPreparedBuf = t.syncPreparedBuf[:n]
			t.syncNext = t.syncNext[:n]
		}
		for i := range t.syncBuckets {
			delete(t.syncChunkMap, t.syncBuckets[i].key)
		}
		t.syncBuckets = t.syncBuckets[:0]
		if t.syncChunkMap == nil {
			t.syncChunkMap = make(map[uint64]int32, 64)
		}

		for i := range t.syncEntitiesBuf {
			ent := &t.syncEntitiesBuf[i]
			cx := int32(int64(math.Floor(ent.X)) >> 4)
			cz := int32(int64(math.Floor(ent.Z)) >> 4)
			t.syncPreparedBuf[i] = preparedSyncEntity{
				id:       ent.ID,
				entIdx:   int32(i),
				cx:       cx,
				cz:       cz,
				curX:     encodeFixedCoord(ent.X),
				curY:     encodeFixedCoord(ent.Y),
				curZ:     encodeFixedCoord(ent.Z),
				yaw:      encodeAngleByte(ent.Yaw),
				pitch:    encodeAngleByte(ent.Pitch),
				onGround: ent.OnGround,
			}
			key := (uint64(uint32(cx)) << 32) | uint64(uint32(cz))
			bIdx, ok := t.syncChunkMap[key]
			if !ok {
				bIdx = int32(len(t.syncBuckets))
				t.syncBuckets = append(t.syncBuckets, syncChunkBucket{key: key, cx: cx, cz: cz, head: -1})
				t.syncChunkMap[key] = bIdx
			}
			t.syncNext[i] = t.syncBuckets[bIdx].head
			t.syncBuckets[bIdx].head = int32(i)
		}

		for i := range t.viewerBuf {
			viewer := &t.viewerBuf[i]
			state := t.viewers[viewer.uuid]
			if state == nil {
				state = &viewerEntityState{
					tracked: make([]trackedEntity, 0, 16),
				}
				t.viewers[viewer.uuid] = state
			}
			state.seenTick = tickID

			minX, maxX := viewer.cx-viewer.radius, viewer.cx+viewer.radius
			minZ, maxZ := viewer.cz-viewer.radius, viewer.cz+viewer.radius
			side := int(viewer.radius)*2 + 1
			gridCells := side * side

			if len(t.syncBuckets) <= gridCells {
				for b := range t.syncBuckets {
					bucket := &t.syncBuckets[b]
					if bucket.cx < minX || bucket.cx > maxX || bucket.cz < minZ || bucket.cz > maxZ {
						continue
					}
					for idx := bucket.head; idx >= 0; idx = t.syncNext[idx] {
						t.syncPreparedForViewerLocked(s, viewer, state, tickID, &t.syncPreparedBuf[idx])
					}
				}
			} else {
				for cx := minX; cx <= maxX; cx++ {
					rowBase := uint64(uint32(cx)) << 32
					for cz := minZ; cz <= maxZ; cz++ {
						bIdx, ok := t.syncChunkMap[rowBase|uint64(uint32(cz))]
						if !ok {
							continue
						}
						for idx := t.syncBuckets[bIdx].head; idx >= 0; idx = t.syncNext[idx] {
							t.syncPreparedForViewerLocked(s, viewer, state, tickID, &t.syncPreparedBuf[idx])
						}
					}
				}
			}

			t.flushDespawnsForViewerLocked(viewer, state, tickID)
		}
	} else {
		// Pre-size visibleBuf so EntityManager.AppendInChunkRange always takes
		// its single-pass zero-allocation fast path.
		if cap(t.visibleBuf) < totalEntities {
			t.visibleBuf = make([]world.Entity, 0, totalEntities)
		}
		for i := range t.viewerBuf {
			viewer := &t.viewerBuf[i]
			state := t.viewers[viewer.uuid]
			if state == nil {
				state = &viewerEntityState{
					tracked: make([]trackedEntity, 0, 16),
				}
				t.viewers[viewer.uuid] = state
			}
			state.seenTick = tickID

			// Query only the chunks within the viewer's tracking radius.
			t.visibleBuf = s.entities.AppendInChunkRange(t.visibleBuf[:0], viewer.cx, viewer.cz, viewer.radius)
			for j := range t.visibleBuf {
				ent := &t.visibleBuf[j]
				t.syncEntityForViewerLocked(
					s, viewer, state, tickID, ent,
					encodeFixedCoord(ent.X), encodeFixedCoord(ent.Y), encodeFixedCoord(ent.Z),
					encodeAngleByte(ent.Yaw), encodeAngleByte(ent.Pitch),
				)
			}

			t.flushDespawnsForViewerLocked(viewer, state, tickID)
		}
	}

	// Prune disconnected viewers so tracking state does not leak.
	for uuid, state := range t.viewers {
		if state.seenTick != tickID {
			delete(t.viewers, uuid)
		}
	}
}

func encodeFixedCoord(v float64) int64 {
	return int64(math.Round(v * fixedPointScale))
}

func encodeAngleByte(deg float32) byte {
	return byte(deg * 256.0 / 360.0)
}

func appendBoolByte(dst []byte, v bool) []byte {
	if v {
		return append(dst, 1)
	}
	return append(dst, 0)
}

func encodeAddEntityPacket(dst []byte, e *world.Entity) []byte {
	dst = protocol.AppendVarInt(dst, e.ID)
	dst = append(dst, e.UUID[:]...)
	dst = protocol.AppendVarInt(dst, int32(e.TypeID))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.X))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.Y))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.Z))
	if e.VelocityX == 0 && e.VelocityY == 0 && e.VelocityZ == 0 {
		dst = append(dst, 0)
	} else {
		var w protocol.Writer
		w.LPVec3(
			float64(e.VelocityX)/8000.0,
			float64(e.VelocityY)/8000.0,
			float64(e.VelocityZ)/8000.0,
		)
		dst = append(dst, w.Bytes()...)
	}
	dst = append(dst,
		encodeAngleByte(e.Pitch),
		encodeAngleByte(e.Yaw),
		encodeAngleByte(e.HeadYaw),
	)
	dst = protocol.AppendVarInt(dst, 0)
	return dst
}

func encodeMovePosPacket(dst []byte, id int32, dx, dy, dz int16, onGround bool) []byte {
	dst = protocol.AppendVarInt(dst, id)
	dst = binary.BigEndian.AppendUint16(dst, uint16(dx))
	dst = binary.BigEndian.AppendUint16(dst, uint16(dy))
	dst = binary.BigEndian.AppendUint16(dst, uint16(dz))
	return appendBoolByte(dst, onGround)
}

func encodeMovePosRotPacket(dst []byte, id int32, dx, dy, dz int16, yaw, pitch byte, onGround bool) []byte {
	dst = protocol.AppendVarInt(dst, id)
	dst = binary.BigEndian.AppendUint16(dst, uint16(dx))
	dst = binary.BigEndian.AppendUint16(dst, uint16(dy))
	dst = binary.BigEndian.AppendUint16(dst, uint16(dz))
	dst = append(dst, yaw, pitch)
	return appendBoolByte(dst, onGround)
}

func encodeMoveRotPacket(dst []byte, id int32, yaw, pitch byte, onGround bool) []byte {
	dst = protocol.AppendVarInt(dst, id)
	dst = append(dst, yaw, pitch)
	return appendBoolByte(dst, onGround)
}

func encodeTeleportEntityPacket(dst []byte, e *world.Entity) []byte {
	dst = protocol.AppendVarInt(dst, e.ID)
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.X))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.Y))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(e.Z))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(float64(e.VelocityX)/8000.0))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(float64(e.VelocityY)/8000.0))
	dst = binary.BigEndian.AppendUint64(dst, math.Float64bits(float64(e.VelocityZ)/8000.0))
	dst = binary.BigEndian.AppendUint32(dst, math.Float32bits(e.Yaw))
	dst = binary.BigEndian.AppendUint32(dst, math.Float32bits(e.Pitch))
	dst = binary.BigEndian.AppendUint32(dst, 0)
	return appendBoolByte(dst, e.OnGround)
}

func encodeRemoveEntitiesPacket(dst []byte, ids []int32) []byte {
	dst = protocol.AppendVarInt(dst, int32(len(ids)))
	for _, id := range ids {
		dst = protocol.AppendVarInt(dst, id)
	}
	return dst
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

const (
	// Vanilla 26.1.2 natural mob spawning distances (blocks).
	naturalSpawnMinPlayerDist    = 24.0
	naturalSpawnMinPlayerDistSq  = naturalSpawnMinPlayerDist * naturalSpawnMinPlayerDist
	naturalSpawnSampleMinDist    = 24.5
	naturalSpawnSampleMaxDist    = 56.0
	naturalSpawnAttemptsPerCat   = 8
	naturalSpawnMaxPlayersPerDim = 4
	naturalSpawnLocalCapChunks   = 8
)

var naturalSpawnCategoriesOrder = [...]MobCategory2612{
	MobCategoryMonster,
	MobCategoryCreature,
	MobCategoryWaterCreature,
	MobCategoryWaterAmbient,
	MobCategoryAmbient,
	MobCategoryUndergroundWaterCreature,
	MobCategoryAxolotls,
}

func isNetherBiomeName2612(name string) bool {
	switch name {
	case "minecraft:nether_wastes", "minecraft:soul_sand_valley",
		"minecraft:crimson_forest", "minecraft:warped_forest", "minecraft:basalt_deltas":
		return true
	default:
		return false
	}
}

func isEndBiomeName2612(name string) bool {
	switch name {
	case "minecraft:the_end", "minecraft:end_highlands", "minecraft:end_midlands",
		"minecraft:small_end_islands", "minecraft:end_barrens":
		return true
	default:
		return false
	}
}

func defaultBiomeForDimension2612(dim string) string {
	switch world.NormalizeDimension(dim) {
	case world.DimensionNether:
		return "minecraft:nether_wastes"
	case world.DimensionEnd:
		return "minecraft:the_end"
	default:
		return "minecraft:plains"
	}
}

func (s *Server) naturalSpawnBiomeNameAt(dim string, cache *world.Cache, x, y, z int) string {
	normDim := world.NormalizeDimension(dim)
	if cache == nil {
		return defaultBiomeForDimension2612(normDim)
	}
	biomeName := canonicalNameFast(biomeResourceNameByID(cache.GetBiomeAt(x, y, z)))
	if biomeName == "" {
		return defaultBiomeForDimension2612(normDim)
	}
	// Synthetic flat test worlds in Nether/End default to BiomePlains unless
	// explicitly painted with a dimension biome; fall back gracefully.
	if normDim == world.DimensionNether && !isNetherBiomeName2612(biomeName) {
		return "minecraft:nether_wastes"
	}
	if normDim == world.DimensionEnd && !isEndBiomeName2612(biomeName) {
		return "minecraft:the_end"
	}
	return biomeName
}

func (s *Server) naturalSpawnLightAt(dim string, cache *world.Cache, x, y, z int) (skyEffective, blockLight, internalLight byte, canSeeSky bool) {
	if cache == nil {
		return 0, 0, 0, false
	}
	normDim := world.NormalizeDimension(dim)
	blockLight = byte(cache.BlockLightAt(x, y, z))
	if normDim == world.DimensionOverworld {
		skyRaw := byte(cache.SkyLightAt(x, y, z))
		canSeeSky = skyRaw == 15
		darken := s.SkyDarkening()
		if skyRaw > darken {
			skyEffective = skyRaw - darken
		}
	}
	internalLight = skyEffective
	if blockLight > internalLight {
		internalLight = blockLight
	}
	return skyEffective, blockLight, internalLight, canSeeSky
}

func isDespawnableMobEntity(e *world.Entity) bool {
	if e == nil || e.IsItem() || e.IsExperienceOrb() || IsDecorationEntity(e.TypeName) ||
		IsStandardProjectileEntityType(e.TypeName) || IsFireballEntityType(e.TypeName) ||
		IsWindChargeEntityType(e.TypeName) {
		return false
	}
	switch e.TypeName {
	case EntityTypeFishingBobber, EntityTypeLlamaSpit, EntityTypeLightning,
		EntityTypeEvokerFangs, EntityTypeShulkerBullet:
		return false
	default:
		return true
	}
}

type spawnPlayer struct {
	entityID int32
	dim      string
	x, y, z  float64
	cx, cz   int32
}

type naturalSpawnScratch struct {
	sessions      []*PlayerSession
	allPlayers    []spawnPlayer
	dimPlayers    [3][]spawnPlayer // 0=overworld, 1=the_end, 2=the_nether (alphabetical)
	extraDimNames []string
	extraDimPl    [][]spawnPlayer
	allEntities   []world.Entity
	localCounts   [][MobCategoryCount2612]int
	potentialCalc PotentialCalculator2612
}

var naturalSpawnScratchPool = sync.Pool{
	New: func() any {
		return &naturalSpawnScratch{
			sessions:    make([]*PlayerSession, 0, 16),
			allPlayers:  make([]spawnPlayer, 0, 16),
			allEntities: make([]world.Entity, 0, 128),
			localCounts: make([][MobCategoryCount2612]int, 0, 16),
		}
	},
}

func (s *Server) appendActiveSpawnPlayers(sessionsBuf []*PlayerSession, dst []spawnPlayer) ([]*PlayerSession, []spawnPlayer) {
	sessionsBuf = sessionsBuf[:0]
	s.playersMu.RLock()
	for _, player := range s.players {
		if player != nil && player.IsJoined() {
			sessionsBuf = append(sessionsBuf, player)
		}
	}
	s.playersMu.RUnlock()

	dst = dst[:0]
	for _, session := range sessionsBuf {
		if session.RemovedAfterDeath() || session.HiddenForEndCredits() {
			continue
		}
		session.mu.RLock()
		gm := session.gameMode
		hp := session.health
		pos := session.position
		eid := session.EntityID
		session.mu.RUnlock()
		if gm == GameModeSpectator || hp <= 0 {
			continue
		}
		dim := world.NormalizeDimension(session.Dimension())
		dst = append(dst, spawnPlayer{
			entityID: eid,
			dim:      dim,
			x:        pos[0],
			y:        pos[1],
			z:        pos[2],
			cx:       int32(int64(math.Floor(pos[0])) >> 4),
			cz:       int32(int64(math.Floor(pos[2])) >> 4),
		})
	}
	clear(sessionsBuf)
	return sessionsBuf[:0], dst
}

func nearestPlayerDistSq(players []PlayerSnapshot, x, y, z float64) float64 {
	best := math.Inf(1)
	for i := range players {
		dx := x - players[i].X
		dy := y - players[i].Y
		dz := z - players[i].Z
		d2 := dx*dx + dy*dy + dz*dz
		if d2 < best {
			best = d2
		}
	}
	return best
}

func nearestSpawnPlayerDistSq(players []spawnPlayer, x, y, z float64) float64 {
	best := math.Inf(1)
	for i := range players {
		p := &players[i]
		dx := x - p.x
		dy := y - p.y
		dz := z - p.z
		d2 := dx*dx + dy*dy + dz*dz
		if d2 < best {
			best = d2
		}
	}
	return best
}

func nearestSpawnPlayerHorizDistSq(players []spawnPlayer, x, z float64) float64 {
	best := math.Inf(1)
	for i := range players {
		p := &players[i]
		dx := x - p.x
		dz := z - p.z
		d2 := dx*dx + dz*dz
		if d2 < best {
			best = d2
		}
	}
	return best
}

func addLocalMobCap(players []spawnPlayer, localCounts [][MobCategoryCount2612]int, cat MobCategory2612, cx, cz int32) {
	for i := range players {
		dx := cx - players[i].cx
		if dx < 0 {
			dx = -dx
		}
		dz := cz - players[i].cz
		if dz < 0 {
			dz = -dz
		}
		if dx <= naturalSpawnLocalCapChunks && dz <= naturalSpawnLocalCapChunks {
			localCounts[i][cat]++
		}
	}
}

func canSpawnLocalChunk(players []spawnPlayer, localCounts [][MobCategoryCount2612]int, cat MobCategory2612, globalCount, spawnableChunks int, cx, cz int32) bool {
	if cat == MobCategoryMisc {
		return false
	}
	limit := cat.MaxInstancesPerChunk()
	if limit < 0 {
		return false
	}
	if globalCount >= GlobalMobCategoryCap2612(cat, spawnableChunks) {
		return false
	}
	hasNearby := false
	for i := range players {
		dx := cx - players[i].cx
		if dx < 0 {
			dx = -dx
		}
		dz := cz - players[i].cz
		if dz < 0 {
			dz = -dz
		}
		if dx <= naturalSpawnLocalCapChunks && dz <= naturalSpawnLocalCapChunks {
			hasNearby = true
			if localCounts[i][cat] < limit {
				return true
			}
		}
	}
	return !hasNearby
}

func nearbyPlayerIDsForChunk(players []PlayerSnapshot, cx, cz int32, dst []int32) []int32 {
	dst = dst[:0]
	for i := range players {
		pcx := int32(int64(math.Floor(players[i].X)) >> 4)
		pcz := int32(int64(math.Floor(players[i].Z)) >> 4)
		dx := cx - pcx
		if dx < 0 {
			dx = -dx
		}
		dz := cz - pcz
		if dz < 0 {
			dz = -dz
		}
		if dx <= naturalSpawnLocalCapChunks && dz <= naturalSpawnLocalCapChunks {
			dst = append(dst, players[i].EntityID)
		}
	}
	return dst
}

type chunkRectInterval struct {
	z0, z1 int32
}

// sortInt32NonEscaping sorts a in-place without boxing a into an interface{},
// allowing caller stack buffers to remain on the stack.
func sortInt32NonEscaping(a []int32) {
	if len(a) <= 24 {
		for i := 1; i < len(a); i++ {
			v := a[i]
			j := i - 1
			for j >= 0 && a[j] > v {
				a[j+1] = a[j]
				j--
			}
			a[j+1] = v
		}
		return
	}
	// Iterative heapsort: O(N log N) worst-case, zero heap allocations, no escape.
	n := len(a)
	siftDown := func(lo, hi int) {
		root := lo
		for {
			child := 2*root + 1
			if child >= hi {
				break
			}
			if child+1 < hi && a[child] < a[child+1] {
				child++
			}
			if a[root] >= a[child] {
				return
			}
			a[root], a[child] = a[child], a[root]
			root = child
		}
	}
	for i := n/2 - 1; i >= 0; i-- {
		siftDown(i, n)
	}
	for i := n - 1; i > 0; i-- {
		a[0], a[i] = a[i], a[0]
		siftDown(0, i)
	}
}

func sortChunkRectIntervalsNonEscaping(a []chunkRectInterval) {
	if len(a) <= 24 {
		for i := 1; i < len(a); i++ {
			v := a[i]
			j := i - 1
			for j >= 0 && a[j].z0 > v.z0 {
				a[j+1] = a[j]
				j--
			}
			a[j+1] = v
		}
		return
	}
	n := len(a)
	siftDown := func(lo, hi int) {
		root := lo
		for {
			child := 2*root + 1
			if child >= hi {
				break
			}
			if child+1 < hi && a[child].z0 < a[child+1].z0 {
				child++
			}
			if a[root].z0 >= a[child].z0 {
				return
			}
			a[root], a[child] = a[child], a[root]
			root = child
		}
	}
	for i := n/2 - 1; i >= 0; i-- {
		siftDown(i, n)
	}
	for i := n - 1; i > 0; i-- {
		a[0], a[i] = a[i], a[0]
		siftDown(0, i)
	}
}

func countSpawnableChunksFromCoords(coords [][2]int32) int {
	n := len(coords)
	if n <= 1 {
		return NaturalSpawnerMagicNumber
	}

	var xsStack [64]int32
	var xs []int32
	if n*2 <= len(xsStack) {
		xs = xsStack[:0]
	} else {
		xs = make([]int32, 0, n*2)
	}
	for i := range coords {
		cx := coords[i][0]
		xs = append(xs, cx-naturalSpawnLocalCapChunks, cx+naturalSpawnLocalCapChunks+1)
	}
	sortInt32NonEscaping(xs)
	uniqX := xs[:1]
	for i := 1; i < len(xs); i++ {
		if xs[i] != uniqX[len(uniqX)-1] {
			uniqX = append(uniqX, xs[i])
		}
	}

	var zStack [32]chunkRectInterval
	var zBuf []chunkRectInterval
	if n <= len(zStack) {
		zBuf = zStack[:0]
	} else {
		zBuf = make([]chunkRectInterval, 0, n)
	}

	var total int64
	for xi := 0; xi+1 < len(uniqX); xi++ {
		x0 := uniqX[xi]
		x1 := uniqX[xi+1]
		zBuf = zBuf[:0]
		for i := range coords {
			cx := coords[i][0]
			if cx-naturalSpawnLocalCapChunks <= x0 && cx+naturalSpawnLocalCapChunks+1 >= x1 {
				cz := coords[i][1]
				zBuf = append(zBuf, chunkRectInterval{
					z0: cz - naturalSpawnLocalCapChunks,
					z1: cz + naturalSpawnLocalCapChunks + 1,
				})
			}
		}
		if len(zBuf) == 0 {
			continue
		}
		sortChunkRectIntervalsNonEscaping(zBuf)
		var coveredZ int64
		curStart := zBuf[0].z0
		curEnd := zBuf[0].z1
		for i := 1; i < len(zBuf); i++ {
			if zBuf[i].z0 <= curEnd {
				if zBuf[i].z1 > curEnd {
					curEnd = zBuf[i].z1
				}
			} else {
				coveredZ += int64(curEnd - curStart)
				curStart = zBuf[i].z0
				curEnd = zBuf[i].z1
			}
		}
		coveredZ += int64(curEnd - curStart)
		total += int64(x1-x0) * coveredZ
	}
	if total < NaturalSpawnerMagicNumber {
		return NaturalSpawnerMagicNumber
	}
	return int(total)
}

func mobCategoryFast(norm string) MobCategory2612 {
	switch norm {
	case MobTypeBat:
		return MobCategoryAmbient
	case MobTypeAxolotl:
		return MobCategoryAxolotls
	case MobTypeGlowSquid:
		return MobCategoryUndergroundWaterCreature
	case MobTypeSquid, MobTypeDolphin, MobTypeNautilus:
		return MobCategoryWaterCreature
	case MobTypeCod, MobTypeSalmon, MobTypeTropicalFish, MobTypePufferfish:
		return MobCategoryWaterAmbient
	case MobTypeZombie, MobTypeZombieVillager, MobTypeHusk, MobTypeDrowned,
		MobTypeSkeleton, MobTypeStray, MobTypeBogged, MobTypeParched, MobTypeWitherSkeleton,
		MobTypeCreeper, MobTypeSpider, MobTypeCaveSpider, MobTypeEnderman, MobTypeEndermite,
		MobTypeSilverfish, MobTypeSlime, MobTypeMagmaCube, MobTypeBlaze, MobTypeGhast,
		MobTypePhantom, MobTypeBreeze, MobTypeWitch, MobTypeVindicator, MobTypePillager,
		MobTypeEvoker, MobTypeRavager, MobTypeVex, MobTypeIllusioner,
		MobTypeGuardian, MobTypeElderGuardian, MobTypeShulker,
		MobTypePiglin, MobTypePiglinBrute, MobTypeZombifiedPiglin, MobTypeHoglin, MobTypeZoglin,
		MobTypeWarden, MobTypeWither, MobTypeEnderDragon, MobTypeCreaking, MobTypeZombieNautilus, MobTypeCamelHusk:
		return MobCategoryMonster
	case MobTypePig, MobTypeCow, MobTypeMooshroom, MobTypeSheep, MobTypeChicken,
		MobTypeRabbit, MobTypeHorse, MobTypeDonkey, MobTypeMule, MobTypeSkeletonHorse, MobTypeZombieHorse,
		MobTypeLlama, MobTypeTraderLlama, MobTypeCamel, MobTypeSniffer, MobTypeArmadillo,
		MobTypeWolf, MobTypeCat, MobTypeOcelot, MobTypeParrot, MobTypeFox, MobTypePanda,
		MobTypeBee, MobTypeGoat, MobTypeFrog, MobTypeTadpole, MobTypeTurtle, MobTypeStrider,
		MobTypeAllay, MobTypeHappyGhast, "minecraft:polar_bear":
		return MobCategoryCreature
	default:
		return MobCategoryMisc
	}
}

func hasBiomeSpawnCostCandidateFast(norm string) bool {
	switch norm {
	case MobTypeSkeleton, MobTypeGhast, MobTypeEnderman, MobTypeStrider:
		return true
	default:
		return false
	}
}

func countSpawnableChunksForSpawnPlayers(players []spawnPlayer) int {
	if len(players) <= 1 {
		return NaturalSpawnerMagicNumber
	}
	var stackCoords [32][2]int32
	var coords [][2]int32
	if len(players) <= len(stackCoords) {
		coords = stackCoords[:len(players)]
	} else {
		coords = make([][2]int32, len(players))
	}
	for i := range players {
		coords[i] = [2]int32{players[i].cx, players[i].cz}
	}
	return countSpawnableChunksFromCoords(coords)
}

func countSpawnableChunksForPlayers(players []PlayerSnapshot) int {
	if len(players) <= 1 {
		return NaturalSpawnerMagicNumber
	}
	var stackCoords [32][2]int32
	var coords [][2]int32
	if len(players) <= len(stackCoords) {
		coords = stackCoords[:len(players)]
	} else {
		coords = make([][2]int32, len(players))
	}
	for i := range players {
		pcx := int32(int64(math.Floor(players[i].X)) >> 4)
		pcz := int32(int64(math.Floor(players[i].Z)) >> 4)
		coords[i] = [2]int32{pcx, pcz}
	}
	return countSpawnableChunksFromCoords(coords)
}

func resolveNaturalSpawnYForCategory(dim string, cache *world.Cache, cat MobCategory2612, x, z int, playerY int) (int, bool) {
	if cache == nil {
		return 0, false
	}
	minY := cache.MinY()
	maxY := cache.MaxY()
	normDim := world.NormalizeDimension(dim)

	switch cat {
	case MobCategoryWaterCreature, MobCategoryWaterAmbient, MobCategoryUndergroundWaterCreature, MobCategoryAxolotls:
		topScan := 62
		if cat == MobCategoryUndergroundWaterCreature || cat == MobCategoryAxolotls {
			topScan = 30
		}
		if topScan > maxY-2 {
			topScan = maxY - 2
		}
		lowScan := playerY - 24
		if lowScan < minY+1 {
			lowScan = minY + 1
		}
		for y := topScan; y >= lowScan; y-- {
			if cache.GetBlock(x, y, z) == world.StateWater {
				return y, true
			}
		}
		return 0, false

	case MobCategoryCreature:
		if normDim == world.DimensionNether {
			topScan := playerY + 16
			if topScan > 124 {
				topScan = 124
			}
			if topScan > maxY-2 {
				topScan = maxY - 2
			}
			lowScan := playerY - 24
			if lowScan < minY+1 {
				lowScan = minY + 1
			}
			if topScan < lowScan {
				return 0, false
			}
			cur := cache.GetBlock(x, topScan, z)
			for y := topScan; y >= lowScan; y-- {
				below := cache.GetBlock(x, y-1, z)
				if below == world.StateLava && isPassableBlock(cur) {
					return y, true
				}
				cur = below
			}
			return 0, false
		}
		return cache.SafeSpawnY(x, z)

	case MobCategoryAmbient:
		if normDim != world.DimensionOverworld {
			return 0, false
		}
		topScan := playerY + 12
		if topScan > 62 {
			topScan = 62
		}
		lowScan := playerY - 24
		if lowScan < minY+1 {
			lowScan = minY + 1
		}
		if topScan < lowScan {
			return 0, false
		}
		cur := cache.GetBlock(x, topScan, z)
		for y := topScan; y >= lowScan; y-- {
			below := cache.GetBlock(x, y-1, z)
			if isPassableBlock(cur) && isSolidGroundBlock(below) {
				return y, true
			}
			cur = below
		}
		return 0, false

	default: // MobCategoryMonster
		if topY, ok := cache.SafeSpawnY(x, z); ok {
			return topY, true
		}
		return 0, false
	}
}

func (s *Server) canSpawnMobEntryAt(
	dim, biomeName string,
	cache *world.Cache,
	cat MobCategory2612,
	mobType string,
	x, y, z int,
	worldSeed, dayTime int64,
	rng *rand.Rand,
) (canSeeSky bool, ok bool) {
	skyEffective, blockLight, internalLight, canSeeSky := s.naturalSpawnLightAt(dim, cache, x, y, z)
	switch cat {
	case MobCategoryMonster:
		return canSeeSky, canMonsterSpawnAt2612(dim, biomeName, mobType, cache, x, y, z, skyEffective, blockLight, internalLight, canSeeSky, worldSeed, dayTime, rng)
	case MobCategoryCreature:
		floor := cache.GetBlock(x, y-1, z)
		if !canCreatureSpawnOnBlock2612(mobType, floor) {
			return canSeeSky, false
		}
		if !isColumnPassableAt(cache, x, y, z) {
			return canSeeSky, false
		}
		if canonicalNameFast(mobType) == MobTypeStrider {
			return canSeeSky, true
		}
		return canSeeSky, internalLight >= PassiveMinLightLevel
	case MobCategoryAmbient:
		if y >= 63 || canSeeSky || internalLight > 4 {
			return canSeeSky, false
		}
		return canSeeSky, isPassableBlock(cache.GetBlock(x, y, z))
	case MobCategoryWaterCreature, MobCategoryWaterAmbient:
		return canSeeSky, cache.GetBlock(x, y, z) == world.StateWater
	case MobCategoryUndergroundWaterCreature, MobCategoryAxolotls:
		if y > 30 || internalLight > 0 || cache.GetBlock(x, y, z) != world.StateWater {
			return canSeeSky, false
		}
		return canSeeSky, true
	default:
		return canSeeSky, false
	}
}

// TickNaturalMobSpawning runs one vanilla 26.1.2 biome-aware natural mob
// spawning and distance/Peaceful despawn pass across all dimensions with active
// non-spectator players. Returns the total number of mobs spawned.
func (s *Server) TickNaturalMobSpawning(rng *rand.Rand) int {
	if s == nil || s.entities == nil || !s.DoMobSpawning() {
		return 0
	}

	sc := naturalSpawnScratchPool.Get().(*naturalSpawnScratch)
	defer func() {
		// Clear references to external slices/strings before returning to pool.
		clear(sc.allEntities)
		sc.allEntities = sc.allEntities[:0]
		sc.allPlayers = sc.allPlayers[:0]
		for i := range sc.dimPlayers {
			sc.dimPlayers[i] = sc.dimPlayers[i][:0]
		}
		for i := range sc.extraDimPl {
			sc.extraDimPl[i] = sc.extraDimPl[i][:0]
		}
		sc.extraDimNames = sc.extraDimNames[:0]
		sc.potentialCalc.charges = sc.potentialCalc.charges[:0]
		naturalSpawnScratchPool.Put(sc)
	}()

	sc.sessions, sc.allPlayers = s.appendActiveSpawnPlayers(sc.sessions, sc.allPlayers)
	if len(sc.allPlayers) == 0 {
		return 0
	}

	if rng == nil {
		rng = rand.New(rand.NewSource(time.Now().UnixNano()))
	}

	// Partition players by dimension in canonical alphabetical order:
	// 0: minecraft:overworld, 1: minecraft:the_end, 2: minecraft:the_nether.
	for i := range sc.dimPlayers {
		sc.dimPlayers[i] = sc.dimPlayers[i][:0]
	}
	sc.extraDimNames = sc.extraDimNames[:0]
	for i := range sc.extraDimPl {
		sc.extraDimPl[i] = sc.extraDimPl[i][:0]
	}
	for i := range sc.allPlayers {
		p := sc.allPlayers[i]
		switch p.dim {
		case world.DimensionOverworld:
			sc.dimPlayers[0] = append(sc.dimPlayers[0], p)
		case world.DimensionEnd:
			sc.dimPlayers[1] = append(sc.dimPlayers[1], p)
		case world.DimensionNether:
			sc.dimPlayers[2] = append(sc.dimPlayers[2], p)
		default:
			idx := -1
			for ei, name := range sc.extraDimNames {
				if name == p.dim {
					idx = ei
					break
				}
			}
			if idx < 0 {
				idx = len(sc.extraDimNames)
				sc.extraDimNames = append(sc.extraDimNames, p.dim)
				if idx >= len(sc.extraDimPl) {
					sc.extraDimPl = append(sc.extraDimPl, nil)
				}
			}
			sc.extraDimPl[idx] = append(sc.extraDimPl[idx], p)
		}
	}

	var stdDimNames = [3]string{world.DimensionOverworld, world.DimensionEnd, world.DimensionNether}
	type dimWorkItem struct {
		dim     string
		players []spawnPlayer
	}
	var workStack [4]dimWorkItem
	work := workStack[:0]
	for i := 0; i < 3; i++ {
		if len(sc.dimPlayers[i]) > 0 {
			work = append(work, dimWorkItem{dim: stdDimNames[i], players: sc.dimPlayers[i]})
		}
	}
	for i, name := range sc.extraDimNames {
		if len(sc.extraDimPl[i]) > 0 {
			work = append(work, dimWorkItem{dim: name, players: sc.extraDimPl[i]})
		}
	}
	if len(sc.extraDimNames) > 0 {
		for i := 1; i < len(work); i++ {
			v := work[i]
			j := i - 1
			for j >= 0 && work[j].dim > v.dim {
				work[j+1] = work[j]
				j--
			}
			work[j+1] = v
		}
	}

	diff := s.Difficulty()
	allowMonsters := diff != DifficultyPeaceful && s.SpawnMonsters()
	gameTime, dayTime := s.WorldTime()
	worldSeed := s.cfg.WorldSeed
	moonBright := MoonBrightness2612(dayTime)
	effectiveDiff := EffectiveRegionalDifficulty2612(diff, gameTime, 0, moonBright)
	specialMult := ClampedSpecialDifficultyMultiplier2612(effectiveDiff)

	simDistBlocks := float64(s.SimulationDistance()) * 16.0
	baseSampleMax := naturalSpawnSampleMaxDist
	if simDistBlocks > naturalSpawnSampleMinDist+4.0 && simDistBlocks < baseSampleMax {
		baseSampleMax = simDistBlocks
	}

	sc.allEntities = s.entities.AppendAll(sc.allEntities[:0])
	totalSpawned := 0

	for _, item := range work {
		dim := item.dim
		dimPlayers := item.players
		cache := s.chunksForDim(dim)
		if cache == nil {
			continue
		}

		spawnableChunks := countSpawnableChunksForSpawnPlayers(dimPlayers)
		var globalCounts [MobCategoryCount2612]int
		if cap(sc.localCounts) < len(dimPlayers) {
			sc.localCounts = make([][MobCategoryCount2612]int, len(dimPlayers))
		} else {
			sc.localCounts = sc.localCounts[:len(dimPlayers)]
			clear(sc.localCounts)
		}
		sc.potentialCalc.charges = sc.potentialCalc.charges[:0]

		// Pass 1: distance/Peaceful despawn check + per-category cap & potential energy tally.
		for i := range sc.allEntities {
			e := &sc.allEntities[i]
			if e.EffectiveDimension() != dim || e.IsItem() || e.IsExperienceOrb() {
				continue
			}
			norm := canonicalNameFast(e.TypeName)
			cat := mobCategoryFast(norm)
			if cat == MobCategoryMisc {
				continue
			}

			// Fast path: with noActionTicks=0, EvaluateMobDespawn2612 only despawns
			// monsters on Peaceful (except EnderDragon) or non-persistent mobs strictly
			// beyond cat.DespawnDistance(). Skipping EntityMountedVehicle/IsMobTamed/
			// IsEntityLeashed locks and math.Sqrt when despawn is impossible is exact.
			despawned := false
			if diff == DifficultyPeaceful && cat == MobCategoryMonster {
				if norm != MobTypeEnderDragon {
					despawned = true
				}
			} else if !cat.IsPersistent() {
				distSq := nearestSpawnPlayerDistSq(dimPlayers, e.X, e.Y, e.Z)
				despawnDist := float64(cat.DespawnDistance())
				if distSq > despawnDist*despawnDist {
					isPassenger := s.EntityMountedVehicle(e.ID) > 0
					tamed := s.IsMobTamed(e.ID)
					leashed := s.IsEntityLeashed(e.ID)
					if shouldDespawn, _ := EvaluateMobDespawn2612(
						norm, math.Sqrt(distSq), 0,
						false, false, tamed, leashed, isPassenger,
						diff, rng,
					); shouldDespawn {
						despawned = true
					}
				}
			}
			if despawned {
				s.entities.Remove(e.ID)
				continue
			}

			globalCounts[cat]++
			ecx := int32(int64(math.Floor(e.X)) >> 4)
			ecz := int32(int64(math.Floor(e.Z)) >> 4)
			addLocalMobCap(dimPlayers, sc.localCounts, cat, ecx, ecz)

			if hasBiomeSpawnCostCandidateFast(norm) {
				ebx := int(math.Floor(e.X))
				eby := int(math.Floor(e.Y))
				ebz := int(math.Floor(e.Z))
				eBiome := s.naturalSpawnBiomeNameAt(dim, cache, ebx, eby, ebz)
				if cost, hasCost := BiomeMobSpawnCost2612(eBiome, norm); hasCost {
					sc.potentialCalc.AddCharge(ebx, eby, ebz, cost.Charge)
				}
			}
		}

		// Bound the number of anchor players iterated per tick for predictable CPU cost.
		anchorLimit := len(dimPlayers)
		if anchorLimit > naturalSpawnMaxPlayersPerDim {
			anchorLimit = naturalSpawnMaxPlayersPerDim
		}

		// Pass 2: category-capped, biome-aware pack spawning around players.
		for _, cat := range naturalSpawnCategoriesOrder {
			if cat == MobCategoryMonster && !allowMonsters {
				continue
			}
			// Nether biomes only have Monster + Creature (Strider) spawn tables;
			// End biomes only have Monster (Enderman) spawn tables.
			if dim == world.DimensionEnd && cat != MobCategoryMonster {
				continue
			}
			if dim == world.DimensionNether && cat != MobCategoryMonster && cat != MobCategoryCreature {
				continue
			}
			if !CanSpawnForCategory2612(cat, globalCounts[cat], spawnableChunks, nil, nil) {
				continue
			}

			despawnDist := float64(cat.DespawnDistance())
			despawnDistSq := despawnDist * despawnDist
			sampleMax := baseSampleMax
			if sampleMax > despawnDist-1.0 {
				sampleMax = despawnDist - 1.0
			}
			if sampleMax <= naturalSpawnSampleMinDist {
				continue
			}

			for pIdx := 0; pIdx < anchorLimit; pIdx++ {
				if !CanSpawnForCategory2612(cat, globalCounts[cat], spawnableChunks, nil, nil) {
					break
				}
				anchor := dimPlayers[pIdx]
				if len(dimPlayers) > anchorLimit {
					anchor = dimPlayers[rng.Intn(len(dimPlayers))]
				}
				anchorY := int(math.Floor(anchor.y))

				for attempt := 0; attempt < naturalSpawnAttemptsPerCat; attempt++ {
					angle := rng.Float64() * 2 * math.Pi
					dist := naturalSpawnSampleMinDist + rng.Float64()*(sampleMax-naturalSpawnSampleMinDist)
					ax := int(math.Floor(anchor.x + math.Cos(angle)*dist))
					az := int(math.Floor(anchor.z + math.Sin(angle)*dist))

					acx := int32(ax >> 4)
					acz := int32(az >> 4)
					if !canSpawnLocalChunk(dimPlayers, sc.localCounts, cat, globalCounts[cat], spawnableChunks, acx, acz) {
						continue
					}
					if nearestSpawnPlayerHorizDistSq(dimPlayers, float64(ax)+0.5, float64(az)+0.5) > despawnDistSq {
						continue
					}

					ay, ok := resolveNaturalSpawnYForCategory(dim, cache, cat, ax, az, anchorY)
					if !ok {
						continue
					}
					d2 := nearestSpawnPlayerDistSq(dimPlayers, float64(ax)+0.5, float64(ay), float64(az)+0.5)
					if d2 < naturalSpawnMinPlayerDistSq || d2 > despawnDistSq {
						continue
					}

					biomeName := s.naturalSpawnBiomeNameAt(dim, cache, ax, ay, az)
					entries := BiomeSpawnTableForCategory2612(biomeName, cat)
					if len(entries) == 0 {
						continue
					}
					entry, packSize, selOK := SelectWeightedBiomeSpawn2612(entries, rng)
					if !selOK || entry.TypeName == "" {
						continue
					}

					spawnedInPack := 0
					maxPackTries := packSize * 2
					if maxPackTries < 4 {
						maxPackTries = 4
					}
					capCX, capCZ := acx, acz
					for tryIdx := 0; tryIdx < maxPackTries && spawnedInPack < packSize; tryIdx++ {
						if !canSpawnLocalChunk(dimPlayers, sc.localCounts, cat, globalCounts[cat], spawnableChunks, capCX, capCZ) {
							break
						}
						mx, my, mz := ax, ay, az
						if tryIdx > 0 {
							mx = ax + rng.Intn(11) - 5
							mz = az + rng.Intn(11) - 5
							var yOK bool
							my, yOK = resolveNaturalSpawnYForCategory(dim, cache, cat, mx, mz, anchorY)
							if !yOK {
								continue
							}
						}
						md2 := nearestSpawnPlayerDistSq(dimPlayers, float64(mx)+0.5, float64(my), float64(mz)+0.5)
						if md2 < naturalSpawnMinPlayerDistSq || md2 > despawnDistSq {
							continue
						}

						mBiome := biomeName
						if tryIdx > 0 {
							mBiome = s.naturalSpawnBiomeNameAt(dim, cache, mx, my, mz)
						}
						cost, hasCost := BiomeMobSpawnCost2612(mBiome, entry.TypeName)
						if hasCost && !sc.potentialCalc.CanSpawnWithinEnergyBudget(mx, my, mz, cost) {
							continue
						}

						canSeeSky, validPos := s.canSpawnMobEntryAt(dim, mBiome, cache, cat, entry.TypeName, mx, my, mz, worldSeed, dayTime, rng)
						if !validPos {
							continue
						}

						spawnedIDs, spawned := s.SpawnNaturalMobWithEquipmentAndJockey2612(
							dim,
							float64(mx)+0.5, float64(my), float64(mz)+0.5,
							entry.TypeName, mBiome, canSeeSky, diff, specialMult, rng,
						)
						if !spawned || len(spawnedIDs) == 0 {
							continue
						}

						mcx := int32(mx >> 4)
						mcz := int32(mz >> 4)
						capCX, capCZ = mcx, mcz
						for _, sid := range spawnedIDs {
							if ent := s.entities.Get(sid); ent != nil {
								eCat := MobCategoryForEntityType(ent.TypeName)
								if eCat != MobCategoryMisc {
									globalCounts[eCat]++
									addLocalMobCap(dimPlayers, sc.localCounts, eCat, mcx, mcz)
								}
							}
						}
						if hasCost {
							sc.potentialCalc.AddCharge(mx, my, mz, cost.Charge)
						}
						spawnedInPack++
						totalSpawned += len(spawnedIDs)
					}
					if spawnedInPack > 0 {
						break
					}
				}
			}
		}
	}

	return totalSpawned
}

func (s *Server) spawnRandomMobNearPlayer(rng *rand.Rand) bool {
	return s.TickNaturalMobSpawning(rng) > 0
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
