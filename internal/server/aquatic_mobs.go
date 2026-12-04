package server

import (
	"errors"
	"math/rand"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Aquatic mobs constants, entity type IDs, SynchedEntityData indices, and sounds
// for Minecraft 26.1.2 (protocol 775):
//   - Dolphin (minecraft:dolphin, ID 35)
//   - Turtle (minecraft:turtle, ID 137)
//   - Squid (minecraft:squid, ID 127) & Glow Squid (minecraft:glow_squid, ID 61)
//   - Fish: Cod (minecraft:cod, ID 27), Salmon (minecraft:salmon, ID 110),
//     Tropical Fish (minecraft:tropical_fish, ID 136), Pufferfish (minecraft:pufferfish, ID 107)
//   - Guardian (minecraft:guardian, ID 63) & Elder Guardian (minecraft:elder_guardian, ID 40)
const (
	MobTypeDolphin       = "minecraft:dolphin"
	MobTypeTurtle        = "minecraft:turtle"
	MobTypeSquid         = "minecraft:squid"
	MobTypeGlowSquid     = "minecraft:glow_squid"
	MobTypeCod           = "minecraft:cod"
	MobTypeSalmon        = "minecraft:salmon"
	MobTypeTropicalFish  = "minecraft:tropical_fish"
	MobTypePufferfish    = "minecraft:pufferfish"
	MobTypeGuardian      = "minecraft:guardian"
	MobTypeElderGuardian = "minecraft:elder_guardian"

	// Protocol 775 (Minecraft 26.1.2) BuiltInRegistries.ENTITY_TYPE numeric IDs.
	EntityTypeCodID           = 27
	EntityTypeDolphinID       = 35
	EntityTypeElderGuardianID = 40
	EntityTypeGlowSquidID     = 61
	EntityTypeGuardianID      = 63
	EntityTypePufferfishID    = 107
	EntityTypeSalmonID        = 110
	EntityTypeSquidID         = 127
	EntityTypeTropicalFishID  = 136
	EntityTypeTurtleID        = 137

	// Default max healths in vanilla 26.1.2.
	DefaultDolphinMaxHealth       float32 = 10.0
	DefaultTurtleMaxHealth        float32 = 30.0
	DefaultSquidMaxHealth         float32 = 10.0
	DefaultGlowSquidMaxHealth     float32 = 10.0
	DefaultCodMaxHealth           float32 = 3.0
	DefaultSalmonMaxHealth        float32 = 3.0
	DefaultTropicalFishMaxHealth  float32 = 3.0
	DefaultPufferfishMaxHealth    float32 = 3.0
	DefaultGuardianMaxHealth      float32 = 30.0
	DefaultElderGuardianMaxHealth float32 = 80.0

	// Swim & land movement speeds.
	DolphinSwimSpeed       float64 = 0.22
	TurtleSwimSpeed        float64 = 0.14
	TurtleLandSpeed        float64 = 0.05
	SquidJetSpeed          float64 = 0.16
	FishSwimSpeed          float64 = 0.12
	GuardianSwimSpeed      float64 = 0.14
	ElderGuardianSwimSpeed float64 = 0.10

	// Dolphin constants (Dolphin.java).
	DolphinMaxAirSupplyTicks     int     = 4800 // 4 minutes (4800 ticks) max air before drowning underwater
	DolphinMaxMoistnessTicks     int     = 2400 // 2 minutes (2400 ticks) on land before drying out
	DolphinGraceRange            float64 = 15.0 // Dolphin's Grace aura radius around swimming player
	DolphinGraceDurationTicks    int32   = 100  // 5 seconds (100 ticks) refreshed while swimming near dolphin
	DolphinTreasureStopDist      float64 = 4.0  // Distance at which dolphin stops escorting near treasure
	DolphinPlayItemRange         float64 = 3.5  // Range to nudge/toss floating items in water
	DolphinPlayItemCooldownTicks int     = 40   // 2 seconds between item tosses

	// Turtle constants (Turtle.java & TurtleEggBlock.java).
	TurtleBreedingFoodItemID     = "minecraft:seagrass"
	TurtleScuteItemID            = "minecraft:turtle_scute"
	LegacyScuteItemID            = "minecraft:scute"
	TurtleEggBlockName           = "minecraft:turtle_egg"
	TurtleEggItemID              = "minecraft:turtle_egg"
	TurtleLayEggDigTicks     int = 200 // 10 seconds digging on home sand beach before laying eggs
	TurtleMaxEggsPerBlock    int = 4
	TurtleEggMaxHatchStage   int = 2 // hatch=0 -> 1 -> 2 -> hatch baby turtles

	// Squid & Glow Squid constants (Squid.java & GlowSquid.java).
	SquidMaxOutOfWaterTicks    int     = 300 // 15 seconds (300 ticks) out of water before suffocation damage
	GlowSquidDarkDurationTicks int32   = 100 // 5 seconds (100 ticks) dark after taking damage
	SquidInkBlindnessRadius    float64 = 3.5 // Radius within which attacker receives Blindness from ink cloud
	SquidInkBlindnessTicks     int32   = 80  // 4 seconds (80 ticks) Blindness on ink squirt
	InkSacItemID               string  = "minecraft:ink_sac"
	GlowInkSacItemID           string  = "minecraft:glow_ink_sac"

	// Fish & Pufferfish constants (AbstractSchoolingFish.java & Pufferfish.java).
	FishMaxSchoolSize           int     = 9   // 1 leader + up to 8 followers
	FishSchoolRange             float64 = 8.0 // Range to join/follow school leader
	FishMaxOutOfWaterTicks      int     = 300 // 15 seconds (300 ticks) flopping on land before suffocating
	FishFlopVelocityY           float64 = 0.2 // Upward bounce impulse when flopping on land
	PufferfishDeflated          int32   = 0
	PufferfishHalfPuffed        int32   = 1
	PufferfishFullyPuffed       int32   = 2
	PufferfishDetectRange       float64 = 2.5 // Proximity radius triggering inflation & poison sting
	PufferfishDeflateDelayTicks int     = 60  // Ticks before stepping down puff state when threat leaves
	PufferfishStingCooldown     int     = 20  // 1s cooldown between stings
	PufferfishPoisonBaseTicks   int32   = 60  // 3s Poison I (60 ticks) at half-puffed, 6s (120 ticks) at fully puffed

	// Fish bucket item IDs.
	CodBucketItemID        = "minecraft:cod_bucket"
	SalmonBucketItemID     = "minecraft:salmon_bucket"
	PufferfishBucketItemID = "minecraft:pufferfish_bucket"
	// TropicalFishBucketItemID is already defined in axolotl.go ("minecraft:tropical_fish_bucket").

	// Salmon size variant names (Salmon.Variant in 26.1.2).
	SalmonVariantSmall  = "small"
	SalmonVariantMedium = "medium"
	SalmonVariantLarge  = "large"

	// Guardian & Elder Guardian constants (Guardian.java & ElderGuardian.java).
	GuardianLaserRange                float64 = 16.0 // Attributes.FOLLOW_RANGE = 16.0D
	GuardianLaserChargeTicks          int     = 80   // 4 seconds (80 ticks) laser charge for Guardian
	ElderGuardianLaserChargeTicks     int     = 60   // 3 seconds (60 ticks) laser charge for Elder Guardian
	GuardianLaserDamage               float32 = 6.0  // Base laser damage for Guardian
	ElderGuardianLaserDamage          float32 = 8.0  // Base laser damage for Elder Guardian
	GuardianThornsDamage              float32 = 2.0  // Spike retaliation damage when attacked while stationary
	ElderGuardianFatigueIntervalTicks int     = 1200 // Every 60 seconds (1200 ticks)
	ElderGuardianFatigueRadius        float64 = 50.0 // 50-block aura radius
	ElderGuardianFatigueDurationTicks int32   = 6000 // 5 minutes (6000 ticks) Mining Fatigue III
	ElderGuardianFatigueAmplifier     int32   = 2    // Level III (amplifier 2)
	PrismarineShardItemID             string  = "minecraft:prismarine_shard"
	PrismarineCrystalsItemID          string  = "minecraft:prismarine_crystals"
	WetSpongeItemID                   string  = "minecraft:wet_sponge"

	// SynchedEntityData indices for Aquatic Mobs in Minecraft 26.1.2 (protocol 775):
	// GlowSquid extends Squid -> AgeableWaterCreature -> PathfinderMob -> Mob -> LivingEntity -> Entity:
	EntityDataGlowSquidDarkTicksID byte = 16 // GlowSquid.DATA_DARK_TICKS_REMAINING (INT serializer = 1)
	// AbstractFish: DATA_FROM_BUCKET = 16 (BOOLEAN); Pufferfish.PUFF_STATE = 17 (INT); TropicalFish.DATA_ID_TYPE_VARIANT = 17 (INT).
	EntityDataFishFromBucketID      byte = 16 // AbstractFish.FROM_BUCKET (BOOLEAN serializer = 8)
	EntityDataPufferfishPuffStateID byte = 17 // Pufferfish.PUFF_STATE (INT serializer = 1)
	EntityDataTropicalFishVariantID byte = 17 // TropicalFish.DATA_ID_TYPE_VARIANT (INT serializer = 1)
	// Guardian extends Monster -> PathfinderMob -> Mob -> LivingEntity -> Entity:
	EntityDataGuardianMovingID       byte = 16 // Guardian.DATA_ID_MOVING (BOOLEAN serializer = 8)
	EntityDataGuardianAttackTargetID byte = 17 // Guardian.DATA_ID_ATTACK_TARGET (INT serializer = 1)

	// Canonical Aquatic Mob sound event identifiers.
	SoundDolphinAmbient      = "minecraft:entity.dolphin.ambient"
	SoundDolphinAmbientWater = "minecraft:entity.dolphin.ambient_water"
	SoundDolphinAttack       = "minecraft:entity.dolphin.attack"
	SoundDolphinDeath        = "minecraft:entity.dolphin.death"
	SoundDolphinEat          = "minecraft:entity.dolphin.eat"
	SoundDolphinHurt         = "minecraft:entity.dolphin.hurt"
	SoundDolphinJump         = "minecraft:entity.dolphin.jump"
	SoundDolphinPlay         = "minecraft:entity.dolphin.play"
	SoundDolphinSplash       = "minecraft:entity.dolphin.splash"
	SoundDolphinSwim         = "minecraft:entity.dolphin.swim"

	SoundTurtleAmbientLand = "minecraft:entity.turtle.ambient_land"
	SoundTurtleDeath       = "minecraft:entity.turtle.death"
	SoundTurtleDeathBaby   = "minecraft:entity.turtle.death_baby"
	SoundTurtleEggBreak    = "minecraft:entity.turtle.egg_break"
	SoundTurtleEggCrack    = "minecraft:entity.turtle.egg_crack"
	SoundTurtleEggHatch    = "minecraft:entity.turtle.egg_hatch"
	SoundTurtleHurt        = "minecraft:entity.turtle.hurt"
	SoundTurtleHurtBaby    = "minecraft:entity.turtle.hurt_baby"
	SoundTurtleLayEgg      = "minecraft:entity.turtle.lay_egg"
	SoundTurtleShamble     = "minecraft:entity.turtle.shamble"
	SoundTurtleShambleBaby = "minecraft:entity.turtle.shamble_baby"
	SoundTurtleSwim        = "minecraft:entity.turtle.swim"

	SoundSquidAmbient     = "minecraft:entity.squid.ambient"
	SoundSquidDeath       = "minecraft:entity.squid.death"
	SoundSquidHurt        = "minecraft:entity.squid.hurt"
	SoundSquidSquirt      = "minecraft:entity.squid.squirt"
	SoundGlowSquidAmbient = "minecraft:entity.glow_squid.ambient"
	SoundGlowSquidDeath   = "minecraft:entity.glow_squid.death"
	SoundGlowSquidHurt    = "minecraft:entity.glow_squid.hurt"
	SoundGlowSquidSquirt  = "minecraft:entity.glow_squid.squirt"

	SoundCodDeath          = "minecraft:entity.cod.death"
	SoundCodFlop           = "minecraft:entity.cod.flop"
	SoundCodHurt           = "minecraft:entity.cod.hurt"
	SoundSalmonDeath       = "minecraft:entity.salmon.death"
	SoundSalmonFlop        = "minecraft:entity.salmon.flop"
	SoundSalmonHurt        = "minecraft:entity.salmon.hurt"
	SoundTropicalFishDeath = "minecraft:entity.tropical_fish.death"
	SoundTropicalFishFlop  = "minecraft:entity.tropical_fish.flop"
	SoundTropicalFishHurt  = "minecraft:entity.tropical_fish.hurt"
	SoundPufferfishBlowOut = "minecraft:entity.puffer_fish.blow_out"
	SoundPufferfishBlowUp  = "minecraft:entity.puffer_fish.blow_up"
	SoundPufferfishDeath   = "minecraft:entity.puffer_fish.death"
	SoundPufferfishFlop    = "minecraft:entity.puffer_fish.flop"
	SoundPufferfishHurt    = "minecraft:entity.puffer_fish.hurt"
	SoundPufferfishSting   = "minecraft:entity.puffer_fish.sting"
	SoundBucketFillFish    = "minecraft:item.bucket.fill_fish"
	SoundBucketEmptyFish   = "minecraft:item.bucket.empty_fish"

	SoundGuardianAmbient      = "minecraft:entity.guardian.ambient"
	SoundGuardianAmbientLand  = "minecraft:entity.guardian.ambient_land"
	SoundGuardianAttack       = "minecraft:entity.guardian.attack"
	SoundGuardianDeath        = "minecraft:entity.guardian.death"
	SoundGuardianDeathLand    = "minecraft:entity.guardian.death_land"
	SoundGuardianFlop         = "minecraft:entity.guardian.flop"
	SoundGuardianHurt         = "minecraft:entity.guardian.hurt"
	SoundGuardianHurtLand     = "minecraft:entity.guardian.hurt_land"
	SoundElderGuardianAmbient = "minecraft:entity.elder_guardian.ambient"
	SoundElderGuardianCurse   = "minecraft:entity.elder_guardian.curse"
	SoundElderGuardianDeath   = "minecraft:entity.elder_guardian.death"
	SoundElderGuardianHurt    = "minecraft:entity.elder_guardian.hurt"
)

// DolphinBehaviorState holds the server-side state for a `minecraft:dolphin`.
type DolphinBehaviorState struct {
	EntityID         int32
	GotFish          bool
	CanFindTreasure  bool
	TreasureX        int
	TreasureY        int
	TreasureZ        int
	HasTreasurePos   bool
	AirSupplyTicks   int
	MoistnessTicks   int
	PlayItemCooldown int
}

// TurtleBehaviorState holds the server-side state for a `minecraft:turtle`.
type TurtleBehaviorState struct {
	EntityID       int32
	HomeX          int
	HomeY          int
	HomeZ          int
	HasEgg         bool
	TravellingHome bool
	LayingEgg      bool
	LayEggCounter  int
	IsBaby         bool
}

// SquidBehaviorState holds the server-side state for a `minecraft:squid` or
// `minecraft:glow_squid`.
type SquidBehaviorState struct {
	EntityID           int32
	IsGlowSquid        bool
	DarkTicksRemaining int32
	OutOfWaterTicks    int
	SwimTimer          int
	SwimDirX           float64
	SwimDirY           float64
	SwimDirZ           float64
}

// FishBehaviorState holds the server-side state for `minecraft:cod`,
// `minecraft:salmon`, `minecraft:tropical_fish`, and `minecraft:pufferfish`.
type FishBehaviorState struct {
	EntityID           int32
	FishType           string
	FromBucket         bool
	SchoolLeaderID     int32
	OutOfWaterTicks    int
	SalmonSize         string // "small", "medium", "large"
	TropicalVariant    int32  // Packed 32-bit variant (size | pattern<<8 | baseColor<<16 | patternColor<<24)
	PuffState          int32  // 0 = deflated, 1 = half-puffed, 2 = fully puffed
	DeflateTimer       int
	StingCooldownTicks int
}

// GuardianBehaviorState holds the server-side state for a `minecraft:guardian`
// or `minecraft:elder_guardian`.
type GuardianBehaviorState struct {
	EntityID            int32
	IsElder             bool
	Moving              bool
	AttackTargetID      int32 // Synced `DATA_ID_ATTACK_TARGET` (0 during -10..-1 windup, targetID at >= 0)
	GoalTargetID        int32 // Internal `Mob.target` (`GuardianAttackGoal`)
	AttackGoalActive    bool
	AttackTime          int // `GuardianAttackGoal.attackTime` (`-10 .. getAttackDuration()`)
	UnseenTargetTicks   int
	LaserChargeTicks    int
	FatigueCooldown     int
	TickCount           int
	OutOfWaterTicks     int
	SwimTimer           int
	SwimDirX            float64
	SwimDirY            float64
	SwimDirZ            float64
	HasHome             bool
	HomeX               float64
	HomeY               float64
	HomeZ               float64
	HomeRadius          float64
	PersistenceRequired bool
	Silent              bool
}

// TurtleEggPlaceHook is an optional callback invoked when a pregnant turtle
// finishes digging on a sand beach and places 1..4 `minecraft:turtle_egg`
// blocks at (x, y, z) in dimension.
type TurtleEggPlaceHook func(dimension string, x, y, z int, eggCount int) bool

type bucketedFishInfo struct {
	FishType        string
	SalmonSize      string
	TropicalVariant int32
	Health          float32
}

type serverAquaticManager struct {
	mu            sync.RWMutex
	dolphins      map[int32]*DolphinBehaviorState
	turtles       map[int32]*TurtleBehaviorState
	squids        map[int32]*SquidBehaviorState
	fish          map[int32]*FishBehaviorState
	guardians     map[int32]*GuardianBehaviorState
	bucketedFish  map[*PlayerSession]bucketedFishInfo
	turtleEggHook TurtleEggPlaceHook
}

var aquaticManagers sync.Map // map[*Server]*serverAquaticManager

func (s *Server) aquaticManager() *serverAquaticManager {
	if s == nil {
		return &serverAquaticManager{
			dolphins:     make(map[int32]*DolphinBehaviorState),
			turtles:      make(map[int32]*TurtleBehaviorState),
			squids:       make(map[int32]*SquidBehaviorState),
			fish:         make(map[int32]*FishBehaviorState),
			guardians:    make(map[int32]*GuardianBehaviorState),
			bucketedFish: make(map[*PlayerSession]bucketedFishInfo),
		}
	}
	if v, ok := aquaticManagers.Load(s); ok {
		return v.(*serverAquaticManager)
	}
	mgr := &serverAquaticManager{
		dolphins:     make(map[int32]*DolphinBehaviorState),
		turtles:      make(map[int32]*TurtleBehaviorState),
		squids:       make(map[int32]*SquidBehaviorState),
		fish:         make(map[int32]*FishBehaviorState),
		guardians:    make(map[int32]*GuardianBehaviorState),
		bucketedFish: make(map[*PlayerSession]bucketedFishInfo),
	}
	actual, _ := aquaticManagers.LoadOrStore(s, mgr)
	return actual.(*serverAquaticManager)
}

// IsAquaticMob reports whether typeName is one of the aquatic mob types in
// vanilla 26.1.2.
func IsAquaticMob(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case MobTypeDolphin, MobTypeTurtle, MobTypeSquid, MobTypeGlowSquid,
		MobTypeCod, MobTypeSalmon, MobTypeTropicalFish, MobTypePufferfish,
		MobTypeGuardian, MobTypeElderGuardian, MobTypeAxolotl, MobTypeTadpole:
		return true
	default:
		return false
	}
}

