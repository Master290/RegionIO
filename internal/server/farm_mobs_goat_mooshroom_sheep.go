package server

import (
	"errors"
	"math"
	"math/rand"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ============================================================================
// 4. GOAT: Ram Preparation, Head Lowering, Screaming Breeding & Fall Reduction
// ============================================================================

// StartGoatPrepareRam starts the 40-tick `PrepareRamNearestTarget` phase on a
// goat entity and broadcasts `EntityEventGoatLowerHead` (58).
func (s *Server) StartGoatPrepareRam(entityID int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeGoat {
		return false
	}
	st := s.ensureGoatPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.preparingRam = true
	st.prepareTicks = 0
	st.lowerHeadTick = 1
	fm.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(entityID, EntityEventGoatLowerHead))
	return true
}

// TickGoatPrepareRam advances the goat's ram preparation by one tick, returning
// `readyToRam = true` once `GoatRamPrepareTicks` (40 ticks) have elapsed.
func (s *Server) TickGoatPrepareRam(entityID int32) (preparing, readyToRam bool, headRotRad float32) {
	if s == nil || entityID <= 0 {
		return false, false, 0
	}
	st := s.ensureGoatPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	if !st.preparingRam {
		if st.lowerHeadTick > 0 {
			st.lowerHeadTick--
		}
		rot := GetGoatRammingXHeadRot(st.lowerHeadTick)
		fm.mu.Unlock()
		return false, false, rot
	}
	st.prepareTicks++
	if st.lowerHeadTick < GoatLowerHeadMaxTicks {
		st.lowerHeadTick++
	}
	ready := st.prepareTicks >= GoatRamPrepareTicks
	rot := GetGoatRammingXHeadRot(st.lowerHeadTick)
	fm.mu.Unlock()
	return true, ready, rot
}

// StopGoatPrepareRam ends the goat's head-lowering state and broadcasts
// `EntityEventGoatStopLowerHead` (59).
func (s *Server) StopGoatPrepareRam(entityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	st := s.ensureGoatPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	wasPrep := st.preparingRam
	st.preparingRam = false
	st.prepareTicks = 0
	fm.mu.Unlock()
	if wasPrep && s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlayEntityEvent,
				EncodeEntityEventPacket(entityID, EntityEventGoatStopLowerHead))
		}
	}
}

// GetGoatRammingXHeadRot computes `Goat.getRammingXHeadRot()` in vanilla 26.1.2:
// `(lowerHeadTick / 20.0) * 30.0 * (pi / 180.0)`.
func GetGoatRammingXHeadRot(lowerHeadTick int) float32 {
	if lowerHeadTick <= 0 {
		return 0
	}
	if lowerHeadTick > GoatLowerHeadMaxTicks {
		lowerHeadTick = GoatLowerHeadMaxTicks
	}
	return (float32(lowerHeadTick) / float32(GoatLowerHeadMaxTicks)) * 30.0 * (math.Pi / 180.0)
}

// BreedGoatOffspringScreaming implements `Goat.getBreedOffspring` screaming
// inheritance in vanilla 26.1.2:
//   - Picks one parent at random (`rng.Intn(2) == 0`); if that parent is a
//     screaming goat, or if the other parent is a screaming goat, or with a
//     `GoatScreamingSpawnChance` (`0.02` = 2%) mutation roll, the kid is a screaming goat.
func BreedGoatOffspringScreaming(parentAScreaming, parentBScreaming bool, rng *rand.Rand) bool {
	if parentAScreaming && parentBScreaming {
		return true
	}
	if parentAScreaming || parentBScreaming {
		return true
	}
	if rng != nil && rng.Float32() < ScreamingGoatSpawnChance {
		return true
	}
	return false
}

// RollGoatInitialHorns implements `Goat.finalizeSpawn` horn initialization in
// vanilla 26.1.2:
//   - Baby goats start with `(false, false)` horns until adulthood.
//   - Adult goats have a `10%` (`nextFloat() < 0.10`) chance to spawn missing 1 random horn.
func RollGoatInitialHorns(isBaby bool, rng *rand.Rand) (leftHorn, rightHorn bool) {
	if isBaby {
		return false, false
	}
	leftHorn, rightHorn = true, true
	if rng != nil && rng.Float32() < GoatAdultMissingHornSpawnChance {
		if rng.Intn(2) == 0 {
			leftHorn = false
		} else {
			rightHorn = false
		}
	}
	return leftHorn, rightHorn
}

