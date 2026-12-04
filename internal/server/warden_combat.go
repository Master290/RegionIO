package server

import (
	"math"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// IsPlayerShieldDisabled reports whether session's shield is currently on
// cooldown after being struck by a Warden melee attack.
func (s *Server) IsPlayerShieldDisabled(session *PlayerSession) bool {
	if s == nil || session == nil {
		return false
	}
	mgr := s.wardenManager()
	mgr.mu.RLock()
	rem := mgr.shieldLocks[session]
	mgr.mu.RUnlock()
	return rem > 0
}

// DisablePlayerShield disables session's active shield blocking and places the
// shield on cooldown for ticks (100 ticks = 5.0s for Warden melee hits).
func (s *Server) DisablePlayerShield(session *PlayerSession, ticks int) {
	if s == nil || session == nil || ticks <= 0 {
		return
	}
	session.SetBlockingWithShield(false)
	mgr := s.wardenManager()
	mgr.mu.Lock()
	if ticks > mgr.shieldLocks[session] {
		mgr.shieldLocks[session] = ticks
	}
	mgr.mu.Unlock()

	snap := session.Snapshot()
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:item.shield.break", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 0.9, 0))
}

// WardenMeleeBaseDamageForDifficulty returns the vanilla 26.1.2 Warden melee
// damage for the given world difficulty (16 Easy, 30 Normal, 45 Hard).
func WardenMeleeBaseDamageForDifficulty(diff Difficulty) float32 {
	switch diff {
	case DifficultyPeaceful:
		return 0
	case DifficultyEasy:
		return WardenAttackDamageEasy
	case DifficultyHard:
		return WardenAttackDamageHard
	default:
		return WardenAttackDamageNormal
	}
}

// AttackFromWarden executes a Warden melee strike against a player or mob,
// disabling the player's shield for 100 ticks (5s) if blocking, dealing
// difficulty-scaled melee damage (16/30/45), applying strong knockback (1.5),
// and broadcasting minecraft:entity.warden.attack_impact.
func (s *Server) AttackFromWarden(wardenID int32, targetEntityID int32) float32 {
	if s == nil || wardenID == 0 || targetEntityID == 0 {
		return 0
	}
	mgr := s.wardenManager()
	mgr.mu.Lock()
	st, ok := mgr.wardens[wardenID]
	if !ok || st == nil || st.Health <= 0 {
		mgr.mu.Unlock()
		return 0
	}
	if st.SonicBoomCooldown < WardenSonicBoomCooldownTicks {
		st.SonicBoomCooldown = WardenSonicBoomCooldownTicks
	}
	st.ChasingNoMeleeTicks = 0
	snap := st.Clone()
	mgr.mu.Unlock()

	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)

	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlayAnimateCB,
		EncodeAnimatePacket(wardenID, AnimateSwingMainHand))
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundWardenAttackImpact, SoundSourceHostile, snap.X, snap.Y, snap.Z, 2.0, 1.0, 0))

	if player := s.playerByEntityID(targetEntityID); player != nil {
		if player.IsBlockingWithShield() {
			s.DisablePlayerShield(player, WardenShieldDisableTicks)
		}
		rawDmg := WardenMeleeBaseDamageForDifficulty(s.Difficulty())
		if rawDmg <= 0 {
			return 0
		}
		dealt := s.DamagePlayerWithArmor(player, rawDmg, "warden")
		if dealt > 0 {
			pSnap := player.Snapshot()
			if player.IsDead() {
				s.TriggerKilledByEntity(player, MobTypeWarden)
				s.BroadcastDeathMessage(player, "warden", MobTypeWarden)
			} else {
				kbScale := 1.0 - ResolvePlayerKnockbackResistance2612(player)
				vx, vy, vz := ComputeKnockback(snap.X, snap.Z, snap.Yaw, pSnap.X, pSnap.Z, WardenAttackKnockback*kbScale)
				if player.send != nil {
					_ = player.send(protocol.PlaySetEntityMotion, EncodeSetEntityMotionPacket(player.EntityID, vx, vy, vz))
				}
			}
		}
		return dealt
	}

	if s.entities != nil {
		if targetEnt := s.entities.Get(targetEntityID); targetEnt != nil {
			rawDmg := WardenMeleeBaseDamageForDifficulty(s.Difficulty())
			s.applyDamageToMob(targetEnt, rawDmg, nil, WardenAttackKnockback, false, true)
			return rawDmg
		}
	}
	return 0
}

