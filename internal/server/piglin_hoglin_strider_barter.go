// Core Nether mob (Piglin, Piglin Brute, Zombified Piglin, Hoglin, Zoglin,
// and Strider) constants, state manager, advancements, tick dispatch, and
// Piglin/Brute/Zombified Piglin packet codecs, spawning, state, and zombification.
package server

import (
	"errors"
	"math/rand"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Piglin, Piglin Brute, Zombified Piglin, Hoglin, Zoglin, and Strider entity types,
// registry IDs, health values, zombification timers, bartering constants, and
// SynchedEntityData indices for Minecraft 26.1.2 (protocol 775).
const (
	MobTypePiglin          = "minecraft:piglin"
	MobTypePiglinBrute     = "minecraft:piglin_brute"
	MobTypeZombifiedPiglin = "minecraft:zombified_piglin"
	MobTypeHoglin          = "minecraft:hoglin"
	MobTypeZoglin          = "minecraft:zoglin"
	MobTypeStrider         = "minecraft:strider"

	// BuiltInRegistries.ENTITY_TYPE numeric network IDs in Minecraft 26.1.2 (protocol 775).
	EntityTypeHoglinID          int = 64
	EntityTypePiglinID          int = 101
	EntityTypePiglinBruteID     int = 102
	EntityTypeStriderID         int = 129
	EntityTypeZoglinID          int = 149
	EntityTypeZombifiedPiglinID int = 154

	// Default MaxHealth values in vanilla 26.1.2.
	DefaultPiglinMaxHealth          float32 = 16.0
	DefaultPiglinBruteMaxHealth     float32 = 50.0
	DefaultZombifiedPiglinMaxHealth float32 = 20.0
	DefaultHoglinMaxHealth          float32 = 40.0
	DefaultZoglinMaxHealth          float32 = 40.0
	DefaultStriderMaxHealth         float32 = 20.0

	// Zombification, Bartering, Hunting & Anger timers (ticks at 20 TPS).
	PiglinZombificationTicks     = 300  // 15 seconds outside the Nether
	HoglinZombificationTicks     = 300  // 15 seconds outside the Nether
	PiglinBarterAdmireTicks      = 120  // 6 seconds admiring a gold ingot before throwing barter loot
	PiglinAngerDurationTicks     = 600  // 30 seconds anger when gold is mined / chest opened / attacked
	PiglinHuntCooldownTicks      = 1200 // 60 seconds cooldown between hoglin hunts
	PiglinCrossbowChargeTicks    = 25   // 1.25s crossbow draw time
	PiglinInventorySlots         = 8    // 8-slot pocket inventory for picked-up loved items
	ZombifiedPiglinAngerMinTicks = 400  // 20 seconds minimum anger duration
	ZombifiedPiglinAngerMaxTicks = 800  // 40 seconds maximum anger duration
	ZombifiedPiglinAlertRange    = 32.0 // 32-block group anger alert radius
	ZombifiedPiglinAttackDamage  = float32(8.0)
	ZombifiedPiglinChaseSpeed    = 0.16

	// Movement speeds & combat parameters.
	PiglinWanderSpeed     = 0.10
	PiglinChaseSpeed      = 0.16
	PiglinAttackDamage    = float32(5.0)
	PiglinBruteSpeed      = 0.17
	PiglinBruteAttackDmg  = float32(7.0)
	PiglinAggroRange      = 16.0
	PiglinGoldSearchRange = 16.0
	PiglinRepellentRadius = 8
	PiglinCelebrateTicks  = 60

	HoglinWanderSpeed     = 0.09
	HoglinChaseSpeed      = 0.16
	HoglinRetreatSpeed    = 0.18
	HoglinAttackDamage    = float32(6.0)
	HoglinBabyAttackDmg   = float32(0.5)
	HoglinFlingVelocityY  = 0.40
	HoglinRepellentRadius = 8

	ZoglinChaseSpeed   = 0.17
	ZoglinAttackDamage = float32(6.0)

	StriderLandSpeed                = 0.1155 // 0.175 * (1.0 - 0.34) SUFFOCATING_MODIFIER (vanilla 26.1.2)
	StriderLavaSpeed                = 0.175
	StriderBoostSpeedMult           = 2.15
	StriderMinBoostTicks            = 140
	StriderMaxBoostTicks            = 980 // 140 + random.nextInt(841) in ItemBasedSteering.boost (vanilla 26.1.2)
	StriderWaterDamage              = float32(1.0)
	StriderWaterDamageIntervalTicks = 10 // LivingEntity.aiStep -> hurtServer(drown, 1.0F) lands every 10 ticks (`invulnerableTime <= 10`)
	WarpedFungusOnAStickMaxDamage   = 100

	// XP rewards on death (vanilla 26.1.2).
	PiglinAdultXPReward     = 5
	PiglinBabyXPReward      = 1
	PiglinBruteXPReward     = 20
	ZombifiedPiglinXPReward = 5
	HoglinXPReward          = 5
	ZoglinXPReward          = 5
	StriderXPReward         = 2

	// SynchedEntityData indices for AbstractPiglin / Piglin / PiglinBrute in 26.1.2 (protocol 775).
	EntityDataPiglinImmuneZombificationID byte = 16 // AbstractPiglin.DATA_IMMUNE_TO_ZOMBIFICATION (BOOLEAN serializer 8)
	EntityDataPiglinIsBabyID              byte = 17 // Piglin.DATA_BABY_ID (BOOLEAN serializer 8)
	EntityDataPiglinChargingCrossbowID    byte = 18 // Piglin.DATA_IS_CHARGING_CROSSBOW (BOOLEAN serializer 8)
	EntityDataPiglinIsDancingID           byte = 19 // Piglin.DATA_IS_DANCING (BOOLEAN serializer 8)

	// SynchedEntityData index for Hoglin in 26.1.2 (protocol 775).
	EntityDataHoglinImmuneZombificationID byte = 17 // Hoglin.DATA_IMMUNE_TO_ZOMBIFICATION (BOOLEAN serializer 8)

	// SynchedEntityData index for Zoglin in 26.1.2 (protocol 775).
	EntityDataZoglinIsBabyID byte = 16 // Zoglin.DATA_BABY_ID (BOOLEAN serializer 8)

	// SynchedEntityData indices for Strider in 26.1.2 (protocol 775).
	EntityDataStriderBoostTimeID   byte = 17 // Strider.DATA_BOOST_TIME (INT serializer 1)
	EntityDataStriderSuffocatingID byte = 18 // Strider.DATA_SUFFOCATING (BOOLEAN serializer 8 — shivering outside lava)
	EntityDataStriderSaddleID      byte = 19 // Strider.DATA_SADDLE_ID (BOOLEAN serializer 8)

	// Total weight of vanilla 26.1.2 gameplay/piglin_bartering loot table (19 entries).
	PiglinBarterTotalWeight = 469

	// Canonical sound effects for Piglin, Piglin Brute, Hoglin, Zoglin, and Strider.
	SoundPiglinAdmiringItem         = "minecraft:entity.piglin.admiring_item"
	SoundPiglinAngry                = "minecraft:entity.piglin.angry"
	SoundPiglinCelebrate            = "minecraft:entity.piglin.celebrate"
	SoundPiglinConvertedToZombified = "minecraft:entity.piglin.converted_to_zombified"
	SoundPiglinHurt                 = "minecraft:entity.piglin.hurt"
	SoundPiglinDeath                = "minecraft:entity.piglin.death"
	SoundPiglinRetreat              = "minecraft:entity.piglin.retreat"
	SoundPiglinBruteAngry           = "minecraft:entity.piglin_brute.angry"
	SoundPiglinBruteConverted       = "minecraft:entity.piglin_brute.converted_to_zombified"
	SoundPiglinBruteHurt            = "minecraft:entity.piglin_brute.hurt"
	SoundPiglinBruteDeath           = "minecraft:entity.piglin_brute.death"
	SoundZombifiedPiglinAngry       = "minecraft:entity.zombified_piglin.angry"
	SoundZombifiedPiglinHurt        = "minecraft:entity.zombified_piglin.hurt"
	SoundZombifiedPiglinDeath       = "minecraft:entity.zombified_piglin.death"
	SoundHoglinAttack               = "minecraft:entity.hoglin.attack"
	SoundHoglinConvertedToZombified = "minecraft:entity.hoglin.converted_to_zombified"
	SoundHoglinHurt                 = "minecraft:entity.hoglin.hurt"
	SoundHoglinDeath                = "minecraft:entity.hoglin.death"
	SoundHoglinRetreat              = "minecraft:entity.hoglin.retreat"
	SoundZoglinAttack               = "minecraft:entity.zoglin.attack"
	SoundZoglinHurt                 = "minecraft:entity.zoglin.hurt"
	SoundZoglinDeath                = "minecraft:entity.zoglin.death"
	SoundStriderAmbient             = "minecraft:entity.strider.ambient"
	SoundStriderHappy               = "minecraft:entity.strider.happy"
	SoundStriderRetreat             = "minecraft:entity.strider.retreat"
	SoundStriderSaddle              = "minecraft:entity.strider.saddle"
	SoundStriderEat                 = "minecraft:entity.strider.eat"
	SoundStriderHurt                = "minecraft:entity.strider.hurt"
	SoundStriderDeath               = "minecraft:entity.strider.death"
)

// PiglinHoglinStriderXPReward returns the vanilla 26.1.2 experience reward when
// a Piglin (5 adult / 1 baby), Piglin Brute (20), Zombified Piglin (5),
// Hoglin (5), Zoglin (5), or Strider (2) dies.
func PiglinHoglinStriderXPReward(typeName string, isBaby bool) int {
	norm := canonicalResourceName(typeName)
	if isBaby {
		if norm == MobTypePiglin {
			return PiglinBabyXPReward
		}
		return 0
	}
	switch norm {
	case MobTypePiglinBrute:
		return PiglinBruteXPReward
	case MobTypePiglin:
		return PiglinAdultXPReward
	case MobTypeZombifiedPiglin:
		return ZombifiedPiglinXPReward
	case MobTypeHoglin:
		return HoglinXPReward
	case MobTypeZoglin:
		return ZoglinXPReward
	case MobTypeStrider:
		return StriderXPReward
	default:
		return 0
	}
}

// PiglinState holds per-entity AI, zombification, bartering, hunting, and combat
// state for a `minecraft:piglin` or `minecraft:piglin_brute`.
type PiglinState struct {
	EntityID              int32
	TypeName              string
	Dimension             string
	Baby                  bool
	ImmuneToZombification bool
	TimeInOverworld       int
	Shaking               bool
	ChargingCrossbow      bool
	CrossbowChargeTicks   int
	CrossbowHoldTicks     int
	Dancing               bool
	DanceTicks            int
	MainHandItem          world.ItemStack
	OffHandItem           world.ItemStack
	Inventory             []world.ItemStack
	AdmireTicks           int
	AdmiringDisabledTicks int
	BabyAvoidTicks        int
	BabyAvoidPlayer       *PlayerSession
	Bartering             bool
	BarterPlayer          *PlayerSession
	AngerTarget           *PlayerSession
	AngerMobID            int32
	AngerTicks            int
	AttackCooldown        int
	HuntCooldownTicks     int
	CannotHunt            bool
	Retreating            bool
	MountEntityID         int32
	HasHome               bool
	HomeX, HomeY, HomeZ   float64
}

// ZombifiedPiglinState holds per-entity group-anger and equipment state for a
// `minecraft:zombified_piglin`.
type ZombifiedPiglinState struct {
	EntityID       int32
	Dimension      string
	Baby           bool
	MainHandItem   world.ItemStack
	AngerTarget    *PlayerSession
	AngerMobID     int32
	AngerTicks     int
	AttackCooldown int
}

type netherMobManager struct {
	mu               sync.RWMutex
	piglins          map[int32]*PiglinState
	zombifiedPiglins map[int32]*ZombifiedPiglinState
	hoglins          map[int32]*HoglinState
	striders         map[int32]*StriderState
}

var (
	serverNetherMobManagers sync.Map // map[*Server]*netherMobManager
	piglinAdvancementsOnce  sync.Once
)

func init() {
	ensurePiglinAdvancementsRegistered()
}

func ensurePiglinAdvancementsRegistered() {
	piglinAdvancementsOnce.Do(func() {
		reg := DefaultAdvancementRegistry()
		if reg == nil {
			return
		}
		cDistract, rDistract := allOfCriteria("distract_piglin")
		reg.registerIfAbsent(&AdvancementDef{
			ID:       "minecraft:nether/distract_piglin",
			ParentID: "minecraft:nether/root",
			Display: &AdvancementDisplay{
				Title:          "Oh Shiny",
				Description:    "Distract Piglins with gold",
				IconItem:       "minecraft:gold_ingot",
				Frame:          AdvancementFrameTask,
				ShowToast:      true,
				AnnounceToChat: true,
				X:              1,
				Y:              6,
			},
			Criteria:     cDistract,
			Requirements: rDistract,
		})
	})
}

func (s *Server) netherMobs() *netherMobManager {
	if s == nil {
		return &netherMobManager{
			piglins:          make(map[int32]*PiglinState),
			zombifiedPiglins: make(map[int32]*ZombifiedPiglinState),
			hoglins:          make(map[int32]*HoglinState),
			striders:         make(map[int32]*StriderState),
		}
	}
	if v, ok := serverNetherMobManagers.Load(s); ok {
		return v.(*netherMobManager)
	}
	actual, _ := serverNetherMobManagers.LoadOrStore(s, &netherMobManager{
		piglins:          make(map[int32]*PiglinState),
		zombifiedPiglins: make(map[int32]*ZombifiedPiglinState),
		hoglins:          make(map[int32]*HoglinState),
		striders:         make(map[int32]*StriderState),
	})
	return actual.(*netherMobManager)
}

// EncodePiglinEquipmentPacket encodes a ClientboundSetEquipmentPacket (0x66)
// for a Piglin's main-hand (slot 0) and off-hand (slot 1) items.
func EncodePiglinEquipmentPacket(entityID int32, mainHand, offHand world.ItemStack) []byte {
	w := protocol.NewWriter(32)
	w.VarInt(entityID)

	// Entry 0: MAINHAND (slot 0 | 0x80 continuation bit)
	w.Byte(0x80)
	mainID := mainHand.ResolvedItemID()
	if mainHand.IsEmpty() || mainID <= 0 {
		w.VarInt(0)
	} else {
		w.VarInt(mainHand.Count)
		w.VarInt(mainID)
		w.VarInt(0)
		w.VarInt(0)
	}

	// Entry 1: OFFHAND (slot 1, last entry bit 7 = 0)
	w.Byte(1)
	offID := offHand.ResolvedItemID()
	if offHand.IsEmpty() || offID <= 0 {
		w.VarInt(0)
	} else {
		w.VarInt(offHand.Count)
		w.VarInt(offID)
		w.VarInt(0)
		w.VarInt(0)
	}
	return w.Bytes()
}

// EncodePiglinEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating a piglin's ImmuneToZombification (16), Baby (17), ChargingCrossbow (18),
// and Dancing (19) flags for protocol 775.
func EncodePiglinEntityDataPacket(entityID int32, immuneToZombification, baby, chargingCrossbow, dancing bool) []byte {
	w := protocol.NewWriter(24)
	w.VarInt(entityID)

	w.Byte(EntityDataPiglinImmuneZombificationID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(immuneToZombification)

	w.Byte(EntityDataPiglinIsBabyID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(baby)

	w.Byte(EntityDataPiglinChargingCrossbowID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(chargingCrossbow)

	w.Byte(EntityDataPiglinIsDancingID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(dancing)

	w.Byte(0xFF)
	return w.Bytes()
}

// DecodePiglinEntityDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodePiglinEntityDataPacket.
func DecodePiglinEntityDataPacket(data []byte) (entityID int32, immuneToZombification, baby, chargingCrossbow, dancing bool, err error) {
	r := protocol.NewReader(data)
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, false, false, false, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, false, false, false, false, err
		}
		if idx == 0xFF {
			return entityID, immuneToZombification, baby, chargingCrossbow, dancing, nil
		}
		ser, err := r.VarInt()
		if err != nil || ser != EntityDataSerializerBool {
			return 0, false, false, false, false, errors.New("piglin: unexpected entity data serializer")
		}
		val, err := r.Bool()
		if err != nil {
			return 0, false, false, false, false, err
		}
		switch idx {
		case EntityDataPiglinImmuneZombificationID:
			immuneToZombification = val
		case EntityDataPiglinIsBabyID:
			baby = val
		case EntityDataPiglinChargingCrossbowID:
			chargingCrossbow = val
		case EntityDataPiglinIsDancingID:
			dancing = val
		default:
			return 0, false, false, false, false, errors.New("piglin: unexpected entity data index")
		}
	}
}

// EncodePiglinBruteEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating a piglin brute's ImmuneToZombification (16) flag for protocol 775.
func EncodePiglinBruteEntityDataPacket(entityID int32, immuneToZombification bool) []byte {
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.Byte(EntityDataPiglinImmuneZombificationID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(immuneToZombification)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodePiglinBruteEntityDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodePiglinBruteEntityDataPacket.
func DecodePiglinBruteEntityDataPacket(data []byte) (entityID int32, immuneToZombification bool, err error) {
	r := protocol.NewReader(data)
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, err
	}
	idx, err := r.ReadByte()
	if err != nil || idx != EntityDataPiglinImmuneZombificationID {
		return 0, false, errors.New("piglin_brute: unexpected entity data index")
	}
	ser, err := r.VarInt()
	if err != nil || ser != EntityDataSerializerBool {
		return 0, false, errors.New("piglin_brute: unexpected entity data serializer")
	}
	immuneToZombification, err = r.Bool()
	if err != nil {
		return 0, false, err
	}
	term, err := r.ReadByte()
	if err != nil || term != 0xFF {
		return 0, false, errors.New("piglin_brute: missing 0xFF terminator")
	}
	return entityID, immuneToZombification, nil
}

// SpawnPiglin spawns a `minecraft:piglin` (ID 101, 16.0 HP) at (x, y, z) in dimension.
func (s *Server) SpawnPiglin(dimension string, x, y, z float64, baby bool) (int32, error) {
	return s.SpawnPiglinWithWeapon(dimension, x, y, z, baby, "minecraft:golden_sword")
}

// SpawnPiglinWithWeapon spawns a `minecraft:piglin` at (x, y, z) in dimension
// armed with `weaponID` (e.g. `minecraft:golden_sword` or `minecraft:crossbow`).
func (s *Server) SpawnPiglinWithWeapon(dimension string, x, y, z float64, baby bool, weaponID string) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypePiglin)
	if typeID < 0 {
		typeID = EntityTypePiglinID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypePiglin,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(id, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultPiglinMaxHealth
	mem.lastHealth = DefaultPiglinMaxHealth
	if baby {
		mem.ageTicks = BabyMobGrowthTicks
	}
	tr.mu.Unlock()

	var weapon world.ItemStack
	if !baby && weaponID != "" {
		weapon = world.NewNamedItemStack(canonicalResourceName(weaponID), 1)
	}
	nm := s.netherMobs()
	nm.mu.Lock()
	nm.piglins[id] = &PiglinState{
		EntityID:     id,
		TypeName:     MobTypePiglin,
		Dimension:    normDim,
		Baby:         baby,
		MainHandItem: weapon,
		CannotHunt:   baby,
	}
	nm.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodePiglinEntityDataPacket(id, false, baby, false, false))
		if !weapon.IsEmpty() {
			s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlaySetEquipment,
				EncodePiglinEquipmentPacket(id, weapon, world.ItemStack{}))
		}
	}
	return id, nil
}

// SpawnPiglinBrute spawns a `minecraft:piglin_brute` (ID 102, 50.0 HP, armed with
// `minecraft:golden_axe`) at (x, y, z) in dimension, anchored to its spawn home.
func (s *Server) SpawnPiglinBrute(dimension string, x, y, z float64) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypePiglinBrute)
	if typeID < 0 {
		typeID = EntityTypePiglinBruteID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypePiglinBrute,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(id, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultPiglinBruteMaxHealth
	mem.lastHealth = DefaultPiglinBruteMaxHealth
	tr.mu.Unlock()

	axe := world.NewNamedItemStack("minecraft:golden_axe", 1)
	nm := s.netherMobs()
	nm.mu.Lock()
	nm.piglins[id] = &PiglinState{
		EntityID:     id,
		TypeName:     MobTypePiglinBrute,
		Dimension:    normDim,
		MainHandItem: axe,
		CannotHunt:   true,
		HasHome:      true,
		HomeX:        x,
		HomeY:        y,
		HomeZ:        z,
	}
	nm.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodePiglinBruteEntityDataPacket(id, false))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlaySetEquipment,
			EncodePiglinEquipmentPacket(id, axe, world.ItemStack{}))
	}
	return id, nil
}

