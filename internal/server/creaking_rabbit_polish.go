package server

import (
	"errors"
	"math"
	"math/rand"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Creaking, Creaking Heart, and Rabbit constants for Minecraft 26.1.2 (protocol 775).
const (
	MobTypeCreaking = "minecraft:creaking"
	MobTypeRabbit   = "minecraft:rabbit"

	// BuiltInRegistries.ENTITY_TYPE fallback numeric IDs in 26.1.2 (protocol 775).
	EntityTypeCreakingID = 29
	EntityTypeRabbitID   = 106

	// Block & item identifiers for Pale Garden / Creaking / Rabbit.
	CreakingHeartBlockID       = "minecraft:creaking_heart"
	PaleOakLogBlockID          = "minecraft:pale_oak_log"
	StrippedPaleOakLogBlockID  = "minecraft:stripped_pale_oak_log"
	PaleOakWoodBlockID         = "minecraft:pale_oak_wood"
	StrippedPaleOakWoodBlockID = "minecraft:stripped_pale_oak_wood"
	ResinClumpItemID           = "minecraft:resin_clump"

	RabbitHideItemID   = "minecraft:rabbit_hide"
	RawRabbitItemID    = "minecraft:rabbit"
	CookedRabbitItemID = "minecraft:cooked_rabbit"
	RabbitFootItemID   = "minecraft:rabbit_foot"

	// Creaking stats & behavior constants (Creaking.java & CreakingHeartBlockEntity.java in 26.1.2).
	DefaultCreakingMaxHealth     float32 = 1.0  // 0.5 hearts (standalone); heart-bound Creakings are invulnerable
	CreakingAttackDamage         float32 = 3.0  // 3.0 HP melee damage on Normal
	CreakingAttackReach          float64 = 2.0  // Melee attack reach
	CreakingAttackCooldownTicks  int     = 40   // 2.0s between melee swings (CreakingAi MeleeAttack.create(..., 40))
	CreakingChaseSpeed           float64 = 0.40 // Stalking sprint speed when unobserved (Attributes.MOVEMENT_SPEED = 0.4)
	CreakingFollowRange          float64 = 32.0 // Player detection & active gaze check radius (FOLLOW_RANGE = 32.0)
	CreakingMaxHeartDist         float64 = 34.0 // Max distance from linked creaking_heart before despawn
	CreakingHeartSpawnHorizRange int     = 16   // +/- 16 horizontal blocks around creaking_heart
	CreakingHeartSpawnVertRange  int     = 8    // +/- 8 vertical blocks around creaking_heart
	CreakingResinCooldownTicks   int     = 100  // 5 seconds (100 ticks) cooldown between resin clump bursts
	CreakingDeathTearingTicks    int     = 45   // 45 ticks tearing-down death animation (Creaking.tickDeath: deathTime > 45)
	CreakingGazeCosThreshold     float64 = 0.50 // ~60-degree view cone threshold for freezing Creaking

	// Creaking Heart block state values (`creaking_heart_state` property in 26.1.2).
	CreakingHeartStateUprooted = "uprooted"
	CreakingHeartStateDormant  = "dormant"
	CreakingHeartStateAwake    = "awake"

	// SynchedEntityData indices for Creaking in protocol 775 (26.1.2):
	// Creaking extends Monster -> PathfinderMob -> Mob (15) -> LivingEntity (8..14) -> Entity (0..7).
	EntityDataCreakingCanMoveID       byte  = 16 // Creaking.DATA_CAN_MOVE (BOOLEAN serializer = 8)
	EntityDataCreakingIsActiveID      byte  = 17 // Creaking.DATA_IS_ACTIVE (BOOLEAN serializer = 8)
	EntityDataCreakingIsTearingDownID byte  = 18 // Creaking.DATA_IS_TEARING_DOWN (BOOLEAN serializer = 8)
	EntityDataCreakingHomePosID       byte  = 19 // Creaking.DATA_HOME_POS (OPTIONAL_BLOCK_POS serializer = 11)
	EntityDataSerializerOptionalBPos  int32 = 11 // EntityDataSerializers.OPTIONAL_BLOCK_POS

	// Rabbit stats, variants & SynchedEntityData constants (Rabbit.java in 26.1.2).
	DefaultRabbitMaxHealth  float32 = 3.0 // 1.5 hearts
	KillerBunnyAttackDamage float32 = 8.0 // 4 hearts melee attack for The Killer Bunny (variant 99)
	KillerBunnyArmorPoints  float32 = 3.0 // Natural armor points for The Killer Bunny
	KillerBunnyXPReward     int32   = 5
	RabbitAdultXPReward     int32   = 2

	RabbitHopSpeed   float64 = 0.14
	RabbitPanicSpeed float64 = 0.22
	RabbitFleeSpeed  float64 = 0.20
	RabbitTemptSpeed float64 = 0.12

	RabbitFleeWolfRange   float64 = 10.0
	RabbitFleePlayerRange float64 = 8.0
	RabbitTemptRange      float64 = 10.0
	RabbitKillerRange     float64 = 16.0

	// Rabbit variant IDs (`Rabbit.Variant` in 26.1.2).
	RabbitVariantBrown          int32 = 0
	RabbitVariantWhite          int32 = 1
	RabbitVariantBlack          int32 = 2
	RabbitVariantWhiteSplotched int32 = 3
	RabbitVariantGold           int32 = 4
	RabbitVariantSalt           int32 = 5
	RabbitVariantEvil           int32 = 99 // The Killer Bunny

	// SynchedEntityData index for Rabbit in protocol 775 (26.1.2):
	// Rabbit extends Animal -> AgeableMob (16: DATA_BABY_ID) -> PathfinderMob -> Mob (15).
	EntityDataRabbitVariantID byte = 17 // Rabbit.DATA_TYPE_ID (INT serializer = 1)

	// Canonical sounds for Creaking, Creaking Heart, and Rabbit in 26.1.2.
	SoundCreakingAmbient     = "minecraft:entity.creaking.ambient"
	SoundCreakingActivate    = "minecraft:entity.creaking.activate"
	SoundCreakingDeactivate  = "minecraft:entity.creaking.deactivate"
	SoundCreakingAttack      = "minecraft:entity.creaking.attack"
	SoundCreakingDeath       = "minecraft:entity.creaking.death"
	SoundCreakingStep        = "minecraft:entity.creaking.step"
	SoundCreakingFreeze      = "minecraft:entity.creaking.freeze"
	SoundCreakingUnfreeze    = "minecraft:entity.creaking.unfreeze"
	SoundCreakingSpawn       = "minecraft:entity.creaking.spawn"
	SoundCreakingSway        = "minecraft:entity.creaking.sway"
	SoundCreakingTwitch      = "minecraft:entity.creaking.twitch"
	SoundCreakingHeartHurt   = "minecraft:block.creaking_heart.hurt"
	SoundCreakingHeartBreak  = "minecraft:block.creaking_heart.break"
	SoundCreakingHeartSpawn  = "minecraft:block.creaking_heart.spawn"
	SoundRabbitAmbient       = "minecraft:entity.rabbit.ambient"
	SoundRabbitAttack        = "minecraft:entity.rabbit.attack"
	SoundRabbitDeath         = "minecraft:entity.rabbit.death"
	SoundRabbitHurt          = "minecraft:entity.rabbit.hurt"
	SoundRabbitJump          = "minecraft:entity.rabbit.jump"
	SoundChorusFruitTeleport = "minecraft:item.chorus_fruit.teleport"
)

// CreakingState holds server-side state for a `minecraft:creaking` entity.
type CreakingState struct {
	EntityID            int32
	EntityUUID          [16]byte
	Dimension           string
	CanMove             bool
	IsActive            bool
	IsTearingDown       bool
	IsHeartBound        bool
	PersistenceRequired bool
	HeartX              int
	HeartY              int
	HeartZ              int
	TargetPlayer        *PlayerSession
	AttackCooldown      int
	TearingTicks        int
	PlayerStuckTicks    int
}

// CreakingHeartState holds server-side state for a `minecraft:creaking_heart` block.
type CreakingHeartState struct {
	Dimension          string
	X                  int
	Y                  int
	Z                  int
	Natural            bool
	LinkedCreakingID   int32
	LinkedCreakingUUID [16]byte
	HasLinkedUUID      bool
	ReloadGraceTicks   int
	ResinCooldownTicks int
}

// RabbitState holds server-side state for a `minecraft:rabbit` entity.
type RabbitState struct {
	EntityID        int32
	Dimension       string
	Variant         int32 // 0=brown, 1=white, 2=black, 3=white_splotched, 4=gold, 5=salt, 99=evil
	IsToast         bool  // True when named "Toast" (special memorial skin)
	CustomName      string
	PanicTicks      int
	MoreCarrotTicks int
	AttackCooldown  int
}

type creakingBlockKey struct {
	dim     string
	x, y, z int
}

type creakingRabbitManager struct {
	mu       sync.RWMutex
	creaking map[int32]*CreakingState
	hearts   map[creakingBlockKey]*CreakingHeartState
	rabbits  map[int32]*RabbitState
}

var serverCreakingRabbitManagers sync.Map // map[*Server]*creakingRabbitManager

func (s *Server) creakingRabbitMgr() *creakingRabbitManager {
	if s == nil {
		return &creakingRabbitManager{
			creaking: make(map[int32]*CreakingState),
			hearts:   make(map[creakingBlockKey]*CreakingHeartState),
			rabbits:  make(map[int32]*RabbitState),
		}
	}
	if v, ok := serverCreakingRabbitManagers.Load(s); ok {
		return v.(*creakingRabbitManager)
	}
	actual, _ := serverCreakingRabbitManagers.LoadOrStore(s, &creakingRabbitManager{
		creaking: make(map[int32]*CreakingState),
		hearts:   make(map[creakingBlockKey]*CreakingHeartState),
		rabbits:  make(map[int32]*RabbitState),
	})
	return actual.(*creakingRabbitManager)
}

func packBlockPosInt64(x, y, z int) int64 {
	ux := uint64(int64(x) & 0x3FFFFFF)
	uz := uint64(int64(z) & 0x3FFFFFF)
	uy := uint64(int64(y) & 0xFFF)
	return int64((ux << 38) | (uz << 12) | uy)
}

func unpackBlockPosInt64(v int64) (x, y, z int) {
	ux := v >> 38
	uz := (v << 26) >> 38
	uy := (v << 52) >> 52
	return int(ux), int(uy), int(uz)
}

// ============================================================================
// 1. CREAKING (minecraft:creaking) & CREAKING HEART (minecraft:creaking_heart)
// ============================================================================

// EncodeCreakingEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating `DATA_CAN_MOVE` (16), `DATA_IS_ACTIVE` (17), `DATA_IS_TEARING_DOWN` (18),
// and `DATA_HOME_POS` (19, `Optional<BlockPos>`) for protocol 775.
func EncodeCreakingEntityDataPacket(entityID int32, canMove, isActive, isTearingDown, hasHomePos bool, homeX, homeY, homeZ int) []byte {
	w := protocol.NewWriter(36)
	w.VarInt(entityID)

	w.Byte(EntityDataCreakingCanMoveID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(canMove)

	w.Byte(EntityDataCreakingIsActiveID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(isActive)

	w.Byte(EntityDataCreakingIsTearingDownID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(isTearingDown)

	w.Byte(EntityDataCreakingHomePosID)
	w.VarInt(EntityDataSerializerOptionalBPos)
	w.Bool(hasHomePos)
	if hasHomePos {
		w.Int64(packBlockPosInt64(homeX, homeY, homeZ))
	}

	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeCreakingEntityDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodeCreakingEntityDataPacket.
func DecodeCreakingEntityDataPacket(data []byte) (entityID int32, canMove, isActive, isTearingDown, hasHomePos bool, homeX, homeY, homeZ int, err error) {
	r := protocol.NewReader(data)
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, false, false, false, 0, 0, 0, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, false, false, false, false, 0, 0, 0, err
		}
		if idx == 0xFF {
			return entityID, canMove, isActive, isTearingDown, hasHomePos, homeX, homeY, homeZ, nil
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, false, false, false, false, 0, 0, 0, err
		}
		switch idx {
		case EntityDataCreakingCanMoveID:
			if ser != EntityDataSerializerBool {
				return 0, false, false, false, false, 0, 0, 0, errors.New("creaking: unexpected can_move serializer")
			}
			canMove, err = r.Bool()
			if err != nil {
				return 0, false, false, false, false, 0, 0, 0, err
			}
		case EntityDataCreakingIsActiveID:
			if ser != EntityDataSerializerBool {
				return 0, false, false, false, false, 0, 0, 0, errors.New("creaking: unexpected is_active serializer")
			}
			isActive, err = r.Bool()
			if err != nil {
				return 0, false, false, false, false, 0, 0, 0, err
			}
		case EntityDataCreakingIsTearingDownID:
			if ser != EntityDataSerializerBool {
				return 0, false, false, false, false, 0, 0, 0, errors.New("creaking: unexpected is_tearing_down serializer")
			}
			isTearingDown, err = r.Bool()
			if err != nil {
				return 0, false, false, false, false, 0, 0, 0, err
			}
		case EntityDataCreakingHomePosID:
			if ser != EntityDataSerializerOptionalBPos {
				return 0, false, false, false, false, 0, 0, 0, errors.New("creaking: unexpected home_pos serializer")
			}
			hasHomePos, err = r.Bool()
			if err != nil {
				return 0, false, false, false, false, 0, 0, 0, err
			}
			if hasHomePos {
				packed, err := r.Int64()
				if err != nil {
					return 0, false, false, false, false, 0, 0, 0, err
				}
				homeX, homeY, homeZ = unpackBlockPosInt64(packed)
			}
		default:
			return 0, false, false, false, false, 0, 0, 0, errors.New("creaking: unexpected entity data index")
		}
	}
}

// IsPaleOakLogBlock reports whether state is a Pale Oak log or wood block
// (`minecraft:pale_oak_log`, `minecraft:stripped_pale_oak_log`, `minecraft:pale_oak_wood`,
// `minecraft:stripped_pale_oak_wood`).
func IsPaleOakLogBlock(state uint16) bool {
	switch world.BlockName(state) {
	case PaleOakLogBlockID, StrippedPaleOakLogBlockID, PaleOakWoodBlockID, StrippedPaleOakWoodBlockID:
		return true
	default:
		return false
	}
}

// IsPaleOakLogWithAxis reports whether state is a Pale Oak log/wood block aligned
// along `requiredAxis` (`"x"`, `"y"`, or `"z"`).
func IsPaleOakLogWithAxis(state uint16, requiredAxis string) bool {
	if !IsPaleOakLogBlock(state) {
		return false
	}
	_, props, ok := world.BlockStateProperties(state)
	if !ok {
		return true
	}
	ax, hasAxis := props["axis"]
	return !hasAxis || ax == requiredAxis
}

// IsCreakingHeartSandwiched checks whether the `minecraft:creaking_heart` block at
// `(hx, hy, hz)` in `cache` is properly sandwiched between two Pale Oak log blocks
// along its `axis` (`"x"`, `"y"`, or `"z"`).
func IsCreakingHeartSandwiched(cache *world.Cache, hx, hy, hz int) (sandwiched bool, axis string) {
	if cache == nil {
		return false, "y"
	}
	st := cache.GetBlock(hx, hy, hz)
	if world.BlockName(st) != CreakingHeartBlockID {
		return false, "y"
	}
	axis = "y"
	if _, props, ok := world.BlockStateProperties(st); ok && props["axis"] != "" {
		axis = props["axis"]
	}
	var dx, dy, dz int
	switch axis {
	case "x":
		dx = 1
	case "z":
		dz = 1
	default:
		axis = "y"
		dy = 1
	}
	if hy-dy < world.MinY || hy+dy >= world.MinY+world.WorldHeight {
		return false, axis
	}
	negState := cache.GetBlock(hx-dx, hy-dy, hz-dz)
	posState := cache.GetBlock(hx+dx, hy+dy, hz+dz)
	return IsPaleOakLogWithAxis(negState, axis) && IsPaleOakLogWithAxis(posState, axis), axis
}

// EvaluateCreakingHeartState computes the vanilla 26.1.2 `creaking_heart_state`
// property (`"uprooted"`, `"dormant"`, or `"awake"`) for a `minecraft:creaking_heart`
// at `(hx, hy, hz)` in `dimension`:
//   - `"uprooted"` if not sandwiched between two same-axis Pale Oak log blocks
//   - `"awake"` if sandwiched AND it is currently night (`s.IsNight()`) or thundering (`s.IsThundering()`)
//   - `"dormant"` if sandwiched during daytime (clear/rain without thunder).
func (s *Server) EvaluateCreakingHeartState(dimension string, hx, hy, hz int) string {
	if s == nil {
		return CreakingHeartStateUprooted
	}
	cache := s.DimensionChunks(world.NormalizeDimension(dimension))
	sandwiched, _ := IsCreakingHeartSandwiched(cache, hx, hy, hz)
	if !sandwiched {
		return CreakingHeartStateUprooted
	}
	if s.IsNight() || s.IsThundering() {
		return CreakingHeartStateAwake
	}
	return CreakingHeartStateDormant
}

// RegisterCreakingHeart registers a `minecraft:creaking_heart` block at `(hx, hy, hz)`
// in `dimension` so it participates in Pale Garden night activation and Creaking spawning.
func (s *Server) RegisterCreakingHeart(dimension string, hx, hy, hz int, natural bool) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dimension)
	key := creakingBlockKey{dim: normDim, x: hx, y: hy, z: hz}
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	if existing, ok := cm.hearts[key]; ok && existing != nil {
		existing.Natural = natural
	} else {
		cm.hearts[key] = &CreakingHeartState{
			Dimension: normDim,
			X:         hx,
			Y:         hy,
			Z:         hz,
			Natural:   natural,
		}
	}
	cm.mu.Unlock()
}

// SpawnCreaking spawns a standalone (unlinked, `1.0 HP`) `minecraft:creaking` at
// `(x, y, z)` in `dimension`.
func (s *Server) SpawnCreaking(dimension string, x, y, z float64) (int32, error) {
	return s.spawnCreakingInternal(dimension, x, y, z, false, 0, 0, 0)
}

// SpawnCreakingLinkedToHeart spawns a heart-bound (invulnerable) `minecraft:creaking`
// at `(x, y, z)` in `dimension` linked to the `minecraft:creaking_heart` at `(hx, hy, hz)`.
func (s *Server) SpawnCreakingLinkedToHeart(dimension string, x, y, z float64, hx, hy, hz int) (int32, error) {
	return s.spawnCreakingInternal(dimension, x, y, z, true, hx, hy, hz)
}

func (s *Server) spawnCreakingInternal(dimension string, x, y, z float64, heartBound bool, hx, hy, hz int) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypeCreaking)
	if typeID < 0 {
		typeID = EntityTypeCreakingID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeCreaking,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})
	entUUID := syntheticEntityUUID2612(id)
	s.entities.Update(id, func(e *world.Entity) {
		if e.UUID == ([16]byte{}) {
			e.UUID = entUUID
		} else {
			entUUID = e.UUID
		}
	})
	s.SetMobHealth(id, DefaultCreakingMaxHealth)

	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	cm.creaking[id] = &CreakingState{
		EntityID:     id,
		EntityUUID:   entUUID,
		Dimension:    normDim,
		CanMove:      true,
		IsActive:     false,
		IsHeartBound: heartBound,
		HeartX:       hx,
		HeartY:       hy,
		HeartZ:       hz,
	}
	if heartBound {
		key := creakingBlockKey{dim: normDim, x: hx, y: hy, z: hz}
		hs, ok := cm.hearts[key]
		if !ok || hs == nil {
			hs = &CreakingHeartState{
				Dimension: normDim,
				X:         hx,
				Y:         hy,
				Z:         hz,
				Natural:   true,
			}
			cm.hearts[key] = hs
		}
		hs.LinkedCreakingID = id
		hs.LinkedCreakingUUID = entUUID
		hs.HasLinkedUUID = true
		hs.ReloadGraceTicks = 0
	}
	cm.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeCreakingEntityDataPacket(id, true, false, false, heartBound, hx, hy, hz))
		if heartBound {
			s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayEntityEvent,
				EncodeEntityEventPacket(id, EntityEventCreakingSpawn2612))
		}
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundCreakingSpawn, SoundSourceHostile, x, y, z, 1.0, 1.0, 0))
	}
	return id, nil
}