// RollGoatDeathLoot rolls vanilla 26.1.2 `entities/goat.json` death loot
// (which delegates to `entities/sheep.json` mutton pool: `1..2` `mutton`/`cooked_mutton` + Looting).
func RollGoatDeathLoot(rng *rand.Rand, lootingLevel int, onFire bool) []world.ItemStack {
	count := int32(1)
	if rng != nil {
		count = int32(1 + rng.Intn(2))
		if lootingLevel > 0 {
			count += int32(rng.Intn(lootingLevel + 1))
		}
	}
	itemID := "minecraft:mutton"
	if onFire {
		itemID = "minecraft:cooked_mutton"
	}
	if stack := world.NewNamedItemStack(itemID, count); !stack.IsEmpty() {
		return []world.ItemStack{stack}
	}
	return nil
}

// ============================================================================
// 5. MOOSHROOM (MushroomCow, `minecraft:mooshroom`): Variants, Stew, Shear & Bolt
// ============================================================================

// EncodeMooshroomEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating a mooshroom's `AgableMob.DATA_BABY_ID` (16, bool) and
// `MushroomCow.DATA_TYPE` (17, int: 0=red, 1=brown) in protocol 775.
func EncodeMooshroomEntityDataPacket(entityID int32, isBaby bool, variant int32) []byte {
	if variant != MooshroomVariantBrown {
		variant = MooshroomVariantRed
	}
	w := protocol.NewWriter(20)
	w.VarInt(entityID)

	w.Byte(EntityDataAgeableBabyID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(isBaby)

	w.Byte(EntityDataMooshroomTypeID)
	w.VarInt(EntityDataSerializerInt)
	w.VarInt(variant)

	w.Byte(0xFF)
	return w.Bytes()
}

// SpawnMooshroom spawns a `minecraft:mooshroom` entity in `dimension` at `(x, y, z)`
// with the given variant (`0 = red`, `1 = brown`) and `isBaby` flag.
func (s *Server) SpawnMooshroom(dimension string, x, y, z float64, variant int32, isBaby bool) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	if variant != MooshroomVariantBrown {
		variant = MooshroomVariantRed
	}
	typeID := ResolveEntityTypeID(MobTypeMooshroom)
	if typeID < 0 {
		typeID = EntityTypeMooshroomID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeMooshroom,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})

	fm := s.farmPolish()
	fm.mu.Lock()
	fm.mooshrooms[id] = &mooshroomState{
		EntityID: id,
		Variant:  variant,
	}
	fm.mu.Unlock()

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(id, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultMooshroomMaxHealth
	mem.lastHealth = DefaultMooshroomMaxHealth
	if isBaby {
		mem.ageTicks = BabyMobGrowthTicks
	}
	tr.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeMooshroomEntityDataPacket(id, isBaby, variant))
	}
	return id, nil
}

func (s *Server) ensureMooshroomState(entityID int32) *mooshroomState {
	fm := s.farmPolish()
	fm.mu.Lock()
	defer fm.mu.Unlock()
	st := fm.mooshrooms[entityID]
	if st == nil {
		st = &mooshroomState{
			EntityID: entityID,
			Variant:  MooshroomVariantRed,
		}
		fm.mooshrooms[entityID] = st
	}
	return st
}

// MooshroomVariant returns the variant (`0 = red`, `1 = brown`) of a mooshroom entity.
func (s *Server) MooshroomVariant(entityID int32) int32 {
	if s == nil || entityID <= 0 {
		return MooshroomVariantRed
	}
	st := s.ensureMooshroomState(entityID)
	fm := s.farmPolish()
	fm.mu.RLock()
	v := st.Variant
	fm.mu.RUnlock()
	return v
}

