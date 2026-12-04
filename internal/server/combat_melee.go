package server

import (
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// DamagePlayerWithArmor reduces rawDamage by session's worn armor defense,
// toughness, Fire Resistance, Resistance status effect, and Absorption hearts,
// records damage exhaustion (0.1), and applies the resulting damage via
// DamagePlayerWithEffects. Returns the post-armor, post-resistance damage.
func (s *Server) DamagePlayerWithArmor(session *PlayerSession, rawDamage float32, cause string) float32 {
	if s == nil || session == nil || rawDamage <= 0 || session.IsDead() {
		return 0
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return 0
	}
	if isProjectileDamageCause(cause) && s.DeflectProjectileWithShield(session) {
		s.DamageActiveShield(session, rawDamage)
		return 0
	}
	switch cause {
	case "fire", "in_fire", "on_fire", "lava", "hot_floor", "fireball":
		if session.HasFireResistance() {
			return 0
		}
	}
	def, tough := session.ArmorDefense()
	afterArmor := DamageAfterArmor(rawDamage, def, tough)
	if afterArmor <= 0 {
		return 0
	}
	effective := afterArmor * session.ResistanceDamageMultiplier(cause)
	if effective <= 0 {
		return 0
	}
	died := s.DamagePlayerWithEffects(session, afterArmor, cause)
	s.RecordDamageExhaustion(session)
	s.SyncHealthObjectives(session)
	s.EmitVibration(VibrationEvent{
		Dimension:      snap.Dimension,
		Type:           GameEventEntityDamage,
		X:              snap.X,
		Y:              snap.Y,
		Z:              snap.Z,
		Player:         session,
		SourceEntityID: snap.EntityID,
	})
	if died {
		s.IncrementCriteriaObjectives(session.Profile.Name, "deathCount", 1)
		s.EmitVibration(VibrationEvent{
			Dimension:      snap.Dimension,
			Type:           GameEventEntityDie,
			X:              snap.X,
			Y:              snap.Y,
			Z:              snap.Z,
			Player:         session,
			SourceEntityID: snap.EntityID,
		})
	}
	return effective
}

func (s *Server) playerByEntityID(entityID int32) *PlayerSession {
	if s == nil || entityID == 0 {
		return nil
	}
	for _, p := range s.onlinePlayersSnapshot() {
		if p != nil && p.EntityID == entityID {
			return p
		}
	}
	return nil
}

// AttackPlayerFromMob applies a melee attack from a mob onto target, scaling
// damage by world difficulty, reducing it by target's armor and status effects,
// applying knockback velocity, broadcasting hurt sound, and firing
// TriggerKilledByEntity if the player dies.
func (s *Server) AttackPlayerFromMob(mobID int32, mobType string, mobX, mobZ float64, target *PlayerSession, baseDamage float32) float32 {
	if s == nil || target == nil || target.IsDead() {
		return 0
	}
	scaled := ScaleDamageByDifficulty(baseDamage, s.Difficulty())
	if scaled <= 0 {
		return 0
	}
	if target.IsBlockingWithShield() {
		attackerItem := ""
		if IsAxeWieldingMob(mobType) {
			attackerItem = "minecraft:iron_axe"
		}
		if blocked, _ := s.TryBlockDamageWithShield(target, scaled, mobX, mobZ, true, attackerItem, false, 0); blocked {
			if canonicalResourceName(mobType) == MobTypeRavager && mobID > 0 {
				s.OnRavagerBlockedByShieldFromPlayer2612(mobID, target, nil)
			}
			return 0
		}
	}
	deathsBefore := s.GetPlayerStat(target, StatTypeCustom, StatDeaths)
	dealt := s.DamagePlayerWithArmor(target, scaled, mobAttackCauseName(mobType))
	if dealt <= 0 {
		return 0
	}
	if target.IsDead() || s.GetPlayerStat(target, StatTypeCustom, StatDeaths) > deathsBefore {
		s.TriggerKilledByEntity(target, mobType)
		s.BroadcastDeathMessage(target, mobAttackCauseName(mobType), mobType)
	} else if mobID > 0 {
		s.NotifyOwnerDamagedByMob(target, mobID)
		s.NotifyTrustedPlayerAttacked(target, mobID)
		s.ApplyThornsRetaliation(target, mobID, nil, nil)
	}
	snap := target.Snapshot()
	kbStrength := BaseKnockbackStrength * (1.0 - s.PlayerKnockbackResistance(target))
	vx, vy, vz := ComputeKnockback(mobX, mobZ, 0, snap.X, snap.Z, kbStrength)
	if target.send != nil {
		_ = target.send(protocol.PlaySetEntityMotion, EncodeSetEntityMotionPacket(target.EntityID, vx, vy, vz))
	}
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastChunk(cx, cz, PlaySoundPacketID, EncodeSoundPacket("minecraft:entity.player.hurt", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))
	return dealt
}

// AttackEntity performs a player melee attack against targetEntityID using
// session's held weapon, Strength/Weakness melee bonus, attack cooldown scaling,
// critical hit and sprint-knockback modifiers, hurt animation/sound, and mob
// death with item drops and advancement triggers.
func (s *Server) AttackEntity(session *PlayerSession, targetEntityID int32) (dealtDamage float32, killed bool) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return 0, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return 0, false
	}

	if victim := s.playerByEntityID(targetEntityID); victim != nil {
		if victim == session || !s.CanAttackPlayer(session, victim) {
			return 0, false
		}
		vSnap := victim.Snapshot()
		dx := vSnap.X - snap.X
		dy := vSnap.Y - snap.Y
		dz := vSnap.Z - snap.Z
		if snap.GameMode != GameModeCreative && (dx*dx+dy*dy+dz*dz) > MaxMeleeAttackReach*MaxMeleeAttackReach {
			return 0, false
		}
		heldSlot, heldStack := session.handSlotAndStack(HandMain)
		baseDamage, _ := StackAttackStats(heldStack)
		baseDamage += session.MeleeDamageBonus()
		if heldSlot >= 0 {
			meta := GetSlotItemMeta(session, heldSlot)
			if imp := meta.EnchantmentLevel("minecraft:impaling"); imp > 0 {
				baseDamage += ImpalingDamageBonus(imp, "minecraft:player", s.CanUseRiptide(victim))
			}
		}
		scale := session.CurrentAttackStrengthScale(0.5)
		session.ResetAttackCooldown()
		if baseDamage <= 0 {
			return 0, false
		}
		damage := baseDamage * AttackDamageMultiplier(scale)
		if scale > 0.9 && !snap.OnGround && session.FallDistance() > 0 && !session.IsSprinting() {
			damage *= CriticalHitMultiplier
		}
		s.RecordAttackExhaustion(session)
		if victim.IsBlockingWithShield() {
			if blocked, _ := s.TryBlockDamageWithShield(victim, damage, snap.X, snap.Z, true, heldStack.ResolvedID(), false, 0); blocked {
				return 0, false
			}
		}
		deathsBefore := s.GetPlayerStat(victim, StatTypeCustom, StatDeaths)
		dealt := s.DamagePlayerWithArmorBypassShield(victim, damage, "player")
		if dealt <= 0 {
			return 0, false
		}
		s.ApplyThornsRetaliation(victim, 0, session, nil)
		if victim.IsDead() || s.GetPlayerStat(victim, StatTypeCustom, StatDeaths) > deathsBefore {
			s.IncrementCriteriaObjectives(session.Profile.Name, "playerKillCount", 1)
			s.IncrementCriteriaObjectives(session.Profile.Name, "totalKillCount", 1)
			s.BroadcastDeathMessage(victim, "player", session.Profile.Name)
			return dealt, true
		}
		return dealt, false
	}

	target := s.entities.Get(targetEntityID)
	if target == nil || target.IsItem() {
		return 0, false
	}
	if IsDecorationEntity(target.TypeName) {
		handled, broken := s.AttackDecoration(session, targetEntityID)
		if !handled {
			return 0, false
		}
		return 1.0, broken
	}

	// Enforce vanilla 6-block interaction reach in survival and adventure modes.
	dx := target.X - snap.X
	dy := target.Y - snap.Y
	dz := target.Z - snap.Z
	if snap.GameMode != GameModeCreative && (dx*dx+dy*dy+dz*dz) > MaxMeleeAttackReach*MaxMeleeAttackReach {
		return 0, false
	}

	if target.TypeName == EntityTypeEndCrystal {
		if s.DestroyEndCrystal(targetEntityID, session) {
			return 1.0, true
		}
		return 0, false
	}
	if IsWindChargeEntityType(target.TypeName) {
		yawRad := float64(snap.Yaw) * (math.Pi / 180.0)
		pitchRad := float64(snap.Pitch) * (math.Pi / 180.0)
		cosPitch := math.Cos(pitchRad)
		dirX := -math.Sin(yawRad) * cosPitch
		dirY := -math.Sin(pitchRad)
		dirZ := math.Cos(yawRad) * cosPitch
		if s.DeflectWindCharge(target.ID, dirX, dirY, dirZ, snap.EntityID) {
			return 1.0, false
		}
		return 0, false
	}
	if canonicalResourceName(target.TypeName) == EntityTypeFireball {
		if s.DeflectGhastFireball(target.ID, session) {
			return 1.0, false
		}
		return 0, false
	}
	if canonicalResourceName(target.TypeName) == EntityTypeShulkerBullet {
		if s.DestroyShulkerBullet(target.ID) {
			return 1.0, true
		}
		return 0, false
	}

	heldSlot, heldStack := session.handSlotAndStack(HandMain)
	baseDamage, _ := StackAttackStats(heldStack)
	baseDamage += session.MeleeDamageBonus()
	if heldSlot >= 0 {
		meta := GetSlotItemMeta(session, heldSlot)
		if imp := meta.EnchantmentLevel("minecraft:impaling"); imp > 0 {
			inWaterOrRain := s.IsEntityInWaterOrRainAt(target.EffectiveDimension(), target.X, target.Y, target.Z)
			baseDamage += ImpalingDamageBonus(imp, target.TypeName, inWaterOrRain)
		}
	}
	scale := session.CurrentAttackStrengthScale(0.5)
	session.ResetAttackCooldown()
	if baseDamage <= 0 {
		return 0, false
	}

	damage := baseDamage * AttackDamageMultiplier(scale)

	isStrong := scale > 0.9
	isSprinting := session.IsSprinting()
	isCrit := isStrong && !snap.OnGround && session.FallDistance() > 0 && !isSprinting

	if isCrit {
		damage *= CriticalHitMultiplier
	}

	kbStrength := BaseKnockbackStrength
	if isStrong && isSprinting {
		kbStrength += SprintKnockbackBonus
		session.SetSprinting(false)
	}

	s.RecordAttackExhaustion(session)

	if target.TypeName == MobTypeWither {
		return s.DamageWither(target.ID, damage, session, false)
	}
	if target.TypeName == MobTypeEnderDragon {
		return s.DamageEnderDragon(target.ID, damage, session, false)
	}
	if target.TypeName == MobTypeWarden {
		return s.DamageWarden(target.ID, damage, session)
	}
	if canonicalResourceName(target.TypeName) == MobTypeAllay && s.IsAllayImmuneToAttacker(target.ID, session) {
		return 0, false
	}
	if canonicalResourceName(target.TypeName) == MobTypeArmadillo && s.IsArmadilloRolledUp(target.ID) {
		damage = ReduceArmadilloRolledDamage(damage)
		kbStrength = 0
		if damage <= 0 {
			return 0, false
		}
	}
	if canonicalResourceName(target.TypeName) == MobTypeShulker {
		kbStrength = 0
	}
	if canonicalResourceName(target.TypeName) == MobTypeCreaking {
		if invuln, _ := s.OnCreakingHit(target.ID, session, nil); invuln {
			return 0, false
		}
		if !s.CanCreakingMove(target.ID) {
			kbStrength = 0
		}
	}

	isSweep := isStrong && !isCrit && !isSprinting && snap.OnGround && IsSwordItem(heldStack.ResolvedID())
	var sweepCandidateIDs []int32
	if isSweep {
		targetDim := target.EffectiveDimension()
		for _, ent := range s.entities.All() {
			if ent.ID == target.ID || ent.ID == snap.EntityID || ent.IsItem() || ent.IsExperienceOrb() {
				continue
			}
			if IsDecorationEntity(ent.TypeName) || IsVehicleEntity(ent.TypeName) {
				continue
			}
			if ent.TypeName == EntityTypeArmorStand {
				if as, ok := s.ArmorStandState(ent.ID); ok && as.IsMarker() {
					continue
				}
			}
			if ent.EffectiveDimension() != targetDim {
				continue
			}
			if math.Abs(ent.X-target.X) <= 1.5 && math.Abs(ent.Z-target.Z) <= 1.5 && math.Abs(ent.Y-target.Y) <= 1.0 {
				ddx := ent.X - snap.X
				ddy := ent.Y - snap.Y
				ddz := ent.Z - snap.Z
				if ddx*ddx+ddy*ddy+ddz*ddz < 9.0 {
					sweepCandidateIDs = append(sweepCandidateIDs, ent.ID)
				}
			}
		}
	}

	killed = s.applyDamageToMobInternal(target, damage, session, kbStrength, isCrit, isStrong, true, false, false)
	if !killed {
		normHit := canonicalResourceName(target.TypeName)
		if normHit == MobTypeGuardian || normHit == MobTypeElderGuardian {
			// Vanilla 26.1.2 Guardian.hurtServer: Thorns triggers ONLY on direct LivingEntity melee hits!
			s.OnGuardianThornsRetaliateWithCause(target.ID, session, "player", true)
		}
	}

	if isSweep {
		var sweepLevel int32
		if heldSlot >= 0 {
			sweepLevel = int32(GetSlotItemMeta(session, heldSlot).EnchantmentLevel(EnchantSweepingEdge))
		}
		sweepDamage := float32(1.0) + SweepingDamageRatio(sweepLevel)*baseDamage
		yawRad := float64(snap.Yaw) * (math.Pi / 180.0)
		px := snap.X - math.Sin(yawRad)
		py := snap.Y + 0.9
		pz := snap.Z + math.Cos(yawRad)
		chunkPos := target.ChunkPos()
		s.BroadcastDimensionChunk(target.EffectiveDimension(), chunkPos.X, chunkPos.Z, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:entity.player.attack.sweep", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))
		s.BroadcastDimensionChunk(target.EffectiveDimension(), chunkPos.X, chunkPos.Z, PlayLevelParticlesCB,
			EncodeGenericParticlePacket("minecraft:sweep_attack", px, py, pz, 0, 0, 0, 0, 0, false))
		for _, sweepID := range sweepCandidateIDs {
			sweepEnt := s.entities.Get(sweepID)
			if sweepEnt == nil {
				continue
			}
			sweepKilled := s.applyDamageToMob(sweepEnt, sweepDamage, session, BaseKnockbackStrength, false, false)
			s.RecordPlayerDamageDealt(session, sweepDamage)
			if sweepKilled {
				s.RecordEntityKilled(session, sweepEnt.TypeName)
				s.TriggerEntityKilled(session, sweepEnt.TypeName)
				if s.DoMobLoot() {
					if xp := mobKillXPPoints(sweepEnt.TypeName); xp > 0 {
						s.SpawnExperienceOrbsInDimension(sweepEnt.EffectiveDimension(), sweepEnt.X, sweepEnt.Y+0.25, sweepEnt.Z, xp)
					}
				}
			}
		}
	}

	return damage, killed
}