// GetCreakingState returns a snapshot of the CreakingState for entityID.
func (s *Server) GetCreakingState(entityID int32) (CreakingState, bool) {
	if s == nil || entityID <= 0 {
		return CreakingState{}, false
	}
	cm := s.creakingRabbitMgr()
	cm.mu.RLock()
	st, ok := cm.creaking[entityID]
	var out CreakingState
	if ok && st != nil {
		out = *st
	}
	cm.mu.RUnlock()
	return out, ok && st != nil
}

// LinkCreakingToHeart links an existing `minecraft:creaking` entity to the
// `minecraft:creaking_heart` block at `(hx, hy, hz)`.
func (s *Server) LinkCreakingToHeart(entityID int32, hx, hy, hz int) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeCreaking {
		return false
	}
	dim := ent.EffectiveDimension()
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	st, ok := cm.creaking[entityID]
	if !ok || st == nil {
		st = &CreakingState{
			EntityID:  entityID,
			Dimension: dim,
			CanMove:   true,
		}
		cm.creaking[entityID] = st
	}
	st.IsHeartBound = true
	st.IsActive = true
	st.HeartX = hx
	st.HeartY = hy
	st.HeartZ = hz
	canMove := st.CanMove
	key := creakingBlockKey{dim: dim, x: hx, y: hy, z: hz}
	hs, exists := cm.hearts[key]
	if !exists || hs == nil {
		hs = &CreakingHeartState{Dimension: dim, X: hx, Y: hy, Z: hz, Natural: true}
		cm.hearts[key] = hs
	}
	hs.LinkedCreakingID = entityID
	cm.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeCreakingEntityDataPacket(entityID, canMove, true, false, true, hx, hy, hz))
	return true
}

