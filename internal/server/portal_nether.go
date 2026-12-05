package server

import (
	"errors"
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/world"
)

// IsFlintAndSteelItem reports whether stack is flint_and_steel or fire_charge.
func IsFlintAndSteelItem(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	switch stack.ResolvedID() {
	case "minecraft:flint_and_steel", "minecraft:fire_charge":
		return true
	default:
		return false
	}
}

// LightPortalAt attempts to detect and light an obsidian Nether portal frame
// whose interior contains (or is adjacent to) (x, y, z) in dimension dim.
// Nether portals can only be lit in minecraft:overworld and minecraft:the_nether.
func (s *Server) LightPortalAt(dim string, x, y, z int) (world.PortalShape, bool) {
	if s == nil {
		return world.PortalShape{}, false
	}
	normDim := world.NormalizeDimension(dim)
	if normDim != world.DimensionOverworld && normDim != world.DimensionNether {
		return world.PortalShape{}, false
	}
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return world.PortalShape{}, false
	}
	shape, ok := world.FindEmptyPortalShapeNear(cache, x, y, z)
	if !ok {
		return world.PortalShape{}, false
	}
	positions, lightChunks := shape.Light(cache)
	if len(positions) == 0 {
		return world.PortalShape{}, false
	}
	portalState, hasState := world.BlockStateByName("minecraft:nether_portal", map[string]string{"axis": shape.Axis})
	if hasState {
		for _, pos := range positions {
			w := protocol.NewWriter(12)
			w.Position(pos.X, pos.Y, pos.Z)
			w.VarInt(int32(portalState))
			cx := int32(pos.X >> 4)
			cz := int32(pos.Z >> 4)
			s.BroadcastDimensionChunk(normDim, cx, cz, protocol.PlayBlockUpdate, w.Bytes())
		}
	}
	for _, cp := range lightChunks {
		if light, err := cache.LightUpdate(cp.X, cp.Z); err == nil {
			s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayLightUpdate, light)
		}
	}
	return shape, true
}

// UseFlintAndSteel handles using flint and steel (or fire charge) against block
// (clickedX, clickedY, clickedZ) on face (0=DOWN, 1=UP, 2=NORTH, 3=SOUTH, 4=WEST, 5=EAST).
// If the target position is inside or adjacent to a valid obsidian portal frame
// in Overworld or the Nether, the portal is lit; otherwise a fire block is placed
// if the target cell is air.
func (s *Server) UseFlintAndSteel(session *PlayerSession, clickedX, clickedY, clickedZ int, face int) (litPortal bool, used bool, err error) {
	if s == nil || session == nil || session.IsDead() {
		return false, false, nil
	}
	dim := session.Dimension()
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return false, false, nil
	}

	var faceOffsets = [6][3]int{
		{0, -1, 0}, {0, 1, 0}, {0, 0, -1}, {0, 0, 1}, {-1, 0, 0}, {1, 0, 0},
	}
	px, py, pz := clickedX, clickedY, clickedZ
	if face >= 0 && face < len(faceOffsets) {
		off := faceOffsets[face]
		px, py, pz = clickedX+off[0], clickedY+off[1], clickedZ+off[2]
	}

	// 1. Try lighting a Nether portal frame at the target air position or around the clicked block.
	if _, ok := s.LightPortalAt(dim, px, py, pz); ok {
		return true, true, nil
	}
	if world.BlockName(cache.GetBlock(clickedX, clickedY, clickedZ)) == "minecraft:obsidian" {
		if _, ok := s.LightPortalAt(dim, clickedX, clickedY, clickedZ); ok {
			return true, true, nil
		}
	}

	// 2. Otherwise, place fire in the target air cell if empty.
	if cache.GetBlock(px, py, pz) == world.StateAir {
		if fireState, ok := world.BlockStateByName("minecraft:fire", nil); ok {
			if valid, lightChunks := cache.SetBlockWithLight(px, py, pz, fireState); valid {
				w := protocol.NewWriter(12)
				w.Position(px, py, pz)
				w.VarInt(int32(fireState))
				cx := int32(px >> 4)
				cz := int32(pz >> 4)
				s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlayBlockUpdate, w.Bytes())
				for _, cp := range lightChunks {
					if light, err := cache.LightUpdate(cp.X, cp.Z); err == nil {
						s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayLightUpdate, light)
					}
				}
				return false, true, nil
			}
		}
	}
	return false, false, nil
}

