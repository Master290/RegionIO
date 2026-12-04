package server

import (
	"math"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// EmitVibration dispatches a world vibration event to both Agent C's sculk
// sensor network (EmitGameEvent) and all nearby Wardens within 16 blocks.
// Any vibration originating from a minecraft:warden is completely suppressed so
// that a Warden's own footsteps and actions never trigger sculk sensors or shriekers.
func (s *Server) EmitVibration(ev VibrationEvent) int {
	if s == nil {
		return 0
	}
	s.EnsureWardenSummonHook()

	srcID := ev.SourceEntityID
	if srcID == 0 && ev.Player != nil {
		srcID = ev.Player.EntityID
	}
	if srcID != 0 && s.IsWardenEntity(srcID) {
		return 0
	}

	dim := world.NormalizeDimension(ev.Dimension)
	ev.Dimension = dim
	ev.SourceEntityID = srcID

	// Notify any alive Wardens within 16 blocks first so ProjectileEntityID and
	// full event context are preserved before EmitGameEvent's secondary broadcast.
	s.NotifyWardensOfVibration(ev)

	// Vanilla 26.1.2 `PiglinAi.angerNearbyPiglins`: breaking any `#minecraft:guarded_by_piglins`
	// block (`requireVisibility=false`) or opening a guarded container (`requireVisibility=true`)
	// angers nearby adult Piglins and Piglin Brutes for 600 ticks even through gold armor.
	if ev.Player != nil {
		if ev.Type == GameEventBlockDestroy && IsPiglinGuardedBlock(ev.BlockOrItemID) {
			s.NotifyPiglinsPlayerMinedGoldBlock(dim, int(math.Floor(ev.X)), int(math.Floor(ev.Y)), int(math.Floor(ev.Z)), ev.Player)
		} else if ev.Type == GameEventContainerOpen && IsPiglinGuardedContainer2612(ev.BlockOrItemID) {
			s.NotifyPiglinsPlayerOpenedGuardedBlock(dim, int(math.Floor(ev.X)), int(math.Floor(ev.Y)), int(math.Floor(ev.Z)), ev.Player)
		}
	}

	// Forward to sculk sensors & shriekers.
	notifiedSensors := s.EmitGameEvent(dim, ev.Type, ev.X, ev.Y, ev.Z, VibrationSource{
		Player:        ev.Player,
		EntityID:      srcID,
		Sneaking:      ev.Sneaking,
		BlockOrItemID: ev.BlockOrItemID,
	})
	return notifiedSensors
}

// WardenSuspectAnger returns the Warden's current anger (0..150) toward suspectEntityID.
func (s *Server) WardenSuspectAnger(wardenID, suspectEntityID int32) int {
	if s == nil || wardenID == 0 || suspectEntityID == 0 {
		return 0
	}
	mgr := s.wardenManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	st := mgr.wardens[wardenID]
	if st == nil || st.Suspects == nil {
		return 0
	}
	if entry := st.Suspects[suspectEntityID]; entry != nil {
		return entry.Anger
	}
	return 0
}

// WardenAngerStageFor returns the Warden's current overall WardenAngerStage
// (Calm 0..39, Agitated 40..79, or Angry 80..150).
func (s *Server) WardenAngerStageFor(wardenID int32) WardenAngerStage {
	st, ok := s.GetWardenState(wardenID)
	if !ok {
		return WardenAngerStageCalm
	}
	return ClassifyWardenAnger(st.ClientAngerLevel)
}

// WardenTopSuspect returns the highest-priority suspect tracked by wardenID:
// if an Angry (>= 80) target is active, returns that target; otherwise returns
// the suspect with the highest anger level.
func (s *Server) WardenTopSuspect(wardenID int32) (suspectID int32, anger int, isPlayer bool, ok bool) {
	if s == nil || wardenID == 0 {
		return 0, 0, false, false
	}
	mgr := s.wardenManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	st := mgr.wardens[wardenID]
	if st == nil || len(st.Suspects) == 0 {
		return 0, 0, false, false
	}
	if st.ActiveTargetID != 0 {
		if entry := st.Suspects[st.ActiveTargetID]; entry != nil && entry.Anger > 0 {
			return entry.EntityID, entry.Anger, entry.IsPlayer, true
		}
	}
	var best *WardenSuspectEntry
	for _, entry := range st.Suspects {
		if entry == nil || entry.Anger <= 0 {
			continue
		}
		if best == nil || entry.Anger > best.Anger ||
			(entry.Anger == best.Anger && entry.IsPlayer && !best.IsPlayer) ||
			(entry.Anger == best.Anger && entry.IsPlayer == best.IsPlayer && entry.EntityID < best.EntityID) {
			best = entry
		}
	}
	if best == nil {
		return 0, 0, false, false
	}
	return best.EntityID, best.Anger, best.IsPlayer, true
}

// ClearWardenSuspect removes suspectEntityID from wardenID's AngerManagement
// table and recomputes the Warden's active target and synced anger level.
func (s *Server) ClearWardenSuspect(wardenID, suspectEntityID int32) bool {
	if s == nil || wardenID == 0 || suspectEntityID == 0 {
		return false
	}
	mgr := s.wardenManager()
	mgr.mu.Lock()
	st := mgr.wardens[wardenID]
	if st == nil || len(st.Suspects) == 0 {
		mgr.mu.Unlock()
		return false
	}
	if _, exists := st.Suspects[suspectEntityID]; !exists {
		mgr.mu.Unlock()
		return false
	}
	delete(st.Suspects, suspectEntityID)
	prevAnger := st.ClientAngerLevel
	recomputeWardenTargetLocked(st)
	syncNeeded := st.ClientAngerLevel != prevAnger
	snap := st.Clone()
	mgr.mu.Unlock()

	if syncNeeded {
		cx := int32(int64(math.Floor(snap.X)) >> 4)
		cz := int32(int64(math.Floor(snap.Z)) >> 4)
		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySetEntityDataCB,
			EncodeWardenEntityDataPacket(wardenID, snap.Pose, snap.ClientAngerLevel))
	}
	return true
}

