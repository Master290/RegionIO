package server

import (
	"errors"
	"math"
	"math/rand"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- 1. Bat (`minecraft:bat`, Entity ID 10), Nautilus (`minecraft:nautilus`, Entity ID 88),
//        and Zombie Nautilus (`minecraft:zombie_nautilus`, Entity ID 152) Constants ---

const (
	// MobTypeBat is the canonical 26.1.2 entity identifier for Bat (`minecraft:bat`).
	MobTypeBat = "minecraft:bat"
	// EntityTypeBatID is the protocol 775 numeric entity type ID for `minecraft:bat`.
	EntityTypeBatID int = 10
	// DefaultBatMaxHealth is the vanilla 26.1.2 max health for a Bat (6.0 HP = 3 hearts).
	DefaultBatMaxHealth float32 = 6.0

	// EntityDataBatFlagsID is `Bat.DATA_ID_FLAGS` at SynchedEntityData index 16 (`BYTE` serializer 0).
	EntityDataBatFlagsID byte = 16
	// BatFlagResting is bit 0x01 (`FLAG_RESTING = 1`) in `Bat.DATA_ID_FLAGS`.
	BatFlagResting byte = 0x01

	// BatWakePlayerHorizontalDist is the horizontal distance (4.0 blocks) within which
	// a nearby non-spectator player wakes a resting Bat.
	BatWakePlayerHorizontalDist = 4.0
	// BatFlightSpeed is the horizontal flight speed per tick for an active Bat.
	BatFlightSpeed = 0.10
	// BatVerticalFlightDamping is the vertical flight damping factor (`0.6` in `Bat.customServerAiStep`).
	BatVerticalFlightDamping = 0.6

	SoundBatAmbient = "minecraft:entity.bat.ambient"
	SoundBatHurt    = "minecraft:entity.bat.hurt"
	SoundBatDeath   = "minecraft:entity.bat.death"
	SoundBatTakeoff = "minecraft:entity.bat.takeoff"

	// MobTypeNautilus is the canonical 26.1.2 entity identifier for Nautilus (`minecraft:nautilus`).
	MobTypeNautilus = "minecraft:nautilus"
	// EntityTypeNautilusID is the protocol 775 numeric entity type ID for `minecraft:nautilus`.
	EntityTypeNautilusID int = 88
	// DefaultNautilusMaxHealth is the vanilla 26.1.2 max health for a Nautilus (15.0 HP = 7.5 hearts).
	DefaultNautilusMaxHealth float32 = 15.0

	// MobTypeZombieNautilus is the canonical 26.1.2 entity identifier for Zombie Nautilus (`minecraft:zombie_nautilus`).
	MobTypeZombieNautilus = "minecraft:zombie_nautilus"
	// EntityTypeZombieNautilusID is the protocol 775 numeric entity type ID for `minecraft:zombie_nautilus`.
	EntityTypeZombieNautilusID int = 152
	// DefaultZombieNautilusMaxHealth is the vanilla 26.1.2 max health for a Zombie Nautilus (15.0 HP = 7.5 hearts).
	DefaultZombieNautilusMaxHealth float32 = 15.0

	// Nautilus movement, attack, air supply, dash, and rider effect constants (from `AbstractNautilus` & `Nautilus` in 26.1.2.jar).
	NautilusSwimSpeed                  = 1.0
	ZombieNautilusSwimSpeed            = 1.1
	NautilusAttackDamage       float32 = 3.0
	NautilusKnockbackResist            = 0.3
	NautilusTotalAirSupplyTick         = 300 // 15s out of water before dry-out damage
	NautilusDryOutDamage       float32 = 2.0
	NautilusDashCooldownTicks          = 40
	NautilusDashMinDuration            = 5
	NautilusDashWaterMomentum          = 1.2
	NautilusDashLandMomentum           = 0.5
	NautilusTameSuccessChance          = 3 // 1/3 chance (`random.nextInt(3) == 0`)

	BreathOfTheNautilusDurationTicks int32 = 60
	BreathOfTheNautilusRefreshTicks        = 40

	// SynchedEntityData indices and serializers for AbstractNautilus & ZombieNautilus (protocol 775).
	EntityDataTamableOwnerID              byte  = 19 // TamableAnimal.DATA_OWNERUUID_ID (OPTIONAL_LIVING_ENTITY_REFERENCE serializer = 13)
	EntityDataSerializerOptionalUUID      int32 = 13
	EntityDataNautilusDashID              byte  = 20 // AbstractNautilus.DASH (BOOLEAN serializer = 8)
	EntityDataZombieNautilusVariantID     byte  = 21 // ZombieNautilus.DATA_VARIANT_ID (ZOMBIE_NAUTILUS_VARIANT serializer = 32)
	EntityDataSerializerZombieNautilusVar int32 = 32
	ZombieNautilusVariantTemperate        int32 = 0 // ZombieNautilusVariants.TEMPERATE
	ZombieNautilusVariantWarm             int32 = 1 // ZombieNautilusVariants.WARM

	SoundNautilusAmbient       = "minecraft:entity.nautilus.ambient"
	SoundNautilusHurt          = "minecraft:entity.nautilus.hurt"
	SoundNautilusDeath         = "minecraft:entity.nautilus.death"
	SoundNautilusDash          = "minecraft:entity.nautilus.dash"
	SoundNautilusEat           = "minecraft:entity.nautilus.eat"
	SoundZombieNautilusAmbient = "minecraft:entity.zombie_nautilus.ambient"
	SoundZombieNautilusHurt    = "minecraft:entity.zombie_nautilus.hurt"
	SoundZombieNautilusDeath   = "minecraft:entity.zombie_nautilus.death"

	// Snow Golem (`minecraft:snow_golem`) 26.1.2 SynchedEntityData & combat constants.
	EntityDataSnowGolemPumpkinID byte    = 16   // SnowGolem.DATA_PUMPKIN_ID (BYTE serializer = 0)
	SnowGolemPumpkinFlag         byte    = 0x10 // SnowGolem.PUMPKIN_FLAG = 16
	SnowGolemShootCooldownTicks  int     = 20   // RangedAttackGoal(this, 1.25, 20, 10.0F)
	SnowGolemShootRange          float64 = 10.0
	SnowGolemWanderSpeed         float64 = 0.20
	SnowGolemMeltDamage          float32 = 1.0
	SnowballBlazeDamage          float32 = 3.0 // Snowball.onHitEntity deals 3 damage to Blaze, 0 to other mobs

	SoundSnowGolemAmbient = "minecraft:entity.snow_golem.ambient"
	SoundSnowGolemHurt    = "minecraft:entity.snow_golem.hurt"
	SoundSnowGolemDeath   = "minecraft:entity.snow_golem.death"
	SoundSnowGolemShoot   = "minecraft:entity.snow_golem.shoot"
	SoundSnowGolemShear   = "minecraft:entity.snow_golem.shear"

	// Copper Golem (`minecraft:copper_golem`) 26.1.2 SynchedEntityData & weathering constants.
	EntityDataCopperGolemWeatherStateID       byte  = 16 // CopperGolem.DATA_WEATHER_STATE (serializer 38)
	EntityDataCopperGolemStateID              byte  = 17 // CopperGolem.COPPER_GOLEM_STATE (serializer 37)
	EntityDataSerializerCopperGolemState      int32 = 37
	EntityDataSerializerWeatheringCopperState int32 = 38

	CopperGolemBehaviorStateIdle           int32 = 0 // CopperGolemState.IDLE
	CopperGolemBehaviorStateGettingItem    int32 = 1 // CopperGolemState.GETTING_ITEM
	CopperGolemBehaviorStateGettingNoItem  int32 = 2 // CopperGolemState.GETTING_NO_ITEM
	CopperGolemBehaviorStateDroppingItem   int32 = 3 // CopperGolemState.DROPPING_ITEM
	CopperGolemBehaviorStateDroppingNoItem int32 = 4 // CopperGolemState.DROPPING_NO_ITEM

	CopperGolemWeatheringTickFrom int     = 504000
	CopperGolemWeatheringTickTo   int     = 552000
	CopperGolemTurnToStatueChance float32 = 0.0058

	SoundCopperGolemSpawn        = "minecraft:entity.copper_golem.spawn"
	SoundCopperGolemShear        = "minecraft:entity.copper_golem.shear"
	SoundCopperGolemBecomeStatue = "minecraft:entity.copper_golem.become_statue"
	SoundCopperGolemHurt         = "minecraft:entity.copper_golem.hurt"
	SoundCopperGolemDeath        = "minecraft:entity.copper_golem.death"
	SoundAxeScrape               = "minecraft:item.axe.scrape"
	SoundAxeWaxOff               = "minecraft:item.axe.wax_off"
	SoundHoneycombWaxOn          = "minecraft:item.honeycomb.wax_on"
)

// BatState tracks per-entity resting state and target flight waypoint for a `minecraft:bat`.
type BatState struct {
	EntityID  int32
	Dimension string
	Resting   bool
	TargetX   float64
	TargetY   float64
	TargetZ   float64
	HasTarget bool
}

// NautilusState tracks per-entity taming, saddle, body armor, dash, air supply,
// breeding, and variant state for `minecraft:nautilus` and `minecraft:zombie_nautilus`.
type NautilusState struct {
	EntityID     int32
	TypeName     string
	Dimension    string
	Baby         bool
	Tamed        bool
	OwnerUUID    [16]byte
	HasOwner     bool
	Saddled      bool
	BodyArmor    world.ItemStack
	Dashing      bool
	DashCooldown int
	DashDuration int
	AirSupply    int
	VariantID    int32 // 0 = temperate, 1 = warm (used by ZombieNautilus)
	RiderUUID    [16]byte
	HasRider     bool
	RiderTicks   int
	InLoveTicks  int
	BreedCD      int
}

// SnowGolemRuntimeState tracks pumpkin presence and snowball attack cooldown for a `minecraft:snow_golem`.
type SnowGolemRuntimeState struct {
	EntityID      int32
	Dimension     string
	HasPumpkin    bool
	ShootCooldown int
}

// CopperGolemExtraState tracks 26.1.2 behavior state (`IDLE`, `GETTING_ITEM`, etc.),
// held item, antenna item (shearable poppy), and last lightning bolt UUID for `minecraft:copper_golem`.
type CopperGolemExtraState struct {
	BehaviorState     int32
	MainHandItem      world.ItemStack
	AntennaItem       world.ItemStack
	LastLightningUUID [16]byte
	HasLightningUUID  bool
}

type batNautilusGolemTracker struct {
	mu          sync.RWMutex
	bats        map[int32]*BatState
	nautiluses  map[int32]*NautilusState
	snowGolems  map[int32]*SnowGolemRuntimeState
	copperExtra map[int32]*CopperGolemExtraState
}

func (s *Server) batNautilusTracker() *batNautilusGolemTracker {
	if s == nil {
		return &batNautilusGolemTracker{
			bats:        make(map[int32]*BatState),
			nautiluses:  make(map[int32]*NautilusState),
			snowGolems:  make(map[int32]*SnowGolemRuntimeState),
			copperExtra: make(map[int32]*CopperGolemExtraState),
		}
	}
	return loadOrInitCore(&s.mobManagers.batNautilus, func() *batNautilusGolemTracker {
		return &batNautilusGolemTracker{
			bats:        make(map[int32]*BatState),
			nautiluses:  make(map[int32]*NautilusState),
			snowGolems:  make(map[int32]*SnowGolemRuntimeState),
			copperExtra: make(map[int32]*CopperGolemExtraState),
		}
	})
}

// --- 2. Bat (`minecraft:bat`) Implementation ---

// EncodeBatFlagsDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// payload setting `Bat.DATA_ID_FLAGS` (index 16, BYTE serializer 0: bit 0x01 = resting).
func EncodeBatFlagsDataPacket(entityID int32, resting bool) []byte {
	var flags byte
	if resting {
		flags |= BatFlagResting
	}
	w := protocol.NewWriter(8)
	w.VarInt(entityID)
	w.Byte(EntityDataBatFlagsID)
	w.VarInt(EntityDataSerializerByte)
	w.Byte(flags)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeBatFlagsDataPacket decodes a ClientboundSetEntityDataPacket payload
// produced by EncodeBatFlagsDataPacket.
func DecodeBatFlagsDataPacket(r *protocol.Reader) (entityID int32, resting bool, err error) {
	if r == nil {
		return 0, false, errors.New("nil reader")
	}
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, err
	}
	idx, err := r.ReadByte()
	if err != nil {
		return 0, false, err
	}
	if idx != EntityDataBatFlagsID {
		return 0, false, errors.New("unexpected bat data accessor index")
	}
	ser, err := r.VarInt()
	if err != nil {
		return 0, false, err
	}
	if ser != EntityDataSerializerByte {
		return 0, false, errors.New("unexpected bat data serializer")
	}
	flags, err := r.ReadByte()
	if err != nil {
		return 0, false, err
	}
	term, err := r.ReadByte()
	if err != nil {
		return 0, false, err
	}
	if term != 0xFF {
		return 0, false, errors.New("missing 0xFF entity data terminator")
	}
	return entityID, (flags & BatFlagResting) != 0, nil
}

// IsBatImmuneToFallDamage reports that `minecraft:bat` is immune to fall damage
// (`Bat.isIgnoringBlockTriggers() == true`, `Bat.checkFallDamage` is a no-op).
func IsBatImmuneToFallDamage() bool {
	return true
}

// DoesBatTriggerPressurePlateOrTripwire reports that `minecraft:bat` does not
// trigger pressure plates or tripwires (`Bat.isIgnoringBlockTriggers() == true`).
func DoesBatTriggerPressurePlateOrTripwire() bool {
	return false
}

// RollBatDeathLoot2612 returns the vanilla 26.1.2 death loot for `minecraft:bat`
// (`data/minecraft/loot_table/entities/bat.json` has `"pools": []`).
func RollBatDeathLoot2612() []world.ItemStack {
	return nil
}

// BatKillXP2612 returns the vanilla 26.1.2 XP dropped by a killed Bat (`0` XP).
func BatKillXP2612() int32 {
	return 0
}

// CanSpawnBatAt2612 checks vanilla 26.1.2 `Bat.checkBatSpawnRules`:
//   - Must be below the world surface (`y < surfaceY`)
//   - Block below must be solid/spawnable
//   - Local max light level must be `<= maxLightThreshold` (`0..3`, or `0..6` during Halloween,
//     defaulting to `<= 3` when rng is nil).
func CanSpawnBatAt2612(cache *world.Cache, x, y, z int, maxLight byte, surfaceY int, rng *rand.Rand) bool {
	if y >= surfaceY {
		return false
	}
	threshold := byte(3)
	if rng != nil {
		threshold = byte(rng.Intn(4)) // 0..3
	}
	if maxLight > threshold {
		return false
	}
	if cache != nil {
		below := cache.GetBlock(x, y-1, z)
		if isPassableBlock(below) || below == world.StateWater {
			return false
		}
	}
	return true
}

// SpawnBat spawns a `minecraft:bat` (entity ID 10, 6.0 HP) at (x, y, z) in dimension
// with the given initial `resting` state and broadcasts its `DATA_ID_FLAGS` packet.
func (s *Server) SpawnBat(dimension string, x, y, z float64, resting bool) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypeBat)
	if typeID < 0 {
		typeID = EntityTypeBatID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeBat,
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
	mem.health = DefaultBatMaxHealth
	mem.lastHealth = DefaultBatMaxHealth
	tr.mu.Unlock()

	bt := s.batNautilusTracker()
	bt.mu.Lock()
	bt.bats[id] = &BatState{
		EntityID:  id,
		Dimension: normDim,
		Resting:   resting,
	}
	bt.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB, EncodeBatFlagsDataPacket(id, resting))
	}
	return id, nil
}

