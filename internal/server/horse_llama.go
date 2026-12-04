package server

import (
	"math/rand"
	"sync"

	"regionio/internal/world"
)

// Equine (Horse, Donkey, Mule, Skeleton Horse, Zombie Horse), Llama, Trader Llama,
// Llama Spit, and Wandering Trader constants for Minecraft 26.1.2 (protocol 775).
const (
	MobTypeSkeletonHorse   = "minecraft:skeleton_horse"
	MobTypeZombieHorse     = "minecraft:zombie_horse"
	MobTypeWanderingTrader = "minecraft:wandering_trader"
	EntityTypeLlamaSpit    = "minecraft:llama_spit"
	EntityTypeLightning    = "minecraft:lightning_bolt"

	// BuiltInRegistries.ENTITY_TYPE numeric network IDs in Minecraft 26.1.2 (protocol 775).
	EntityTypeLightningBoltID   int = 77
	EntityTypeLlamaSpitID       int = 79
	EntityTypeSkeletonHorseID   int = 116
	EntityTypeWanderingTraderID int = 141
	EntityTypeZombieHorseID     int = 151

	// Equine & Llama randomized attribute ranges (vanilla 26.1.2 AbstractHorse).
	MinEquineMaxHealth     float32 = 15.0
	MaxEquineMaxHealth     float32 = 30.0
	MinHorseMovementSpeed  float64 = 0.1125
	MaxHorseMovementSpeed  float64 = 0.3375
	DonkeyMovementSpeed    float64 = 0.175
	MinHorseJumpStrength   float64 = 0.4
	MaxHorseJumpStrength   float64 = 1.0
	DonkeyJumpStrength     float64 = 0.5
	SkeletonHorseMaxHealth float32 = 15.0
	SkeletonHorseSpeed     float64 = 0.2
	ZombieHorseMaxHealth   float32 = 25.0
	ZombieHorseSpeed       float64 = 0.2
	WanderingTraderMaxHP   float32 = 20.0
	LlamaMovementSpeed     float64 = 0.175
	LlamaJumpStrength      float64 = 0.5

	// Equine inventory & equipment constants.
	EquineChestSlotCount = 15 // Donkey / Mule chest slots (3x5); Llama has 3 * Strength (3..15)
	MinLlamaStrength     = 1
	MaxLlamaStrength     = 5
	EquipmentSlotBody    = byte(6) // EquipmentSlot.BODY in 26.1.2 ClientboundSetEquipmentPacket

	// Horse coat variants (0..6) and markings (0..4) packed as Variant | (Markings << 8).
	HorseVariantWhite     int32 = 0
	HorseVariantCreamy    int32 = 1
	HorseVariantChestnut  int32 = 2
	HorseVariantBrown     int32 = 3
	HorseVariantBlack     int32 = 4
	HorseVariantGray      int32 = 5
	HorseVariantDarkBrown int32 = 6
	HorseVariantCount     int32 = 7

	HorseMarkingNone       int32 = 0
	HorseMarkingWhite      int32 = 1
	HorseMarkingWhiteField int32 = 2
	HorseMarkingWhiteDots  int32 = 3
	HorseMarkingBlackDots  int32 = 4
	HorseMarkingCount      int32 = 5

	// Llama variants (0..3).
	LlamaVariantCreamy int32 = 0
	LlamaVariantWhite  int32 = 1
	LlamaVariantBrown  int32 = 2
	LlamaVariantGray   int32 = 3
	LlamaVariantCount  int32 = 4

	// SynchedEntityData indices in Minecraft 26.1.2 (protocol 775).
	EntityDataHorseTypeVariantID byte = 18 // Horse.DATA_ID_TYPE_VARIANT (INT serializer 1)
	EntityDataChestedHorseID     byte = 18 // AbstractChestedHorse.DATA_ID_CHEST (BOOLEAN serializer 8)
	EntityDataLlamaStrengthID    byte = 19 // Llama.DATA_STRENGTH_ID (INT serializer 1, 1..5)
	EntityDataLlamaVariantID     byte = 20 // Llama.DATA_VARIANT_ID (INT serializer 1, 0..3)

	// AbstractHorse flags (index 17 byte).
	AbstractHorseFlagBred      byte = 0x08
	AbstractHorseFlagEating    byte = 0x10
	AbstractHorseFlagOpenMouth byte = 0x40

	// Skeleton trap constants.
	SkeletonTrapMaxAgeTicks     int     = 18000 // 15 minutes (18000 ticks) before an untriggered trap despawns
	SkeletonTrapTriggerDistance float64 = 10.0  // Triggers when a player approaches within 10 blocks
	SkeletonTrapExtraHorsemen   int     = 3     // Spawns 3 additional skeleton horsemen (4 total)

	// Wandering Trader constants.
	WanderingTraderDefaultDespawnTicks int = 48000 // 40 minutes (2 MC days)

	// Llama spit projectile constants.
	LlamaSpitDamage       float32 = 1.0
	LlamaSpitSpeed        float64 = 1.1
	LlamaSpitGravity      float64 = 0.06
	LlamaSpitDrag         float64 = 0.99
	LlamaSpitMaxAgeTicks  int     = 100
	LlamaSpitHitboxRadius float64 = 0.65
	LlamaSpitCooldown     int     = 40

	// Canonical sound effects for Horses, Donkeys, Mules, Llamas, Skeleton/Zombie Horses, and Wandering Traders.
	SoundHorseAmbient               = "minecraft:entity.horse.ambient"
	SoundHorseAngry                 = "minecraft:entity.horse.angry"
	SoundHorseArmor                 = "minecraft:entity.horse.armor"
	SoundHorseDeath                 = "minecraft:entity.horse.death"
	SoundHorseEat                   = "minecraft:entity.horse.eat"
	SoundHorseGallop                = "minecraft:entity.horse.gallop"
	SoundHorseHurt                  = "minecraft:entity.horse.hurt"
	SoundHorseJump                  = "minecraft:entity.horse.jump"
	SoundHorseSaddle                = "minecraft:entity.horse.saddle"
	SoundDonkeyAmbient              = "minecraft:entity.donkey.ambient"
	SoundDonkeyAngry                = "minecraft:entity.donkey.angry"
	SoundDonkeyChest                = "minecraft:entity.donkey.chest"
	SoundDonkeyDeath                = "minecraft:entity.donkey.death"
	SoundDonkeyEat                  = "minecraft:entity.donkey.eat"
	SoundDonkeyHurt                 = "minecraft:entity.donkey.hurt"
	SoundMuleAmbient                = "minecraft:entity.mule.ambient"
	SoundMuleAngry                  = "minecraft:entity.mule.angry"
	SoundMuleChest                  = "minecraft:entity.mule.chest"
	SoundMuleDeath                  = "minecraft:entity.mule.death"
	SoundMuleEat                    = "minecraft:entity.mule.eat"
	SoundMuleHurt                   = "minecraft:entity.mule.hurt"
	SoundLlamaAmbient               = "minecraft:entity.llama.ambient"
	SoundLlamaAngry                 = "minecraft:entity.llama.angry"
	SoundLlamaChest                 = "minecraft:entity.llama.chest"
	SoundLlamaDeath                 = "minecraft:entity.llama.death"
	SoundLlamaEat                   = "minecraft:entity.llama.eat"
	SoundLlamaHurt                  = "minecraft:entity.llama.hurt"
	SoundLlamaSpit                  = "minecraft:entity.llama.spit"
	SoundLlamaSwag                  = "minecraft:entity.llama.swag"
	SoundSkeletonHorseAmbient       = "minecraft:entity.skeleton_horse.ambient"
	SoundSkeletonHorseDeath         = "minecraft:entity.skeleton_horse.death"
	SoundSkeletonHorseHurt          = "minecraft:entity.skeleton_horse.hurt"
	SoundZombieHorseAmbient         = "minecraft:entity.zombie_horse.ambient"
	SoundZombieHorseDeath           = "minecraft:entity.zombie_horse.death"
	SoundZombieHorseHurt            = "minecraft:entity.zombie_horse.hurt"
	SoundWanderingTraderDrinkMilk   = "minecraft:entity.wandering_trader.drink_milk"
	SoundWanderingTraderDrinkPotion = "minecraft:entity.wandering_trader.drink_potion"
	SoundWanderingTraderNo          = "minecraft:entity.wandering_trader.no"
	SoundWanderingTraderTrade       = "minecraft:entity.wandering_trader.trade"
	SoundWanderingTraderYes         = "minecraft:entity.wandering_trader.yes"
	SoundWanderingTraderHurt        = "minecraft:entity.wandering_trader.hurt"
	SoundWanderingTraderDeath       = "minecraft:entity.wandering_trader.death"
)

