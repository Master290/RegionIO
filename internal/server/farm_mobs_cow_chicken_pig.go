package server

import (
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ============================================================================
// 7. COW, CHICKEN & PIG: 26.1.2 Variants, Eggs, Pig Boost/Lightning & Loot
// ============================================================================

// AllFarmAnimalTempVariants returns a copy of the 3 vanilla 26.1.2 farm animal
// temperature variants (`minecraft:temperate`, `minecraft:warm`, `minecraft:cold`).
func AllFarmAnimalTempVariants() []string {
	out := make([]string, len(allFarmAnimalTempVariants))
	copy(out, allFarmAnimalTempVariants)
	return out
}

// FarmAnimalTempVariantIndex returns the network registry index (`0..2`) for a
// temperature variant (`temperate = 0`, `warm = 1`, `cold = 2`).
func FarmAnimalTempVariantIndex(variant string) int32 {
	switch canonicalResourceName(variant) {
	case FarmAnimalTempWarm:
		return 1
	case FarmAnimalTempCold:
		return 2
	default:
		return 0
	}
}

// ResolveFarmAnimalTempVariantForBiome maps a biome identifier to its vanilla
// 26.1.2 farm animal temperature variant (`#minecraft:spawns_warm_variant_farm_animals`
// or `#minecraft:spawns_cold_variant_farm_animals`, defaulting to `minecraft:temperate`).
func ResolveFarmAnimalTempVariantForBiome(biomeName string) string {
	switch canonicalResourceName(biomeName) {
	case "minecraft:savanna", "minecraft:savanna_plateau", "minecraft:windswept_savanna",
		"minecraft:jungle", "minecraft:sparse_jungle", "minecraft:bamboo_jungle",
		"minecraft:badlands", "minecraft:eroded_badlands", "minecraft:wooded_badlands",
		"minecraft:desert", "minecraft:mangrove_swamp", "minecraft:warm_ocean":
		return FarmAnimalTempWarm
	case "minecraft:snowy_plains", "minecraft:ice_spikes", "minecraft:snowy_taiga",
		"minecraft:snowy_beach", "minecraft:grove", "minecraft:snowy_slopes",
		"minecraft:jagged_peaks", "minecraft:frozen_peaks", "minecraft:stony_peaks",
		"minecraft:old_growth_pine_taiga", "minecraft:old_growth_spruce_taiga",
		"minecraft:taiga", "minecraft:windswept_hills", "minecraft:windswept_gravelly_hills",
		"minecraft:windswept_forest", "minecraft:frozen_river", "minecraft:frozen_ocean",
		"minecraft:deep_frozen_ocean", "minecraft:cold_ocean", "minecraft:deep_cold_ocean":
		return FarmAnimalTempCold
	default:
		return FarmAnimalTempTemperate
	}
}

func normalizeTempVariant(variant string) string {
	switch canonicalResourceName(variant) {
	case FarmAnimalTempWarm:
		return FarmAnimalTempWarm
	case FarmAnimalTempCold:
		return FarmAnimalTempCold
	default:
		return FarmAnimalTempTemperate
	}
}

// CowVariant returns the 26.1.2 temperature variant (`temperate`, `warm`, `cold`) for a cow.
func (s *Server) CowVariant(entityID int32) string {
	if s == nil || entityID <= 0 {
		return FarmAnimalTempTemperate
	}
	st := s.ensureFarmVariantState(entityID, MobTypeCow)
	fm := s.farmPolish()
	fm.mu.RLock()
	v := st.tempVariant
	fm.mu.RUnlock()
	return v
}

// SetCowVariant sets the 26.1.2 temperature variant (`temperate`, `warm`, `cold`) for a cow.
func (s *Server) SetCowVariant(entityID int32, variant string) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	st := s.ensureFarmVariantState(entityID, MobTypeCow)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.tempVariant = normalizeTempVariant(variant)
	fm.mu.Unlock()
	return true
}

