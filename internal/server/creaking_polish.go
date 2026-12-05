package server

import (
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// UpdateCreakingHeartAt evaluates the `minecraft:creaking_heart` block at `(hx, hy, hz)`
// in `dimension`, updates its `creaking_heart_state` (`uprooted`, `dormant`, or `awake`),
// and spawns/despawns its linked `minecraft:creaking` according to Pale Garden night rules.
func (s *Server) UpdateCreakingHeartAt(dimension string, hx, hy, hz int, rng *rand.Rand) (newHeartState string, spawnedCreakingID int32) {
	if s == nil {
		return CreakingHeartStateUprooted, 0
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return CreakingHeartStateUprooted, 0
	}
	curBlock := cache.GetBlock(hx, hy, hz)
	if world.BlockName(curBlock) != CreakingHeartBlockID {
		return CreakingHeartStateUprooted, 0
	}
	_, props, _ := world.BlockStateProperties(curBlock)
	axis := props["axis"]
	if axis == "" {
		axis = "y"
	}
	natural := props["natural"] == "true"
	s.RegisterCreakingHeart(normDim, hx, hy, hz, natural)

	newHeartState = s.EvaluateCreakingHeartState(normDim, hx, hy, hz)
	if props["creaking_heart_state"] != newHeartState {
		if updatedState, ok := world.BlockStateIDByProperties(CreakingHeartBlockID, map[string]string{
			"axis":                 axis,
			"creaking_heart_state": newHeartState,
			"natural":              props["natural"],
		}); ok {
			cache.SetBlock(hx, hy, hz, updatedState)
			s.broadcastMobBlockUpdate(normDim, hx, hy, hz, updatedState)
		}
	}

	key := creakingBlockKey{dim: normDim, x: hx, y: hy, z: hz}
	cm := s.creakingRabbitMgr()
	cm.mu.RLock()
	hs := cm.hearts[key]
	var linkedID int32
	if hs != nil {
		linkedID = hs.LinkedCreakingID
	}
	cm.mu.RUnlock()

	if linkedID > 0 && s.entities != nil && s.entities.Get(linkedID) == nil {
		cm.mu.Lock()
		if hs := cm.hearts[key]; hs != nil {
			hs.LinkedCreakingID = 0
		}
		cm.mu.Unlock()
		linkedID = 0
	}

	switch newHeartState {
	case CreakingHeartStateUprooted:
		if linkedID > 0 {
			s.DespawnHeartBoundCreaking(linkedID, true)
		}
	case CreakingHeartStateDormant:
		if linkedID > 0 {
			// Vanilla 26.1.2 `CreakingHeartBlockEntity.serverTick`: when `!CREAKING_ACTIVE`
			// and `!creaking.isPersistenceRequired()`, `removeProtector(null)` immediately
			// calls `creaking.tearDown()` regardless of player gaze!
			cst, hasCst := s.GetCreakingState(linkedID)
			if (!hasCst || !cst.PersistenceRequired) && s.GetMobCustomName2612(linkedID) == "" {
				s.DespawnHeartBoundCreaking(linkedID, true)
			}
		}
	case CreakingHeartStateAwake:
		if linkedID == 0 {
			cm.mu.RLock()
			waitingReload := false
			if curHS := cm.hearts[key]; curHS != nil && curHS.HasLinkedUUID && curHS.ReloadGraceTicks < CreakingReloadGraceTicks2612 {
				waitingReload = true
			}
			cm.mu.RUnlock()
			if waitingReload {
				return newHeartState, 0
			}
			// Spawn a linked Creaking when a survival/adventure player is within 32 blocks.
			playerNear := false
			maxDistSq := CreakingFollowRange * CreakingFollowRange
			for _, p := range s.onlinePlayersSnapshot() {
				if p == nil || p.IsDead() {
					continue
				}
				pSnap := p.Snapshot()
				if world.NormalizeDimension(pSnap.Dimension) != normDim ||
					pSnap.GameMode == GameModeCreative || pSnap.GameMode == GameModeSpectator {
					continue
				}
				dx := pSnap.X - (float64(hx) + 0.5)
				dy := pSnap.Y - (float64(hy) + 0.5)
				dz := pSnap.Z - (float64(hz) + 0.5)
				if dx*dx+dy*dy+dz*dz <= maxDistSq {
					playerNear = true
					break
				}
			}
			if playerNear {
				spawnedCreakingID, _ = s.TrySpawnCreakingNearHeart(normDim, hx, hy, hz, rng)
			}
		}
	}
	return newHeartState, spawnedCreakingID
}

// IsPlayerLookingAtCreaking checks whether `player` is looking at the Creaking
// at `(creakingX, creakingY, creakingZ)` in `dimension` using vanilla 26.1.2's
// 3-point `isLookingAtMe(player, 0.5, false, true, eyeY, y+0.5, (eyeY+y)/2)` cone,
// visual LOS (`ClipContext.Block.VISUAL`), `#gaze_disguise_equipment` (`carved_pumpkin`),
// and `EffectBlindness` checks.
func (s *Server) IsPlayerLookingAtCreaking(player *PlayerSession, dimension string, creakingX, creakingY, creakingZ float64) bool {
	if s == nil {
		return false
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	return IsPlayerLookingAtCreakingSamplePoints2612(cache, player, normDim, creakingX, creakingY, creakingZ, CreakingFollowRange, false)
}

// IsAnyPlayerLookingAtCreaking checks whether any online Survival/Adventure player
// is currently looking at the `minecraft:creaking` with `entityID`.
func (s *Server) IsAnyPlayerLookingAtCreaking(entityID int32) (lookedAt bool, observer *PlayerSession) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false, nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeCreaking {
		return false, nil
	}
	dim := ent.EffectiveDimension()
	for _, p := range s.onlinePlayersSnapshot() {
		if s.IsPlayerLookingAtCreaking(p, dim, ent.X, ent.Y, ent.Z) {
			return true, p
		}
	}
	return false, nil
}

// SpawnResinClumpsAroundHeart attaches `count` (`2..3`) `minecraft:resin_clump`
// multiface blocks onto faces adjacent to `#minecraft:pale_oak_logs` connected
// within BFS depth `2` of `(hx, hy, hz)` in `dimension` (`CreakingHeartBlockEntity.spreadResin`).
func (s *Server) SpawnResinClumpsAroundHeart(dimension string, hx, hy, hz int, count int, rng *rand.Rand) int {
	return SpreadResinAroundHeart2612(s, dimension, hx, hy, hz, count, rng)
}

// OnCreakingHit handles a player or projectile striking a `minecraft:creaking`:
//   - If the Creaking is heart-bound (`IsHeartBound == true`), it is completely
//     invulnerable to direct damage (`invulnerable = true`), broadcasts EntityEvent `66`,
//     plays `SoundCreakingSway`, and if its linked `minecraft:creaking_heart`'s
//     `emitter` cooldown is `0`, sets `ResinCooldownTicks = 100` and (when the heart's
//     state is `awake`) exudes `2..3` `minecraft:resin_clump` blocks onto connected Pale Oak logs.
//   - If the Creaking is standalone (`IsHeartBound == false`), returns `invulnerable = false`
//     so normal damage (`1.0 HP`) applies.
func (s *Server) OnCreakingHit(entityID int32, attacker *PlayerSession, rng *rand.Rand) (invulnerable bool, resinPlaced int) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false, 0
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeCreaking {
		return false, 0
	}
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	st, ok := cm.creaking[entityID]
	if !ok || st == nil || !st.IsHeartBound {
		cm.mu.Unlock()
		return false, 0
	}
	if attacker != nil {
		st.TargetPlayer = attacker
		st.IsActive = true
	}
	dim := ent.EffectiveDimension()
	hx, hy, hz := st.HeartX, st.HeartY, st.HeartZ
	key := creakingBlockKey{dim: dim, x: hx, y: hy, z: hz}
	hs := cm.hearts[key]
	canExudeResin := false
	if hs != nil && hs.ResinCooldownTicks <= 0 {
		hs.ResinCooldownTicks = CreakingResinCooldownTicks
		canExudeResin = true
	}
	cm.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
		EncodeEntityEventPacket(entityID, EntityEventCreakingHurt2612))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundCreakingSway, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	s.BroadcastDimensionChunk(dim, int32(hx>>4), int32(hz>>4), PlaySoundPacketID,
		EncodeSoundPacket(SoundCreakingHeartHurt, SoundSourceBlocks, float64(hx)+0.5, float64(hy)+0.5, float64(hz)+0.5, 1.0, 1.0, 0))

	if canExudeResin && attacker != nil {
		heartAwake := true
		if cache := s.DimensionChunks(dim); cache != nil {
			curHeart := cache.GetBlock(hx, hy, hz)
			if world.BlockName(curHeart) != CreakingHeartBlockID {
				heartAwake = false
			} else if _, props, hasProps := world.BlockStateProperties(curHeart); hasProps && props["creaking_heart_state"] != "" {
				heartAwake = props["creaking_heart_state"] == CreakingHeartStateAwake
			}
		}
		if heartAwake {
			resinPlaced = s.SpawnResinClumpsAroundHeart(dim, hx, hy, hz, 0, rng)
		}
	}
	return true, resinPlaced
}

