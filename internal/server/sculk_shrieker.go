package server

import (
	"math"

	"regionio/internal/world"
)

// SetWardenSummonHook registers Agent A's callback to spawn a `minecraft:warden`
// when a `sculk_shrieker` with `can_summon=true` reaches player warning level 4.
func (s *Server) SetWardenSummonHook(fn WardenSummonHookFunc) {
	if s == nil {
		return
	}
	st := s.sculkState()
	st.mu.Lock()
	st.wardenSummonHook = fn
	st.wardenHooksReady.Store(st.wardenSummonHook != nil && st.wardenPresentHook != nil)
	st.mu.Unlock()
}

// SetWardenPresentHook registers Agent A's predicate to check if a Warden is
// already within `radius` (48) blocks of a shrieker, suppressing duplicate summons.
func (s *Server) SetWardenPresentHook(fn WardenPresentPredicateFunc) {
	if s == nil {
		return
	}
	st := s.sculkState()
	st.mu.Lock()
	st.wardenPresentHook = fn
	st.wardenHooksReady.Store(st.wardenSummonHook != nil && st.wardenPresentHook != nil)
	st.mu.Unlock()
}

// PlayerWarningLevel returns session's current sculk shrieker warning level (0..4).
func (session *PlayerSession) PlayerWarningLevel() int {
	if session == nil {
		return 0
	}
	tr := getPlayerWardenTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.WarningLevel
}

// SetPlayerWarningLevel sets session's sculk shrieker warning level (clamped to 0..4).
func (session *PlayerSession) SetPlayerWarningLevel(level int) {
	if session == nil {
		return
	}
	if level < 0 {
		level = 0
	} else if level > WardenWarningMaxLevel {
		level = WardenWarningMaxLevel
	}
	tr := getPlayerWardenTracker(session)
	tr.mu.Lock()
	tr.WarningLevel = level
	tr.active.Store(tr.WarningLevel > 0 || tr.CooldownTicks > 0)
	tr.mu.Unlock()
}

// PlayerWardenTrackerSnapshot returns a copy of session's warning level, cooldown
// ticks, and ticks since last warning.
func (session *PlayerSession) PlayerWardenTrackerSnapshot() (warningLevel, cooldownTicks, ticksSinceLastWarning int) {
	if session == nil {
		return 0, 0, 0
	}
	tr := getPlayerWardenTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.WarningLevel, tr.CooldownTicks, tr.TicksSinceLastWarning
}

// SetPlayerWardenTrackerState restores session's warning level, cooldown ticks,
// and ticks since last warning.
func (session *PlayerSession) SetPlayerWardenTrackerState(warningLevel, cooldownTicks, ticksSinceLastWarning int) {
	if session == nil {
		return
	}
	if warningLevel < 0 {
		warningLevel = 0
	} else if warningLevel > WardenWarningMaxLevel {
		warningLevel = WardenWarningMaxLevel
	}
	if cooldownTicks < 0 {
		cooldownTicks = 0
	}
	if ticksSinceLastWarning < 0 {
		ticksSinceLastWarning = 0
	}
	tr := getPlayerWardenTracker(session)
	tr.mu.Lock()
	tr.WarningLevel = warningLevel
	tr.CooldownTicks = cooldownTicks
	tr.TicksSinceLastWarning = ticksSinceLastWarning
	tr.active.Store(tr.WarningLevel > 0 || tr.CooldownTicks > 0)
	tr.mu.Unlock()
}

func (s *Server) tickPlayerWardenTrackers() {
	var stackBuf [16]*PlayerWardenTracker
	activeTrackers := stackBuf[:0]

	s.playersMu.RLock()
	for _, sess := range s.players {
		if sess == nil {
			continue
		}
		v, ok := playerWardenTrackers.Load(sess)
		if !ok {
			continue
		}
		tr := v.(*PlayerWardenTracker)
		if tr.active.Load() {
			activeTrackers = append(activeTrackers, tr)
		}
	}
	s.playersMu.RUnlock()

	for _, tr := range activeTrackers {
		tr.mu.Lock()
		if tr.CooldownTicks > 0 {
			tr.CooldownTicks--
		}
		if tr.WarningLevel > 0 {
			tr.TicksSinceLastWarning++
			if tr.TicksSinceLastWarning >= WardenWarningDecayTicks {
				tr.WarningLevel--
				tr.TicksSinceLastWarning = 0
			}
		} else {
			tr.TicksSinceLastWarning = 0
		}
		tr.active.Store(tr.WarningLevel > 0 || tr.CooldownTicks > 0)
		tr.mu.Unlock()
	}
}

