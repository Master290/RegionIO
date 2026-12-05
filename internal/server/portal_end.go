package server

import (
	"errors"
	"math"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/world"
)

// IsEnderEyeItem reports whether stack is minecraft:ender_eye.
func IsEnderEyeItem(stack world.ItemStack) bool {
	return !stack.IsEmpty() && stack.ResolvedID() == "minecraft:ender_eye"
}

// UseEyeOfEnderOnFrame inserts an Eye of Ender into an unfilled minecraft:end_portal_frame
// at (x, y, z) in session's current dimension, updates adjacent comparators, and
// activates the 3x3 minecraft:end_portal interior if all 12 frames in the ring now have eye=true.
func (s *Server) UseEyeOfEnderOnFrame(session *PlayerSession, x, y, z int) (placedEye bool, activatedPortal bool, portalBlocks []world.BlockPos, err error) {
	if s == nil || session == nil || session.IsDead() {
		return false, false, nil, nil
	}
	dim := session.Dimension()
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return false, false, nil, nil
	}
	curState := cache.GetBlock(x, y, z)
	name, props, ok := world.BlockStateProperties(curState)
	if !ok || name != "minecraft:end_portal_frame" || props["eye"] == "true" {
		return false, false, nil, nil
	}
	facing := props["facing"]
	if facing == "" {
		facing = "north"
	}
	filledState, ok := world.BlockStateByName("minecraft:end_portal_frame", map[string]string{
		"facing": facing,
		"eye":    "true",
	})
	if !ok {
		return false, false, nil, nil
	}
	valid, lightChunks := cache.SetBlockWithLight(x, y, z, filledState)
	if !valid {
		return false, false, nil, nil
	}
	w := protocol.NewWriter(12)
	w.Position(x, y, z)
	w.VarInt(int32(filledState))
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlayBlockUpdate, w.Bytes())
	for _, cp := range lightChunks {
		if light, err := cache.LightUpdate(cp.X, cp.Z); err == nil {
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayLightUpdate, light)
		}
	}
	if compRes := s.UpdateComparatorsAt(dim, x, y, z); len(compRes.Changes) > 0 || len(compRes.LightChanged) > 0 {
		s.broadcastDimensionBlockChanges(dim, cache, compRes.Changes, compRes.LightChanged)
	}
	s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:block.end_portal_frame.fill", SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))

	if session.Snapshot().GameMode == GameModeSurvival {
		_, _, _ = s.ConsumeHeldItem(session, 1)
	}

	placed, portalLight, activated := world.ActivateEndPortalAt(cache, x, y, z)
	if activated {
		endPortalState, hasPortalState := world.BlockStateByName("minecraft:end_portal", nil)
		if hasPortalState {
			for _, pos := range placed {
				pw := protocol.NewWriter(12)
				pw.Position(pos.X, pos.Y, pos.Z)
				pw.VarInt(int32(endPortalState))
				s.BroadcastDimensionChunk(dim, int32(pos.X>>4), int32(pos.Z>>4), protocol.PlayBlockUpdate, pw.Bytes())
			}
		}
		for _, cp := range portalLight {
			if light, err := cache.LightUpdate(cp.X, cp.Z); err == nil {
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayLightUpdate, light)
			}
		}
		s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:block.end_portal.spawn", SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
		s.Broadcast(PlayLevelEventCB, EncodeLevelEventPacket(LevelEventEndPortalSpawn, x, y, z, 0, true))
	}
	return true, activated, placed, nil
}

// ResolveEndReturnSpawn determines where a player exiting minecraft:the_end
// through an End portal arrives:
//   - Valid home bed or charged respawn anchor -> stand-up position via ResolvePlayerRespawn.
//   - Forced spawn point (/spawnpoint) -> forced spawn coordinates.
//   - Destroyed/obstructed home bed or anchor -> clears home spawn, sends MsgNoHomeBedOrAnchor,
//     and falls back to world spawn.
//   - Default unforced world spawn -> world spawn coordinates.
func (s *Server) ResolveEndReturnSpawn(session *PlayerSession) (toDim string, destX, destY, destZ float64, yaw, pitch float32) {
	toDim, destX, destY, destZ, yaw, pitch, _ = s.resolveEndReturnSpawnWithCheck(session)
	return toDim, destX, destY, destZ, yaw, pitch
}