// EquineAndLlamaState holds extended attributes, variant/markings, armor/carpet,
// chest inventory, riding/jump state, and skeleton-trap state for a horse,
// donkey, mule, skeleton_horse, zombie_horse, llama, or trader_llama.
type EquineAndLlamaState struct {
	EntityID         int32                                 `json:"entity_id"`
	TypeName         string                                `json:"type_name"`
	MaxHealth        float32                               `json:"max_health"`
	MovementSpeed    float64                               `json:"movement_speed"`
	JumpStrength     float64                               `json:"jump_strength"`
	HorseVariant     int32                                 `json:"horse_variant"`
	HorseMarkings    int32                                 `json:"horse_markings"`
	LlamaVariant     int32                                 `json:"llama_variant"`
	LlamaStrength    int32                                 `json:"llama_strength"`
	CarpetColor      int32                                 `json:"carpet_color"` // -1 when no carpet equipped
	ArmorItem        world.ItemStack                       `json:"armor_item"`
	HasChest         bool                                  `json:"has_chest"`
	ChestItems       [EquineChestSlotCount]world.ItemStack `json:"chest_items"`
	RiderEntityID    int32                                 `json:"rider_entity_id"`
	JumpPower        int32                                 `json:"jump_power"`
	RearingTicks     int                                   `json:"rearing_ticks"`
	SkeletonTrap     bool                                  `json:"skeleton_trap"`
	SkeletonTrapTime int                                   `json:"skeleton_trap_time"`
	TraderOwnerID    int32                                 `json:"trader_owner_id"`
	SpitCooldown     int                                   `json:"spit_cooldown"`
}