// CowSoundVariant returns the 26.1.2 sound variant (`classic` or `moody`) for a cow.
func (s *Server) CowSoundVariant(entityID int32) string {
	if s == nil || entityID <= 0 {
		return CowSoundVariantClassic
	}
	st := s.ensureFarmVariantState(entityID, MobTypeCow)
	fm := s.farmPolish()
	fm.mu.RLock()
	v := st.soundVariant
	fm.mu.RUnlock()
	return v
}

// SetCowSoundVariant sets the 26.1.2 sound variant (`classic` or `moody`) for a cow.
func (s *Server) SetCowSoundVariant(entityID int32, soundVariant string) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	norm := canonicalResourceName(soundVariant)
	if norm != CowSoundVariantMoody {
		norm = CowSoundVariantClassic
	}
	st := s.ensureFarmVariantState(entityID, MobTypeCow)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.soundVariant = norm
	fm.mu.Unlock()
	return true
}

// RollCowDeathLoot rolls vanilla 26.1.2 `entities/cow.json` death loot:
//   - `0..2` `minecraft:leather` (+ `0..lootingLevel`)
//   - `1..3` `minecraft:beef` (or `minecraft:cooked_beef` if `onFire`) (+ `0..lootingLevel`).
func RollCowDeathLoot(rng *rand.Rand, lootingLevel int, onFire bool) []world.ItemStack {
	var out []world.ItemStack
	leatherCount := int32(1)
	if rng != nil {
		leatherCount = int32(rng.Intn(3))
		if lootingLevel > 0 {
			leatherCount += int32(rng.Intn(lootingLevel + 1))
		}
	}
	if leatherCount > 0 {
		if s1 := world.NewNamedItemStack("minecraft:leather", leatherCount); !s1.IsEmpty() {
			out = append(out, s1)
		}
	}
	beefCount := int32(1)
	if rng != nil {
		beefCount = int32(1 + rng.Intn(3))
		if lootingLevel > 0 {
			beefCount += int32(rng.Intn(lootingLevel + 1))
		}
	}
	meatID := "minecraft:beef"
	if onFire {
		meatID = "minecraft:cooked_beef"
	}
	if s2 := world.NewNamedItemStack(meatID, beefCount); !s2.IsEmpty() {
		out = append(out, s2)
	}
	return out
}

// ChickenVariant returns the 26.1.2 temperature variant (`temperate`, `warm`, `cold`) for a chicken.
func (s *Server) ChickenVariant(entityID int32) string {
	if s == nil || entityID <= 0 {
		return FarmAnimalTempTemperate
	}
	st := s.ensureFarmVariantState(entityID, MobTypeChicken)
	fm := s.farmPolish()
	fm.mu.RLock()
	v := st.tempVariant
	fm.mu.RUnlock()
	return v
}

// SetChickenVariant sets the 26.1.2 temperature variant (`temperate`, `warm`, `cold`) for a chicken.
func (s *Server) SetChickenVariant(entityID int32, variant string) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	st := s.ensureFarmVariantState(entityID, MobTypeChicken)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.tempVariant = normalizeTempVariant(variant)
	fm.mu.Unlock()
	return true
}

// ChickenSoundVariant returns the 26.1.2 sound variant (`classic` or `picky`) for a chicken.
func (s *Server) ChickenSoundVariant(entityID int32) string {
	if s == nil || entityID <= 0 {
		return ChickenSoundVariantClassic
	}
	st := s.ensureFarmVariantState(entityID, MobTypeChicken)
	fm := s.farmPolish()
	fm.mu.RLock()
	v := st.soundVariant
	fm.mu.RUnlock()
	return v
}

// SetChickenSoundVariant sets the 26.1.2 sound variant (`classic` or `picky`) for a chicken.
func (s *Server) SetChickenSoundVariant(entityID int32, soundVariant string) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	norm := canonicalResourceName(soundVariant)
	if norm != ChickenSoundVariantPicky {
		norm = ChickenSoundVariantClassic
	}
	st := s.ensureFarmVariantState(entityID, MobTypeChicken)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.soundVariant = norm
	fm.mu.Unlock()
	return true
}

