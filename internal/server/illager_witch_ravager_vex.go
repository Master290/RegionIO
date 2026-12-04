package server

import (
	"errors"
	"math"
	"math/rand"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Illagers (Pillager, Vindicator, Evoker, Illusioner), Evoker Fangs, Vex, Witch,
// Ravager, and Illager Patrol constants, SynchedEntityData indices, and sounds
// for Minecraft 26.1.2 (protocol 775).
//
// Note: MobTypePillager, MobTypeVindicator, MobTypeEvoker, MobTypeRavager,
// MobTypeWitch, and their EntityType*ID / Default*MaxHealth constants are
// declared in raid.go and shared across the server package.
const (
	MobTypeVex            = "minecraft:vex"
	EntityTypeEvokerFangs = "minecraft:evoker_fangs"
	MobTypeIllusioner     = "minecraft:illusioner"

	// Protocol 775 (Minecraft 26.1.2) BuiltInRegistries.ENTITY_TYPE numeric IDs.
	EntityTypeEvokerFangsID int = 47
	EntityTypeIllusionerID  int = 68
	EntityTypeVexID         int = 138

	// Default max healths for Vex and Illusioner in vanilla 26.1.2.
	DefaultVexMaxHealth        float32 = 14.0
	DefaultIllusionerMaxHealth float32 = 32.0

	// Movement speeds and combat damages.
	VexFlySpeed              float64 = 0.22
	VexAttackDamage          float32 = 9.0
	VexLifeDecayStartTicks   int     = 1200 // 60 seconds before Vex starts taking 1.0 decay damage per 20 ticks
	EvokerFangsDamage        float32 = 6.0  // 3 hearts magic/fangs damage
	EvokerFangsWarmupTicks   int     = 14   // Ticks before fangs snap shut
	EvokerFangsLifetimeTicks int     = 22   // Total lifetime of evoker_fangs entity
	EvokerSummonVexCount     int     = 3    // Number of Vexes summoned per cast
	EvokerSpellCastTicks     int     = 40   // 2s spell preparation time
	EvokerFangsCooldownTicks int     = 100  // 5s cooldown on Fangs spell
	EvokerVexCooldownTicks   int     = 340  // 17s cooldown on Summon Vex spell
	EvokerWololoCooldown     int     = 140  // 7s cooldown on Wololo sheep conversion
	EvokerWololoRange        float64 = 16.0

	// Pillager & Vindicator constants.
	PillagerCrossbowChargeTicks int     = 25 // 1.25s base crossbow charge (`CrossbowItem.getChargeDuration`, -5 per Quick Charge)
	PillagerCrossbowRange       float64 = 16.0
	PillagerArrowSpeed          float64 = 1.6
	PillagerArrowDamage         float32 = 4.0
	VindicatorJohnnyAttackDmg   float32 = 13.0

	// Illusioner constants.
	IllusionerBlindnessDurationTicks    int32 = 400  // 20s Blindness
	IllusionerInvisibilityDurationTicks int32 = 1200 // 60s Invisibility
	IllusionerCloneCount                int   = 4

	// Witch potion constants (Witch.java).
	WitchDrinkDurationTicks       int     = 32 // 1.6s drinking potion
	WitchThrowCooldownTicks       int     = 60 // 3.0s between thrown splash potions
	WitchThrowRange               float64 = 10.0
	WitchMagicDamageMultiplier    float32 = 0.15 // 85% magic damage resistance
	WitchHealAmount               float32 = 4.0  // Instant Health I restores 4 HP (2 hearts)
	WitchHarmingSplashDamage      float32 = 6.0  // Instant Damage I deals 6 HP (3 hearts)
	WitchSlownessSplashTicks      int32   = 1800 // 90s Slowness
	WitchPoisonSplashTicks        int32   = 900  // 45s Poison
	WitchWeaknessSplashTicks      int32   = 1800 // 90s Weakness
	WitchRegenRaidAllySplashTicks int32   = 900  // 45s Regeneration on injured raid ally
	WitchSelfBuffDurationTicks    int32   = 3600 // 3m Water Breathing / Fire Resistance / Swiftness

	// Witch potion type identifiers.
	WitchPotionNone           = ""
	WitchPotionWaterBreathing = "minecraft:water_breathing"
	WitchPotionFireResistance = "minecraft:fire_resistance"
	WitchPotionHealing        = "minecraft:healing"
	WitchPotionSwiftness      = "minecraft:swiftness"
	WitchPotionSlowness       = "minecraft:slowness"
	WitchPotionPoison         = "minecraft:poison"
	WitchPotionWeakness       = "minecraft:weakness"
	WitchPotionHarming        = "minecraft:harming"
	WitchPotionRegeneration   = "minecraft:regeneration"

	// Ravager constants (Ravager.java).
	RavagerStunDurationTicks int     = 40  // 2 seconds (40 ticks) stunned when blocked by shield
	RavagerRoarDamage        float32 = 6.0 // 3 hearts AoE roar damage
	RavagerRoarRange         float64 = 4.0 // 4-block AoE radius around Ravager
	RavagerRoarKnockback     float64 = 1.6 // Strong radial knockback on roar

	// ClientboundEntityEventPacket (0x22) event IDs for Evoker Fangs and Ravager.
	EntityEventEvokerFangsAttack byte = 4
	EntityEventRavagerAttack     byte = 4
	EntityEventRavagerStunned    byte = 39
	EntityEventRavagerRoar       byte = 69

	// SynchedEntityData indices in Minecraft 26.1.2 (protocol 775):
	// Raider (AbstractIllager -> Raider -> PatrollingMonster -> Monster -> PathfinderMob -> Mob -> LivingEntity -> Entity):
	// Raider.IS_CELEBRATING = 16 (BOOLEAN).
	EntityDataRaiderCelebratingID byte = 16 // Raider.IS_CELEBRATING (BOOLEAN serializer = 8)
	EntityDataPillagerChargingID  byte = 17 // Pillager.IS_CHARGING_CROSSBOW (BOOLEAN serializer = 8)
	EntityDataSpellcasterSpellID  byte = 17 // SpellcasterIllager.DATA_SPELL_CASTING_ID (BYTE serializer = 0)
	EntityDataWitchUsingItemID    byte = 17 // Witch.DATA_USING_ITEM (BOOLEAN serializer = 8)
	// Vex extends Monster -> PathfinderMob -> Mob -> LivingEntity -> Entity:
	EntityDataVexFlagsID byte = 16 // Vex.DATA_FLAGS_ID (BYTE serializer = 0: 0x01 = isCharging)

	// SpellcasterIllager.IllagerSpell byte IDs.
	IllagerSpellNone      byte = 0
	IllagerSpellSummonVex byte = 1
	IllagerSpellFangs     byte = 2
	IllagerSpellWololo    byte = 3
	IllagerSpellDisappear byte = 4
	IllagerSpellBlindness byte = 5

	// Vex flag bitmask.
	VexFlagCharging byte = 0x01

	// Equipment slot byte IDs for ClientboundSetEquipmentPacket (0x66).
	IllagerEquipSlotMainHand byte = 0
	IllagerEquipSlotHead     byte = 5

	// Canonical sound events for Illagers, Witch, Ravager, and Vex.
	SoundPillagerAmbient      = "minecraft:entity.pillager.ambient"
	SoundPillagerCelebrate    = "minecraft:entity.pillager.celebrate"
	SoundPillagerDeath        = "minecraft:entity.pillager.death"
	SoundPillagerHurt         = "minecraft:entity.pillager.hurt"
	SoundCrossbowLoadingStart = "minecraft:item.crossbow.loading_start"
	SoundCrossbowShoot        = "minecraft:item.crossbow.shoot"

	SoundVindicatorAmbient   = "minecraft:entity.vindicator.ambient"
	SoundVindicatorCelebrate = "minecraft:entity.vindicator.celebrate"
	SoundVindicatorDeath     = "minecraft:entity.vindicator.death"
	SoundVindicatorHurt      = "minecraft:entity.vindicator.hurt"

	SoundEvokerAmbient       = "minecraft:entity.evoker.ambient"
	SoundEvokerCastSpell     = "minecraft:entity.evoker.cast_spell"
	SoundEvokerCelebrate     = "minecraft:entity.evoker.celebrate"
	SoundEvokerDeath         = "minecraft:entity.evoker.death"
	SoundEvokerHurt          = "minecraft:entity.evoker.hurt"
	SoundEvokerPrepareAttack = "minecraft:entity.evoker.prepare_attack"
	SoundEvokerPrepareSummon = "minecraft:entity.evoker.prepare_summon"
	SoundEvokerPrepareWololo = "minecraft:entity.evoker.prepare_wololo"
	SoundEvokerFangsAttack   = "minecraft:entity.evoker_fangs.attack"

	SoundIllusionerAmbient          = "minecraft:entity.illusioner.ambient"
	SoundIllusionerCastSpell        = "minecraft:entity.illusioner.cast_spell"
	SoundIllusionerDeath            = "minecraft:entity.illusioner.death"
	SoundIllusionerHurt             = "minecraft:entity.illusioner.hurt"
	SoundIllusionerMirrorMove       = "minecraft:entity.illusioner.mirror_move"
	SoundIllusionerPrepareBlindness = "minecraft:entity.illusioner.prepare_blindness"
	SoundIllusionerPrepareMirror    = "minecraft:entity.illusioner.prepare_mirror"

	SoundVexAmbient = "minecraft:entity.vex.ambient"
	SoundVexCharge  = "minecraft:entity.vex.charge"
	SoundVexDeath   = "minecraft:entity.vex.death"
	SoundVexHurt    = "minecraft:entity.vex.hurt"

	SoundWitchAmbient   = "minecraft:entity.witch.ambient"
	SoundWitchCelebrate = "minecraft:entity.witch.celebrate"
	SoundWitchDeath     = "minecraft:entity.witch.death"
	SoundWitchDrink     = "minecraft:entity.witch.drink"
	SoundWitchHurt      = "minecraft:entity.witch.hurt"
	SoundWitchThrow     = "minecraft:entity.witch.throw"

	SoundRavagerAmbient   = "minecraft:entity.ravager.ambient"
	SoundRavagerAttack    = "minecraft:entity.ravager.attack"
	SoundRavagerCelebrate = "minecraft:entity.ravager.celebrate"
	SoundRavagerDeath     = "minecraft:entity.ravager.death"
	SoundRavagerHurt      = "minecraft:entity.ravager.hurt"
	SoundRavagerRoar      = "minecraft:entity.ravager.roar"
	SoundRavagerStep      = "minecraft:entity.ravager.step"
	SoundRavagerStunned   = "minecraft:entity.ravager.stunned"
)

// IllagerPatrolGroup tracks an active Illager Patrol in a dimension, headed by
// `LeaderID` (carrying an Ominous Banner on its head) and followed by `MemberIDs`.
type IllagerPatrolGroup struct {
	PatrolID      int32
	Dimension     string
	LeaderID      int32
	MemberIDs     []int32
	TargetX       float64
	TargetZ       float64
	AlertTargetID int32
}

// IllagerBehaviorState holds specialized AI state for a Pillager, Vindicator,
// Evoker, or Illusioner entity.
type IllagerBehaviorState struct {
	EntityID            int32
	MobType             string
	IsCaptain           bool
	PatrolID            int32
	PatrolLeaderID      int32
	Celebrating         bool
	ChargingCrossbow    bool
	CrossbowChargeTicks int
	CrossbowState       PillagerCrossbowState2612
	CrossbowAttackDelay int
	CrossbowSeeTime     int
	QuickChargeLevel    int
	MultishotLevel      int
	CrossbowDamage      int32
	ChargedProjectiles  []ChargedProjectile
	IsJohnny            bool
	CustomName          string
	MeleeAttackCooldown int
	DoorBreakActive     bool
	DoorBreakX          int
	DoorBreakY          int
	DoorBreakZ          int
	DoorBreakTicks      int
	DoorLastProgress    int
	ActiveSpell         byte
	SpellWarmupDelay    int
	SpellCastTicks      int
	SpellTargetX        float64
	SpellTargetY        float64
	SpellTargetZ        float64
	FangsCooldown       int
	SummonVexCooldown   int
	WololoCooldown      int
	WololoSheepID       int32
	BlindnessCastOnID   int32
	MirrorCloneOffsets  [IllusionerCloneCount][3]float64
	HasMirrorClones     bool
}

type serverIllagerManager struct {
	mu                  sync.RWMutex
	nextPatrolID        int32
	patrols             map[int32]*IllagerPatrolGroup
	illagers            map[int32]*IllagerBehaviorState
	fangs               map[int32]*EvokerFangsState
	vexes               map[int32]*VexBehaviorState
	witches             map[int32]*WitchBehaviorState
	splashPotions       map[int32]*WitchThrownSplashPotionState2612
	activeSplashOwnerID int32
	ravagers            map[int32]*RavagerBehaviorState
	sheepWoolColors     map[int32]byte
	ravagerBreakHook    RavagerBlockBreakHook
}

var illagerManagers sync.Map // map[*Server]*serverIllagerManager

func (s *Server) illagerManager() *serverIllagerManager {
	if s == nil {
		return &serverIllagerManager{
			patrols:         make(map[int32]*IllagerPatrolGroup),
			illagers:        make(map[int32]*IllagerBehaviorState),
			fangs:           make(map[int32]*EvokerFangsState),
			vexes:           make(map[int32]*VexBehaviorState),
			witches:         make(map[int32]*WitchBehaviorState),
			splashPotions:   make(map[int32]*WitchThrownSplashPotionState2612),
			ravagers:        make(map[int32]*RavagerBehaviorState),
			sheepWoolColors: make(map[int32]byte),
		}
	}
	if v, ok := illagerManagers.Load(s); ok {
		return v.(*serverIllagerManager)
	}
	mgr := &serverIllagerManager{
		patrols:         make(map[int32]*IllagerPatrolGroup),
		illagers:        make(map[int32]*IllagerBehaviorState),
		fangs:           make(map[int32]*EvokerFangsState),
		vexes:           make(map[int32]*VexBehaviorState),
		witches:         make(map[int32]*WitchBehaviorState),
		splashPotions:   make(map[int32]*WitchThrownSplashPotionState2612),
		ravagers:        make(map[int32]*RavagerBehaviorState),
		sheepWoolColors: make(map[int32]byte),
	}
	actual, _ := illagerManagers.LoadOrStore(s, mgr)
	return actual.(*serverIllagerManager)
}

// IsIllagerMob reports whether typeName is an Illager (`pillager`, `vindicator`,
// `evoker`, or `illusioner`).
func IsIllagerMob(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case MobTypePillager, MobTypeVindicator, MobTypeEvoker, MobTypeIllusioner:
		return true
	default:
		return false
	}
}