// SetPiglinBruteHome sets the Bastion Remnant / Nether Fortress home patrol anchor
// for a `minecraft:piglin_brute` (or `minecraft:piglin`).
func (s *Server) SetPiglinBruteHome(entityID int32, homeX, homeY, homeZ float64) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	ps := s.ensurePiglinState(entityID)
	if ps == nil {
		return false
	}
	nm := s.netherMobs()
	nm.mu.Lock()
	ps.HasHome = true
	ps.HomeX = homeX
	ps.HomeY = homeY
	ps.HomeZ = homeZ
	nm.mu.Unlock()
	return true
}

// SpawnZombifiedPiglin spawns a `minecraft:zombified_piglin` (ID 154, 20.0 HP,
// armed with `minecraft:golden_sword`) at (x, y, z) in dimension.
func (s *Server) SpawnZombifiedPiglin(dimension string, x, y, z float64, baby bool) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypeZombifiedPiglin)
	if typeID < 0 {
		typeID = EntityTypeZombifiedPiglinID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeZombifiedPiglin,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(id, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultZombifiedPiglinMaxHealth
	mem.lastHealth = DefaultZombifiedPiglinMaxHealth
	if baby {
		mem.ageTicks = BabyMobGrowthTicks
	}
	tr.mu.Unlock()

	sword := world.NewNamedItemStack("minecraft:golden_sword", 1)
	nm := s.netherMobs()
	nm.mu.Lock()
	nm.zombifiedPiglins[id] = &ZombifiedPiglinState{
		EntityID:     id,
		Dimension:    normDim,
		Baby:         baby,
		MainHandItem: sword,
	}
	nm.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		if baby {
			s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB, EncodeAgeableMobDataPacket(id, true))
		}
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlaySetEquipment,
			EncodePiglinEquipmentPacket(id, sword, world.ItemStack{}))
	}
	return id, nil
}

