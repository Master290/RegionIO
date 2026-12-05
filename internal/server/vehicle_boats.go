// Boat, chest boat, and bamboo raft medium classification, friction,
// water-surface placement, paddling, lily-pad breaking, and per-tick physics.
package server

import (
	"math"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// BoatMedium classifies the surface medium beneath or around a boat.
type BoatMedium int8

const (
	BoatMediumInAir BoatMedium = iota
	BoatMediumInWater
	BoatMediumUnderWater
	BoatMediumOnIce
	BoatMediumOnBlueIce
	BoatMediumOnSlime
	BoatMediumOnLand
)

// UseBoatItemInAir handles right-clicking in air (PlayUseItemSB) while holding
// a boat/raft item and looking at water or a solid surface within 5 blocks
// (matching vanilla BoatItem.use Fluid.SOURCE_ONLY raytrace).
func (s *Server) UseBoatItemInAir(session *PlayerSession, hand int32) (int32, bool) {
	if s == nil || session == nil || session.IsDead() {
		return 0, false
	}
	_, stack := session.handSlotAndStack(hand)
	if stack.IsEmpty() {
		return 0, false
	}
	vehType, ok := VehicleEntityTypeForItem(stack.ResolvedID())
	if !ok || !IsBoatEntity(vehType) {
		return 0, false
	}
	session.mu.RLock()
	gameMode := session.gameMode
	eyeX, eyeY, eyeZ := session.position[0], session.position[1]+1.62, session.position[2]
	yaw, pitch := session.yaw, session.pitch
	session.mu.RUnlock()
	if gameMode == GameModeSpectator {
		return 0, false
	}
	dim := world.NormalizeDimension(session.Dimension())
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return 0, false
	}
	initVehicleBlockTable()

	lx, ly, lz := ElytraLookVector(yaw, pitch)
	for step := 1; step <= 20; step++ {
		dist := float64(step) * 0.25
		rx := eyeX + lx*dist
		ry := eyeY + ly*dist
		rz := eyeZ + lz*dist
		bx, by, bz := int(math.Floor(rx)), int(math.Floor(ry)), int(math.Floor(rz))
		st := cache.GetBlock(bx, by, bz)
		if st == world.StateAir {
			continue
		}
		info := vehicleBlockTable[st]
		isWater := info&vblkSurfaceMask == vblkSurfaceWater
		if isWater || info&vblkPassableBit == 0 {
			if !s.consumeHandItemOne(session, hand) {
				return 0, false
			}
			s.RecordItemUsed(session, vehType, 1)
			spawnY := float64(by + 1)
			if isWater {
				spawnY = float64(by+1) - 0.1
			}
			id, _ := s.SpawnVehicle(dim, vehType, float64(bx)+0.5, spawnY, float64(bz)+0.5, yaw)
			return id, id != 0
		}
	}
	return 0, false
}

