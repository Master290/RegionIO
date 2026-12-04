package server

import (
	"errors"
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ============================================================================
// 5. GUARDIAN (minecraft:guardian) & ELDER GUARDIAN (minecraft:elder_guardian)
// ============================================================================

// SpawnGuardian spawns a `minecraft:guardian` (`30.0 HP`) at `(x, y, z)` in `dimension`.
func (s *Server) SpawnGuardian(dimension string, x, y, z float64) (int32, error) {
	return s.spawnGuardianInternal(dimension, x, y, z, false)
}

// SpawnElderGuardian spawns a `minecraft:elder_guardian` (`80.0 HP`) at `(x, y, z)` in `dimension`.
func (s *Server) SpawnElderGuardian(dimension string, x, y, z float64) (int32, error) {
	return s.spawnGuardianInternal(dimension, x, y, z, true)
}

func (s *Server) spawnGuardianInternal(dimension string, x, y, z float64, elder bool) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeName := MobTypeGuardian
	maxHP := DefaultGuardianMaxHealth
	if elder {
		typeName = MobTypeElderGuardian
		maxHP = DefaultElderGuardianMaxHealth
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    ResolveEntityTypeID(typeName),
		TypeName:  typeName,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  false,
	})
	s.SetMobHealth(id, maxHP)

	mgr := s.aquaticManager()
	mgr.mu.Lock()
	mgr.guardians[id] = &GuardianBehaviorState{
		EntityID:            id,
		IsElder:             elder,
		Moving:              false, // Stationary by default -> spikes extended!
		PersistenceRequired: elder, // `ElderGuardian.<init>` calls `setPersistenceRequired()`
	}
	mgr.mu.Unlock()

	ent := s.entities.Get(id)
	if ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeGuardianDataPacket(id, false, 0))
	}
	return id, nil
}

// GetGuardianState returns a snapshot of the GuardianBehaviorState for entityID.
func (s *Server) GetGuardianState(entityID int32) (GuardianBehaviorState, bool) {
	if s == nil {
		return GuardianBehaviorState{}, false
	}
	mgr := s.aquaticManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	st, ok := mgr.guardians[entityID]
	if !ok || st == nil {
		return GuardianBehaviorState{}, false
	}
	return *st, true
}

// SetGuardianMoving updates whether a guardian is swimming (`Moving = true` ->
// spikes retracted) or stationary (`Moving = false` -> spikes extended for
// Thorns retaliation) and broadcasts `EncodeGuardianDataPacket`.
func (s *Server) SetGuardianMoving(entityID int32, moving bool) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return false
	}
	mgr := s.aquaticManager()
	mgr.mu.Lock()
	st := mgr.guardians[entityID]
	if st == nil {
		mgr.mu.Unlock()
		return false
	}
	prev := st.Moving
	st.Moving = moving
	targetID := st.AttackTargetID
	mgr.mu.Unlock()

	if prev != moving {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeGuardianDataPacket(entityID, moving, targetID))
	}
	return true
}

// OnGuardianThornsRetaliate applies `2.0 HP` spike retaliation damage to a direct
// LivingEntity melee attacker when a `minecraft:guardian` or `minecraft:elder_guardian`
// is hit while its spikes are extended (`!Moving`).
func (s *Server) OnGuardianThornsRetaliate(entityID int32, attacker *PlayerSession) (retaliated bool, dealt float32) {
	return s.OnGuardianThornsRetaliateWithCause(entityID, attacker, "player", true)
}

// OnGuardianThornsRetaliateWithCause implements `Guardian.hurtServer` from `26.1.2.jar`:
// retaliates for `2.0F` Thorns damage ONLY when `!isMoving()`, `!source.is(AVOIDS_GUARDIAN_THORNS)`,
// `!source.is(THORNS)`, and `source.getDirectEntity() instanceof LivingEntity`, then triggers `randomStrollGoal`.
func (s *Server) OnGuardianThornsRetaliateWithCause(
	entityID int32,
	attacker *PlayerSession,
	damageCause string,
	directEntityIsLiving bool,
) (retaliated bool, dealt float32) {
	if s == nil {
		return false, 0
	}
	mgr := s.aquaticManager()
	mgr.mu.Lock()
	st := mgr.guardians[entityID]
	spikesExtended := st != nil && !st.Moving
	if st != nil {
		// `Guardian.hurtServer`: `if (this.randomStrollGoal != null) this.randomStrollGoal.trigger();`
		st.SwimTimer = 0
	}
	mgr.mu.Unlock()
	if !spikesExtended || attacker == nil || attacker.IsDead() {
		return false, 0
	}
	if AvoidsGuardianThorns2612(damageCause, directEntityIsLiving) {
		return false, 0
	}
	dealt = s.DamagePlayerWithArmor(attacker, GuardianThornsDamage, "thorns")
	return dealt > 0, dealt
}