// GetZombifiedPiglinState returns a snapshot of the ZombifiedPiglinState for entityID.
func (s *Server) GetZombifiedPiglinState(entityID int32) (ZombifiedPiglinState, bool) {
	if s == nil || entityID <= 0 {
		return ZombifiedPiglinState{}, false
	}
	nm := s.netherMobs()
	nm.mu.RLock()
	st, ok := nm.zombifiedPiglins[entityID]
	var out ZombifiedPiglinState
	if ok && st != nil {
		out = *st
	}
	nm.mu.RUnlock()
	return out, ok && st != nil
}

func (s *Server) ensurePiglinState(entityID int32) *PiglinState {
	if s == nil || entityID <= 0 {
		return nil
	}
	nm := s.netherMobs()
	nm.mu.Lock()
	defer nm.mu.Unlock()
	ps, ok := nm.piglins[entityID]
	if !ok || ps == nil {
		tName := MobTypePiglin
		dim := world.DimensionNether
		if s.entities != nil {
			if ent := s.entities.Get(entityID); ent != nil {
				tName = canonicalResourceName(ent.TypeName)
				dim = ent.EffectiveDimension()
			}
		}
		ps = &PiglinState{
			EntityID:  entityID,
			TypeName:  tName,
			Dimension: dim,
		}
		nm.piglins[entityID] = ps
	}
	return ps
}