func (s *Server) resolveEndReturnSpawnWithCheck(session *PlayerSession) (toDim string, destX, destY, destZ float64, yaw, pitch float32, invalidHome bool) {
	wx, wy, wz, wyaw := s.WorldSpawn()
	toDim = world.DimensionOverworld
	destX = float64(wx) + 0.5
	destY = float64(wy)
	destZ = float64(wz) + 0.5
	yaw = wyaw
	pitch = 0
	if s == nil || session == nil {
		return toDim, destX, destY, destZ, yaw, pitch, false
	}
	snap := session.Snapshot()
	if !snap.HasSpawn {
		if owCache := s.DimensionChunks(world.DimensionOverworld); owCache != nil {
			if sy, ok := owCache.SafeSpawnY(int(wx), int(wz)); ok {
				destY = float64(sy)
			}
		}
		return toDim, destX, destY, destZ, yaw, pitch, false
	}
	spawnDim := world.NormalizeDimension(snap.SpawnDimension)
	if snap.SpawnForced {
		return spawnDim, float64(snap.SpawnX) + 0.5, float64(snap.SpawnY), float64(snap.SpawnZ) + 0.5, snap.SpawnYaw, snap.SpawnPitch, false
	}
	// Check if the player's saved spawn is at a bed or respawn anchor, or was moved away from default world spawn.
	spawnCache := s.DimensionChunks(spawnDim)
	if spawnCache != nil {
		blk := spawnCache.GetBlock(int(snap.SpawnX), int(snap.SpawnY), int(snap.SpawnZ))
		if IsBedBlock(blk) || IsRespawnAnchorBlock(blk) {
			rDim, rx, ry, rz, ryaw, rpitch, _, inv := s.ResolvePlayerRespawn(session)
			return rDim, rx, ry, rz, ryaw, rpitch, inv
		}
	}
	return spawnDim, float64(snap.SpawnX) + 0.5, float64(snap.SpawnY), float64(snap.SpawnZ) + 0.5, snap.SpawnYaw, snap.SpawnPitch, false
}

// EnsureEndExitPodium places or updates the End exit fountain podium at (0, portalY, 0)
// in minecraft:the_end using world.EndPodiumOrigin, and broadcasts block updates to players in the End.
func (s *Server) EnsureEndExitPodium(active bool) (portalY int, ok bool) {
	if s == nil {
		return 0, false
	}
	endCache := s.DimensionChunks(world.DimensionEnd)
	if endCache == nil {
		return 0, false
	}
	origin := world.EndPodiumOrigin(nil)
	portalY = origin[1]
	if sy, okY := endCache.SafeSpawnY(0, 0); okY && sy >= 48 {
		portalY = sy - 1
	}
	mgr := s.dragonManager()
	mgr.mu.Lock()
	mgr.fight.Initialized = true
	mgr.fight.PortalY = portalY
	if active {
		mgr.fight.DragonKilled = true
		mgr.fight.PreviouslyKilled = true
	}
	mgr.mu.Unlock()
	bedrock, okB := world.BlockStateByName("minecraft:bedrock", nil)
	if !okB {
		bedrock = world.StateBedrock
	}
	endStone, okS := world.BlockStateByName("minecraft:end_stone", nil)
	if !okS {
		endStone = 1
	}
	endPortal, okP := world.BlockStateByName("minecraft:end_portal", nil)
	if !okP {
		endPortal = bedrock
	}
	for dz := -4; dz <= 4; dz++ {
		for dx := -4; dx <= 4; dx++ {
			distSq := dx*dx + dz*dz
			if distSq > 12 {
				continue
			}
			for dy := -1; dy <= 4; dy++ {
				wy := portalY + dy
				switch {
				case dy < 0:
					if distSq <= 6 {
						endCache.SetBlockWithLight(dx, wy, dz, bedrock)
					} else {
						endCache.SetBlockWithLight(dx, wy, dz, endStone)
					}
				case dy > 0:
					endCache.SetBlockWithLight(dx, wy, dz, world.StateAir)
				default:
					if distSq > 6 {
						endCache.SetBlockWithLight(dx, wy, dz, bedrock)
					} else if active {
						endCache.SetBlockWithLight(dx, wy, dz, endPortal)
					} else {
						endCache.SetBlockWithLight(dx, wy, dz, world.StateAir)
					}
				}
			}
		}
	}
	for dy := 0; dy < 4; dy++ {
		endCache.SetBlockWithLight(0, portalY+dy, 0, bedrock)
	}
	for dy := -1; dy <= 4; dy++ {
		for dx := -4; dx <= 4; dx++ {
			for dz := -4; dz <= 4; dz++ {
				if dx*dx+dz*dz > 12 {
					continue
				}
				tx, ty, tz := dx, portalY+dy, dz
				st := endCache.GetBlock(tx, ty, tz)
				w := protocol.NewWriter(12)
				w.Position(tx, ty, tz)
				w.VarInt(int32(st))
				s.BroadcastDimensionChunk(world.DimensionEnd, int32(tx>>4), int32(tz>>4), protocol.PlayBlockUpdate, w.Bytes())
			}
		}
	}
	return portalY, true
}