// LlamaSpitState tracks an active `minecraft:llama_spit` projectile entity.
type LlamaSpitState struct {
	EntityID        int32
	ShooterEntityID int32
	AgeTicks        int
}

// WanderingTraderState tracks an active `minecraft:wandering_trader` entity and
// its despawn timer, night invisibility state, and linked trader llamas.
type WanderingTraderState struct {
	EntityID       int32   `json:"entity_id"`
	DespawnDelay   int     `json:"despawn_delay"`
	InvisibleNight bool    `json:"invisible_night"`
	LlamaIDs       []int32 `json:"llama_ids"`
}

type serverEquineManager struct {
	mu      sync.RWMutex
	equines map[int32]*EquineAndLlamaState
	spits   map[int32]*LlamaSpitState
	traders map[int32]*WanderingTraderState
}

var equineManagers sync.Map // map[*Server]*serverEquineManager

func (s *Server) equineManager() *serverEquineManager {
	if s == nil {
		return &serverEquineManager{
			equines: make(map[int32]*EquineAndLlamaState),
			spits:   make(map[int32]*LlamaSpitState),
			traders: make(map[int32]*WanderingTraderState),
		}
	}
	if v, ok := equineManagers.Load(s); ok {
		return v.(*serverEquineManager)
	}
	mgr := &serverEquineManager{
		equines: make(map[int32]*EquineAndLlamaState),
		spits:   make(map[int32]*LlamaSpitState),
		traders: make(map[int32]*WanderingTraderState),
	}
	actual, _ := equineManagers.LoadOrStore(s, mgr)
	return actual.(*serverEquineManager)
}

// --- Vehicle Hooks Integration (Agent B 943fdd5) ---

// IsVehicleEntity reports whether entityID is an active minecart or boat/raft entity.
func (s *Server) IsVehicleEntity(entityID int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	return ent != nil && IsVehicleEntity(ent.TypeName)
}

