package server

import (
	"errors"
	"math"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ResolveEndPortalY determines the surface Y coordinate at (0, 0) in
// minecraft:the_end for placing the Exit Portal podium (clamped to [55, 75]).
func (s *Server) ResolveEndPortalY() int {
	if s == nil {
		return EnderDragonDefaultPortalY
	}
	cache := s.DimensionChunks(world.DimensionEnd)
	if cache == nil {
		return EnderDragonDefaultPortalY
	}
	for y := 100; y >= 40; y-- {
		st := cache.GetBlock(0, y, 0)
		if st != world.StateAir && !IsWitherSkullBlockState(st) {
			name := world.BlockName(st)
			if name != "minecraft:end_portal" && name != "minecraft:dragon_egg" && name != "minecraft:wall_torch" {
				if y < 55 {
					return 55
				}
				if y > 75 {
					return 75
				}
				return y
			}
		}
	}
	return EnderDragonDefaultPortalY
}

// PlaceEndPodium ports EndPodiumFeature.place (vanilla 26.1.2) centered at
// (0, originY, 0) in cache:
//   - Outer bedrock rim (2.5 < dist <= 3.5 at y = originY)
//   - Inner bedrock floor (dist <= 2.5 at y = originY - 1)
//   - Inner portal pool (dist <= 2.5 at y = originY: minecraft:end_portal when
//     active=true, or minecraft:air when active=false)
//   - Central bedrock pillar (0, originY..originY+3, 0)
//   - 4 outward-facing wall torches at (±1, originY+2, 0) and (0, originY+2, ±1)
//   - Dragon Egg at (0, originY+4, 0) when placeDragonEgg=true
func PlaceEndPodium(cache *world.Cache, originY int, active bool, placeDragonEgg bool) []world.BlockChange {
	if cache == nil {
		return nil
	}
	endStone, ok := world.BlockStateByName("minecraft:end_stone", nil)
	if !ok {
		endStone = world.StateStone
	}
	portalState := world.StateAir
	if active {
		if st, ok := world.BlockStateByName(EndPortalBlockID, nil); ok {
			portalState = st
		}
	}

	var pending []world.BlockChange
	setB := func(x, y, z int, st uint16) {
		pending = append(pending, world.BlockChange{
			Pos:      world.BlockPos{X: x, Y: y, Z: z},
			NewState: st,
		})
	}

	torchStates := map[[2]int]uint16{}
	torchDirs := []struct {
		dx, dz int
		facing string
	}{
		{-1, 0, "west"},
		{1, 0, "east"},
		{0, -1, "north"},
		{0, 1, "south"},
	}
	for _, td := range torchDirs {
		if st, ok := world.BlockStateByName("minecraft:wall_torch", map[string]string{"facing": td.facing}); ok {
			torchStates[[2]int{td.dx, td.dz}] = st
		}
	}

	// Inner radius = 2.5 (sq = 6.25), outer radius = 3.5 (sq = 12.25).
	for dx := -4; dx <= 4; dx++ {
		for dz := -4; dz <= 4; dz++ {
			distSq := float64(dx*dx + dz*dz)
			if distSq > 12.25 {
				continue
			}
			for dy := -1; dy <= 3; dy++ {
				by := originY + dy
				if dx == 0 && dz == 0 && dy >= 0 {
					setB(0, by, 0, world.StateBedrock)
					continue
				}
				if dy == 2 {
					if tSt, isTorch := torchStates[[2]int{dx, dz}]; isTorch {
						setB(dx, by, dz, tSt)
						continue
					}
				}
				if distSq <= 6.25 {
					if dy < 0 {
						setB(dx, by, dz, world.StateBedrock)
					} else if dy > 0 {
						setB(dx, by, dz, world.StateAir)
					} else {
						setB(dx, by, dz, portalState)
					}
				} else if dy == 0 {
					setB(dx, by, dz, world.StateBedrock)
				} else if dy < 0 {
					setB(dx, by, dz, endStone)
				} else {
					setB(dx, by, dz, world.StateAir)
				}
			}
		}
	}

	if placeDragonEgg {
		if eggState, ok := world.BlockStateByName(DragonEggBlockID, nil); ok {
			setB(0, originY+4, 0, eggState)
		}
	}

	return cache.SetBlocksBatch(pending)
}

// PlaceEndGatewayStructure places a 3x5x3 End Gateway structure centered at
// (ox, oy, oz) in cache (matching EndGatewayFeature.place in vanilla 26.1.2).
func PlaceEndGatewayStructure(cache *world.Cache, ox, oy, oz int) []world.BlockChange {
	if cache == nil {
		return nil
	}
	gatewayState, ok := world.BlockStateByName(EndGatewayBlockID, nil)
	if !ok {
		gatewayState = world.StateBedrock
	}
	var pending []world.BlockChange
	setB := func(x, y, z int, st uint16) {
		pending = append(pending, world.BlockChange{
			Pos:      world.BlockPos{X: x, Y: y, Z: z},
			NewState: st,
		})
	}
	for z := oz - 1; z <= oz+1; z++ {
		for y := oy - 2; y <= oy+2; y++ {
			for x := ox - 1; x <= ox+1; x++ {
				sameX := x == ox
				sameY := y == oy
				sameZ := z == oz
				capY := y-oy == 2 || oy-y == 2
				switch {
				case sameX && sameY && sameZ:
					setB(x, y, z, gatewayState)
				case sameY:
					setB(x, y, z, world.StateAir)
				case capY && sameX && sameZ:
					setB(x, y, z, world.StateBedrock)
				case (!sameX && !sameZ) || capY:
					setB(x, y, z, world.StateAir)
				default:
					setB(x, y, z, world.StateBedrock)
				}
			}
		}
	}
	return cache.SetBlocksBatch(pending)
}

// StartEndDragonFight initializes the EndDragonFight in minecraft:the_end if not
// already initialized: places the inactive Exit Portal podium at (0, portalY, 0),
// spawns the 10 End Crystals on the obsidian pillars from world.EndSpikesForSeed,
// and spawns the Ender Dragon with its pink boss bar.
func (s *Server) StartEndDragonFight() (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	mgr := s.dragonManager()
	mgr.mu.Lock()
	if mgr.fight.DragonAlive && mgr.fight.DragonEntityID > 0 {
		id := mgr.fight.DragonEntityID
		mgr.mu.Unlock()
		return id, nil
	}
	if mgr.fight.PortalY <= 0 {
		mgr.fight.PortalY = s.ResolveEndPortalY()
	}
	portalY := mgr.fight.PortalY
	mgr.fight.Initialized = true
	mgr.mu.Unlock()

	// Place inactive exit portal podium at (0, portalY, 0).
	if cache := s.DimensionChunks(world.DimensionEnd); cache != nil {
		changes := PlaceEndPodium(cache, portalY, false, false)
		s.broadcastDimensionBlockChanges(world.DimensionEnd, cache, changes, nil)
	}

	// Register the 10 End Crystals on top of the obsidian pillars from world.EndSpikesForSeed
	// (matching vanilla EnderDragonFight initial start where EndSpikeFeature already generated the pillars).
	s.spawnEndSpikeCrystalEntities()

	// Spawn the Ender Dragon above the exit portal.
	return s.SpawnEnderDragon(0.5, float64(portalY)+24.0, 0.5)
}

// SpawnEndSpikeCrystals spawns (or respawns) the 10 End Crystals on top of the
// obsidian pillars returned by world.EndSpikesForSeed(s.cfg.WorldSeed) in
// minecraft:the_end, repairing any missing spike-top blocks without redundant
// SetBlockWithLight updates on already-intact worldgen spikes.
func (s *Server) SpawnEndSpikeCrystals() []int32 {
	if s == nil || s.entities == nil {
		return nil
	}
	spikes := world.EndSpikesForSeed(s.cfg.WorldSeed)
	if cache := s.DimensionChunks(world.DimensionEnd); cache != nil {
		for _, sp := range spikes {
			changes := RebuildEndSpikeTop(cache, sp)
			if len(changes) > 0 {
				s.broadcastDimensionBlockChanges(world.DimensionEnd, cache, changes, nil)
			}
		}
	}
	return s.spawnEndSpikeCrystalEntities()
}

func (s *Server) spawnEndSpikeCrystalEntities() []int32 {
	if s == nil || s.entities == nil {
		return nil
	}
	spikes := world.EndSpikesForSeed(s.cfg.WorldSeed)

	// Remove any existing spike crystals before spawning fresh ones.
	mgr := s.dragonManager()
	mgr.mu.Lock()
	for id, cr := range mgr.crystals {
		if cr != nil && cr.SpikeIndex >= 0 {
			delete(mgr.crystals, id)
			s.entities.Remove(id)
		}
	}
	mgr.mu.Unlock()

	ids := make([]int32, 0, len(spikes))
	for i, sp := range spikes {
		x := float64(sp.CenterX) + 0.5
		y := float64(sp.Height + 1)
		z := float64(sp.CenterZ) + 0.5
		id := s.spawnEndCrystalInternal(world.DimensionEnd, x, y, z, true, i)
		if id > 0 {
			ids = append(ids, id)
		}
	}

	mgr.mu.Lock()
	mgr.fight.CrystalsAlive = len(ids)
	mgr.mu.Unlock()
	return ids
}

func (s *Server) spawnEndCrystalInternal(dimension string, x, y, z float64, showsBottom bool, spikeIndex int) int32 {
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(EntityTypeEndCrystal)
	if typeID < 0 {
		typeID = EntityTypeEndCrystalID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  EntityTypeEndCrystal,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})
	cr := &EndCrystalState{
		EntityID:    id,
		Dimension:   normDim,
		X:           x,
		Y:           y,
		Z:           z,
		ShowsBottom: showsBottom,
		SpikeIndex:  spikeIndex,
	}
	mgr := s.dragonManager()
	mgr.mu.Lock()
	mgr.crystals[id] = cr
	mgr.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeEndCrystalEntityDataPacket(id, false, 0, 0, 0, showsBottom))
	}
	return id
}