// AddWardenAnger increases (or sets) a Warden's anger toward suspectEntityID by
// delta, clamping to [0, 150], updating the active target (prioritizing players
// among suspects with anger >= 80), and triggering PoseRoaring (+20 bonus anger)
// the first time the Warden crosses >= 80 anger on a suspect.
func (s *Server) AddWardenAnger(
	wardenID int32,
	suspectEntityID int32,
	player *PlayerSession,
	knownX, knownY, knownZ float64,
	delta int,
	allowRoar bool,
) (newAnger int, roared bool) {
	return s.addWardenAngerInternal(wardenID, suspectEntityID, player, knownX, knownY, knownZ, delta, allowRoar, true)
}

func (s *Server) addWardenAngerInternal(
	wardenID int32,
	suspectEntityID int32,
	player *PlayerSession,
	knownX, knownY, knownZ float64,
	delta int,
	allowRoar bool,
	updateDisturbance bool,
) (newAnger int, roared bool) {
	if s == nil || wardenID == 0 || suspectEntityID == 0 || suspectEntityID == wardenID {
		return 0, false
	}
	if s.IsWardenEntity(suspectEntityID) {
		return 0, false
	}
	if player == nil {
		player = s.playerByEntityID(suspectEntityID)
	}
	if player != nil {
		snap := player.Snapshot()
		if snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator || player.IsDead() {
			return 0, false
		}
		if knownX == 0 && knownY == 0 && knownZ == 0 {
			knownX, knownY, knownZ = snap.X, snap.Y, snap.Z
		}
	} else if s.entities != nil {
		if ent := s.entities.Get(suspectEntityID); ent != nil {
			if knownX == 0 && knownY == 0 && knownZ == 0 {
				knownX, knownY, knownZ = ent.X, ent.Y, ent.Z
			}
		}
	}

	mgr := s.wardenManager()
	mgr.mu.Lock()
	st := mgr.wardens[wardenID]
	if st == nil || st.Health <= 0 {
		mgr.mu.Unlock()
		return 0, false
	}
	if st.Suspects == nil {
		st.Suspects = make(map[int32]*WardenSuspectEntry)
	}
	entry := st.Suspects[suspectEntityID]
	isNewSuspect := false
	if entry == nil {
		isNewSuspect = true
		entry = &WardenSuspectEntry{
			EntityID: suspectEntityID,
			IsPlayer: player != nil,
		}
		if player != nil {
			entry.PlayerUUID = player.Profile.UUID
		}
		st.Suspects[suspectEntityID] = entry
	}
	if player != nil {
		entry.IsPlayer = true
		entry.PlayerUUID = player.Profile.UUID
	}
	entry.LastKnownX = knownX
	entry.LastKnownY = knownY
	entry.LastKnownZ = knownZ

	if isNewSuspect && len(st.AngerByUUID) > 0 {
		u := resolveSuspectUUID2612(s, entry)
		if savedAnger, hasSaved := st.AngerByUUID[u]; hasSaved && savedAnger > 0 {
			entry.Anger = clampWardenAnger(savedAnger)
			delete(st.AngerByUUID, u)
		}
	}

	prevAnger := entry.Anger
	entry.Anger = clampWardenAnger(prevAnger + delta)
	st.TicksWithoutAnger = 0
	if updateDisturbance {
		st.HasDisturbancePos = true
		st.DisturbanceX = knownX
		st.DisturbanceY = knownY
		st.DisturbanceZ = knownZ
		st.DisturbanceTicks = 0
	}

	// When crossing into Angry (>= 80) for the first time on this suspect, the
	// Warden roars for 84 ticks and gains an additional +20 anger!
	var syncNeeded bool
	if allowRoar && prevAnger < WardenAngryThreshold && entry.Anger >= WardenAngryThreshold && !entry.HasRoaredAt {
		entry.HasRoaredAt = true
		entry.Anger = clampWardenAnger(entry.Anger + WardenRoarAngerBoost)
		if st.Phase != WardenPhaseEmerging && st.Phase != WardenPhaseDigging && st.Phase != WardenPhaseSonicBoom {
			st.Phase = WardenPhaseRoaring
			st.Pose = PoseRoaring
			st.PhaseTicks = WardenRoarDurationTicks
			st.Yaw = yawToward(knownX-st.X, knownZ-st.Z)
			roared = true
			syncNeeded = true
		}
	}

	prevClientAnger := st.ClientAngerLevel
	recomputeWardenTargetLocked(st)
	if st.ClientAngerLevel != prevClientAnger {
		syncNeeded = true
	}
	newAnger = entry.Anger
	snap := st.Clone()
	mgr.mu.Unlock()

	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	if roared {
		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundWardenRoar, SoundSourceHostile, snap.X, snap.Y, snap.Z, 3.0, 1.0, 0))
	}
	if syncNeeded {
		s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySetEntityDataCB,
			EncodeWardenEntityDataPacket(wardenID, snap.Pose, snap.ClientAngerLevel))
	}
	return newAnger, roared
}