// IsIllagerOrRaiderFamily reports whether typeName is an Illager, Witch,
// Ravager, or Vex (mobs that Evoker Fangs and non-Johnny Vindicators do not
// friendly-fire).
func IsIllagerOrRaiderFamily(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case MobTypePillager, MobTypeVindicator, MobTypeEvoker, MobTypeIllusioner,
		MobTypeWitch, MobTypeRavager, MobTypeVex:
		return true
	default:
		return false
	}
}

// ============================================================================
// SYNCHED ENTITY DATA & EQUIPMENT PACKET ENCODERS / DECODERS
// ============================================================================

// EncodePillagerDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating `Raider.IS_CELEBRATING` (index 16, BOOLEAN) and
// `Pillager.IS_CHARGING_CROSSBOW` (index 17, BOOLEAN).
func EncodePillagerDataPacket(entityID int32, celebrating, chargingCrossbow bool) []byte {
	w := protocol.NewWriter(16)
	w.VarInt(entityID)
	w.Byte(EntityDataRaiderCelebratingID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(celebrating)
	w.Byte(EntityDataPillagerChargingID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(chargingCrossbow)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodePillagerDataPacket decodes a ClientboundSetEntityDataPacket produced by
// EncodePillagerDataPacket.
func DecodePillagerDataPacket(r *protocol.Reader) (entityID int32, celebrating, chargingCrossbow bool, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, false, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, false, false, err
		}
		if idx == 0xFF {
			break
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, false, false, err
		}
		if ser != EntityDataSerializerBool {
			return 0, false, false, errors.New("illager: unexpected pillager boolean serializer")
		}
		val, err := r.Bool()
		if err != nil {
			return 0, false, false, err
		}
		switch idx {
		case EntityDataRaiderCelebratingID:
			celebrating = val
		case EntityDataPillagerChargingID:
			chargingCrossbow = val
		default:
			return 0, false, false, errors.New("illager: unexpected pillager data index")
		}
	}
	return entityID, celebrating, chargingCrossbow, nil
}

// EncodeIllagerEquipmentPacket encodes a ClientboundSetEquipmentPacket (0x66)
// for an Illager's main hand weapon (slot 0) and Head slot (slot 5, carrying an
// Ominous Banner `minecraft:white_banner` if `isCaptain` is true).
func EncodeIllagerEquipmentPacket(entityID int32, mainHand world.ItemStack, isCaptain bool) []byte {
	w := protocol.NewWriter(32)
	w.VarInt(entityID)
	// Entry 1: MAINHAND (slot 0), bit 7 set (0x80) because HEAD slot follows.
	w.Byte(IllagerEquipSlotMainHand | 0x80)
	writeEquipmentSlotStack(w, mainHand)
	// Entry 2: HEAD (slot 5), last entry (bit 7 = 0).
	w.Byte(IllagerEquipSlotHead)
	if isCaptain {
		writeEquipmentSlotStack(w, world.NewNamedItemStack(ItemWhiteBanner, 1))
	} else {
		writeEquipmentSlotStack(w, world.ItemStack{})
	}
	return w.Bytes()
}

func writeEquipmentSlotStack(w *protocol.Writer, stack world.ItemStack) {
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	w.VarInt(0)
	w.VarInt(0)
}

// DefaultIllagerMainHandWeapon returns the default main-hand weapon ItemStack
// for an illager or Vex type (`crossbow` for Pillager, `iron_axe` for Vindicator,
// `bow` for Illusioner, `iron_sword` for Vex).
func DefaultIllagerMainHandWeapon(typeName string) world.ItemStack {
	switch canonicalResourceName(typeName) {
	case MobTypePillager:
		return world.NewNamedItemStack("minecraft:crossbow", 1)
	case MobTypeVindicator:
		return world.NewNamedItemStack("minecraft:iron_axe", 1)
	case MobTypeIllusioner:
		return world.NewNamedItemStack("minecraft:bow", 1)
	case MobTypeVex:
		return world.NewNamedItemStack("minecraft:iron_sword", 1)
	default:
		return world.ItemStack{}
	}
}

// ============================================================================
// 1. ILLAGER PATROLS, CAPTAIN BANNER & RAID INTEGRATION
// ============================================================================

func (s *Server) ensureIllagerOrRaiderState(entityID int32, typeName string, isCaptain bool) {
	if s == nil || entityID <= 0 {
		return
	}
	norm := canonicalResourceName(typeName)
	mgr := s.illagerManager()
	createdIllager := false
	mgr.mu.Lock()
	switch norm {
	case MobTypePillager, MobTypeVindicator, MobTypeEvoker, MobTypeIllusioner:
		st := mgr.illagers[entityID]
		if st == nil {
			createdIllager = true
			st = &IllagerBehaviorState{
				EntityID:         entityID,
				MobType:          norm,
				IsCaptain:        isCaptain,
				DoorLastProgress: -1,
			}
			mgr.illagers[entityID] = st
		} else if isCaptain {
			st.IsCaptain = true
		}
	case MobTypeWitch:
		if mgr.witches[entityID] == nil {
			mgr.witches[entityID] = &WitchBehaviorState{
				EntityID:      entityID,
				ThrowCooldown: -1, // RangedAttackGoal.attackTime starts at -1 -> initializes to 60 on target acquisition
			}
		}
	case MobTypeRavager:
		if mgr.ravagers[entityID] == nil {
			mgr.ravagers[entityID] = &RavagerBehaviorState{
				EntityID: entityID,
			}
		}
	}
	mgr.mu.Unlock()

	if IsIllagerMob(norm) {
		defWeapon := DefaultIllagerMainHandWeapon(norm)
		if createdIllager && !defWeapon.IsEmpty() && s.MobEquipment(entityID, EquipmentSlotMainHand).IsEmpty() {
			ds := s.dispenserState()
			ds.mu.Lock()
			eq := ds.mobEquipment[entityID]
			eq[EquipmentSlotMainHand] = defWeapon
			if isCaptain {
				eq[EquipmentSlotHead] = world.NewNamedItemStack(ItemWhiteBanner, 1)
			}
			ds.mobEquipment[entityID] = eq
			ds.mu.Unlock()
		} else if isCaptain && s.MobEquipment(entityID, EquipmentSlotHead).IsEmpty() {
			ds := s.dispenserState()
			ds.mu.Lock()
			eq := ds.mobEquipment[entityID]
			eq[EquipmentSlotHead] = world.NewNamedItemStack(ItemWhiteBanner, 1)
			ds.mobEquipment[entityID] = eq
			ds.mu.Unlock()
		}
		if ent := s.entities.Get(entityID); ent != nil {
			cp := ent.ChunkPos()
			mainNow := s.MobEquipment(entityID, EquipmentSlotMainHand)
			if mainNow.IsEmpty() && createdIllager {
				mainNow = defWeapon
			}
			s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlaySetEquipment,
				EncodeIllagerEquipmentPacket(entityID, mainNow, isCaptain))
		}
	}
}