// PlaceEndCrystalItem places a player-used minecraft:end_crystal item on top of
// an obsidian or bedrock block at (supportX, supportY, supportZ) in dimension.
// If placed on the 4 cardinal edges of the Exit Portal in minecraft:the_end,
// it checks and initiates Ender Dragon respawning.
func (s *Server) PlaceEndCrystalItem(session *PlayerSession, dimension string, supportX, supportY, supportZ int) (int32, bool) {
	if s == nil || s.entities == nil {
		return 0, false
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	if cache != nil {
		supportName := canonicalResourceName(world.BlockName(cache.GetBlock(supportX, supportY, supportZ)))
		if supportName != "minecraft:obsidian" && supportName != "minecraft:bedrock" {
			return 0, false
		}
		if cache.GetBlock(supportX, supportY+1, supportZ) != world.StateAir ||
			cache.GetBlock(supportX, supportY+2, supportZ) != world.StateAir {
			return 0, false
		}
	}

	cx := float64(supportX) + 0.5
	cy := float64(supportY + 1)
	cz := float64(supportZ) + 0.5

	// Ensure another End Crystal doesn't already occupy this block.
	for _, existing := range s.EndCrystalsInDimension(normDim) {
		if math.Abs(existing.X-cx) < 0.9 && math.Abs(existing.Y-cy) < 1.5 && math.Abs(existing.Z-cz) < 0.9 {
			return 0, false
		}
	}

	id := s.spawnEndCrystalInternal(normDim, cx, cy, cz, false, -1)
	if session != nil {
		s.ConsumeHeldItem(session, 1)
	}
	if normDim == world.DimensionEnd {
		s.StartEnderDragonRespawnSequence()
	}
	return id, true
}

// EndCrystalsInDimension returns snapshots of all active End Crystals in dimension.
func (s *Server) EndCrystalsInDimension(dimension string) []EndCrystalState {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dimension)
	mgr := s.dragonManager()
	mgr.mu.RLock()
	out := make([]EndCrystalState, 0, len(mgr.crystals))
	for _, cr := range mgr.crystals {
		if cr != nil && cr.Dimension == normDim {
			out = append(out, *cr)
		}
	}
	mgr.mu.RUnlock()
	return out
}