// MountEntityInVehicle mounts passengerEntityID into vehicleEntityID (boat or
// rideable minecart), returning true if mounted.
func (s *Server) MountEntityInVehicle(passengerEntityID, vehicleEntityID int32) bool {
	if s == nil {
		return false
	}
	_, ok := s.MountEntityOnVehicle(passengerEntityID, vehicleEntityID)
	return ok
}

// EntityMountedVehicle returns the vehicle entity ID currently carrying
// passengerEntityID, or 0 if not riding a vehicle.
func (s *Server) EntityMountedVehicle(passengerEntityID int32) int32 {
	if s == nil || passengerEntityID <= 0 {
		return 0
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	return mgr.byPassengerEntity[passengerEntityID]
}

// DismountEntityFromVehicle dismounts passengerEntityID from any boat or
// minecart it is currently riding, placing it at a safe dismount position and
// broadcasting ClientboundSetPassengersPacket (0x6b).
func (s *Server) DismountEntityFromVehicle(passengerEntityID int32) bool {
	if s == nil || passengerEntityID <= 0 {
		return false
	}
	if sess := s.playerByEntityID(passengerEntityID); sess != nil {
		return s.DismountPlayerVehicle(sess)
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	vehicleID := mgr.byPassengerEntity[passengerEntityID]
	if vehicleID <= 0 {
		mgr.mu.Unlock()
		return false
	}
	delete(mgr.byPassengerEntity, passengerEntityID)
	var passengersCopy []int32
	if st := mgr.vehicles[vehicleID]; st != nil {
		for i, pid := range st.Passengers {
			if pid == passengerEntityID {
				st.Passengers = append(st.Passengers[:i], st.Passengers[i+1:]...)
				break
			}
		}
		passengersCopy = make([]int32, len(st.Passengers))
		copy(passengersCopy, st.Passengers)
	}
	mgr.mu.Unlock()

	if s.entities != nil {
		if vehEnt := s.entities.Get(vehicleID); vehEnt != nil {
			dim := vehEnt.EffectiveDimension()
			cp := vehEnt.ChunkPos()
			dx, dy, dz := s.resolveSafeDismountPos(dim, vehEnt.X, vehEnt.Y, vehEnt.Z)
			s.entities.Update(passengerEntityID, func(e *world.Entity) {
				e.X = dx
				e.Y = dy
				e.Z = dz
				e.OnGround = true
			})
			s.broadcastVehiclePassengers(dim, cp.X, cp.Z, vehicleID, passengersCopy)
		}
	}
	return true
}

// --- Equine & Llama Classification, Attributes & Inheritance ---

// IsHorseLikeMob reports whether typeName is any horse-family mob (horse,
// donkey, mule, skeleton_horse, zombie_horse, llama, or trader_llama).
func IsHorseLikeMob(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case MobTypeHorse, MobTypeDonkey, MobTypeMule,
		MobTypeSkeletonHorse, MobTypeZombieHorse,
		MobTypeLlama, MobTypeTraderLlama:
		return true
	default:
		return false
	}
}

// IsChestedEquineMob reports whether typeName can equip a chest (donkey, mule,
// llama, or trader_llama).
func IsChestedEquineMob(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case MobTypeDonkey, MobTypeMule, MobTypeLlama, MobTypeTraderLlama:
		return true
	default:
		return false
	}
}

// PackHorseTypeVariant packs coat variant (0..6) and markings (0..4) into
// Horse.DATA_ID_TYPE_VARIANT: (variant & 0xFF) | ((markings & 0xFF) << 8).
func PackHorseTypeVariant(variant, markings int32) int32 {
	if variant < 0 {
		variant = 0
	}
	if markings < 0 {
		markings = 0
	}
	return (variant & 0xFF) | ((markings & 0xFF) << 8)
}

// UnpackHorseTypeVariant unpacks coat variant (0..6) and markings (0..4) from
// Horse.DATA_ID_TYPE_VARIANT.
func UnpackHorseTypeVariant(packed int32) (variant, markings int32) {
	return packed & 0xFF, (packed >> 8) & 0xFF
}

