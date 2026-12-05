// Minecart rail placement, elevation geometry, furnace/TNT/hopper minecart
// behaviors, powered/detector/activator rail logic, and per-tick rail physics.
package server

import (
	"math"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Minecart Rail Physics & Variants (3 & 4) ---

// ResolveRailPlacementAt computes the placed rail block state (shape, curve,
// ascending slope, and initial redstone powered state) at (x, y, z).
func ResolveRailPlacementAt(cache *world.Cache, x, y, z int, baseState uint16, playerHorizFacing string) uint16 {
	if !isRailBlock(baseState) {
		return baseState
	}
	name := world.BlockName(baseState)
	shape := "north_south"
	if playerHorizFacing == "east" || playerHorizFacing == "west" {
		shape = "east_west"
	}

	if cache != nil {
		hasRailAt := func(rx, ry, rz int) bool {
			if ry >= world.MinY && ry < world.MinY+world.WorldHeight && isRailBlock(cache.GetBlock(rx, ry, rz)) {
				return true
			}
			if ry+1 < world.MinY+world.WorldHeight && isRailBlock(cache.GetBlock(rx, ry+1, rz)) {
				return true
			}
			if ry-1 >= world.MinY && isRailBlock(cache.GetBlock(rx, ry-1, rz)) {
				return true
			}
			return false
		}
		hasN := hasRailAt(x, y, z-1)
		hasS := hasRailAt(x, y, z+1)
		hasW := hasRailAt(x-1, y, z)
		hasE := hasRailAt(x+1, y, z)

		if (hasN || hasS) && !hasW && !hasE {
			shape = "north_south"
		} else if (hasW || hasE) && !hasN && !hasS {
			shape = "east_west"
		} else if name == "minecraft:rail" {
			switch {
			case hasS && hasE && !hasN && !hasW:
				shape = "south_east"
			case hasS && hasW && !hasN && !hasE:
				shape = "south_west"
			case hasN && hasW && !hasS && !hasE:
				shape = "north_west"
			case hasN && hasE && !hasS && !hasW:
				shape = "north_east"
			}
		}

		if y+1 < world.MinY+world.WorldHeight {
			switch shape {
			case "north_south":
				if isRailBlock(cache.GetBlock(x, y+1, z-1)) {
					shape = "ascending_north"
				} else if isRailBlock(cache.GetBlock(x, y+1, z+1)) {
					shape = "ascending_south"
				}
			case "east_west":
				if isRailBlock(cache.GetBlock(x+1, y+1, z)) {
					shape = "ascending_east"
				} else if isRailBlock(cache.GetBlock(x-1, y+1, z)) {
					shape = "ascending_west"
				}
			}
		}
	}

	out := baseState
	if st, ok := world.WithBlockProperty(out, "shape", shape); ok {
		out = st
	}
	if cache != nil && (name == "minecraft:powered_rail" || name == "minecraft:activator_rail") {
		if cache.IsBlockPowered(x, y, z) {
			if st, ok := world.WithBlockProperty(out, "powered", "true"); ok {
				out = st
			}
		}
	}
	return out
}

func railShapeProperty(state uint16) string {
	initVehicleBlockTable()
	info := vehicleBlockTable[state]
	if info&vblkRailKindMask != 0 {
		return railShapeNames[info&vblkRailShapeMask]
	}
	_, props, ok := world.BlockStateProperties(state)
	if !ok {
		return "north_south"
	}
	if sh := props["shape"]; sh != "" {
		return sh
	}
	return "north_south"
}

func railPoweredProperty(state uint16) bool {
	initVehicleBlockTable()
	return vehicleBlockTable[state]&vblkPoweredBit != 0
}

func detectorRailStateForPowered(curState uint16, powered bool) (uint16, bool) {
	initVehicleBlockTable()
	info := vehicleBlockTable[curState]
	if info&vblkRailKindMask != vblkRailKindDetector {
		return 0, false
	}
	shape := info & vblkRailShapeMask
	wl := 0
	if info&vblkWaterloggedBit != 0 {
		wl = 1
	}
	pw := 0
	if powered {
		pw = 1
	}
	if shape < 10 {
		if next := detectorRailToggleTable[shape][wl][pw]; next != 0 {
			return next, true
		}
	}
	return 0, false
}

func railElevationAtShape(shape uint16, x float64, railY int, z float64) float64 {
	baseY := float64(railY) + 0.0625
	switch shape {
	case vblkRailShapeAscEast:
		fracX := x - math.Floor(x)
		if fracX < 0 {
			fracX = 0
		} else if fracX > 1 {
			fracX = 1
		}
		return baseY + fracX
	case vblkRailShapeAscWest:
		frac := 1.0 - (x - math.Floor(x))
		if frac < 0 {
			frac = 0
		} else if frac > 1 {
			frac = 1
		}
		return baseY + frac
	case vblkRailShapeAscNorth:
		frac := 1.0 - (z - math.Floor(z))
		if frac < 0 {
			frac = 0
		} else if frac > 1 {
			frac = 1
		}
		return baseY + frac
	case vblkRailShapeAscSouth:
		fracZ := z - math.Floor(z)
		if fracZ < 0 {
			fracZ = 0
		} else if fracZ > 1 {
			fracZ = 1
		}
		return baseY + fracZ
	default:
		return baseY
	}
}

func railElevationAt(railState uint16, x float64, railY int, z float64) float64 {
	initVehicleBlockTable()
	return railElevationAtShape(vehicleBlockTable[railState]&vblkRailShapeMask, x, railY, z)
}

// RefuelFurnaceMinecart adds 3600 ticks of fuel to a `minecraft:furnace_minecart`
// when right-clicked with `minecraft:coal` or `minecraft:charcoal`, setting its
// push direction along session's horizontal look vector.
func (s *Server) RefuelFurnaceMinecart(session *PlayerSession, entityID int32) bool {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != EntityTypeFurnaceMinecart {
		return false
	}
	held := session.HeldItem()
	if held.IsEmpty() {
		return false
	}
	itemID := canonicalResourceName(held.ResolvedID())
	if itemID != "minecraft:coal" && itemID != "minecraft:charcoal" {
		return false
	}
	session.mu.RLock()
	gameMode := session.gameMode
	yaw := session.yaw
	session.mu.RUnlock()
	if gameMode == GameModeSpectator {
		return false
	}
	if gameMode != GameModeCreative {
		if _, _, ok := s.ConsumeHeldItem(session, 1); !ok {
			return false
		}
	}

	st := s.ensureVehicleState(entityID)
	if st == nil {
		return false
	}
	lx, _, lz := ElytraLookVector(yaw, 0)
	horizLen := math.Hypot(lx, lz)
	if horizLen > 1e-6 {
		lx /= horizLen
		lz /= horizLen
	}

	mgr := s.vehicleManager()
	mgr.mu.Lock()
	if st.Fuel+FurnaceMinecartFuelPerCoal <= FurnaceMinecartMaxFuel {
		st.Fuel += FurnaceMinecartFuelPerCoal
	} else {
		st.Fuel = FurnaceMinecartMaxFuel
	}
	st.PushX = lx
	st.PushZ = lz
	lit := st.Fuel > 0
	mgr.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlaySetEntityData,
		EncodeFurnaceMinecartDataPacket(entityID, lit))
	return true
}