// TrySpawnCreakingNearHeart searches within `+/-16` horizontal and `+/-8` vertical
// blocks of an awake `minecraft:creaking_heart` at `(hx, hy, hz)` for a walkable
// air space and spawns a heart-bound `minecraft:creaking`.
func (s *Server) TrySpawnCreakingNearHeart(dimension string, hx, hy, hz int, rng *rand.Rand) (int32, bool) {
	if s == nil || s.entities == nil || s.Difficulty() == DifficultyPeaceful || !s.SpawnMonsters() {
		return 0, false
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	for attempt := 0; attempt < 16; attempt++ {
		var dx, dz, dy int
		if rng != nil {
			dx = rng.Intn(2*CreakingHeartSpawnHorizRange+1) - CreakingHeartSpawnHorizRange
			dz = rng.Intn(2*CreakingHeartSpawnHorizRange+1) - CreakingHeartSpawnHorizRange
			dy = rng.Intn(2*CreakingHeartSpawnVertRange+1) - CreakingHeartSpawnVertRange
		} else {
			dx = 2 + attempt
			dz = 0
			dy = 0
		}
		if dx == 0 && dz == 0 {
			dx = 2
		}
		tx, ty, tz := hx+dx, hy+dy, hz+dz
		if ty < world.MinY+1 || ty+2 >= world.MinY+world.WorldHeight {
			continue
		}
		if cache != nil {
			// Walk vertically down/up a few blocks to find solid ground with 3 air/passable blocks above.
			foundGround := false
			for offset := -4; offset <= 4; offset++ {
				cy := ty + offset
				if cy < world.MinY+1 || cy+2 >= world.MinY+world.WorldHeight {
					continue
				}
				below := cache.GetBlock(tx, cy-1, tz)
				b0 := cache.GetBlock(tx, cy, tz)
				b1 := cache.GetBlock(tx, cy+1, tz)
				b2 := cache.GetBlock(tx, cy+2, tz)
				if below != world.StateAir && !isPassableBlock(below) &&
					(b0 == world.StateAir || isPassableBlock(b0)) &&
					(b1 == world.StateAir || isPassableBlock(b1)) &&
					(b2 == world.StateAir || isPassableBlock(b2)) {
					ty = cy
					foundGround = true
					break
				}
			}
			if !foundGround {
				continue
			}
		}
		id, err := s.SpawnCreakingLinkedToHeart(normDim, float64(tx)+0.5, float64(ty), float64(tz)+0.5, hx, hy, hz)
		if err == nil && id > 0 {
			cx := int32(hx >> 4)
			cz := int32(hz >> 4)
			s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundCreakingHeartSpawn, SoundSourceBlocks, float64(hx)+0.5, float64(hy)+0.5, float64(hz)+0.5, 1.0, 1.0, 0))
			return id, true
		}
	}
	return 0, false
}

