package server

import (
	"math"
	"math/rand"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ============================================================================
// 1. WOLF: Sound Variants, Water Shaking, Begging, Tail Angle, Prey & Llamas
// ============================================================================

// AllWolfSoundVariants returns a copy of all 7 vanilla 26.1.2 `WolfSoundVariants`.
func AllWolfSoundVariants() []string {
	out := make([]string, len(allWolfSoundVariants))
	copy(out, allWolfSoundVariants)
	return out
}

// WolfSoundVariantRegistryIndex returns the registry index (0..6) for a
// `minecraft:wolf_sound_variant` identifier.
func WolfSoundVariantRegistryIndex(variant string) int32 {
	norm := canonicalResourceName(variant)
	for i, v := range allWolfSoundVariants {
		if v == norm {
			return int32(i)
		}
	}
	return 0
}

// SelectRandomWolfSoundVariant picks one of the 7 vanilla 26.1.2 wolf sound
// variants with uniform probability (`WolfSoundVariants.pickRandomSoundVariant`).
func SelectRandomWolfSoundVariant(rng *rand.Rand) string {
	if rng == nil {
		return WolfSoundVariantClassic
	}
	return allWolfSoundVariants[rng.Intn(len(allWolfSoundVariants))]
}

// WolfSoundVariant returns the wolf sound variant for entityID.
func (s *Server) WolfSoundVariant(entityID int32) string {
	if s == nil || entityID <= 0 {
		return WolfSoundVariantClassic
	}
	st := s.ensureWolfPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.RLock()
	v := st.soundVariant
	fm.mu.RUnlock()
	return v
}

// SetWolfSoundVariant sets the sound variant for a wolf entity.
func (s *Server) SetWolfSoundVariant(entityID int32, variant string) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	norm := canonicalResourceName(variant)
	valid := false
	for _, v := range allWolfSoundVariants {
		if v == norm {
			valid = true
			break
		}
	}
	if !valid {
		norm = WolfSoundVariantClassic
	}
	st := s.ensureWolfPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.soundVariant = norm
	fm.mu.Unlock()
	return true
}

// SetWolfWet sets whether the wolf with entityID is wet (from water or rain).
// If set to true while shaking, it cancels the current shake animation.
func (s *Server) SetWolfWet(entityID int32, wet bool) {
	if s == nil || entityID <= 0 {
		return
	}
	st := s.ensureWolfPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.isWet = wet
	wasShaking := st.isShaking
	if wet && st.isShaking {
		st.isShaking = false
		st.shakeAnim = 0
		st.shakeAnimO = 0
	}
	fm.mu.Unlock()
	if wet && wasShaking && s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlayEntityEvent,
				EncodeEntityEventPacket(entityID, EntityEventWolfCancelShake))
		}
	}
}

// IsWolfWet reports whether the wolf with entityID is currently wet.
func (s *Server) IsWolfWet(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	st := s.ensureWolfPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.RLock()
	wet := st.isWet
	fm.mu.RUnlock()
	return wet
}

// IsWolfShaking reports whether the wolf with entityID is currently shaking water off.
func (s *Server) IsWolfShaking(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	st := s.ensureWolfPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.RLock()
	shaking := st.isShaking
	fm.mu.RUnlock()
	return shaking
}

// WolfShakeAnim returns the current water-shake progress (0.0..2.0) for entityID.
func (s *Server) WolfShakeAnim(entityID int32) float32 {
	if s == nil || entityID <= 0 {
		return 0
	}
	st := s.ensureWolfPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.RLock()
	a := st.shakeAnim
	fm.mu.RUnlock()
	return a
}

// WolfWetShade computes `Wolf.getWetShade(partialTick)` in vanilla 26.1.2:
// `1.0` when dry, or `min(0.75 + lerp(partialTick, shakeAnimO, shakeAnim) / 2.0 * 0.25, 1.0)` when wet.
func (s *Server) WolfWetShade(entityID int32, partialTick float32) float32 {
	if s == nil || entityID <= 0 {
		return 1.0
	}
	st := s.ensureWolfPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.RLock()
	wet := st.isWet
	animO := st.shakeAnimO
	anim := st.shakeAnim
	fm.mu.RUnlock()
	if !wet {
		return 1.0
	}
	lerp := animO + (anim-animO)*partialTick
	shade := 0.75 + (lerp/2.0)*0.25
	if shade > 1.0 {
		shade = 1.0
	}
	return shade
}