// PrimeTNTMinecart ignites a `minecraft:tnt_minecart` with the specified fuse
// duration in ticks (default 80 ticks = 4.0s).
func (s *Server) PrimeTNTMinecart(entityID int32, fuseTicks int) bool {
	if s == nil || s.entities == nil || entityID <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != EntityTypeTNTMinecart {
		return false
	}
	if fuseTicks <= 0 {
		fuseTicks = TNTMinecartDefaultFuseTicks
	}
	st := s.ensureVehicleState(entityID)
	if st == nil {
		return false
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	if st.FuseTicks >= 0 {
		mgr.mu.Unlock()
		return false
	}
	st.FuseTicks = fuseTicks
	mgr.mu.Unlock()

	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.tnt.primed", SoundSourceBlocks, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
	s.EmitVibration(VibrationEvent{
		Dimension:      dim,
		Type:           GameEventPrimeFuse,
		X:              ent.X,
		Y:              ent.Y,
		Z:              ent.Z,
		SourceEntityID: entityID,
	})
	return true
}

// DetonateTNTMinecart explodes a `minecraft:tnt_minecart`, damaging nearby
// players, mobs, and decorations, destroying nearby non-rail blocks (when
// griefing is enabled), removing the minecart entity, and emitting GameEventExplode.
func (s *Server) DetonateTNTMinecart(entityID int32) (playersDamaged, blocksDestroyed int) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return 0, 0
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != EntityTypeTNTMinecart {
		return 0, 0
	}
	dim := ent.EffectiveDimension()
	ex, ey, ez := ent.X, ent.Y, ent.Z
	cp := ent.ChunkPos()

	s.RemoveVehicle(entityID)

	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.generic.explode", SoundSourceBlocks, ex, ey, ez, 4.0, 0.8, 0))
	s.DamageDecorationsInRadius(dim, ex, ey, ez, TNTMinecartExplosionRadius*2.0, 28.0, "explosion")
	s.EmitVibration(VibrationEvent{
		Dimension:      dim,
		Type:           GameEventExplode,
		X:              ex,
		Y:              ey,
		Z:              ez,
		SourceEntityID: entityID,
	})

	// Damage nearby players and mobs within radius 8.0.
	maxDist := TNTMinecartExplosionRadius * 2.0
	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		ps := p.Snapshot()
		if world.NormalizeDimension(ps.Dimension) != dim || ps.GameMode == GameModeSpectator || ps.GameMode == GameModeCreative {
			continue
		}
		dist := math.Sqrt(sqFloat(ps.X-ex) + sqFloat(ps.Y-ey) + sqFloat(ps.Z-ez))
		if dist > maxDist {
			continue
		}
		impact := 1.0 - (dist / maxDist)
		dmg := float32((impact*impact+impact)*0.5*7.0*maxDist + 1.0)
		if s.DamagePlayerWithArmor(p, dmg, "explosion") > 0 {
			playersDamaged++
		}
	}

	nearby := s.entities.AppendInChunkRange(nil, cp.X, cp.Z, 1)
	for i := range nearby {
		other := &nearby[i]
		if other.ID == entityID || other.IsItem() || other.IsExperienceOrb() ||
			other.EffectiveDimension() != dim || IsDecorationEntity(other.TypeName) {
			continue
		}
		dist := math.Sqrt(sqFloat(other.X-ex) + sqFloat(other.Y-ey) + sqFloat(other.Z-ez))
		if dist > maxDist {
			continue
		}
		impact := 1.0 - (dist / maxDist)
		dmg := float32((impact*impact+impact)*0.5*7.0*maxDist + 1.0)
		if IsVehicleEntity(other.TypeName) {
			s.DamageVehicle(other.ID, dmg*10.0, nil)
			continue
		}
		s.applyDamageToMob(other, dmg, nil, 0.4, false, false)
	}

	// Destroy nearby blocks (Vanilla: TNT minecart explosions do NOT destroy rails or blocks directly under rails).
	if cache := s.DimensionChunks(dim); cache != nil && s.CreeperBlockGriefing() {
		bx0, by0, bz0 := int(math.Floor(ex)), int(math.Floor(ey)), int(math.Floor(ez))
		var changes []world.BlockChange
		var lightChunks []world.ChunkPos
		seenLight := make(map[world.ChunkPos]bool)
		for dy := -2; dy <= 2; dy++ {
			ty := by0 + dy
			if ty <= world.MinY || ty >= world.MinY+world.WorldHeight-1 {
				continue
			}
			for dx := -2; dx <= 2; dx++ {
				for dz := -2; dz <= 2; dz++ {
					if dx*dx+dy*dy+dz*dz > 6 {
						continue
					}
					tx, tz := bx0+dx, bz0+dz
					st := cache.GetBlock(tx, ty, tz)
					if st == world.StateAir || st == world.StateBedrock || st == world.StateWater || st == world.StateLava ||
						isRailBlock(st) || isRailBlock(cache.GetBlock(tx, ty+1, tz)) {
						continue
					}
					name := world.BlockName(st)
					if name == "minecraft:obsidian" || name == "minecraft:crying_obsidian" ||
						name == "minecraft:end_portal_frame" || name == "minecraft:end_portal" ||
						name == "minecraft:nether_portal" || name == "minecraft:barrier" ||
						name == "minecraft:ancient_debris" {
						continue
					}
					if valid, lc := cache.SetBlockWithLight(tx, ty, tz, world.StateAir); valid {
						blocksDestroyed++
						s.OnWorkstationBlockBroken(dim, tx, ty, tz)
						changes = append(changes, world.BlockChange{
							Pos:      world.BlockPos{X: tx, Y: ty, Z: tz},
							OldState: st,
							NewState: world.StateAir,
						})
						for _, lcp := range lc {
							if !seenLight[lcp] {
								seenLight[lcp] = true
								lightChunks = append(lightChunks, lcp)
							}
						}
					}
				}
			}
		}
		if len(changes) > 0 || len(lightChunks) > 0 {
			s.broadcastDimensionBlockChanges(dim, cache, changes, lightChunks)
		}
	}
	return playersDamaged, blocksDestroyed
}