// SetMooshroomVariant sets the variant (`0 = red`, `1 = brown`) of a mooshroom
// entity and broadcasts `EncodeMooshroomEntityDataPacket`.
func (s *Server) SetMooshroomVariant(entityID int32, variant int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeMooshroom {
		return false
	}
	if variant != MooshroomVariantBrown {
		variant = MooshroomVariantRed
	}
	st := s.ensureMooshroomState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.Variant = variant
	fm.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeMooshroomEntityDataPacket(entityID, s.IsMobBaby(entityID), variant))
	return true
}

// BreedMooshroomOffspringVariant implements `MushroomCow.chooseBabyType` in vanilla 26.1.2:
//   - If both parents have the same variant and `rng.Intn(1024) == 0` (`MUTATE_CHANCE = 1024`),
//     mutates `RED <-> BROWN`.
//   - Otherwise picks either parent's variant with 50/50 probability.
func BreedMooshroomOffspringVariant(variantA, variantB int32, rng *rand.Rand) int32 {
	if variantA == variantB && rng != nil && rng.Intn(MooshroomMutateChance) == 0 {
		if variantA == MooshroomVariantRed {
			return MooshroomVariantBrown
		}
		return MooshroomVariantRed
	}
	if rng != nil && rng.Intn(2) == 1 {
		return variantB
	}
	return variantA
}

// OnMooshroomStruckByLightning implements `MushroomCow.thunderHit` in vanilla 26.1.2:
// toggles `RED <-> BROWN` unless `boltUUID` matches the last lightning bolt UUID
// that struck this mooshroom, and plays `minecraft:entity.mooshroom.convert`.
func (s *Server) OnMooshroomStruckByLightning(entityID int32, boltUUID [16]byte) (newVariant int32, toggled bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return MooshroomVariantRed, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeMooshroom {
		return MooshroomVariantRed, false
	}
	st := s.ensureMooshroomState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	var zeroUUID [16]byte
	if st.HasLastBolt && boltUUID != zeroUUID && st.LastBoltUUID == boltUUID {
		cur := st.Variant
		fm.mu.Unlock()
		return cur, false
	}
	if st.Variant == MooshroomVariantRed {
		st.Variant = MooshroomVariantBrown
	} else {
		st.Variant = MooshroomVariantRed
	}
	if boltUUID != zeroUUID {
		st.LastBoltUUID = boltUUID
		st.HasLastBolt = true
	}
	newVariant = st.Variant
	fm.mu.Unlock()

	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundMooshroomConvert, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 2.0, 1.0, 0))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeMooshroomEntityDataPacket(entityID, s.IsMobBaby(entityID), newVariant))
	return newVariant, true
}

// SuspiciousStewEffectForFlower maps a vanilla 26.1.2 small flower item ID to
// its `SuspiciousEffectHolder` potion effect identifier and duration in ticks.
func SuspiciousStewEffectForFlower(itemName string) (effectID string, durationTicks int32, ok bool) {
	switch canonicalResourceName(itemName) {
	case "minecraft:allium":
		return "minecraft:fire_resistance", 60, true
	case "minecraft:azure_bluet":
		return "minecraft:blindness", 160, true
	case "minecraft:blue_orchid", "minecraft:dandelion", "minecraft:golden_dandelion":
		return "minecraft:saturation", 7, true
	case "minecraft:cornflower":
		return "minecraft:jump_boost", 100, true
	case "minecraft:lily_of_the_valley":
		return "minecraft:poison", 220, true
	case "minecraft:orange_tulip", "minecraft:pink_tulip", "minecraft:red_tulip", "minecraft:white_tulip":
		return "minecraft:weakness", 160, true
	case "minecraft:oxeye_daisy":
		return "minecraft:regeneration", 140, true
	case "minecraft:poppy", "minecraft:torchflower":
		return "minecraft:night_vision", 100, true
	case "minecraft:wither_rose":
		return "minecraft:wither", 140, true
	case "minecraft:open_eyeblossom":
		return "minecraft:blindness", 140, true
	case "minecraft:closed_eyeblossom":
		return "minecraft:nausea", 140, true
	default:
		return "", 0, false
	}
}