// TravelThroughEndPortal transports session to the obsidian spawn platform at
// (100, 49, 0) in minecraft:the_end (or returns the player from the_end to their
// bed/respawn anchor/Overworld spawn point, sends GameEvent WinGame, and marks SeenCredits = true).
func (s *Server) TravelThroughEndPortal(session *PlayerSession) (PortalTravelResult, error) {
	if s == nil || session == nil {
		return PortalTravelResult{}, errors.New("server: nil player session")
	}
	fromDim := session.Dimension()

	st := getPlayerPortalState(session)
	st.mu.Lock()
	st.inPortal = true
	st.portalCooldown = DefaultPortalCooldownTicks
	st.portalTime = 0
	var showCredits bool
	if fromDim == world.DimensionEnd {
		showCredits = !st.seenCredits
		st.seenCredits = true
		if showCredits {
			st.pendingCreditsExit = true
		}
	}
	st.mu.Unlock()

	if fromDim == world.DimensionEnd {
		if session.send != nil {
			winParam := float32(0.0)
			if showCredits {
				winParam = 1.0
			}
			ev := protocol.NewWriter(5)
			ev.Byte(protocol.GameEventWinGame)
			ev.Float32(winParam)
			_ = session.send(protocol.PlayGameEvent, ev.Bytes())
		}
		toDim, destX, destY, destZ, yaw, pitch := s.ResolveEndReturnSpawn(session)
		s.AddPortalChunkTicket(toDim, destX, destZ)
		if vID := s.PlayerMountedVehicle(session); vID > 0 {
			if err := s.ChangeVehicleDimensionWithPassengers(vID, toDim, destX, destY, destZ, yaw); err != nil {
				return PortalTravelResult{}, err
			}
		} else {
			if err := s.ChangePlayerDimension(session, toDim, destX, destY, destZ, yaw, pitch); err != nil {
				return PortalTravelResult{}, err
			}
		}
		s.TriggerChangeDimension(session, toDim)
		return PortalTravelResult{
			Travelled:      true,
			FromDimension:  fromDim,
			ToDimension:    toDim,
			DestX:          destX,
			DestY:          destY,
			DestZ:          destZ,
			ShowEndCredits: showCredits,
		}, nil
	}

	toDim := world.DimensionEnd
	endCache := s.DimensionChunks(toDim)
	if endCache == nil {
		return PortalTravelResult{}, errors.New("server: nil end dimension cache")
	}
	world.EnsureEndSpawnPlatform(endCache)

	destX := float64(world.EndSpawnX) + 0.5
	destY := float64(world.EndSpawnY)
	destZ := float64(world.EndSpawnZ) + 0.5
	s.AddPortalChunkTicket(toDim, destX, destZ)
	if vID := s.PlayerMountedVehicle(session); vID > 0 {
		if err := s.ChangeVehicleDimensionWithPassengers(vID, toDim, destX, destY, destZ, 90.0); err != nil {
			return PortalTravelResult{}, err
		}
		if session.send != nil {
			_ = session.send(PlayLevelEventCB, EncodeLevelEventPacket(LevelEventPortalTravel, 0, 0, 0, 0, false))
		}
	} else {
		if err := s.changePlayerDimension(session, toDim, destX, destY, destZ, 90.0, 0.0, true); err != nil {
			return PortalTravelResult{}, err
		}
	}
	s.TriggerChangeDimension(session, toDim)
	return PortalTravelResult{
		Travelled:     true,
		FromDimension: fromDim,
		ToDimension:   toDim,
		DestX:         destX,
		DestY:         destY,
		DestZ:         destZ,
	}, nil
}

