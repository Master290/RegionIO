package server

import (
	"math"

	"regionio/internal/world"
)

// SculkSensorComparatorSignalAt returns the vanilla 26.1.2 comparator output
// (`SculkSensorBlock.getAnalogOutputSignal`) at (x, y, z) in dim:
// `last_vibration_frequency` (`1..15`) ONLY when `sculk_sensor_phase == "active"`,
// and `0` during `"cooldown"` or `"inactive"`.
func (s *Server) SculkSensorComparatorSignalAt(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	s.syncSculkFromWorldCaches()
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache != nil {
		phase, _, _, _, _, ok := ParseSculkSensorState(cache.GetBlock(x, y, z))
		if !ok || phase != SculkSensorPhaseActive {
			return 0
		}
	}
	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	be := st.sensors[makeBrewingKey(normDim, x, y, z)]
	freq := 0
	if be != nil {
		if cache == nil && be.Phase != SculkSensorPhaseActive {
			st.mu.Unlock()
			return 0
		}
		freq = be.LastVibrationFrequency
	}
	st.mu.Unlock()
	if freq == 0 && cache != nil {
		return cache.SculkSensorComparatorSignalAt(x, y, z)
	}
	if freq < 0 {
		return 0
	}
	if freq > world.MaxRedstonePower {
		return world.MaxRedstonePower
	}
	return freq
}

// SculkSensorLastFrequency returns the persisted `last_vibration_frequency` (0..15)
// stored in the sculk sensor block entity at (x, y, z) in dim across all phases.
func (s *Server) SculkSensorLastFrequency(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	s.syncSculkFromWorldCaches()
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache != nil && !IsSculkSensorBlock(cache.GetBlock(x, y, z)) {
		return 0
	}
	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	be := st.sensors[makeBrewingKey(normDim, x, y, z)]
	freq := 0
	if be != nil {
		freq = be.LastVibrationFrequency
	}
	st.mu.Unlock()
	if freq == 0 && cache != nil {
		if ws, ok := cache.GetWorldSculkSensorState(x, y, z); ok {
			freq = ws.LastVibrationFrequency
		}
	}
	if freq < 0 {
		return 0
	}
	if freq > world.MaxRedstonePower {
		return world.MaxRedstonePower
	}
	return freq
}

// SetSculkSensorLastFrequency sets the `last_vibration_frequency` (0..15) of the
// sculk sensor at (x, y, z) in dim and updates adjacent comparators.
func (s *Server) SetSculkSensorLastFrequency(dim string, x, y, z, freq int) {
	if s == nil {
		return
	}
	s.syncSculkFromWorldCaches()
	if freq < 0 {
		freq = 0
	} else if freq > 15 {
		freq = 15
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)

	phase := SculkSensorPhaseInactive
	power := 0
	calibrated := false
	if cache != nil {
		if ph, pw, _, cal, _, ok := ParseSculkSensorState(cache.GetBlock(x, y, z)); ok {
			phase = ph
			power = pw
			calibrated = cal
		}
	}

	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	key := makeBrewingKey(normDim, x, y, z)
	be := st.sensors[key]
	if be == nil {
		be = &SculkSensorBlockEntity{
			Dimension:  normDim,
			X:          x,
			Y:          y,
			Z:          z,
			Calibrated: calibrated,
			Phase:      phase,
			Power:      power,
			Listener:   world.NewVibrationSystemData(),
		}
		st.sensors[key] = be
	}
	be.LastVibrationFrequency = freq
	beSnapshot := *be
	beSnapshot.Listener = be.Listener.Clone()
	st.mu.Unlock()

	if cache != nil {
		pushSensorToWorldCache(cache, &beSnapshot)
		res := cache.UpdateComparatorsAround(x, y, z)
		if len(res.Changes) > 0 {
			s.broadcastDimensionBlockChanges(normDim, cache, res.Changes, res.LightChanged)
		}
	}
	_ = s.SaveSculk()
}

// --- Game Event Emission & Vibration System ---

// isSneakIgnoredVibrationEvent matches `#minecraft:ignore_vibrations_sneaking` in 26.1.2.jar:
// hit_ground, projectile_shoot, step, swim, item_interact_start, item_interact_finish.
func isSneakIgnoredVibrationEvent(canonicalEvent string) bool {
	switch canonicalEvent {
	case GameEventStep, GameEventSwim, GameEventHitGround,
		GameEventProjectileShoot, GameEventItemInteractStart, GameEventItemInteractFinish:
		return true
	default:
		return false
	}
}