// IsSchoolingFishType reports whether typeName is a schooling fish species
// (`minecraft:cod`, `minecraft:salmon`, or `minecraft:tropical_fish`).
func IsSchoolingFishType(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case MobTypeCod, MobTypeSalmon, MobTypeTropicalFish:
		return true
	default:
		return false
	}
}

// IsFishMobType reports whether typeName is one of the 4 bucketable fish mobs
// (`cod`, `salmon`, `tropical_fish`, `pufferfish`).
func IsFishMobType(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case MobTypeCod, MobTypeSalmon, MobTypeTropicalFish, MobTypePufferfish:
		return true
	default:
		return false
	}
}

// IsDolphinFoodItem reports whether itemName is a raw fish item that can feed
// a dolphin (`minecraft:cod` or `minecraft:salmon`) to gain its trust and
// trigger treasure escorting.
func IsDolphinFoodItem(itemName string) bool {
	switch canonicalResourceName(itemName) {
	case "minecraft:cod", "minecraft:salmon":
		return true
	default:
		return false
	}
}

// IsTurtleBreedingFoodItem reports whether itemName is `minecraft:seagrass`,
// used to breed adult turtles and accelerate baby turtle growth.
func IsTurtleBreedingFoodItem(itemName string) bool {
	return canonicalResourceName(itemName) == TurtleBreedingFoodItemID
}