// IsHopperMinecartEnabled reports whether a `minecraft:hopper_minecart` is
// currently unlocked/enabled (not disabled by a powered activator_rail).
func (s *Server) IsHopperMinecartEnabled(entityID int32) bool {
	st, ok := s.VehicleStateByID(entityID)
	return ok && st.HopperEnabled
}

// SetHopperMinecartEnabled sets whether a `minecraft:hopper_minecart` is enabled.
func (s *Server) SetHopperMinecartEnabled(entityID int32, enabled bool) bool {
	st := s.ensureVehicleState(entityID)
	if st == nil {
		return false
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	st.HopperEnabled = enabled
	mgr.mu.Unlock()
	return true
}

func (s *Server) isVehicleOnPoweredActivatorRail(ent *world.Entity) bool {
	if s == nil || ent == nil {
		return false
	}
	cache := s.DimensionChunks(ent.EffectiveDimension())
	if cache == nil {
		return false
	}
	initVehicleBlockTable()
	bx, by, bz := int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z))
	st := cache.GetBlock(bx, by, bz)
	info := vehicleBlockTable[st]
	if info&vblkRailKindMask == 0 && by > world.MinY {
		st = cache.GetBlock(bx, by-1, bz)
		info = vehicleBlockTable[st]
	}
	return info&vblkRailKindMask == vblkRailKindActivator && info&vblkPoweredBit != 0
}

func (s *Server) applyMinecartRailTrigger(mgr *serverVehicleManager, entityID int32, dim string, cache *world.Cache, kind vehicleKind, bx, by, bz int, railState, railInfo uint16) {
	switch railInfo & vblkRailKindMask {
	case vblkRailKindDetector:
		s.activateDetectorRailAtWithMgr(mgr, dim, cache, bx, by, bz, railState, railInfo)

	case vblkRailKindActivator:
		powered := railInfo&vblkPoweredBit != 0
		switch kind {
		case vehicleKindMinecart:
			if powered {
				s.DismountAllVehiclePassengers(entityID)
			}
		case vehicleKindTNTMinecart:
			if powered {
				s.PrimeTNTMinecart(entityID, TNTMinecartRailPrimeTicks)
			}
		case vehicleKindHopperMinecart:
			wantEnabled := !powered
			mgr.mu.Lock()
			if st := mgr.vehicles[entityID]; st != nil {
				st.HopperEnabled = wantEnabled
				mgr.mu.Unlock()
			} else {
				mgr.mu.Unlock()
				s.SetHopperMinecartEnabled(entityID, wantEnabled)
			}
		}
	}
}

func (s *Server) evaluateMinecartRailTriggers(entityID int32) {
	if s == nil || s.entities == nil {
		return
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return
	}
	kind := classifyVehicleKind(ent.TypeName)
	if !kind.isMinecart() {
		return
	}
	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return
	}
	initVehicleBlockTable()
	bx, by, bz := int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z))
	railState := cache.GetBlock(bx, by, bz)
	railInfo := vehicleBlockTable[railState]
	if railInfo&vblkRailKindMask == 0 && by > world.MinY {
		below := cache.GetBlock(bx, by-1, bz)
		belowInfo := vehicleBlockTable[below]
		if belowInfo&vblkRailKindMask != 0 {
			by--
			railState = below
			railInfo = belowInfo
		}
	}
	railKind := railInfo & vblkRailKindMask
	if railKind != vblkRailKindDetector && railKind != vblkRailKindActivator {
		return
	}
	s.applyMinecartRailTrigger(s.vehicleManager(), entityID, dim, cache, kind, bx, by, bz, railState, railInfo)
}