// WolfBodyRollAngle computes `Wolf.getBodyRollAngle(partialTick, offset)` in vanilla 26.1.2.
func (s *Server) WolfBodyRollAngle(entityID int32, partialTick, offset float32) float32 {
	if s == nil || entityID <= 0 {
		return 0
	}
	st := s.ensureWolfPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.RLock()
	animO := st.shakeAnimO
	anim := st.shakeAnim
	fm.mu.RUnlock()
	f := (animO + (anim-animO)*partialTick + offset) / 1.8
	if f < 0.0 {
		f = 0.0
	} else if f > 1.0 {
		f = 1.0
	}
	return float32(math.Sin(float64(f*math.Pi)) * math.Sin(float64(f*math.Pi*11.0)) * 0.15 * math.Pi)
}

// CancelWolfShake stops an active wolf water-shake animation and broadcasts
// `EntityEventWolfCancelShake` (56).
func (s *Server) CancelWolfShake(entityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	st := s.ensureWolfPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	wasShaking := st.isShaking
	st.isShaking = false
	st.shakeAnim = 0
	st.shakeAnimO = 0
	fm.mu.Unlock()
	if wasShaking && s.entities != nil {
		if ent := s.entities.Get(entityID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlayEntityEvent,
				EncodeEntityEventPacket(entityID, EntityEventWolfCancelShake))
		}
	}
}

// TickWolfWaterShake advances the water-shake state machine for a wolf by one
// tick (`Wolf.tick` / `Wolf.aiStep` in vanilla 26.1.2):
//   - If the wolf is in water/rain, marks `isWet = true` and cancels any active shake.
//   - If `isWet && !isShaking && onGround` (out of water), starts shaking (`isShaking = true`,
//     broadcasts `EntityEventWolfShakeWater = 8`).
//   - Advances `shakeAnim` by `+0.05` per tick; at `shakeAnim == 0` plays `entity.wolf.shake`;
//     when `shakeAnim >= 2.0` (40 ticks), clears `isWet` and `isShaking`.
func (s *Server) TickWolfWaterShake(entityID int32) (shaking, finished bool) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false, false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeWolf {
		return false, false
	}
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()

	_, _, _, inFluid := s.EntitySubmergedFluidDepth(dim, ent.X, ent.Y, ent.Z)
	if inFluid {
		s.SetWolfWet(entityID, true)
		return false, false
	}

	st := s.ensureWolfPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	if st.isWet && !st.isShaking && ent.OnGround {
		st.isShaking = true
		st.shakeAnim = 0.0
		st.shakeAnimO = 0.0
		fm.mu.Unlock()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
			EncodeEntityEventPacket(entityID, EntityEventWolfShakeWater))
		fm.mu.Lock()
	}

	if !st.isShaking {
		fm.mu.Unlock()
		return false, false
	}

	playSound := st.shakeAnim == 0.0
	st.shakeAnimO = st.shakeAnim
	st.shakeAnim += WolfShakeAnimStep
	if st.shakeAnimO >= 2.0 {
		st.isWet = false
		st.isShaking = false
		st.shakeAnimO = 0.0
		st.shakeAnim = 0.0
		fm.mu.Unlock()
		return false, true
	}
	fm.mu.Unlock()

	if playSound {
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundWolfShake, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	}
	return true, false
}

// IsWolfBeggingItem reports whether a wolf will beg (`BegGoal.playerHoldingInteresting`)
// when a player holds `itemName`:
//   - Always begs for `minecraft:bone` (unless angry).
//   - If tamed, also begs for any `#minecraft:wolf_food` meat item.
func IsWolfBeggingItem(tamed bool, itemName string) bool {
	norm := canonicalResourceName(itemName)
	if norm == WolfTameBoneItemID {
		return true
	}
	if tamed && IsWolfMeatItem(norm) {
		return true
	}
	return false
}