// GetPiglinState returns a snapshot of the PiglinState for entityID.
func (s *Server) GetPiglinState(entityID int32) (PiglinState, bool) {
	if s == nil || entityID <= 0 {
		return PiglinState{}, false
	}
	nm := s.netherMobs()
	nm.mu.RLock()
	ps, ok := nm.piglins[entityID]
	var out PiglinState
	if ok && ps != nil {
		out = *ps
		if len(ps.Inventory) > 0 {
			out.Inventory = make([]world.ItemStack, len(ps.Inventory))
			copy(out.Inventory, ps.Inventory)
		}
	}
	nm.mu.RUnlock()
	return out, ok && ps != nil
}

// PiglinInventory returns a copy of the Piglin's 8-slot pocket inventory of
// admired/collected items.
func (s *Server) PiglinInventory(entityID int32) []world.ItemStack {
	ps, ok := s.GetPiglinState(entityID)
	if !ok {
		return nil
	}
	return ps.Inventory
}

// SetPiglinImmuneToZombification sets whether the piglin or piglin brute with
// entityID is immune to zombification outside the Nether.
func (s *Server) SetPiglinImmuneToZombification(entityID int32, immune bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return false
	}
	ps := s.ensurePiglinState(entityID)
	nm := s.netherMobs()
	nm.mu.Lock()
	ps.ImmuneToZombification = immune
	if immune {
		ps.TimeInOverworld = 0
	}
	snap := *ps
	nm.mu.Unlock()

	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	if snap.TypeName == MobTypePiglinBrute {
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodePiglinBruteEntityDataPacket(entityID, immune))
	} else {
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodePiglinEntityDataPacket(entityID, immune, snap.Baby, snap.ChargingCrossbow, snap.Dancing))
	}
	return true
}