func (s *Server) activateDetectorRailAtWithMgr(mgr *serverVehicleManager, dim string, cache *world.Cache, x, y, z int, railState, railInfo uint16) {
	key := dimBlockKey{dim: dim, pos: world.BlockPos{X: x, Y: y, Z: z}}
	mgr.mu.Lock()
	mgr.activeDetectorRails[key] = DetectorRailCheckIntervalTicks
	mgr.detectorRailCount.Store(int32(len(mgr.activeDetectorRails)))
	hook := mgr.detectorRailHook
	mgr.mu.Unlock()

	if railInfo&vblkPoweredBit == 0 {
		nextState, ok := detectorRailStateForPowered(railState, true)
		if !ok {
			_, props, propOK := world.BlockStateProperties(railState)
			if !propOK {
				props = map[string]string{"shape": "north_south"}
			}
			cpProps := make(map[string]string, len(props)+1)
			for k, v := range props {
				cpProps[k] = v
			}
			cpProps["powered"] = "true"
			nextState, ok = world.BlockStateByName("minecraft:detector_rail", cpProps)
		}
		if ok {
			s.BindNoteBlockAndJukeboxRedstone(dim)
			if valid, lc := cache.SetBlockWithLight(x, y, z, nextState); valid {
				s.broadcastDimensionBlockChanges(dim, cache, []world.BlockChange{
					{Pos: world.BlockPos{X: x, Y: y, Z: z}, OldState: railState, NewState: nextState},
				}, lc)
				if nbRes := cache.UpdateNeighbors(x, y, z); len(nbRes.Changes) > 0 || len(nbRes.LightChanged) > 0 {
					s.broadcastDimensionBlockChanges(dim, cache, nbRes.Changes, nbRes.LightChanged)
				}
				if y > world.MinY {
					if nbBelow := cache.UpdateNeighbors(x, y-1, z); len(nbBelow.Changes) > 0 || len(nbBelow.LightChanged) > 0 {
						s.broadcastDimensionBlockChanges(dim, cache, nbBelow.Changes, nbBelow.LightChanged)
					}
				}
				if compRes := s.UpdateComparatorsAt(dim, x, y, z); len(compRes.Changes) > 0 || len(compRes.LightChanged) > 0 {
					s.broadcastDimensionBlockChanges(dim, cache, compRes.Changes, compRes.LightChanged)
				}
				if hook != nil {
					hook(s, dim, x, y, z, true)
				}
			}
		}
	}
}

func (s *Server) tickDetectorRailsWithCtx(mgr *serverVehicleManager, sc *vehicleTickScratch) {
	if mgr.detectorRailCount.Load() == 0 {
		return
	}
	mgr.mu.Lock()
	if len(mgr.activeDetectorRails) == 0 {
		mgr.detectorRailCount.Store(0)
		mgr.mu.Unlock()
		return
	}
	toCheck := sc.detectorKeys[:0]
	for k, rem := range mgr.activeDetectorRails {
		rem--
		if rem <= 0 {
			toCheck = append(toCheck, k)
		} else {
			mgr.activeDetectorRails[k] = rem
		}
	}
	sc.detectorKeys = toCheck
	hook := mgr.detectorRailHook
	mgr.mu.Unlock()

	for _, key := range toCheck {
		cache := s.vehicleDimensionCache(sc, key.dim)
		if cache == nil {
			mgr.mu.Lock()
			delete(mgr.activeDetectorRails, key)
			mgr.detectorRailCount.Store(int32(len(mgr.activeDetectorRails)))
			mgr.mu.Unlock()
			continue
		}
		curState := cache.GetBlock(key.pos.X, key.pos.Y, key.pos.Z)
		curInfo := vehicleBlockTable[curState]
		if curInfo&vblkRailKindMask != vblkRailKindDetector {
			mgr.mu.Lock()
			delete(mgr.activeDetectorRails, key)
			mgr.detectorRailCount.Store(int32(len(mgr.activeDetectorRails)))
			mgr.mu.Unlock()
			continue
		}
		if s.hasMinecartOnRailAt(key.dim, key.pos.X, key.pos.Y, key.pos.Z) {
			mgr.mu.Lock()
			mgr.activeDetectorRails[key] = DetectorRailCheckIntervalTicks
			mgr.detectorRailCount.Store(int32(len(mgr.activeDetectorRails)))
			mgr.mu.Unlock()
			continue
		}
		mgr.mu.Lock()
		delete(mgr.activeDetectorRails, key)
		mgr.detectorRailCount.Store(int32(len(mgr.activeDetectorRails)))
		mgr.mu.Unlock()

		if curInfo&vblkPoweredBit != 0 {
			nextState, ok := detectorRailStateForPowered(curState, false)
			if !ok {
				_, props, _ := world.BlockStateProperties(curState)
				cpProps := make(map[string]string, len(props)+1)
				for k, v := range props {
					cpProps[k] = v
				}
				cpProps["powered"] = "false"
				nextState, ok = world.BlockStateByName("minecraft:detector_rail", cpProps)
			}
			if ok {
				s.BindNoteBlockAndJukeboxRedstone(key.dim)
				if valid, lc := cache.SetBlockWithLight(key.pos.X, key.pos.Y, key.pos.Z, nextState); valid {
					s.broadcastDimensionBlockChanges(key.dim, cache, []world.BlockChange{
						{Pos: key.pos, OldState: curState, NewState: nextState},
					}, lc)
					if nbRes := cache.UpdateNeighbors(key.pos.X, key.pos.Y, key.pos.Z); len(nbRes.Changes) > 0 || len(nbRes.LightChanged) > 0 {
						s.broadcastDimensionBlockChanges(key.dim, cache, nbRes.Changes, nbRes.LightChanged)
					}
					if key.pos.Y > world.MinY {
						if nbBelow := cache.UpdateNeighbors(key.pos.X, key.pos.Y-1, key.pos.Z); len(nbBelow.Changes) > 0 || len(nbBelow.LightChanged) > 0 {
							s.broadcastDimensionBlockChanges(key.dim, cache, nbBelow.Changes, nbBelow.LightChanged)
						}
					}
					if compRes := s.UpdateComparatorsAt(key.dim, key.pos.X, key.pos.Y, key.pos.Z); len(compRes.Changes) > 0 || len(compRes.LightChanged) > 0 {
						s.broadcastDimensionBlockChanges(key.dim, cache, compRes.Changes, compRes.LightChanged)
					}
					if hook != nil {
						hook(s, key.dim, key.pos.X, key.pos.Y, key.pos.Z, false)
					}
				}
			}
		}
	}
}