// enterEndPortalFromGameplay handles stepping into minecraft:end_portal during
// live gameplay, matching vanilla ServerPlayer.changeDimension / showEndCredits:
//   - First exit from minecraft:the_end (!seenCredits): sets seenCredits=true,
//     pendingCreditsExit=true, hiddenForEndCredits=true, hides the player from
//     End observers, and sends ONLY PlayGameEvent(WIN_GAME, 1.0) while waiting
//     for ClientCommand(PERFORM_RESPAWN) via RespawnPlayer.
//   - Subsequent exits from minecraft:the_end (seenCredits already true):
//     transfers directly to ResolveEndReturnSpawn without WIN_GAME or PERFORM_RESPAWN.
//   - Entering from non-End dimensions delegates to TravelThroughEndPortal.
func (s *Server) enterEndPortalFromGameplay(session *PlayerSession) (PortalTravelResult, error) {
	if s == nil || session == nil {
		return PortalTravelResult{}, errors.New("server: nil player session")
	}
	if session.Dimension() != world.DimensionEnd {
		return s.TravelThroughEndPortal(session)
	}

	st := getPlayerPortalState(session)
	st.mu.Lock()
	st.inPortal = true
	st.portalCooldown = DefaultPortalCooldownTicks
	st.portalTime = 0
	showCredits := !st.seenCredits
	st.seenCredits = true
	if showCredits {
		st.pendingCreditsExit = true
		st.hiddenForEndCredits = true
	}
	st.mu.Unlock()

	if showCredits {
		s.DismountPlayerVehicle(session)
		snap := session.Snapshot()
		cx := int32(int64(math.Floor(snap.X)) >> 4)
		cz := int32(int64(math.Floor(snap.Z)) >> 4)
		removeBody := encodeRemoveEntitiesPacket(nil, []int32{session.EntityID})
		s.playersMu.RLock()
		viewers := make([]*PlayerSession, 0, len(s.players))
		for _, player := range s.players {
			if player != nil && player.IsJoined() && player.Profile.UUID != session.Profile.UUID {
				viewers = append(viewers, player)
			}
		}
		s.playersMu.RUnlock()
		for _, viewer := range viewers {
			if viewer.Dimension() != world.DimensionEnd || hasEntitySyncHandler(viewer) {
				continue
			}
			vSnap := viewer.Snapshot()
			vcx := int32(int64(math.Floor(vSnap.X)) >> 4)
			vcz := int32(int64(math.Floor(vSnap.Z)) >> 4)
			if chunkDistance(vcx, vcz, cx, cz) <= int32(vSnap.ViewDistance) && viewer.send != nil {
				_ = viewer.send(protocol.PlayRemoveEntities, removeBody)
			}
		}
		s.NotifyNearbyEntityTrackers(world.DimensionEnd, cx, cz)

		if session.send != nil {
			ev := protocol.NewWriter(5)
			ev.Byte(protocol.GameEventWinGame)
			ev.Float32(1.0)
			_ = session.send(protocol.PlayGameEvent, ev.Bytes())
		}
		return PortalTravelResult{
			Travelled:      true,
			FromDimension:  world.DimensionEnd,
			ToDimension:    world.DimensionEnd,
			ShowEndCredits: true,
		}, nil
	}

	toDim, destX, destY, destZ, yaw, pitch, invalidHome := s.resolveEndReturnSpawnWithCheck(session)
	s.AddPortalChunkTicket(toDim, destX, destZ)
	if invalidHome && session.send != nil {
		ev := protocol.NewWriter(5)
		ev.Byte(protocol.GameEventNoRespawnBlockAvailable)
		ev.Float32(0)
		_ = session.send(protocol.PlayGameEvent, ev.Bytes())
	}
	if vID := s.PlayerMountedVehicle(session); vID > 0 {
		if err := s.ChangeVehicleDimensionWithPassengers(vID, toDim, destX, destY, destZ, yaw); err != nil {
			return PortalTravelResult{}, err
		}
	} else {
		if err := s.ChangePlayerDimension(session, toDim, destX, destY, destZ, yaw, pitch); err != nil {
			return PortalTravelResult{}, err
		}
	}
	s.TriggerChangeDimension(session, toDim)
	return PortalTravelResult{
		Travelled:      true,
		FromDimension:  world.DimensionEnd,
		ToDimension:    toDim,
		DestX:          destX,
		DestY:          destY,
		DestZ:          destZ,
		ShowEndCredits: false,
	}, nil
}

// --- End Gateway (minecraft:end_gateway) ---

func placeEndGatewayCage(cache *world.Cache, gx, gy, gz int) {
	if cache == nil {
		return
	}
	bedrock, okB := world.BlockStateByName("minecraft:bedrock", nil)
	if !okB {
		bedrock = world.StateBedrock
	}
	gateway, okG := world.BlockStateByName("minecraft:end_gateway", nil)
	if !okG {
		gateway = bedrock
	}
	for dy := -2; dy <= 2; dy++ {
		absDY := dy
		if absDY < 0 {
			absDY = -absDY
		}
		for dx := -1; dx <= 1; dx++ {
			absDX := dx
			if absDX < 0 {
				absDX = -absDX
			}
			for dz := -1; dz <= 1; dz++ {
				absDZ := dz
				if absDZ < 0 {
					absDZ = -absDZ
				}
				tx, ty, tz := gx+dx, gy+dy, gz+dz
				switch {
				case dx == 0 && dy == 0 && dz == 0:
					cache.SetBlockWithLight(tx, ty, tz, gateway)
				case absDY == 2 && dx == 0 && dz == 0:
					cache.SetBlockWithLight(tx, ty, tz, bedrock)
				case absDY == 1 && (dx == 0 || dz == 0):
					cache.SetBlockWithLight(tx, ty, tz, bedrock)
				case dy == 0 && absDX+absDZ == 1:
					cache.SetBlockWithLight(tx, ty, tz, bedrock)
				default:
					cache.SetBlockWithLight(tx, ty, tz, world.StateAir)
				}
			}
		}
	}
}

