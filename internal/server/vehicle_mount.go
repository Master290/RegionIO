// Vehicle mounting, dismounting, passenger synchronization, camel/equine
// mount delegation, entity interaction, and steering/movement packet handlers.
package server

import (
	"math"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Mounting, Dismounting & Entity Interaction (1) ---

// PlayerMountedVehicle returns the entity ID of the vehicle currently ridden by
// session, or 0 if session is not riding a vehicle.
func (s *Server) PlayerMountedVehicle(session *PlayerSession) int32 {
	if s == nil || session == nil {
		return 0
	}
	mgr := s.peekVehicleManager()
	if mgr == nil {
		return 0
	}
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	return mgr.byPassengerPlayer[session]
}

// VehiclePassengers returns a copy of the ordered passenger entity IDs riding vehicleID.
func (s *Server) VehiclePassengers(vehicleID int32) []int32 {
	st, ok := s.VehicleStateByID(vehicleID)
	if !ok {
		return nil
	}
	return st.Passengers
}

// VehicleDriverEntityID returns the controlling passenger (seat 0) entity ID
// of vehicleID, or 0 if unridden.
func (s *Server) VehicleDriverEntityID(vehicleID int32) int32 {
	passengers := s.VehiclePassengers(vehicleID)
	if len(passengers) == 0 {
		return 0
	}
	return passengers[0]
}

func (s *Server) broadcastVehiclePassengers(dim string, cx, cz int32, vehicleID int32, passengers []int32) {
	pkt := EncodeVehiclePassengersPacket(vehicleID, passengers)
	s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlaySetPassengers, pkt)
}

// MountPlayerOnVehicle mounts session onto the rideable vehicle (boat, chest
// boat, or rideable minecart) with vehicleID, syncing passenger lists via
// ClientboundSetPassengersPacket (0x6b) and emitting GameEventEntityMount.
func (s *Server) MountPlayerOnVehicle(session *PlayerSession, vehicleID int32) (seatIndex int, ok bool) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return -1, false
	}
	session.mu.RLock()
	gameMode := session.gameMode
	health := session.health
	yaw, pitch := session.yaw, session.pitch
	session.mu.RUnlock()
	if gameMode == GameModeSpectator || health <= 0 {
		return -1, false
	}
	ent := s.entities.Get(vehicleID)
	if ent == nil || !IsRideableVehicleEntity(ent.TypeName) {
		return -1, false
	}
	// Vanilla: cannot mount a rideable minecart that is currently on a powered activator_rail.
	if fastCanonicalVehicleName(ent.TypeName) == EntityTypeMinecart && s.isVehicleOnPoweredActivatorRail(ent) {
		return -1, false
	}

	// If the player is already riding another vehicle, dismount first.
	if curVeh := s.PlayerMountedVehicle(session); curVeh != 0 && curVeh != vehicleID {
		s.DismountPlayerVehicle(session)
	}

	st := s.ensureVehicleState(vehicleID)
	if st == nil {
		return -1, false
	}
	maxCap := MaxVehiclePassengers(st.TypeName)
	if maxCap <= 0 {
		return -1, false
	}

	pid := session.EntityID
	if pid == 0 {
		pid = -1
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	for i, existing := range st.Passengers {
		if existing == pid {
			mgr.byPassengerPlayer[session] = vehicleID
			mgr.byPassengerEntity[pid] = vehicleID
			mgr.addVehiclePlayerLocked(vehicleID, session)
			mgr.mu.Unlock()
			return i, true
		}
	}
	if len(st.Passengers) >= maxCap {
		mgr.mu.Unlock()
		return -1, false
	}
	st.Passengers = append(st.Passengers, pid)
	seatIndex = len(st.Passengers) - 1
	mgr.byPassengerPlayer[session] = vehicleID
	mgr.byPassengerEntity[pid] = vehicleID
	mgr.addVehiclePlayerLocked(vehicleID, session)
	passengersCopy := make([]int32, len(st.Passengers))
	copy(passengersCopy, st.Passengers)
	mgr.mu.Unlock()

	s.SetPlayerTransform(session, ent.X, ent.Y, ent.Z, yaw, pitch, false)
	session.SetFallDistance(0)
	cp := ent.ChunkPos()
	dim := ent.EffectiveDimension()
	s.broadcastVehiclePassengers(dim, cp.X, cp.Z, vehicleID, passengersCopy)
	s.checkBoatWithGoatAdvancement(vehicleID)
	s.refreshVehicleDetectorRailComparators(vehicleID)
	s.EmitVibration(VibrationEvent{
		Dimension:      dim,
		Type:           GameEventEntityMount,
		X:              ent.X,
		Y:              ent.Y,
		Z:              ent.Z,
		Player:         session,
		SourceEntityID: session.EntityID,
		Sneaking:       session.IsSneaking(),
	})
	return seatIndex, true
}