// DespawnHeartBoundCreaking executes `Creaking.tearDown()`, emitting crumble
// particles + `SoundCreakingDeath` and discarding the heart-bound `minecraft:creaking`.
func (s *Server) DespawnHeartBoundCreaking(entityID int32, tearingDown bool) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	st := cm.creaking[entityID]
	if st != nil && st.IsHeartBound {
		key := creakingBlockKey{dim: st.Dimension, x: st.HeartX, y: st.HeartY, z: st.HeartZ}
		if hs := cm.hearts[key]; hs != nil && hs.LinkedCreakingID == entityID {
			hs.LinkedCreakingID = 0
			hs.HasLinkedUUID = false
		}
	}
	delete(cm.creaking, entityID)
	cm.mu.Unlock()

	if ent == nil {
		return false
	}
	dim := ent.EffectiveDimension()
	cp := ent.ChunkPos()
	if tearingDown && st != nil {
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeCreakingEntityDataPacket(entityID, false, true, true, st.IsHeartBound, st.HeartX, st.HeartY, st.HeartZ))
	}
	broadcastCreakingCrumbleParticles2612(s, dim, ent.X, ent.Y+1.35, ent.Z)
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(SoundCreakingDeath, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	s.entities.Remove(entityID)
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{entityID}))
	return true
}