// GetEndCrystalState returns the state of an End Crystal by entity ID.
func (s *Server) GetEndCrystalState(entityID int32) (EndCrystalState, bool) {
	if s == nil {
		return EndCrystalState{}, false
	}
	mgr := s.dragonManager()
	mgr.mu.RLock()
	cr, ok := mgr.crystals[entityID]
	var out EndCrystalState
	if ok && cr != nil {
		out = *cr
	}
	mgr.mu.RUnlock()
	return out, ok && cr != nil
}

// DestroyEndCrystal destroys an End Crystal entity (triggered by melee or projectile
// attack), causes a radius-6.0 explosion, and if the Ender Dragon was currently
// healing from this crystal, deals 10.0 backlash damage to the dragon!
func (s *Server) DestroyEndCrystal(crystalID int32, attacker *PlayerSession) bool {
	if s == nil || s.entities == nil {
		return false
	}
	mgr := s.dragonManager()
	mgr.mu.Lock()
	cr, ok := mgr.crystals[crystalID]
	if !ok || cr == nil {
		mgr.mu.Unlock()
		return false
	}
	snap := *cr
	delete(mgr.crystals, crystalID)

	// Recompute remaining spike crystals.
	alive := 0
	for _, rem := range mgr.crystals {
		if rem != nil && rem.Dimension == world.DimensionEnd && rem.SpikeIndex >= 0 {
			alive++
		}
	}
	mgr.fight.CrystalsAlive = alive

	var dragonToDamage int32
	if mgr.fight.DragonAlive && mgr.fight.NearestCrystalID == crystalID {
		mgr.fight.NearestCrystalID = 0
		dragonToDamage = mgr.fight.DragonEntityID
	}
	mgr.mu.Unlock()

	s.entities.Remove(crystalID)
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{crystalID}))

	// Clear any fire block at the crystal position.
	if cache := s.DimensionChunks(snap.Dimension); cache != nil {
		bx, by, bz := int(math.Floor(snap.X)), int(math.Floor(snap.Y)), int(math.Floor(snap.Z))
		if world.BlockName(cache.GetBlock(bx, by, bz)) == "minecraft:fire" {
			cache.SetBlock(bx, by, bz, world.StateAir)
		}
	}

	// Radius 6.0 block-category explosion (not Wither/mob, so death messages aren't
	// attributed to Wither and mobGriefing=false doesn't suppress crystal blast destruction).
	s.DetonateExplosion(ExplosionOptions{
		Dimension:       snap.Dimension,
		X:               snap.X,
		Y:               snap.Y,
		Z:               snap.Z,
		Radius:          EndCrystalExplosionRadius,
		Category:        ExplosionSourceBlock,
		DamageCause:     "explosion",
		SourceEntityID:  crystalID,
		Activator:       attacker,
		CausesFire:      false,
		SkipEnderDragon: dragonToDamage > 0,
	})

	// If the Ender Dragon was linked to this crystal, deal 10.0 damage to the dragon!
	if dragonToDamage > 0 {
		s.DamageEnderDragon(dragonToDamage, EnderDragonCrystalDestructionDamage, attacker, false)
	}
	return true
}