// SetWolfInterested sets `Wolf.DATA_INTERESTED_ID` (index 19, begging head tilt)
// for a wolf entity and broadcasts the updated entity data packet.
func (s *Server) SetWolfInterested(entityID int32, interested bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeWolf {
		return false
	}
	st := s.ensureWolfPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.interested = interested
	st.interestedAngleO = st.interestedAngle
	if interested {
		st.interestedAngle += (1.0 - st.interestedAngle) * 0.4
	} else {
		st.interestedAngle += (0.0 - st.interestedAngle) * 0.4
	}
	fm.mu.Unlock()

	tst, _ := s.GetTamedMobState(entityID)
	hp := s.MobHealth(entityID)
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeWolfEntityDataPacket(entityID, hp, tst.Tamed, tst.Sitting, tst.CollarColor, int32(tst.AngerTicks)))
	return true
}

// IsWolfInterested reports whether a wolf is currently begging (`DATA_INTERESTED_ID`).
func (s *Server) IsWolfInterested(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	st := s.ensureWolfPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.RLock()
	v := st.interested
	fm.mu.RUnlock()
	return v
}

// WolfHeadRollAngle returns `Wolf.getHeadRollAngle(partialTick)` (`interestedAngle * 0.15 * pi`).
func (s *Server) WolfHeadRollAngle(entityID int32) float32 {
	if s == nil || entityID <= 0 {
		return 0
	}
	st := s.ensureWolfPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.RLock()
	a := st.interestedAngle
	fm.mu.RUnlock()
	return a * 0.15 * math.Pi
}

// UpdateWolfBeggingFromNearbyPlayers checks if any player within `WolfBegLookupRange`
// (8.0 blocks) is holding a bone or (for tamed wolves) wolf food, and updates
// `SetWolfInterested`.
func (s *Server) UpdateWolfBeggingFromNearbyPlayers(entityID int32) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeWolf {
		return false
	}
	tst, _ := s.GetTamedMobState(entityID)
	if tst.AngerTicks > 0 {
		s.SetWolfInterested(entityID, false)
		return false
	}
	dim := ent.EffectiveDimension()
	maxDistSq := WolfBegLookupRange * WolfBegLookupRange
	interested := false

	s.playersMu.RLock()
	for _, p := range s.players {
		if p == nil || !p.IsJoined() || p.IsDead() {
			continue
		}
		pSnap := p.Snapshot()
		if world.NormalizeDimension(pSnap.Dimension) != dim || pSnap.GameMode == GameModeSpectator {
			continue
		}
		dx := pSnap.X - ent.X
		dy := pSnap.Y - ent.Y
		dz := pSnap.Z - ent.Z
		if dx*dx+dy*dy+dz*dz > maxDistSq {
			continue
		}
		if IsWolfBeggingItem(tst.Tamed, p.HeldItem().ResolvedID()) || IsWolfBeggingItem(tst.Tamed, p.InventorySlot(45).ResolvedID()) {
			interested = true
			break
		}
	}
	s.playersMu.RUnlock()

	s.SetWolfInterested(entityID, interested)
	return interested
}

// ForgiveWolfAnger clears a wolf's persistent anger timer (`AngerTicks = 0`) and
// angry target (`TargetEntityID = 0`, `TargetPlayer = nil`), matching `NeutralMob.stopBeingAngry()`.
func (s *Server) ForgiveWolfAnger(entityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	st := s.ensureTamedMobState(entityID, MobTypeWolf)
	if st == nil {
		return
	}
	mgr := s.tamedManager()
	mgr.mu.Lock()
	st.AngerTicks = 0
	st.TargetEntityID = 0
	st.TargetPlayer = nil
	mgr.mu.Unlock()
}