func (s *Server) refreshVehicleDetectorRailComparators(entityID int32) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsMinecartEntity(ent.TypeName) {
		return
	}
	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return
	}
	initVehicleBlockTable()
	bx, by, bz := int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z))
	if vehicleBlockTable[cache.GetBlock(bx, by, bz)]&vblkRailKindMask != vblkRailKindDetector {
		if by > world.MinY && vehicleBlockTable[cache.GetBlock(bx, by-1, bz)]&vblkRailKindMask == vblkRailKindDetector {
			by--
		} else {
			return
		}
	}
	if compRes := s.UpdateComparatorsAt(dim, bx, by, bz); len(compRes.Changes) > 0 || len(compRes.LightChanged) > 0 {
		s.broadcastDimensionBlockChanges(dim, cache, compRes.Changes, compRes.LightChanged)
	}
}

func (s *Server) hasMinecartOnRailAt(dim string, rx, ry, rz int) bool {
	if s == nil || s.entities == nil {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	cx, cz := int32(rx>>4), int32(rz>>4)
	found := false
	s.entities.ForEachInChunkRange(cx, cz, 1, func(ent world.Entity) {
		if found {
			return
		}
		bx, by, bz := int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z))
		if bx != rx || bz != rz || (by != ry && by != ry+1) {
			return
		}
		if !IsMinecartEntity(ent.TypeName) || ent.EffectiveDimension() != normDim {
			return
		}
		found = true
	})
	return found
}

// DetectorRailComparatorOutput computes the redstone comparator signal strength
// (0..15) for a `minecraft:detector_rail` at (dim, x, y, z):
//   - If a `minecraft:chest_minecart` or `minecraft:hopper_minecart` is on the rail,
//     returns its container fullness signal (0..15).
//   - If a `minecraft:minecart` with a passenger is on the rail, returns 15.
func (s *Server) DetectorRailComparatorOutput(dim string, x, y, z int) int {
	if s == nil || s.entities == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	cx, cz := int32(x>>4), int32(z>>4)
	var idBuf [4]int32
	ids := idBuf[:0]
	s.entities.ForEachInChunkRange(cx, cz, 1, func(ent world.Entity) {
		bx, by, bz := int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z))
		if bx != x || bz != z || (by != y && by != y+1) {
			return
		}
		if !IsMinecartEntity(ent.TypeName) || ent.EffectiveDimension() != normDim {
			return
		}
		ids = append(ids, ent.ID)
	})
	if len(ids) == 0 {
		return 0
	}
	mgr := s.peekVehicleManager()
	for _, id := range ids {
		if mgr != nil {
			mgr.mu.Lock()
			st, ok := mgr.vehicles[id]
			if ok && st != nil {
				switch st.TypeName {
				case EntityTypeChestMinecart:
					sig := computeSlotsComparatorSignal(st.Items[:VehicleChestSlotCount])
					mgr.mu.Unlock()
					return sig
				case EntityTypeHopperMinecart:
					sig := computeSlotsComparatorSignal(st.Items[:HopperMinecartSlotCount])
					mgr.mu.Unlock()
					return sig
				case EntityTypeMinecart:
					occupied := len(st.Passengers) > 0
					mgr.mu.Unlock()
					if occupied {
						return 15
					}
					continue
				default:
					mgr.mu.Unlock()
					continue
				}
			}
			mgr.mu.Unlock()
		}
		st, ok := s.VehicleStateByID(id)
		if !ok {
			continue
		}
		switch st.TypeName {
		case EntityTypeChestMinecart:
			return computeSlotsComparatorSignal(st.Items[:VehicleChestSlotCount])
		case EntityTypeHopperMinecart:
			return computeSlotsComparatorSignal(st.Items[:HopperMinecartSlotCount])
		case EntityTypeMinecart:
			if len(st.Passengers) > 0 {
				return 15
			}
		}
	}
	return 0
}

func computeSlotsComparatorSignal(slots []world.ItemStack) int {
	if len(slots) == 0 {
		return 0
	}
	var sumFrac float64
	nonEmpty := 0
	for _, st := range slots {
		if st.IsEmpty() || st.Count <= 0 {
			continue
		}
		nonEmpty++
		maxStack := float64(MaxItemStackSize)
		if IsDamageableItem(st.ResolvedID()) || st.ResolvedID() == "minecraft:potion" ||
			st.ResolvedID() == "minecraft:splash_potion" || st.ResolvedID() == "minecraft:lingering_potion" {
			maxStack = 1.0
		}
		frac := float64(st.Count) / maxStack
		if frac > 1.0 {
			frac = 1.0
		}
		sumFrac += frac
	}
	if nonEmpty == 0 {
		return 0
	}
	avg := sumFrac / float64(len(slots))
	return int(math.Floor(avg*14.0)) + 1
}