// StepOnSculkShrieker triggers a `minecraft:sculk_shrieker` at (x, y, z) when
// session steps directly on top of it (`SculkShriekerBlock.stepOn`):
//   - If sneaking, suppresses activation and grants `minecraft:adventure/avoid_vibration` ("Sneak 100").
//   - Otherwise calls `TriggerSculkShriekerAt` immediately (0 travel delay).
func (s *Server) StepOnSculkShrieker(session *PlayerSession, x, y, z int) bool {
	if s == nil || session == nil {
		return false
	}
	if session.IsSneaking() {
		s.TriggerAvoidVibration(session)
		return false
	}
	dim := session.Dimension()
	if dim == "" {
		dim = world.DimensionOverworld
	}
	return s.TriggerSculkShriekerAt(dim, x, y, z, session)
}

// TriggerSculkShriekerAt activates a `minecraft:sculk_shrieker` at (x, y, z) in dim
// (`SculkShriekerBlockEntity.tryShriek` in vanilla 26.1.2):
//   - Requires a non-spectator `player` and `shrieking == false`.
//   - When `can_summon == true`, evaluates `WardenSpawnTracker.tryWarn` (checking
//     the 48-block Warden-present hook and 200-tick warning cooldown; if on cooldown,
//     returns `false` without shrieking) and stores `warning_level` (`1..4`) on the
//     block entity.
//   - Sets `shrieking = true` for `90` ticks, plays `block.sculk_shrieker.shriek`,
//     and emits `minecraft:shriek`. At tick `90` (`tryRespond`, or on break if broken
//     mid-shriek), applies `Darkness` (`260` ticks, radius `40`) and summons a Warden
//     if `warning_level >= 4`.
func (s *Server) TriggerSculkShriekerAt(dim string, x, y, z int, player *PlayerSession) bool {
	if s == nil || player == nil {
		return false
	}
	s.syncSculkFromWorldCaches()
	if player.Snapshot().GameMode == GameModeSpectator {
		return false
	}
	st := s.sculkState()
	if !st.wardenHooksReady.Load() {
		s.EnsureWardenSummonHook()
	}
	normDim := normalizeSculkDim(dim)
	cache := s.sculkDimensionCache(normDim)
	if cache == nil {
		return false
	}
	canSummon, shrieking, waterlogged, ok := ParseSculkShriekerState(cache.GetBlock(x, y, z))
	if !ok || shrieking {
		return false
	}

	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	key := makeBrewingKey(normDim, x, y, z)
	be := st.shriekers[key]
	if be != nil && be.ShriekingTicks > 0 {
		st.mu.Unlock()
		return false
	}
	presentHook := st.wardenPresentHook
	st.mu.Unlock()

	sx, sy, sz := float64(x)+0.5, float64(y)+0.5, float64(z)+0.5
	newWarningLevel := 0
	wardenAlreadyPresent := false
	if canSummon {
		if presentHook != nil && presentHook(normDim, sx, sy, sz, WardenWarningCopyRadius) {
			wardenAlreadyPresent = true
			newWarningLevel = 0
		} else {
			lvl, incremented := s.tryIncrementPlayerWarningLevel(normDim, x, y, z, player)
			if !incremented {
				return false
			}
			newWarningLevel = lvl
		}
	}

	st.mu.Lock()
	be = st.shriekers[key]
	if be == nil {
		be = &SculkShriekerBlockEntity{
			Dimension: normDim,
			X:         x,
			Y:         y,
			Z:         z,
			Listener:  world.NewVibrationSystemData(),
		}
		st.shriekers[key] = be
	}
	be.CanSummon = canSummon
	if canSummon {
		be.WarningLevel = newWarningLevel
	}
	be.ShriekingTicks = SculkShriekerDurationTicks
	be.CooldownTicks = 0
	be.TargetPlayer = player
	ws := world.WorldSculkShriekerState{
		X:              be.X,
		Y:              be.Y,
		Z:              be.Z,
		WarningLevel:   be.WarningLevel,
		ShriekingTicks: be.ShriekingTicks,
		Listener:       be.Listener.Clone(),
	}
	st.mu.Unlock()

	cache.SetWorldSculkShriekerState(ws)

	nextState := SculkShriekerBlockState(canSummon, true, waterlogged)
	if valid, lightChunks := cache.SetBlockWithLight(x, y, z, nextState); valid {
		s.broadcastBlockAndLightUpdate(x, y, z, nextState, lightChunks)
	} else {
		cache.SetBlock(x, y, z, nextState)
	}

	if s.hasConnectedPlayers() {
		cx := int32(x >> 4)
		cz := int32(z >> 4)
		if !waterlogged {
			s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundSculkShriekerShriek, SoundSourceBlocks, sx, sy, sz, 2.0, 1.0, 0))
		}
		if wardenAlreadyPresent {
			s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundWardenListeningAngry, SoundSourceHostile, sx, sy, sz, 10.0, 1.0, 0))
		}
	}

	// Emit `minecraft:shriek` (`warden_can_listen`).
	s.EmitGameEvent(normDim, GameEventShriek, sx, sy, sz, VibrationSource{
		Player: player,
	})

	_ = s.SaveSculk()
	return true
}