// WolfTailAngle computes `Wolf.getTailAngle()` in vanilla 26.1.2:
//   - Angry (`AngerTicks > 0`): `1.5393804` (`0.49 * pi`)
//   - Tamed: `(0.55 - (maxHealth - health)/maxHealth * 0.4) * pi`
//   - Wild: `0.62831855` (`0.20 * pi`)
func (s *Server) WolfTailAngle(entityID int32) float32 {
	if s == nil || entityID <= 0 {
		return WolfWildTailAngle
	}
	tst, ok := s.GetTamedMobState(entityID)
	if !ok {
		return WolfWildTailAngle
	}
	if tst.AngerTicks > 0 {
		return WolfAngryTailAngle
	}
	if !tst.Tamed {
		return WolfWildTailAngle
	}
	maxHP := DefaultWolfTamedMaxHealth
	curHP := s.MobHealth(entityID)
	if curHP <= 0 || curHP > maxHP {
		curHP = maxHP
	}
	missingFrac := (maxHP - curHP) / maxHP
	return (0.55 - missingFrac*0.4) * math.Pi
}

// WolfWantsToAttack implements `Wolf.wantsToAttack(target, owner)` in vanilla 26.1.2:
//   - Never attacks Creepers, Ghasts, or Armor Stands.
//   - Never attacks another tamed Wolf with the same owner.
//   - Never attacks tamed Cats, Parrots, or tamed Equines/Llamas.
func (s *Server) WolfWantsToAttack(wolfEntityID, targetEntityID int32) bool {
	if s == nil || s.entities == nil || wolfEntityID <= 0 || targetEntityID <= 0 || wolfEntityID == targetEntityID {
		return false
	}
	target := s.entities.Get(targetEntityID)
	if target == nil {
		return false
	}
	targetType := canonicalResourceName(target.TypeName)
	switch targetType {
	case MobTypeCreeper, MobTypeGhast, EntityTypeArmorStand:
		return false
	}
	wolfTst, _ := s.GetTamedMobState(wolfEntityID)
	if targetType == MobTypeWolf {
		otherTst, ok := s.GetTamedMobState(targetEntityID)
		if ok && otherTst.Tamed && otherTst.OwnerUUID == wolfTst.OwnerUUID {
			return false
		}
		return true
	}
	if targetType == MobTypeCat || targetType == MobTypeParrot {
		otherTst, ok := s.GetTamedMobState(targetEntityID)
		if ok && otherTst.Tamed {
			return false
		}
	}
	if IsEquineOrLlamaMob(targetType) && s.IsMobTamed(targetEntityID) {
		return false
	}
	return true
}

// IsWildWolfPreyType reports whether an untamed wolf naturally hunts a mob of
// `typeName` (`NonTameRandomTargetGoal` in `Wolf.registerGoals`: `#minecraft:amanita`
// prey `sheep`, `rabbit`, `fox`, or baby `turtle`).
func IsWildWolfPreyType(typeName string, isBaby bool) bool {
	switch canonicalResourceName(typeName) {
	case MobTypeSheep, MobTypeRabbit, MobTypeFox:
		return true
	case MobTypeTurtle:
		return isBaby
	default:
		return false
	}
}

// IsWolfSkeletonTargetType reports whether a wolf naturally targets `typeName`
// (`AbstractSkeleton`: `skeleton`, `wither_skeleton`, `stray`, `bogged`).
func IsWolfSkeletonTargetType(typeName string) bool {
	return IsSkeletonFamilyMob(typeName)
}

// WolfAvoidLlamaCheck checks whether any `minecraft:llama` or `minecraft:trader_llama`
// is within `WolfAvoidLlamaDistance` (24.0 blocks) of `wolfEntityID` (`WolfAvoidEntityGoal`).
func (s *Server) WolfAvoidLlamaCheck(wolfEntityID int32) (llamaID int32, shouldAvoid bool) {
	if s == nil || s.entities == nil || wolfEntityID <= 0 {
		return 0, false
	}
	wolf := s.entities.Get(wolfEntityID)
	if wolf == nil || canonicalResourceName(wolf.TypeName) != MobTypeWolf {
		return 0, false
	}
	dim := wolf.EffectiveDimension()
	maxDistSq := WolfAvoidLlamaDistance * WolfAvoidLlamaDistance
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		other := &allEnts[i]
		if other.ID == wolfEntityID || other.EffectiveDimension() != dim {
			continue
		}
		norm := canonicalResourceName(other.TypeName)
		if norm != MobTypeLlama && norm != MobTypeTraderLlama {
			continue
		}
		dx := other.X - wolf.X
		dy := other.Y - wolf.Y
		dz := other.Z - wolf.Z
		if dx*dx+dy*dy+dz*dz <= maxDistSq {
			return other.ID, true
		}
	}
	return 0, false
}