// FeedBrownMooshroomFlower feeds a small flower to an adult `BROWN` mooshroom
// (`MushroomCow.mobInteract`), storing its `SuspiciousStewEffects` for the next
// bowl milking and playing `minecraft:entity.mooshroom.eat`.
func (s *Server) FeedBrownMooshroomFlower(session *PlayerSession, entityID int32, flowerItem string) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeMooshroom || s.IsMobBaby(entityID) {
		return false
	}
	effectID, dur, ok := SuspiciousStewEffectForFlower(flowerItem)
	if !ok {
		return false
	}
	st := s.ensureMooshroomState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	if st.Variant != MooshroomVariantBrown || st.StewEffectID != "" {
		fm.mu.Unlock()
		return false
	}
	st.StewEffectID = effectID
	st.StewDuration = dur
	fm.mu.Unlock()

	if session != nil {
		consumeOneHeldItemIfSurvival(session)
	}
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundMooshroomEat, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 2.0, 1.0, 0))
	return true
}

// MooshroomStewEffect returns the pending `SuspiciousStewEffects` stored on a
// brown mooshroom entity, if any.
func (s *Server) MooshroomStewEffect(entityID int32) (effectID string, durationTicks int32, hasEffect bool) {
	if s == nil || entityID <= 0 {
		return "", 0, false
	}
	st := s.ensureMooshroomState(entityID)
	fm := s.farmPolish()
	fm.mu.RLock()
	effectID = st.StewEffectID
	durationTicks = st.StewDuration
	fm.mu.RUnlock()
	return effectID, durationTicks, effectID != ""
}

// MilkMooshroomWithBowl milks an adult mooshroom with a `minecraft:bowl`
// (`MushroomCow.mobInteract`):
//   - If a brown mooshroom has a stored flower effect, yields `minecraft:suspicious_stew`
//     (with `SuspiciousStewEffectID` and `SuspiciousStewDuration` metadata), clears
//     the stored effect, and plays `entity.mooshroom.milk_suspiciously`.
//   - Otherwise yields `minecraft:mushroom_stew` and plays `entity.mooshroom.milk`.
func (s *Server) MilkMooshroomWithBowl(session *PlayerSession, entityID int32) (stewStack world.ItemStack, ok bool) {
	if s == nil || s.entities == nil || entityID <= 0 || s.IsMobBaby(entityID) {
		return world.ItemStack{}, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeMooshroom {
		return world.ItemStack{}, false
	}
	st := s.ensureMooshroomState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	effID := st.StewEffectID
	st.StewEffectID = ""
	st.StewDuration = 0
	fm.mu.Unlock()

	snd := SoundMooshroomMilk
	if effID != "" {
		stewStack = world.NewNamedItemStack("minecraft:suspicious_stew", 1)
		snd = SoundMooshroomMilkSuspiciously
	} else {
		stewStack = world.NewNamedItemStack("minecraft:mushroom_stew", 1)
	}
	if stewStack.IsEmpty() {
		return world.ItemStack{}, false
	}

	if session != nil {
		replaceOrAddFilledContainerInHand(session, stewStack)
	}
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(snd, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return stewStack, true
}

// MilkMooshroomWithBucket milks an adult mooshroom with an empty `minecraft:bucket`
// (`AbstractCow.mobInteract`), yielding `minecraft:milk_bucket` and playing `entity.cow.milk`.
func (s *Server) MilkMooshroomWithBucket(session *PlayerSession, entityID int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 || s.IsMobBaby(entityID) {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeMooshroom {
		return false
	}
	milk := world.NewNamedItemStack("minecraft:milk_bucket", 1)
	if milk.IsEmpty() {
		return false
	}
	if session != nil {
		replaceOrAddFilledContainerInHand(session, milk)
	}
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.cow.milk", SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return true
}

// ShearMooshroom implements `MushroomCow.shear` in vanilla 26.1.2:
//   - Requires an adult `minecraft:mooshroom`.
//   - Plays `minecraft:entity.mooshroom.shear`.
//   - Converts the mooshroom into a `minecraft:cow` at the same position/health.
//   - Drops 5 `minecraft:red_mushroom` (for `RED`) or 5 `minecraft:brown_mushroom` (for `BROWN`).
func (s *Server) ShearMooshroom(session *PlayerSession, entityID int32) (cowEntityID int32, mushroomDrops []world.ItemStack, sheared bool) {
	if s == nil || s.entities == nil || entityID <= 0 || s.IsMobBaby(entityID) {
		return 0, nil, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeMooshroom {
		return 0, nil, false
	}
	variant := s.MooshroomVariant(entityID)
	curHP := s.MobHealth(entityID)
	dim := ent.EffectiveDimension()
	x, y, z := ent.X, ent.Y, ent.Z
	yaw, pitch := ent.Yaw, ent.Pitch
	cp := ent.ChunkPos()

	s.entities.Remove(entityID)
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{entityID}))
	fm := s.farmPolish()
	fm.mu.Lock()
	delete(fm.mooshrooms, entityID)
	fm.mu.Unlock()

	cowID, err := s.SpawnMobInDimension(dim, x, y, z, MobTypeCow)
	if err != nil {
		return 0, nil, false
	}
	s.entities.Update(cowID, func(e *world.Entity) {
		e.Yaw = yaw
		e.Pitch = pitch
	})
	if curHP > 0 {
		tr := s.entityTracker()
		tr.mu.Lock()
		if mem := tr.mobStates[cowID]; mem != nil {
			mem.health = curHP
			mem.lastHealth = curHP
		}
		tr.mu.Unlock()
	}

	mushroomID := "minecraft:red_mushroom"
	if variant == MooshroomVariantBrown {
		mushroomID = "minecraft:brown_mushroom"
	}
	for i := 0; i < 5; i++ {
		stack := world.NewNamedItemStack(mushroomID, 1)
		if !stack.IsEmpty() {
			mushroomDrops = append(mushroomDrops, stack)
			_, _ = s.SpawnItemEntityInDimension(dim, x, y+0.5, z, stack)
		}
	}

	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundMooshroomShear, SoundSourcePlayers, x, y, z, 1.0, 1.0, 0))
	return cowID, mushroomDrops, true
}