// GetBatState returns a snapshot of the BatState for entityID.
func (s *Server) GetBatState(entityID int32) (BatState, bool) {
	if s == nil || entityID <= 0 {
		return BatState{}, false
	}
	bt := s.batNautilusTracker()
	bt.mu.RLock()
	defer bt.mu.RUnlock()
	st, ok := bt.bats[entityID]
	if !ok || st == nil {
		return BatState{}, false
	}
	return *st, true
}

// IsBatResting reports whether the Bat with entityID is currently hanging upside-down (`FLAG_RESTING`).
func (s *Server) IsBatResting(entityID int32) bool {
	st, ok := s.GetBatState(entityID)
	return ok && st.Resting
}

// SetBatResting updates the resting state of a Bat and broadcasts `EncodeBatFlagsDataPacket`.
func (s *Server) SetBatResting(entityID int32, resting bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeBat {
		return false
	}
	bt := s.batNautilusTracker()
	bt.mu.Lock()
	st := bt.bats[entityID]
	if st == nil {
		st = &BatState{EntityID: entityID, Dimension: ent.EffectiveDimension()}
		bt.bats[entityID] = st
	}
	changed := st.Resting != resting
	st.Resting = resting
	if resting {
		st.HasTarget = false
	}
	bt.mu.Unlock()

	if changed {
		cp := ent.ChunkPos()
		dim := ent.EffectiveDimension()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB, EncodeBatFlagsDataPacket(entityID, resting))
		if !resting {
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(SoundBatTakeoff, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 0.05, 1.0, 0))
		}
	}
	return true
}