func (s *Server) applyDamageToMob(
	target *world.Entity,
	damage float32,
	attacker *PlayerSession,
	kbStrength float64,
	isCrit bool,
	isStrong bool,
) (killed bool) {
	return s.applyDamageToMobInternal(target, damage, attacker, kbStrength, isCrit, isStrong, false, false, false)
}

func (s *Server) applyDamageToMobBypassWolfArmor(target *world.Entity, damage float32, attacker *PlayerSession) (killed bool) {
	return s.applyDamageToMobInternal(target, damage, attacker, 0, false, false, false, false, true)
}

func (s *Server) applyEnvironmentalPanicDamageToMob(target *world.Entity, damage float32) (killed bool) {
	return s.applyDamageToMobInternal(target, damage, nil, 0, false, false, false, true, true)
}

func (s *Server) applyDamageToMobInternal(
	target *world.Entity,
	damage float32,
	attacker *PlayerSession,
	kbStrength float64,
	isCrit bool,
	isStrong bool,
	alreadyReducedArmadillo bool,
	isEnvironmentalPanic bool,
	bypassWolfArmor bool,
) (killed bool) {
	if target == nil || damage <= 0 {
		return false
	}
	if canonicalResourceName(target.TypeName) == MobTypeWarden {
		_, killed = s.DamageWarden(target.ID, damage, attacker)
		return killed
	}
	if canonicalResourceName(target.TypeName) == MobTypeAllay && s.IsAllayImmuneToAttacker(target.ID, attacker) {
		return false
	}
	wasArmadilloScared := canonicalResourceName(target.TypeName) == MobTypeArmadillo && s.IsArmadilloRolledUp(target.ID)
	if !alreadyReducedArmadillo && wasArmadilloScared {
		damage = ReduceArmadilloRolledDamage(damage)
		kbStrength = 0
		if damage <= 0 {
			if isEnvironmentalPanic {
				s.OnArmadilloEnvironmentalPanicDamage(target.ID)
			}
			return false
		}
	}
	if canonicalResourceName(target.TypeName) == MobTypeBat {
		s.WakeBatOnHurt(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypeBreeze {
		s.OnBreezeDamaged(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypeHorse {
		damage = s.ReduceHorseDamageByArmor(target.ID, damage)
		if damage <= 0 {
			return false
		}
	}
	if canonicalResourceName(target.TypeName) == MobTypeMagmaCube {
		armor := MagmaCubeArmorPoints(s.SlimeSize(target.ID))
		if armor > 0 {
			damage = DamageAfterArmor(damage, float32(armor), 0)
			if damage <= 0 {
				return false
			}
		}
	}
	if canonicalResourceName(target.TypeName) == MobTypeShulker {
		// Vanilla 26.1.2 Shulker: COVERED_ARMOR_MODIFIER (+20.0 ADD_VALUE on Attributes.ARMOR) when Peek == 0!
		if armor := s.ShulkerArmorValue(target.ID); armor > 0 {
			damage = DamageAfterArmor(damage, armor, 0)
			if damage <= 0 {
				return false
			}
		}
		kbStrength = 0
	}
	if canonicalResourceName(target.TypeName) == MobTypeWolf {
		// Vanilla 26.1.2 `Wolf.hurtServer`: cancels water shake and clears `orderedToSit` BEFORE `actuallyHurt` / `wolf_armor` absorption!
		s.CancelWolfShake(target.ID)
		if s.IsMobSitting(target.ID) {
			s.SetMobSitting(target.ID, false)
		}
		if s.HasWolfArmor(target.ID) {
			if absorbed, _, _ := s.AbsorbWolfDamageWithArmor(target.ID, damage, bypassWolfArmor); absorbed {
				if attacker != nil {
					s.ProvokeWildWolf(target.ID, attacker)
					s.NotifyOwnerAttackedTarget(attacker, target.ID)
				}
				return false
			}
		}
	}

	var (
		attackerID  int32
		attackerX   = target.X
		attackerY   = target.Y
		attackerZ   = target.Z
		attackerYaw float32
	)
	if attacker != nil {
		snap := attacker.Snapshot()
		attackerID = snap.EntityID
		attackerX = snap.X
		attackerY = snap.Y
		attackerZ = snap.Z
		attackerYaw = snap.Yaw
	}

	if kbRes := ResolveMobKnockbackResistance2612(s, target); kbRes > 0 {
		kbStrength *= 1.0 - kbRes
		if kbStrength < 0 {
			kbStrength = 0
		}
	}
	vx, vy, vz := ComputeKnockback(attackerX, attackerZ, attackerYaw, target.X, target.Z, kbStrength)
	velX := clampVelocityShort(vx)
	velY := clampVelocityShort(vy)
	velZ := clampVelocityShort(vz)

	tr := s.entityTracker()
	tr.mu.Lock()
	if tr.mobStates == nil {
		tr.mobStates = make(map[int32]*mobMemory)
	}
	mem := tr.mobStates[target.ID]
	if mem == nil {
		mem = &mobMemory{seenTick: tr.aiTickID}
		tr.mobStates[target.ID] = mem
	}
	if !mem.healthInit {
		mem.healthInit = true
		if IsEquineOrLlamaMob(target.TypeName) {
			mem.health = s.EquineMaxHealth(target.ID)
		} else if canonicalResourceName(target.TypeName) == MobTypeMagmaCube || canonicalResourceName(target.TypeName) == MobTypeSlime {
			sz := s.SlimeSize(target.ID)
			mem.health = float32(sz * sz)
		} else {
			mem.health = MobMaxHealth(target.TypeName)
		}
	}
	wasBaby := mem.ageTicks < 0
	oldHP := mem.health
	mem.health -= damage
	if mem.health <= 0 {
		mem.health = 0
		killed = true
		delete(tr.mobStates, target.ID)
	}
	newHP := mem.health
	tr.mu.Unlock()

	dim := target.EffectiveDimension()
	chunkPos := target.ChunkPos()
	hurtYaw := yawToward(attackerX-target.X, attackerZ-target.Z)

	// Broadcast player attack sound + hurt animation + damage event.
	attackSound := "minecraft:entity.player.attack.weak"
	if isCrit {
		attackSound = "minecraft:entity.player.attack.crit"
	} else if kbStrength > BaseKnockbackStrength {
		attackSound = "minecraft:entity.player.attack.knockback"
	} else if isStrong {
		attackSound = "minecraft:entity.player.attack.strong"
	}
	s.BroadcastChunk(chunkPos.X, chunkPos.Z, PlaySoundPacketID,
		EncodeSoundPacket(attackSound, SoundSourcePlayers, attackerX, attackerY, attackerZ, 1.0, 1.0, 0))
	s.BroadcastChunk(chunkPos.X, chunkPos.Z, protocol.PlayHurtAnimation,
		EncodeHurtAnimation(target.ID, hurtYaw))
	s.BroadcastChunk(chunkPos.X, chunkPos.Z, protocol.PlayDamageEvent,
		EncodeDamageEventPacket(target.ID, attackerID))
	if isCrit {
		s.BroadcastChunk(chunkPos.X, chunkPos.Z, PlayAnimateCB,
			EncodeAnimatePacket(target.ID, AnimateCriticalHit))
	}

	if !killed {
		s.OnEntityDamagedWithEffects(target.ID, false)
		normTarget := canonicalResourceName(target.TypeName)
		if normTarget == MobTypeArmadillo {
			if isEnvironmentalPanic {
				s.OnArmadilloEnvironmentalPanicDamage(target.ID)
			} else {
				s.OnArmadilloDamagedWithAttacker(target.ID, attackerID)
			}
		} else if normTarget == MobTypeAllay {
			s.OnAllayDamaged(target.ID)
		} else if normTarget == MobTypeBee {
			s.OnBeeDamaged(target.ID)
		} else if normTarget == MobTypeBreeze {
			s.OnBreezeDamaged(target.ID)
		} else if normTarget == MobTypeSniffer {
			s.OnSnifferDamaged(target.ID)
		} else if normTarget == MobTypeCamel {
			s.OnCamelDamaged(target.ID)
		} else if normTarget == MobTypeAxolotl {
			s.OnAxolotlDamagedPreHP(target.ID, oldHP, damage, attacker != nil || attackerID > 0, nil)
		} else if normTarget == MobTypeLlama || normTarget == MobTypeTraderLlama {
			s.OnLlamaDamaged(target.ID, attacker, 0)
		} else if normTarget == MobTypeWanderingTrader {
			s.OnWanderingTraderDamaged(target.ID, attacker, 0)
		} else if normTarget == MobTypePanda {
			s.OnPandaDamaged(target.ID, attacker, 0)
		} else if normTarget == MobTypePiglin || normTarget == MobTypePiglinBrute {
			s.OnPiglinOrBruteDamaged(target.ID, attacker, 0)
		} else if normTarget == MobTypeZombifiedPiglin {
			s.OnZombifiedPiglinDamaged(target.ID, attacker, 0)
		} else if normTarget == MobTypeHoglin || normTarget == MobTypeZoglin {
			s.OnHoglinOrZoglinDamaged(target.ID, attacker, 0)
		} else if normTarget == MobTypeSquid || normTarget == MobTypeGlowSquid {
			s.OnSquidDamaged(target.ID, attacker)
		} else if normTarget == MobTypeGuardian || normTarget == MobTypeElderGuardian {
			// Non-melee/indirect hits still trigger randomStrollGoal (`SwimTimer = 0`), while direct melee Thorns runs in AttackEntity!
			s.OnGuardianThornsRetaliateWithCause(target.ID, attacker, "indirect", false)
		} else if normTarget == MobTypeShulker {
			s.OnShulkerDamaged(target.ID, newHP, DefaultShulkerMaxHealth, attacker, nil)
		} else if normTarget == MobTypeRabbit {
			s.OnRabbitDamaged(target.ID, attacker, 0)
		} else if normTarget == MobTypeSilverfish {
			s.OnSilverfishDamaged(target.ID)
		} else if normTarget == MobTypePhantom {
			s.OnPhantomDamaged(target.ID)
		} else if normTarget == MobTypeEnderman {
			s.OnEndermanDamaged(target.ID, attacker, nil)
		} else if normTarget == MobTypeEndermite {
			s.OnEndermiteDamaged(target.ID, attacker)
		} else if normTarget == MobTypeBlaze {
			s.OnBlazeDamaged(target.ID, attacker)
		} else if normTarget == MobTypeIronGolem {
			s.OnIronGolemDamaged(target.ID, oldHP, newHP, attacker)
		} else if IsZombieFamilyMob(normTarget) && attacker != nil {
			_, _ = s.TrySpawnZombieReinforcement(target.ID, attacker, nil, false)
		}
		s.EmitVibration(VibrationEvent{
			Dimension:      dim,
			Type:           GameEventEntityDamage,
			X:              target.X,
			Y:              target.Y,
			Z:              target.Z,
			Player:         attacker,
			SourceEntityID: target.ID,
		})
		if attacker != nil {
			if normTarget == MobTypeWolf {
				s.ProvokeWildWolf(target.ID, attacker)
			}
			if normTarget == MobTypeBee {
				s.AngerBeesNear(dim, target.X, target.Y, target.Z, BeeSwarmAlertRadius, attacker, nil)
			}
			if normTarget == MobTypeVillager {
				s.OnVillagerHurtByPlayer(target.ID, attacker)
				s.ProvokeVillageIronGolemsNear(dim, target.X, target.Y, target.Z, attacker)
			}
			s.NotifyOwnerAttackedTarget(attacker, target.ID)
		}
		// Apply horizontal knockback step if walkable, and set velocity on entity.
		// Shulker.setDeltaMovement is a no-op in vanilla 26.1.2 (and OnShulkerDamaged may have teleported it!).
		nextX := target.X
		nextY := target.Y
		nextZ := target.Z
		if normTarget == MobTypeShulker {
			if curEnt := s.entities.Get(target.ID); curEnt != nil {
				nextX, nextY, nextZ = curEnt.X, curEnt.Y, curEnt.Z
			}
		} else {
			curFeetY := int(math.Floor(target.Y + 0.01))
			nextX = target.X + vx
			nextZ = target.Z + vz
			if s.chunks != nil {
				if nx, ny, nz, ok := tryApplyHorizontalStep(s.chunks, target.X, curFeetY, target.Z, nextX, nextZ); ok {
					nextX, nextY, nextZ = nx, float64(ny), nz
				} else {
					nextX, nextZ = target.X, target.Z
				}
			}
			s.entities.Update(target.ID, func(e *world.Entity) {
				e.X = nextX
				e.Y = nextY
				e.Z = nextZ
				e.VelocityX = velX
				e.VelocityY = velY
				e.VelocityZ = velZ
			})
			s.BroadcastChunk(chunkPos.X, chunkPos.Z, protocol.PlaySetEntityMotion,
				EncodeSetEntityMotionPacket(target.ID, vx, vy, vz))
		}
		hurtSnd, hurtSrc := mobHurtSound(target.TypeName)
		if wasArmadilloScared {
			hurtSnd = SoundArmadilloHurtReduced
		}
		s.BroadcastChunk(chunkPos.X, chunkPos.Z, PlaySoundPacketID,
			EncodeSoundPacket(hurtSnd, hurtSrc, nextX, nextY, nextZ, 1.0, 1.0, 0))
		return false
	}

	if canonicalResourceName(target.TypeName) == MobTypeFox && s.TryFoxUseTotemOfUndying(target.ID) {
		return false
	}
	// Mob died: broadcast death event + sound, trigger death status effects, notify raid manager, remove entity, and spawn loot drops (adults only).
	deathX, deathY, deathZ := target.X, target.Y, target.Z
	deathSnd, deathSrc := mobDeathSound(target.TypeName)
	s.BroadcastChunk(chunkPos.X, chunkPos.Z, PlaySoundPacketID,
		EncodeSoundPacket(deathSnd, deathSrc, target.X, target.Y, target.Z, 1.0, 1.0, 0))
	s.BroadcastChunk(chunkPos.X, chunkPos.Z, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(target.ID, EntityEventDeath))
	s.OnEntityDiedWithEffects(target.ID)
	if attacker != nil {
		s.OnMobKilledNearAxolotls(target.ID, attacker)
	}
	if canonicalResourceName(target.TypeName) == MobTypeAllay {
		s.DropAllayInventoryOnDeath(target.ID)
	}
	s.OnRaiderKilled(target.ID, attacker)
	_ = s.DismountEntityFromVehicle(target.ID)
	if canonicalResourceName(target.TypeName) == MobTypeBee {
		s.RemoveBeeState(target.ID)
		if attacker != nil {
			s.AngerBeesNear(dim, deathX, deathY, deathZ, BeeSwarmAlertRadius, attacker, nil)
		}
	}
	if canonicalResourceName(target.TypeName) == MobTypeWanderingTrader && attacker != nil {
		s.OnWanderingTraderDamaged(target.ID, attacker, 0)
	}
	if canonicalResourceName(target.TypeName) == MobTypeVillager {
		if attacker != nil {
			s.OnVillagerKilledByPlayer(target.ID, dim, deathX, deathY, deathZ, attacker)
			s.ProvokeVillageIronGolemsNear(dim, deathX, deathY, deathZ, attacker)
		}
		s.ReleaseAllVillagerPOIs(target.ID)
	}
	eqDrops := s.OnEquineOrLlamaKilled(target.ID)
	for _, eqDrop := range eqDrops {
		s.SpawnItemEntityInDimension(dim, deathX, deathY+0.25, deathZ, eqDrop)
	}
	if canonicalResourceName(target.TypeName) == MobTypeFox {
		if fst, ok := s.GetFoxState(target.ID); ok && !fst.HeldItem.IsEmpty() {
			s.SpawnItemEntityInDimension(dim, deathX, deathY+0.25, deathZ, fst.HeldItem)
		}
	}
	if canonicalResourceName(target.TypeName) == MobTypePhantom {
		s.OnPhantomKilled(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypeEnderman {
		if carriedDrop, ok := s.OnEndermanKilled(target.ID); ok && s.DoMobLoot() {
			s.SpawnItemEntityInDimension(dim, deathX, deathY+0.25, deathZ, carriedDrop)
		}
	}
	if canonicalResourceName(target.TypeName) == MobTypeEndermite {
		s.OnEndermiteKilled(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypeBlaze {
		s.OnBlazeKilled(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypeGhast {
		s.OnGhastKilled(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypePiglin || canonicalResourceName(target.TypeName) == MobTypePiglinBrute {
		for _, pDrop := range s.OnPiglinOrBruteKilled(target.ID) {
			if s.DoMobLoot() {
				s.SpawnItemEntityInDimension(dim, deathX, deathY+0.25, deathZ, pDrop)
			}
		}
	}
	if canonicalResourceName(target.TypeName) == MobTypeHoglin || canonicalResourceName(target.TypeName) == MobTypeZoglin {
		s.OnHoglinOrZoglinKilled(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypeGuardian || canonicalResourceName(target.TypeName) == MobTypeElderGuardian {
		s.OnGuardianOrElderKilled(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypeShulker {
		s.OnShulkerKilled(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypeCreaking {
		s.OnCreakingKilled(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypeRabbit {
		s.OnRabbitKilled(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypeBreeze {
		s.OnBreezeKilled(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypeBogged {
		s.OnBoggedKilled(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypeArmadillo {
		s.OnArmadilloKilled(target.ID)
	}
	if canonicalResourceName(target.TypeName) == MobTypeSniffer {
		s.OnSnifferKilled(target.ID)
	}
	_ = s.NotifyTrialSpawnerMobDefeated(dim, 0, 0, 0, target.ID)
	if canonicalResourceName(target.TypeName) == MobTypeStrider {
		for _, sDrop := range s.OnStriderKilled(target.ID) {
			if s.DoMobLoot() {
				s.SpawnItemEntityInDimension(dim, deathX, deathY+0.25, deathZ, sDrop)
			}
		}
	}
	slimeSz := 0
	isSlimeOrMagma := canonicalResourceName(target.TypeName) == MobTypeMagmaCube || canonicalResourceName(target.TypeName) == MobTypeSlime
	if isSlimeOrMagma {
		slimeSz = s.SlimeSize(target.ID)
		gameTime, _ := s.WorldTime()
		splitRng := rand.New(rand.NewSource(int64(target.ID)*1103515245 + gameTime + 12345))
		_, _ = s.SplitSlimeOrMagmaCubeOnDeath(target.ID, splitRng)
	} else {
		s.entities.Remove(target.ID)
		s.BroadcastChunk(chunkPos.X, chunkPos.Z, protocol.PlayRemoveEntities,
			encodeRemoveEntitiesPacket(nil, []int32{target.ID}))
	}

	xpReward := MobXPReward(target.TypeName, wasBaby)
	if xpReward == 0 && !wasBaby {
		xpReward = EndermanOrEndermiteXPReward(target.TypeName)
	}
	if xpReward == 0 && !wasBaby {
		xpReward = NetherHostileXPReward(target.TypeName, slimeSz)
	}
	if xpReward == 0 {
		xpReward = PiglinHoglinStriderXPReward(target.TypeName, wasBaby)
	}
	if xpReward == 0 && !wasBaby {
		xpReward = int(GuardianElderShulkerXPReward(target.TypeName))
	}
	if xpReward == 0 {
		xpReward = HostileBossPolishXPReward(target.TypeName, wasBaby)
	}
	consumed := false
	if xpReward > 0 {
		consumed = s.TriggerSculkCatalystOnMobDeath(dim, target.X, target.Y, target.Z, xpReward, attacker)
	}
	if !consumed && xpReward > 0 && attacker != nil {
		s.SpawnExperienceOrbsInDimension(dim, target.X, target.Y+0.25, target.Z, int32(xpReward))
	}
	s.EmitVibration(VibrationEvent{
		Dimension:      dim,
		Type:           GameEventEntityDie,
		X:              target.X,
		Y:              target.Y,
		Z:              target.Z,
		Player:         attacker,
		SourceEntityID: target.ID,
	})

	if !wasBaby && s.DoMobLoot() {
		var drops []world.ItemStack
		if canonicalResourceName(target.TypeName) == MobTypeWitherSkeleton {
			lootingLvl := 0
			if attacker != nil {
				lootingLvl = EnchantmentLootingLevel(attacker.HeldItemMeta())
			}
			gameTime, _ := s.WorldTime()
			lootRng := rand.New(rand.NewSource(int64(target.ID)*1103515245 + gameTime + rand.Int63n(1<<20)))
			drops = RollWitherSkeletonDeathLootWithPlayer(lootRng, lootingLvl, attacker != nil, false)
		} else {
			drops = MobLootDrops(target.TypeName, nil)
		}
		for _, drop := range drops {
			s.SpawnItemEntityInDimension(dim, deathX, deathY+0.25, deathZ, drop)
		}
	}
	if attacker != nil {
		s.TriggerEntityKilled(attacker, target.TypeName)
		s.IncrementCriteriaObjectives(attacker.Profile.Name, "totalKillCount", 1)
	}
	return true
}

func clampVelocityShort(v float64) int16 {
	scaled := math.Round(v * 8000.0)
	if scaled > math.MaxInt16 {
		return math.MaxInt16
	}
	if scaled < math.MinInt16 {
		return math.MinInt16
	}
	return int16(scaled)
}