// ComputeWardenSonicBoomBeamPoints computes the 1-block-spaced 3D particle
// coordinates along the Warden's Sonic Boom beam from the Warden's chest
// (wx, wy+1.6, wz) toward the target's eye/body (tx, ty+1.0, tz), matching
// vanilla SonicBoom.tick (steps 1..floor(dist)+7 along the normalized ray).
func ComputeWardenSonicBoomBeamPoints(wx, wy, wz, tx, ty, tz float64) [][3]float64 {
	startX, startY, startZ := wx, wy+1.6, wz
	endX, endY, endZ := tx, ty+1.0, tz
	dx := endX - startX
	dy := endY - startY
	dz := endZ - startZ
	dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
	if dist < 1e-4 {
		return [][3]float64{{startX, startY, startZ}}
	}
	ux, uy, uz := dx/dist, dy/dist, dz/dist
	steps := int(math.Floor(dist)) + 7
	out := make([][3]float64, 0, steps)
	for i := 1; i <= steps; i++ {
		f := float64(i)
		out = append(out, [3]float64{
			startX + ux*f,
			startY + uy*f,
			startZ + uz*f,
		})
	}
	return out
}

// FireWardenSonicBoom fires the Warden's ranged sonic boom beam at targetEntityID.
// Sonic Boom travels through solid walls, cannot be blocked by shields, bypasses
// armor reduction (dealing 10.0 sonic/magic damage scaled by difficulty), and
// applies strong horizontal (2.5) and vertical (0.5) knockback.
func (s *Server) FireWardenSonicBoom(wardenID int32, targetEntityID int32) float32 {
	if s == nil || wardenID == 0 || targetEntityID == 0 {
		return 0
	}
	st, ok := s.GetWardenState(wardenID)
	if !ok || st.Health <= 0 {
		return 0
	}
	cx := int32(int64(math.Floor(st.X)) >> 4)
	cz := int32(int64(math.Floor(st.Z)) >> 4)

	s.BroadcastDimensionChunk(st.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundWardenSonicBoom, SoundSourceHostile, st.X, st.Y+1.6, st.Z, 3.0, 1.0, 0))

	if player := s.playerByEntityID(targetEntityID); player != nil {
		if player.IsDead() {
			return 0
		}
		pSnap := player.Snapshot()
		if pSnap.GameMode == GameModeCreative || pSnap.GameMode == GameModeSpectator {
			return 0
		}
		dx := pSnap.X - st.X
		dy := math.Abs(pSnap.Y - st.Y)
		dz := pSnap.Z - st.Z
		if math.Hypot(dx, dz) > WardenSonicBoomHorizRange || dy > WardenSonicBoomVertRange {
			return 0
		}

		// Sonic boom bypasses armor, enchantments, and shield, reduced only by Resistance,
		// and deals 0.0 exhaustion (`data/minecraft/damage_type/sonic_boom.json`).
		dmg := ScaleDamageByDifficulty(WardenSonicBoomDamage, s.Difficulty())
		if dmg <= 0 {
			return 0
		}
		effective := dmg * player.ResistanceDamageMultiplier("sonic_boom")
		s.DamagePlayerWithEffects(player, dmg, "sonic_boom")
		s.SyncHealthObjectives(player)

		s.EmitVibration(VibrationEvent{
			Dimension:      pSnap.Dimension,
			Type:           GameEventEntityDamage,
			X:              pSnap.X,
			Y:              pSnap.Y,
			Z:              pSnap.Z,
			Player:         player,
			SourceEntityID: pSnap.EntityID,
		})

		if player.IsDead() {
			s.IncrementCriteriaObjectives(player.Profile.Name, "deathCount", 1)
			s.TriggerKilledByEntity(player, MobTypeWarden)
			s.BroadcastDeathMessage(player, "sonic_boom", MobTypeWarden)
		} else {
			kbRes := ResolvePlayerKnockbackResistance2612(player)
			vx, vy, vz := ComputeWardenSonicBoomPush2612(st.X, st.Y, st.Z, pSnap.X, pSnap.Y+1.62, pSnap.Z, kbRes)
			if player.send != nil && (vx != 0 || vy != 0 || vz != 0) {
				_ = player.send(protocol.PlaySetEntityMotion, EncodeSetEntityMotionPacket(player.EntityID, vx, vy, vz))
			}
		}
		return effective
	}

	if s.entities != nil {
		if targetEnt := s.entities.Get(targetEntityID); targetEnt != nil {
			dx := targetEnt.X - st.X
			dy := math.Abs(targetEnt.Y - st.Y)
			dz := targetEnt.Z - st.Z
			if math.Hypot(dx, dz) > WardenSonicBoomHorizRange || dy > WardenSonicBoomVertRange {
				return 0
			}
			mobDmg := WardenSonicBoomDamage
			if canonicalResourceName(targetEnt.TypeName) == MobTypeWitch {
				mobDmg = ComputeWitchDamageAfterMagicAbsorb2612(targetEnt.ID, wardenID, "sonic_boom", mobDmg)
			}
			kbRes := ResolveMobKnockbackResistance2612(s, targetEnt)
			killed := s.applyDamageToMob(targetEnt, mobDmg, nil, 0, false, true)
			if !killed && kbRes < 1.0 {
				vx, vy, vz := ComputeWardenSonicBoomPush2612(st.X, st.Y, st.Z, targetEnt.X, targetEnt.Y+1.0, targetEnt.Z, kbRes)
				velX := clampVelocityShort(vx)
				velY := clampVelocityShort(vy)
				velZ := clampVelocityShort(vz)
				s.entities.Update(targetEnt.ID, func(e *world.Entity) {
					e.VelocityX = velX
					e.VelocityY = velY
					e.VelocityZ = velZ
				})
				cp := targetEnt.ChunkPos()
				s.BroadcastDimensionChunk(st.Dimension, cp.X, cp.Z, protocol.PlaySetEntityMotion,
					EncodeSetEntityMotionPacket(targetEnt.ID, vx, vy, vz))
			}
			return mobDmg
		}
	}
	return 0
}

