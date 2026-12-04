package server

import (
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// TickWardens advances all active Wardens and player shield-disable timers by
// one game tick (20 TPS).
func (s *Server) TickWardens(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	s.EnsureWardenSummonHook()

	mgr := s.wardenManager()
	mgr.mu.Lock()
	for sess, rem := range mgr.shieldLocks {
		if rem <= 1 || sess == nil || sess.IsDead() {
			delete(mgr.shieldLocks, sess)
		} else {
			mgr.shieldLocks[sess] = rem - 1
		}
	}
	ids := make([]int32, 0, len(mgr.wardens))
	for id := range mgr.wardens {
		ids = append(ids, id)
	}
	mgr.mu.Unlock()

	if s.Difficulty() == DifficultyPeaceful {
		for _, id := range ids {
			s.despawnWarden(id)
		}
		return
	}

	for _, id := range ids {
		s.tickSingleWarden(id, rng)
	}
}

func (s *Server) despawnWarden(entityID int32) {
	mgr := s.wardenManager()
	mgr.mu.Lock()
	st, ok := mgr.wardens[entityID]
	delete(mgr.wardens, entityID)
	mgr.mu.Unlock()
	if s.entities != nil {
		s.entities.Remove(entityID)
	}
	if ok && st != nil {
		cx := int32(int64(math.Floor(st.X)) >> 4)
		cz := int32(int64(math.Floor(st.Z)) >> 4)
		s.BroadcastDimensionChunk(st.Dimension, cx, cz, protocol.PlayRemoveEntities,
			encodeRemoveEntitiesPacket(nil, []int32{entityID}))
	}
}

func (s *Server) tickSingleWarden(entityID int32, rng *rand.Rand) {
	ent := s.entities.Get(entityID)
	mgr := s.wardenManager()
	mgr.mu.Lock()
	st, ok := mgr.wardens[entityID]
	if !ok || st == nil || ent == nil {
		delete(mgr.wardens, entityID)
		mgr.mu.Unlock()
		return
	}

	st.X = ent.X
	st.Y = ent.Y
	st.Z = ent.Z
	st.Yaw = ent.Yaw
	st.TickCounter++

	if st.MeleeCooldown > 0 {
		st.MeleeCooldown--
	}
	if st.SniffCooldown > 0 {
		st.SniffCooldown--
	}
	if st.VibrationCooldown > 0 {
		st.VibrationCooldown--
	}
	if st.TouchCooldown > 0 {
		st.TouchCooldown--
	}
	if st.RecentProjectileTicks > 0 {
		st.RecentProjectileTicks--
	}
	if st.SonicBoomCooldown > 0 {
		st.SonicBoomCooldown--
	}

	// 1. Decay anger by 1 per second (every 20 ticks) for all suspects (including UUID-queued suspects)
	//    and prune dead/invalid suspects (`AngerManagement.tick`).
	prevClientAnger := st.ClientAngerLevel
	if st.TickCounter%WardenAngerDecayIntervalTicks == 0 {
		s.convertWardenUUIDSuspectsLocked(st)
		for u, a := range st.AngerByUUID {
			if a <= 1 {
				delete(st.AngerByUUID, u)
			} else {
				st.AngerByUUID[u] = a - 1
			}
		}
		for id, entry := range st.Suspects {
			if entry == nil {
				delete(st.Suspects, id)
				continue
			}
			entry.Anger--
			if entry.Anger <= 0 {
				delete(st.Suspects, id)
			}
		}
	}
	s.pruneInvalidWardenSuspectsLocked(st)
	recomputeWardenTargetLocked(st)
	angerSynced := st.ClientAngerLevel != prevClientAnger

	// 2. Track `DIG_COOLDOWN` (`1200` ticks = 60s without vibrations, anger increases, or active fight target).
	//    Vanilla `WardenAi`: `DIG_COOLDOWN` is kept reset during `FIGHT`/`ROAR` or when `PersistenceRequired`
	//    / custom-named, and ticks down even when suspects have `< 80` anger!
	hasCustomName := s.GetMobCustomName2612(entityID) != ""
	if st.ActiveTargetID != 0 || st.Phase == WardenPhaseRoaring || st.Phase == WardenPhaseSonicBoom ||
		st.PersistenceRequired || hasCustomName {
		st.TicksWithoutAnger = 0
	} else if st.Phase != WardenPhaseEmerging && st.Phase != WardenPhaseDigging {
		st.TicksWithoutAnger++
	}

	// 3. Darkness pulse every 120 ticks (`Warden.customServerAiStep`: runs in all phases except Digging!)
	//    and periodic heartbeat sound.
	st.DarknessPulseTicker++
	pulseDarknessNow := false
	if st.DarknessPulseTicker >= WardenDarknessPulseIntervalTicks && st.Phase != WardenPhaseDigging {
		st.DarknessPulseTicker = 0
		pulseDarknessNow = true
	}

	st.HeartbeatTicker++
	playHeartbeatNow := false
	hbInterval := WardenHeartbeatIntervalTicks(st.ClientAngerLevel)
	if st.HeartbeatTicker >= hbInterval && st.Phase != WardenPhaseEmerging && st.Phase != WardenPhaseDigging {
		st.HeartbeatTicker = 0
		playHeartbeatNow = true
	}

	cx := int32(int64(math.Floor(st.X)) >> 4)
	cz := int32(int64(math.Floor(st.Z)) >> 4)
	dimSnap := st.Dimension
	xSnap, ySnap, zSnap := st.X, st.Y, st.Z

	// Helper to flush Darkness pulse and client anger sync even when a pose phase returns early.
	flushSideEffects := func(pose byte, clientAnger int, alreadySentData bool) {
		if pulseDarknessNow {
			s.PulseWardenDarkness(dimSnap, xSnap, ySnap, zSnap)
		}
		if playHeartbeatNow {
			s.BroadcastDimensionChunk(dimSnap, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundWardenHeartbeat, SoundSourceHostile, xSnap, ySnap, zSnap, 2.0, 1.0, 0))
		}
		if angerSynced && !alreadySentData {
			s.BroadcastDimensionChunk(dimSnap, cx, cz, PlaySetEntityDataCB,
				EncodeWardenEntityDataPacket(entityID, pose, clientAnger))
		}
	}

	// Vanilla `WardenAi.updateActivity`: `Activity.DIG` has higher priority than `SNIFF` and `IDLE`
	// whenever `DIG_COOLDOWN` (`1200` ticks) expires with no active target or disturbance walk target.
	if st.TicksWithoutAnger >= WardenCalmDigTimeoutTicks &&
		st.ActiveTargetID == 0 && !st.HasDisturbancePos &&
		st.Phase != WardenPhaseEmerging && st.Phase != WardenPhaseDigging &&
		st.Phase != WardenPhaseRoaring && st.Phase != WardenPhaseSonicBoom {
		st.Phase = WardenPhaseDigging
		st.Pose = PoseDigging
		st.PhaseTicks = WardenDiggingDurationTicks
		snap := st.Clone()
		mgr.mu.Unlock()

		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySetEntityDataCB,
			EncodeWardenEntityDataPacket(entityID, snap.Pose, snap.ClientAngerLevel))
		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundWardenDig, SoundSourceHostile, snap.X, snap.Y, snap.Z, 5.0, 1.0, 0))
		return
	}

	// 4. Phase state machine.
	switch st.Phase {
	case WardenPhaseEmerging:
		st.PhaseTicks--
		if st.PhaseTicks <= 0 {
			st.Phase = WardenPhaseCalm
			st.Pose = PoseStanding
			st.PhaseTicks = 0
			snap := st.Clone()
			mgr.mu.Unlock()
			s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySetEntityDataCB,
				EncodeWardenEntityDataPacket(entityID, snap.Pose, snap.ClientAngerLevel))
			flushSideEffects(snap.Pose, snap.ClientAngerLevel, true)
			return
		}
		poseSnap, angerSnap := st.Pose, st.ClientAngerLevel
		mgr.mu.Unlock()
		flushSideEffects(poseSnap, angerSnap, false)
		return

	case WardenPhaseDigging:
		st.PhaseTicks--
		if st.PhaseTicks <= 0 {
			mgr.mu.Unlock()
			s.despawnWarden(entityID)
			return
		}
		mgr.mu.Unlock()
		return

	case WardenPhaseRoaring:
		st.PhaseTicks--
		if st.PhaseTicks <= 0 {
			if st.ActiveTargetID != 0 {
				st.Phase = WardenPhaseChasing
				st.ChasingNoMeleeTicks = 0
			} else {
				st.Phase = WardenPhaseCalm
			}
			st.Pose = PoseStanding
			st.PhaseTicks = 0
			snap := st.Clone()
			mgr.mu.Unlock()
			s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySetEntityDataCB,
				EncodeWardenEntityDataPacket(entityID, snap.Pose, snap.ClientAngerLevel))
			flushSideEffects(snap.Pose, snap.ClientAngerLevel, true)
			return
		}
		poseSnap, angerSnap := st.Pose, st.ClientAngerLevel
		mgr.mu.Unlock()
		flushSideEffects(poseSnap, angerSnap, false)
		return

	case WardenPhaseSniffing:
		st.PhaseTicks--
		if st.PhaseTicks <= 0 {
			st.Phase = WardenPhaseCalm
			st.Pose = PoseStanding
			st.PhaseTicks = 0
			st.SniffCooldown = WardenSniffIntervalTicks
			snap := st.Clone()
			mgr.mu.Unlock()

			s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySetEntityDataCB,
				EncodeWardenEntityDataPacket(entityID, snap.Pose, snap.ClientAngerLevel))
			flushSideEffects(snap.Pose, snap.ClientAngerLevel, true)
			smelledID, _ := s.PerformWardenSniff(entityID)
			if smelledID != 0 {
				mgr.mu.Lock()
				if cur := mgr.wardens[entityID]; cur != nil && cur.Phase == WardenPhaseCalm {
					if cur.ActiveTargetID != 0 {
						cur.Phase = WardenPhaseChasing
					} else if cur.HasDisturbancePos {
						cur.Phase = WardenPhaseInvestigating
					}
				}
				mgr.mu.Unlock()
			}
			return
		}
		poseSnap, angerSnap := st.Pose, st.ClientAngerLevel
		mgr.mu.Unlock()
		flushSideEffects(poseSnap, angerSnap, false)
		return

	case WardenPhaseSonicBoom:
		st.SonicBoomTicks++
		fireNow := st.SonicBoomTicks == WardenSonicBoomChargeTicks
		doneNow := st.SonicBoomTicks >= WardenSonicBoomTotalTicks
		targetID := st.SonicBoomTargetID
		if doneNow {
			if st.ActiveTargetID != 0 {
				st.Phase = WardenPhaseChasing
			} else {
				st.Phase = WardenPhaseCalm
			}
			st.Pose = PoseStanding
			st.SonicBoomTicks = 0
			st.SonicBoomTargetID = 0
			st.SonicBoomCooldown = WardenSonicBoomCooldownTicks
		}
		snap := st.Clone()
		mgr.mu.Unlock()

		if fireNow && targetID != 0 {
			s.FireWardenSonicBoom(entityID, targetID)
		}
		if doneNow {
			s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySetEntityDataCB,
				EncodeWardenEntityDataPacket(entityID, snap.Pose, snap.ClientAngerLevel))
		}
		flushSideEffects(snap.Pose, snap.ClientAngerLevel, doneNow)
		return
	}

	// Check if calm timeout (1200 ticks = 60s) reached -> start Digging!
	if st.TicksWithoutAnger >= WardenCalmDigTimeoutTicks {
		st.Phase = WardenPhaseDigging
		st.Pose = PoseDigging
		st.PhaseTicks = WardenDiggingDurationTicks
		snap := st.Clone()
		mgr.mu.Unlock()

		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySetEntityDataCB,
			EncodeWardenEntityDataPacket(entityID, snap.Pose, snap.ClientAngerLevel))
		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundWardenDig, SoundSourceHostile, snap.X, snap.Y, snap.Z, 5.0, 1.0, 0))
		return
	}

	// Promote to Chasing whenever an Angry (>= 80) target is active.
	if st.ActiveTargetID != 0 {
		st.Phase = WardenPhaseChasing
	} else if st.Phase == WardenPhaseChasing {
		if st.HasDisturbancePos {
			st.Phase = WardenPhaseInvestigating
		} else {
			st.Phase = WardenPhaseCalm
		}
	}

	// If Calm/Investigating without an active target and SniffCooldown == 0, start Sniffing!
	if st.ActiveTargetID == 0 && !st.HasDisturbancePos && st.SniffCooldown <= 0 {
		st.Phase = WardenPhaseSniffing
		st.Pose = PoseSniffing
		st.PhaseTicks = WardenSniffDurationTicks
		snap := st.Clone()
		mgr.mu.Unlock()

		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySetEntityDataCB,
			EncodeWardenEntityDataPacket(entityID, snap.Pose, snap.ClientAngerLevel))
		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundWardenSniff, SoundSourceHostile, snap.X, snap.Y, snap.Z, 3.0, 1.0, 0))
		return
	}

	snap := st.Clone()
	mgr.mu.Unlock()

	if pulseDarknessNow {
		s.PulseWardenDarkness(snap.Dimension, snap.X, snap.Y, snap.Z)
	}
	if playHeartbeatNow {
		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundWardenHeartbeat, SoundSourceHostile, snap.X, snap.Y, snap.Z, 2.0, 1.0, 0))
	}
	if angerSynced {
		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySetEntityDataCB,
			EncodeWardenEntityDataPacket(entityID, snap.Pose, snap.ClientAngerLevel))
	}

	// 5. Check physical contact / collision with nearby entities (+35 touch anger).
	s.checkWardenTouchCollisions(snap)

	// 6. Execute movement & combat for Chasing / Investigating / Calm.
	s.stepWardenMovementAndCombat(entityID, snap, rng)
}