// InteractWithMooshroom dispatches right-click interactions on a `minecraft:mooshroom`
// (bowl milking, bucket milking, shears conversion, brown mooshroom flower feeding).
func (s *Server) InteractWithMooshroom(session *PlayerSession, entityID int32, heldItemID string) (handled bool) {
	normItem := canonicalResourceName(heldItemID)
	switch normItem {
	case "minecraft:bowl":
		_, ok := s.MilkMooshroomWithBowl(session, entityID)
		return ok
	case "minecraft:bucket":
		return s.MilkMooshroomWithBucket(session, entityID)
	case "minecraft:shears":
		_, _, ok := s.ShearMooshroom(session, entityID)
		return ok
	default:
		if _, _, isFlower := SuspiciousStewEffectForFlower(normItem); isFlower {
			return s.FeedBrownMooshroomFlower(session, entityID, normItem)
		}
		return false
	}
}

// RollMooshroomDeathLoot rolls vanilla 26.1.2 `entities/mooshroom.json` death
// loot (`0..2` `leather` + Looting, `1..3` `beef`/`cooked_beef` + Looting).
func RollMooshroomDeathLoot(rng *rand.Rand, lootingLevel int, onFire bool) []world.ItemStack {
	return RollCowDeathLoot(rng, lootingLevel, onFire)
}

// ============================================================================
// 6. SHEEP: 16 Wool Colors, Spawn Color Rules, Dye Mixing, EatBlockGoal & Loot
// ============================================================================

// SheepColor returns the DyeColor ordinal (`0..15`, default `0 = white`) of a sheep entity.
func (s *Server) SheepColor(entityID int32) byte {
	if s == nil || entityID <= 0 {
		return DyeColorWhite
	}
	st := s.ensureSheepPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.RLock()
	c := st.color & 0x0F
	fm.mu.RUnlock()
	return c
}