// ApplyElderGuardianMiningFatigueAura implements `ElderGuardian.customServerAiStep` +
// `MobEffectUtil.addEffectToPlayersAround` from `server-26.1.2.jar`:
// checks all Survival/Adventure players within `50.0` blocks of Elder Guardian `entityID`
// and applies `Mining Fatigue III` (`Amplifier = 2`, `Duration = 6000` ticks = 5 minutes) +
// `ClientboundGameEventPacket(GUARDIAN_ELDER_EFFECT = 10, isSilent ? 0.0F : 1.0F)` to any player
// who does not have `MINING_FATIGUE`, has `amplifier < 2`, or `endsWithin(1199)` (`duration < 1200`).
func (s *Server) ApplyElderGuardianMiningFatigueAura(entityID int32) (affectedPlayers int) {
	if s == nil || s.entities == nil || s.Difficulty() == DifficultyPeaceful {
		return 0
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeElderGuardian {
		return 0
	}
	mgr := s.aquaticManager()
	mgr.mu.RLock()
	st := mgr.guardians[entityID]
	silent := st != nil && st.Silent
	mgr.mu.RUnlock()

	dim := ent.EffectiveDimension()
	maxDistSq := ElderGuardianFatigueRadius * ElderGuardianFatigueRadius
	gameEvPkt := EncodeGuardianElderEffectGameEvent(silent)

	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		snap := p.Snapshot()
		if world.NormalizeDimension(snap.Dimension) != dim {
			continue
		}
		if snap.GameMode != GameModeSurvival && snap.GameMode != GameModeAdventure {
			continue
		}
		dx := snap.X - ent.X
		dy := snap.Y - ent.Y
		dz := snap.Z - ent.Z
		if dx*dx+dy*dy+dz*dz >= maxDistSq {
			continue
		}
		// `MobEffectUtil.addEffectToPlayersAround`: skip only when `amplifier >= 2 && !endsWithin(1200 - 1)` (`duration >= 1200`).
		if inst, has := p.PlayerEffect(EffectMiningFatigue); has && inst.Amplifier >= ElderGuardianFatigueAmplifier && inst.Duration >= 1200 {
			continue
		}
		s.ApplyPlayerEffect(p, NewStatusEffectInstance(EffectMiningFatigue, ElderGuardianFatigueDurationTicks, ElderGuardianFatigueAmplifier))
		if p.send != nil {
			_ = p.send(protocol.PlayGameEvent, gameEvPkt)
		}
		if !silent {
			cx := int32(int(math.Floor(snap.X)) >> 4)
			cz := int32(int(math.Floor(snap.Z)) >> 4)
			s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundElderGuardianCurse, SoundSourceHostile, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))
		}
		affectedPlayers++
	}
	return affectedPlayers
}