// PackTropicalFishVariant packs a tropical fish's size (0=small, 1=large),
// pattern (0..5), base dye color (0..15), and pattern dye color (0..15) into
// the 32-bit integer format used by `TropicalFish.DATA_ID_TYPE_VARIANT`.
func PackTropicalFishVariant(size, pattern, baseColor, patternColor int) int32 {
	return int32((size & 0xFF) | ((pattern & 0xFF) << 8) | ((baseColor & 0xFF) << 16) | ((patternColor & 0xFF) << 24))
}

// UnpackTropicalFishVariant unpacks a 32-bit tropical fish variant integer into
// size (0..1), pattern (0..5), baseColor (0..15), and patternColor (0..15).
func UnpackTropicalFishVariant(variant int32) (size, pattern, baseColor, patternColor int) {
	u := uint32(variant)
	return int(u & 0xFF), int((u >> 8) & 0xFF), int((u >> 16) & 0xFF), int((u >> 24) & 0xFF)
}

// EncodeGlowSquidDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating `GlowSquid.DATA_DARK_TICKS_REMAINING` (index 16, INT serializer 1).
func EncodeGlowSquidDataPacket(entityID, darkTicks int32) []byte {
	w := protocol.NewWriter(16)
	w.VarInt(entityID)
	w.Byte(EntityDataGlowSquidDarkTicksID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(darkTicks)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeGlowSquidDataPacket decodes a ClientboundSetEntityDataPacket produced
// by EncodeGlowSquidDataPacket.
func DecodeGlowSquidDataPacket(r *protocol.Reader) (entityID, darkTicks int32, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, 0, err
	}
	idx, err := r.ReadByte()
	if err != nil {
		return 0, 0, err
	}
	if idx != EntityDataGlowSquidDarkTicksID {
		return 0, 0, errors.New("aquatic: unexpected glow squid data index")
	}
	ser, err := r.VarInt()
	if err != nil {
		return 0, 0, err
	}
	if ser != EntityDataSerializerInt {
		return 0, 0, errors.New("aquatic: unexpected glow squid serializer")
	}
	darkTicks, err = r.VarInt()
	if err != nil {
		return 0, 0, err
	}
	end, err := r.ReadByte()
	if err != nil {
		return 0, 0, err
	}
	if end != 0xFF {
		return 0, 0, errors.New("aquatic: missing SynchedEntityData end byte")
	}
	return entityID, darkTicks, nil
}

// EncodePufferfishDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating `AbstractFish.FROM_BUCKET` (index 16, BOOLEAN) and
// `Pufferfish.PUFF_STATE` (index 17, INT: 0..2).
func EncodePufferfishDataPacket(entityID int32, fromBucket bool, puffState int32) []byte {
	w := protocol.NewWriter(20)
	w.VarInt(entityID)
	w.Byte(EntityDataFishFromBucketID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(fromBucket)
	w.Byte(EntityDataPufferfishPuffStateID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(puffState)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodePufferfishDataPacket decodes a ClientboundSetEntityDataPacket produced
// by EncodePufferfishDataPacket.
func DecodePufferfishDataPacket(r *protocol.Reader) (entityID int32, fromBucket bool, puffState int32, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, 0, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, false, 0, err
		}
		if idx == 0xFF {
			break
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, false, 0, err
		}
		switch idx {
		case EntityDataFishFromBucketID:
			if ser != EntityDataSerializerBool {
				return 0, false, 0, errors.New("aquatic: unexpected fish from_bucket serializer")
			}
			fromBucket, err = r.Bool()
			if err != nil {
				return 0, false, 0, err
			}
		case EntityDataPufferfishPuffStateID:
			if ser != EntityDataSerializerInt {
				return 0, false, 0, errors.New("aquatic: unexpected pufferfish puff_state serializer")
			}
			puffState, err = r.VarInt()
			if err != nil {
				return 0, false, 0, err
			}
		default:
			return 0, false, 0, errors.New("aquatic: unexpected pufferfish data index")
		}
	}
	return entityID, fromBucket, puffState, nil
}

// EncodeGuardianDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating `Guardian.DATA_ID_MOVING` (index 16, BOOLEAN) and
// `Guardian.DATA_ID_ATTACK_TARGET` (index 17, INT).
func EncodeGuardianDataPacket(entityID int32, moving bool, attackTargetID int32) []byte {
	w := protocol.NewWriter(20)
	w.VarInt(entityID)
	w.Byte(EntityDataGuardianMovingID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(moving)
	w.Byte(EntityDataGuardianAttackTargetID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(attackTargetID)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeGuardianDataPacket decodes a ClientboundSetEntityDataPacket produced
// by EncodeGuardianDataPacket.
func DecodeGuardianDataPacket(r *protocol.Reader) (entityID int32, moving bool, attackTargetID int32, err error) {
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, 0, err
	}
	for {
		idx, err := r.ReadByte()
		if err != nil {
			return 0, false, 0, err
		}
		if idx == 0xFF {
			break
		}
		ser, err := r.VarInt()
		if err != nil {
			return 0, false, 0, err
		}
		switch idx {
		case EntityDataGuardianMovingID:
			if ser != EntityDataSerializerBool {
				return 0, false, 0, errors.New("aquatic: unexpected guardian moving serializer")
			}
			moving, err = r.Bool()
			if err != nil {
				return 0, false, 0, err
			}
		case EntityDataGuardianAttackTargetID:
			if ser != EntityDataSerializerInt {
				return 0, false, 0, errors.New("aquatic: unexpected guardian target serializer")
			}
			attackTargetID, err = r.VarInt()
			if err != nil {
				return 0, false, 0, err
			}
		default:
			return 0, false, 0, errors.New("aquatic: unexpected guardian data index")
		}
	}
	return entityID, moving, attackTargetID, nil
}

// isEntityInWater checks via `s.EntitySubmergedFluidDepth` (`cache.FluidHeightAt`)
// whether the entity at `(x, y, z)` in `dimension` has its feet submerged in water.
func (s *Server) isEntityInWater(dimension string, x, y, z float64) bool {
	if s == nil {
		return false
	}
	_, fh, kind, submerged := s.EntitySubmergedFluidDepth(dimension, x, y, z)
	return submerged && fh > 0 && kind == world.FluidWater
}

// isEntityEyesUnderWater checks whether the entity's eye level (`y + eyeOffset`)
// is submerged in water (`cache.FluidHeightAt`).
func (s *Server) isEntityEyesUnderWater(dimension string, x, y, z, eyeOffset float64) bool {
	return s.isEntityInWater(dimension, x, y+eyeOffset, z)
}

// InteractWithAquaticMob routes right-click player interactions on a dolphin,
// turtle, or fish entity to the appropriate handler.
func (s *Server) InteractWithAquaticMob(session *PlayerSession, entityID int32, rng *rand.Rand) (handled bool) {
	if s == nil || s.entities == nil || session == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return false
	}
	switch canonicalResourceName(ent.TypeName) {
	case MobTypeDolphin:
		return s.InteractWithDolphin(session, entityID)
	case MobTypeTurtle:
		h, _ := s.InteractWithTurtle(session, entityID, rng)
		return h
	case MobTypeCod, MobTypeSalmon, MobTypeTropicalFish, MobTypePufferfish:
		_, caught := s.CatchAquaticMobInBucket(session, entityID)
		return caught
	default:
		return false
	}
}

// ============================================================================
// 6. MAIN AQUATIC MOBS TICK LOOP
// ============================================================================

// TickAquaticMobs steps all live Dolphins, Turtles, Squids, Glow Squids, Fish
// (`cod`, `salmon`, `tropical_fish`, `pufferfish`), Guardians, and Elder
// Guardians by 1 server tick (20 TPS), relying on `EntitySubmergedFluidDepth`
// (`cache.FluidHeightAt`) and `StepEntityFluidAndBubbleColumn` (`cache.BubbleColumnVelocityAt`).
func (s *Server) TickAquaticMobs(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	s.tickDolphins(rng)
	s.tickTurtles(rng)
	s.tickSquids(rng)
	s.tickFish(rng)
	s.tickGuardians(rng)
}