func clampWardenAnger(a int) int {
	if a < WardenMinAnger {
		return WardenMinAnger
	}
	if a > WardenMaxAnger {
		return WardenMaxAnger
	}
	return a
}

// recomputeWardenTargetLocked selects the Warden's active target and updates
// ClientAngerLevel. Among suspects with anger >= 80 (WardenAngryThreshold),
// players always take priority over non-player mobs; ties are broken by highest
// anger. ClientAngerLevel is the active target's anger (or the highest anger
// among all suspects when no suspect has reached >= 80 yet).
func recomputeWardenTargetLocked(st *WardenState) {
	if st == nil {
		return
	}
	var (
		bestAngryPlayer *WardenSuspectEntry
		bestAngryMob    *WardenSuspectEntry
		maxAngerOverall int
	)
	for id, entry := range st.Suspects {
		if entry == nil || entry.Anger <= 0 {
			delete(st.Suspects, id)
			continue
		}
		if entry.Anger > maxAngerOverall {
			maxAngerOverall = entry.Anger
		}
		if entry.Anger >= WardenAngryThreshold {
			if entry.IsPlayer {
				if bestAngryPlayer == nil || entry.Anger > bestAngryPlayer.Anger ||
					(entry.Anger == bestAngryPlayer.Anger && entry.EntityID < bestAngryPlayer.EntityID) {
					bestAngryPlayer = entry
				}
			} else {
				if bestAngryMob == nil || entry.Anger > bestAngryMob.Anger ||
					(entry.Anger == bestAngryMob.Anger && entry.EntityID < bestAngryMob.EntityID) {
					bestAngryMob = entry
				}
			}
		}
	}

	if bestAngryPlayer != nil {
		st.ActiveTargetID = bestAngryPlayer.EntityID
		st.ActiveTargetIsPlayer = true
		st.ClientAngerLevel = bestAngryPlayer.Anger
	} else if bestAngryMob != nil {
		st.ActiveTargetID = bestAngryMob.EntityID
		st.ActiveTargetIsPlayer = false
		st.ClientAngerLevel = bestAngryMob.Anger
	} else {
		st.ActiveTargetID = 0
		st.ActiveTargetIsPlayer = false
		st.ClientAngerLevel = maxAngerOverall
	}
}