func (s *Server) checkBoatWithGoatAdvancement(vehicleID int32) {
	if s == nil || s.entities == nil || vehicleID <= 0 {
		return
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	st := mgr.vehicles[vehicleID]
	if st == nil || !IsBoatEntity(st.TypeName) || len(st.Passengers) < 2 {
		mgr.mu.Unlock()
		return
	}
	var passBuf [MaxBoatPassengers]int32
	passengers := append(passBuf[:0], st.Passengers...)
	var sessBuf [MaxBoatPassengers]*PlayerSession
	sessions := mgr.collectVehiclePlayersLocked(vehicleID, sessBuf[:0])
	mgr.mu.Unlock()
	if len(sessions) == 0 {
		return
	}
	hasGoat := false
	for _, pid := range passengers {
		if pid > 0 {
			if ent := s.entities.Get(pid); ent != nil && fastCanonicalVehicleName(ent.TypeName) == "minecraft:goat" {
				hasGoat = true
				break
			}
		}
	}
	if hasGoat {
		for _, sess := range sessions {
			s.TriggerRideBoatWithGoat(sess)
		}
	}
}

// HandlePaddleBoatPacket processes a ServerboundPaddleBoatPacket (0x23) from the
// driver of a boat/raft, updating LeftPaddle/RightPaddle and broadcasting
// synched entity data to nearby players.
func (s *Server) HandlePaddleBoatPacket(session *PlayerSession, r *protocol.Reader) error {
	left, right, err := DecodePaddleBoatPacket(r)
	if err != nil {
		return err
	}
	if s == nil || s.entities == nil || session == nil {
		return nil
	}
	vehID := s.PlayerMountedVehicle(session)
	if vehID <= 0 {
		return nil
	}
	ent := s.entities.Get(vehID)
	if ent == nil || !IsBoatEntity(ent.TypeName) {
		return nil
	}
	st := s.ensureVehicleState(vehID)
	if st == nil {
		return nil
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	pid := session.EntityID
	if pid == 0 {
		pid = -1
	}
	if len(st.Passengers) == 0 || st.Passengers[0] != pid {
		mgr.mu.Unlock()
		return nil
	}
	st.LeftPaddle = left
	st.RightPaddle = right
	bubble := st.BubbleTime
	mgr.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlaySetEntityData,
		EncodeBoatPaddleDataPacket(vehID, left, right, bubble))
	return nil
}

// --- Boat Surface Medium & Physics Helpers (5) ---

func isBoatWaterOrBubbleInfo(info uint16) bool {
	surf := info & vblkSurfaceMask
	return surf == vblkSurfaceWater || surf == vblkSurfaceBubbleUp || surf == vblkSurfaceBubbleDrag
}

func isBoatBubbleInfo(info uint16) bool {
	surf := info & vblkSurfaceMask
	return surf == vblkSurfaceBubbleUp || surf == vblkSurfaceBubbleDrag
}

func isBoatDestPassableInfo(info uint16) bool {
	if info&vblkPassableBit != 0 {
		return true
	}
	surf := info & vblkSurfaceMask
	return surf == vblkSurfaceWater || surf == vblkSurfaceBubbleUp || surf == vblkSurfaceBubbleDrag || surf == vblkSurfaceLilyPad
}

// classifyBoatMediumWithCache classifies a boat's surface medium in a single
// GetColumnBlocks call and returns the LUT-decoded curInfo and belowInfo for
// reuse by buoyancy, bubble-column, and collision checks.
func classifyBoatMediumWithCache(cache *world.Cache, x, y, z float64) (medium BoatMedium, curInfo, belowInfo uint16, bx, by, belowY, bz int) {
	if cache == nil {
		return BoatMediumInAir, 0, 0, 0, 0, 0, 0
	}
	bx = int(math.Floor(x))
	by = int(math.Floor(y))
	bz = int(math.Floor(z))
	belowY = int(math.Floor(y - 0.05))

	var colBuf [3]uint16
	loY, hiY := cache.GetColumnBlocks(bx, bz, belowY, by+1, colBuf[:])
	curState := vehicleColStateAt(colBuf[:], loY, hiY, by)
	aboveState := vehicleColStateAt(colBuf[:], loY, hiY, by+1)
	belowState := vehicleColStateAt(colBuf[:], loY, hiY, belowY)

	curInfo = vehicleBlockTable[curState]
	aboveInfo := vehicleBlockTable[aboveState]
	belowInfo = vehicleBlockTable[belowState]

	curWater := isBoatWaterOrBubbleInfo(curInfo)
	if curWater && isBoatWaterOrBubbleInfo(aboveInfo) {
		return BoatMediumUnderWater, curInfo, belowInfo, bx, by, belowY, bz
	}
	if curWater {
		return BoatMediumInWater, curInfo, belowInfo, bx, by, belowY, bz
	}
	if isBoatWaterOrBubbleInfo(belowInfo) {
		return BoatMediumInWater, curInfo, belowInfo, bx, by, belowY, bz
	}
	switch belowInfo & vblkSurfaceMask {
	case vblkSurfaceBlueIce:
		return BoatMediumOnBlueIce, curInfo, belowInfo, bx, by, belowY, bz
	case vblkSurfaceIce:
		return BoatMediumOnIce, curInfo, belowInfo, bx, by, belowY, bz
	}
	if belowInfo&vblkSlimeBit != 0 {
		return BoatMediumOnSlime, curInfo, belowInfo, bx, by, belowY, bz
	}
	if belowInfo&vblkPassableBit == 0 {
		return BoatMediumOnLand, curInfo, belowInfo, bx, by, belowY, bz
	}
	return BoatMediumInAir, curInfo, belowInfo, bx, by, belowY, bz
}

// ClassifyBoatMedium determines the surface medium (water, underwater, ice,
// blue ice, land, or air) for a boat at (x, y, z) in dim.
func (s *Server) ClassifyBoatMedium(dim string, x, y, z float64) BoatMedium {
	if s == nil {
		return BoatMediumInAir
	}
	cache := s.DimensionChunks(world.NormalizeDimension(dim))
	if cache == nil {
		return BoatMediumInAir
	}
	initVehicleBlockTable()
	medium, _, _, _, _, _, _ := classifyBoatMediumWithCache(cache, x, y, z)
	return medium
}

// BoatFrictionForMedium returns the horizontal velocity retention factor per
// tick for a boat in medium (`0.9` in water, `0.98` on ice/packed_ice, `0.989`
// on blue_ice, `0.8` on slime_block, `0.45` on regular land, `0.9` in air).
func BoatFrictionForMedium(medium BoatMedium) float64 {
	switch medium {
	case BoatMediumOnBlueIce:
		return BoatFrictionBlueIce
	case BoatMediumOnIce:
		return BoatFrictionIce
	case BoatMediumOnSlime:
		return BoatFrictionSlime
	case BoatMediumInWater, BoatMediumUnderWater:
		return BoatFrictionWater
	case BoatMediumOnLand:
		return BoatFrictionLand
	default:
		return BoatFrictionAir
	}
}

func (s *Server) breakLilyPadsInBoatPath(dim string, x, y, z float64) {
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return
	}
	initVehicleBlockTable()
	s.breakLilyPadsInBoatPathWithCache(nil, cache, dim, x, y, z)
}