// MountEntityOnVehicle mounts a non-player mob entity onto vehicleID.
func (s *Server) MountEntityOnVehicle(passengerEntityID, vehicleID int32) (seatIndex int, ok bool) {
	if s == nil || s.entities == nil || passengerEntityID <= 0 || vehicleID <= 0 || passengerEntityID == vehicleID {
		return -1, false
	}
	vehEnt := s.entities.Get(vehicleID)
	passEnt := s.entities.Get(passengerEntityID)
	if vehEnt == nil || passEnt == nil || !IsRideableVehicleEntity(vehEnt.TypeName) {
		return -1, false
	}
	if passEnt.IsItem() || passEnt.IsExperienceOrb() || IsVehicleEntity(passEnt.TypeName) || IsDecorationEntity(passEnt.TypeName) {
		return -1, false
	}
	st := s.ensureVehicleState(vehicleID)
	if st == nil {
		return -1, false
	}
	maxCap := MaxVehiclePassengers(st.TypeName)
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	if curVeh := mgr.byPassengerEntity[passengerEntityID]; curVeh != 0 {
		mgr.mu.Unlock()
		return -1, false
	}
	if len(st.Passengers) >= maxCap {
		mgr.mu.Unlock()
		return -1, false
	}
	st.Passengers = append(st.Passengers, passengerEntityID)
	seatIndex = len(st.Passengers) - 1
	mgr.byPassengerEntity[passengerEntityID] = vehicleID
	passengersCopy := make([]int32, len(st.Passengers))
	copy(passengersCopy, st.Passengers)
	mgr.mu.Unlock()

	s.entities.Update(passengerEntityID, func(e *world.Entity) {
		e.X = vehEnt.X
		e.Y = vehEnt.Y
		e.Z = vehEnt.Z
	})
	cp := vehEnt.ChunkPos()
	s.broadcastVehiclePassengers(vehEnt.EffectiveDimension(), cp.X, cp.Z, vehicleID, passengersCopy)
	s.checkBoatWithGoatAdvancement(vehicleID)
	s.refreshVehicleDetectorRailComparators(vehicleID)
	return seatIndex, true
}

// PlayerMountedCamel returns the entity ID of the Camel currently ridden by
// session, or 0 if session is not riding a Camel.
func (s *Server) PlayerMountedCamel(session *PlayerSession) int32 {
	if s == nil || session == nil {
		return 0
	}
	pid := session.EntityID
	mgr := s.camelManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	for camelID, st := range mgr.camels {
		if st == nil {
			continue
		}
		for _, r := range st.Passengers {
			if r == pid {
				return camelID
			}
		}
	}
	return 0
}

// DismountPlayerFromAllCamels removes playerEntityID from any Camel's passenger
// list and broadcasts updated SetPassengers packets.
func (s *Server) DismountPlayerFromAllCamels(playerEntityID int32) bool {
	if s == nil {
		return false
	}
	mgr := s.camelManager()
	mgr.mu.RLock()
	var camelIDs []int32
	for cid, st := range mgr.camels {
		if st == nil {
			continue
		}
		for _, r := range st.Passengers {
			if r == playerEntityID {
				camelIDs = append(camelIDs, cid)
				break
			}
		}
	}
	mgr.mu.RUnlock()
	if len(camelIDs) == 0 {
		return false
	}
	dismounted := false
	if sess := s.playerByEntityID(playerEntityID); sess != nil {
		for _, cid := range camelIDs {
			if s.DismountCamel(sess, cid) {
				dismounted = true
			}
		}
		return dismounted
	}
	for _, cid := range camelIDs {
		mgr.mu.Lock()
		st := mgr.camels[cid]
		var passengersCopy []int32
		removed := false
		if st != nil {
			for i, r := range st.Passengers {
				if r == playerEntityID {
					st.Passengers = append(st.Passengers[:i], st.Passengers[i+1:]...)
					removed = true
					break
				}
			}
			passengersCopy = make([]int32, len(st.Passengers))
			copy(passengersCopy, st.Passengers)
		}
		mgr.mu.Unlock()
		if removed {
			dismounted = true
			if s.entities != nil {
				if ent := s.entities.Get(cid); ent != nil {
					cp := ent.ChunkPos()
					s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetPassengersCB,
						EncodeSetPassengersPacket(cid, passengersCopy))
				}
			}
		}
	}
	return dismounted
}