// OnCreakingHeartBroken handles a `minecraft:creaking_heart` block being broken
// at `(hx, hy, hz)` in `dimension`:
//   - When broken by a player (`destroyer != nil`), starts the 45-tick tearing-down
//     death animation (`Creaking.tickDeath`: `deathTime` `1..45`, discarded on tick `46`);
//     when broken without a player damage source, calls `tearDown()` immediately.
//   - If broken with Silk Touch, drops `1x minecraft:creaking_heart` and `0` XP.
//   - Otherwise drops `1..3` `minecraft:resin_clump` (up to `9` with Fortune per
//     `loot_table/blocks/creaking_heart.json`) and `20..24` XP when `natural == true`.
func (s *Server) OnCreakingHeartBroken(dimension string, hx, hy, hz int, destroyer *PlayerSession, silkTouch bool, fortuneLevel int, rng *rand.Rand) (destroyedCreakingID int32, drops []world.ItemStack, xpReward int32) {
	if s == nil {
		return 0, nil, 0
	}
	normDim := world.NormalizeDimension(dimension)
	key := creakingBlockKey{dim: normDim, x: hx, y: hy, z: hz}
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	hs := cm.hearts[key]
	natural := true
	if hs != nil {
		destroyedCreakingID = hs.LinkedCreakingID
		natural = hs.Natural
	}
	delete(cm.hearts, key)
	cm.mu.Unlock()

	triggerBreakOnCreaking := func(cid int32) {
		if cid <= 0 {
			return
		}
		if destroyer != nil {
			s.StartCreakingTearDownDeath(cid, destroyer)
		} else {
			s.DespawnHeartBoundCreaking(cid, true)
		}
	}

	if destroyedCreakingID > 0 {
		triggerBreakOnCreaking(destroyedCreakingID)
	}
	if s.entities != nil {
		// Also check any Creaking referencing (hx, hy, hz).
		cm.mu.RLock()
		var extraIDs []int32
		for id, st := range cm.creaking {
			if id != destroyedCreakingID && st != nil && st.IsHeartBound && !st.IsTearingDown &&
				st.Dimension == normDim && st.HeartX == hx && st.HeartY == hy && st.HeartZ == hz {
				extraIDs = append(extraIDs, id)
			}
		}
		cm.mu.RUnlock()
		for _, id := range extraIDs {
			triggerBreakOnCreaking(id)
			if destroyedCreakingID == 0 {
				destroyedCreakingID = id
			}
		}
	}

	cx := int32(hx >> 4)
	cz := int32(hz >> 4)
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundCreakingHeartBreak, SoundSourceBlocks, float64(hx)+0.5, float64(hy)+0.5, float64(hz)+0.5, 1.0, 1.0, 0))

	if silkTouch {
		if heartItem := world.NewNamedItemStack(CreakingHeartBlockID, 1); !heartItem.IsEmpty() {
			drops = []world.ItemStack{heartItem}
		}
		return destroyedCreakingID, drops, 0
	}

	clumpCount := int32(2)
	if rng != nil {
		clumpCount = int32(1 + rng.Intn(3)) // 1..3
		if fortuneLevel > 0 {
			clumpCount += int32(rng.Intn(fortuneLevel + 1))
		}
	}
	if clumpCount > CreakingHeartMaxClumpDrop2612 {
		clumpCount = CreakingHeartMaxClumpDrop2612
	}
	if clumpStack := world.NewNamedItemStack(ResinClumpItemID, clumpCount); !clumpStack.IsEmpty() {
		drops = []world.ItemStack{clumpStack}
	}
	if natural {
		xpReward = 20
		if rng != nil {
			xpReward = int32(20 + rng.Intn(5)) // 20..24 XP
		}
		if destroyer != nil && xpReward > 0 {
			s.SpawnExperienceOrbsInDimension(normDim, float64(hx)+0.5, float64(hy)+0.5, float64(hz)+0.5, xpReward)
		}
	}
	return destroyedCreakingID, drops, xpReward
}

