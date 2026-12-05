package server

import (
	"errors"
	"math"
	"math/rand"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ============================================================================
// BLAZE, GHAST, MAGMA CUBE & CHARGED CREEPER (VANILLA 26.1.2, PROTOCOL 775)
// ============================================================================

const (
	MobTypeBlaze       = "minecraft:blaze"
	MobTypeGhast       = "minecraft:ghast"
	EntityTypeFireball = "minecraft:fireball"

	// Vanilla 26.1.2 BuiltInRegistries.ENTITY_TYPE numeric network IDs (protocol 775).
	EntityTypeBlazeID         int = 14
	EntityTypeFireballID      int = 52
	EntityTypeGhastID         int = 57
	EntityTypeSmallFireballID int = 118

	// Default Max Health values (vanilla 26.1.2).
	DefaultBlazeMaxHealth     float32 = 20.0 // 10 hearts
	DefaultGhastMaxHealth     float32 = 10.0 // 5 hearts
	DefaultMagmaCubeMaxHealth float32 = 16.0 // Size 4 big magma cube (size^2)

	// Blaze combat, flight, fireball burst, smoke, and vulnerability parameters.
	BlazeMeleeAttackDamage        float32 = 6.0
	BlazeMeleeAttackReach         float64 = 2.0
	BlazeAttackCooldownTicks      int     = 20
	BlazeSmallFireballDamage      float32 = 5.0
	BlazeSmallFireballIgniteTicks int     = 100 // 5 seconds on fire
	BlazeSmallFireballSpeed       float64 = 0.9
	BlazeAggroRange               float64 = 48.0
	BlazeFlySpeed                 float64 = 0.23
	BlazeHoverVerticalSpeed       float64 = 0.15
	BlazeHoverHeightOffset        float64 = 1.5
	BlazeChargeWarmupTicks        int     = 60  // 3.0s charge-up before firing burst
	BlazeBurstShotIntervalTicks   int     = 6   // 0.3s between each of the 3 fireballs
	BlazePostBurstCooldownTicks   int     = 100 // 5.0s cooldown after 3-shot burst
	BlazeBurstFireballCount       int     = 3
	BlazeWaterDamage              float32 = 1.0
	BlazeWaterDamageIntervalTicks int     = BlazeWaterHurtCooldownTicks2612 // 10 ticks (invulnerableTime 20 -> 10)
	BlazeSnowballDamage           float32 = 3.0
	BlazeSmokeIntervalTicks       int     = 2
	BlazeSmokeParticleID                  = "minecraft:large_smoke"

	// Ghast combat, float, charge cry, and fireball parameters.
	GhastAggroRange              float64 = 64.0
	GhastFlySpeed                float64 = 0.14
	GhastChargeWarnTicks         int     = 10 // Warn cry + red charging face at tick 10
	GhastChargeFireTicks         int     = 20 // Fires large fireball at tick 20
	GhastPostShotCooldownTicks   int     = -40
	GhastFireballSpeed           float64 = 0.85
	GhastFireballDirectHitDamage float32 = 6.0
	GhastDeflectedFireballDamage float32 = 1000.0
	GhastDefaultExplosionPower   int     = 1

	// Magma Cube & Slime jump, split, armor, and lava-swim parameters.
	MagmaCubeSizeSmall         int     = 1
	MagmaCubeSizeMedium        int     = 2
	MagmaCubeSizeLarge         int     = 4
	MagmaCubeAggroRange        float64 = 16.0
	MagmaCubeBaseJumpDelayMin  int     = 40
	MagmaCubeBaseJumpDelayMax  int     = 116 // (10..29) * 4
	MagmaCubeLavaJumpVelocity  float64 = MagmaCubeLavaJumpBase2612
	MagmaCubeJumpBaseVelocityY float64 = SlimeBaseJumpPower2612
	MagmaCubeArmorPerSize      int     = 3 // 3 * size armor points (3, 6, 12)

	// Item and advancement IDs.
	BlazeRodItemID            = "minecraft:blaze_rod"
	AdvancementReturnToSender = "minecraft:nether/return_to_sender"
	ZombieHeadItemID          = "minecraft:zombie_head"
	SkeletonSkullItemID       = "minecraft:skeleton_skull"
	WitherSkeletonSkullItemID = "minecraft:wither_skeleton_skull"
	CreeperHeadItemID         = "minecraft:creeper_head"
	PiglinHeadItemID          = "minecraft:piglin_head"

	// Charged Creeper lightning strike and skull drop parameters.
	CreeperLightningStrikeRadius float64 = 4.0

	// Experience orb rewards on death (vanilla 26.1.2).
	BlazeXPReward int = 10
	GhastXPReward int = 5

	// SynchedEntityData indices in 26.1.2 (protocol 775):
	//   - Blaze.DATA_FLAGS_ID (index 16, BYTE serializer = 0, bit 0x01 = charged/on fire)
	//   - Ghast.DATA_IS_CHARGING (index 16, BOOLEAN serializer = 8)
	//   - Slime/MagmaCube.ID_SIZE (index 16, INT serializer = 1)
	EntityDataBlazeFlagsID    byte = 16
	BlazeFlagCharged          byte = 0x01
	EntityDataGhastChargingID byte = 16
	EntityDataSlimeSizeID     byte = 16

	// Sound events (vanilla 26.1.2).
	SoundBlazeAmbient         = "minecraft:entity.blaze.ambient"
	SoundBlazeBurn            = "minecraft:entity.blaze.burn"
	SoundBlazeDeath           = "minecraft:entity.blaze.death"
	SoundBlazeHurt            = "minecraft:entity.blaze.hurt"
	SoundBlazeShoot           = "minecraft:entity.blaze.shoot"
	SoundGhastAmbient         = "minecraft:entity.ghast.ambient"
	SoundGhastDeath           = "minecraft:entity.ghast.death"
	SoundGhastHurt            = "minecraft:entity.ghast.hurt"
	SoundGhastScream          = "minecraft:entity.ghast.scream"
	SoundGhastShoot           = "minecraft:entity.ghast.shoot"
	SoundGhastWarn            = "minecraft:entity.ghast.warn"
	SoundMagmaCubeDeath       = "minecraft:entity.magma_cube.death"
	SoundMagmaCubeDeathSmall  = "minecraft:entity.magma_cube.death_small"
	SoundMagmaCubeHurt        = "minecraft:entity.magma_cube.hurt"
	SoundMagmaCubeHurtSmall   = "minecraft:entity.magma_cube.hurt_small"
	SoundMagmaCubeJump        = "minecraft:entity.magma_cube.jump"
	SoundMagmaCubeSquish      = "minecraft:entity.magma_cube.squish"
	SoundMagmaCubeSquishSmall = "minecraft:entity.magma_cube.squish_small"
	SoundSlimeAttack          = "minecraft:entity.slime.attack"
	SoundSlimeDeath           = "minecraft:entity.slime.death"
	SoundSlimeHurt            = "minecraft:entity.slime.hurt"
	SoundSlimeJump            = "minecraft:entity.slime.jump"
	SoundSlimeSquish          = "minecraft:entity.slime.squish"
)

// BlazeState tracks hovering, fire-charge state (`DATA_FLAGS_ID`), 3-fireball
// burst progress, smoke emission, and water damage timer for a `minecraft:blaze`.
type BlazeState struct {
	EntityID                   int32
	Dimension                  string
	Charged                    bool
	AttackStep                 int // 0=cooldown, 1=charging (60t), 2..4=firing 3 small_fireballs (6t each)
	AttackTime                 int
	AttackCooldown             int
	LastSeen                   int
	AllowedHeightOffset        float64
	NextHeightOffsetChangeTick int
	VY                         float64
	WaterDamageTimer           int
	SmokeEmitted               int
	FireballsShot              int
	TargetPlayer               *PlayerSession
	TickCounter                int
}

type netherHostileManager struct {
	mu         sync.RWMutex
	blazes     map[int32]*BlazeState
	ghasts     map[int32]*GhastState
	fireballs  map[int32]*FireballProjectileState
	magmaCubes map[int32]*MagmaCubeState
}

var serverNetherHostileManagers sync.Map // map[*Server]*netherHostileManager

func (s *Server) netherHostileManager() *netherHostileManager {
	if s == nil {
		return &netherHostileManager{
			blazes:     make(map[int32]*BlazeState),
			ghasts:     make(map[int32]*GhastState),
			fireballs:  make(map[int32]*FireballProjectileState),
			magmaCubes: make(map[int32]*MagmaCubeState),
		}
	}
	if v, ok := serverNetherHostileManagers.Load(s); ok {
		return v.(*netherHostileManager)
	}
	mgr := &netherHostileManager{
		blazes:     make(map[int32]*BlazeState),
		ghasts:     make(map[int32]*GhastState),
		fireballs:  make(map[int32]*FireballProjectileState),
		magmaCubes: make(map[int32]*MagmaCubeState),
	}
	actual, _ := serverNetherHostileManagers.LoadOrStore(s, mgr)
	return actual.(*netherHostileManager)
}

// NetherHostileXPReward returns the vanilla 26.1.2 XP reward for Blaze (10),
// Ghast (5), or MagmaCube/Slime (`slimeSize`: 1, 2, or 4).
func NetherHostileXPReward(typeName string, slimeSize int) int {
	switch canonicalResourceName(typeName) {
	case MobTypeBlaze:
		return BlazeXPReward
	case MobTypeGhast:
		return GhastXPReward
	case MobTypeMagmaCube, MobTypeSlime:
		if slimeSize < 1 {
			slimeSize = 1
		}
		return slimeSize
	default:
		return 0
	}
}

// EncodeBlazeEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating Blaze.DATA_FLAGS_ID (index 16, BYTE: 0x01 = charged/on fire) and
// Entity shared flags (index 0, BYTE: 0x01 = on fire).
func EncodeBlazeEntityDataPacket(entityID int32, charged bool) []byte {
	var flags byte
	if charged {
		flags = BlazeFlagCharged
	}
	w := protocol.NewWriter(16)
	w.VarInt(entityID)
	w.Byte(0) // Entity shared flags (index 0)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(flags)
	w.Byte(EntityDataBlazeFlagsID)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(flags)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeBlazeEntityDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodeBlazeEntityDataPacket.
func DecodeBlazeEntityDataPacket(data []byte) (entityID int32, charged bool, err error) {
	r := protocol.NewReader(data)
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, false, err
		}
		if idx == 0xFF {
			return entityID, charged, nil
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, false, err
		}
		if ser != EntityDataSerializerByte {
			return 0, false, errors.New("blaze: unexpected entity data serializer")
		}
		val, err := r.ReadByte()
		if err != nil {
			return 0, false, err
		}
		if idx == EntityDataBlazeFlagsID {
			charged = (val & BlazeFlagCharged) != 0
		}
	}
}