// OnEntityCollideWithWarden handles physical contact between wardenID and
// otherEntityID (player or mob), enforcing vanilla 26.1.2's 20-tick
// `TOUCH_COOLDOWN` (`Warden.doPush`) and adding +35 anger (`WardenTouchAngerBoost`).
func (s *Server) OnEntityCollideWithWarden(wardenID, otherEntityID int32) (newAnger int, roared bool) {
	if s == nil || wardenID == 0 || otherEntityID == 0 || wardenID == otherEntityID {
		return 0, false
	}
	if s.IsWardenEntity(otherEntityID) {
		return 0, false
	}
	mgr := s.wardenManager()
	mgr.mu.Lock()
	st := mgr.wardens[wardenID]
	if st == nil || st.Health <= 0 || st.Phase == WardenPhaseEmerging || st.Phase == WardenPhaseDigging {
		mgr.mu.Unlock()
		return 0, false
	}
	if st.TouchCooldown > 0 {
		var cur int
		if e := st.Suspects[otherEntityID]; e != nil {
			cur = e.Anger
		}
		mgr.mu.Unlock()
		return cur, false
	}
	st.TouchCooldown = WardenTouchCooldownTicks
	mgr.mu.Unlock()

	if p := s.playerByEntityID(otherEntityID); p != nil {
		pSnap := p.Snapshot()
		return s.AddWardenAnger(wardenID, otherEntityID, p, pSnap.X, pSnap.Y, pSnap.Z, WardenTouchAngerBoost, true)
	}
	if s.entities != nil {
		if ent := s.entities.Get(otherEntityID); ent != nil {
			return s.AddWardenAnger(wardenID, otherEntityID, nil, ent.X, ent.Y, ent.Z, WardenTouchAngerBoost, true)
		}
	}
	return s.AddWardenAnger(wardenID, otherEntityID, nil, 0, 0, 0, WardenTouchAngerBoost, true)
}