// EmitGameEvent dispatches a vanilla 26.1.2 game event at (x, y, z) in dim.
// It evaluates `#minecraft:vibrations` / `#minecraft:shrieker_can_listen` /
// `#minecraft:warden_can_listen`, `#minecraft:dampens_vibrations`,
// `#minecraft:ignore_vibrations_sneaking` (granting `minecraft:adventure/avoid_vibration`),
// integer `BlockPos.distSqr <= radius^2` listener range, `#minecraft:occludes_vibration_signals`
// 6-ray wool occlusion, calibrated sculk sensor `getBackSignal` filtering, and
// `VibrationSelector` same-tick candidate selection.
func (s *Server) EmitGameEvent(dim string, event string, x, y, z float64, source VibrationSource) int {
	return s.emitGameEventInternal(dim, event, x, y, z, source, nil)
}

func (s *Server) emitGameEventInternal(
	dim string,
	event string,
	x, y, z float64,
	source VibrationSource,
	excludeSensor *brewingKey,
) int {
	if s == nil {
		return 0
	}
	s.syncSculkFromWorldCaches()
	s.EnsureWardenSummonHook()

	srcID := source.EntityID
	if srcID == 0 && source.Player != nil {
		srcID = source.Player.EntityID
	} else if source.Player == nil && srcID != 0 {
		source.Player = s.playerByEntityID(srcID)
	}
	if srcID != 0 && s.IsWardenEntity(srcID) {
		return 0
	}

	var srcUUID [16]byte
	var hasSrcUUID bool
	if source.Player != nil {
		srcUUID = source.Player.Profile.UUID
		hasSrcUUID = true
	} else if srcID != 0 && s.entities != nil {
		if ent := s.entities.Get(srcID); ent != nil && ent.UUID != ([16]byte{}) {
			srcUUID = ent.UUID
			hasSrcUUID = true
		}
	}

	canonicalEv := canonicalGameEvent(event)
	freq := VibrationFrequency(canonicalEv)
	isTendrilsClicking := canonicalEv == GameEventSculkSensorTendrilsClicking
	isShriek := canonicalEv == GameEventShriek
	normDim := world.NormalizeDimension(dim)

	if freq <= 0 && !isTendrilsClicking {
		if excludeSensor == nil && isShriek {
			s.NotifyWardensOfVibration(VibrationEvent{
				Dimension:      normDim,
				Type:           canonicalEv,
				X:              x,
				Y:              y,
				Z:              z,
				SourceEntityID: srcID,
				Player:         source.Player,
				Sneaking:       source.Sneaking,
				BlockOrItemID:  source.BlockOrItemID,
			})
		}
		return 0
	}

	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return 0
	}

	// 1. Check `#minecraft:dampens_vibrations` (wool blocks & wool carpets):
	//    - Affected block state in `block_place`, `block_destroy`, `block_change`, or `ItemEntity` wool/carpet.
	//    - Stepping / landing on wool or wool carpet.
	if source.BlockOrItemID != "" && IsWoolOrCarpetName(source.BlockOrItemID) {
		return 0
	}
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))
	if canonicalEv == GameEventBlockPlace && IsWoolOrCarpetBlock(cache.GetBlock(bx, by, bz)) {
		return 0
	}
	if canonicalEv == GameEventStep || canonicalEv == GameEventHitGround {
		feetBelowY := int(math.Floor(y - 0.2))
		if IsWoolOrCarpetBlock(cache.GetBlock(bx, by, bz)) ||
			IsWoolOrCarpetBlock(cache.GetBlock(bx, feetBelowY, bz)) ||
			IsWoolOrCarpetBlock(cache.GetBlock(bx, by-1, bz)) {
			return 0
		}
	}

	// 2. Check `#minecraft:ignore_vibrations_sneaking`:
	if source.Sneaking && isSneakIgnoredVibrationEvent(canonicalEv) {
		if freq > 0 && source.Player != nil && s.hasUnoccludedSensorInRange(normDim, cache, x, y, z, freq) {
			s.TriggerAvoidVibration(source.Player)
		}
		return 0
	}

	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	currentTick := st.tickCounter

	scheduledCount := 0
	var updatedSensors []*SculkSensorBlockEntity
	var updatedShriekers []*SculkShriekerBlockEntity

	if isTendrilsClicking {
		// `#minecraft:shrieker_can_listen`: `SculkShriekerBlockEntity` listens within integer
		// `BlockPos.distSqr <= 64` (radius 8) when triggered by a non-spectator player!
		if source.Player != nil && source.Player.Snapshot().GameMode != GameModeSpectator {
			maxR := int(SculkShriekerRelayRadius)
			minY := by - maxR
			if minY < world.MinY {
				minY = world.MinY
			}
			maxY := by + maxR
			if maxY >= world.MinY+world.WorldHeight {
				maxY = world.MinY + world.WorldHeight - 1
			}
			rSqInt := maxR * maxR

			for sy := minY; sy <= maxY; sy++ {
				for sz := bz - maxR; sz <= bz+maxR; sz++ {
					for sx := bx - maxR; sx <= bx+maxR; sx++ {
						ibx, iby, ibz := sx-bx, sy-by, sz-bz
						if ibx*ibx+iby*iby+ibz*ibz > rSqInt {
							continue
						}
						canSummon, shrieking, _, ok := ParseSculkShriekerState(cache.GetBlock(sx, sy, sz))
						if !ok || shrieking {
							continue
						}
						key := makeBrewingKey(normDim, sx, sy, sz)
						be := st.shriekers[key]
						if be != nil && (be.ShriekingTicks > 0 || be.Listener.Current != nil) {
							continue
						}
						cx, cy, cz := float64(sx)+0.5, float64(sy)+0.5, float64(sz)+0.5
						if cache.IsVibrationOccluded(x, y, z, cx, cy, cz) {
							continue
						}
						dx, dy, dz := cx-x, cy-y, cz-z
						dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
						info := world.VibrationInfoData{
							GameEvent:      canonicalEv,
							Distance:       float32(dist),
							Pos:            [3]float64{x, y, z},
							HasSourceUUID:  hasSrcUUID,
							SourceUUID:     srcUUID,
							SourceEntityID: srcID,
						}
						if be == nil {
							be = &SculkShriekerBlockEntity{
								Dimension: normDim,
								X:         sx,
								Y:         sy,
								Z:         sz,
								CanSummon: canSummon,
								Listener:  world.NewVibrationSystemData(),
							}
							st.shriekers[key] = be
						}
						be.CanSummon = canSummon
						if be.Listener.Selector.AddCandidate(info, currentTick) {
							be.TargetPlayer = source.Player
							cp := *be
							cp.Listener = be.Listener.Clone()
							updatedShriekers = append(updatedShriekers, &cp)
							scheduledCount++
						}
					}
				}
			}
		}
	} else {
		// Standard `#minecraft:vibrations` (`freq` in `1..15`): scan sensors within radius 16.
		maxR := int(CalibratedSculkSensorRadius)
		minY := by - maxR
		if minY < world.MinY {
			minY = world.MinY
		}
		maxY := by + maxR
		if maxY >= world.MinY+world.WorldHeight {
			maxY = world.MinY + world.WorldHeight - 1
		}

		for sy := minY; sy <= maxY; sy++ {
			for sz := bz - maxR; sz <= bz+maxR; sz++ {
				for sx := bx - maxR; sx <= bx+maxR; sx++ {
					if excludeSensor != nil && excludeSensor.x == sx && excludeSensor.y == sy && excludeSensor.z == sz {
						continue
					}
					// `SculkSensorBlockEntity$VibrationUser.canReceiveVibration`: ignore self place/destroy!
					if (canonicalEv == GameEventBlockPlace || canonicalEv == GameEventBlockDestroy) &&
						bx == sx && by == sy && bz == sz {
						continue
					}
					bState := cache.GetBlock(sx, sy, sz)
					phase, power, _, calibrated, _, ok := ParseSculkSensorState(bState)
					if !ok || phase != SculkSensorPhaseInactive {
						continue
					}
					rInt := int(SculkSensorRadius)
					if calibrated {
						rInt = int(CalibratedSculkSensorRadius)
					}
					// `EuclideanGameEventListenerRegistry`: integer `BlockPos.distSqr <= radius * radius`!
					ibx, iby, ibz := sx-bx, sy-by, sz-bz
					if ibx*ibx+iby*iby+ibz*ibz > rInt*rInt {
						continue
					}

					key := makeBrewingKey(normDim, sx, sy, sz)
					be := st.sensors[key]
					if be != nil {
						ensureSensorListenerSynced(be)
						if be.Phase != SculkSensorPhaseInactive || be.Listener.Current != nil {
							continue
						}
					}

					if calibrated {
						if calFilter := cache.CalibratedSculkSensorInputPower(sx, sy, sz); calFilter > 0 && calFilter != freq {
							continue
						}
					}

					cx, cy, cz := float64(sx)+0.5, float64(sy)+0.5, float64(sz)+0.5
					if cache.IsVibrationOccluded(x, y, z, cx, cy, cz) {
						continue
					}

					dx, dy, dz := cx-x, cy-y, cz-z
					dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
					info := world.VibrationInfoData{
						GameEvent:      canonicalEv,
						Distance:       float32(dist),
						Pos:            [3]float64{x, y, z},
						HasSourceUUID:  hasSrcUUID,
						SourceUUID:     srcUUID,
						SourceEntityID: srcID,
					}

					if be == nil {
						be = &SculkSensorBlockEntity{
							Dimension:  normDim,
							X:          sx,
							Y:          sy,
							Z:          sz,
							Calibrated: calibrated,
							Phase:      phase,
							Power:      power,
							Listener:   world.NewVibrationSystemData(),
						}
						st.sensors[key] = be
					}
					be.Calibrated = calibrated
					if be.Listener.Selector.AddCandidate(info, currentTick) {
						s.syncSensorPendingFromListener(be, source.Player)
						cp := *be
						cp.Listener = be.Listener.Clone()
						updatedSensors = append(updatedSensors, &cp)
						scheduledCount++
					}
				}
			}
		}
	}
	st.mu.Unlock()

	for _, snap := range updatedSensors {
		pushSensorToWorldCache(cache, snap)
	}
	for _, snap := range updatedShriekers {
		pushShriekerToWorldCache(cache, snap)
	}

	if scheduledCount > 0 {
		_ = s.SaveSculk()
	}
	if excludeSensor == nil {
		s.NotifyWardensOfVibration(VibrationEvent{
			Dimension:      normDim,
			Type:           canonicalEv,
			X:              x,
			Y:              y,
			Z:              z,
			SourceEntityID: srcID,
			Player:         source.Player,
			Sneaking:       source.Sneaking,
			BlockOrItemID:  source.BlockOrItemID,
		})
	}
	return scheduledCount
}