func ensureOuterEndIslandSurface(cache *world.Cache, targetX, targetZ int) int {
	if cache == nil {
		return 60
	}
	if sy, ok := cache.SafeSpawnY(targetX, targetZ); ok && sy > 8 {
		return sy
	}
	endStone, ok := world.BlockStateByName("minecraft:end_stone", nil)
	if !ok {
		endStone = 1
	}
	const floorY = 59
	for dx := -2; dx <= 2; dx++ {
		for dz := -2; dz <= 2; dz++ {
			cache.SetBlockWithLight(targetX+dx, floorY-1, targetZ+dz, endStone)
			cache.SetBlockWithLight(targetX+dx, floorY, targetZ+dz, endStone)
			for dy := 1; dy <= 3; dy++ {
				cache.SetBlockWithLight(targetX+dx, floorY+dy, targetZ+dz, world.StateAir)
			}
		}
	}
	return floorY + 1
}

// GetOrCreateEndGatewayAt returns (or initializes) the EndGatewayBlockEntity at (gx, gy, gz) in dim.
// If the gateway is on the main End island (radius < 200) and has no ExitPortal yet,
// it links radially outward to ~1024 blocks in the End and generates a paired return
// gateway pointing back to (100, 49, 0).
func (s *Server) GetOrCreateEndGatewayAt(dim string, gx, gy, gz int) *EndGatewayBlockEntity {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	key := dimBlockKey{dim: normDim, pos: world.BlockPos{X: gx, Y: gy, Z: gz}}
	mgr := s.portalManager()
	mgr.mu.Lock()
	gw, exists := mgr.gateways[key]
	if !exists {
		gw = &EndGatewayBlockEntity{
			Dimension: normDim,
			X:         gx,
			Y:         gy,
			Z:         gz,
		}
		mgr.gateways[key] = gw
	}
	hasExit := gw.HasExitPortal
	mgr.mu.Unlock()

	if !hasExit {
		cache := s.DimensionChunks(normDim)
		// First check if worldgen / NewEndGatewayBlockEntity already attached a StructureBlockEntity at (gx, gy, gz).
		if cache != nil {
			if sbe, ok := cache.StructureBlockEntityAt(gx, gy, gz); ok {
				if exitPos, exactSBE, hasSBEExit := world.ParseEndGatewayBlockEntity(sbe); hasSBEExit {
					mgr.mu.Lock()
					gw.ExitPortal = world.BlockPos{X: exitPos[0], Y: exitPos[1], Z: exitPos[2]}
					gw.HasExitPortal = true
					gw.ExactTeleport = exactSBE
					hasExit = true
					mgr.mu.Unlock()
				}
			}
		}
		if !hasExit {
			distSq := gx*gx + gz*gz
			if normDim == world.DimensionEnd && distSq < 200*200 {
				dist := math.Hypot(float64(gx), float64(gz))
				ux, uz := 1.0, 0.0
				if dist > 1e-6 {
					ux = float64(gx) / dist
					uz = float64(gz) / dist
				}
				outX := int(math.Round(ux * EndGatewayOuterIslandRadius))
				outZ := int(math.Round(uz * EndGatewayOuterIslandRadius))
				surfY := ensureOuterEndIslandSurface(cache, outX, outZ)

				// Spawn paired return gateway 8 blocks above the outer island arrival point,
				// offset by (+4, 0) so the player does not land directly inside it.
				retX, retY, retZ := outX+4, surfY+8, outZ
				placeEndGatewayCage(cache, retX, retY, retZ)
				if cache != nil {
					retExit := [3]int{world.EndSpawnX, world.EndSpawnY, world.EndSpawnZ}
					ringExit := [3]int{outX, surfY, outZ}
					cache.AddStructureBlockEntity(world.NewEndGatewayBlockEntity(retX, retY, retZ, &retExit, false))
					cache.AddStructureBlockEntity(world.NewEndGatewayBlockEntity(gx, gy, gz, &ringExit, false))
				}
				retKey := dimBlockKey{dim: normDim, pos: world.BlockPos{X: retX, Y: retY, Z: retZ}}

				mgr.mu.Lock()
				gw.ExitPortal = world.BlockPos{X: outX, Y: surfY, Z: outZ}
				gw.HasExitPortal = true
				if _, hasRet := mgr.gateways[retKey]; !hasRet {
					mgr.gateways[retKey] = &EndGatewayBlockEntity{
						Dimension:     normDim,
						X:             retX,
						Y:             retY,
						Z:             retZ,
						ExitPortal:    world.BlockPos{X: world.EndSpawnX, Y: world.EndSpawnY, Z: world.EndSpawnZ},
						HasExitPortal: true,
					}
				}
				mgr.mu.Unlock()
			} else {
				mgr.mu.Lock()
				gw.ExitPortal = world.BlockPos{X: world.EndSpawnX, Y: world.EndSpawnY, Z: world.EndSpawnZ}
				gw.HasExitPortal = true
				mgr.mu.Unlock()
			}
		}
	}

	mgr.mu.Lock()
	cp := *gw
	mgr.mu.Unlock()
	return &cp
}