func (s *Server) tryRespondSculkShrieker(dim string, x, y, z, warningLevel int, targetPlayer *PlayerSession) {
	if s == nil || warningLevel <= 0 {
		return
	}
	normDim := normalizeSculkDim(dim)
	st := s.sculkState()
	st.mu.Lock()
	summonHook := st.wardenSummonHook
	st.mu.Unlock()

	sx, sy, sz := float64(x)+0.5, float64(y)+0.5, float64(z)+0.5
	cx, cz := int32(x>>4), int32(z>>4)

	summoned := false
	if warningLevel >= WardenWarningMaxLevel && summonHook != nil {
		spawnX, spawnY, spawnZ, found := s.FindWardenSpawnPosition(normDim, x, y, z)
		if !found {
			spawnX, spawnY, spawnZ = sx, float64(y)+1.0, sz
		}
		summoned = summonHook(normDim, spawnX, spawnY, spawnZ, x, y, z, targetPlayer)
	}
	if !summoned && s.hasConnectedPlayers() {
		switch warningLevel {
		case 1:
			s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundWardenNearbyClose, SoundSourceHostile, sx, sy, sz, 5.0, 1.0, 0))
		case 2:
			s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundWardenNearbyCloser, SoundSourceHostile, sx, sy, sz, 5.0, 1.0, 0))
		case 3:
			s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundWardenNearbyClosest, SoundSourceHostile, sx, sy, sz, 5.0, 1.0, 0))
		default:
			s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket(SoundWardenListeningAngry, SoundSourceHostile, sx, sy, sz, 10.0, 1.0, 0))
		}
	}
	s.applySculkShriekerDarkness(normDim, sx, sy, sz)
}

// ResolvePlayerPlacedSculkShriekerState returns the block state for a player-placed
// `minecraft:sculk_shrieker` (`can_summon=false, shrieking=false`), which never
// summons Wardens when placed by a player.
func ResolvePlayerPlacedSculkShriekerState(waterlogged bool) uint16 {
	return SculkShriekerBlockState(false, false, waterlogged)
}

// OnBreakSculkShriekerAt cleans up runtime state when a `minecraft:sculk_shrieker`
// at (x, y, z) in dim is broken, and if it was broken mid-shriek (`shrieking=true`)
// with `can_summon=true` and `warning_level > 0`, runs `tryRespond` (`SculkShriekerBlock.affectNeighborsAfterRemoval`).
func (s *Server) OnBreakSculkShriekerAt(dim string, x, y, z int, brokenState uint16) {
	if s == nil {
		return
	}
	s.syncSculkFromWorldCaches()
	normDim := normalizeSculkDim(dim)
	key := makeBrewingKey(normDim, x, y, z)
	st := s.sculkState()
	st.mu.Lock()
	s.ensureSculkLoadedLocked(st)
	be := st.shriekers[key]
	delete(st.shriekers, key)
	st.mu.Unlock()
	if cache := s.sculkDimensionCache(normDim); cache != nil {
		cache.DeleteWorldSculkShriekerState(x, y, z)
	}
	canSummon, shrieking, _, ok := ParseSculkShriekerState(brokenState)
	if be != nil && (shrieking || be.ShriekingTicks > 0) && (canSummon || be.CanSummon) && be.WarningLevel > 0 {
		s.tryRespondSculkShrieker(normDim, x, y, z, be.WarningLevel, be.TargetPlayer)
	} else if ok && shrieking && canSummon && be != nil && be.WarningLevel > 0 {
		s.tryRespondSculkShrieker(normDim, x, y, z, be.WarningLevel, be.TargetPlayer)
	}
	_ = s.SaveSculk()
}