func (s *Server) hasUnoccludedSensorInRange(dim string, cache *world.Cache, x, y, z float64, freq int) bool {
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))
	maxR := int(CalibratedSculkSensorRadius)
	minY := by - maxR
	if minY < world.MinY {
		minY = world.MinY
	}
	maxY := by + maxR
	if maxY >= world.MinY+world.WorldHeight {
		maxY = world.MinY + world.WorldHeight - 1
	}

	for sy := minY; sy <= maxY; sy++ {
		for sz := bz - maxR; sz <= bz+maxR; sz++ {
			for sx := bx - maxR; sx <= bx+maxR; sx++ {
				bState := cache.GetBlock(sx, sy, sz)
				phase, _, _, calibrated, _, ok := ParseSculkSensorState(bState)
				if !ok || phase != SculkSensorPhaseInactive {
					continue
				}
				rInt := int(SculkSensorRadius)
				if calibrated {
					rInt = int(CalibratedSculkSensorRadius)
				}
				ibx, iby, ibz := sx-bx, sy-by, sz-bz
				if ibx*ibx+iby*iby+ibz*ibz > rInt*rInt {
					continue
				}
				if calibrated {
					if calFilter := cache.CalibratedSculkSensorInputPower(sx, sy, sz); calFilter > 0 && calFilter != freq {
						continue
					}
				}
				cx, cy, cz := float64(sx)+0.5, float64(sy)+0.5, float64(sz)+0.5
				if !cache.IsVibrationOccluded(x, y, z, cx, cy, cz) {
					return true
				}
			}
		}
	}
	return false
}

