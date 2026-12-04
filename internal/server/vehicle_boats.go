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
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return 0, false
	}
	dim := world.NormalizeDimension(snap.Dimension)
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return 0, false
	}

	lx, ly, lz := ElytraLookVector(snap.Yaw, snap.Pitch)
	eyeX, eyeY, eyeZ := snap.X, snap.Y+1.62, snap.Z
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
		name := world.BlockName(st)
		if name == "minecraft:water" || !isPassableBlock(st) {
			if !s.consumeHandItemOne(session, hand) {
				return 0, false
			}
			s.RecordItemUsed(session, vehType, 1)
			spawnY := float64(by + 1)
			if name == "minecraft:water" {
				spawnY = float64(by+1) - 0.1
			}
			id, _ := s.SpawnVehicle(dim, vehType, float64(bx)+0.5, spawnY, float64(bz)+0.5, snap.Yaw)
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
	passengers := make([]int32, len(st.Passengers))
	copy(passengers, st.Passengers)
	var sessions []*PlayerSession
	for sess, vid := range mgr.byPassengerPlayer {
		if vid == vehicleID && sess != nil {
			sessions = append(sessions, sess)
		}
	}
	mgr.mu.Unlock()
	if len(sessions) == 0 {
		return
	}
	hasGoat := false
	for _, pid := range passengers {
		if pid > 0 {
			if ent := s.entities.Get(pid); ent != nil && canonicalResourceName(ent.TypeName) == "minecraft:goat" {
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
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))

	curState := cache.GetBlock(bx, by, bz)
	curName := world.BlockName(curState)
	aboveState := cache.GetBlock(bx, by+1, bz)
	aboveName := world.BlockName(aboveState)

	if (curName == "minecraft:water" || curName == "minecraft:bubble_column") &&
		(aboveName == "minecraft:water" || aboveName == "minecraft:bubble_column") {
		return BoatMediumUnderWater
	}
	if curName == "minecraft:water" || curName == "minecraft:bubble_column" {
		return BoatMediumInWater
	}
	belowState := cache.GetBlock(bx, int(math.Floor(y-0.05)), bz)
	belowName := world.BlockName(belowState)
	if belowName == "minecraft:water" || belowName == "minecraft:bubble_column" {
		return BoatMediumInWater
	}
	switch belowName {
	case "minecraft:blue_ice":
		return BoatMediumOnBlueIce
	case "minecraft:ice", "minecraft:packed_ice", "minecraft:frosted_ice":
		return BoatMediumOnIce
	}
	if !isPassableBlock(belowState) {
		return BoatMediumOnLand
	}
	return BoatMediumInAir
}

// BoatFrictionForMedium returns the horizontal velocity retention factor per
// tick for a boat in medium (`0.9` in water, `0.98` on ice, `0.989` on blue ice,
// `0.6` on land, `0.9` in air).
func BoatFrictionForMedium(medium BoatMedium) float64 {
	switch medium {
	case BoatMediumOnBlueIce:
		return BoatFrictionBlueIce
	case BoatMediumOnIce:
		return BoatFrictionIce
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
	by := int(math.Floor(y))
	for dy := 0; dy <= 1; dy++ {
		for dx := -1; dx <= 1; dx++ {
			for dz := -1; dz <= 1; dz++ {
				bx := int(math.Floor(x + float64(dx)*0.6))
				bz := int(math.Floor(z + float64(dz)*0.6))
				st := cache.GetBlock(bx, by+dy, bz)
				if world.BlockName(st) == "minecraft:lily_pad" {
					if broken, upd := cache.BreakBlockWithUpdates(bx, by+dy, bz); broken {
						s.broadcastDimensionBlockChanges(dim, cache, upd.Changes, upd.LightChanged)
						if s.DoTileDrops() {
							s.SpawnItemEntityInDimension(dim, float64(bx)+0.5, float64(by+dy)+0.25, float64(bz)+0.5,
								world.NewNamedItemStack("minecraft:lily_pad", 1))
						}
					}
				}
			}
		}
	}
}

func (s *Server) tickSingleBoat(entityID int32, ent *world.Entity) {
	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)
	vx := float64(ent.VelocityX) / 8000.0
	vy := float64(ent.VelocityY) / 8000.0
	vz := float64(ent.VelocityZ) / 8000.0
	yaw := ent.Yaw

	mgr := s.vehicleManager()
	mgr.mu.Lock()
	st := mgr.vehicles[entityID]
	if st == nil {
		mgr.mu.Unlock()
		return
	}
	typeName := st.TypeName
	passengerCount := len(st.Passengers)
	var driverInput PlayerInput
	var hasDriver bool
	if passengerCount > 0 {
		driverID := st.Passengers[0]
		for sess, vid := range mgr.byPassengerPlayer {
			if vid == entityID && (sess.EntityID == driverID || (sess.EntityID == 0 && driverID == -1)) {
				driverInput = mgr.playerInputs[sess]
				hasDriver = true
				break
			}
		}
	}
	deltaRot := st.DeltaRot
	submerged := st.Submerged
	bubbleTime := st.BubbleTime
	leftPaddle, rightPaddle := st.LeftPaddle, st.RightPaddle
	mgr.mu.Unlock()

	medium := s.ClassifyBoatMedium(dim, ent.X, ent.Y, ent.Z)
	friction := BoatFrictionForMedium(medium)

	// Apply medium-specific vertical buoyancy / gravity.
	switch medium {
	case BoatMediumUnderWater:
		submerged++
		if submerged >= BoatMaxSubmergedTicks {
			s.DismountAllVehiclePassengers(entityID)
		}
		vy = (vy + 0.06) * 0.6
	case BoatMediumInWater:
		submerged = 0
		waterY := math.Floor(ent.Y) + 0.9
		if cache != nil {
			curName := world.BlockName(cache.GetBlock(int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z))))
			if curName != "minecraft:water" && curName != "minecraft:bubble_column" {
				waterY = math.Floor(ent.Y-0.05) + 0.9
			}
		}
		vy = (waterY - ent.Y) * 0.2
	case BoatMediumOnIce, BoatMediumOnBlueIce, BoatMediumOnLand:
		submerged = 0
		vy = 0
	default:
		submerged = 0
		vy -= BoatGravity
	}

	// Bubble column rocking / upward bounce / whirlpool sinking.
	var bubbleMetaChanged bool
	if cache != nil {
		bx, by, bz := int(math.Floor(ent.X)), int(math.Floor(ent.Y)), int(math.Floor(ent.Z))
		colState := cache.GetBlock(bx, by, bz)
		if world.BlockName(colState) != "minecraft:bubble_column" {
			colState = cache.GetBlock(bx, int(math.Floor(ent.Y-0.05)), bz)
		}
		if world.BlockName(colState) == "minecraft:bubble_column" {
			bubbleTime++
			bubbleMetaChanged = true
			_, props, _ := world.BlockStateProperties(colState)
			if props["drag"] == "true" {
				vy -= 0.03
				if bubbleTime >= 60 {
					s.DismountAllVehiclePassengers(entityID)
					vy -= 0.06
				}
			} else {
				if vy < 0.06 {
					vy = 0.06
				}
			}
		} else if bubbleTime > 0 {
			bubbleTime = 0
			bubbleMetaChanged = true
		}
	}

	// Apply driver steering input when mounted.
	if hasDriver {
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

	vx *= friction
	vz *= friction
	if math.Abs(vx) < 1e-4 {
		vx = 0
	}
	if math.Abs(vz) < 1e-4 {
		vz = 0
	}

	mgr.mu.Lock()
	if st := mgr.vehicles[entityID]; st != nil {
		st.DeltaRot = deltaRot
		st.Submerged = submerged
		st.BubbleTime = bubbleTime
	}
	mgr.mu.Unlock()

	if bubbleMetaChanged {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEntityData,
			EncodeBoatPaddleDataPacket(entityID, leftPaddle, rightPaddle, bubbleTime))
	}

	nextX := ent.X + vx
	nextY := ent.Y + vy
	nextZ := ent.Z + vz

	// Check horizontal solid block collision.
	if cache != nil {
		nbx, nby, nbz := int(math.Floor(nextX)), int(math.Floor(nextY)), int(math.Floor(nextZ))
		destState := cache.GetBlock(nbx, nby, nbz)
		destName := world.BlockName(destState)
		if destName != "minecraft:water" && destName != "minecraft:bubble_column" &&
			destName != "minecraft:lily_pad" && !isPassableBlock(destState) {
			nextX, nextZ = ent.X, ent.Z
			vx, vz = 0, 0
		}
		belowY := int(math.Floor(nextY - 0.05))
		if belowY >= world.MinY {
			belowState := cache.GetBlock(int(math.Floor(nextX)), belowY, int(math.Floor(nextZ)))
			belowName := world.BlockName(belowState)
			if belowName != "minecraft:water" && belowName != "minecraft:bubble_column" && !isPassableBlock(belowState) && nextY < float64(belowY+1) {
				nextY = float64(belowY + 1)
				vy = 0
			}
		}
	}

	if vx != 0 || vz != 0 {
		s.breakLilyPadsInBoatPath(dim, nextX, nextY, nextZ)
	}

	posChanged := nextX != ent.X || nextY != ent.Y || nextZ != ent.Z || yaw != ent.Yaw
	if posChanged {
		s.entities.Update(entityID, func(e *world.Entity) {
			e.X = nextX
			e.Y = nextY
			e.Z = nextZ
			e.Yaw = yaw
			e.HeadYaw = yaw
			e.VelocityX = clampVelocityShort(vx)
			e.VelocityY = clampVelocityShort(vy)
			e.VelocityZ = clampVelocityShort(vz)
		})
		s.syncVehiclePassengerPositions(entityID, nextX, nextY, nextZ)
		if updated := s.entities.Get(entityID); updated != nil {
			cp := updated.ChunkPos()
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayTeleportEntity, encodeTeleportEntityPacket(nil, updated))
		}
	}

	// Boats with open passenger seats pick up nearby non-aquatic mobs on collision.
	if passengerCount < MaxVehiclePassengers(typeName) && (vx*vx+vz*vz > 0.0025) {
		s.tryPickupMobIntoVehicle(entityID, dim, nextX, nextY, nextZ)
	}
}
