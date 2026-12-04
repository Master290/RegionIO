package server

import (
	"errors"
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// WitchBehaviorState tracks a `minecraft:witch` entity's potion drinking and
// splash-potion throwing state.
type WitchBehaviorState struct {
	EntityID               int32
	Drinking               bool
	DrinkingPotion         string
	DrinkTicksLeft         int
	SpeedModifierDrinking  float64
	ThrowCooldown          int
	SeeTime                int
	HealRaidersCooldown    int
	LastDamageWasFire      bool
	PrevTargetID           int32
	PrevTargetX            float64
	PrevTargetZ            float64
	LastThrownPotion       string
	LastThrownProjectileID int32
}

// EncodeWitchDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating `Raider.IS_CELEBRATING` (index 16, BOOLEAN) and
// `Witch.DATA_USING_ITEM` (index 17, BOOLEAN).
func EncodeWitchDataPacket(entityID int32, celebrating, drinking bool) []byte {
	w := protocol.NewWriter(16)
	w.VarInt(entityID)
	w.Byte(EntityDataRaiderCelebratingID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(celebrating)
	w.Byte(EntityDataWitchUsingItemID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(drinking)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeWitchDataPacket decodes a ClientboundSetEntityDataPacket produced by
// EncodeWitchDataPacket.
func DecodeWitchDataPacket(r *protocol.Reader) (entityID int32, celebrating, drinking bool, err error) {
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
			return 0, false, false, errors.New("witch: unexpected boolean serializer")
		}
		val, err := r.Bool()
		if err != nil {
			return 0, false, false, err
		}
		switch idx {
		case EntityDataRaiderCelebratingID:
			celebrating = val
		case EntityDataWitchUsingItemID:
			drinking = val
		default:
			return 0, false, false, errors.New("witch: unexpected data index")
		}
	}
	return entityID, celebrating, drinking, nil
}

// ============================================================================
// 5. WITCH (minecraft:witch, ID 144) — POTION DRINKING, SPLASH THROW & RAID SUPPORT
// ============================================================================

// GetWitchState returns a snapshot of the WitchBehaviorState for entityID.
func (s *Server) GetWitchState(entityID int32) (WitchBehaviorState, bool) {
	if s == nil {
		return WitchBehaviorState{}, false
	}
	mgr := s.illagerManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	st, ok := mgr.witches[entityID]
	if !ok || st == nil {
		return WitchBehaviorState{}, false
	}
	return *st, true
}

// ReduceWitchMagicDamage applies the vanilla 85% magic/potion damage resistance
// of `minecraft:witch` (`damage * 0.15`).
func ReduceWitchMagicDamage(rawDamage float32) float32 {
	if rawDamage <= 0 {
		return 0
	}
	return rawDamage * WitchMagicDamageMultiplier
}

// SelectWitchSelfPotion evaluates a Witch's current situation and returns the
// potion type (`WitchPotionWaterBreathing`, `WitchPotionFireResistance`,
// `WitchPotionHealing`, or `WitchPotionSwiftness`) it should drink, or `""` if none.
func (s *Server) SelectWitchSelfPotion(witchID int32, targetDist float64) string {
	return s.TrySelectWitchSelfPotionAiStep2612(witchID, targetDist > 0, targetDist*targetDist, nil)
}

// StartWitchDrinkPotion begins a 32-tick potion drinking cycle on Witch
// `witchID` for `potionType`, equipping `minecraft:potion` in `MAINHAND`, applying
// `SPEED_MODIFIER_DRINKING` (`-0.25 ADD_VALUE`), setting `Witch.DATA_USING_ITEM = true`,
// and playing `SoundWitchDrink`.
func (s *Server) StartWitchDrinkPotion(witchID int32, potionType string) bool {
	if s == nil || s.entities == nil || potionType == "" {
		return false
	}
	ent := s.entities.Get(witchID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeWitch {
		return false
	}
	s.ensureIllagerOrRaiderState(witchID, MobTypeWitch, false)
	s.equipWitchMainHandPotion2612(witchID, potionType)

	mgr := s.illagerManager()
	mgr.mu.Lock()
	st := mgr.witches[witchID]
	st.Drinking = true
	st.DrinkingPotion = potionType
	st.DrinkTicksLeft = WitchDrinkDurationTicks
	st.SpeedModifierDrinking = WitchDrinkingSpeedModifier2612
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeWitchDataPacket(witchID, false, true))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundWitchDrink, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return true
}

// FinishWitchDrinkPotion completes the Witch's potion drinking and applies the
// resulting self-buff or heal (`Water Breathing`, `Fire Resistance`, `Healing`,
// or `Swiftness`), clearing `MAINHAND` to `ItemStack.EMPTY`, removing
// `SPEED_MODIFIER_DRINKING`, emitting `GameEventDrink`, and setting `DATA_USING_ITEM = false`.
func (s *Server) FinishWitchDrinkPotion(witchID int32) (appliedPotion string, ok bool) {
	if s == nil || s.entities == nil {
		return "", false
	}
	ent := s.entities.Get(witchID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeWitch {
		return "", false
	}
	mgr := s.illagerManager()
	mgr.mu.Lock()
	st := mgr.witches[witchID]
	if st == nil || !st.Drinking {
		mgr.mu.Unlock()
		return "", false
	}
	appliedPotion = st.DrinkingPotion
	st.Drinking = false
	st.DrinkingPotion = ""
	st.DrinkTicksLeft = 0
	st.SpeedModifierDrinking = 0
	if appliedPotion == WitchPotionFireResistance {
		st.LastDamageWasFire = false
	}
	mgr.mu.Unlock()

	held := s.MobEquipment(witchID, EquipmentSlotMainHand)
	hadValidPotionInHand := canonicalResourceName(held.ResolvedID()) == "minecraft:potion"
	s.equipWitchMainHandPotion2612(witchID, "")

	if hadValidPotionInHand {
		switch appliedPotion {
		case WitchPotionWaterBreathing:
			s.ApplyEntityEffectScaled(witchID, NewStatusEffectInstance(EffectWaterBreathing, WitchSelfBuffDurationTicks, 0), 1.0)
		case WitchPotionFireResistance:
			s.ApplyEntityEffectScaled(witchID, NewStatusEffectInstance(EffectFireResistance, WitchSelfBuffDurationTicks, 0), 1.0)
		case WitchPotionHealing:
			cur := s.MobHealth(witchID)
			next := cur + WitchHealAmount
			if next > DefaultWitchMaxHealth {
				next = DefaultWitchMaxHealth
			}
			s.SetMobHealth(witchID, next)
		case WitchPotionSwiftness:
			s.ApplyEntityEffectScaled(witchID, NewStatusEffectInstance(EffectSpeed, WitchSelfBuffDurationTicks, 0), 1.0)
		}
	}

	dim := ent.EffectiveDimension()
	s.EmitGameEvent(dim, GameEventDrink, ent.X, ent.Y, ent.Z, VibrationSource{EntityID: witchID})
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
		EncodeWitchDataPacket(witchID, false, false))
	return appliedPotion, true
}

// WitchThrowSplashPotionAtPlayer chooses and throws the vanilla offensive splash
// potion from Witch `witchID` at `target`:
//   - Horizontal distance >= 8.0 and target lacks Slowness -> Splash Potion of Slowness (90s)
//   - Target HP >= 8.0 and target lacks Poison -> Splash Potion of Poison (45s)
//   - Horizontal distance <= 3.0 and target lacks Weakness -> Splash Potion of Weakness (90s)
//   - Otherwise -> Splash Potion of Harming (6.0 instant magic damage)
func (s *Server) WitchThrowSplashPotionAtPlayer(witchID int32, target *PlayerSession) (potionType string, thrown bool) {
	if s == nil || s.entities == nil || target == nil || target.IsDead() {
		return "", false
	}
	ent := s.entities.Get(witchID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeWitch {
		return "", false
	}
	s.ensureIllagerOrRaiderState(witchID, MobTypeWitch, false)
	snap := target.Snapshot()
	dx := snap.X - ent.X
	dz := snap.Z - ent.Z
	horizDist := math.Hypot(dx, dz)

	potionType = SelectWitchCombatSplashPotion2612(
		horizDist,
		snap.Health,
		target.HasPlayerEffect(EffectSlowness),
		target.HasPlayerEffect(EffectPoison),
		target.HasPlayerEffect(EffectWeakness),
		nil,
	)
	switch potionType {
	case WitchPotionSlowness:
		s.ApplyPlayerEffect(target, NewStatusEffectInstance(EffectSlowness, WitchSlownessSplashTicks, 0))
	case WitchPotionPoison:
		s.ApplyPlayerEffect(target, NewStatusEffectInstance(EffectPoison, WitchPoisonSplashTicks, 0))
	case WitchPotionWeakness:
		s.ApplyPlayerEffect(target, NewStatusEffectInstance(EffectWeakness, WitchWeaknessSplashTicks, 0))
	default:
		potionType = WitchPotionHarming
		s.DamagePlayerWithArmor(target, WitchHarmingSplashDamage, "magic")
	}

	mgr := s.illagerManager()
	mgr.mu.Lock()
	if st := mgr.witches[witchID]; st != nil {
		st.LastThrownPotion = potionType
		st.ThrowCooldown = WitchThrowCooldownTicks
	}
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundWitchThrow, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	return potionType, true
}

// TryWitchHealRaidAlly checks if Witch `witchID` belongs to an active Raid and
// has an injured non-Witch Raider within `WitchThrowRange` (`10` blocks); if so,
// throws `Potions.HEALING` when `allyHP <= 4.0` or `Potions.REGENERATION` when
// `allyHP > 4.0`, matching `Witch.performRangedAttack` + `NearestHealableRaiderTargetGoal` in 26.1.2!
func (s *Server) TryWitchHealRaidAlly(witchID int32) (healedRaiderID int32, healed bool) {
	if s == nil || s.entities == nil {
		return 0, false
	}
	ent := s.entities.Get(witchID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeWitch {
		return 0, false
	}
	s.ensureIllagerOrRaiderState(witchID, MobTypeWitch, false)
	rm := s.raidManager()
	rm.mu.Lock()
	ws := rm.raiderIndex[witchID]
	var raidID int32
	if ws != nil {
		raidID = ws.RaidID
	}
	var candidateIDs []int32
	if raidID > 0 {
		if r := rm.raids[raidID]; r != nil && r.Status == RaidStatusOngoing {
			for eid := range r.Raiders {
				if eid != witchID {
					candidateIDs = append(candidateIDs, eid)
				}
			}
		}
	}
	rm.mu.Unlock()

	if len(candidateIDs) == 0 {
		return 0, false
	}
	dim := ent.EffectiveDimension()
	maxDistSq := WitchThrowRange * WitchThrowRange
	for _, cid := range candidateIDs {
		ally := s.entities.Get(cid)
		if ally == nil || ally.EffectiveDimension() != dim {
			continue
		}
		// `NearestHealableRaiderTargetGoal` selector excludes other Witches (`!target.is(EntityType.WITCH)`).
		if canonicalResourceName(ally.TypeName) == MobTypeWitch {
			continue
		}
		maxHP := RaiderMaxHealth(ally.TypeName)
		curHP := s.MobHealth(cid)
		if curHP <= 0 || curHP >= maxHP {
			continue
		}
		dx := ally.X - ent.X
		dy := ally.Y - ent.Y
		dz := ally.Z - ent.Z
		if dx*dx+dy*dy+dz*dz <= maxDistSq {
			chosenPot := SelectWitchRaiderSupportPotion2612(curHP)
			if chosenPot == WitchPotionHealing {
				nextHP := curHP + WitchHealAmount
				if nextHP > maxHP {
					nextHP = maxHP
				}
				s.SetMobHealth(cid, nextHP)
			} else {
				s.ApplyEntityEffectScaled(cid, NewStatusEffectInstance(EffectRegeneration, WitchRegenRaidAllySplashTicks, 0), 1.0)
			}
			mgr := s.illagerManager()
			mgr.mu.Lock()
			if st := mgr.witches[witchID]; st != nil {
				st.LastThrownPotion = chosenPot
				st.ThrowCooldown = WitchThrowCooldownTicks
				st.HealRaidersCooldown = WitchHealRaidersCooldownTicks2612
			}
			mgr.mu.Unlock()
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(SoundWitchThrow, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
			return cid, true
		}
	}
	return 0, false
}

func (s *Server) tickWitches(rng *rand.Rand) {
	mgr := s.illagerManager()
	mgr.mu.RLock()
	if len(mgr.witches) == 0 {
		mgr.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(mgr.witches))
	for id := range mgr.witches {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	for _, id := range ids {
		ent := s.entities.Get(id)
		if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeWitch {
			mgr.mu.Lock()
			delete(mgr.witches, id)
			mgr.mu.Unlock()
			continue
		}
		dim := ent.EffectiveDimension()
		cache := s.DimensionChunks(dim)

		mgr.mu.Lock()
		st := mgr.witches[id]
		if st == nil {
			mgr.mu.Unlock()
			continue
		}
		if st.HealRaidersCooldown > 0 {
			st.HealRaidersCooldown--
		}
		healCD := st.HealRaidersCooldown
		isDrinking := st.Drinking
		mgr.mu.Unlock()

		// Find active target: during active raid when `healCD <= 0`, check injured non-Witch raider (`50%` roll);
		// otherwise nearest survival player within 16 blocks (`attackPlayersGoal` enabled when `healCD <= 0`).
		var targetPlayer *PlayerSession
		var targetRaider *world.Entity
		var targetX, targetEyeY, targetZ, targetVX, targetVZ, targetDistSq float64
		hasTarget := false

		if s.Difficulty() != DifficultyPeaceful {
			if healCD <= 0 && s.IsEntityInActiveRaid2612(id) && (rng == nil || rng.Intn(2) == 0) {
				rm := s.raidManager()
				rm.mu.Lock()
				var candIDs []int32
				if ws := rm.raiderIndex[id]; ws != nil && ws.RaidID > 0 {
					if r := rm.raids[ws.RaidID]; r != nil && r.Status == RaidStatusOngoing {
						for rid := range r.Raiders {
							if rid != id {
								candIDs = append(candIDs, rid)
							}
						}
					}
				}
				rm.mu.Unlock()
				bestRSq := 144.0 // followRange 12^2
				for _, rid := range candIDs {
					ally := s.entities.Get(rid)
					if ally == nil || ally.EffectiveDimension() != dim || canonicalResourceName(ally.TypeName) == MobTypeWitch {
						continue
					}
					hp := s.MobHealth(rid)
					if hp <= 0 || hp >= RaiderMaxHealth(ally.TypeName) {
						continue
					}
					dx, dy, dz := ally.X-ent.X, ally.Y-ent.Y, ally.Z-ent.Z
					dSq := dx*dx + dy*dy + dz*dz
					if dSq <= bestRSq {
						bestRSq = dSq
						allyCopy := *ally
						targetRaider = &allyCopy
						targetX, targetEyeY, targetZ = ally.X, ally.Y+1.62, ally.Z
						targetDistSq = dSq
						hasTarget = true
					}
				}
				if targetRaider != nil {
					mgr.mu.Lock()
					if stNow := mgr.witches[id]; stNow != nil {
						stNow.HealRaidersCooldown = WitchHealRaidersCooldownTicks2612
					}
					mgr.mu.Unlock()
				}
			}
			if !hasTarget && healCD <= 0 {
				bestPSq := 256.0 // 16^2
				for _, p := range s.onlinePlayersSnapshot() {
					if p == nil || p.IsDead() {
						continue
					}
					ps := p.Snapshot()
					if world.NormalizeDimension(ps.Dimension) != dim || ps.GameMode == GameModeCreative || ps.GameMode == GameModeSpectator {
						continue
					}
					dx, dy, dz := ps.X-ent.X, ps.Y-ent.Y, ps.Z-ent.Z
					dSq := dx*dx + dy*dy + dz*dz
					if dSq <= bestPSq {
						bestPSq = dSq
						targetPlayer = p
						targetX, targetEyeY, targetZ = ps.X, ps.Y+1.62, ps.Z
						targetDistSq = dSq
						hasTarget = true
					}
				}
			}
		}

		// 1. `Witch.aiStep()` self-drinking (`usingTime-- <= 0` post-decrement).
		if isDrinking {
			mgr.mu.Lock()
			var finishNow bool
			if stNow := mgr.witches[id]; stNow != nil && stNow.Drinking {
				oldUsing := stNow.DrinkTicksLeft
				stNow.DrinkTicksLeft--
				if oldUsing <= 0 {
					finishNow = true
				}
			}
			mgr.mu.Unlock()
			if finishNow {
				_, _ = s.FinishWitchDrinkPotion(id)
			}
		} else {
			if selfPot := s.TrySelectWitchSelfPotionAiStep2612(id, hasTarget, targetDistSq, rng); selfPot != "" {
				s.StartWitchDrinkPotion(id, selfPot)
			}
		}

		// 2. `RangedAttackGoal(this, 1.0D, 60, 10.0F)`:
		if !hasTarget || s.Difficulty() == DifficultyPeaceful {
			mgr.mu.Lock()
			if stNow := mgr.witches[id]; stNow != nil {
				stNow.SeeTime = 0
				stNow.ThrowCooldown = -1
				stNow.PrevTargetID = 0
			}
			mgr.mu.Unlock()
			continue
		}

		var curTargetID int32
		if targetRaider != nil {
			curTargetID = targetRaider.ID
			targetVX = float64(targetRaider.VelocityX) / 8000.0
			targetVZ = float64(targetRaider.VelocityZ) / 8000.0
		} else if targetPlayer != nil {
			curTargetID = targetPlayer.EntityID
		}

		hasLOS := hasColliderLineOfSight2612(cache, ent.X, ent.Y+WitchEyeHeight2612, ent.Z, targetX, targetEyeY, targetZ)
		mgr.mu.Lock()
		stNow := mgr.witches[id]
		if stNow == nil {
			mgr.mu.Unlock()
			continue
		}
		if curTargetID > 0 && stNow.PrevTargetID == curTargetID && targetVX == 0 && targetVZ == 0 {
			dxMove := targetX - stNow.PrevTargetX
			dzMove := targetZ - stNow.PrevTargetZ
			if dxMove*dxMove+dzMove*dzMove <= 4.0 {
				targetVX = dxMove
				targetVZ = dzMove
			}
		}
		stNow.PrevTargetID = curTargetID
		stNow.PrevTargetX = targetX
		stNow.PrevTargetZ = targetZ
		if hasLOS {
			stNow.SeeTime++
		} else {
			stNow.SeeTime = 0
		}
		seeTime := stNow.SeeTime
		stNow.ThrowCooldown--
		fireNow := false
		if stNow.ThrowCooldown == 0 {
			if hasLOS {
				fireNow = true
				stNow.ThrowCooldown = WitchThrowCooldownTicks
			}
		} else if stNow.ThrowCooldown < 0 {
			stNow.ThrowCooldown = WitchThrowCooldownTicks
		}
		currentlyDrinking := stNow.Drinking
		mgr.mu.Unlock()

		// Move toward target when `distSq > 100.0 || seeTime < 5` using `WitchEffectiveMovementSpeed2612` (`0.0` while drinking!).
		if targetDistSq > WitchThrowRange*WitchThrowRange || seeTime < 5 {
			effSpeed := s.WitchEffectiveMovementSpeed2612(id) * 0.45
			if effSpeed > 0 {
				s.moveIllagerHorizontallyToward2612(id, ent, targetX, targetZ, effSpeed)
				ent = s.entities.Get(id)
				if ent == nil {
					continue
				}
			}
		}

		// `Witch.performRangedAttack`: if `isDrinkingPotion()`, returns early without throwing!
		if fireNow && !currentlyDrinking {
			spawnX, spawnY, spawnZ, vx, vy, vz, horizDist := ComputeWitchSplashPotionAim2612(
				ent.X, ent.Y, ent.Z,
				targetX, targetEyeY, targetZ,
				targetVX, targetVZ,
				rng,
			)
			var potType string
			if targetRaider != nil {
				potType = SelectWitchRaiderSupportPotion2612(s.MobHealth(targetRaider.ID))
			} else if targetPlayer != nil {
				ps := targetPlayer.Snapshot()
				potType = SelectWitchCombatSplashPotion2612(
					horizDist,
					ps.Health,
					targetPlayer.HasPlayerEffect(EffectSlowness),
					targetPlayer.HasPlayerEffect(EffectPoison),
					targetPlayer.HasPlayerEffect(EffectWeakness),
					rng,
				)
			}
			if potType != "" {
				s.SpawnWitchSplashPotionProjectile2612(dim, id, potType, spawnX, spawnY, spawnZ, vx, vy, vz)
				cp := ent.ChunkPos()
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
					EncodeSoundPacket(SoundWitchThrow, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
			}
		}
	}
}