// ChickenEggItemForVariant implements `data/minecraft/loot_table/gameplay/chicken_lay.json`
// in Minecraft 26.1.2:
//   - `minecraft:temperate` -> `minecraft:egg`
//   - `minecraft:warm`      -> `minecraft:brown_egg`
//   - `minecraft:cold`      -> `minecraft:blue_egg`
func ChickenEggItemForVariant(variant string) string {
	switch canonicalResourceName(variant) {
	case FarmAnimalTempWarm:
		return BrownEggItemID
	case FarmAnimalTempCold:
		return BlueEggItemID
	default:
		return EggItemID
	}
}

// SetChickenJockey marks whether a chicken entity is a chicken jockey (`isChickenJockey`).
// Chicken jockeys do not lay eggs, grant 10 XP on death, and can despawn when far away.
func (s *Server) SetChickenJockey(entityID int32, isJockey bool) {
	if s == nil || entityID <= 0 {
		return
	}
	st := s.ensureFarmVariantState(entityID, MobTypeChicken)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.chickenJockey = isJockey
	fm.mu.Unlock()
}

// IsChickenJockey reports whether a chicken entity is a chicken jockey.
func (s *Server) IsChickenJockey(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	st := s.ensureFarmVariantState(entityID, MobTypeChicken)
	fm := s.farmPolish()
	fm.mu.RLock()
	v := st.chickenJockey
	fm.mu.RUnlock()
	return v
}

// ChickenXPReward returns `Chicken.getBaseExperienceReward` in vanilla 26.1.2:
// `10` if `IsChickenJockey`, `0` if baby, or `2` otherwise.
func (s *Server) ChickenXPReward(entityID int32, isBaby bool) int {
	if s != nil && s.IsChickenJockey(entityID) {
		return ChickenJockeyXPValue
	}
	if isBaby {
		return 0
	}
	return 2
}

// ChickenCalculateFlapping implements `Chicken.aiStep` slow-falling (`vy * 0.6`
// when airborne and falling) and 0 fall damage.
func ChickenCalculateFlapping(vy float64, onGround bool) (nextVY float64, fallDamage float32) {
	return ParrotCalculateFlapping(vy, onGround)
}

// RollChickenDeathLoot rolls vanilla 26.1.2 `entities/chicken.json` death loot:
//   - `0..2` `minecraft:feather` (+ `0..lootingLevel`)
//   - `1` `minecraft:chicken` (or `minecraft:cooked_chicken` if `onFire`) (+ `0..lootingLevel`).
func RollChickenDeathLoot(rng *rand.Rand, lootingLevel int, onFire bool) []world.ItemStack {
	var out []world.ItemStack
	featherCount := int32(1)
	if rng != nil {
		featherCount = int32(rng.Intn(3))
		if lootingLevel > 0 {
			featherCount += int32(rng.Intn(lootingLevel + 1))
		}
	}
	if featherCount > 0 {
		if s1 := world.NewNamedItemStack("minecraft:feather", featherCount); !s1.IsEmpty() {
			out = append(out, s1)
		}
	}
	meatCount := int32(1)
	if rng != nil && lootingLevel > 0 {
		meatCount += int32(rng.Intn(lootingLevel + 1))
	}
	meatID := "minecraft:chicken"
	if onFire {
		meatID = "minecraft:cooked_chicken"
	}
	if s2 := world.NewNamedItemStack(meatID, meatCount); !s2.IsEmpty() {
		out = append(out, s2)
	}
	return out
}

// PigVariant returns the 26.1.2 temperature variant (`temperate`, `warm`, `cold`) for a pig.
func (s *Server) PigVariant(entityID int32) string {
	if s == nil || entityID <= 0 {
		return FarmAnimalTempTemperate
	}
	st := s.ensureFarmVariantState(entityID, MobTypePig)
	fm := s.farmPolish()
	fm.mu.RLock()
	v := st.tempVariant
	fm.mu.RUnlock()
	return v
}

// SetPigVariant sets the 26.1.2 temperature variant (`temperate`, `warm`, `cold`) for a pig.
func (s *Server) SetPigVariant(entityID int32, variant string) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	st := s.ensureFarmVariantState(entityID, MobTypePig)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.tempVariant = normalizeTempVariant(variant)
	fm.mu.Unlock()
	return true
}