// RollEquineMaxHealth generates a vanilla 26.1.2 AbstractHorse max health in
// [15.0, 30.0] using 15 + rng.Intn(8) + rng.Intn(9).
func RollEquineMaxHealth(rng *rand.Rand) float32 {
	if rng == nil {
		return DefaultHorseMaxHealth
	}
	return float32(15 + rng.Intn(8) + rng.Intn(9))
}

// RollHorseMovementSpeed generates a vanilla 26.1.2 Horse movement speed in
// [0.1125, 0.3375]: (0.45 + 0.3*f1 + 0.3*f2 + 0.3*f3) * 0.25.
func RollHorseMovementSpeed(rng *rand.Rand) float64 {
	if rng == nil {
		return 0.225
	}
	return (0.45 + rng.Float64()*0.3 + rng.Float64()*0.3 + rng.Float64()*0.3) * 0.25
}

// RollHorseJumpStrength generates a vanilla 26.1.2 Horse jump strength in
// [0.4, 1.0]: 0.4 + 0.2*f1 + 0.2*f2 + 0.2*f3.
func RollHorseJumpStrength(rng *rand.Rand) float64 {
	if rng == nil {
		return 0.7
	}
	return 0.4 + rng.Float64()*0.2 + rng.Float64()*0.2 + rng.Float64()*0.2
}

// RollLlamaStrength rolls a wild Llama/Trader Llama strength in 1..5 using
// vanilla's distribution (1..3 base, with 1/3 chance to add up to +2).
func RollLlamaStrength(rng *rand.Rand) int32 {
	if rng == nil {
		return 3
	}
	str := int32(1 + rng.Intn(3))
	if rng.Intn(3) == 0 {
		str += int32(1 + rng.Intn(2))
	}
	if str > MaxLlamaStrength {
		str = MaxLlamaStrength
	}
	return str
}

// InheritEquineAttributes computes a bred foal/mule's MaxHealth, MovementSpeed,
// and JumpStrength from its two parents using vanilla 26.1.2 AbstractHorse
// inheritance (average of parentA, parentB, and a newly rolled random value,
// clamped to the valid equine bounds).
func InheritEquineAttributes(
	hpA, hpB float32,
	speedA, speedB float64,
	jumpA, jumpB float64,
	rng *rand.Rand,
) (childHP float32, childSpeed, childJump float64) {
	randHP := RollEquineMaxHealth(rng)
	childHP = (hpA + hpB + randHP) / 3.0
	if childHP < MinEquineMaxHealth {
		childHP = MinEquineMaxHealth
	}
	if childHP > MaxEquineMaxHealth {
		childHP = MaxEquineMaxHealth
	}

	randSpeed := RollHorseMovementSpeed(rng)
	childSpeed = (speedA + speedB + randSpeed) / 3.0
	if childSpeed < MinHorseMovementSpeed {
		childSpeed = MinHorseMovementSpeed
	}
	if childSpeed > MaxHorseMovementSpeed {
		childSpeed = MaxHorseMovementSpeed
	}

	randJump := RollHorseJumpStrength(rng)
	childJump = (jumpA + jumpB + randJump) / 3.0
	if childJump < MinHorseJumpStrength {
		childJump = MinHorseJumpStrength
	}
	if childJump > MaxHorseJumpStrength {
		childJump = MaxHorseJumpStrength
	}
	return childHP, childSpeed, childJump
}

// InheritHorseCoatAndMarkings selects a foal's coat color (0..6) and markings
// (0..4) from its two parents using vanilla 26.1.2 Horse.getOffspring rules:
//   - Coat: roll 0..8 -> 0..3 parentA, 4..7 parentB, 8 random (0..6).
//   - Markings: roll 0..4 -> 0..1 parentA, 2..3 parentB, 4 random (0..4).
func InheritHorseCoatAndMarkings(coatA, markA, coatB, markB int32, rng *rand.Rand) (coat, markings int32) {
	if rng == nil {
		return coatA, markA
	}
	cRoll := rng.Intn(9)
	switch {
	case cRoll < 4:
		coat = coatA
	case cRoll < 8:
		coat = coatB
	default:
		coat = int32(rng.Intn(int(HorseVariantCount)))
	}
	mRoll := rng.Intn(5)
	switch {
	case mRoll < 2:
		markings = markA
	case mRoll < 4:
		markings = markB
	default:
		markings = int32(rng.Intn(int(HorseMarkingCount)))
	}
	return coat, markings
}