// DamageWarden applies damage to an active Warden, enforcing 100% knockback
// resistance, adding +100 anger toward the attacker, interrupting digging if
// provoked, and dropping 1x minecraft:sculk_catalyst + 5 XP on death (unless
// absorbed by a nearby sculk_catalyst).
func (s *Server) DamageWarden(entityID int32, damage float32, attacker *PlayerSession) (dealt float32, killed bool) {
	if s == nil || s.entities == nil || damage <= 0 {
		return 0, false
	}
	mgr := s.wardenManager()
	mgr.mu.Lock()
	st, ok := mgr.wardens[entityID]
	if !ok || st == nil {
		mgr.mu.Unlock()
		return 0, false
	}
	// Vanilla 26.1.2 `Warden.isInvulnerableTo`: completely invulnerable to non-bypass
	// damage while `isDiggingOrEmerging()` (`Pose.EMERGING` or `Pose.DIGGING`).
	if st.Phase == WardenPhaseEmerging || st.Phase == WardenPhaseDigging ||
		st.Pose == PoseEmerging || st.Pose == PoseDigging {
		mgr.mu.Unlock()
		return 0, false
	}

	st.Health -= damage
	st.TicksWithoutAnger = 0
	var poseChanged bool
	if st.Health <= 0 {
		st.Health = 0
		killed = true
		delete(mgr.wardens, entityID)
	}
	snap := st.Clone()
	mgr.mu.Unlock()

	tr := s.entityTracker()
	tr.mu.Lock()
	if killed {
		delete(tr.mobStates, entityID)
	} else {
		mem := tr.mobStateFor(entityID, tr.aiTickID)
		mem.healthInit = true
		mem.health = snap.Health
		mem.lastHealth = snap.Health
	}
	tr.mu.Unlock()

	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	var (
		attackerID int32
		attackerX  = snap.X
		attackerY  = snap.Y
		attackerZ  = snap.Z
		hurtYaw    float32
	)
	if attacker != nil {
		aSnap := attacker.Snapshot()
		attackerID = aSnap.EntityID
		attackerX = aSnap.X
		attackerY = aSnap.Y
		attackerZ = aSnap.Z
		hurtYaw = yawToward(attackerX-snap.X, attackerZ-snap.Z)
	}

	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, protocol.PlayHurtAnimation,
		EncodeHurtAnimation(entityID, hurtYaw))
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, protocol.PlayDamageEvent,
		EncodeDamageEventPacket(entityID, attackerID))

	if !killed {
		s.OnEntityDamagedWithEffects(entityID, false)
		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundWardenHurt, SoundSourceHostile, snap.X, snap.Y, snap.Z, 2.0, 1.0, 0))
		if poseChanged {
			s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySetEntityDataCB,
				EncodeWardenEntityDataPacket(entityID, snap.Pose, snap.ClientAngerLevel))
		}
		if attacker != nil && attackerID != 0 {
			s.AddWardenAnger(entityID, attackerID, attacker, attackerX, attackerY, attackerZ, WardenHurtAngerBoost, true)
			s.NotifyOwnerAttackedTarget(attacker, entityID)
		}
		return damage, false
	}

	// Warden died: broadcast death sound + event, trigger sculk catalyst / XP orbs, and drop 1x sculk_catalyst.
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundWardenDeath, SoundSourceHostile, snap.X, snap.Y, snap.Z, 3.0, 1.0, 0))
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(entityID, EntityEventDeath))
	s.OnEntityDiedWithEffects(entityID)
	s.entities.Remove(entityID)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{entityID}))

	consumed := s.TriggerSculkCatalystOnMobDeath(snap.Dimension, snap.X, snap.Y, snap.Z, int(WardenDeathXP), attacker)
	if !consumed {
		s.SpawnExperienceOrbsInDimension(snap.Dimension, snap.X, snap.Y+0.5, snap.Z, WardenDeathXP)
	}

	catalystDrop := world.NewNamedItemStack(SculkCatalystItemID, 1)
	if !catalystDrop.IsEmpty() {
		s.SpawnItemEntityInDimension(snap.Dimension, snap.X, snap.Y+0.25, snap.Z, catalystDrop)
	}

	if attacker != nil {
		s.TriggerEntityKilled(attacker, MobTypeWarden)
		s.IncrementCriteriaObjectives(attacker.Profile.Name, "totalKillCount", 1)
	}
	return damage, true
}

// DamageWardenFromEntity applies damage to an active Warden from a non-player
// entity (such as an Iron Golem or projectile), adding +100 anger
// (WardenHurtAngerBoost) toward attackerEntityID and triggering PoseRoaring if
// the attacker crosses the Angry (>= 80) threshold.
func (s *Server) DamageWardenFromEntity(entityID int32, damage float32, attackerEntityID int32) (dealt float32, killed bool) {
	if s == nil || s.entities == nil || damage <= 0 {
		return 0, false
	}
	if attackerPlayer := s.playerByEntityID(attackerEntityID); attackerPlayer != nil {
		return s.DamageWarden(entityID, damage, attackerPlayer)
	}
	dealt, killed = s.DamageWarden(entityID, damage, nil)
	if dealt > 0 && !killed && attackerEntityID != 0 && attackerEntityID != entityID {
		var ax, ay, az float64
		if ent := s.entities.Get(attackerEntityID); ent != nil {
			ax, ay, az = ent.X, ent.Y, ent.Z
		}
		s.AddWardenAnger(entityID, attackerEntityID, nil, ax, ay, az, WardenHurtAngerBoost, true)
	}
	return dealt, killed
}