// PlayerMountedEquine returns the entity ID of the horse/donkey/mule/llama/
// skeleton_horse/zombie_horse currently ridden by session, or 0 if not riding one.
func (s *Server) PlayerMountedEquine(session *PlayerSession) int32 {
	if s == nil || session == nil {
		return 0
	}
	pid := session.EntityID
	mgr := s.equineManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	for eqID, st := range mgr.equines {
		if st != nil && st.RiderEntityID == pid && pid != 0 {
			return eqID
		}
	}
	return 0
}

// DismountPlayerFromAllEquines removes playerEntityID from any equine/llama mount.
func (s *Server) DismountPlayerFromAllEquines(playerEntityID int32) bool {
	if s == nil || playerEntityID <= 0 {
		return false
	}
	mgr := s.equineManager()
	mgr.mu.RLock()
	var eqIDs []int32
	for eqID, st := range mgr.equines {
		if st != nil && st.RiderEntityID == playerEntityID {
			eqIDs = append(eqIDs, eqID)
		}
	}
	mgr.mu.RUnlock()
	dismounted := false
	for _, eqID := range eqIDs {
		if s.DismountEquine(eqID) {
			dismounted = true
		}
	}
	return dismounted
}

// DismountPlayerVehicle dismounts session from any vehicle they are currently
// riding (including Minecarts, Boats, Camels, and Equines/Llamas), places the player at a safe
// dismount position, broadcasts SetPassengers, and emits GameEventEntityDismount.
func (s *Server) DismountPlayerVehicle(session *PlayerSession) bool {
	if s == nil || session == nil {
		return false
	}
	camelDismounted := false
	if camelID := s.PlayerMountedCamel(session); camelID > 0 {
		camelDismounted = s.DismountCamel(session, camelID)
	} else if s.DismountPlayerFromAllCamels(session.EntityID) {
		camelDismounted = true
	}
	if eqID := s.PlayerMountedEquine(session); eqID > 0 {
		if s.DismountEquine(eqID) {
			camelDismounted = true
		}
	} else if s.DismountPlayerFromAllEquines(session.EntityID) {
		camelDismounted = true
	}

	mgr := s.peekVehicleManager()
	if mgr == nil {
		return camelDismounted
	}
	mgr.mu.Lock()
	vehicleID, mounted := mgr.byPassengerPlayer[session]
	if !mounted || vehicleID <= 0 {
		mgr.mu.Unlock()
		return camelDismounted
	}
	delete(mgr.byPassengerPlayer, session)
	mgr.removeVehiclePlayerLocked(vehicleID, session)
	pid := session.EntityID
	if pid == 0 {
		pid = -1
	}
	delete(mgr.byPassengerEntity, pid)

	var passengersCopy []int32
	if st := mgr.vehicles[vehicleID]; st != nil {
		for i, existing := range st.Passengers {
			if existing == pid {
				st.Passengers = append(st.Passengers[:i], st.Passengers[i+1:]...)
				break
			}
		}
		passengersCopy = make([]int32, len(st.Passengers))
		copy(passengersCopy, st.Passengers)
	}
	mgr.mu.Unlock()

	session.mu.RLock()
	dismountX, dismountY, dismountZ := session.position[0], session.position[1], session.position[2]
	yaw, pitch := session.yaw, session.pitch
	session.mu.RUnlock()
	dim := world.NormalizeDimension(session.Dimension())
	var cx, cz int32
	if s.entities != nil {
		if ent := s.entities.Get(vehicleID); ent != nil {
			dim = ent.EffectiveDimension()
			cp := ent.ChunkPos()
			cx, cz = cp.X, cp.Z
			dismountX, dismountY, dismountZ = s.resolveSafeDismountPos(dim, ent.X, ent.Y, ent.Z)
		}
	}
	s.SetPlayerTransform(session, dismountX, dismountY, dismountZ, yaw, pitch, true)
	session.SetFallDistance(0)
	s.broadcastVehiclePassengers(dim, cx, cz, vehicleID, passengersCopy)
	s.refreshVehicleDetectorRailComparators(vehicleID)
	s.EmitVibration(VibrationEvent{
		Dimension:      dim,
		Type:           GameEventEntityDismount,
		X:              dismountX,
		Y:              dismountY,
		Z:              dismountZ,
		Player:         session,
		SourceEntityID: session.EntityID,
		Sneaking:       session.IsSneaking(),
	})
	return true
}