func (s *Server) tryIncrementPlayerWarningLevel(dim string, sx, sy, sz int, player *PlayerSession) (int, bool) {
	if player == nil {
		return 0, false
	}
	tr := getPlayerWardenTracker(player)
	tr.mu.Lock()
	if tr.CooldownTicks > 0 {
		lvl := tr.WarningLevel
		tr.mu.Unlock()
		return lvl, false
	}
	baseLevel := tr.WarningLevel
	tr.mu.Unlock()

	// `WardenSpawnTracker.tryWarn`: search alive non-spectator players within 16 blocks (`PLAYER_SEARCH_RADIUS`),
	// copy highest warning level, increment by 1, and copy updated tracker to all nearby players within 16 blocks!
	var sessBuf [16]*PlayerSession
	sessions := sessBuf[:0]
	s.playersMu.RLock()
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	cx, cy, cz := float64(sx)+0.5, float64(sy)+0.5, float64(sz)+0.5
	var nearbyBuf [16]*PlayerSession
	nearbyPlayers := nearbyBuf[:0]
	for _, other := range sessions {
		if other == nil || normalizeSculkDim(other.Dimension()) != dim {
			continue
		}
		snap := other.Snapshot()
		if snap.GameMode == GameModeSpectator {
			continue
		}
		dx := snap.X - cx
		dy := snap.Y - cy
		dz := snap.Z - cz
		if dx*dx+dy*dy+dz*dz < WardenPlayerSearchRadius*WardenPlayerSearchRadius {
			nearbyPlayers = append(nearbyPlayers, other)
			if other != player {
				if otherTr := getPlayerWardenTracker(other); otherTr != nil {
					otherTr.mu.Lock()
					if otherTr.CooldownTicks > 0 {
						lvl := otherTr.WarningLevel
						otherTr.mu.Unlock()
						return lvl, false
					}
					if otherTr.WarningLevel > baseLevel {
						baseLevel = otherTr.WarningLevel
					}
					otherTr.mu.Unlock()
				}
			}
		}
	}

	nextLevel := baseLevel + 1
	if nextLevel > WardenWarningMaxLevel {
		nextLevel = WardenWarningMaxLevel
	}

	tr.mu.Lock()
	tr.WarningLevel = nextLevel
	tr.CooldownTicks = WardenWarningCooldownTicks
	tr.TicksSinceLastWarning = 0
	tr.active.Store(true)
	tr.mu.Unlock()

	for _, near := range nearbyPlayers {
		if near == player {
			continue
		}
		near.SetPlayerWardenTrackerState(nextLevel, WardenWarningCooldownTicks, 0)
	}

	return nextLevel, true
}

func (s *Server) applySculkShriekerDarkness(dim string, cx, cy, cz float64) {
	var sessBuf [16]*PlayerSession
	sessions := sessBuf[:0]
	s.playersMu.RLock()
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	r2 := SculkShriekerDarknessRadius * SculkShriekerDarknessRadius
	for _, sess := range sessions {
		if sess == nil || normalizeSculkDim(sess.Dimension()) != dim {
			continue
		}
		snap := sess.Snapshot()
		if snap.GameMode == GameModeCreative || snap.GameMode == GameModeSpectator {
			continue
		}
		dx := snap.X - cx
		dy := snap.Y - cy
		dz := snap.Z - cz
		if dx*dx+dy*dy+dz*dz <= r2 {
			eff := StatusEffectInstance{
				ID:            EffectDarkness,
				Amplifier:     0,
				Duration:      SculkShriekerDarknessDurationTicks,
				Ambient:       false,
				ShowParticles: false,
				ShowIcon:      true,
			}
			s.ApplyPlayerEffect(sess, eff)
		}
	}
}

func isPassableWardenSpawnCell(state uint16) bool {
	if state == world.StateAir || state == world.StateWater || world.IsSculkVeinBlock(state) {
		return true
	}
	return false
}