// SetPiglinChargingCrossbow sets whether the Piglin with entityID is drawing a
// crossbow (`DATA_IS_CHARGING_CROSSBOW`, index 18) and broadcasts entity data.
func (s *Server) SetPiglinChargingCrossbow(entityID int32, charging bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePiglin {
		return false
	}
	ps := s.ensurePiglinState(entityID)
	nm := s.netherMobs()
	nm.mu.Lock()
	ps.ChargingCrossbow = charging
	if !charging {
		ps.CrossbowChargeTicks = 0
	}
	snap := *ps
	nm.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodePiglinEntityDataPacket(entityID, snap.ImmuneToZombification, snap.Baby, snap.ChargingCrossbow, snap.Dancing))
	return true
}

// StartPiglinVictoryDance starts a celebratory victory dance (`DATA_IS_DANCING`,
// index 19) on a `minecraft:piglin` for `PiglinCelebrateTicks` (60 ticks),
// broadcasting entity metadata and `SoundPiglinCelebrate`.
func (s *Server) StartPiglinVictoryDance(entityID int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePiglin {
		return false
	}
	ps := s.ensurePiglinState(entityID)
	nm := s.netherMobs()
	nm.mu.Lock()
	ps.Dancing = true
	ps.DanceTicks = PiglinCelebrateTicks
	ps.HuntCooldownTicks = PiglinHuntCooldownTicks
	snap := *ps
	nm.mu.Unlock()

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodePiglinEntityDataPacket(entityID, snap.ImmuneToZombification, snap.Baby, snap.ChargingCrossbow, true))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundPiglinCelebrate, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return true
}