// SetSheepColor sets the DyeColor ordinal (`0..15`) of a sheep entity and
// broadcasts `EncodeSheepWoolDataPacket`.
func (s *Server) SetSheepColor(entityID int32, color byte) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeSheep {
		return false
	}
	color &= 0x0F
	st := s.ensureSheepPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.color = color
	fm.mu.Unlock()

	sheared := s.IsSheepSheared(entityID)
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeSheepWoolDataPacket(entityID, color, sheared))
	return true
}

// SetSheepSheared sets whether a sheep entity is sheared and broadcasts
// `EncodeSheepWoolDataPacket`.
func (s *Server) SetSheepSheared(entityID int32, sheared bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeSheep {
		return false
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(entityID, tr.aiTickID)
	mem.sheared = sheared
	if !sheared {
		mem.woolRegrowTimer = 0
	}
	tr.mu.Unlock()

	color := s.SheepColor(entityID)
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeSheepWoolDataPacket(entityID, color, sheared))
	return true
}

// SheepWoolItemForColor returns the `<color>_wool` item identifier for a
// `DyeColor` ordinal (`0..15`).
func SheepWoolItemForColor(color byte) string {
	return sheepWoolByColor[color&0x0F]
}

// DyeSheep dyes an unsheared sheep with `dyeItem` (`DyeItem.interactLivingEntity`),
// playing `minecraft:entity.sheep.dye` and updating `DATA_WOOL_ID`.
func (s *Server) DyeSheep(session *PlayerSession, entityID int32, dyeItem string) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeSheep {
		return false
	}
	newColor, ok := DyeColorIndexByItemName(dyeItem)
	if !ok {
		return false
	}
	if s.IsSheepSheared(entityID) || s.SheepColor(entityID) == byte(newColor) {
		return false
	}
	s.SetSheepColor(entityID, byte(newColor))
	if session != nil {
		consumeOneHeldItemIfSurvival(session)
	}
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundSheepDye, SoundSourcePlayers, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return true
}

// ShearSheepColored shears an unsheared adult sheep (`Sheep.shear`), dropping
// `1..3` matching `<color>_wool` items and broadcasting `EncodeSheepWoolDataPacket`.
func (s *Server) ShearSheepColored(session *PlayerSession, entityID int32, rng *rand.Rand) (drops []world.ItemStack, sheared bool) {
	if s == nil || s.entities == nil || entityID <= 0 || s.IsMobBaby(entityID) {
		return nil, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeSheep {
		return nil, false
	}
	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(entityID, tr.aiTickID)
	if mem.sheared {
		tr.mu.Unlock()
		return nil, false
	}
	mem.sheared = true
	mem.woolRegrowTimer = 0
	tr.mu.Unlock()

	color := s.SheepColor(entityID)
	woolID := SheepWoolItemForColor(color)
	count := 2
	if rng != nil {
		count = 1 + rng.Intn(3) // 1..3 wool blocks in vanilla Sheep.shear
	}
	dim := ent.EffectiveDimension()
	stack := world.NewNamedItemStack(woolID, int32(count))
	if !stack.IsEmpty() {
		drops = append(drops, stack)
		_, _ = s.SpawnItemEntityInDimension(dim, ent.X, ent.Y+0.5, ent.Z, stack)
	}
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeSheepWoolDataPacket(entityID, color, true))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.sheep.shear", SoundSourcePlayers, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return drops, true
}