// ============================================================================
// 2. CAT & OCELOT: Sound Variants,Weighted Morning Gift, Bed/Block Goals, Stealth
// ============================================================================

// AllCatSoundVariants returns a copy of all 2 vanilla 26.1.2 `CatSoundVariants`.
func AllCatSoundVariants() []string {
	out := make([]string, len(allCatSoundVariants))
	copy(out, allCatSoundVariants)
	return out
}

// CatSoundVariantRegistryIndex returns the registry index (0..1) for a
// `minecraft:cat_sound_variant` identifier.
func CatSoundVariantRegistryIndex(variant string) int32 {
	if canonicalResourceName(variant) == CatSoundVariantRoyal {
		return 1
	}
	return 0
}

// SelectRandomCatSoundVariant picks one of the 2 vanilla 26.1.2 cat sound variants.
func SelectRandomCatSoundVariant(rng *rand.Rand) string {
	if rng != nil && rng.Intn(2) == 1 {
		return CatSoundVariantRoyal
	}
	return CatSoundVariantClassic
}

// CatSoundVariant returns the cat sound variant (`classic` or `royal`) for entityID.
func (s *Server) CatSoundVariant(entityID int32) string {
	if s == nil || entityID <= 0 {
		return CatSoundVariantClassic
	}
	st := s.ensureCatPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.RLock()
	v := st.soundVariant
	fm.mu.RUnlock()
	return v
}

// SetCatSoundVariant sets the sound variant for a cat entity.
func (s *Server) SetCatSoundVariant(entityID int32, variant string) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	norm := canonicalResourceName(variant)
	if norm != CatSoundVariantRoyal {
		norm = CatSoundVariantClassic
	}
	st := s.ensureCatPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.soundVariant = norm
	fm.mu.Unlock()
	return true
}

// RollCatMorningGiftLoot rolls 1 item from the vanilla 26.1.2
// `data/minecraft/loot_table/gameplay/cat_morning_gift.json` table:
//   - `minecraft:rabbit_hide` (weight 10)
//   - `minecraft:rabbit_foot` (weight 10)
//   - `minecraft:chicken` (weight 10)
//   - `minecraft:feather` (weight 10)
//   - `minecraft:rotten_flesh` (weight 10)
//   - `minecraft:string` (weight 10)
//   - `minecraft:phantom_membrane` (weight 2)
//     Total weight = 62.
func RollCatMorningGiftLoot(rng *rand.Rand) world.ItemStack {
	type weightedGift struct {
		itemID string
		weight int
	}
	entries := [7]weightedGift{
		{"minecraft:rabbit_hide", 10},
		{"minecraft:rabbit_foot", 10},
		{"minecraft:chicken", 10},
		{"minecraft:feather", 10},
		{"minecraft:rotten_flesh", 10},
		{"minecraft:string", 10},
		{"minecraft:phantom_membrane", 2},
	}
	const totalWeight = 62
	roll := 0
	if rng != nil {
		roll = rng.Intn(totalWeight)
	}
	acc := 0
	for _, e := range entries {
		acc += e.weight
		if roll < acc {
			return world.NewNamedItemStack(e.itemID, 1)
		}
	}
	return world.NewNamedItemStack("minecraft:string", 1)
}