// DismountAllVehiclePassengers ejects all player and entity passengers from vehicleID.
func (s *Server) DismountAllVehiclePassengers(vehicleID int32) int {
	if s == nil || vehicleID <= 0 {
		return 0
	}
	mgr := s.peekVehicleManager()
	if mgr == nil {
		return 0
	}
	mgr.mu.Lock()
	st := mgr.vehicles[vehicleID]
	if st == nil || len(st.Passengers) == 0 {
		mgr.mu.Unlock()
		return 0
	}
	ejected := make([]int32, len(st.Passengers))
	copy(ejected, st.Passengers)
	st.Passengers = nil
	var sessionsToDismount []*PlayerSession
	for sess, vid := range mgr.byPassengerPlayer {
		if vid == vehicleID {
			delete(mgr.byPassengerPlayer, sess)
			sessionsToDismount = append(sessionsToDismount, sess)
		}
	}
	delete(mgr.byVehiclePlayers, vehicleID)
	for _, pid := range ejected {
		delete(mgr.byPassengerEntity, pid)
	}
	mgr.mu.Unlock()

	var dim string = world.DimensionOverworld
	var cx, cz int32
	var vx, vy, vz float64
	if s.entities != nil {
		if ent := s.entities.Get(vehicleID); ent != nil {
			dim = ent.EffectiveDimension()
			cp := ent.ChunkPos()
			cx, cz = cp.X, cp.Z
			vx, vy, vz = ent.X, ent.Y, ent.Z
		}
	}
	dx, dy, dz := s.resolveSafeDismountPos(dim, vx, vy, vz)
	for _, sess := range sessionsToDismount {
		sess.mu.Lock()
		sess.position = [3]float64{dx, dy, dz}
		sess.onGround = true
		sess.mu.Unlock()
		sess.SetFallDistance(0)
		s.EmitVibration(VibrationEvent{
			Dimension:      dim,
			Type:           GameEventEntityDismount,
			X:              dx,
			Y:              dy,
			Z:              dz,
			Player:         sess,
			SourceEntityID: sess.EntityID,
			Sneaking:       sess.IsSneaking(),
		})
	}
	s.broadcastVehiclePassengers(dim, cx, cz, vehicleID, nil)
	s.refreshVehicleDetectorRailComparators(vehicleID)
	return len(ejected)
}

func (s *Server) resolveSafeDismountPos(dim string, vx, vy, vz float64) (float64, float64, float64) {
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return vx + 1.0, vy, vz
	}
	initVehicleBlockTable()
	offsets := [8][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}, {1, 1}, {-1, 1}, {1, -1}, {-1, -1}}
	bx0, by0, bz0 := int(math.Floor(vx)), int(math.Floor(vy)), int(math.Floor(vz))
	var colBuf [3]uint16
	for _, off := range offsets {
		tx, tz := bx0+off[0], bz0+off[1]
		loY, hiY := cache.GetColumnBlocks(tx, tz, by0, by0+2, colBuf[:])
		for dy := 0; dy <= 1; dy++ {
			ty := by0 + dy
			s0 := vehicleColStateAt(colBuf[:], loY, hiY, ty)
			s1 := vehicleColStateAt(colBuf[:], loY, hiY, ty+1)
			if vehicleBlockTable[s0]&vblkPassableBit != 0 && vehicleBlockTable[s1]&vblkPassableBit != 0 {
				return float64(tx) + 0.5, float64(ty), float64(tz) + 0.5
			}
		}
	}
	return vx, vy + 1.0, vz
}