// SelectSheepSpawnColor implements `SheepColorSpawnRules.getSheepColor` in
// Minecraft 26.1.2:
//   - `TEMPERATE`: `BLACK: 5`, `GRAY: 5`, `LIGHT_GRAY: 5`, `BROWN: 3`, `commonColors(WHITE): 82`
//   - `WARM`:      `GRAY: 5`, `LIGHT_GRAY: 5`, `WHITE: 5`, `BLACK: 3`, `commonColors(BROWN): 82`
//   - `COLD`:      `LIGHT_GRAY: 5`, `GRAY: 5`, `WHITE: 5`, `BROWN: 3`, `commonColors(BLACK): 82`
//     where `commonColors(defaultColor)` picks `PINK` with weight `1/500` and `defaultColor` with `499/500`.
func SelectSheepSpawnColor(climate string, rng *rand.Rand) byte {
	type colorWeight struct {
		color  byte
		weight int
	}
	var secondary [4]colorWeight
	defaultColor := byte(DyeColorWhite)
	switch strings.ToLower(strings.TrimPrefix(climate, "minecraft:")) {
	case SheepSpawnClimateWarm:
		defaultColor = DyeColorBrown
		secondary = [4]colorWeight{
			{DyeColorGray, 5},
			{DyeColorLightGray, 5},
			{DyeColorWhite, 5},
			{DyeColorBlack, 3},
		}
	case SheepSpawnClimateCold:
		defaultColor = DyeColorBlack
		secondary = [4]colorWeight{
			{DyeColorLightGray, 5},
			{DyeColorGray, 5},
			{DyeColorWhite, 5},
			{DyeColorBrown, 3},
		}
	default:
		defaultColor = DyeColorWhite
		secondary = [4]colorWeight{
			{DyeColorBlack, 5},
			{DyeColorGray, 5},
			{DyeColorLightGray, 5},
			{DyeColorBrown, 3},
		}
	}
	if rng == nil {
		return defaultColor
	}
	roll := rng.Intn(100)
	acc := 0
	for _, entry := range secondary {
		acc += entry.weight
		if roll < acc {
			return entry.color
		}
	}
	// Remaining 82% -> commonColors(defaultColor): 499 defaultColor, 1 PINK.
	if rng.Intn(500) == 0 {
		return DyeColorPink
	}
	return defaultColor
}

// SelectSheepSpawnColorForBiome maps a biome identifier to its 26.1.2
// `#minecraft:spawns_warm_variant_farm_animals` / `#minecraft:spawns_cold_variant_farm_animals`
// climate category and rolls `SelectSheepSpawnColor`.
func SelectSheepSpawnColorForBiome(biomeName string, rng *rand.Rand) byte {
	variant := ResolveFarmAnimalTempVariantForBiome(biomeName)
	switch variant {
	case FarmAnimalTempWarm:
		return SelectSheepSpawnColor(SheepSpawnClimateWarm, rng)
	case FarmAnimalTempCold:
		return SelectSheepSpawnColor(SheepSpawnClimateCold, rng)
	default:
		return SelectSheepSpawnColor(SheepSpawnClimateTemperate, rng)
	}
}

// MixSheepBreedColor implements `Sheep.getOffspringColor` / `DyeColor.getMixedColor`
// in vanilla 26.1.2: if the two parent wool colors have a crafting dye mix,
// returns the mixed color; otherwise returns one of the parents' colors at random.
func MixSheepBreedColor(colorA, colorB byte, rng *rand.Rand) byte {
	colorA &= 0x0F
	colorB &= 0x0F
	if colorA == colorB {
		return colorA
	}
	c1, c2 := colorA, colorB
	if c1 > c2 {
		c1, c2 = c2, c1
	}
	type pair struct{ a, b byte }
	switch (pair{c1, c2}) {
	case pair{DyeColorWhite, DyeColorOrange}:
		// no crafting recipe
	case pair{DyeColorWhite, DyeColorRed}:
		return DyeColorPink
	case pair{DyeColorWhite, DyeColorGreen}:
		return DyeColorLime
	case pair{DyeColorWhite, DyeColorBlue}:
		return DyeColorLightBlue
	case pair{DyeColorWhite, DyeColorGray}:
		return DyeColorLightGray
	case pair{DyeColorWhite, DyeColorBlack}:
		return DyeColorGray
	case pair{DyeColorYellow, DyeColorRed}:
		return DyeColorOrange
	case pair{DyeColorYellow, DyeColorBlue}:
		return DyeColorGreen
	case pair{DyeColorPink, DyeColorPurple}:
		return DyeColorMagenta
	case pair{DyeColorBlue, DyeColorGreen}:
		return DyeColorCyan
	case pair{DyeColorBlue, DyeColorRed}:
		return DyeColorPurple
	}
	if rng != nil && rng.Intn(2) == 1 {
		return colorB
	}
	return colorA
}