// GetIllagerState returns a snapshot of the IllagerBehaviorState for entityID.
func (s *Server) GetIllagerState(entityID int32) (IllagerBehaviorState, bool) {
	if s == nil {
		return IllagerBehaviorState{}, false
	}
	mgr := s.illagerManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	st, ok := mgr.illagers[entityID]
	if !ok || st == nil {
		return IllagerBehaviorState{}, false
	}
	cp := *st
	if len(st.ChargedProjectiles) > 0 {
		cp.ChargedProjectiles = append([]ChargedProjectile(nil), st.ChargedProjectiles...)
	}
	return cp, true
}

// SpawnIllagerPatrol spawns a vanilla Illager Patrol at `(x, y, z)` in `dimension`
// consisting of 1 Patrol Captain carrying an Ominous Banner on its head
// (`badOmenAmp` 0..4) and `memberCount - 1` (`1..4`) Pillager/Vindicator
// patrol followers marching toward a patrol waypoint.
func (s *Server) SpawnIllagerPatrol(dimension string, x, y, z float64, memberCount int, badOmenAmp int32, rng *rand.Rand) (patrolID, captainID int32, memberIDs []int32, err error) {
	if s == nil || s.entities == nil {
		return 0, 0, nil, errors.New("server: nil entity manager")
	}
	if s.Difficulty() == DifficultyPeaceful {
		return 0, 0, nil, errors.New("server: cannot spawn illager patrol in peaceful difficulty")
	}
	if memberCount < 1 {
		memberCount = 1
	} else if memberCount > 5 {
		memberCount = 5
	}
	normDim := world.NormalizeDimension(dimension)

	captainID, err = s.SpawnMobInDimension(normDim, x, y, z, MobTypePillager)
	if err != nil {
		return 0, 0, nil, err
	}
	s.MarkRaidCaptain(captainID, badOmenAmp)
	s.ensureIllagerOrRaiderState(captainID, MobTypePillager, true)
	memberIDs = append(memberIDs, captainID)

	mgr := s.illagerManager()
	mgr.mu.Lock()
	mgr.nextPatrolID++
	patrolID = mgr.nextPatrolID
	targetX := x + 32.0
	targetZ := z + 32.0
	if rng != nil {
		angle := rng.Float64() * 2.0 * math.Pi
		targetX = x + math.Cos(angle)*40.0
		targetZ = z + math.Sin(angle)*40.0
	}
	patrol := &IllagerPatrolGroup{
		PatrolID:  patrolID,
		Dimension: normDim,
		LeaderID:  captainID,
		MemberIDs: []int32{captainID},
		TargetX:   targetX,
		TargetZ:   targetZ,
	}
	mgr.patrols[patrolID] = patrol
	if st := mgr.illagers[captainID]; st != nil {
		st.IsCaptain = true
		st.PatrolID = patrolID
	}
	mgr.mu.Unlock()

	for i := 1; i < memberCount; i++ {
		fType := MobTypePillager
		if rng != nil && rng.Intn(5) == 0 {
			fType = MobTypeVindicator
		}
		fx := x + float64((i%2)*2-1)*1.5
		fz := z + float64(i)*1.5
		fid, ferr := s.SpawnMobInDimension(normDim, fx, y, fz, fType)
		if ferr != nil {
			continue
		}
		s.ensureIllagerOrRaiderState(fid, fType, false)
		mgr.mu.Lock()
		patrol.MemberIDs = append(patrol.MemberIDs, fid)
		if st := mgr.illagers[fid]; st != nil {
			st.PatrolID = patrolID
			st.PatrolLeaderID = captainID
		}
		mgr.mu.Unlock()
		memberIDs = append(memberIDs, fid)
	}
	return patrolID, captainID, memberIDs, nil
}