// NotifyWardensOfVibration alerts all alive Wardens within 16 blocks in the
// event's dimension of a vibration, applying wool occlusion and stealth rules,
// shaking their tendrils (EntityEvent 61), orienting toward the vibration, and
// increasing anger toward the source suspect (+35 for normal vibrations, or
// +10 / +35 for projectile distractions within 100 ticks).
func (s *Server) NotifyWardensOfVibration(ev VibrationEvent) int {
	if s == nil {
		return 0
	}
	normDim := world.NormalizeDimension(ev.Dimension)
	srcID := ev.SourceEntityID
	if srcID == 0 && ev.Player != nil {
		srcID = ev.Player.EntityID
	}
	if srcID != 0 && s.IsWardenEntity(srcID) {
		return 0
	}
	if IsWoolOrCarpetName(ev.BlockOrItemID) {
		return 0
	}
	if ev.Sneaking {
		switch canonicalResourceName(ev.Type) {
		case GameEventStep, GameEventSwim, GameEventHitGround:
			if ev.Player != nil && s.hasUnoccludedWardenWithinRadius(normDim, ev.X, ev.Y, ev.Z, WardenVibrationListenRadius) {
				s.TriggerAvoidVibration(ev.Player)
			}
			return 0
		}
	}

	cache := s.DimensionChunks(normDim)
	if cache != nil && canonicalResourceName(ev.Type) == GameEventStep {
		bx := int(math.Floor(ev.X))
		by := int(math.Floor(ev.Y - 0.2))
		bz := int(math.Floor(ev.Z))
		if IsWoolOrCarpetBlock(cache.GetBlock(bx, by, bz)) {
			return 0
		}
	}

	mgr := s.wardenManager()
	mgr.mu.RLock()
	ids := make([]int32, 0, len(mgr.wardens))
	for id, st := range mgr.wardens {
		if st != nil && st.Health > 0 && st.Dimension == normDim {
			ids = append(ids, id)
		}
	}
	mgr.mu.RUnlock()

	notified := 0
	maxDistSq := WardenVibrationListenRadius * WardenVibrationListenRadius
	for _, wardenID := range ids {
		if s.notifySingleWardenVibration(wardenID, ev, srcID, cache, maxDistSq) {
			notified++
		}
	}
	return notified
}