func (s *Server) findOrCreatePortalWithinWorldBorder(cache *world.Cache, dim string, targetX, targetY, targetZ int, axis string) (world.PortalShape, bool) {
	if s == nil || s.WorldBorder() == nil || cache == nil {
		sh, created := world.FindOrCreatePortal(cache, dim, targetX, targetY, targetZ, axis)
		if s != nil {
			sx, _, sz := sh.SpawnPosition()
			s.AddPortalChunkTicket(dim, sx, sz)
		}
		return sh, created
	}
	wb := s.WorldBorder()
	shapeWithinBorder := func(sh world.PortalShape) bool {
		sx, _, sz := sh.SpawnPosition()
		if !wb.IsWithinBounds(sx, sz) {
			return false
		}
		for _, pos := range sh.InteriorPositions() {
			if !wb.IsBlockWithinBounds(pos.X, pos.Z) {
				return false
			}
		}
		return true
	}

	if cand, ok := world.FindClosestPortal(cache, dim, targetX, targetY, targetZ); ok && shapeWithinBorder(cand) {
		sx, _, sz := cand.SpawnPosition()
		s.AddPortalChunkTicket(dim, sx, sz)
		return cand, false
	}

	normDim := world.NormalizeDimension(dim)
	radius := world.OverworldPortalSearchRadius
	if normDim == world.DimensionNether {
		radius = world.NetherPortalSearchRadius
	}
	minY := -64
	maxY := 320
	if dt, ok := world.LookupDimensionType(normDim); ok {
		minY = dt.MinY
		maxY = dt.MinY + dt.Height
	}
	var (
		bestShape world.PortalShape
		bestDist  = math.MaxFloat64
		found     bool
	)
	for _, poi := range cache.PortalPOIsInRadius(targetX, targetZ, radius) {
		if poi.Pos.Y < minY || poi.Pos.Y >= maxY {
			continue
		}
		if !wb.IsBlockWithinBounds(poi.Pos.X, poi.Pos.Z) {
			continue
		}
		st := cache.GetBlock(poi.Pos.X, poi.Pos.Y, poi.Pos.Z)
		if !world.IsNetherPortalState(st) {
			continue
		}
		sh, ok := world.FindCompletePortalShape(cache, poi.Pos.X, poi.Pos.Y, poi.Pos.Z)
		if !ok {
			_, props, _ := world.BlockStateProperties(st)
			pAxis := props["axis"]
			if pAxis != world.PortalAxisZ {
				pAxis = world.PortalAxisX
			}
			sh = world.PortalShape{
				Axis:       pAxis,
				BottomLeft: poi.Pos,
				Width:      world.MinPortalWidth,
				Height:     world.MinPortalHeight,
			}
		}
		if !shapeWithinBorder(sh) {
			continue
		}
		dx := float64(poi.Pos.X - targetX)
		dy := float64(poi.Pos.Y - targetY)
		dz := float64(poi.Pos.Z - targetZ)
		dist := dx*dx + dy*dy + dz*dz
		if !found || dist < bestDist || (dist == bestDist && sh.BottomLeft.Y < bestShape.BottomLeft.Y) {
			bestShape = sh
			bestDist = dist
			found = true
		}
	}
	if found {
		sx, _, sz := bestShape.SpawnPosition()
		s.AddPortalChunkTicket(dim, sx, sz)
		return bestShape, false
	}

	stepX, stepZ := 1, 0
	if axis == world.PortalAxisZ {
		stepX, stepZ = 0, 1
	}
	cx0, _, cz0 := wb.ClampToBounds(float64(targetX), float64(targetY), float64(targetZ))
	bx, bz := int(math.Floor(cx0)), int(math.Floor(cz0))
	if !wb.IsBlockWithinBounds(bx+stepX, bz+stepZ) || !wb.IsWithinBounds(float64(bx+stepX)+0.5, float64(bz+stepZ)+0.5) {
		shiftX := bx - stepX
		shiftZ := bz - stepZ
		if wb.IsBlockWithinBounds(shiftX, shiftZ) {
			bx, bz = shiftX, shiftZ
		} else {
			cxs, _, czs := wb.ClampToBounds(float64(shiftX), float64(targetY), float64(shiftZ))
			bx, bz = int(math.Floor(cxs)), int(math.Floor(czs))
		}
	}
	created := world.CreateNetherPortal(cache, dim, bx, targetY, bz, axis)
	sx, _, sz := created.SpawnPosition()
	s.AddPortalChunkTicket(dim, sx, sz)
	return created, true
}