// InteractWithVehicle handles right-clicking a minecart or boat/raft entity:
//   - Sneaking + right-clicking a `*_chest_boat` or any right-click on
//     `minecraft:chest_minecart` / `minecraft:hopper_minecart` opens its container menu.
//   - Right-clicking a `minecraft:furnace_minecart` while holding `minecraft:coal` or
//     `minecraft:charcoal` adds 3600 ticks of fuel and sets its push vector.
//   - Right-clicking a `minecraft:minecart`, `*_boat`, `*_raft`, or non-sneaking
//     `*_chest_boat` mounts the player onto the vehicle.
func (s *Server) InteractWithVehicle(session *PlayerSession, entityID int32) (handled bool, containerID int32, err error) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false, 0, nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsVehicleEntity(ent.TypeName) {
		return false, 0, nil
	}
	session.mu.RLock()
	gameMode := session.gameMode
	health := session.health
	px, py, pz := session.position[0], session.position[1], session.position[2]
	session.mu.RUnlock()
	if gameMode == GameModeSpectator || health <= 0 {
		return false, 0, nil
	}
	dx := ent.X - px
	dy := ent.Y - py
	dz := ent.Z - pz
	if (px != 0 || py != 0 || pz != 0) &&
		gameMode != GameModeCreative &&
		(dx*dx+dy*dy+dz*dz) > 36.0 {
		return false, 0, nil
	}

	normType := fastCanonicalVehicleName(ent.TypeName)
	switch {
	case normType == EntityTypeChestMinecart || normType == EntityTypeHopperMinecart:
		cid, openErr := s.OpenVehicleContainer(session, entityID)
		return openErr == nil, cid, openErr

	case IsChestBoatEntity(normType):
		if session.IsSneaking() {
			cid, openErr := s.OpenVehicleContainer(session, entityID)
			return openErr == nil, cid, openErr
		}
		_, mounted := s.MountPlayerOnVehicle(session, entityID)
		return mounted, 0, nil

	case normType == EntityTypeFurnaceMinecart:
		fueled := s.RefuelFurnaceMinecart(session, entityID)
		return fueled, 0, nil

	case IsRideableVehicleEntity(normType):
		if session.IsSneaking() {
			return false, 0, nil
		}
		_, mounted := s.MountPlayerOnVehicle(session, entityID)
		return mounted, 0, nil
	}
	return false, 0, nil
}

// --- Packet Handlers (2: Player Input, Move Vehicle, Paddle Boat) ---

// PlayerVehicleInput returns the most recent PlayerInput received from session.
func (s *Server) PlayerVehicleInput(session *PlayerSession) PlayerInput {
	if s == nil || session == nil {
		return PlayerInput{}
	}
	mgr := s.peekVehicleManager()
	if mgr == nil {
		return PlayerInput{}
	}
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	return mgr.playerInputs[session]
}

// HandlePlayerInputPacket processes a ServerboundPlayerInputPacket (0x2b):
// updates the player's steering input and sneaking/sprinting state, and
// dismounts the player from any ridden vehicle when Shift (sneak) is pressed.
func (s *Server) HandlePlayerInputPacket(session *PlayerSession, r *protocol.Reader) error {
	in, err := DecodePlayerInputPacket(r)
	if err != nil {
		return err
	}
	if s == nil || session == nil {
		return nil
	}
	mgr := s.vehicleManager()
	mgr.mu.Lock()
	mgr.playerInputs[session] = in
	mgr.mu.Unlock()

	session.SetSneaking(in.Shift)
	session.SetSprinting(in.Sprint)

	if in.Shift {
		if s.PlayerMountedVehicle(session) != 0 || s.PlayerMountedCamel(session) != 0 || s.PlayerMountedEquine(session) != 0 {
			s.DismountPlayerVehicle(session)
		}
		session.mu.RLock()
		isSpec := session.gameMode == GameModeSpectator
		session.mu.RUnlock()
		if isSpec && session.CameraEntityID() != session.EntityID {
			s.SetSpectatorCamera(session, session.EntityID)
		}
	}
	return nil
}