// DragonGatewayPositions computes the 20 vanilla End dragon gateway positions
// on the ring of radius 96 at Y = 75:
//
//	x = floor(96 * cos(2 * (-pi + 0.1 * pi * i)))
//	z = floor(96 * sin(2 * (-pi + 0.1 * pi * i)))
func DragonGatewayPositions() [EndDragonGatewayCount]world.BlockPos {
	var out [EndDragonGatewayCount]world.BlockPos
	for i := 0; i < EndDragonGatewayCount; i++ {
		pos := world.EndRingGatewayPos(i)
		out[i] = world.BlockPos{X: pos[0], Y: pos[1], Z: pos[2]}
	}
	return out
}

// RemainingDragonGatewayIndices returns a copy of the unspawned End dragon gateway
// ring indices (0..19).
func (s *Server) RemainingDragonGatewayIndices() []int {
	if s == nil {
		return nil
	}
	mgr := s.portalManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	cp := make([]int, len(mgr.dragonGateways))
	copy(cp, mgr.dragonGateways)
	return cp
}

// SpawnNextEndDragonGateway pops the next unspawned End gateway index from the
// 20-gateway ring (radius 96, Y=75), places its bedrock cage in minecraft:the_end,
// registers its EndGatewayBlockEntity (and paired outer-island return gateway),
// and broadcasts block updates. Returns (nil, false) once all 20 gateways have spawned.
func (s *Server) SpawnNextEndDragonGateway() (*EndGatewayBlockEntity, bool) {
	if s == nil {
		return nil, false
	}
	mgr := s.portalManager()
	mgr.mu.Lock()
	if len(mgr.dragonGateways) == 0 {
		mgr.mu.Unlock()
		return nil, false
	}
	idx := mgr.dragonGateways[0]
	mgr.dragonGateways = mgr.dragonGateways[1:]
	mgr.mu.Unlock()

	if idx < 0 || idx >= EndDragonGatewayCount {
		idx = 0
	}
	ring := DragonGatewayPositions()
	pos := ring[idx]
	endCache := s.DimensionChunks(world.DimensionEnd)
	if endCache != nil {
		placeEndGatewayCage(endCache, pos.X, pos.Y, pos.Z)
		for dy := -2; dy <= 2; dy++ {
			for dx := -1; dx <= 1; dx++ {
				for dz := -1; dz <= 1; dz++ {
					tx, ty, tz := pos.X+dx, pos.Y+dy, pos.Z+dz
					st := endCache.GetBlock(tx, ty, tz)
					w := protocol.NewWriter(12)
					w.Position(tx, ty, tz)
					w.VarInt(int32(st))
					s.BroadcastDimensionChunk(world.DimensionEnd, int32(tx>>4), int32(tz>>4), protocol.PlayBlockUpdate, w.Bytes())
				}
			}
		}
	}
	gw := s.RegisterSpawnedEndGateway(pos.X, pos.Y, pos.Z)
	if gw != nil {
		s.BroadcastDimensionChunk(world.DimensionEnd, int32(pos.X>>4), int32(pos.Z>>4), PlayBlockEntityDataCB, EncodeEndGatewayBlockEntityPacket(gw))
	}
	return gw, gw != nil
}

// RegisterSpawnedEndGateway is a hook called when a new End gateway is generated
// (e.g. after defeating the Ender Dragon) at (gx, gy, gz) in minecraft:the_end.
func (s *Server) RegisterSpawnedEndGateway(gx, gy, gz int) *EndGatewayBlockEntity {
	return s.GetOrCreateEndGatewayAt(world.DimensionEnd, gx, gy, gz)
}