// TravelThroughNetherPortal transports session between minecraft:overworld and
// minecraft:the_nether using vanilla 8:1 coordinate scaling, searching for an
// existing destination portal within range or creating a new one if none exists.
// If session is riding a vehicle, the vehicle and all of its passengers travel together.
func (s *Server) TravelThroughNetherPortal(session *PlayerSession) (PortalTravelResult, error) {
	if s == nil || session == nil {
		return PortalTravelResult{}, errors.New("server: nil player session")
	}
	if !s.AllowNether() {
		return PortalTravelResult{}, nil
	}
	fromDim := session.Dimension()
	var toDim string
	switch fromDim {
	case world.DimensionOverworld:
		toDim = world.DimensionNether
	case world.DimensionNether:
		toDim = world.DimensionOverworld
	default:
		return PortalTravelResult{}, nil
	}

	snap := session.Snapshot()
	srcCache := s.DimensionChunks(fromDim)
	axis := world.PortalAxisX
	var srcShape world.PortalShape
	var hasSrcShape bool
	if srcCache != nil {
		bx, by, bz := int(math.Floor(snap.X)), int(math.Floor(snap.Y)), int(math.Floor(snap.Z))
		if sh, ok := world.FindCompletePortalShape(srcCache, bx, by, bz); ok {
			srcShape = sh
			hasSrcShape = true
			axis = sh.Axis
		} else if sh, ok := world.FindCompletePortalShape(srcCache, bx, by+1, bz); ok {
			srcShape = sh
			hasSrcShape = true
			axis = sh.Axis
		} else if _, props, ok := world.BlockStateProperties(srcCache.GetBlock(bx, by, bz)); ok {
			if a := props["axis"]; a == world.PortalAxisX || a == world.PortalAxisZ {
				axis = a
			}
		}
	}

	scaledX, scaledY, scaledZ, _ := world.ScalePortalCoordinates(fromDim, toDim, snap.X, snap.Y, snap.Z)
	if wb := s.WorldBorder(); wb != nil {
		scaledX, scaledY, scaledZ = wb.ClampToBounds(scaledX, scaledY, scaledZ)
	}
	targetX := int(math.Floor(scaledX))
	targetY := int(math.Floor(scaledY))
	targetZ := int(math.Floor(scaledZ))

	destCache := s.DimensionChunks(toDim)
	if destCache == nil {
		return PortalTravelResult{}, errors.New("server: nil destination dimension cache")
	}

	shape, created := s.findOrCreatePortalWithinWorldBorder(destCache, toDim, targetX, targetY, targetZ, axis)
	destX, destY, destZ := shape.SpawnPosition()
	if wb := s.WorldBorder(); wb != nil {
		destX, destY, destZ = wb.ClampToBounds(destX, destY, destZ)
	}
	s.AddPortalChunkTicket(toDim, destX, destZ)
	destYaw := snap.Yaw
	if hasSrcShape {
		relAcross, relUp := srcShape.RelativeOffset(snap.X, snap.Y, snap.Z)
		_, _, _, mappedYaw, _, _, _ := shape.MapArrival(relAcross, relUp, srcShape.Axis, snap.Yaw, 0, 0, 0)
		destYaw = mappedYaw
	}

	st := getPlayerPortalState(session)
	var enteredOWX, enteredOWZ float64
	var checkFastTravel bool
	st.mu.Lock()
	st.inPortal = true
	st.portalCooldown = DefaultPortalCooldownTicks
	st.portalTime = 0
	if fromDim == world.DimensionOverworld && toDim == world.DimensionNether {
		st.hasEnteredNether = true
		st.enteredOverworldX = snap.X
		st.enteredOverworldY = snap.Y
		st.enteredOverworldZ = snap.Z
	} else if fromDim == world.DimensionNether && toDim == world.DimensionOverworld && st.hasEnteredNether {
		enteredOWX = st.enteredOverworldX
		enteredOWZ = st.enteredOverworldZ
		checkFastTravel = true
	}
	st.mu.Unlock()

	if vID := s.PlayerMountedVehicle(session); vID > 0 {
		if err := s.ChangeVehicleDimensionWithPassengers(vID, toDim, destX, destY, destZ, destYaw); err != nil {
			return PortalTravelResult{}, err
		}
		if session.send != nil {
			_ = session.send(PlayLevelEventCB, EncodeLevelEventPacket(LevelEventPortalTravel, 0, 0, 0, 0, false))
		}
	} else {
		if err := s.changePlayerDimension(session, toDim, destX, destY, destZ, destYaw, snap.Pitch, true); err != nil {
			return PortalTravelResult{}, err
		}
	}
	s.TriggerChangeDimension(session, toDim)
	if checkFastTravel {
		s.TriggerNetherTravel(session, enteredOWX, enteredOWZ, destX, destZ)
	}

	return PortalTravelResult{
		Travelled:     true,
		FromDimension: fromDim,
		ToDimension:   toDim,
		DestX:         destX,
		DestY:         destY,
		DestZ:         destZ,
		PortalCreated: created,
		PortalShape:   shape,
	}, nil
}