func (s *Server) tickSingleMinecartWithCtx(mgr *serverVehicleManager, sc *vehicleTickScratch, entityID int32, ent *world.Entity, dim string, snap *vehicleTickSnap) {
	cache := s.vehicleDimensionCache(sc, dim)
	vx := float64(ent.VelocityX) / 8000.0
	vy := float64(ent.VelocityY) / 8000.0
	vz := float64(ent.VelocityZ) / 8000.0

	kind := snap.kind
	hasPassengers := snap.passCount > 0

	if snap.furnaceLitChanged {
		cp := ent.ChunkPos()
		broadcastFurnaceMinecartData(sc, dim, cp.X, cp.Z, entityID, snap.furnaceNowLit)
	}

	// Check if on a rail block (single GetColumnBlocks for by-1..by).
	bx, by, bz := int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z))
	var railState, railInfo uint16
	onRail := false
	if cache != nil {
		if by > world.MinY {
			var colBuf [2]uint16
			loY, hiY := cache.GetColumnBlocks(bx, bz, by-1, by, colBuf[:])
			cand := vehicleColStateAt(colBuf[:], loY, hiY, by)
			candInfo := vehicleBlockTable[cand]
			if candInfo&vblkRailKindMask != 0 {
				railState = cand
				railInfo = candInfo
				onRail = true
			} else {
				below := vehicleColStateAt(colBuf[:], loY, hiY, by-1)
				belowInfo := vehicleBlockTable[below]
				if belowInfo&vblkRailKindMask != 0 {
					by--
					railState = below
					railInfo = belowInfo
					onRail = true
				}
			}
		} else {
			cand := cache.GetBlock(bx, by, bz)
			candInfo := vehicleBlockTable[cand]
			if candInfo&vblkRailKindMask != 0 {
				railState = cand
				railInfo = candInfo
				onRail = true
			}
		}
	}

	nextX, nextY, nextZ := ent.X, ent.Y, ent.Z
	nextYaw := ent.Yaw
	onGround := ent.OnGround

	finalOnRail := false
	finalBX, finalBY, finalBZ := bx, by, bz
	finalRailState, finalRailInfo := railState, railInfo

	if onRail {
		shape := railInfo & vblkRailShapeMask
		railKind := railInfo & vblkRailKindMask
		powered := railInfo&vblkPoweredBit != 0

		// 1. Slope gravity on ascending rails.
		slopeAccel := MinecartSlopeGravity
		switch shape {
		case vblkRailShapeAscEast:
			vx -= slopeAccel
		case vblkRailShapeAscWest:
			vx += slopeAccel
		case vblkRailShapeAscNorth:
			vz += slopeAccel
		case vblkRailShapeAscSouth:
			vz -= slopeAccel
		}

		// 2. Player passenger forward input nudge on rails.
		if snap.hasDriver && snap.driverInput.Forward {
			if vx*vx+vz*vz < 0.01 {
				rad := float64(ent.Yaw) * math.Pi / 180.0
				vx += -math.Sin(rad) * 0.01
				vz += math.Cos(rad) * 0.01
			}
		}

		// 3. Furnace minecart self-propulsion.
		if kind == vehicleKindFurnaceMinecart && (snap.pushX != 0 || snap.pushZ != 0) {
			vx += snap.pushX * FurnaceMinecartPushAccel
			vz += snap.pushZ * FurnaceMinecartPushAccel
		}

		// 4. Curve redirection and axis alignment.
		vx, vz = alignVelocityAlongRailShapeID(shape, vx, vz)

		// 5. Powered rail boost or brake.
		if railKind == vblkRailKindPowered {
			if powered {
				speedSq := vx*vx + vz*vz
				if speedSq > 0.0001 {
					speed := math.Sqrt(speedSq)
					vx += (vx / speed) * MinecartPoweredRailBoost
					vz += (vz / speed) * MinecartPoweredRailBoost
				} else if cache != nil {
					// Launch away from adjacent solid block along the rail axis.
					switch shape {
					case vblkRailShapeEW, vblkRailShapeAscEast, vblkRailShapeAscWest:
						if vehicleBlockTable[cache.GetBlock(bx-1, by, bz)]&vblkPassableBit == 0 {
							vx = MinecartPoweredRailLaunch
						} else if vehicleBlockTable[cache.GetBlock(bx+1, by, bz)]&vblkPassableBit == 0 {
							vx = -MinecartPoweredRailLaunch
						}
					case vblkRailShapeNS, vblkRailShapeAscNorth, vblkRailShapeAscSouth:
						if vehicleBlockTable[cache.GetBlock(bx, by, bz-1)]&vblkPassableBit == 0 {
							vz = MinecartPoweredRailLaunch
						} else if vehicleBlockTable[cache.GetBlock(bx, by, bz+1)]&vblkPassableBit == 0 {
							vz = -MinecartPoweredRailLaunch
						}
					}
				}
			} else {
				vx *= MinecartUnpoweredRailBrake
				vz *= MinecartUnpoweredRailBrake
				if vx*vx+vz*vz < 0.000009 {
					vx, vz = 0, 0
				}
			}
		}

		// 6. Clamp to max rail speed (0.4 blocks/tick) and apply drag.
		if vx > MinecartMaxRailSpeed {
			vx = MinecartMaxRailSpeed
		} else if vx < -MinecartMaxRailSpeed {
			vx = -MinecartMaxRailSpeed
		}
		if vz > MinecartMaxRailSpeed {
			vz = MinecartMaxRailSpeed
		} else if vz < -MinecartMaxRailSpeed {
			vz = -MinecartMaxRailSpeed
		}

		nextX += vx
		nextZ += vz
		nbx, nbz := int(math.Floor(nextX)), int(math.Floor(nextZ))
		finalOnRail = true

		// Check solid block collision at destination (and prime TNT minecart on high-speed impact).
		if cache != nil && (nbx != bx || nbz != bz) {
			var destCol [3]uint16
			minQueryY := by - 1
			if minQueryY < world.MinY {
				minQueryY = world.MinY
			}
			loY, hiY := cache.GetColumnBlocks(nbx, nbz, minQueryY, by+1, destCol[:])
			destBlock := vehicleColStateAt(destCol[:], loY, hiY, by)
			destInfo := vehicleBlockTable[destBlock]
			if destInfo&vblkRailKindMask == 0 && destInfo&vblkPassableBit == 0 {
				// Ascending step onto raised rail at by+1?
				upBlock := vehicleColStateAt(destCol[:], loY, hiY, by+1)
				upInfo := vehicleBlockTable[upBlock]
				if upInfo&vblkRailKindMask != 0 {
					by++
					railState = upBlock
					railInfo = upInfo
					finalBX, finalBY, finalBZ = nbx, by, nbz
					finalRailState, finalRailInfo = railState, railInfo
				} else {
					speedSq := vx*vx + vz*vz
					vx, vz = 0, 0
					nextX, nextZ = ent.X, ent.Z
					if kind == vehicleKindTNTMinecart && speedSq >= 0.01 {
						s.PrimeTNTMinecart(entityID, TNTMinecartDefaultFuseTicks)
					}
				}
			} else if destInfo&vblkRailKindMask != 0 {
				railState = destBlock
				railInfo = destInfo
				finalBX, finalBY, finalBZ = nbx, by, nbz
				finalRailState, finalRailInfo = railState, railInfo
			} else if by > world.MinY {
				downBlock := vehicleColStateAt(destCol[:], loY, hiY, by-1)
				downInfo := vehicleBlockTable[downBlock]
				if downInfo&vblkRailKindMask != 0 {
					by--
					railState = downBlock
					railInfo = downInfo
					finalBX, finalBY, finalBZ = nbx, by, nbz
					finalRailState, finalRailInfo = railState, railInfo
				} else {
					finalOnRail = false
				}
			} else {
				finalOnRail = false
			}
		}

		nextY = railElevationAtShape(railInfo&vblkRailShapeMask, nextX, by, nextZ)
		vy = 0
		onGround = true

		drag := MinecartDragEmpty
		switch {
		case hasPassengers:
			drag = MinecartDragOccupied
		case kind == vehicleKindFurnaceMinecart:
			drag = MinecartDragFurnace
		case kind == vehicleKindChestMinecart || kind == vehicleKindHopperMinecart:
			drag = MinecartDragContainer
		}
		vx *= drag
		vz *= drag
		if math.Abs(vx) < 1e-4 {
			vx = 0
		}
		if math.Abs(vz) < 1e-4 {
			vz = 0
		}
		if vx != 0 || vz != 0 {
			nextYaw = float32(math.Atan2(-vx, vz) * 180.0 / math.Pi)
		}
	} else {
		// Off-rail physics.
		vy -= MinecartOffRailGravity
		nextX += vx
		nextY += vy
		nextZ += vz
		if cache != nil {
			belowY := int(math.Floor(nextY - 0.05))
			if belowY >= world.MinY && vehicleBlockTable[cache.GetBlock(int(math.Floor(nextX)), belowY, int(math.Floor(nextZ)))]&vblkPassableBit == 0 {
				nextY = float64(belowY + 1)
				vy = 0
				onGround = true
				vx *= MinecartOffRailGroundFriction
				vz *= MinecartOffRailGroundFriction
			} else {
				onGround = false
				vx *= MinecartOffRailAirDrag
				vy *= MinecartOffRailAirDrag
				vz *= MinecartOffRailAirDrag
			}
		}
	}

	nvx, nvy, nvz := clampVelocityShort(vx), clampVelocityShort(vy), clampVelocityShort(vz)
	posChanged := nextX != ent.X || nextY != ent.Y || nextZ != ent.Z ||
		nvx != ent.VelocityX || nvy != ent.VelocityY || nvz != ent.VelocityZ
	if posChanged {
		s.entities.Update(entityID, func(e *world.Entity) {
			e.X = nextX
			e.Y = nextY
			e.Z = nextZ
			e.Yaw = nextYaw
			e.HeadYaw = nextYaw
			e.OnGround = onGround
			e.VelocityX = nvx
			e.VelocityY = nvy
			e.VelocityZ = nvz
		})
		if snap.passCount > 0 || snap.passSessionCount > 0 {
			s.syncVehiclePassengerPositionsFast(sc, snap, snap.passCount, snap.passSessionCount, nextX, nextY, nextZ)
		}
		if len(sc.players) > 0 {
			updated := *ent
			updated.X = nextX
			updated.Y = nextY
			updated.Z = nextZ
			updated.Yaw = nextYaw
			updated.HeadYaw = nextYaw
			updated.OnGround = onGround
			updated.VelocityX = nvx
			updated.VelocityY = nvy
			updated.VelocityZ = nvz
			cp := updated.ChunkPos()
			broadcastVehicleTeleport(sc, dim, cp.X, cp.Z, &updated)
		}
	}

	// Evaluate detector/activator rail triggers at the new position without extra EntityManager.Get.
	if cache != nil {
		if finalOnRail && int(math.Floor(nextY)) == finalBY {
			trigKind := finalRailInfo & vblkRailKindMask
			if trigKind == vblkRailKindDetector || trigKind == vblkRailKindActivator {
				if trigKind == vblkRailKindActivator && kind == vehicleKindHopperMinecart && snap.hopperEnabled == (finalRailInfo&vblkPoweredBit == 0) {
					// HopperMinecart already matches activator_rail enabled state; skip lock.
				} else {
					s.applyMinecartRailTrigger(mgr, entityID, dim, cache, kind, finalBX, finalBY, finalBZ, finalRailState, finalRailInfo)
				}
			}
		} else {
			tbx, tby, tbz := int(math.Floor(nextX)), int(math.Floor(nextY)), int(math.Floor(nextZ))
			tState := cache.GetBlock(tbx, tby, tbz)
			tInfo := vehicleBlockTable[tState]
			if tInfo&vblkRailKindMask == 0 && tby > world.MinY {
				below := cache.GetBlock(tbx, tby-1, tbz)
				belowInfo := vehicleBlockTable[below]
				if belowInfo&vblkRailKindMask != 0 {
					tby--
					tState = below
					tInfo = belowInfo
				}
			}
			trigKind := tInfo & vblkRailKindMask
			if trigKind == vblkRailKindDetector || trigKind == vblkRailKindActivator {
				if trigKind == vblkRailKindActivator && kind == vehicleKindHopperMinecart && snap.hopperEnabled == (tInfo&vblkPoweredBit == 0) {
					// HopperMinecart already matches activator_rail enabled state; skip lock.
				} else {
					s.applyMinecartRailTrigger(mgr, entityID, dim, cache, kind, tbx, tby, tbz, tState, tInfo)
				}
			}
		}
	}

	// TNT minecart ignites when entering fire, soul_fire, or lava.
	if kind == vehicleKindTNTMinecart && cache != nil {
		if vehicleBlockTable[cache.GetBlock(int(math.Floor(nextX)), int(math.Floor(nextY)), int(math.Floor(nextZ)))]&vblkSurfaceMask == vblkSurfaceTNTIgnite {
			s.PrimeTNTMinecart(entityID, TNTMinecartDefaultFuseTicks)
		}
	}

	// Empty moving rideable minecarts pick up nearby mobs on collision.
	if kind == vehicleKindMinecart && !hasPassengers && (vx*vx+vz*vz > 0.0025) {
		s.tryPickupMobIntoVehicleWithScratch(sc, entityID, dim, nextX, nextY, nextZ)
	}

	// Hopper minecart item pickup and hopper transfer hook.
	if kind == vehicleKindHopperMinecart && snap.hopperEnabled {
		s.tickHopperMinecartItemsWithScratch(sc, entityID, dim, nextX, nextY, nextZ, snap.hopperHook)
	}
}