// GetIllagerPatrol returns a snapshot of the IllagerPatrolGroup with patrolID.
func (s *Server) GetIllagerPatrol(patrolID int32) (IllagerPatrolGroup, bool) {
	if s == nil {
		return IllagerPatrolGroup{}, false
	}
	mgr := s.illagerManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	p, ok := mgr.patrols[patrolID]
	if !ok || p == nil {
		return IllagerPatrolGroup{}, false
	}
	cp := *p
	cp.MemberIDs = append([]int32(nil), p.MemberIDs...)
	return cp, true
}

// PromoteRaiderToCaptain promotes an existing Pillager, Vindicator, or Evoker
// (`entityID`) to Raid/Patrol Captain, equipping the Ominous Banner on its head
// slot and registering it in the Raid Captain tracker (`MarkRaidCaptain`).
func (s *Server) PromoteRaiderToCaptain(entityID int32, badOmenAmp int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsIllagerMob(ent.TypeName) {
		return false
	}
	s.MarkRaidCaptain(entityID, badOmenAmp)
	s.ensureIllagerOrRaiderState(entityID, ent.TypeName, true)
	return true
}

// TryPromoteRaiderFromDroppedBanner checks if non-captain illager `entityID` is
// within `2.5` blocks of a dropped `minecraft:white_banner` (Ominous Banner) item
// entity; if so, picks up the banner and promotes the illager to Captain!
func (s *Server) TryPromoteRaiderFromDroppedBanner(entityID int32) bool {
	if s == nil || s.entities == nil {
		return false
	}
	if isCap, _ := s.IsRaidCaptain(entityID); isCap {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsIllagerMob(ent.TypeName) {
		return false
	}
	dim := ent.EffectiveDimension()
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		it := &allEnts[i]
		if !it.IsItem() || it.EffectiveDimension() != dim || canonicalResourceName(it.Item.ResolvedID()) != ItemWhiteBanner {
			continue
		}
		dx := it.X - ent.X
		dy := it.Y - ent.Y
		dz := it.Z - ent.Z
		if dx*dx+dy*dy+dz*dz <= 6.25 {
			cp := it.ChunkPos()
			s.entities.Remove(it.ID)
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
				encodeRemoveEntitiesPacket(nil, []int32{it.ID}))
			return s.PromoteRaiderToCaptain(entityID, 0)
		}
	}
	return false
}