type resonanceEmission struct {
	dim        string
	x, y, z    float64
	freq       int
	player     *PlayerSession
	entityID   int32
	fromSensor brewingKey
}

type tendrilsClickEmission struct {
	dim        string
	sx, sy, sz int
	player     *PlayerSession
	entityID   int32
}

func (s *Server) tickSingleSculkSensor(k brewingKey, currentTick int64) (changed bool, resonances []resonanceEmission, click *tendrilsClickEmission) {
	cache := s.DimensionChunks(k.dim)
	if cache == nil {
		return false, nil, nil
	}
	bState := cache.GetBlock(k.x, k.y, k.z)
	curPhase, _, waterlogged, calibrated, facing, ok := ParseSculkSensorState(bState)
	if !ok {
		st := s.sculkState()
		st.mu.Lock()
		delete(st.sensors, k)
		st.mu.Unlock()
		cache.DeleteWorldSculkSensorState(k.x, k.y, k.z)
		res := cache.UpdateComparatorsAround(k.x, k.y, k.z)
		if len(res.Changes) > 0 {
			s.broadcastDimensionBlockChanges(k.dim, cache, res.Changes, res.LightChanged)
		}
		return true, nil, nil
	}

	st := s.sculkState()
	st.mu.Lock()
	be := st.sensors[k]
	if be == nil {
		st.mu.Unlock()
		return false, nil, nil
	}
	be.Calibrated = calibrated
	if be.Phase == "" || be.Phase != curPhase {
		be.Phase = curPhase
	}
	ensureSensorListenerSynced(be)

	var (
		nextPhase      = be.Phase
		nextPower      = be.Power
		updateBlock    bool
		playClickStart bool
		playClickStop  bool
		activatedFreq  int
		activatedBy    *PlayerSession
		activatedEntID int32
		beSnapshot     SculkSensorBlockEntity
	)

	// 1. `VibrationSystem$Ticker.tick`: promote `VibrationSelector` candidate when `Current == nil`,
	//    and advance in-flight `TravelTimeInTicks`!
	if be.Listener.Current == nil {
		if cand, ok := be.Listener.Selector.ChosenCandidate(currentTick); ok {
			be.Listener.Current = cand
			be.Listener.TravelTimeInTicks = int(math.Floor(float64(cand.Distance)))
			be.Listener.Selector.StartOver()
			changed = true
		}
	}
	if be.Listener.Current != nil {
		if be.Listener.TravelTimeInTicks > 0 {
			be.Listener.TravelTimeInTicks--
			changed = true
		}
		if be.Listener.TravelTimeInTicks <= 0 {
			vib := be.Listener.Current
			var prevPlayer *PlayerSession
			var prevEntID int32
			if be.Pending != nil {
				prevPlayer = be.Pending.Player
				prevEntID = be.Pending.EntityID
			}
			be.Listener.Current = nil
			be.Listener.TravelTimeInTicks = 0
			be.Pending = nil
			changed = true

			// Re-validate `canReceiveVibration` on arrival (`phase == inactive` & calibrated filter):
			canActivate := curPhase == SculkSensorPhaseInactive
			freq := VibrationFrequency(vib.GameEvent)
			if canActivate && calibrated {
				if calFilter := cache.CalibratedSculkSensorInputPower(k.x, k.y, k.z); calFilter > 0 && calFilter != freq {
					canActivate = false
				}
			}
			if canActivate && freq > 0 {
				// `VibrationSystem$User.receiveVibration`: power uses integer BlockPos distance!
				vbx := int(math.Floor(vib.Pos[0]))
				vby := int(math.Floor(vib.Pos[1]))
				vbz := int(math.Floor(vib.Pos[2]))
				dbx, dby, dbz := vbx-k.x, vby-k.y, vbz-k.z
				blockDist := float64(float32(math.Sqrt(float64(dbx*dbx + dby*dby + dbz*dbz))))
				maxR := SculkSensorRadius
				if calibrated {
					maxR = CalibratedSculkSensorRadius
				}
				nextPower = SculkSensorSignalForDistance(blockDist, maxR)
				nextPhase = SculkSensorPhaseActive
				if calibrated {
					be.PhaseTicks = CalibratedSculkSensorActiveTicks
				} else {
					be.PhaseTicks = SculkSensorActiveTicks
				}
				be.Phase = nextPhase
				be.Power = nextPower
				be.LastVibrationFrequency = freq
				updateBlock = true
				playClickStart = !waterlogged
				activatedFreq = freq
				activatedBy = s.resolveVibrationPlayer(vib, prevPlayer)
				activatedEntID = vib.SourceEntityID
				if activatedEntID == 0 {
					activatedEntID = prevEntID
				}
				if activatedEntID == 0 && activatedBy != nil {
					activatedEntID = activatedBy.EntityID
				}
			}
		} else {
			s.syncSensorPendingFromListener(be, nil)
		}
	} else {
		// 2. Scheduled block tick for `ACTIVE -> COOLDOWN` (`30` / `10` ticks) and `COOLDOWN -> INACTIVE` (`10` ticks):
		switch curPhase {
		case SculkSensorPhaseActive:
			be.PhaseTicks--
			changed = true
			if be.PhaseTicks <= 0 {
				nextPhase = SculkSensorPhaseCooldown
				nextPower = 0
				be.Phase = nextPhase
				be.PhaseTicks = SculkSensorCooldownTicks
				be.Power = 0
				updateBlock = true
			}
		case SculkSensorPhaseCooldown:
			be.PhaseTicks--
			changed = true
			if be.PhaseTicks <= 0 {
				nextPhase = SculkSensorPhaseInactive
				nextPower = 0
				be.Phase = nextPhase
				be.PhaseTicks = 0
				be.Power = 0
				updateBlock = true
				// Vanilla `SculkSensorBlock.tick` (`sculk_javap.txt:2461-2481`):
				// `SCULK_CLICKING_STOP` plays on `COOLDOWN -> INACTIVE` when `!waterlogged`!
				playClickStop = !waterlogged
			}
		}
	}

	beSnapshot = *be
	beSnapshot.Listener = be.Listener.Clone()
	st.mu.Unlock()

	if changed {
		pushSensorToWorldCache(cache, &beSnapshot)
	}

	if updateBlock {
		s.BindNoteBlockAndJukeboxRedstone(k.dim)
		var targetState uint16
		if calibrated {
			targetState = CalibratedSculkSensorBlockState(facing, nextPhase, nextPower, waterlogged)
		} else {
			targetState = SculkSensorBlockState(nextPhase, nextPower, waterlogged)
		}
		_, res := cache.ApplySculkSensorRedstoneState(k.x, k.y, k.z, targetState)
		compRes := cache.UpdateComparatorsAround(k.x, k.y, k.z)
		res.Changes = append(res.Changes, compRes.Changes...)
		if len(res.Changes) > 0 {
			s.broadcastDimensionBlockChanges(k.dim, cache, res.Changes, res.LightChanged)
		}
	}

	cx := int32(k.x >> 4)
	cz := int32(k.z >> 4)
	if playClickStart {
		s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundSculkSensorClicking, SoundSourceBlocks, float64(k.x)+0.5, float64(k.y)+0.5, float64(k.z)+0.5, 1.0, 1.0, 0))
	} else if playClickStop {
		s.BroadcastDimensionChunk(k.dim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(SoundSculkSensorClickingStop, SoundSourceBlocks, float64(k.x)+0.5, float64(k.y)+0.5, float64(k.z)+0.5, 1.0, 1.0, 0))
	}

	if activatedFreq > 0 {
		for _, am := range cache.FindAdjacentAmethystBlocks(k.x, k.y, k.z) {
			ax, ay, az := am[0], am[1], am[2]
			s.BroadcastDimensionChunk(k.dim, int32(ax>>4), int32(az>>4), PlaySoundPacketID,
				EncodeSoundPacket(SoundAmethystBlockResonate, SoundSourceBlocks, float64(ax)+0.5, float64(ay)+0.5, float64(az)+0.5, 1.0, 1.0, 0))
			resonances = append(resonances, resonanceEmission{
				dim:        k.dim,
				x:          float64(ax) + 0.5,
				y:          float64(ay) + 0.5,
				z:          float64(az) + 0.5,
				freq:       activatedFreq,
				player:     activatedBy,
				entityID:   activatedEntID,
				fromSensor: k,
			})
		}
		click = &tendrilsClickEmission{
			dim:      k.dim,
			sx:       k.x,
			sy:       k.y,
			sz:       k.z,
			player:   activatedBy,
			entityID: activatedEntID,
		}
	}

	return changed, resonances, click
}