// SpawnNextEndGateway spawns the next End Gateway structure at radius 96 around
// (0, 75, 0) in minecraft:the_end (up to 20 gateways).
func (s *Server) SpawnNextEndGateway() (world.BlockPos, bool) {
	if s == nil {
		return world.BlockPos{}, false
	}
	mgr := s.dragonManager()
	mgr.mu.Lock()
	if mgr.fight.GatewaysSpawned >= EnderDragonMaxGateways {
		mgr.mu.Unlock()
		return world.BlockPos{}, false
	}
	idx := mgr.fight.GatewaysSpawned
	mgr.fight.GatewaysSpawned++
	mgr.mu.Unlock()

	order := world.EndRingGatewayOrder(s.cfg.WorldSeed)
	slot := order[idx]
	gp := world.EndRingGatewayPos(slot)
	gx, gy, gz := gp[0], gp[1], gp[2]

	s.PlaceEndGatewayWithBlockEntity(gx, gy, gz, nil, false)
	return world.BlockPos{X: gx, Y: gy, Z: gz}, true
}

// TryRespawnEnderDragon checks whether 4 End Crystals are placed on the 4
// cardinal edges of the Exit Portal podium ((0, portalY+1, ±3) and (±3, portalY+1, 0)).
// When all 4 crystals are present and the dragon is currently dead, it consumes
// the 4 portal crystals, deactivates the exit portal, regenerates the 10 spike
// crystals, and respawns the Ender Dragon!
func (s *Server) TryRespawnEnderDragon() (int32, bool) {
	if s == nil || s.entities == nil {
		return 0, false
	}
	mgr := s.dragonManager()
	mgr.mu.RLock()
	alive := mgr.fight.DragonAlive
	portalY := mgr.fight.PortalY
	mgr.mu.RUnlock()

	if alive {
		return 0, false
	}
	if portalY <= 0 {
		portalY = s.ResolveEndPortalY()
	}

	// Check the 4 cardinal sides of the Exit Portal rim: (0, ±3) and (±3, 0) at y = portalY..portalY+2.
	cardinalOffsets := [4][2]int{
		{0, -3},
		{0, 3},
		{-3, 0},
		{3, 0},
	}
	crystals := s.EndCrystalsInDimension(world.DimensionEnd)
	var matchedIDs [4]int32
	for i, off := range cardinalOffsets {
		tx := float64(off[0]) + 0.5
		tz := float64(off[1]) + 0.5
		found := int32(0)
		for _, cr := range crystals {
			if math.Abs(cr.X-tx) <= 1.5 && math.Abs(cr.Z-tz) <= 1.5 &&
				cr.Y >= float64(portalY) && cr.Y <= float64(portalY+3) {
				found = cr.EntityID
				break
			}
		}
		if found == 0 {
			return 0, false
		}
		matchedIDs[i] = found
	}

	// Remove the 4 summoning crystals around the portal.
	mgr.mu.Lock()
	for _, cid := range matchedIDs {
		delete(mgr.crystals, cid)
		s.entities.Remove(cid)
	}
	mgr.mu.Unlock()
	s.BroadcastDimensionChunk(world.DimensionEnd, 0, 0, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, matchedIDs[:]))

	// Deactivate the Exit Portal while the respawned dragon is alive.
	if cache := s.DimensionChunks(world.DimensionEnd); cache != nil {
		changes := PlaceEndPodium(cache, portalY, false, false)
		s.broadcastDimensionBlockChanges(world.DimensionEnd, cache, changes, nil)
	}

	// Regenerate all 10 obsidian spike crystals and spawn the new Ender Dragon.
	s.SpawnEndSpikeCrystals()
	dragonID, err := s.SpawnEnderDragon(0.5, float64(portalY)+24.0, 0.5)
	if err != nil {
		return 0, false
	}
	return dragonID, true
}

func hasActiveExitPortal2612(cache *world.Cache) (portalY int, found bool) {
	if cache == nil {
		return 0, false
	}
	offsets := [4][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}
	for y := 100; y >= 40; y-- {
		for _, off := range offsets {
			if world.BlockName(cache.GetBlock(off[0], y, off[1])) == EndPortalBlockID {
				return y, true
			}
		}
	}
	return 0, false
}