// ============================================================================
// 2. PILLAGER CROSSBOW & VINDICATOR ("JOHNNY")
// ============================================================================

// SetPillagerChargingCrossbow updates a Pillager's crossbow charging state and
// broadcasts `EncodePillagerDataPacket`.
func (s *Server) SetPillagerChargingCrossbow(entityID int32, charging bool) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePillager {
		return false
	}
	s.ensureIllagerOrRaiderState(entityID, MobTypePillager, false)
	mgr := s.illagerManager()
	mgr.mu.Lock()
	st := mgr.illagers[entityID]
	prev := st.ChargingCrossbow
	st.ChargingCrossbow = charging
	if !charging {
		st.CrossbowChargeTicks = 0
	}
	celeb := st.Celebrating
	mgr.mu.Unlock()

	if prev != charging {
		dim := ent.EffectiveDimension()
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodePillagerDataPacket(entityID, celeb, charging))
		if charging {
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(SoundCrossbowLoadingStart, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		}
	}
	return true
}

// ShootPillagerCrossbowAtPlayer fires a crossbow arrow from Pillager `pillagerID`
// at `target` player, playing `SoundCrossbowShoot` and dealing crossbow arrow damage.
func (s *Server) ShootPillagerCrossbowAtPlayer(pillagerID int32, target *PlayerSession) (arrowID int32, dealt float32) {
	if s == nil || s.entities == nil || target == nil || target.IsDead() {
		return 0, 0
	}
	ent := s.entities.Get(pillagerID)
	if ent == nil {
		return 0, 0
	}
	dim := ent.EffectiveDimension()
	snap := target.Snapshot()
	dx := snap.X - ent.X
	dy := (snap.Y + 1.0) - (ent.Y + 1.5)
	dz := snap.Z - ent.Z
	dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
	if dist < 1e-4 {
		dist = 1.0
	}
	vx := (dx / dist) * PillagerArrowSpeed
	vy := (dy / dist) * PillagerArrowSpeed
	vz := (dz / dist) * PillagerArrowSpeed

	arrowID = s.entities.Add(&world.Entity{
		TypeID:    EntityTypeArrowID,
		TypeName:  MobTypeArrow,
		Dimension: dim,
		X:         ent.X + (dx/dist)*0.6,
		Y:         ent.Y + 1.5,
		Z:         ent.Z + (dz/dist)*0.6,
		VelocityX: clampVelocityShort(vx),
		VelocityY: clampVelocityShort(vy),
		VelocityZ: clampVelocityShort(vz),
	})
	cp := ent.ChunkPos()
	if arrowEnt := s.entities.Get(arrowID); arrowEnt != nil {
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, arrowEnt))
	}
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundCrossbowShoot, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	dealt = s.AttackPlayerFromMob(pillagerID, MobTypePillager, ent.X, ent.Z, target, PillagerArrowDamage)
	return arrowID, dealt
}