// OnCreakingKilled cleans up CreakingState when a standalone Creaking dies.
func (s *Server) OnCreakingKilled(entityID int32) {
	if s == nil || entityID <= 0 {
		return
	}
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	if st := cm.creaking[entityID]; st != nil && st.IsHeartBound {
		key := creakingBlockKey{dim: st.Dimension, x: st.HeartX, y: st.HeartY, z: st.HeartZ}
		if hs := cm.hearts[key]; hs != nil && hs.LinkedCreakingID == entityID {
			hs.LinkedCreakingID = 0
			hs.HasLinkedUUID = false
		}
	}
	delete(cm.creaking, entityID)
	cm.mu.Unlock()
}

// TickCreakingsAndHearts steps all registered `minecraft:creaking_heart` blocks
// and live `minecraft:creaking` entities by 1 server tick (20 TPS).
func (s *Server) TickCreakingsAndHearts(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	heartKeys := make([]creakingBlockKey, 0, len(cm.hearts))
	for k, hs := range cm.hearts {
		if hs != nil {
			if hs.ResinCooldownTicks > 0 {
				hs.ResinCooldownTicks--
			}
			if hs.HasLinkedUUID && hs.LinkedCreakingID == 0 {
				for cid, cst := range cm.creaking {
					if cst != nil && cst.Dimension == hs.Dimension && cst.EntityUUID == hs.LinkedCreakingUUID {
						hs.LinkedCreakingID = cid
						cst.IsHeartBound = true
						cst.HeartX, cst.HeartY, cst.HeartZ = hs.X, hs.Y, hs.Z
						break
					}
				}
				if hs.LinkedCreakingID == 0 {
					hs.ReloadGraceTicks++
					if hs.ReloadGraceTicks >= CreakingReloadGraceTicks2612 {
						hs.HasLinkedUUID = false
						hs.LinkedCreakingUUID = [16]byte{}
					}
				}
			}
			heartKeys = append(heartKeys, k)
		}
	}
	creakingIDs := make([]int32, 0, len(cm.creaking))
	for id := range cm.creaking {
		creakingIDs = append(creakingIDs, id)
	}
	cm.mu.Unlock()

	for _, k := range heartKeys {
		s.UpdateCreakingHeartAt(k.dim, k.x, k.y, k.z, rng)
	}
	for _, id := range creakingIDs {
		s.tickSingleCreaking(id, rng)
	}
}