// PigSoundVariant returns the 26.1.2 sound variant (`classic`, `mini`, `big`) for a pig.
func (s *Server) PigSoundVariant(entityID int32) string {
	if s == nil || entityID <= 0 {
		return PigSoundVariantClassic
	}
	st := s.ensureFarmVariantState(entityID, MobTypePig)
	fm := s.farmPolish()
	fm.mu.RLock()
	v := st.soundVariant
	fm.mu.RUnlock()
	return v
}

// SetPigSoundVariant sets the 26.1.2 sound variant (`classic`, `mini`, `big`) for a pig.
func (s *Server) SetPigSoundVariant(entityID int32, soundVariant string) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	norm := canonicalResourceName(soundVariant)
	if norm != PigSoundVariantMini && norm != PigSoundVariantBig {
		norm = PigSoundVariantClassic
	}
	st := s.ensureFarmVariantState(entityID, MobTypePig)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.soundVariant = norm
	fm.mu.Unlock()
	return true
}

// EncodePigBoostDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating `Pig.DATA_BOOST_TIME` (index 17, `INT` serializer).
func EncodePigBoostDataPacket(entityID, boostTimeTotal int32) []byte {
	w := protocol.NewWriter(14)
	w.VarInt(entityID)
	w.Byte(EntityDataPigBoostTimeID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(boostTimeTotal)
	w.Byte(0xFF)
	return w.Bytes()
}

// IsPigSaddled reports whether a pig entity is currently saddled.
func (s *Server) IsPigSaddled(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	st := s.ensureFarmVariantState(entityID, MobTypePig)
	fm := s.farmPolish()
	fm.mu.RLock()
	v := st.pigSaddled
	fm.mu.RUnlock()
	return v
}

// SetPigSaddled sets whether a pig entity has a saddle equipped.
func (s *Server) SetPigSaddled(entityID int32, saddled bool) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	st := s.ensureFarmVariantState(entityID, MobTypePig)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.pigSaddled = saddled
	fm.mu.Unlock()
	return true
}

// EquipPigSaddle equips a `minecraft:saddle` onto an adult, unsaddled pig and
// plays `minecraft:entity.pig.saddle`.
func (s *Server) EquipPigSaddle(session *PlayerSession, entityID int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 || s.IsMobBaby(entityID) {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePig || s.IsPigSaddled(entityID) {
		return false
	}
	s.SetPigSaddled(entityID, true)
	if session != nil {
		consumeOneHeldItemIfSurvival(session)
	}
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundPigSaddle, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 0.5, 1.0, 0))
	return true
}

// BoostPig implements `ItemBasedSteering.boost` when a rider uses a
// `minecraft:carrot_on_a_stick` on a saddled pig in vanilla 26.1.2:
//   - Sets `boostTimeTotal = 140 + rng.Intn(841)` (`140..980` ticks).
//   - Broadcasts `EncodePigBoostDataPacket(entityID, boostTimeTotal)`.
func (s *Server) BoostPig(session *PlayerSession, entityID int32, rng *rand.Rand) (boostDurationTicks int, ok bool) {
	if s == nil || s.entities == nil || entityID <= 0 || !s.IsPigSaddled(entityID) {
		return 0, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePig {
		return 0, false
	}
	st := s.ensureFarmVariantState(entityID, MobTypePig)
	fm := s.farmPolish()
	fm.mu.Lock()
	if st.pigBoostTotal > 0 && st.pigBoostTime < st.pigBoostTotal {
		fm.mu.Unlock()
		return 0, false
	}
	total := PigBoostMinTicks + 420
	if rng != nil {
		total = PigBoostMinTicks + rng.Intn(PigBoostRandomRangeTicks)
	}
	st.pigBoostTime = 0
	st.pigBoostTotal = total
	fm.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodePigBoostDataPacket(entityID, int32(total)))
	return total, true
}