// HandleMoveVehiclePacket processes a ServerboundMoveVehiclePacket (0x22) from
// the controlling passenger of a boat, minecart, camel, or equine, validating movement,
// applying rail/water/ice/step-height constraints, syncing passenger coordinates,
// awarding distance stats, and broadcasting the vehicle's updated position.
func (s *Server) HandleMoveVehiclePacket(session *PlayerSession, r *protocol.Reader) error {
	nx, ny, nz, yaw, pitch, _, err := DecodeMoveVehiclePacket(r)
	if err != nil {
		return err
	}
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return nil
	}
	if math.IsNaN(nx) || math.IsNaN(ny) || math.IsNaN(nz) ||
		math.IsInf(nx, 0) || math.IsInf(ny, 0) || math.IsInf(nz, 0) {
		return nil
	}
	vehID := s.PlayerMountedVehicle(session)
	if vehID <= 0 {
		if camelID := s.PlayerMountedCamel(session); camelID > 0 && s.CamelDriver(camelID) == session.EntityID {
			return s.handleMoveMountedCamel(session, camelID, nx, ny, nz, yaw, pitch)
		}
		if eqID := s.PlayerMountedEquine(session); eqID > 0 && s.EquineRider(eqID) == session.EntityID {
			return s.handleMoveMountedEquine(session, eqID, nx, ny, nz, yaw, pitch)
		}
		return nil
	}
	ent := s.entities.Get(vehID)
	if ent == nil {
		return nil
	}
	pid := session.EntityID
	if pid == 0 {
		pid = -1
	}
	if driver := s.VehicleDriverEntityID(vehID); driver != pid {
		return nil
	}

	oldX, oldY, oldZ := ent.X, ent.Y, ent.Z
	dx := nx - oldX
	dy := ny - oldY
	dz := nz - oldZ
	distSq := dx*dx + dy*dy + dz*dz

	// Anti-cheat rubberband if a single move_vehicle packet teleports > 10 blocks (100 sq).
	if distSq > 100.0 {
		if session.send != nil {
			_ = session.send(protocol.PlayMoveVehicle, EncodeMoveVehiclePacket(oldX, oldY, oldZ, ent.Yaw, ent.Pitch))
		}
		return nil
	}

	dim := ent.EffectiveDimension()
	vehKind := classifyVehicleKind(ent.TypeName)
	if vehKind.isMinecart() {
		if cache := s.DimensionChunks(dim); cache != nil {
			bx, by, bz := int(math.Floor(nx)), int(math.Floor(ny)), int(math.Floor(nz))
			if st := cache.GetBlock(bx, by, bz); isVehicleRailState(st) {
				ny = railElevationAt(st, nx, by, nz)
			} else if by > world.MinY {
				if stBelow := cache.GetBlock(bx, by-1, bz); isVehicleRailState(stBelow) {
					ny = railElevationAt(stBelow, nx, by-1, nz)
				}
			}
		}
	} else if vehKind.isBoat() {
		s.breakLilyPadsInBoatPath(dim, nx, ny, nz)
	}

	vx := nx - oldX
	vy := ny - oldY
	vz := nz - oldZ
	nvx, nvy, nvz := clampVelocityShort(vx), clampVelocityShort(vy), clampVelocityShort(vz)
	s.entities.Update(vehID, func(e *world.Entity) {
		e.X = nx
		e.Y = ny
		e.Z = nz
		e.Yaw = yaw
		e.Pitch = pitch
		e.HeadYaw = yaw
		e.VelocityX = nvx
		e.VelocityY = nvy
		e.VelocityZ = nvz
	})

	s.syncVehiclePassengerPositions(vehID, nx, ny, nz)

	// Award distance statistics in centimeters.
	horizCm := int32(math.Round(math.Sqrt(dx*dx+dz*dz) * 100.0))
	if horizCm > 0 {
		if vehKind.isBoat() {
			s.AwardCustomStat(session, StatBoatOneCm, horizCm)
		} else if vehKind.isMinecart() {
			s.AwardCustomStat(session, StatMinecartOneCm, horizCm)
		}
	}

	if vehKind.isMinecart() {
		s.evaluateMinecartRailTriggers(vehID)
	}

	if s.hasConnectedPlayers() {
		updated := *ent
		updated.X = nx
		updated.Y = ny
		updated.Z = nz
		updated.Yaw = yaw
		updated.Pitch = pitch
		updated.HeadYaw = yaw
		updated.VelocityX = nvx
		updated.VelocityY = nvy
		updated.VelocityZ = nvz
		cp := updated.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayTeleportEntity, encodeTeleportEntityPacket(nil, &updated))
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayMoveVehicle, EncodeMoveVehiclePacket(nx, ny, nz, yaw, pitch))
	}
	return nil
}