func (s *Server) hasUnoccludedWardenWithinRadius(dim string, x, y, z, radius float64) bool {
	if s == nil || radius <= 0 {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	rSq := radius * radius

	mgr := s.wardenManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	for _, st := range mgr.wardens {
		if st == nil || st.Health <= 0 || st.Dimension != normDim ||
			st.Phase == WardenPhaseEmerging || st.Phase == WardenPhaseDigging {
			continue
		}
		dx := x - st.X
		dy := y - (st.Y + 1.4)
		dz := z - st.Z
		if dx*dx+dy*dy+dz*dz > rSq {
			continue
		}
		if cache != nil && IsVibrationOccluded(cache.GetBlock, x, y, z, st.X, st.Y+1.4, st.Z) {
			continue
		}
		return true
	}
	return false
}

func (s *Server) notifySingleWardenVibration(
	wardenID int32,
	ev VibrationEvent,
	srcID int32,
	cache *world.Cache,
	maxDistSq float64,
) bool {
	mgr := s.wardenManager()
	mgr.mu.Lock()
	st := mgr.wardens[wardenID]
	if st == nil || st.Health <= 0 || st.Phase == WardenPhaseEmerging || st.Phase == WardenPhaseDigging {
		mgr.mu.Unlock()
		return false
	}
	if st.VibrationCooldown > 0 {
		mgr.mu.Unlock()
		return false
	}
	dx := ev.X - st.X
	dy := ev.Y - (st.Y + 1.4)
	dz := ev.Z - st.Z
	if dx*dx+dy*dy+dz*dz > maxDistSq {
		mgr.mu.Unlock()
		return false
	}
	if cache != nil && IsVibrationOccluded(cache.GetBlock, ev.X, ev.Y, ev.Z, st.X, st.Y+1.4, st.Z) {
		mgr.mu.Unlock()
		return false
	}

	// Resolve shooter/source entity coordinates for projectile distance & disturbance checks.
	shooterPlayer := ev.Player
	if shooterPlayer == nil && srcID != 0 {
		shooterPlayer = s.playerByEntityID(srcID)
	}
	shooterX, shooterY, shooterZ := ev.X, ev.Y, ev.Z
	hasShooterPos := false
	if shooterPlayer != nil {
		ps := shooterPlayer.Snapshot()
		shooterX, shooterY, shooterZ = ps.X, ps.Y, ps.Z
		hasShooterPos = true
	} else if srcID != 0 && s.entities != nil {
		if se := s.entities.Get(srcID); se != nil {
			shooterX, shooterY, shooterZ = se.X, se.Y, se.Z
			hasShooterPos = true
		}
	}

	evType := canonicalResourceName(ev.Type)
	isProjectileEvent := evType == GameEventProjectileLand || evType == GameEventProjectileShoot || ev.ProjectileEntityID != 0

	disturbX, disturbY, disturbZ := ev.X, ev.Y, ev.Z
	angerDelta := WardenVibrationAngerBoost
	updateDisturbanceInAnger := true
	if isProjectileEvent {
		updateDisturbanceInAnger = false
		angerDelta = 0
		if srcID != 0 {
			shooterCloserThan30 := true
			if hasShooterPos {
				sdx := shooterX - st.X
				sdy := shooterY - st.Y
				sdz := shooterZ - st.Z
				shooterCloserThan30 = (sdx*sdx + sdy*sdy + sdz*sdz) < WardenProjectileAngerDistance*WardenProjectileAngerDistance
			}
			if shooterCloserThan30 {
				if st.RecentProjectileTicks > 0 {
					angerDelta = WardenProjectileRepeatAnger
					if hasShooterPos {
						disturbX = math.Floor(shooterX) + 0.5
						disturbY = math.Floor(shooterY)
						disturbZ = math.Floor(shooterZ) + 0.5
					}
				} else {
					angerDelta = WardenProjectileDistractAnger
				}
			}
			st.RecentProjectileTicks = WardenProjectileRepeatWindowTicks
		}
	}

	st.VibrationCooldown = WardenVibrationCooldown
	st.TicksWithoutAnger = 0
	if st.ActiveTargetID == 0 {
		st.HasDisturbancePos = true
		st.DisturbanceX = disturbX
		st.DisturbanceY = disturbY
		st.DisturbanceZ = disturbZ
		st.DisturbanceTicks = 0
		st.SniffCooldown = WardenSniffIntervalTicks
	}
	st.Yaw = yawToward(disturbX-st.X, disturbZ-st.Z)

	// Interrupt sniffing when a fresh vibration is heard.
	var poseChanged bool
	if st.Phase == WardenPhaseCalm || st.Phase == WardenPhaseSniffing {
		if st.Pose != PoseStanding {
			st.Pose = PoseStanding
			poseChanged = true
		}
		st.Phase = WardenPhaseInvestigating
		st.PhaseTicks = 0
	}

	wX, wY, wZ := st.X, st.Y, st.Z
	wDim := st.Dimension
	wPose := st.Pose
	wAnger := st.ClientAngerLevel
	mgr.mu.Unlock()

	cx := int32(int64(math.Floor(wX)) >> 4)
	cz := int32(int64(math.Floor(wZ)) >> 4)

	// Broadcast tendril shaking (EntityEvent 61) and listening sounds.
	s.BroadcastDimensionChunk(wDim, cx, cz, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(wardenID, EntityEventWardenTendrilShaking))
	s.BroadcastDimensionChunk(wDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundWardenTendrilClicks, SoundSourceHostile, wX, wY, wZ, 2.0, 1.0, 0))
	listenSound := SoundWardenListening
	if ClassifyWardenAnger(wAnger) >= WardenAngerStageAgitated {
		listenSound = SoundWardenListeningAngry
	}
	s.BroadcastDimensionChunk(wDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(listenSound, SoundSourceHostile, wX, wY, wZ, 3.0, 1.0, 0))
	if poseChanged {
		s.BroadcastDimensionChunk(wDim, cx, cz, PlaySetEntityDataCB,
			EncodeWardenEntityDataPacket(wardenID, wPose, wAnger))
	}

	if srcID != 0 && angerDelta > 0 {
		knownX, knownY, knownZ := ev.X, ev.Y, ev.Z
		if hasShooterPos && isProjectileEvent {
			knownX, knownY, knownZ = shooterX, shooterY, shooterZ
		}
		s.addWardenAngerInternal(wardenID, srcID, shooterPlayer, knownX, knownY, knownZ, angerDelta, true, updateDisturbanceInAnger)
	}
	return true
}