// StepOnSculkSensor handles an entity or player stepping directly on top of a
// `minecraft:sculk_sensor` or `minecraft:calibrated_sculk_sensor` at (x, y, z)
// (`SculkSensorBlock.stepOn` in vanilla 26.1.2):
//   - If `sneaking` (or `session.IsSneaking()`) is true, suppresses activation
//     and grants `minecraft:adventure/avoid_vibration` ("Sneak 100") to `session`.
//   - Otherwise immediately activates an `inactive` sensor with `power=15` and
//     `last_vibration_frequency=1` (`minecraft:step`), emitting amethyst resonance
//     and `minecraft:sculk_sensor_tendrils_clicking`.
func (s *Server) StepOnSculkSensor(session *PlayerSession, entityID int32, x, y, z int, sneaking bool) bool {
	if s == nil {
		return false
	}
	s.syncSculkFromWorldCaches()
	if session != nil && session.IsSneaking() {
		sneaking = true
	}
	if entityID == 0 && session != nil {
		entityID = session.EntityID
	}
	if entityID != 0 && s.IsWardenEntity(entityID) {
		return false
	}
	dim := world.DimensionOverworld
	if session != nil && session.Dimension() != "" {
		dim = session.Dimension()
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return false
	}
	bState := cache.GetBlock(x, y, z)
	phase, _, waterlogged, calibrated, facing, ok := ParseSculkSensorState(bState)
	if !ok || phase != SculkSensorPhaseInactive {
		return false
	}
	if calibrated {
		if calFilter := cache.CalibratedSculkSensorInputPower(x, y, z); calFilter > 0 && calFilter != 1 {
			return false
		}
	}
	if sneaking {
		if session != nil {
			s.TriggerAvoidVibration(session)
		}
		return false
	}

	s.EnsureWardenSummonHook()
	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	key := makeBrewingKey(normDim, x, y, z)
	be := st.sensors[key]
	if be != nil && be.Phase != SculkSensorPhaseInactive {
		st.mu.Unlock()
		return false
	}
	if be == nil {
		be = &SculkSensorBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
			Listener:  world.NewVibrationSystemData(),
		}
		st.sensors[key] = be
	}
	be.Calibrated = calibrated
	be.Phase = SculkSensorPhaseActive
	if calibrated {
		be.PhaseTicks = CalibratedSculkSensorActiveTicks
	} else {
		be.PhaseTicks = SculkSensorActiveTicks
	}
	be.Power = world.MaxRedstonePower
	be.LastVibrationFrequency = 1
	be.Pending = nil
	beSnapshot := *be
	beSnapshot.Listener = be.Listener.Clone()
	st.mu.Unlock()

	pushSensorToWorldCache(cache, &beSnapshot)

	s.BindNoteBlockAndJukeboxRedstone(normDim)
	var targetState uint16
	if calibrated {
		targetState = CalibratedSculkSensorBlockState(facing, SculkSensorPhaseActive, world.MaxRedstonePower, waterlogged)
	} else {
		targetState = SculkSensorBlockState(SculkSensorPhaseActive, world.MaxRedstonePower, waterlogged)
	}
	_, res := cache.ApplySculkSensorRedstoneState(x, y, z, targetState)
	compRes := cache.UpdateComparatorsAround(x, y, z)
	res.Changes = append(res.Changes, compRes.Changes...)
	if len(res.Changes) > 0 {
		s.broadcastDimensionBlockChanges(normDim, cache, res.Changes, res.LightChanged)
	}
	if !waterlogged {
		s.BroadcastDimensionChunk(normDim, int32(x>>4), int32(z>>4), PlaySoundPacketID,
			EncodeSoundPacket(SoundSculkSensorClicking, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
	}
	for _, am := range cache.FindAdjacentAmethystBlocks(x, y, z) {
		ax, ay, az := am[0], am[1], am[2]
		s.BroadcastDimensionChunk(normDim, int32(ax>>4), int32(az>>4), PlaySoundPacketID,
			EncodeSoundPacket(SoundAmethystBlockResonate, SoundSourceBlocks, float64(ax)+0.5, float64(ay)+0.5, float64(az)+0.5, 1.0, 1.0, 0))
		from := key
		s.emitGameEventInternal(normDim, ResonateGameEvent(1), float64(ax)+0.5, float64(ay)+0.5, float64(az)+0.5, VibrationSource{
			Player:   session,
			EntityID: entityID,
		}, &from)
	}
	s.emitGameEventInternal(normDim, GameEventSculkSensorTendrilsClicking,
		float64(x)+0.5, float64(y)+0.5, float64(z)+0.5,
		VibrationSource{
			Player:   session,
			EntityID: entityID,
		}, nil)
	_ = s.SaveSculk()
	return true
}