func alignVelocityAlongRailShapeID(shape uint16, vx, vz float64) (float64, float64) {
	switch shape {
	case vblkRailShapeNS, vblkRailShapeAscNorth, vblkRailShapeAscSouth:
		return 0, vz
	case vblkRailShapeEW, vblkRailShapeAscEast, vblkRailShapeAscWest:
		return vx, 0
	case vblkRailShapeSE:
		// Connects South (+Z) and East (+X)
		if vx < 0 {
			return 0, math.Hypot(vx, vz)
		}
		if vz < 0 {
			return math.Hypot(vx, vz), 0
		}
	case vblkRailShapeSW:
		// Connects South (+Z) and West (-X)
		if vx > 0 {
			return 0, math.Hypot(vx, vz)
		}
		if vz < 0 {
			return -math.Hypot(vx, vz), 0
		}
	case vblkRailShapeNW:
		// Connects North (-Z) and West (-X)
		if vx > 0 {
			return 0, -math.Hypot(vx, vz)
		}
		if vz > 0 {
			return -math.Hypot(vx, vz), 0
		}
	case vblkRailShapeNE:
		// Connects North (-Z) and East (+X)
		if vx < 0 {
			return 0, -math.Hypot(vx, vz)
		}
		if vz > 0 {
			return math.Hypot(vx, vz), 0
		}
	}
	return vx, vz
}