// ============================================================================
// 1. BLAZE (FIREBALL BURSTS, PATH ON FIRE, SMOKE, WATER/SNOWBALL DAMAGE)
// ============================================================================

// SpawnBlaze spawns a `minecraft:blaze` at (x, y, z) in dimension, initializes
// its 20 HP health and flight/fireball state, and broadcasts PlayAddEntity.
func (s *Server) SpawnBlaze(dimension string, x, y, z float64) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypeBlaze)
	if typeID < 0 {
		typeID = EntityTypeBlazeID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeBlaze,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  false,
	})

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(id, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultBlazeMaxHealth
	mem.lastHealth = DefaultBlazeMaxHealth
	tr.mu.Unlock()

	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	mgr.blazes[id] = &BlazeState{
		EntityID:            id,
		Dimension:           normDim,
		AttackStep:          0,
		AttackTime:          0,
		AllowedHeightOffset: BlazeDefaultAllowedHeightOffset2612,
	}
	mgr.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB, EncodeBlazeEntityDataPacket(id, false))
	}
	return id, nil
}

// GetBlazeState returns a snapshot of the BlazeState for entityID.
func (s *Server) GetBlazeState(entityID int32) (BlazeState, bool) {
	if s == nil {
		return BlazeState{}, false
	}
	mgr := s.netherHostileManager()
	mgr.mu.RLock()
	st, ok := mgr.blazes[entityID]
	var out BlazeState
	if ok && st != nil {
		out = *st
	}
	mgr.mu.RUnlock()
	return out, ok && st != nil
}