func (s *Server) breakLilyPadsInBoatPathWithCache(sc *vehicleTickScratch, cache *world.Cache, dim string, x, y, z float64) {
	if cache == nil {
		return
	}
	by := int(math.Floor(y))
	// Deduplicate {floor(x-0.6), floor(x), floor(x+0.6)} -> contiguous [bxMin..bxMax] (2 or 3 values).
	bxMin := int(math.Floor(x - 0.6))
	bxMax := int(math.Floor(x + 0.6))
	bzMin := int(math.Floor(z - 0.6))
	bzMax := int(math.Floor(z + 0.6))

	var colBuf [2]uint16
	for bx := bxMin; bx <= bxMax; bx++ {
		for bz := bzMin; bz <= bzMax; bz++ {
			loY, hiY := cache.GetColumnBlocks(bx, bz, by, by+1, colBuf[:])
			if loY > hiY {
				continue
			}
			for py := loY; py <= hiY; py++ {
				if vehicleBlockTable[colBuf[py-loY]]&vblkSurfaceMask == vblkSurfaceLilyPad {
					if broken, upd := cache.BreakBlockWithUpdates(bx, py, bz); broken {
						s.broadcastDimensionBlockChanges(dim, cache, upd.Changes, upd.LightChanged)
						if s.DoTileDrops() {
							s.SpawnItemEntityInDimension(dim, float64(bx)+0.5, float64(py)+0.25, float64(bz)+0.5,
								world.NewNamedItemStack("minecraft:lily_pad", 1))
							if sc != nil {
								sc.itemsDirty = true
							}
						}
					}
				}
			}
		}
	}
}