// SetVindicatorCustomName sets the custom name on a `minecraft:vindicator`; if
// `name == "Johnny"`, activates the vanilla "Johnny" Easter egg (`IsJohnny = true`)
// so the Vindicator attacks all non-illager living mobs.
func (s *Server) SetVindicatorCustomName(entityID int32, name string) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeVindicator {
		return false
	}
	s.ensureIllagerOrRaiderState(entityID, MobTypeVindicator, false)
	mgr := s.illagerManager()
	mgr.mu.Lock()
	st := mgr.illagers[entityID]
	st.CustomName = name
	st.IsJohnny = strings.TrimSpace(name) == "Johnny"
	isJohnny := st.IsJohnny
	mgr.mu.Unlock()
	return isJohnny
}

// ============================================================================
// 7. MAIN TICK LOOP FOR ILLAGERS, WITCH, RAVAGER, VEX & EVOKER FANGS
// ============================================================================

// TickIllagersWitchesRavagersAndVexes steps all active Illagers, Patrols,
// Evoker Fangs, Vexes, Witches, ThrownSplashPotions, and Ravagers by 1 server tick (20 TPS).
func (s *Server) TickIllagersWitchesRavagersAndVexes(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	s.tickWitchSplashPotions2612()
	s.tickEvokerFangs()
	s.tickVexes()
	s.tickWitches(rng)
	s.tickRavagers()
	s.tickIllagersAndPatrols(rng)
}