// IsBlazeOnFire reports whether the Blaze with entityID is currently charged
// (`DATA_FLAGS_ID & 0x01 != 0`, visually burning on its flight path).
func (s *Server) IsBlazeOnFire(entityID int32) bool {
	st, ok := s.GetBlazeState(entityID)
	return ok && st.Charged
}

// SetBlazeCharged sets whether the Blaze with entityID is charged (`DATA_FLAGS_ID`
// bit 0x01) and broadcasts its updated SynchedEntityData packet.
func (s *Server) SetBlazeCharged(entityID int32, charged bool) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeBlaze {
		return false
	}
	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	st, ok := mgr.blazes[entityID]
	if !ok || st == nil {
		mgr.mu.Unlock()
		return false
	}
	changed := st.Charged != charged
	st.Charged = charged
	mgr.mu.Unlock()

	if changed {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeBlazeEntityDataPacket(entityID, charged))
	}
	return true
}

// SpawnBlazeSmallFireball spawns a `minecraft:small_fireball` projectile (ID 118)
// launched by a Blaze (or dispenser) at (x, y, z) along direction (dirX, dirY, dirZ).
func (s *Server) SpawnBlazeSmallFireball(dimension string, shooterID int32, x, y, z, dirX, dirY, dirZ float64) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	mag := math.Sqrt(dirX*dirX + dirY*dirY + dirZ*dirZ)
	if mag < 1e-6 {
		dirX, dirY, dirZ = 0, 0, 1
		mag = 1.0
	}
	vx := (dirX / mag) * BlazeSmallFireballSpeed
	vy := (dirY / mag) * BlazeSmallFireballSpeed
	vz := (dirZ / mag) * BlazeSmallFireballSpeed

	typeID := ResolveEntityTypeID(EntityTypeSmallFireball)
	if typeID < 0 {
		typeID = EntityTypeSmallFireballID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  EntityTypeSmallFireball,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		Yaw:       yawToward(vx, vz),
		VelocityX: clampVelocityShort(vx),
		VelocityY: clampVelocityShort(vy),
		VelocityZ: clampVelocityShort(vz),
		OnGround:  false,
	})

	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	mgr.fireballs[id] = &FireballProjectileState{
		EntityID:    id,
		TypeName:    EntityTypeSmallFireball,
		Dimension:   normDim,
		ShooterID:   shooterID,
		ShooterType: MobTypeBlaze,
		VX:          vx,
		VY:          vy,
		VZ:          vz,
	}
	mgr.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundBlazeShoot, SoundSourceHostile, x, y, z, 1.0, 1.0, 0))
	}
	return id, nil
}