func (s *Server) tickSingleBoatWithCtx(mgr *serverVehicleManager, sc *vehicleTickScratch, entityID int32, ent *world.Entity, dim string, snap *vehicleTickSnap) {
	cache := s.vehicleDimensionCache(sc, dim)
	vx := float64(ent.VelocityX) / 8000.0
	vy := float64(ent.VelocityY) / 8000.0
	vz := float64(ent.VelocityZ) / 8000.0
	yaw := ent.Yaw

	origPassengerCount := snap.passCount
	passCount := snap.passCount
	passSessionCount := snap.passSessionCount
	origDeltaRot := snap.deltaRot
	origSubmerged := snap.submerged
	origBubbleTime := snap.bubbleTime
	deltaRot := origDeltaRot
	submerged := origSubmerged
	bubbleTime := origBubbleTime
	leftPaddle, rightPaddle := snap.leftPaddle, snap.rightPaddle

	medium, curInfo, origBelowInfo, bx, by, origBelowY, bz := classifyBoatMediumWithCache(cache, ent.X, ent.Y, ent.Z)
	friction := BoatFrictionForMedium(medium)

	// Apply medium-specific vertical buoyancy / gravity.
	switch medium {
	case BoatMediumUnderWater:
		submerged++
		if submerged >= BoatMaxSubmergedTicks {
			s.DismountAllVehiclePassengers(entityID)
			passCount = 0
			passSessionCount = 0
		}
		vy = (vy + 0.06) * 0.6
	case BoatMediumInWater:
		submerged = 0
		waterY := math.Floor(ent.Y) + 0.9
		if cache != nil && !isBoatWaterOrBubbleInfo(curInfo) {
			waterY = math.Floor(ent.Y-0.05) + 0.9
		}
		vy = (waterY - ent.Y) * 0.2
	case BoatMediumOnIce, BoatMediumOnBlueIce, BoatMediumOnSlime, BoatMediumOnLand:
		submerged = 0
		vy = 0
	default:
		submerged = 0
		vy -= BoatGravity
	}

	// Bubble column rocking / upward bounce / whirlpool sinking.
	var bubbleMetaChanged bool
	if cache != nil {
		colInfo := curInfo
		if !isBoatBubbleInfo(colInfo) {
			colInfo = origBelowInfo
		}
		if !isBoatBubbleInfo(colInfo) && by > world.MinY && ent.Y-float64(by) < 0.35 {
			colInfo = vehicleBlockTable[cache.GetBlock(bx, by-1, bz)]
		}
		if isBoatBubbleInfo(colInfo) {
			bubbleTime++
			bubbleMetaChanged = true
			if colInfo&vblkSurfaceMask == vblkSurfaceBubbleDrag {
				vy -= 0.03
				if bubbleTime >= 60 {
					s.DismountAllVehiclePassengers(entityID)
					passCount = 0
					passSessionCount = 0
					if vy > -0.06 {
						vy = -0.06
					} else {
						vy -= 0.06
					}
				}
			} else {
				if isBoatWaterOrBubbleInfo(curInfo) && vy < 0.06 {
					vy = 0.06
				}
				if bubbleTime >= 60 {
					s.DismountAllVehiclePassengers(entityID)
					passCount = 0
					passSessionCount = 0
				}
			}
		} else if bubbleTime > 0 {
			bubbleTime = 0
			bubbleMetaChanged = true
		}
	}

	// Apply horizontal medium friction BEFORE driver acceleration (matching vanilla
	// AbstractBoat.floatBoat() -> controlBoat()) so terminal speed equals accel/(1-friction):
	// ice/packed_ice (0.98) -> ~40 m/s, blue_ice (0.989) -> ~72.7 m/s, water (0.90) -> 8 m/s.
	vx *= friction
	vz *= friction

	// Apply driver steering input when mounted.
	if snap.hasDriver {
		driverInput := snap.driverInput
		deltaRot *= BoatYawDecay
		if driverInput.Left {
			deltaRot -= 1.0
		}
		if driverInput.Right {
			deltaRot += 1.0
		}
		yaw += deltaRot * BoatTurnAccelDeg
		rad := float64(yaw) * math.Pi / 180.0
		forwardX := -math.Sin(rad)
		forwardZ := math.Cos(rad)
		var accel float64
		if driverInput.Forward {
			accel += BoatForwardAccel
		}
		if driverInput.Backward {
			accel -= BoatBackwardAccel
		}
		if driverInput.Right != driverInput.Left && !driverInput.Forward && !driverInput.Backward {
			accel += 0.005
		}
		vx += forwardX * accel
		vz += forwardZ * accel
	} else {
		deltaRot = 0
	}

	if math.Abs(vx) < 1e-4 {
		vx = 0
	}
	if math.Abs(vz) < 1e-4 {
		vz = 0
	}

	if deltaRot != origDeltaRot || submerged != origSubmerged || bubbleTime != origBubbleTime {
		mgr.mu.Lock()
		if st := mgr.vehicles[entityID]; st != nil {
			st.DeltaRot = deltaRot
			st.Submerged = submerged
			st.BubbleTime = bubbleTime
		}
		mgr.mu.Unlock()
	}

	if bubbleMetaChanged {
		cp := ent.ChunkPos()
		broadcastBoatPaddleData(sc, dim, cp.X, cp.Z, entityID, leftPaddle, rightPaddle, bubbleTime)
	}

	nextX := ent.X + vx
	nextY := ent.Y + vy
	nextZ := ent.Z + vz

	// Check horizontal solid block collision and vertical ground support.
	if cache != nil {
		nbx, nby, nbz := int(math.Floor(nextX)), int(math.Floor(nextY)), int(math.Floor(nextZ))
		var destInfo uint16
		if nbx == bx && nby == by && nbz == bz {
			destInfo = curInfo
		} else if nbx == bx && nby == origBelowY && nbz == bz {
			destInfo = origBelowInfo
		} else {
			destInfo = vehicleBlockTable[cache.GetBlock(nbx, nby, nbz)]
		}
		if !isBoatDestPassableInfo(destInfo) {
			nextX, nextZ = ent.X, ent.Z
			vx, vz = 0, 0
			nbx, nbz = bx, bz
		}
		belowY := int(math.Floor(nextY - 0.05))
		if belowY >= world.MinY {
			var bInfo uint16
			if nbx == bx && nbz == bz && belowY == origBelowY {
				bInfo = origBelowInfo
			} else if nbx == bx && nbz == bz && belowY == by {
				bInfo = curInfo
			} else if belowY == nby {
				bInfo = destInfo
			} else {
				bInfo = vehicleBlockTable[cache.GetBlock(nbx, belowY, nbz)]
			}
			if !isBoatWaterOrBubbleInfo(bInfo) && bInfo&vblkPassableBit == 0 && nextY < float64(belowY+1) {
				nextY = float64(belowY + 1)
				vy = 0
			}
		}
	}

	if vx != 0 || vz != 0 {
		s.breakLilyPadsInBoatPathWithCache(sc, cache, dim, nextX, nextY, nextZ)
	}

	posChanged := nextX != ent.X || nextY != ent.Y || nextZ != ent.Z || yaw != ent.Yaw
	if posChanged {
		nvx, nvy, nvz := clampVelocityShort(vx), clampVelocityShort(vy), clampVelocityShort(vz)
		s.entities.Update(entityID, func(e *world.Entity) {
			e.X = nextX
			e.Y = nextY
			e.Z = nextZ
			e.Yaw = yaw
			e.HeadYaw = yaw
			e.VelocityX = nvx
			e.VelocityY = nvy
			e.VelocityZ = nvz
		})
		if passCount > 0 || passSessionCount > 0 {
			s.syncVehiclePassengerPositionsFast(sc, snap, passCount, passSessionCount, nextX, nextY, nextZ)
		}
		if len(sc.players) > 0 {
			updated := *ent
			updated.X = nextX
			updated.Y = nextY
			updated.Z = nextZ
			updated.Yaw = yaw
			updated.HeadYaw = yaw
			updated.VelocityX = nvx
			updated.VelocityY = nvy
			updated.VelocityZ = nvz
			cp := updated.ChunkPos()
			broadcastVehicleTeleport(sc, dim, cp.X, cp.Z, &updated)
		}
	}

	// Boats with open passenger seats pick up nearby non-aquatic mobs on collision.
	if origPassengerCount < snap.kind.maxPassengers() && (vx*vx+vz*vz > 0.0025) {
		s.tryPickupMobIntoVehicleWithScratch(sc, entityID, dim, nextX, nextY, nextZ)
	}
}