// InheritLlamaStrength computes a baby llama's Strength (1..5) from its two
// parents according to vanilla 26.1.2 Llama.setOffspringAttributes.
func InheritLlamaStrength(strengthA, strengthB int32, rng *rand.Rand) int32 {
	maxParent := strengthA
	if strengthB > maxParent {
		maxParent = strengthB
	}
	if maxParent < MinLlamaStrength {
		maxParent = MinLlamaStrength
	}
	str := int32(1)
	if rng != nil {
		str = int32(1 + rng.Intn(int(maxParent)))
		if rng.Float32() < 0.03 {
			str++
		}
	} else {
		str = maxParent
	}
	if str < MinLlamaStrength {
		str = MinLlamaStrength
	}
	if str > MaxLlamaStrength {
		str = MaxLlamaStrength
	}
	return str
}

func (s *Server) ensureEquineState(entityID int32, typeName string, rng *rand.Rand) *EquineAndLlamaState {
	if s == nil || entityID <= 0 {
		return nil
	}
	norm := canonicalResourceName(typeName)
	mgr := s.equineManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	st, ok := mgr.equines[entityID]
	if ok && st != nil {
		return st
	}
	st = &EquineAndLlamaState{
		EntityID:    entityID,
		TypeName:    norm,
		CarpetColor: -1,
	}
	switch norm {
	case MobTypeHorse:
		st.MaxHealth = RollEquineMaxHealth(rng)
		st.MovementSpeed = RollHorseMovementSpeed(rng)
		st.JumpStrength = RollHorseJumpStrength(rng)
		if rng != nil {
			st.HorseVariant = int32(rng.Intn(int(HorseVariantCount)))
			st.HorseMarkings = int32(rng.Intn(int(HorseMarkingCount)))
		}
	case MobTypeDonkey:
		st.MaxHealth = RollEquineMaxHealth(rng)
		st.MovementSpeed = DonkeyMovementSpeed
		st.JumpStrength = DonkeyJumpStrength
	case MobTypeMule:
		st.MaxHealth = RollEquineMaxHealth(rng)
		st.MovementSpeed = RollHorseMovementSpeed(rng)
		st.JumpStrength = RollHorseJumpStrength(rng)
	case MobTypeSkeletonHorse:
		st.MaxHealth = SkeletonHorseMaxHealth
		st.MovementSpeed = SkeletonHorseSpeed
		st.JumpStrength = RollHorseJumpStrength(rng)
	case MobTypeZombieHorse:
		st.MaxHealth = ZombieHorseMaxHealth
		st.MovementSpeed = RollZombieHorseMovementSpeed(rng)
		st.JumpStrength = RollZombieHorseJumpStrength(rng)
	case MobTypeLlama, MobTypeTraderLlama:
		st.MaxHealth = RollEquineMaxHealth(rng)
		st.MovementSpeed = LlamaMovementSpeed
		st.JumpStrength = LlamaJumpStrength
		st.LlamaStrength = RollLlamaStrength(rng)
		if rng != nil {
			st.LlamaVariant = int32(rng.Intn(int(LlamaVariantCount)))
		}
	default:
		st.MaxHealth = DefaultHorseMaxHealth
		st.MovementSpeed = 0.225
		st.JumpStrength = 0.7
	}
	mgr.equines[entityID] = st
	return st
}

// GetEquineState returns a snapshot of the EquineAndLlamaState for entityID.
func (s *Server) GetEquineState(entityID int32) (EquineAndLlamaState, bool) {
	if s == nil || entityID <= 0 {
		return EquineAndLlamaState{}, false
	}
	mgr := s.equineManager()
	mgr.mu.RLock()
	st, ok := mgr.equines[entityID]
	var out EquineAndLlamaState
	if ok && st != nil {
		out = *st
	}
	mgr.mu.RUnlock()
	return out, ok && st != nil
}

// --- Additional Helper Accessors & Compatibility Wrappers ---