// OnBlazeHitBySnowball applies the vanilla 3.0 damage vulnerability when a
// `minecraft:blaze` is struck by a `minecraft:snowball`.
func (s *Server) OnBlazeHitBySnowball(entityID int32, thrower *PlayerSession) (dealt float32, killed bool) {
	if s == nil || s.entities == nil {
		return 0, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeBlaze {
		return 0, false
	}
	killed = s.applyDamageToMob(ent, BlazeSnowballDamage, thrower, 0.2, false, false)
	return BlazeSnowballDamage, killed
}

// OnBlazeDamaged aggros the Blaze against attacker when hurt.
func (s *Server) OnBlazeDamaged(entityID int32, attacker *PlayerSession) {
	if s == nil || attacker == nil || attacker.IsDead() {
		return
	}
	aSnap := attacker.Snapshot()
	if aSnap.GameMode == GameModeCreative || aSnap.GameMode == GameModeSpectator {
		return
	}
	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	if st, ok := mgr.blazes[entityID]; ok && st != nil {
		st.TargetPlayer = attacker
	}
	mgr.mu.Unlock()
}

// OnBlazeKilled cleans up state when a Blaze dies.
func (s *Server) OnBlazeKilled(entityID int32) {
	if s == nil {
		return
	}
	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	delete(mgr.blazes, entityID)
	mgr.mu.Unlock()
}

// RollBlazeDeathLoot rolls vanilla 26.1.2 `minecraft:blaze` death loot:
// 0..1 `minecraft:blaze_rod` (+ 0..lootingLevel bonus) when killed by a player
// (when rng == nil and killedByPlayer == true, returns 1 + lootingLevel rods).
func RollBlazeDeathLoot(rng *rand.Rand, lootingLevel int, killedByPlayer bool) []world.ItemStack {
	if !killedByPlayer {
		return nil
	}
	if lootingLevel < 0 {
		lootingLevel = 0
	}
	count := int32(1)
	if rng != nil {
		count = int32(rng.Intn(2)) // 0..1
		if lootingLevel > 0 {
			count += int32(rng.Intn(lootingLevel + 1))
		}
	} else if lootingLevel > 0 {
		count += int32(lootingLevel)
	}
	if count <= 0 {
		return nil
	}
	if stack := world.NewNamedItemStack("minecraft:blaze_rod", count); !stack.IsEmpty() {
		return []world.ItemStack{stack}
	}
	return nil
}

// ============================================================================
// TICK LOOP FOR BLAZES, GHASTS, FIREBALLS, AND MAGMA CUBES / SLIMES
// ============================================================================

// TickBlazesGhastsAndMagmaCubes steps all active `minecraft:blaze`,
// `minecraft:ghast`, `minecraft:fireball`, `minecraft:small_fireball`,
// `minecraft:magma_cube`, and `minecraft:slime` entities for one tick (20 TPS).
func (s *Server) TickBlazesGhastsAndMagmaCubes(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	mgr := s.netherHostileManager()
	mgr.mu.RLock()
	blazeIDs := make([]int32, 0, len(mgr.blazes))
	for id := range mgr.blazes {
		blazeIDs = append(blazeIDs, id)
	}
	ghastIDs := make([]int32, 0, len(mgr.ghasts))
	for id := range mgr.ghasts {
		ghastIDs = append(ghastIDs, id)
	}
	fireballIDs := make([]int32, 0, len(mgr.fireballs))
	for id := range mgr.fireballs {
		fireballIDs = append(fireballIDs, id)
	}
	cubeIDs := make([]int32, 0, len(mgr.magmaCubes))
	for id := range mgr.magmaCubes {
		cubeIDs = append(cubeIDs, id)
	}
	mgr.mu.RUnlock()

	if len(blazeIDs) == 0 && len(ghastIDs) == 0 && len(fireballIDs) == 0 && len(cubeIDs) == 0 {
		return
	}

	if s.Difficulty() == DifficultyPeaceful {
		for _, id := range blazeIDs {
			s.despawnHostileEntityByID(id)
		}
		for _, id := range ghastIDs {
			s.despawnHostileEntityByID(id)
		}
		for _, id := range fireballIDs {
			s.despawnHostileEntityByID(id)
		}
		for _, id := range cubeIDs {
			s.despawnHostileEntityByID(id)
		}
		mgr.mu.Lock()
		clear(mgr.blazes)
		clear(mgr.ghasts)
		clear(mgr.fireballs)
		clear(mgr.magmaCubes)
		mgr.mu.Unlock()
		return
	}

	for _, id := range blazeIDs {
		s.tickSingleBlaze(id, rng)
	}
	for _, id := range ghastIDs {
		s.tickSingleGhast(id, rng)
	}
	for _, id := range fireballIDs {
		s.tickSingleFireballProjectile(id, rng)
	}
	for _, id := range cubeIDs {
		s.tickSingleMagmaCubeOrSlime(id, rng)
	}
}

func (s *Server) despawnHostileEntityByID(entityID int32) {
	if ent := s.entities.Get(entityID); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlayRemoveEntities,
			encodeRemoveEntitiesPacket(nil, []int32{entityID}))
	}
	s.entities.Remove(entityID)
}