// TickPigBoost advances `ItemBasedSteering.tickBoost()` by 1 tick for a pig entity.
func (s *Server) TickPigBoost(entityID int32) (boostTime, boostTimeTotal int, active bool) {
	if s == nil || entityID <= 0 {
		return 0, 0, false
	}
	st := s.ensureFarmVariantState(entityID, MobTypePig)
	fm := s.farmPolish()
	fm.mu.Lock()
	if st.pigBoostTotal <= 0 {
		fm.mu.Unlock()
		return 0, 0, false
	}
	st.pigBoostTime++
	if st.pigBoostTime >= st.pigBoostTotal {
		st.pigBoostTime = 0
		st.pigBoostTotal = 0
		fm.mu.Unlock()
		return 0, 0, false
	}
	boostTime = st.pigBoostTime
	boostTimeTotal = st.pigBoostTotal
	fm.mu.Unlock()
	return boostTime, boostTimeTotal, true
}

// PigBoostFactor computes `ItemBasedSteering.boostFactor()` in vanilla 26.1.2:
// `1.0 + 1.15 * sin(float64(boostTime) / float64(boostTimeTotal) * pi)` when boosting,
// or `1.0` when not boosting.
func PigBoostFactor(boostTime, boostTimeTotal int) float64 {
	if boostTime <= 0 || boostTimeTotal <= 0 || boostTime >= boostTimeTotal {
		return 1.0
	}
	return 1.0 + PigBoostMaxExtraFactor*math.Sin((float64(boostTime)/float64(boostTimeTotal))*math.Pi)
}

// PigRiddenSpeed computes `Pig.getRiddenSpeed(player)` in vanilla 26.1.2:
// `movementSpeed * 0.225 * PigBoostFactor(boostTime, boostTimeTotal)`.
func PigRiddenSpeed(movementSpeed float64, boostTime, boostTimeTotal int) float64 {
	return movementSpeed * PigRiddenBaseSpeedFactor * PigBoostFactor(boostTime, boostTimeTotal)
}

// OnPigStruckByLightning implements `Pig.thunderHit` in vanilla 26.1.2:
// when difficulty is not Peaceful, converts the pig into a `minecraft:zombified_piglin`
// armed with a `minecraft:golden_sword`.
func (s *Server) OnPigStruckByLightning(entityID int32) (zombifiedPiglinID int32, converted bool) {
	if s == nil || s.entities == nil || entityID <= 0 || s.Difficulty() == DifficultyPeaceful {
		return 0, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypePig {
		return 0, false
	}
	dim := ent.EffectiveDimension()
	x, y, z := ent.X, ent.Y, ent.Z
	yaw, pitch := ent.Yaw, ent.Pitch
	isBaby := s.IsMobBaby(entityID)
	cp := ent.ChunkPos()

	s.entities.Remove(entityID)
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{entityID}))

	zpID, err := s.SpawnZombifiedPiglin(dim, x, y, z, isBaby)
	if err != nil {
		return 0, false
	}
	s.entities.Update(zpID, func(e *world.Entity) {
		e.Yaw = yaw
		e.Pitch = pitch
	})
	return zpID, true
}

// RollPigDeathLoot rolls vanilla 26.1.2 `entities/pig.json` death loot:
//   - `1..3` `minecraft:porkchop` (or `minecraft:cooked_porkchop` if `onFire`) (+ `0..lootingLevel`)
//   - `1` `minecraft:saddle` if `saddled`.
func RollPigDeathLoot(rng *rand.Rand, lootingLevel int, onFire, saddled bool) []world.ItemStack {
	var out []world.ItemStack
	count := int32(1)
	if rng != nil {
		count = int32(1 + rng.Intn(3))
		if lootingLevel > 0 {
			count += int32(rng.Intn(lootingLevel + 1))
		}
	}
	meatID := "minecraft:porkchop"
	if onFire {
		meatID = "minecraft:cooked_porkchop"
	}
	if s1 := world.NewNamedItemStack(meatID, count); !s1.IsEmpty() {
		out = append(out, s1)
	}
	if saddled {
		if s2 := world.NewNamedItemStack("minecraft:saddle", 1); !s2.IsEmpty() {
			out = append(out, s2)
		}
	}
	return out
}