// WakeBatOnHurt wakes a resting Bat when it takes damage (`Bat.hurtServer`).
func (s *Server) WakeBatOnHurt(entityID int32) bool {
	if !s.IsBatResting(entityID) {
		return false
	}
	return s.SetBatResting(entityID, false)
}

func isSolidCeilingBlock(cache *world.Cache, x, y, z int) bool {
	if cache == nil || y < world.MinY || y >= world.MinY+world.WorldHeight {
		return false
	}
	st := cache.GetBlock(x, y, z)
	return !isPassableBlock(st) && st != world.StateWater
}

// TickBats steps all `minecraft:bat` entities:
//   - Resting bats check that the ceiling block above (`y+1`) is still solid and
//     that no non-spectator player is within 4.0 blocks horizontally; if disturbed,
//     they wake (`FLAG_RESTING = 0`) and play `entity.bat.takeoff`.
//   - Flying bats move erratically toward a 3D target waypoint with `0.6` vertical
//     damping and can re-perch when beneath a solid ceiling block away from players.
func (s *Server) TickBats(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(1))
	}
	all := s.entities.AppendAll(nil)
	var batEnts []world.Entity
	for i := range all {
		if canonicalResourceName(all[i].TypeName) == MobTypeBat {
			batEnts = append(batEnts, all[i])
		}
	}
	if len(batEnts) == 0 {
		return
	}

	s.playersMu.RLock()
	players := make([]*PlayerSession, 0, len(s.players))
	for _, p := range s.players {
		if p != nil && !p.IsDead() {
			players = append(players, p)
		}
	}
	s.playersMu.RUnlock()

	bt := s.batNautilusTracker()
	for i := range batEnts {
		ent := &batEnts[i]
		dim := ent.EffectiveDimension()
		cache := s.DimensionChunks(dim)
		bx, by, bz := int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z))

		bt.mu.Lock()
		st := bt.bats[ent.ID]
		if st == nil {
			st = &BatState{EntityID: ent.ID, Dimension: dim, Resting: true}
			bt.bats[ent.ID] = st
		}
		resting := st.Resting
		bt.mu.Unlock()

		nearPlayer := false
		for _, p := range players {
			if world.NormalizeDimension(p.Dimension()) != dim {
				continue
			}
			ps := p.Snapshot()
			if ps.GameMode == GameModeSpectator || ps.Health <= 0 {
				continue
			}
			dx := ps.X - ent.X
			dy := ps.Y - ent.Y
			dz := ps.Z - ent.Z
			if dx*dx+dy*dy+dz*dz <= BatWakePlayerHorizontalDist*BatWakePlayerHorizontalDist {
				nearPlayer = true
				break
			}
		}

		if resting {
			ceilingOK := isSolidCeilingBlock(cache, bx, by+1, bz)
			if !ceilingOK || nearPlayer || rng.Intn(200) == 0 {
				s.SetBatResting(ent.ID, false)
			} else {
				s.entities.Update(ent.ID, func(e *world.Entity) {
					e.VelocityX, e.VelocityY, e.VelocityZ = 0, 0, 0
				})
			}
			continue
		}

		// Flying bat AI (`Bat.customServerAiStep`).
		bt.mu.Lock()
		if !st.HasTarget || rng.Intn(30) == 0 {
			tx := ent.X + float64(rng.Intn(7)-rng.Intn(7))
			ty := ent.Y + float64(rng.Intn(6)-2)
			tz := ent.Z + float64(rng.Intn(7)-rng.Intn(7))
			if cache != nil {
				tbx, tby, tbz := int(math.Floor(tx)), int(math.Floor(ty)), int(math.Floor(tz))
				if tby > world.MinY && tby < world.MinY+world.WorldHeight && isPassableBlock(cache.GetBlock(tbx, tby, tbz)) {
					st.TargetX, st.TargetY, st.TargetZ = tx, ty, tz
					st.HasTarget = true
				}
			} else {
				st.TargetX, st.TargetY, st.TargetZ = tx, ty, tz
				st.HasTarget = true
			}
		}
		tx, ty, tz := st.TargetX, st.TargetY, st.TargetZ
		hasTgt := st.HasTarget
		bt.mu.Unlock()

		if hasTgt {
			dx := tx - ent.X
			dy := (ty - ent.Y) * BatVerticalFlightDamping
			dz := tz - ent.Z
			dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
			if dist > 0.05 {
				vx := (dx / dist) * BatFlightSpeed
				vy := (dy / dist) * BatFlightSpeed * BatVerticalFlightDamping
				vz := (dz / dist) * BatFlightSpeed
				nx, ny, nz := ent.X+vx, ent.Y+vy, ent.Z+vz
				canMove := true
				if cache != nil {
					nbx, nby, nbz := int(math.Floor(nx)), int(math.Floor(ny)), int(math.Floor(nz))
					if nby < world.MinY || nby >= world.MinY+world.WorldHeight || !isPassableBlock(cache.GetBlock(nbx, nby, nbz)) {
						canMove = false
					}
				}
				if canMove {
					yaw := yawToward(vx, vz)
					s.entities.Update(ent.ID, func(e *world.Entity) {
						e.X, e.Y, e.Z = nx, ny, nz
						e.Yaw = yaw
						e.HeadYaw = yaw
						e.VelocityX = clampVelocityShort(vx)
						e.VelocityY = clampVelocityShort(vy)
						e.VelocityZ = clampVelocityShort(vz)
					})
				}
			}
		}

		// Re-perch under a solid ceiling block when no player is within 4.0 blocks.
		if !nearPlayer && isSolidCeilingBlock(cache, bx, by+1, bz) && rng.Intn(100) == 0 {
			s.SetBatResting(ent.ID, true)
		}
	}
}