// FindWardenSpawnPosition searches the 11x13x11 volume around a `sculk_shrieker`
// at (sx, sy, sz) in dim (ordered by proximity to the shrieker) for a valid
// solid-supported 3-block-tall space where a Warden can emerge.
func (s *Server) FindWardenSpawnPosition(dim string, sx, sy, sz int) (spawnX, spawnY, spawnZ float64, ok bool) {
	if s == nil {
		return 0, 0, 0, false
	}
	cache := s.sculkDimensionCache(normalizeSculkDim(dim))
	if cache == nil {
		return 0, 0, 0, false
	}
	var (
		found     bool
		bestX     int
		bestY     int
		bestZ     int
		bestDist2 int
	)
	for dy := -6; dy <= 6; dy++ {
		y := sy + dy
		if y <= world.MinY || y+3 >= world.MinY+world.WorldHeight {
			continue
		}
		dy2 := dy * dy * 2
		for dz := -5; dz <= 5; dz++ {
			z := sz + dz
			dyz2 := dy2 + dz*dz
			for dx := -5; dx <= 5; dx++ {
				if dx == 0 && dy == 0 && dz == 0 {
					continue
				}
				x := sx + dx
				dist2 := dyz2 + dx*dx
				if found {
					if dist2 > bestDist2 {
						continue
					}
					if dist2 == bestDist2 {
						if y < bestY {
							continue
						}
						if y == bestY && (z > bestZ || (z == bestZ && x >= bestX)) {
							continue
						}
					}
				}
				below := cache.GetBlock(x, y-1, z)
				if below == world.StateAir || below == world.StateWater || below == world.StateLava ||
					IsSculkShriekerBlock(below) || world.IsSculkVeinBlock(below) {
					continue
				}
				if isPassableWardenSpawnCell(cache.GetBlock(x, y, z)) &&
					isPassableWardenSpawnCell(cache.GetBlock(x, y+1, z)) &&
					isPassableWardenSpawnCell(cache.GetBlock(x, y+2, z)) {
					bestX, bestY, bestZ, bestDist2 = x, y, z, dist2
					found = true
				}
			}
		}
	}
	if found {
		return float64(bestX) + 0.5, float64(bestY), float64(bestZ) + 0.5, true
	}
	return float64(sx) + 0.5, float64(sy) + 1.0, float64(sz) + 0.5, false
}

func (s *Server) tickSingleSculkShrieker(k brewingKey, currentTick int64) bool {
	return s.tickSingleSculkShriekerWithCache(s.sculkState(), k, s.sculkDimensionCache(k.dim), currentTick)
}

func (s *Server) tickSingleSculkShriekerWithCache(st *serverSculkState, k brewingKey, cache *world.Cache, currentTick int64) bool {
	if cache == nil {
		return false
	}
	canSummon, shrieking, waterlogged, ok := ParseSculkShriekerState(cache.GetBlock(k.x, k.y, k.z))
	if !ok {
		st.mu.Lock()
		delete(st.shriekers, k)
		st.mu.Unlock()
		cache.DeleteWorldSculkShriekerState(k.x, k.y, k.z)
		return true
	}

	st.mu.Lock()
	be := st.shriekers[k]
	if be == nil {
		st.mu.Unlock()
		return false
	}
	be.CanSummon = canSummon

	var (
		changed        bool
		arrivedPlayer  *PlayerSession
		triggerFromVib bool
		finishShriek   bool
		respWarnLevel  int
		respTarget     *PlayerSession
		ws             world.WorldSculkShriekerState
	)

	// 1. `VibrationSystem$Ticker.tick` on `SculkShriekerBlockEntity`:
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
			prevTarget := be.TargetPlayer
			be.Listener.Current = nil
			be.Listener.TravelTimeInTicks = 0
			changed = true
			if !shrieking && be.ShriekingTicks <= 0 {
				arrivedPlayer = s.resolveVibrationPlayer(vib, prevTarget)
				if arrivedPlayer != nil {
					triggerFromVib = true
				}
			}
		}
	}

	// 2. Scheduled 90-tick shriek completion (`SculkShriekerBlock.tick` -> `shrieking=false` + `tryRespond`):
	if !triggerFromVib && be.ShriekingTicks > 0 {
		be.ShriekingTicks--
		changed = true
		if be.ShriekingTicks <= 0 {
			be.ShriekingTicks = 0
			finishShriek = true
			respWarnLevel = be.WarningLevel
			respTarget = be.TargetPlayer
		}
	}

	if changed {
		ws = world.WorldSculkShriekerState{
			X:              be.X,
			Y:              be.Y,
			Z:              be.Z,
			WarningLevel:   be.WarningLevel,
			ShriekingTicks: be.ShriekingTicks,
			Listener:       be.Listener.Clone(),
		}
	}
	st.mu.Unlock()

	if changed {
		cache.SetWorldSculkShriekerState(ws)
	}

	if triggerFromVib && arrivedPlayer != nil {
		s.TriggerSculkShriekerAt(k.dim, k.x, k.y, k.z, arrivedPlayer)
		return true
	}

	if finishShriek {
		if shrieking {
			nextState := SculkShriekerBlockState(canSummon, false, waterlogged)
			if valid, lightChunks := cache.SetBlockWithLight(k.x, k.y, k.z, nextState); valid {
				s.broadcastBlockAndLightUpdate(k.x, k.y, k.z, nextState, lightChunks)
			} else {
				cache.SetBlock(k.x, k.y, k.z, nextState)
			}
		}
		if canSummon && respWarnLevel > 0 {
			s.tryRespondSculkShrieker(k.dim, k.x, k.y, k.z, respWarnLevel, respTarget)
		}
	}
	return changed
}