func (s *Server) handleMoveMountedEquine(session *PlayerSession, eqID int32, nx, ny, nz float64, yaw, pitch float32) error {
	if s == nil || s.entities == nil || session == nil {
		return nil
	}
	ent := s.entities.Get(eqID)
	if ent == nil {
		return nil
	}
	oldX, oldY, oldZ := ent.X, ent.Y, ent.Z
	dx := nx - oldX
	dy := ny - oldY
	dz := nz - oldZ
	if dx*dx+dy*dy+dz*dz > 100.0 {
		if session.send != nil {
			_ = session.send(protocol.PlayMoveVehicle, EncodeMoveVehiclePacket(oldX, oldY, oldZ, ent.Yaw, ent.Pitch))
		}
		return nil
	}
	dim := ent.EffectiveDimension()
	vx, vy, vz := nx-oldX, ny-oldY, nz-oldZ
	nvx, nvy, nvz := clampVelocityShort(vx), clampVelocityShort(vy), clampVelocityShort(vz)
	s.entities.Update(eqID, func(e *world.Entity) {
		e.X = nx
		e.Y = ny
		e.Z = nz
		e.Yaw = yaw
		e.Pitch = pitch
		e.HeadYaw = yaw
		e.VelocityX = nvx
		e.VelocityY = nvy
		e.VelocityZ = nvz
	})
	session.mu.Lock()
	session.position = [3]float64{nx, ny, nz}
	session.onGround = false
	session.mu.Unlock()
	horizCm := int32(math.Round(math.Sqrt(dx*dx+dz*dz) * 100.0))
	if horizCm > 0 {
		s.AwardCustomStat(session, StatHorseOneCm, horizCm)
	}
	if s.hasConnectedPlayers() {
		updated := *ent
		updated.X = nx
		updated.Y = ny
		updated.Z = nz
		updated.Yaw = yaw
		updated.Pitch = pitch
		updated.HeadYaw = yaw
		updated.VelocityX = nvx
		updated.VelocityY = nvy
		updated.VelocityZ = nvz
		cp := updated.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayTeleportEntity, encodeTeleportEntityPacket(nil, &updated))
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayMoveVehicle, EncodeMoveVehiclePacket(nx, ny, nz, yaw, pitch))
	}
	return nil
}

func (s *Server) handleMoveMountedCamel(session *PlayerSession, camelID int32, nx, ny, nz float64, yaw, pitch float32) error {
	if s == nil || s.entities == nil || session == nil {
		return nil
	}
	ent := s.entities.Get(camelID)
	if ent == nil {
		return nil
	}
	oldX, oldY, oldZ := ent.X, ent.Y, ent.Z
	dx := nx - oldX
	dy := ny - oldY
	dz := nz - oldZ
	if dx*dx+dy*dy+dz*dz > 100.0 {
		if session.send != nil {
			_ = session.send(protocol.PlayMoveVehicle, EncodeMoveVehiclePacket(oldX, oldY, oldZ, ent.Yaw, ent.Pitch))
		}
		return nil
	}
	dim := ent.EffectiveDimension()
	if cache := s.DimensionChunks(dim); cache != nil {
		curBX, curBZ := int(math.Floor(oldX)), int(math.Floor(oldZ))
		candBX, candBZ := int(math.Floor(nx)), int(math.Floor(nz))
		feetY := int(math.Floor(oldY + 0.01))
		if candBX != curBX || candBZ != curBZ {
			if stepY, ok := ResolveCamelStepMove(cache, curBX, feetY, curBZ, candBX, candBZ); ok {
				if float64(stepY) > ny {
					ny = float64(stepY)
				}
			}
		}
	}
	vx, vy, vz := nx-oldX, ny-oldY, nz-oldZ
	nvx, nvy, nvz := clampVelocityShort(vx), clampVelocityShort(vy), clampVelocityShort(vz)
	s.entities.Update(camelID, func(e *world.Entity) {
		e.X = nx
		e.Y = ny
		e.Z = nz
		e.Yaw = yaw
		e.Pitch = pitch
		e.HeadYaw = yaw
		e.VelocityX = nvx
		e.VelocityY = nvy
		e.VelocityZ = nvz
	})
	for _, pid := range s.CamelPassengers(camelID) {
		if rider := s.playerByEntityID(pid); rider != nil {
			rider.mu.Lock()
			rider.position = [3]float64{nx, ny, nz}
			rider.onGround = false
			rider.mu.Unlock()
		}
	}
	if s.hasConnectedPlayers() {
		updated := *ent
		updated.X = nx
		updated.Y = ny
		updated.Z = nz
		updated.Yaw = yaw
		updated.Pitch = pitch
		updated.HeadYaw = yaw
		updated.VelocityX = nvx
		updated.VelocityY = nvy
		updated.VelocityZ = nvz
		cp := updated.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayTeleportEntity, encodeTeleportEntityPacket(nil, &updated))
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayMoveVehicle, EncodeMoveVehiclePacket(nx, ny, nz, yaw, pitch))
	}
	return nil
}