// TrySpawnPortalZombifiedPiglin attempts to spawn a minecraft:zombified_piglin
// from a Nether portal block at (x, y, z) in dim following vanilla NetherPortalBlock.randomTick:
//   - Requires gamerule doMobSpawning = true and server difficulty > Peaceful (1..3).
//   - Rolls rng.Intn(2000) < difficulty (Easy: 1/2000, Normal: 2/2000, Hard: 3/2000).
//   - Spawns the zombified piglin with PortalCooldown = DefaultPortalCooldownTicks (300)
//     so it does not immediately travel back through the portal.
func (s *Server) TrySpawnPortalZombifiedPiglin(dim string, x, y, z int, rng *rand.Rand) (int32, bool) {
	if s == nil || s.entities == nil || !s.DoMobSpawning() {
		return 0, false
	}
	diff := int(s.Difficulty())
	if diff <= int(DifficultyPeaceful) {
		return 0, false
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil || !world.IsNetherPortalState(cache.GetBlock(x, y, z)) {
		return 0, false
	}
	var roll int
	if rng != nil {
		roll = rng.Intn(2000)
	} else {
		roll = rand.Intn(2000)
	}
	if roll >= diff {
		return 0, false
	}
	// Walk down to the lowest contiguous portal block in this column so the mob spawns on the bottom frame.
	spawnY := y
	for steps := 0; steps < world.MaxPortalHeight && world.IsNetherPortalState(cache.GetBlock(x, spawnY-1, z)); steps++ {
		spawnY--
	}
	typeID := registry.EntityTypeIndex("minecraft:zombified_piglin")
	if typeID < 0 {
		typeID = 0
	}
	ent := &world.Entity{
		TypeID:         typeID,
		TypeName:       "minecraft:zombified_piglin",
		Dimension:      normDim,
		X:              float64(x) + 0.5,
		Y:              float64(spawnY),
		Z:              float64(z) + 0.5,
		OnGround:       true,
		PortalCooldown: DefaultPortalCooldownTicks,
		InPortal:       true,
	}
	id := s.entities.Add(ent)
	s.SetMobHealth(id, 20.0)
	if saved := s.entities.Get(id); saved != nil {
		cp := saved.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, saved))
	}
	return id, true
}

func isCompleteLitNetherPortalAt(cache *world.Cache, x, y, z int, axis string) bool {
	if cache == nil {
		return false
	}
	if axis != world.PortalAxisZ {
		axis = world.PortalAxisX
	}
	shape, ok := world.FindEmptyPortalShapeOnAxis(cache, x, y, z, axis)
	if !ok {
		return false
	}
	for _, pos := range shape.InteriorPositions() {
		st := cache.GetBlock(pos.X, pos.Y, pos.Z)
		name, props, okP := world.BlockStateProperties(st)
		if !okP || name != "minecraft:nether_portal" {
			return false
		}
		if pAxis := props["axis"]; pAxis != "" && pAxis != axis {
			return false
		}
	}
	return true
}