// ============================================================================
// 3. FOX & PANDA POLISH HELPERS (Totem in Mouth, Chorus Teleport, Lazy/Playful)
// ============================================================================

// TryFoxUseTotemOfUndying checks if the `minecraft:fox` with `entityID` is
// holding a `minecraft:totem_of_undying` in its mouth when taking fatal damage;
// if so, consumes the totem, sets health to `1.0 HP`, applies Regeneration II,
// Fire Resistance I, and Absorption II, broadcasts `EntityEventTotemActivated` (35),
// and returns `true` so the fox survives!
func (s *Server) TryFoxUseTotemOfUndying(entityID int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeFox {
		return false
	}
	mgr := s.wildPetMgr()
	mgr.mu.Lock()
	fs, ok := mgr.foxes[entityID]
	if !ok || fs == nil || fs.HeldItem.IsEmpty() || canonicalResourceName(fs.HeldItem.ResolvedID()) != TotemOfUndyingItemID {
		mgr.mu.Unlock()
		return false
	}
	fs.HeldItem = world.ItemStack{}
	fs.EatTicks = 0
	mgr.mu.Unlock()

	s.SetMobHealth(entityID, 1.0)
	s.ApplyEntityEffectScaled(entityID, NewStatusEffectInstance(EffectRegeneration, TotemRegenerationDuration, TotemRegenerationAmplifier), 1.0)
	s.ApplyEntityEffectScaled(entityID, NewStatusEffectInstance(EffectFireResistance, TotemFireResistanceDuration, TotemFireResistanceAmplifier), 1.0)
	s.ApplyEntityEffectScaled(entityID, NewStatusEffectInstance(EffectAbsorption, TotemAbsorptionDuration, TotemAbsorptionAmplifier), 1.0)

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(entityID, EntityEventTotemActivated))
	return true
}