func (s *Server) syncVehiclePassengerPositionsFast(sc *vehicleTickScratch, snap *vehicleTickSnap, passCount, passSessionCount int, vx, vy, vz float64) {
	var sessions []*PlayerSession
	if passSessionCount <= len(snap.passSessions) {
		sessions = snap.passSessions[:passSessionCount]
	} else {
		sessions = snap.extraSessions[:passSessionCount]
	}
	var passengers []int32
	if passCount <= len(snap.passIDs) {
		passengers = snap.passIDs[:passCount]
	} else {
		passengers = snap.extraPassIDs[:passCount]
	}
	s.applyVehiclePassengerSync(sc, snap.kind, passengers, sessions, vx, vy, vz)
}

func (s *Server) applyVehiclePassengerSync(sc *vehicleTickScratch, kind vehicleKind, passengers []int32, sessions []*PlayerSession, vx, vy, vz float64) {
	isBoat := kind.isBoat()
	isMinecart := kind.isMinecart()
	for _, sess := range sessions {
		sess.mu.Lock()
		oldX, oldZ := sess.position[0], sess.position[2]
		sess.position = [3]float64{vx, vy, vz}
		sess.onGround = false
		sess.mu.Unlock()
		if sc != nil {
			sc.updatePlayerChunkPos(sess, vx, vz)
		}
		sess.SetFallDistance(0)
		horizCm := int32(math.Round(math.Hypot(vx-oldX, vz-oldZ) * 100.0))
		if horizCm > 0 {
			if isBoat {
				s.AwardCustomStat(sess, StatBoatOneCm, horizCm)
			} else if isMinecart {
				s.AwardCustomStat(sess, StatMinecartOneCm, horizCm)
			}
		}
	}
	if s.entities != nil && len(passengers) > 0 {
		for _, pid := range passengers {
			if pid <= 0 {
				continue
			}
			isPlayer := false
			for _, sess := range sessions {
				if sess.EntityID == pid {
					isPlayer = true
					break
				}
			}
			if isPlayer {
				continue
			}
			s.entities.Update(pid, func(e *world.Entity) {
				e.X = vx
				e.Y = vy
				e.Z = vz
			})
		}
	}
}

func (s *Server) syncVehiclePassengerPositions(vehicleID int32, vx, vy, vz float64) {
	mgr := s.peekVehicleManager()
	if mgr == nil {
		return
	}
	var passBuf [MaxBoatPassengers]int32
	var sessBuf [MaxBoatPassengers]*PlayerSession
	mgr.mu.Lock()
	st := mgr.vehicles[vehicleID]
	var kind vehicleKind
	var passengers []int32
	var sessions []*PlayerSession
	if st != nil && len(st.Passengers) > 0 {
		kind = st.kind
		if kind == vehicleKindUnknown {
			kind = classifyVehicleKind(st.TypeName)
			st.kind = kind
		}
		passengers = append(passBuf[:0], st.Passengers...)
		sessions = mgr.collectVehiclePlayersLocked(vehicleID, sessBuf[:0])
	}
	mgr.mu.Unlock()
	if len(passengers) == 0 && len(sessions) == 0 {
		return
	}
	s.applyVehiclePassengerSync(nil, kind, passengers, sessions, vx, vy, vz)
}