// ZombifyPiglin converts a `minecraft:piglin` or `minecraft:piglin_brute` into a
// `minecraft:zombified_piglin` at the same position, preserving baby state,
// armor, main-hand weapon, CustomName, and PersistenceRequired, dropping any
// admired offhand item and pocket inventory on the ground, and applying Nausea
// (`200` ticks) per vanilla `Piglin.finishConversion` + `ConversionType.SINGLE`.
func (s *Server) ZombifyPiglin(entityID int32) (zombifiedID int32, ok bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return 0, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return 0, false
	}
	norm := canonicalResourceName(ent.TypeName)
	if norm != MobTypePiglin && norm != MobTypePiglinBrute {
		return 0, false
	}
	ps, _ := s.GetPiglinState(entityID)
	dim := ent.EffectiveDimension()
	x, y, z := ent.X, ent.Y, ent.Z
	yaw, pitch := ent.Yaw, ent.Pitch
	cp := ent.ChunkPos()

	customName := s.GetMobCustomName2612(entityID)
	persist := s.IsMobPersistenceRequired2612(entityID)
	var savedArmor [4]world.ItemStack
	armorSlots := [4]int{EquipmentSlotFeet, EquipmentSlotLegs, EquipmentSlotChest, EquipmentSlotHead}
	for i, slot := range armorSlots {
		savedArmor[i] = s.MobEquipment(entityID, slot)
		if !savedArmor[i].IsEmpty() {
			s.SetMobEquipment(entityID, slot, world.ItemStack{})
		}
	}

	// `Piglin.finishConversion`: `cancelAdmiring` drops any admired offhand item,
	// and `inventory.removeAllItems()` drops all pocketed items at the Piglin's position!
	if norm == MobTypePiglin {
		if !ps.OffHandItem.IsEmpty() {
			s.SpawnItemEntityInDimension(dim, x, y+0.25, z, ps.OffHandItem)
		}
		for _, invStack := range ps.Inventory {
			if !invStack.IsEmpty() {
				s.SpawnItemEntityInDimension(dim, x, y+0.25, z, invStack)
			}
		}
	}

	nm := s.netherMobs()
	nm.mu.Lock()
	delete(nm.piglins, entityID)
	nm.mu.Unlock()

	tr := s.entityTracker()
	tr.mu.Lock()
	delete(tr.mobStates, entityID)
	tr.mu.Unlock()

	s.entities.Remove(entityID)
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{entityID}))

	typeID := ResolveEntityTypeID(MobTypeZombifiedPiglin)
	if typeID < 0 {
		typeID = EntityTypeZombifiedPiglinID
	}
	zombifiedID = s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeZombifiedPiglin,
		Dimension: dim,
		X:         x,
		Y:         y,
		Z:         z,
		Yaw:       yaw,
		HeadYaw:   yaw,
		Pitch:     pitch,
		OnGround:  ent.OnGround,
	})

	tr.mu.Lock()
	mem := tr.mobStateFor(zombifiedID, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultZombifiedPiglinMaxHealth
	mem.lastHealth = DefaultZombifiedPiglinMaxHealth
	if ps.Baby {
		mem.ageTicks = BabyMobGrowthTicks
	}
	tr.mu.Unlock()

	weapon := ps.MainHandItem
	nm.mu.Lock()
	nm.zombifiedPiglins[zombifiedID] = &ZombifiedPiglinState{
		EntityID:     zombifiedID,
		Dimension:    dim,
		Baby:         ps.Baby,
		MainHandItem: weapon,
	}
	nm.mu.Unlock()

	if customName != "" {
		s.SetMobCustomName2612(zombifiedID, customName)
	}
	if persist {
		s.SetMobPersistenceRequired2612(zombifiedID, true)
	}
	if !weapon.IsEmpty() {
		s.SetMobEquipment(zombifiedID, EquipmentSlotMainHand, weapon)
	}
	for i, slot := range armorSlots {
		if !savedArmor[i].IsEmpty() {
			s.SetMobEquipment(zombifiedID, slot, savedArmor[i])
		}
	}

	if zEnt := s.entities.Get(zombifiedID); zEnt != nil {
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, zEnt))
		if ps.Baby {
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB, EncodeAgeableMobDataPacket(zombifiedID, true))
		}
		if !weapon.IsEmpty() {
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEquipment,
				EncodePiglinEquipmentPacket(zombifiedID, weapon, world.ItemStack{}))
		}
	}
	s.ApplyEntityEffectScaled(zombifiedID, NewStatusEffectInstance(EffectNausea, 200, 0), 1.0)
	snd := SoundPiglinConvertedToZombified
	if norm == MobTypePiglinBrute {
		snd = SoundPiglinBruteConverted
	}
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(snd, SoundSourceHostile, x, y, z, 1.0, 1.0, 0))
	return zombifiedID, true
}