func (s *Server) tickGuardians(rng *rand.Rand) {
	mgr := s.aquaticManager()
	mgr.mu.RLock()
	if len(mgr.guardians) == 0 {
		mgr.mu.RUnlock()
		return
	}
	ids := make([]int32, 0, len(mgr.guardians))
	for id := range mgr.guardians {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	peaceful := s.Difficulty() == DifficultyPeaceful
	for _, id := range ids {
		ent := s.entities.Get(id)
		if ent == nil {
			mgr.mu.Lock()
			delete(mgr.guardians, id)
			mgr.mu.Unlock()
			continue
		}
		if peaceful && canonicalResourceName(ent.TypeName) == MobTypeGuardian {
			continue
		}
		dim := ent.EffectiveDimension()
		cache := s.DimensionChunks(dim)

		mgr.mu.Lock()
		st := mgr.guardians[id]
		if st == nil {
			mgr.mu.Unlock()
			continue
		}
		st.TickCount++
		isElder := st.IsElder
		if isElder {
			// `ElderGuardian.customServerAiStep`: `if (!this.hasHome()) this.setHomeTo(this.blockPosition(), 16);`
			if !st.HasHome {
				st.HasHome = true
				st.HomeX = math.Floor(ent.X) + 0.5
				st.HomeY = math.Floor(ent.Y)
				st.HomeZ = math.Floor(ent.Z) + 0.5
				st.HomeRadius = ElderGuardianHomeRadius
			}
			if st.FatigueCooldown <= 0 {
				st.FatigueCooldown = ElderGuardianFatigueIntervalTicks - 1
				mgr.mu.Unlock()
				s.ApplyElderGuardianMiningFatigueAura(id)
				mgr.mu.Lock()
				st = mgr.guardians[id]
				if st == nil {
					mgr.mu.Unlock()
					continue
				}
			} else {
				st.FatigueCooldown--
			}
		}
		curGoalTargetID := st.GoalTargetID
		goalWasActive := st.AttackGoalActive
		mgr.mu.Unlock()

		if peaceful {
			continue
		}

		eyeOffset := GuardianEyeHeight2612
		reqTicks := GuardianLaserChargeTicks
		swimSpeed := GuardianSwimSpeed
		strollInterval := 80
		if isElder {
			eyeOffset = ElderGuardianEyeHeight2612
			reqTicks = ElderGuardianLaserChargeTicks
			swimSpeed = ElderGuardianSwimSpeed
			strollInterval = 400
		}
		eyeY := ent.Y + eyeOffset
		maxDistSq := GuardianLaserRange * GuardianLaserRange // 16.0^2 = 256.0

		var (
			bestPlayer   *PlayerSession
			bestSquid    *world.Entity
			targetDistSq float64
			targetHasLOS bool
		)

		// 1. Check if existing locked `GoalTargetID` is still valid (`GuardianAttackGoal.canContinueToUse`).
		if goalWasActive && curGoalTargetID != 0 {
			for _, p := range s.onlinePlayersSnapshot() {
				if p == nil || p.IsDead() || p.EntityID != curGoalTargetID {
					continue
				}
				snap := p.Snapshot()
				if world.NormalizeDimension(snap.Dimension) != dim ||
					snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator {
					break
				}
				dx, dy, dz := snap.X-ent.X, snap.Y-ent.Y, snap.Z-ent.Z
				dSq := dx*dx + dy*dy + dz*dz
				if dSq <= maxDistSq && (isElder || dSq > GuardianMinAttackDistSq) {
					bestPlayer = p
					targetDistSq = dSq
					targetHasLOS = HasGuardianLaserLineOfSight(cache, ent.X, eyeY, ent.Z, snap.X, snap.Y+0.9, snap.Z)
				}
				break
			}
			if bestPlayer == nil {
				if other := s.entities.Get(curGoalTargetID); other != nil && other.EffectiveDimension() == dim && s.MobHealth(other.ID) > 0 {
					onorm := canonicalResourceName(other.TypeName)
					if (onorm == MobTypeSquid || onorm == MobTypeGlowSquid || onorm == MobTypeAxolotl) &&
						!(onorm == MobTypeAxolotl && s.IsAxolotlPlayingDead(other.ID)) {
						dx, dy, dz := other.X-ent.X, other.Y-ent.Y, other.Z-ent.Z
						dSq := dx*dx + dy*dy + dz*dz
						if dSq <= maxDistSq && (isElder || dSq > GuardianMinAttackDistSq) {
							cpCopy := *other
							bestSquid = &cpCopy
							targetDistSq = dSq
							targetHasLOS = HasGuardianLaserLineOfSight(cache, ent.X, eyeY, ent.Z, other.X, other.Y+0.4, other.Z)
						}
					}
				}
			}
		}

		// 2. Otherwise run `NearestAttackableTargetGoal` + `GuardianAttackSelector` (`mustSee=true`, `distSqr > 9.0D`, `<= 256.0D`).
		if bestPlayer == nil && bestSquid == nil {
			bestDistSq := maxDistSq
			for _, p := range s.onlinePlayersSnapshot() {
				if p == nil || p.IsDead() {
					continue
				}
				snap := p.Snapshot()
				if world.NormalizeDimension(snap.Dimension) != dim ||
					snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator {
					continue
				}
				dx, dy, dz := snap.X-ent.X, snap.Y-ent.Y, snap.Z-ent.Z
				dSq := dx*dx + dy*dy + dz*dz
				if dSq > GuardianMinAttackDistSq && dSq <= bestDistSq &&
					HasGuardianLaserLineOfSight(cache, ent.X, eyeY, ent.Z, snap.X, snap.Y+0.9, snap.Z) {
					bestDistSq = dSq
					bestPlayer = p
					targetDistSq = dSq
					targetHasLOS = true
				}
			}
			if bestPlayer == nil {
				allEnts := s.entities.AppendAll(nil)
				for i := range allEnts {
					other := &allEnts[i]
					if other.EffectiveDimension() != dim || s.MobHealth(other.ID) <= 0 {
						continue
					}
					onorm := canonicalResourceName(other.TypeName)
					if onorm != MobTypeSquid && onorm != MobTypeGlowSquid && onorm != MobTypeAxolotl {
						continue
					}
					if onorm == MobTypeAxolotl && s.IsAxolotlPlayingDead(other.ID) {
						continue
					}
					dx, dy, dz := other.X-ent.X, other.Y-ent.Y, other.Z-ent.Z
					dSq := dx*dx + dy*dy + dz*dz
					if dSq > GuardianMinAttackDistSq && dSq <= bestDistSq &&
						HasGuardianLaserLineOfSight(cache, ent.X, eyeY, ent.Z, other.X, other.Y+0.4, other.Z) {
						bestDistSq = dSq
						bestSquid = other
						targetDistSq = dSq
						targetHasLOS = true
					}
				}
			}
		}
		_ = targetDistSq

		var targetID int32
		var targetX, targetZ float64
		if bestPlayer != nil {
			targetID = bestPlayer.EntityID
			ps := bestPlayer.Snapshot()
			targetX, targetZ = ps.X, ps.Z
		} else if bestSquid != nil {
			targetID = bestSquid.ID
			targetX, targetZ = bestSquid.X, bestSquid.Z
		}

		inWater := s.isEntityInWater(dim, ent.X, ent.Y, ent.Z)

		mgr.mu.Lock()
		st = mgr.guardians[id]
		if st == nil {
			mgr.mu.Unlock()
			continue
		}
		prevTarget := st.AttackTargetID
		prevMoving := st.Moving
		silent := st.Silent
		var (
			fireLaser              bool
			broadcastLock21        bool
			doFlop                 bool
			swimDX, swimDY, swimDZ float64
		)

		if targetID != 0 && targetHasLOS {
			if inWater {
				st.OutOfWaterTicks = 0
			} else {
				st.OutOfWaterTicks++
			}
			st.Moving = false // `getNavigation().stop()` -> `GuardianMoveControl` sets `Moving = false` (spikes extended!)
			if !st.AttackGoalActive || st.GoalTargetID != targetID {
				// `GuardianAttackGoal.start()`: `attackTime = -10`, `DATA_ID_ATTACK_TARGET` remains 0 until `attackTime == 0`!
				st.AttackGoalActive = true
				st.GoalTargetID = targetID
				st.AttackTime = GuardianAttackGoalInitialTime
				st.AttackTargetID = 0
			}
			// `GuardianAttackGoal.tick()`: `++this.attackTime`.
			st.AttackTime++
			st.LaserChargeTicks = st.AttackTime - GuardianAttackGoalInitialTime
			if st.AttackTime == 0 {
				st.AttackTargetID = targetID
				broadcastLock21 = !silent
			} else if st.AttackTime >= reqTicks {
				fireLaser = true
				st.AttackGoalActive = false
				st.GoalTargetID = 0
				st.AttackTargetID = 0
				st.AttackTime = 0
				st.LaserChargeTicks = 0
				st.SwimTimer = 0 // `stop()` triggers `randomStrollGoal.trigger()`
			}
		} else {
			// Lost target, lost line-of-sight (`!hasLineOfSight`), or `Guardian` retreated at `distSqr <= 9.0D`!
			wasGoal := st.AttackGoalActive
			st.AttackGoalActive = false
			st.GoalTargetID = 0
			st.AttackTargetID = 0
			st.AttackTime = 0
			st.LaserChargeTicks = 0
			if wasGoal {
				st.SwimTimer = 0 // `GuardianAttackGoal.stop()` -> `randomStrollGoal.trigger()`
			}

			if inWater {
				st.OutOfWaterTicks = 0
				st.Moving = true // Retract spikes while cruising underwater
				if st.SwimTimer <= 0 {
					st.SwimTimer = strollInterval / 2
					if rng != nil {
						st.SwimTimer = 30 + rng.Intn(40)
					}
					// If retreating from a close target (`distSqr <= 9.0`), steer away from nearest player!
					steeredAway := false
					if !isElder {
						for _, p := range s.onlinePlayersSnapshot() {
							if p == nil || p.IsDead() {
								continue
							}
							ps := p.Snapshot()
							if world.NormalizeDimension(ps.Dimension) != dim || ps.GameMode == GameModeCreative || ps.GameMode == GameModeSpectator {
								continue
							}
							adx, adz := ent.X-ps.X, ent.Z-ps.Z
							d2 := adx*adx + (ent.Y-ps.Y)*(ent.Y-ps.Y) + adz*adz
							if d2 <= GuardianMinAttackDistSq {
								hlen := math.Hypot(adx, adz)
								if hlen < 1e-4 {
									adx, adz, hlen = 1, 0, 1
								}
								st.SwimDirX = adx / hlen
								st.SwimDirY = 0
								st.SwimDirZ = adz / hlen
								steeredAway = true
								break
							}
						}
					}
					if !steeredAway && st.HasHome {
						hdx := st.HomeX - ent.X
						hdy := st.HomeY - ent.Y
						hdz := st.HomeZ - ent.Z
						hDist := math.Sqrt(hdx*hdx + hdy*hdy + hdz*hdz)
						rad := st.HomeRadius
						if rad <= 0 {
							rad = ElderGuardianHomeRadius
						}
						if hDist > rad && hDist > 1e-4 {
							st.SwimDirX = hdx / hDist
							st.SwimDirY = hdy / hDist
							st.SwimDirZ = hdz / hDist
							steeredAway = true
						}
					}
					if !steeredAway && (st.SwimDirX == 0 && st.SwimDirY == 0 && st.SwimDirZ == 0) {
						angle := 0.0
						if rng != nil {
							angle = rng.Float64() * 2.0 * math.Pi
						}
						st.SwimDirX = math.Cos(angle)
						st.SwimDirY = 0
						st.SwimDirZ = math.Sin(angle)
					}
				} else {
					st.SwimTimer--
				}
				swimDX, swimDY, swimDZ = st.SwimDirX*swimSpeed, st.SwimDirY*swimSpeed, st.SwimDirZ*swimSpeed
			} else {
				st.OutOfWaterTicks++
				st.Moving = false // Spikes extended while out of water on land
				if ent.OnGround || (st.OutOfWaterTicks == 1 && ent.VelocityY == 0) {
					doFlop = true
				}
			}
		}
		curTarget := st.AttackTargetID
		curMoving := st.Moving
		mgr.mu.Unlock()

		cp := ent.ChunkPos()
		if curTarget != prevTarget || curMoving != prevMoving {
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
				EncodeGuardianDataPacket(id, curMoving, curTarget))
		}
		if broadcastLock21 {
			evW := protocol.NewWriter(5)
			evW.Int32(id)
			evW.Byte(EntityEventGuardianAttackSound)
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent, evW.Bytes())
		}
		if targetID != 0 && targetHasLOS {
			yaw := yawToward(targetX-ent.X, targetZ-ent.Z)
			s.entities.Update(id, func(e *world.Entity) {
				e.Yaw, e.HeadYaw = yaw, yaw
			})
		}
		if fireLaser {
			if !silent {
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
					EncodeSoundPacket(SoundGuardianAttack, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
			}
			if bestPlayer != nil {
				s.ApplyGuardianLaserToPlayer2612(id, ent.TypeName, ent.X, ent.Z, isElder, bestPlayer)
			} else if bestSquid != nil {
				magicRaw, mobRaw := GuardianLaserRawDamages2612(isElder, s.Difficulty())
				total := mobRaw
				if magicRaw > total {
					total = magicRaw
				}
				s.applyDamageToMob(bestSquid, total, nil, 0.3, false, false)
			}
		} else if curMoving && (swimDX != 0 || swimDY != 0 || swimDZ != 0) {
			nx, ny, nz := ent.X+swimDX, ent.Y+swimDY, ent.Z+swimDZ
			if cache == nil || s.isEntityInWater(dim, nx, ny, nz) {
				yaw := yawToward(swimDX, swimDZ)
				s.entities.Update(id, func(e *world.Entity) {
					e.X = nx
					e.Y = ny
					e.Z = nz
					e.Yaw = yaw
					e.HeadYaw = yaw
					e.VelocityX = clampVelocityShort(swimDX)
					e.VelocityY = clampVelocityShort(swimDY)
					e.VelocityZ = clampVelocityShort(swimDZ)
				})
			} else {
				mgr.mu.Lock()
				if gst := mgr.guardians[id]; gst != nil {
					gst.SwimDirX = -gst.SwimDirX
					gst.SwimDirZ = -gst.SwimDirZ
				}
				mgr.mu.Unlock()
			}
		} else if !inWater {
			if doFlop {
				// `Guardian.aiStep()`: `deltaMovement.add((nextFloat()*2 - 1)*0.4F, 0.5D, (nextFloat()*2 - 1)*0.4F)`, `setYRot(nextFloat()*360)`.
				curVX := float64(ent.VelocityX) / 8000.0
				curVY := float64(ent.VelocityY) / 8000.0
				curVZ := float64(ent.VelocityZ) / 8000.0
				rx, rz := 0.0, 0.0
				flopYaw := ent.Yaw
				if rng != nil {
					rx = float64(rng.Float32()*2.0-1.0) * GuardianLandFlopHorizSpread
					rz = float64(rng.Float32()*2.0-1.0) * GuardianLandFlopHorizSpread
					flopYaw = rng.Float32() * 360.0
				}
				newVX := curVX + rx
				newVY := curVY + GuardianLandFlopDeltaY
				newVZ := curVZ + rz
				s.entities.Update(id, func(e *world.Entity) {
					e.VelocityX = clampVelocityShort(newVX)
					e.VelocityY = clampVelocityShort(newVY)
					e.VelocityZ = clampVelocityShort(newVZ)
					e.Yaw = flopYaw
					e.HeadYaw = flopYaw
					e.OnGround = false
				})
				if !silent {
					flopSnd := SoundGuardianFlop
					if isElder {
						flopSnd = SoundElderGuardianFlop
					}
					s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
						EncodeSoundPacket(flopSnd, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
				}
			} else if cache != nil {
				// Airborne on land between flops: step gravity (`0.08`) until landing back `onGround`!
				vy := float64(ent.VelocityY)/8000.0 - 0.08
				vx := float64(ent.VelocityX) / 8000.0 * 0.91
				vz := float64(ent.VelocityZ) / 8000.0 * 0.91
				nextX := ent.X + vx
				nextY := ent.Y + vy
				nextZ := ent.Z + vz
				bx, bz := int(math.Floor(nextX)), int(math.Floor(nextZ))
				belowY := int(math.Floor(nextY - 0.01))
				landed := false
				if vy <= 0 && belowY >= world.MinY && belowY < world.MinY+world.WorldHeight && isColliderBlockState2612(cache.GetBlock(bx, belowY, bz)) {
					nextY = float64(belowY + 1)
					vy = 0
					vx, vz = 0, 0
					landed = true
				}
				s.entities.Update(id, func(e *world.Entity) {
					e.X, e.Y, e.Z = nextX, nextY, nextZ
					e.VelocityX = clampVelocityShort(vx)
					e.VelocityY = clampVelocityShort(vy)
					e.VelocityZ = clampVelocityShort(vz)
					e.OnGround = landed
				})
			}
		} else if inWater && !curMoving && targetID == 0 {
			// `Guardian.travelInWater`: stationary idle Guardian sinks by `-0.005D` per tick.
			s.entities.Update(id, func(e *world.Entity) {
				e.VelocityY = clampVelocityShort(GuardianIdleWaterSinkDeltaY)
			})
		}
	}
	_ = rng
}