// SheepEatGrass implements `EatBlockGoal.tick` and `Sheep.ate()` in vanilla 26.1.2:
//   - Checks if the block at the sheep's feet is `#minecraft:edible_for_sheep`
//     (`short_grass`, `tall_grass`, `fern`) or the block below is `minecraft:grass_block`.
//   - Broadcasts `EntityEventEatGrass` (`10`).
//   - If `mobGriefing` is enabled, destroys the grass/fern at feet or converts the
//     `grass_block` below into `minecraft:dirt`.
//   - Calls `Sheep.ate()`: unshears the sheep (`sheared = false`), or if the sheep
//     is a baby, advances its growth age by `+1200` ticks (60 seconds).
func (s *Server) SheepEatGrass(entityID int32, mobGriefing bool) (ateGrass, regrewWool, babyAged bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false, false, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeSheep {
		return false, false, false
	}
	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return false, false, false
	}
	bx := int(math.Floor(ent.X))
	by := int(math.Floor(ent.Y))
	bz := int(math.Floor(ent.Z))
	if by <= world.MinY || by >= world.MinY+world.WorldHeight {
		return false, false, false
	}

	feetBlk := cache.GetBlock(bx, by, bz)
	feetName := world.BlockName(feetBlk)
	belowBlk := cache.GetBlock(bx, by-1, bz)
	belowName := world.BlockName(belowBlk)

	edibleAtFeet := feetName == "minecraft:short_grass" || feetName == "minecraft:grass" ||
		feetName == "minecraft:fern" || feetName == "minecraft:tall_grass"
	grassBelow := belowName == "minecraft:grass_block"
	if !edibleAtFeet && !grassBelow {
		return false, false, false
	}

	if mobGriefing {
		if edibleAtFeet {
			cache.SetBlock(bx, by, bz, world.StateAir)
		} else if grassBelow {
			if dirtState, ok := world.BlockStateByName("minecraft:dirt", nil); ok {
				cache.SetBlock(bx, by-1, bz, dirtState)
			}
		}
	}

	st := s.ensureSheepPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.eatGrassTicks = SheepEatGrassAnimationTicks
	fm.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(entityID, EntityEventEatGrass))

	if s.IsMobBaby(entityID) {
		tr := s.entityTracker()
		tr.mu.Lock()
		if mem := tr.mobStates[entityID]; mem != nil && mem.ageTicks < 0 {
			mem.ageTicks += SheepBabyEatGrassAgeBonus
			if mem.ageTicks >= 0 {
				mem.ageTicks = 0
			}
			babyAged = true
		}
		tr.mu.Unlock()
		if babyAged && !s.IsMobBaby(entityID) {
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
				EncodeAgeableMobDataPacket(entityID, false))
		}
	} else if s.IsSheepSheared(entityID) {
		s.SetSheepSheared(entityID, false)
		regrewWool = true
	}
	return true, regrewWool, babyAged
}

// RollSheepDeathLoot rolls vanilla 26.1.2 `entities/sheep.json` death loot:
//   - `1..2` `minecraft:mutton` (or `minecraft:cooked_mutton` if `onFire`) + `0..lootingLevel`
//   - `1` matching `<color>_wool` if `!sheared`.
func RollSheepDeathLoot(rng *rand.Rand, lootingLevel int, onFire bool, color byte, sheared bool) []world.ItemStack {
	var out []world.ItemStack
	muttonCount := int32(1)
	if rng != nil {
		muttonCount = int32(1 + rng.Intn(2))
		if lootingLevel > 0 {
			muttonCount += int32(rng.Intn(lootingLevel + 1))
		}
	}
	meatID := "minecraft:mutton"
	if onFire {
		meatID = "minecraft:cooked_mutton"
	}
	if s1 := world.NewNamedItemStack(meatID, muttonCount); !s1.IsEmpty() {
		out = append(out, s1)
	}
	if !sheared {
		woolID := SheepWoolItemForColor(color)
		if s2 := world.NewNamedItemStack(woolID, 1); !s2.IsEmpty() {
			out = append(out, s2)
		}
	}
	return out
}