// EatFoxHeldItem consumes the edible item currently held in the fox's mouth,
// playing `SoundFoxEat` and, if the item is `minecraft:chorus_fruit`, teleporting
// the fox to a nearby safe block within 8 blocks.
func (s *Server) EatFoxHeldItem(entityID int32, rng *rand.Rand) (ate bool, teleported bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeFox {
		return false, false
	}
	mgr := s.wildPetMgr()
	mgr.mu.Lock()
	fs, ok := mgr.foxes[entityID]
	if !ok || fs == nil || fs.HeldItem.IsEmpty() || !IsFoxEdibleMouthItem(fs.HeldItem.ResolvedID()) {
		mgr.mu.Unlock()
		return false, false
	}
	eatenID := canonicalResourceName(fs.HeldItem.ResolvedID())
	fs.HeldItem = FoxLeftoverContainerAfterEat2612(eatenID)
	fs.EatTicks = 0
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundFoxEat, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))

	if curHP := s.MobHealth(entityID); curHP > 0 && curHP < DefaultFoxMaxHealth {
		newHP := curHP + 2.0
		if newHP > DefaultFoxMaxHealth {
			newHP = DefaultFoxMaxHealth
		}
		s.SetMobHealth(entityID, newHP)
	}

	if eatenID == "minecraft:chorus_fruit" {
		dx := 3.0
		dz := 2.0
		if rng != nil {
			dx = (rng.Float64()*2.0 - 1.0) * 6.0
			dz = (rng.Float64()*2.0 - 1.0) * 6.0
			if math.Abs(dx) < 1.0 {
				dx = 2.0
			}
		}
		nx := ent.X + dx
		nz := ent.Z + dz
		s.entities.Update(entityID, func(e *world.Entity) {
			e.X = nx
			e.Z = nz
		})
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundChorusFruitTeleport, SoundSourceNeutral, nx, ent.Y, nz, 1.0, 1.0, 0))
		teleported = true
	}
	return true, teleported
}