func alignVelocityAlongRailShape(shape string, vx, vz, x, z float64, bx, bz int) (float64, float64) {
	switch shape {
	case "north_south", "ascending_north", "ascending_south":
		return 0, vz
	case "east_west", "ascending_east", "ascending_west":
		return vx, 0
	case "south_east":
		return alignVelocityAlongRailShapeID(vblkRailShapeSE, vx, vz)
	case "south_west":
		return alignVelocityAlongRailShapeID(vblkRailShapeSW, vx, vz)
	case "north_west":
		return alignVelocityAlongRailShapeID(vblkRailShapeNW, vx, vz)
	case "north_east":
		return alignVelocityAlongRailShapeID(vblkRailShapeNE, vx, vz)
	}
	return vx, vz
}

func (s *Server) tickHopperMinecartItemsWithScratch(sc *vehicleTickScratch, entityID int32, dim string, x, y, z float64, hook HopperMinecartTransferHook) {
	// 1. Pull dropped item entities within [x-0.85..x+0.85, y-0.5..y+1.75, z-0.85..z+0.85].
	candidates := sc.pickupIDs[:0]
	if sc.hasAllEntities && !sc.itemsDirty {
		for _, idx := range sc.itemIdxs {
			itemEnt := &sc.entities[idx]
			if math.Abs(itemEnt.X-x) > 0.85 || itemEnt.Y < y-0.5 || itemEnt.Y > y+1.75 || math.Abs(itemEnt.Z-z) > 0.85 {
				continue
			}
			if itemEnt.EffectiveDimension() != dim {
				continue
			}
			candidates = append(candidates, itemEnt.ID)
		}
	} else {
		cx, cz := int32(int64(math.Floor(x))>>4), int32(int64(math.Floor(z))>>4)
		s.entities.ForEachInChunkRange(cx, cz, 1, func(itemEnt world.Entity) {
			if !itemEnt.IsItem() || itemEnt.IsExperienceOrb() || itemEnt.Item.IsEmpty() {
				return
			}
			if math.Abs(itemEnt.X-x) > 0.85 || itemEnt.Y < y-0.5 || itemEnt.Y > y+1.75 || math.Abs(itemEnt.Z-z) > 0.85 {
				return
			}
			if itemEnt.EffectiveDimension() != dim {
				return
			}
			candidates = append(candidates, itemEnt.ID)
		})
	}
	sc.pickupIDs = candidates
	for _, itemID := range candidates {
		live := s.entities.Get(itemID)
		if live == nil || live.Item.IsEmpty() {
			continue
		}
		added := s.AddItemToVehicleInventory(entityID, live.Item)
		if added > 0 {
			if added >= live.Item.Count {
				s.entities.Remove(live.ID)
				cp := live.ChunkPos()
				broadcastVehicleRemoveEntity(sc, dim, cp.X, cp.Z, live.ID)
			} else {
				rem := world.NewItemStack(live.Item.ResolvedItemID(), live.Item.Count-added)
				s.entities.Update(live.ID, func(e *world.Entity) {
					e.Item = rem
				})
			}
			_ = s.syncVehicleContainerViewers(nil, entityID)
		}
	}

	// 2. Pull from container block/entity above (bx, by+1, bz) and push into hopper block below (bx, by-1, bz).
	s.TickHopperMinecartTransfer(entityID, dim, x, y, z)

	// 3. Invoke custom registered hopper hook if one is set.
	if hook != nil {
		hook(s, entityID, dim, x, y, z)
	}
}