// BreakConnectedNetherPortalAround checks (x, y, z) and its 6 orthogonal neighbors
// in dim for any minecraft:nether_portal blocks whose enclosing obsidian frame or
// interior is no longer complete, and cascades their removal to StateAir while
// unregistering their Portal POIs and broadcasting block/light updates.
func (s *Server) BreakConnectedNetherPortalAround(dim string, x, y, z int) []world.BlockPos {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return nil
	}
	seeds := [7]world.BlockPos{
		{X: x, Y: y, Z: z},
		{X: x + 1, Y: y, Z: z},
		{X: x - 1, Y: y, Z: z},
		{X: x, Y: y + 1, Z: z},
		{X: x, Y: y - 1, Z: z},
		{X: x, Y: y, Z: z + 1},
		{X: x, Y: y, Z: z - 1},
	}
	visited := make(map[world.BlockPos]bool)
	var removed []world.BlockPos
	var changes []world.BlockChange
	var lightChunks []world.ChunkPos
	seenLight := make(map[world.ChunkPos]bool)

	for _, seed := range seeds {
		if visited[seed] {
			continue
		}
		st := cache.GetBlock(seed.X, seed.Y, seed.Z)
		name, props, ok := world.BlockStateProperties(st)
		if !ok || name != "minecraft:nether_portal" {
			continue
		}
		axis := props["axis"]
		if axis != world.PortalAxisZ {
			axis = world.PortalAxisX
		}
		if isCompleteLitNetherPortalAt(cache, seed.X, seed.Y, seed.Z, axis) {
			continue
		}
		// Flood-fill all connected minecraft:nether_portal blocks and collapse them.
		queue := []world.BlockPos{seed}
		visited[seed] = true
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			curSt := cache.GetBlock(cur.X, cur.Y, cur.Z)
			if !world.IsNetherPortalState(curSt) {
				continue
			}
			if valid, lc := cache.SetBlockWithLight(cur.X, cur.Y, cur.Z, world.StateAir); valid {
				cache.UnregisterPortalPOI(cur)
				removed = append(removed, cur)
				changes = append(changes, world.BlockChange{
					Pos:      cur,
					OldState: curSt,
					NewState: world.StateAir,
				})
				for _, cp := range lc {
					if !seenLight[cp] {
						seenLight[cp] = true
						lightChunks = append(lightChunks, cp)
					}
				}
			}
			neighbors := [6]world.BlockPos{
				{X: cur.X + 1, Y: cur.Y, Z: cur.Z},
				{X: cur.X - 1, Y: cur.Y, Z: cur.Z},
				{X: cur.X, Y: cur.Y + 1, Z: cur.Z},
				{X: cur.X, Y: cur.Y - 1, Z: cur.Z},
				{X: cur.X, Y: cur.Y, Z: cur.Z + 1},
				{X: cur.X, Y: cur.Y, Z: cur.Z - 1},
			}
			for _, nb := range neighbors {
				if !visited[nb] && world.IsNetherPortalState(cache.GetBlock(nb.X, nb.Y, nb.Z)) {
					visited[nb] = true
					queue = append(queue, nb)
				}
			}
		}
	}
	if len(changes) > 0 {
		s.broadcastDimensionBlockChanges(normDim, cache, changes, lightChunks)
	}
	return removed
}

// InvalidatePortalPOIs unregisters any Portal POIs whose minecraft:nether_portal
// blocks were removed in changes, and cascades collapse of any connected Nether
// portal when a portal block or obsidian frame block is broken or replaced.
func (s *Server) InvalidatePortalPOIs(dim string, changes []world.BlockChange) {
	if s == nil || len(changes) == 0 {
		return
	}
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return
	}
	for _, ch := range changes {
		if !world.IsNetherPortalState(ch.NewState) {
			cache.UnregisterPortalPOI(ch.Pos)
			if world.IsNetherPortalState(ch.OldState) || world.IsObsidianState(ch.OldState) {
				s.BreakConnectedNetherPortalAround(dim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z)
			}
		}
	}
}