func (s *Server) tickIllagersAndPatrols(rng *rand.Rand) {
	mgr := s.illagerManager()
	mgr.mu.RLock()
	if len(mgr.illagers) == 0 {
		mgr.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(mgr.illagers))
	for id := range mgr.illagers {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	for _, id := range ids {
		ent := s.entities.Get(id)
		if ent == nil || !IsIllagerMob(ent.TypeName) {
			mgr.mu.Lock()
			delete(mgr.illagers, id)
			mgr.mu.Unlock()
			continue
		}
		_ = s.TryPromoteRaiderFromDroppedBanner(id)

		mgr.mu.Lock()
		st := mgr.illagers[id]
		if st == nil {
			mgr.mu.Unlock()
			continue
		}
		if st.FangsCooldown > 0 {
			st.FangsCooldown--
		}
		if st.SummonVexCooldown > 0 {
			st.SummonVexCooldown--
		}
		if st.WololoCooldown > 0 {
			st.WololoCooldown--
		}
		mobType := st.MobType
		patrolID := st.PatrolID
		leaderID := st.PatrolLeaderID
		mgr.mu.Unlock()

		dim := ent.EffectiveDimension()
		// Patrol followers march toward their Patrol Captain or patrol waypoint.
		if patrolID > 0 && leaderID > 0 && leaderID != id {
			if leaderEnt := s.entities.Get(leaderID); leaderEnt != nil && leaderEnt.EffectiveDimension() == dim {
				dx := leaderEnt.X - ent.X
				dz := leaderEnt.Z - ent.Z
				dist := math.Hypot(dx, dz)
				if dist > 2.2 {
					stepX := (dx / dist) * RaiderWanderSpeed
					stepZ := (dz / dist) * RaiderWanderSpeed
					yaw := yawToward(dx, dz)
					s.entities.Update(id, func(e *world.Entity) {
						e.X += stepX
						e.Z += stepZ
						e.Yaw = yaw
						e.HeadYaw = yaw
					})
					ent = s.entities.Get(id)
					if ent == nil {
						continue
					}
				}
			}
		}

		switch mobType {
		case MobTypePillager:
			s.tickPillagerCrossbowAI2612(id, ent, rng)
		case MobTypeVindicator:
			s.tickVindicatorAI2612(id, ent, rng)
		case MobTypeEvoker:
			s.tickEvokerAI2612(id, ent, rng)
		}
	}
}