// SetEndGatewayExit configures the ExitPortal and ExactTeleport flag of an End
// gateway at (gx, gy, gz) in dim.
func (s *Server) SetEndGatewayExit(dim string, gx, gy, gz int, exit world.BlockPos, exact bool) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	key := dimBlockKey{dim: normDim, pos: world.BlockPos{X: gx, Y: gy, Z: gz}}
	mgr := s.portalManager()
	mgr.mu.Lock()
	gw, ok := mgr.gateways[key]
	if !ok {
		gw = &EndGatewayBlockEntity{Dimension: normDim, X: gx, Y: gy, Z: gz}
		mgr.gateways[key] = gw
	}
	gw.ExitPortal = exit
	gw.HasExitPortal = true
	gw.ExactTeleport = exact
	cp := *gw
	mgr.mu.Unlock()
	if cache := s.DimensionChunks(normDim); cache != nil {
		if world.IsEndGatewayState(cache.GetBlock(gx, gy, gz)) {
			exitArr := [3]int{exit.X, exit.Y, exit.Z}
			cache.AddStructureBlockEntity(world.NewEndGatewayBlockEntity(gx, gy, gz, &exitArr, exact))
		}
	}
	s.BroadcastDimensionChunk(normDim, int32(gx>>4), int32(gz>>4), PlayBlockEntityDataCB, EncodeEndGatewayBlockEntityPacket(&cp))
}

// RemoveEndGatewayAt removes any tracked EndGatewayBlockEntity at (gx, gy, gz) in dim.
func (s *Server) RemoveEndGatewayAt(dim string, gx, gy, gz int) {
	if s == nil {
		return
	}
	key := dimBlockKey{dim: world.NormalizeDimension(dim), pos: world.BlockPos{X: gx, Y: gy, Z: gz}}
	mgr := s.portalManager()
	mgr.mu.Lock()
	delete(mgr.gateways, key)
	mgr.mu.Unlock()
}

// SendChunkEndGatewayBlockEntitiesToSession sends ClientboundBlockEntityDataPacket (0x06)
// for all End gateways in chunk (cx, cz) of dimension (discovering any chunk-embedded
// StructureBlockEntities from worldgen on the fly).
func (s *Server) SendChunkEndGatewayBlockEntitiesToSession(session *PlayerSession, dimension string, cx, cz int32) {
	if s == nil || session == nil || session.send == nil {
		return
	}
	normDim := world.NormalizeDimension(dimension)
	if cache := s.DimensionChunks(normDim); cache != nil {
		minX, maxX := int(cx)*16, int(cx)*16+15
		minZ, maxZ := int(cz)*16, int(cz)*16+15
		for x := minX; x <= maxX; x++ {
			for z := minZ; z <= maxZ; z++ {
				for y := 48; y <= 84; y++ {
					if sbe, ok := cache.StructureBlockEntityAt(x, y, z); ok && sbe.ID == "minecraft:end_gateway" {
						_ = s.GetOrCreateEndGatewayAt(normDim, sbe.X, sbe.Y, sbe.Z)
					}
				}
			}
		}
	}
	mgr := s.portalManager()
	mgr.mu.Lock()
	var packets [][]byte
	for _, gw := range mgr.gateways {
		if gw == nil || gw.Dimension != normDim {
			continue
		}
		if int32(gw.X>>4) == cx && int32(gw.Z>>4) == cz {
			packets = append(packets, EncodeEndGatewayBlockEntityPacket(gw))
		}
	}
	mgr.mu.Unlock()
	for _, pkt := range packets {
		if len(pkt) > 0 {
			_ = session.send(PlayBlockEntityDataCB, pkt)
		}
	}
}

func resolveEndGatewayArrival(cache *world.Cache, gw *EndGatewayBlockEntity) (destX, destY, destZ float64) {
	if gw == nil {
		return float64(world.EndSpawnX) + 0.5, float64(world.EndSpawnY), float64(world.EndSpawnZ) + 0.5
	}
	ex, ey, ez := gw.ExitPortal.X, gw.ExitPortal.Y, gw.ExitPortal.Z
	if gw.ExactTeleport || cache == nil {
		return float64(ex) + 0.5, float64(ey), float64(ez) + 0.5
	}
	if ex == world.EndSpawnX && ez == world.EndSpawnZ {
		world.EnsureEndSpawnPlatform(cache)
		return float64(world.EndSpawnX) + 0.5, float64(world.EndSpawnY), float64(world.EndSpawnZ) + 0.5
	}
	for r := 0; r <= 5; r++ {
		for dx := -r; dx <= r; dx++ {
			for dz := -r; dz <= r; dz++ {
				for dy := 2; dy >= -2; dy-- {
					tx, ty, tz := ex+dx, ey+dy, ez+dz
					floor := cache.GetBlock(tx, ty-1, tz)
					if floor == world.StateAir || floor == world.StateBedrock || world.IsEndGatewayState(floor) {
						continue
					}
					if cache.GetBlock(tx, ty, tz) == world.StateAir && cache.GetBlock(tx, ty+1, tz) == world.StateAir {
						return float64(tx) + 0.5, float64(ty), float64(tz) + 0.5
					}
				}
			}
		}
	}
	surfY := ensureOuterEndIslandSurface(cache, ex, ez)
	return float64(ex) + 0.5, float64(surfY), float64(ez) + 0.5
}