func (s *Server) tickSingleCreaking(entityID int32, _ *rand.Rand) {
	ent := s.entities.Get(entityID)
	cm := s.creakingRabbitMgr()
	cm.mu.Lock()
	st, ok := cm.creaking[entityID]
	if !ok || st == nil || ent == nil {
		delete(cm.creaking, entityID)
		cm.mu.Unlock()
		return
	}
	// Vanilla 26.1.2 `Creaking.tickDeath`: while `isTearingDown()`, increments `deathTime`
	// each tick (`1..45`) and calls `tearDown()` on tick `46` (`if (deathTime > 45)`).
	if st.IsTearingDown {
		st.TearingTicks++
		done := st.TearingTicks > CreakingDeathTearingTicks
		cm.mu.Unlock()
		if done {
			s.DespawnHeartBoundCreaking(entityID, true)
		}
		return
	}
	if st.AttackCooldown > 0 {
		st.AttackCooldown--
	}
	snap := *st
	cm.mu.Unlock()

	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)

	if s.Difficulty() == DifficultyPeaceful {
		s.DespawnHeartBoundCreaking(entityID, false)
		return
	}

	// 1. Validate heart link, protector ownership, max distance (34.0 blocks from bottom center),
	//    stuck-player check (> 4 ticks), and daytime disintegration (`Creaking.tick` + `CreakingHeartBlockEntity.serverTick`).
	if snap.IsHeartBound {
		if cache != nil && world.BlockName(cache.GetBlock(snap.HeartX, snap.HeartY, snap.HeartZ)) != CreakingHeartBlockID {
			s.DespawnHeartBoundCreaking(entityID, true)
			return
		}
		key := creakingBlockKey{dim: dim, x: snap.HeartX, y: snap.HeartY, z: snap.HeartZ}
		cm.mu.RLock()
		hs := cm.hearts[key]
		conflictOtherProtector := hs != nil && hs.LinkedCreakingID > 0 && hs.LinkedCreakingID != entityID && s.entities.Get(hs.LinkedCreakingID) != nil
		cm.mu.RUnlock()
		if conflictOtherProtector {
			s.DespawnHeartBoundCreaking(entityID, true)
			return
		}

		hdx := ent.X - (float64(snap.HeartX) + 0.5)
		hdy := ent.Y - float64(snap.HeartY)
		hdz := ent.Z - (float64(snap.HeartZ) + 0.5)
		if hdx*hdx+hdy*hdy+hdz*hdz > CreakingMaxHeartDist*CreakingMaxHeartDist {
			s.DespawnHeartBoundCreaking(entityID, true)
			return
		}

		// `Creaking.playerIsStuckInYou`: > 4 consecutive ticks with a player's eye inside Creaking AABB (0.9 x 2.7 x 0.9).
		stuckNow := false
		for _, p := range s.onlinePlayersSnapshot() {
			if p == nil || p.IsDead() {
				continue
			}
			ps := p.Snapshot()
			if world.NormalizeDimension(ps.Dimension) != dim || ps.GameMode == GameModeSpectator {
				continue
			}
			eyeY := ps.Y + 1.62
			if math.Abs(ps.X-ent.X) <= 0.45 && math.Abs(ps.Z-ent.Z) <= 0.45 && eyeY >= ent.Y && eyeY <= ent.Y+2.7 {
				stuckNow = true
				break
			}
		}
		cm.mu.Lock()
		stuckExceeded := false
		if cur := cm.creaking[entityID]; cur != nil {
			if stuckNow {
				cur.PlayerStuckTicks++
				stuckExceeded = cur.PlayerStuckTicks > 4
			} else {
				cur.PlayerStuckTicks = 0
			}
		}
		cm.mu.Unlock()
		if stuckExceeded {
			s.DespawnHeartBoundCreaking(entityID, true)
			return
		}

		// Daytime arrival (`!CREAKING_ACTIVE` and `!isPersistenceRequired()`): immediate `tearDown()` even if observed!
		isPersistent := snap.PersistenceRequired || s.GetMobCustomName2612(entityID) != ""
		if !s.IsNight() && !s.IsThundering() && !isPersistent {
			s.DespawnHeartBoundCreaking(entityID, true)
			return
		}
	}

	// 2. Exact `Creaking.checkCanMove` (`26.1.2.jar` lines 2244-2355):
	//    - Collect alive Survival/Adventure players within `FOLLOW_RANGE` (`32.0` blocks).
	//    - If `!isActive`: requires a player within `< 12.0` blocks (`distanceToSqr < 144.0`)
	//      looking at any of the 3 Y sample points (`dot > 0.5`, visual LOS) to `activate(player)` and freeze!
	//    - If `isActive`: deactivates if no attackable player remains within `32.0` blocks;
	//      otherwise freezes (`canMove = false`) whenever any non-disguised, non-blinded player
	//      within `32.0` blocks looks at it!
	var (
		bestPlayer          *PlayerSession
		bestDistSq          = CreakingFollowRange*CreakingFollowRange + 1.0
		hasAttackablePlayer bool
		isActive            = snap.IsActive
		canMove             = true
		justActivated       bool
		justDeactivated     bool
	)
	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		pSnap := p.Snapshot()
		if world.NormalizeDimension(pSnap.Dimension) != dim ||
			pSnap.GameMode == GameModeCreative || pSnap.GameMode == GameModeSpectator {
			continue
		}
		dx := pSnap.X - ent.X
		dy := pSnap.Y - ent.Y
		dz := pSnap.Z - ent.Z
		dSq := dx*dx + dy*dy + dz*dz
		if dSq > CreakingFollowRange*CreakingFollowRange {
			continue
		}
		hasAttackablePlayer = true
		if dSq < bestDistSq {
			bestDistSq = dSq
			bestPlayer = p
		}
		if isActive {
			if IsPlayerLookingAtCreakingSamplePoints2612(cache, p, dim, ent.X, ent.Y, ent.Z, CreakingFollowRange, false) {
				canMove = false
			}
		} else {
			if IsPlayerLookingAtCreakingSamplePoints2612(cache, p, dim, ent.X, ent.Y, ent.Z, CreakingActivationRange, true) {
				isActive = true
				canMove = false
				bestPlayer = p
				justActivated = true
			}
		}
	}
	if !hasAttackablePlayer && isActive {
		isActive = false
		bestPlayer = nil
		justDeactivated = true
	}

	if canMove != snap.CanMove || isActive != snap.IsActive {
		cm.mu.Lock()
		if cur := cm.creaking[entityID]; cur != nil {
			cur.CanMove = canMove
			cur.IsActive = isActive
			cur.TargetPlayer = bestPlayer
		}
		cm.mu.Unlock()
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeCreakingEntityDataPacket(entityID, canMove, isActive, false, snap.IsHeartBound, snap.HeartX, snap.HeartY, snap.HeartZ))
		if justActivated {
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(SoundCreakingActivate, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		} else if justDeactivated {
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(SoundCreakingDeactivate, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		}
		if canMove != snap.CanMove {
			sound := SoundCreakingUnfreeze
			if !canMove {
				sound = SoundCreakingFreeze
			}
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
				EncodeSoundPacket(sound, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
		}
	}

	// If frozen by a player's gaze (`stopInPlace()`), zero out velocity and do NOT move, rotate, or attack!
	if !canMove {
		if ent.VelocityX != 0 || ent.VelocityY != 0 || ent.VelocityZ != 0 {
			s.entities.Update(entityID, func(e *world.Entity) {
				e.VelocityX, e.VelocityY, e.VelocityZ = 0, 0, 0
			})
		}
		return
	}

	// Inactive Creaking (`!isActive`) does NOT stalk or attack players (`CreakingAi.initIdleActivity`).
	if !isActive || bestPlayer == nil {
		return
	}

	// 3. Stalk & melee attack target player when active and unobserved (`0.4` speed, `40`-tick cooldown).
	pSnap := bestPlayer.Snapshot()
	feetY := int(math.Floor(ent.Y + 0.01))
	s.stepEntityTowardPoint(ent, cache, feetY, pSnap.X, pSnap.Y, pSnap.Z, CreakingChaseSpeed, 1.2)

	updated := s.entities.Get(entityID)
	if updated == nil {
		return
	}
	dx := pSnap.X - updated.X
	dy := pSnap.Y - updated.Y
	dz := pSnap.Z - updated.Z
	if dx*dx+dy*dy+dz*dz <= CreakingAttackReach*CreakingAttackReach && snap.AttackCooldown <= 0 {
		cm.mu.Lock()
		if cur := cm.creaking[entityID]; cur != nil {
			cur.AttackCooldown = CreakingAttackCooldownTicks
		}
		cm.mu.Unlock()
		cp := updated.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundCreakingAttack, SoundSourceHostile, updated.X, updated.Y, updated.Z, 1.0, 1.0, 0))
		s.AttackPlayerFromMob(entityID, MobTypeCreaking, updated.X, updated.Z, bestPlayer, CreakingAttackDamage)
	}
}