// PerformWardenSniff locates the nearest valid attackable target within 24x20x24
// (prioritizing players over mobs per `WardenEntitySensor`), adds +35 anger ONLY if
// `closerThan(target, 6.0, 20.0)` (`Sniffing.stop` in `26.1.2.jar`), and sets
// `DISTURBANCE_LOCATION` when absent.
func (s *Server) PerformWardenSniff(wardenID int32) (smelledEntityID int32, newAnger int) {
	if s == nil || wardenID == 0 {
		return 0, 0
	}
	st, ok := s.GetWardenState(wardenID)
	if !ok || st.Health <= 0 {
		return 0, 0
	}

	bestID, bestPlayer, bestX, bestY, bestZ := s.findNearestSmellableSuspect(st.Dimension, wardenID, st.X, st.Y, st.Z)
	if bestID == 0 {
		return 0, 0
	}
	dx := bestX - st.X
	dy := bestY - st.Y
	dz := bestZ - st.Z
	withinAngerCylinder := (dx*dx+dz*dz) < WardenSniffHorizontalRadius*WardenSniffHorizontalRadius &&
		(dy*dy) < WardenSniffVerticalRadius*WardenSniffVerticalRadius

	if withinAngerCylinder {
		newAnger, _ = s.AddWardenAnger(wardenID, bestID, bestPlayer, bestX, bestY, bestZ, WardenSniffAngerBoost, true)
		return bestID, newAnger
	}

	// Target is between 6.0 and 24.0 blocks horizontally: Sniffing.stop() sets disturbance
	// location (if absent) without increasing anger!
	mgr := s.wardenManager()
	mgr.mu.Lock()
	if cur := mgr.wardens[wardenID]; cur != nil && cur.ActiveTargetID == 0 && !cur.HasDisturbancePos {
		cur.HasDisturbancePos = true
		cur.DisturbanceX = math.Floor(bestX) + 0.5
		cur.DisturbanceY = math.Floor(bestY)
		cur.DisturbanceZ = math.Floor(bestZ) + 0.5
		cur.DisturbanceTicks = 0
		cur.TicksWithoutAnger = 0
		cur.SniffCooldown = WardenSniffIntervalTicks
	}
	mgr.mu.Unlock()
	return bestID, 0
}