func (s *Server) isBlazeTouchingWaterOrRain2612(dim string, x, y, z float64) bool {
	minBY := int(math.Floor(y))
	maxBY := int(math.Floor(y + BlazeHeight2612 - 0.01))
	for by := minBY; by <= maxBY; by++ {
		if s.IsEndermanInWaterOrRain(dim, x, float64(by)+0.1, z) {
			return true
		}
	}
	return false
}

func (s *Server) tickSingleBlaze(entityID int32, rng *rand.Rand) {
	ent := s.entities.Get(entityID)
	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	st, ok := mgr.blazes[entityID]
	if !ok || st == nil || ent == nil {
		delete(mgr.blazes, entityID)
		mgr.mu.Unlock()
		return
	}
	st.TickCounter++
	if st.AttackCooldown > 0 {
		st.AttackCooldown--
	}
	if st.WaterDamageTimer > 0 {
		st.WaterDamageTimer--
	}
	st.AttackTime-- // BlazeAttackGoal.tick: --this.attackTime
	if st.TickCounter%BlazeSmokeIntervalTicks == 0 {
		st.SmokeEmitted++
	}
	snap := *st
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)

	// 1. Water or rain contact (`isSensitiveToWater()` -> 1.0 HP every 10 ticks).
	if s.isBlazeTouchingWaterOrRain2612(dim, ent.X, ent.Y, ent.Z) && snap.WaterDamageTimer <= 0 {
		mgr.mu.Lock()
		if cur, ok := mgr.blazes[entityID]; ok && cur != nil {
			cur.WaterDamageTimer = BlazeWaterDamageIntervalTicks - 1
		}
		mgr.mu.Unlock()
		if s.applyDamageToMob(ent, BlazeWaterDamage, nil, 0, false, false) {
			s.OnBlazeKilled(entityID)
			return
		}
	}

	// 2. Acquire nearest survival/adventure target player within 48 blocks.
	target := snap.TargetPlayer
	if target == nil || target.IsDead() || world.NormalizeDimension(target.Dimension()) != dim ||
		target.Snapshot().GameMode == GameModeCreative || target.Snapshot().GameMode == GameModeSpectator {
		target = s.findNearestWitherTarget(dim, ent.X, ent.Y, ent.Z, BlazeAggroRange)
		mgr.mu.Lock()
		if cur, ok := mgr.blazes[entityID]; ok && cur != nil {
			cur.TargetPlayer = target
		}
		mgr.mu.Unlock()
	}

	hasTarget := target != nil && !target.IsDead()
	var tSnap PlayerSnapshot
	var targetEyeY float64
	if hasTarget {
		tSnap = target.Snapshot()
		targetEyeY = tSnap.Y + 1.62
	}

	// 3. Vertical hover (`Blaze.customServerAiStep` + `Blaze.aiStep`: 100-tick `allowedHeightOffset`, ascent `+0.3*(0.3-vy)`, slow fall `vy *= 0.6`).
	newVY, newAllowedOffset, newNextOffsetTick := StepBlazeVerticalHover2612(
		snap.VY,
		ent.OnGround,
		ent.Y,
		hasTarget,
		targetEyeY,
		snap.AllowedHeightOffset,
		snap.NextHeightOffsetChangeTick,
		rng,
	)
	mgr.mu.Lock()
	if cur, ok := mgr.blazes[entityID]; ok && cur != nil {
		cur.AllowedHeightOffset = newAllowedOffset
		cur.NextHeightOffsetChangeTick = newNextOffsetTick
		cur.VY = newVY
	}
	mgr.mu.Unlock()

	if !hasTarget {
		if snap.Charged {
			s.SetBlazeCharged(entityID, false)
		}
		mgr.mu.Lock()
		if cur, ok := mgr.blazes[entityID]; ok && cur != nil {
			cur.AttackStep = 0
			cur.LastSeen = 0
		}
		mgr.mu.Unlock()
		return
	}

	dx := tSnap.X - ent.X
	dyRaw := tSnap.Y - ent.Y
	dz := tSnap.Z - ent.Z
	d0 := dx*dx + dyRaw*dyRaw + dz*dz

	hasLOS := hasColliderLineOfSight2612(cache, ent.X, ent.Y+BlazeEyeHeight2612, ent.Z, tSnap.X, targetEyeY, tSnap.Z)
	newLastSeen := 0
	if !hasLOS {
		newLastSeen = snap.LastSeen + 1
	}
	mgr.mu.Lock()
	if cur, ok := mgr.blazes[entityID]; ok && cur != nil {
		cur.LastSeen = newLastSeen
	}
	mgr.mu.Unlock()

	var vx, vz float64
	newYaw := ent.Yaw

	// 4. `BlazeAttackGoal.tick()` (`blaze_2612.txt:482-691`):
	if d0 < BlazeMeleeDistSqThreshold2612 {
		// Branch A (`d0 < 4.0D` = 2.0 blocks): melee attack (20-tick cooldown) + move toward target; requires LOS!
		if !hasLOS {
			return
		}
		if snap.AttackTime <= 0 {
			s.AttackPlayerFromMob(entityID, MobTypeBlaze, ent.X, ent.Z, target, BlazeMeleeAttackDamage)
			mgr.mu.Lock()
			if cur, ok := mgr.blazes[entityID]; ok && cur != nil {
				cur.AttackTime = BlazeAttackCooldownTicks
			}
			mgr.mu.Unlock()
		}
		horizDist := math.Hypot(dx, dz)
		if horizDist > 1e-4 {
			step := BlazeFlySpeed
			if step > horizDist {
				step = horizDist
			}
			vx = (dx / horizDist) * step
			vz = (dz / horizDist) * step
			newYaw = yawToward(dx, dz)
		}
	} else if d0 < BlazeAggroRange*BlazeAggroRange && hasLOS {
		// Branch B (`d0 < followDist^2 && hasLineOfSight`): 4-step burst state machine!
		if snap.AttackTime <= 0 {
			nextStep := snap.AttackStep + 1
			var nextTime int
			if nextStep == 1 {
				nextTime = BlazeChargeWarmupTicks // 60
				s.SetBlazeCharged(entityID, true)
			} else if nextStep <= 4 {
				nextTime = BlazeBurstShotIntervalTicks // 6 (steps 2, 3, 4 all set attackTime = 6!)
			} else {
				nextTime = BlazePostBurstCooldownTicks // 100
				nextStep = 0
				s.SetBlazeCharged(entityID, false)
			}
			shotFired := 0
			if nextStep > 1 {
				dirX, dirY, dirZ, _ := ComputeBlazeFireballDirection2612(ent.X, ent.Y, ent.Z, tSnap.X, tSnap.Y, tSnap.Z, 1.8, rng)
				_, _ = s.SpawnBlazeSmallFireball(dim, entityID, ent.X, ent.Y+BlazeSmallFireballSpawnOffsetY2612, ent.Z, dirX, dirY, dirZ)
				shotFired = 1
			}
			mgr.mu.Lock()
			if cur, ok := mgr.blazes[entityID]; ok && cur != nil {
				cur.AttackStep = nextStep
				cur.AttackTime = nextTime
				cur.FireballsShot += shotFired
			}
			mgr.mu.Unlock()
		}
		if math.Hypot(dx, dz) > 1e-4 {
			newYaw = RotlerpDegrees2612(ent.Yaw, yawToward(dx, dz), 10.0)
		}
	} else if newLastSeen < BlazeLostSightChaseMaxTicks2612 {
		// Branch C (`!hasLOS` and `lastSeen < 5`): advance toward target to regain line of sight!
		horizDist := math.Hypot(dx, dz)
		if horizDist > 1e-4 {
			vx = (dx / horizDist) * BlazeFlySpeed
			vz = (dz / horizDist) * BlazeFlySpeed
			newYaw = yawToward(dx, dz)
		}
	}

	nextX := ent.X + vx
	nextY := ent.Y + newVY
	nextZ := ent.Z + vz
	onGround := false
	if cache != nil {
		belowY := int(math.Floor(nextY - 0.01))
		bx, bz := int(math.Floor(nextX)), int(math.Floor(nextZ))
		if belowY >= world.MinY && belowY < world.MinY+world.WorldHeight && !isPassableBlock(cache.GetBlock(bx, belowY, bz)) && nextY < float64(belowY+1) {
			nextY = float64(belowY + 1)
			newVY = 0
			onGround = true
			mgr.mu.Lock()
			if cur, ok := mgr.blazes[entityID]; ok && cur != nil {
				cur.VY = 0
			}
			mgr.mu.Unlock()
		}
	}
	s.entities.Update(entityID, func(e *world.Entity) {
		e.X = nextX
		e.Y = nextY
		e.Z = nextZ
		e.Yaw = newYaw
		e.HeadYaw = newYaw
		e.VelocityX = clampVelocityShort(vx)
		e.VelocityY = clampVelocityShort(newVY)
		e.VelocityZ = clampVelocityShort(vz)
		e.OnGround = onGround
	})
}