const (
	DefaultSkeletonHorseMaxHealth     float32 = SkeletonHorseMaxHealth
	DefaultZombieHorseMaxHealth       float32 = ZombieHorseMaxHealth
	DefaultWanderingTraderMaxHealth   float32 = WanderingTraderMaxHP
	DonkeyDefaultSpeed                float64 = DonkeyMovementSpeed
	EquineMinMaxHealth                float32 = MinEquineMaxHealth
	EquineMaxMaxHealth                float32 = MaxEquineMaxHealth
	HorseMinSpeed                     float64 = MinHorseMovementSpeed
	HorseMaxSpeed                     float64 = MaxHorseMovementSpeed
	HorseMinJumpStrength              float64 = MinHorseJumpStrength
	HorseMaxJumpStrength              float64 = MaxHorseJumpStrength
	DonkeyMuleChestSlots              int     = EquineChestSlotCount
	DiamondHorseArmorItemID                   = "minecraft:diamond_horse_armor"
	HorseMarkingsWhiteField           int32   = HorseMarkingWhiteField
	HorseMarkingsWhiteDots            int32   = HorseMarkingWhiteDots
	WanderingTraderOrdinaryOfferCount         = 5
	WanderingTraderSpecialOfferCount          = 1
	SkeletonTrapHorsemanCount                 = 4
)

func (s *Server) initEquineOrLlamaOnSpawn(entityID int32, typeName string, rng *rand.Rand) {
	if s == nil || entityID <= 0 {
		return
	}
	_ = s.ensureEquineState(entityID, typeName, rng)
}

// EquineMaxHealth returns the randomized or inherited MaxHealth of entityID,
// falling back to ResolveMobMaxHealth if not yet initialized.
func (s *Server) EquineMaxHealth(entityID int32) float32 {
	if st, ok := s.GetEquineState(entityID); ok && st.MaxHealth > 0 {
		return st.MaxHealth
	}
	if s != nil && s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			return ResolveMobMaxHealth(ent.TypeName)
		}
	}
	return DefaultHorseMaxHealth
}

func (s *Server) inheritEquineOrLlamaTraits(parentA, parentB, offspringID int32, offspringType string, rng *rand.Rand) {
	if s == nil || offspringID <= 0 {
		return
	}
	norm := canonicalResourceName(offspringType)
	stA, _ := s.GetEquineState(parentA)
	stB, _ := s.GetEquineState(parentB)
	if stA.MaxHealth <= 0 {
		stA.MaxHealth = DefaultHorseMaxHealth
		stA.MovementSpeed = 0.225
		stA.JumpStrength = 0.7
		stA.LlamaStrength = 3
	}
	if stB.MaxHealth <= 0 {
		stB.MaxHealth = DefaultHorseMaxHealth
		stB.MovementSpeed = 0.225
		stB.JumpStrength = 0.7
		stB.LlamaStrength = 3
	}
	child := s.ensureEquineState(offspringID, norm, rng)
	cHP, cSpd, cJmp := InheritEquineAttributes(
		stA.MaxHealth, stB.MaxHealth,
		stA.MovementSpeed, stB.MovementSpeed,
		stA.JumpStrength, stB.JumpStrength,
		rng,
	)
	mgr := s.equineManager()
	mgr.mu.Lock()
	child.MaxHealth = cHP
	child.MovementSpeed = cSpd
	child.JumpStrength = cJmp
	if norm == MobTypeHorse {
		child.HorseVariant, child.HorseMarkings = InheritHorseCoatAndMarkings(
			stA.HorseVariant, stA.HorseMarkings,
			stB.HorseVariant, stB.HorseMarkings,
			rng,
		)
	} else if norm == MobTypeLlama || norm == MobTypeTraderLlama {
		child.LlamaStrength = InheritLlamaStrength(stA.LlamaStrength, stB.LlamaStrength, rng)
		if rng != nil && rng.Intn(2) == 1 {
			child.LlamaVariant = stB.LlamaVariant
		} else {
			child.LlamaVariant = stA.LlamaVariant
		}
	}
	mgr.mu.Unlock()
	s.SetMobHealth(offspringID, cHP)
}