func (s *Server) findNearestSmellableSuspect(
	dim string,
	wardenID int32,
	wx, wy, wz float64,
) (entityID int32, player *PlayerSession, tx, ty, tz float64) {
	normDim := world.NormalizeDimension(dim)
	bestDistSq := WardenSmellDetectRadius*WardenSmellDetectRadius + WardenSniffVerticalRadius*WardenSniffVerticalRadius + 1.0

	// Vanilla 26.1.2 `WardenEntitySensor`: always searches Survival/Adventure Players first!
	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		snap := p.Snapshot()
		if world.NormalizeDimension(snap.Dimension) != normDim {
			continue
		}
		if snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator || snap.Health <= 0 {
			continue
		}
		dx := snap.X - wx
		dy := math.Abs(snap.Y - wy)
		dz := snap.Z - wz
		horiz := math.Hypot(dx, dz)
		if dy >= WardenSmellDetectRadius || horiz >= WardenSmellDetectRadius {
			continue
		}
		distSq := dx*dx + dy*dy + dz*dz
		if distSq < bestDistSq {
			bestDistSq = distSq
			entityID = snap.EntityID
			player = p
			tx, ty, tz = snap.X, snap.Y, snap.Z
		}
	}
	if entityID != 0 {
		return entityID, player, tx, ty, tz
	}

	// Only if no valid player is within 24 blocks, check non-Warden mobs.
	if s.entities != nil {
		for _, ent := range s.entities.AppendAll(nil) {
			if ent.ID == wardenID || ent.IsItem() || ent.IsExperienceOrb() ||
				IsDecorationEntity(ent.TypeName) || ent.TypeName == EntityTypeFishingBobber ||
				ent.TypeName == EntityTypeArmorStand ||
				canonicalResourceName(ent.TypeName) == MobTypeWarden {
				continue
			}
			if ent.EffectiveDimension() != normDim || s.MobHealth(ent.ID) <= 0 {
				continue
			}
			dx := ent.X - wx
			dy := math.Abs(ent.Y - wy)
			dz := ent.Z - wz
			horiz := math.Hypot(dx, dz)
			if dy >= WardenSmellDetectRadius || horiz >= WardenSmellDetectRadius {
				continue
			}
			distSq := dx*dx + dy*dy + dz*dz
			if distSq < bestDistSq {
				bestDistSq = distSq
				entityID = ent.ID
				player = nil
				tx, ty, tz = ent.X, ent.Y, ent.Z
			}
		}
	}
	return entityID, player, tx, ty, tz
}

// PulseWardenDarkness applies minecraft:darkness (260 ticks = 13s) to all
// survival/adventure players within 20 blocks of (wx, wy, wz) in dim.
func (s *Server) PulseWardenDarkness(dim string, wx, wy, wz float64) int {
	if s == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	rSq := WardenDarknessPulseRadius * WardenDarknessPulseRadius
	affected := 0

	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		snap := p.Snapshot()
		if world.NormalizeDimension(snap.Dimension) != normDim {
			continue
		}
		if snap.GameMode != GameModeSurvival && snap.GameMode != GameModeAdventure {
			continue
		}
		dx := snap.X - wx
		dy := snap.Y - wy
		dz := snap.Z - wz
		if dx*dx+dy*dy+dz*dz > rSq {
			continue
		}
		s.ApplyPlayerEffect(p, StatusEffectInstance{
			ID:            EffectDarkness,
			Amplifier:     0,
			Duration:      WardenDarknessEffectDurationTicks,
			Ambient:       false,
			ShowParticles: false,
			ShowIcon:      true,
		})
		affected++
	}
	return affected
}

func (s *Server) pruneInvalidWardenSuspectsLocked(st *WardenState) {
	if st == nil || len(st.Suspects) == 0 {
		return
	}
	for id, entry := range st.Suspects {
		if entry == nil || entry.Anger <= 0 {
			delete(st.Suspects, id)
			continue
		}
		if entry.IsPlayer {
			p := s.playerByEntityID(id)
			if p == nil || p.IsDead() {
				delete(st.Suspects, id)
				continue
			}
			pSnap := p.Snapshot()
			if world.NormalizeDimension(pSnap.Dimension) != st.Dimension ||
				pSnap.GameMode == GameModeCreative || pSnap.GameMode == GameModeSpectator {
				delete(st.Suspects, id)
				continue
			}
			entry.LastKnownX = pSnap.X
			entry.LastKnownY = pSnap.Y
			entry.LastKnownZ = pSnap.Z
		} else if s.entities != nil {
			ent := s.entities.Get(id)
			if ent == nil || ent.EffectiveDimension() != st.Dimension || s.MobHealth(id) <= 0 {
				delete(st.Suspects, id)
				continue
			}
			entry.LastKnownX = ent.X
			entry.LastKnownY = ent.Y
			entry.LastKnownZ = ent.Z
		}
	}
}