// UpdateCatRelaxOnSleepingOwner implements `CatRelaxOnOwnerGoal` & `CatLieOnBedGoal`
// in vanilla 26.1.2:
//   - While `ownerSleeping` is true and the tamed, non-sitting cat is within 10 blocks
//     of its owner, sets `IS_LYING = true`, increments `onBedTicks`, and once
//     `onBedTicks >= 40` sets `RELAX_STATE_ONE = true` and plays `entity.cat.purr`.
//   - When `ownerSleeping` transitions to false, clears `IS_LYING` / `RELAX_STATE_ONE`;
//     if `sleepTimer >= 100`, attempts to deliver a morning gift (`70%` chance).
func (s *Server) UpdateCatRelaxOnSleepingOwner(catEntityID int32, owner *PlayerSession, ownerSleeping bool, sleepTimer int, rng *rand.Rand) (lying, relaxed, purred, gifted bool) {
	if s == nil || s.entities == nil || catEntityID <= 0 || owner == nil {
		return false, false, false, false
	}
	ent := s.entities.Get(catEntityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeCat {
		return false, false, false, false
	}
	tst, ok := s.GetTamedMobState(catEntityID)
	if !ok || !tst.Tamed || tst.Sitting || tst.OwnerUUID != owner.Profile.UUID {
		return false, false, false, false
	}
	st := s.ensureCatPolishState(catEntityID)
	fm := s.farmPolish()

	if !ownerSleeping {
		fm.mu.Lock()
		wasOnBed := st.onBedTicks > 0
		st.onBedTicks = 0
		fm.mu.Unlock()
		s.SetCatLyingOnBed(catEntityID, false, false)
		if wasOnBed && sleepTimer >= CatMorningGiftSleepTimerMin {
			_, _, gifted = s.TryDeliverCatMorningGift(owner, false, rng)
		}
		return false, false, false, gifted
	}

	oSnap := owner.Snapshot()
	dx := ent.X - oSnap.X
	dy := ent.Y - oSnap.Y
	dz := ent.Z - oSnap.Z
	if dx*dx+dy*dy+dz*dz > CatMorningGiftSearchRange*CatMorningGiftSearchRange {
		return false, false, false, false
	}

	fm.mu.Lock()
	st.onBedTicks++
	ticks := st.onBedTicks
	fm.mu.Unlock()

	lying = true
	relaxed = ticks >= CatRelaxOnBedTicksThreshold
	s.SetCatLyingOnBed(catEntityID, lying, relaxed)
	if relaxed {
		purred = true
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundCatPurr, SoundSourceNeutral, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	}
	return lying, relaxed, purred, false
}

// IsCatSitTargetBlock implements `CatSitOnBlockGoal.isValidTarget` in vanilla 26.1.2:
// returns true if `(bx, by, bz)` has air above it and is a `chest`/`trapped_chest`,
// a lit `furnace`/`blast_furnace`/`smoker`, or the `foot` part of any bed (`#minecraft:beds`).
func IsCatSitTargetBlock(cache *world.Cache, bx, by, bz int) bool {
	if cache == nil || by+1 >= world.MinY+world.WorldHeight {
		return false
	}
	if cache.GetBlock(bx, by+1, bz) != world.StateAir {
		return false
	}
	blk := cache.GetBlock(bx, by, bz)
	name := world.BlockName(blk)
	props := world.BlockProperties(blk)
	switch name {
	case "minecraft:chest", "minecraft:trapped_chest":
		return true
	case "minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker":
		return props["lit"] == "true"
	default:
		if strings.HasSuffix(name, "_bed") {
			return props["part"] != "head"
		}
		return false
	}
}

// TryCatSitOnNearbyBlock scans an 8x2x8 box around a tamed, non-sitting cat for
// a valid `CatSitOnBlockGoal` block (chest, lit furnace, or bed foot) and moves
// the cat onto the block in sitting pose.
func (s *Server) TryCatSitOnNearbyBlock(catEntityID int32) (bx, by, bz int, satOnBlock bool) {
	if s == nil || s.entities == nil || catEntityID <= 0 {
		return 0, 0, 0, false
	}
	ent := s.entities.Get(catEntityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeCat {
		return 0, 0, 0, false
	}
	tst, ok := s.GetTamedMobState(catEntityID)
	if !ok || !tst.Tamed || tst.Sitting || s.IsEntityLeashed(catEntityID) {
		return 0, 0, 0, false
	}
	cache := s.DimensionChunks(ent.EffectiveDimension())
	if cache == nil {
		return 0, 0, 0, false
	}
	cx := int(math.Floor(ent.X))
	cy := int(math.Floor(ent.Y))
	cz := int(math.Floor(ent.Z))
	for dy := -1; dy <= 1; dy++ {
		y := cy + dy
		if y < world.MinY || y+1 >= world.MinY+world.WorldHeight {
			continue
		}
		for dx := -CatSitOnBlockSearchRadius; dx <= CatSitOnBlockSearchRadius; dx++ {
			for dz := -CatSitOnBlockSearchRadius; dz <= CatSitOnBlockSearchRadius; dz++ {
				tx, tz := cx+dx, cz+dz
				if IsCatSitTargetBlock(cache, tx, y, tz) {
					s.entities.Update(catEntityID, func(e *world.Entity) {
						e.X = float64(tx) + 0.5
						e.Y = float64(y + 1)
						e.Z = float64(tz) + 0.5
					})
					s.SetMobSitting(catEntityID, true)
					st := s.ensureCatPolishState(catEntityID)
					fm := s.farmPolish()
					fm.mu.Lock()
					st.sittingBlock = [3]int{tx, y, tz}
					st.onBlock = true
					fm.mu.Unlock()
					return tx, y, tz, true
				}
			}
		}
	}
	return 0, 0, 0, false
}

// RollCatDeathLoot rolls vanilla 26.1.2 `entities/cat.json` death loot:
// `0..2` `minecraft:string` (+ `0..lootingLevel`).
func RollCatDeathLoot(rng *rand.Rand, lootingLevel int) []world.ItemStack {
	count := int32(1)
	if rng != nil {
		count = int32(rng.Intn(3))
		if lootingLevel > 0 {
			count += int32(rng.Intn(lootingLevel + 1))
		}
	}
	if count <= 0 {
		return nil
	}
	if stack := world.NewNamedItemStack("minecraft:string", count); !stack.IsEmpty() {
		return []world.ItemStack{stack}
	}
	return nil
}

// OcelotMovementSpeedForPose returns the effective movement speed for an ocelot
// using vanilla `Ocelot.customServerAiStep` speed modifiers (`CROUCH_SPEED_MOD = 0.6`,
// `WALK_SPEED_MOD = 0.8`, `SPRINT_SPEED_MOD = 1.33`).
func OcelotMovementSpeedForPose(crouching, sprinting bool) float64 {
	if crouching {
		return OcelotWanderSpeed * OcelotCrouchSpeedMod
	}
	if sprinting {
		return OcelotWanderSpeed * OcelotSprintSpeedMod
	}
	return OcelotWanderSpeed * OcelotWalkSpeedMod
}

// ShouldOcelotAvoidPlayers reports whether the ocelot with entityID actively
// avoids players within 16 blocks (`!isTrusting()`).
func (s *Server) ShouldOcelotAvoidPlayers(entityID int32) bool {
	return !s.IsOcelotTrusting(entityID)
}

// IsOcelotPrey reports whether an ocelot hunts `typeName` (`chicken` or baby `turtle`).
func IsOcelotPrey(typeName string, isBaby bool) bool {
	switch canonicalResourceName(typeName) {
	case MobTypeChicken:
		return true
	case MobTypeTurtle:
		return isBaby
	default:
		return false
	}
}

// ============================================================================
// 3. PARROT: 42-Entry MOB_SOUND_MAP, ShoulderRidingEntity, Flapping & Loot
// ============================================================================

// ParrotMobSoundMap returns a copy of all 42 entries in `Parrot.MOB_SOUND_MAP`
// in Minecraft 26.1.2.
func ParrotMobSoundMap() map[string]string {
	out := make(map[string]string, len(parrotMobSoundMap2612))
	for k, v := range parrotMobSoundMap2612 {
		out[k] = v
	}
	return out
}

// SetParrotRideCooldown sets the `ShoulderRidingEntity.rideCooldownCounter`
// for a parrot entity (`canSitOnShoulder` requires `rideCooldownTicks > 100`).
func (s *Server) SetParrotRideCooldown(entityID int32, ticks int) {
	if s == nil || entityID <= 0 {
		return
	}
	st := s.ensureParrotPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.Lock()
	st.rideCooldownTicks = ticks
	fm.mu.Unlock()
}

// CanParrotSitOnShoulder implements `ShoulderRidingEntity.canSitOnShoulder()`
// and `LandOnOwnersShoulderGoal.canUse()` in vanilla 26.1.2:
// requires `rideCooldownCounter > 100`, tamed, not sitting, and not leashed.
func (s *Server) CanParrotSitOnShoulder(entityID int32) bool {
	if s == nil || entityID <= 0 {
		return false
	}
	tst, ok := s.GetTamedMobState(entityID)
	if !ok || !tst.Tamed || tst.Sitting || s.IsEntityLeashed(entityID) {
		return false
	}
	st := s.ensureParrotPolishState(entityID)
	fm := s.farmPolish()
	fm.mu.RLock()
	cooldown := st.rideCooldownTicks
	fm.mu.RUnlock()
	return cooldown > ParrotRideCooldownTicks
}

// TryLandParrotOnOwnerShoulder implements `LandOnOwnersShoulderGoal.tick()`:
// if the parrot can sit on a shoulder and its owner is alive, not spectator,
// not flying, and not in water or powder snow, mounts the parrot onto the
// owner's left or right shoulder.
func (s *Server) TryLandParrotOnOwnerShoulder(entityID int32, owner *PlayerSession) (perched bool, side string) {
	if s == nil || owner == nil || !s.CanParrotSitOnShoulder(entityID) {
		return false, ""
	}
	snap := owner.Snapshot()
	if owner.IsDead() || snap.GameMode == GameModeSpectator || snap.Flying {
		return false, ""
	}
	dim := world.NormalizeDimension(snap.Dimension)
	if _, _, _, submerged := s.EntitySubmergedFluidDepth(dim, snap.X, snap.Y, snap.Z); submerged {
		return false, ""
	}
	if cache := s.DimensionChunks(dim); cache != nil {
		bx, by, bz := int(math.Floor(snap.X)), int(math.Floor(snap.Y)), int(math.Floor(snap.Z))
		if world.BlockName(cache.GetBlock(bx, by, bz)) == "minecraft:powder_snow" {
			return false, ""
		}
	}
	leftBefore, _, _, _ := s.PlayerShoulderParrots(owner)
	if !s.TryPerchParrotOnShoulder(owner, entityID) {
		return false, ""
	}
	if leftBefore == nil {
		return true, "left"
	}
	return true, "right"
}

// CheckPlayerShoulderParrotDismount implements `Player.removeEntitiesOnShoulder`
// in vanilla 26.1.2: dismounts perched shoulder parrots when the player falls
// (`fallDistance > 0.5`), enters water, lava, or powder snow, takes damage, or starts flying.
func (s *Server) CheckPlayerShoulderParrotDismount(owner *PlayerSession, fallDistance float64, inWater, inLava, inPowderSnow, tookDamage, isFlying bool) []int32 {
	if s == nil || owner == nil {
		return nil
	}
	if fallDistance > ParrotDismountFallDistanceMin || inWater || inLava || inPowderSnow || tookDamage || isFlying {
		ids := s.DismountShoulderParrots(owner)
		for _, id := range ids {
			s.SetParrotRideCooldown(id, 0)
		}
		return ids
	}
	return nil
}

// ParrotCalculateFlapping implements `Parrot.aiStep` slow-falling (`vy * 0.6` when
// falling) and `Parrot.checkFallDamage` (always `0` fall damage).
func ParrotCalculateFlapping(vy float64, onGround bool) (nextVY float64, fallDamage float32) {
	nextVY = vy
	if !onGround && nextVY < 0.0 {
		nextVY *= ParrotFlapFallMultiplier
	}
	return nextVY, 0.0
}

// RollParrotDeathLoot rolls vanilla 26.1.2 `entities/parrot.json` death loot:
// `1..2` `minecraft:feather` (+ `0..lootingLevel`).
func RollParrotDeathLoot(rng *rand.Rand, lootingLevel int) []world.ItemStack {
	count := int32(1)
	if rng != nil {
		count = int32(1 + rng.Intn(2))
		if lootingLevel > 0 {
			count += int32(rng.Intn(lootingLevel + 1))
		}
	}
	if stack := world.NewNamedItemStack("minecraft:feather", count); !stack.IsEmpty() {
		return []world.ItemStack{stack}
	}
	return nil
}