func (s *Server) checkWardenTouchCollisions(st WardenState) {
	if st.TouchCooldown > 0 || st.Phase == WardenPhaseEmerging || st.Phase == WardenPhaseDigging {
		return
	}
	rSq := WardenTouchCollisionRadius * WardenTouchCollisionRadius
	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		pSnap := p.Snapshot()
		if world.NormalizeDimension(pSnap.Dimension) != st.Dimension ||
			pSnap.GameMode == GameModeCreative || pSnap.GameMode == GameModeSpectator {
			continue
		}
		dx := pSnap.X - st.X
		dy := math.Abs(pSnap.Y - st.Y)
		dz := pSnap.Z - st.Z
		if dx*dx+dz*dz <= rSq && dy <= 2.5 {
			s.OnEntityCollideWithWarden(st.EntityID, pSnap.EntityID)
			return
		}
	}
	if s.entities != nil {
		for _, ent := range s.entities.AppendAll(nil) {
			if ent.ID == st.EntityID || ent.IsItem() || ent.IsExperienceOrb() ||
				IsDecorationEntity(ent.TypeName) || ent.TypeName == EntityTypeFishingBobber ||
				IsStandardProjectileEntityType(ent.TypeName) || IsWindChargeEntityType(ent.TypeName) ||
				canonicalResourceName(ent.TypeName) == MobTypeWarden {
				continue
			}
			if ent.EffectiveDimension() != st.Dimension {
				continue
			}
			dx := ent.X - st.X
			dy := math.Abs(ent.Y - st.Y)
			dz := ent.Z - st.Z
			if dx*dx+dz*dz <= rSq && dy <= 2.5 {
				s.OnEntityCollideWithWarden(st.EntityID, ent.ID)
				return
			}
		}
	}
}