// TickPiglinsHoglinsAndStriders steps all active piglins, piglin brutes,
// zombified piglins, hoglins, zoglins, and striders each server tick.
func (s *Server) TickPiglinsHoglinsAndStriders(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	nm := s.netherMobs()
	nm.mu.RLock()
	piglinIDs := make([]int32, 0, len(nm.piglins))
	for id := range nm.piglins {
		piglinIDs = append(piglinIDs, id)
	}
	zombifiedIDs := make([]int32, 0, len(nm.zombifiedPiglins))
	for id := range nm.zombifiedPiglins {
		zombifiedIDs = append(zombifiedIDs, id)
	}
	hoglinIDs := make([]int32, 0, len(nm.hoglins))
	for id := range nm.hoglins {
		hoglinIDs = append(hoglinIDs, id)
	}
	striderIDs := make([]int32, 0, len(nm.striders))
	for id := range nm.striders {
		striderIDs = append(striderIDs, id)
	}
	nm.mu.RUnlock()

	for _, id := range piglinIDs {
		s.tickSinglePiglinOrBrute(id, rng)
	}
	for _, id := range zombifiedIDs {
		s.tickSingleZombifiedPiglin(id)
	}
	for _, id := range hoglinIDs {
		s.tickSingleHoglinOrZoglin(id, rng)
	}
	for _, id := range striderIDs {
		s.tickSingleStrider(id, rng)
	}
}