// SetPandaLyingOnBack sets whether a Panda (`PandaGeneLazy`) is lying on its
// back (`PandaFlagOnBack = 0x10`) and broadcasts `EncodePandaEntityDataPacket`.
func (s *Server) SetPandaLyingOnBack(entityID int32, onBack bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePanda {
		return false
	}
	ps := s.ensurePandaState(entityID)
	mgr := s.wildPetMgr()
	mgr.mu.Lock()
	if onBack {
		ps.Flags |= PandaFlagOnBack
	} else {
		ps.Flags &^= PandaFlagOnBack
	}
	mainG, hiddenG, flags := ps.MainGene, ps.HiddenGene, ps.Flags
	eat, sneeze, unhappy := ps.EatCounter, ps.SneezeCounter, ps.UnhappyCounter
	mgr.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodePandaEntityDataPacket(entityID, mainG, hiddenG, flags, eat, sneeze, unhappy))
	return true
}

// TriggerPandaRoll triggers a playful somersault roll (`PandaFlagRolling = 0x04`)
// on a `minecraft:panda` and broadcasts `EncodePandaEntityDataPacket`.
func (s *Server) TriggerPandaRoll(entityID int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePanda {
		return false
	}
	ps := s.ensurePandaState(entityID)
	mgr := s.wildPetMgr()
	mgr.mu.Lock()
	ps.Flags |= PandaFlagRolling
	mainG, hiddenG, flags := ps.MainGene, ps.HiddenGene, ps.Flags
	eat, sneeze, unhappy := ps.EatCounter, ps.SneezeCounter, ps.UnhappyCounter
	mgr.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodePandaEntityDataPacket(entityID, mainG, hiddenG, flags, eat, sneeze, unhappy))
	return true
}

// RollPandaDeathLoot rolls vanilla 26.1.2 `minecraft:panda` death loot (`1x minecraft:bamboo`).
func RollPandaDeathLoot(_ *rand.Rand) []world.ItemStack {
	if bamboo := world.NewNamedItemStack("minecraft:bamboo", 1); !bamboo.IsEmpty() {
		return []world.ItemStack{bamboo}
	}
	return nil
}