func (s *Server) stepWardenMovementAndCombat(entityID int32, st WardenState, rng *rand.Rand) {
	cache := s.DimensionChunks(st.Dimension)
	feetY := int(math.Floor(st.Y + 0.01))
	nextX, nextY, nextZ := st.X, st.Y, st.Z
	nextYaw := st.Yaw

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(entityID, tr.aiTickID)
	if mem.repathCooldown > 0 {
		mem.repathCooldown--
	}

	var (
		hasGoal               bool
		goalX, goalY, goalZ   float64
		moveSpeed             = WardenCalmWalkSpeed
		stopDist              = 0.5
		attackTargetID        int32
		triggerSonicBoom      bool
		sonicTargetID         int32
		clearedDisturbancePos bool
	)

	if st.ActiveTargetID != 0 {
		if entry := st.Suspects[st.ActiveTargetID]; entry != nil {
			hasGoal = true
			goalX, goalY, goalZ = entry.LastKnownX, entry.LastKnownY, entry.LastKnownZ
			moveSpeed = WardenChaseSpeed
			stopDist = 1.4
		}
	} else if st.HasDisturbancePos {
		hasGoal = true
		goalX, goalY, goalZ = st.DisturbanceX, st.DisturbanceY, st.DisturbanceZ
		moveSpeed = WardenCalmWalkSpeed
		stopDist = 0.8
	}

	var moved bool
	if hasGoal {
		goalFeetY := int(math.Floor(goalY + 0.01))
		nextX, nextY, nextZ, nextYaw, moved = moveMobToward(
			cache, mem, st.X, feetY, st.Z,
			goalX, goalFeetY, goalZ,
			moveSpeed, stopDist,
		)
		horizDist := math.Hypot(goalX-nextX, goalZ-nextZ)
		vertDist := math.Abs(goalY - nextY)

		if st.ActiveTargetID != 0 {
			pathBlocked := !moved || vertDist > WardenMeleeVerticalReach ||
				IsWardenGroundLineBlocked2612(cache, st.X, feetY, st.Z, goalX, goalFeetY, goalZ)
			if horizDist <= WardenMeleeReach && vertDist <= WardenMeleeVerticalReach && !pathBlocked && st.MeleeCooldown <= 0 {
				attackTargetID = st.ActiveTargetID
			} else if st.SonicBoomCooldown <= 0 &&
				horizDist < WardenSonicBoomHorizRange && vertDist < WardenSonicBoomVertRange &&
				(pathBlocked || st.ChasingNoMeleeTicks >= WardenSonicBoomInitialCooldownTicks) {
				triggerSonicBoom = true
				sonicTargetID = st.ActiveTargetID
			}
		} else if st.HasDisturbancePos && horizDist <= 1.2 {
			clearedDisturbancePos = true
		}
	} else {
		nextX, nextY, nextZ, nextYaw = stepWanderAI(cache, rng, mem, st.X, feetY, st.Z, st.Yaw, WardenCalmWalkSpeed*0.5)
	}
	tr.mu.Unlock()

	mgr := s.wardenManager()
	mgr.mu.Lock()
	cur := mgr.wardens[entityID]
	if cur == nil {
		mgr.mu.Unlock()
		return
	}
	cur.X, cur.Y, cur.Z, cur.Yaw = nextX, nextY, nextZ, nextYaw
	if cur.ActiveTargetID != 0 {
		cur.ChasingNoMeleeTicks++
	} else {
		cur.ChasingNoMeleeTicks = 0
	}
	if cur.ActiveTargetID == 0 && cur.HasDisturbancePos {
		cur.DisturbanceTicks++
		if cur.DisturbanceTicks >= WardenDisturbanceTimeoutTicks {
			clearedDisturbancePos = true
		}
	} else {
		cur.DisturbanceTicks = 0
	}
	if clearedDisturbancePos {
		cur.HasDisturbancePos = false
		cur.DisturbanceTicks = 0
		if cur.ActiveTargetID == 0 {
			cur.Phase = WardenPhaseCalm
		}
	}
	if attackTargetID != 0 {
		cur.MeleeCooldown = WardenMeleeCooldownTicks
	}
	var startedBoom bool
	if triggerSonicBoom && sonicTargetID != 0 && cur.Phase == WardenPhaseChasing {
		cur.Phase = WardenPhaseSonicBoom
		cur.Pose = PoseShooting
		cur.SonicBoomTicks = 0
		cur.SonicBoomTargetID = sonicTargetID
		startedBoom = true
	}
	curPose := cur.Pose
	curAnger := cur.ClientAngerLevel
	mgr.mu.Unlock()

	s.entities.Update(entityID, func(e *world.Entity) {
		e.X = nextX
		e.Y = nextY
		e.Z = nextZ
		e.Yaw = nextYaw
		e.HeadYaw = nextYaw
	})

	cx := int32(int64(math.Floor(nextX)) >> 4)
	cz := int32(int64(math.Floor(nextZ)) >> 4)
	if startedBoom {
		s.BroadcastDimensionChunk(st.Dimension, cx, cz, protocol.PlayEntityEvent,
			EncodeEntityEventPacket(entityID, EntityEventWardenSonicBoom))
		s.BroadcastDimensionChunk(st.Dimension, cx, cz, PlaySetEntityDataCB,
			EncodeWardenEntityDataPacket(entityID, curPose, curAnger))
		s.BroadcastDimensionChunk(st.Dimension, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundWardenSonicCharge, SoundSourceHostile, nextX, nextY+1.6, nextZ, 3.0, 1.0, 0))
	}
	if attackTargetID != 0 {
		s.AttackFromWarden(entityID, attackTargetID)
	}
}