func (s *Server) broadcastEndGatewayBeamEvent(dim string, gx, gy, gz int) {
	if s == nil {
		return
	}
	normDim := world.NormalizeDimension(dim)
	blockID, ok := world.BlockRegistryID("minecraft:end_gateway")
	if !ok || blockID < 0 {
		blockID = int32(registry.Index("minecraft:block", "minecraft:end_gateway"))
	}
	if blockID < 0 {
		blockID = 0
	}
	s.BroadcastDimensionChunk(normDim, int32(gx>>4), int32(gz>>4), PlayBlockEventCB,
		EncodeBlockEventPacket(gx, gy, gz, blockID, 1, 0))
}

// TravelThroughEndGateway teleports session through the minecraft:end_gateway block at (gx, gy, gz).
func (s *Server) TravelThroughEndGateway(session *PlayerSession, gx, gy, gz int) (PortalTravelResult, error) {
	if s == nil || session == nil {
		return PortalTravelResult{}, errors.New("server: nil player session")
	}
	dim := session.Dimension()
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return PortalTravelResult{}, nil
	}
	gw := s.GetOrCreateEndGatewayAt(dim, gx, gy, gz)
	if gw == nil {
		return PortalTravelResult{}, nil
	}
	destX, destY, destZ := resolveEndGatewayArrival(cache, gw)
	s.AddPortalChunkTicket(dim, destX, destZ)

	normDim := world.NormalizeDimension(dim)
	key := dimBlockKey{dim: normDim, pos: world.BlockPos{X: gx, Y: gy, Z: gz}}
	mgr := s.portalManager()
	var updatedGW *EndGatewayBlockEntity
	mgr.mu.Lock()
	if stored, ok := mgr.gateways[key]; ok {
		stored.TeleportCooldown = DefaultEndGatewayCooldownTicks
		cp := *stored
		updatedGW = &cp
	}
	mgr.mu.Unlock()
	if updatedGW != nil {
		s.BroadcastDimensionChunk(normDim, int32(gx>>4), int32(gz>>4), PlayBlockEntityDataCB,
			EncodeEndGatewayBlockEntityPacket(updatedGW))
	}
	s.broadcastEndGatewayBeamEvent(dim, gx, gy, gz)

	st := getPlayerPortalState(session)
	st.mu.Lock()
	st.inPortal = true
	st.portalCooldown = DefaultPortalCooldownTicks
	st.portalTime = 0
	st.mu.Unlock()

	snap := session.Snapshot()
	if vID := s.PlayerMountedVehicle(session); vID > 0 {
		if err := s.ChangeVehicleDimensionWithPassengers(vID, dim, destX, destY, destZ, snap.Yaw); err != nil {
			return PortalTravelResult{}, err
		}
	} else {
		if err := s.TeleportPlayer(session, destX, destY, destZ, snap.Yaw, snap.Pitch); err != nil {
			return PortalTravelResult{}, err
		}
	}
	s.TriggerEnterEndGateway(session)
	return PortalTravelResult{
		Travelled:     true,
		FromDimension: dim,
		ToDimension:   dim,
		DestX:         destX,
		DestY:         destY,
		DestZ:         destZ,
	}, nil
}

// CheckEnderPearlGateway checks whether an ender pearl thrown by session at (x, y, z)
// in dim hit or entered a minecraft:end_gateway block, and if so teleports session
// through the gateway.
func (s *Server) CheckEnderPearlGateway(session *PlayerSession, dim string, x, y, z float64) (PortalTravelResult, bool) {
	if s == nil || session == nil {
		return PortalTravelResult{}, false
	}
	normDim := world.NormalizeDimension(dim)
	s.RegisterEnderPearlChunkTicket(normDim, x, z)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return PortalTravelResult{}, false
	}
	bx, by, bz := int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z))
	if !world.IsEndGatewayState(cache.GetBlock(bx, by, bz)) {
		return PortalTravelResult{}, false
	}
	res, err := s.TravelThroughEndGateway(session, bx, by, bz)
	if err != nil || !res.Travelled {
		return PortalTravelResult{}, false
	}
	return res, true
}
