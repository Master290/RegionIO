package server

import (
	"errors"
	"math"
	"os"
	"path/filepath"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Entity & Vehicle Cross-Dimension Travel ---

// ChangeEntityDimension moves a non-player entity to targetDim at (x, y, z, yaw, pitch),
// removing it from viewers in its previous dimension and spawning it for viewers in targetDim.
func (s *Server) ChangeEntityDimension(entityID int32, targetDim string, x, y, z float64, yaw, pitch float32) error {
	if s == nil || s.entities == nil || entityID <= 0 {
		return errors.New("server: invalid entity for dimension change")
	}
	normTarget := world.NormalizeDimension(targetDim)
	if !world.IsValidDimension(normTarget) {
		return errors.New("server: invalid target dimension: " + targetDim)
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return errors.New("server: entity not found")
	}
	oldDim := ent.EffectiveDimension()
	oldCX := int32(int64(math.Floor(ent.X)) >> 4)
	oldCZ := int32(int64(math.Floor(ent.Z)) >> 4)

	s.entities.Update(entityID, func(e *world.Entity) {
		e.Dimension = normTarget
		e.X = x
		e.Y = y
		e.Z = z
		e.Yaw = yaw
		e.Pitch = pitch
		e.HeadYaw = yaw
		e.VelocityX = 0
		e.VelocityY = 0
		e.VelocityZ = 0
		e.PortalCooldown = DefaultPortalCooldownTicks
		e.PortalTime = 0
		e.InPortal = true
	})

	mgr := s.vehicleManager()
	mgr.mu.Lock()
	if v, ok := mgr.vehicles[entityID]; ok && v != nil {
		v.Dimension = normTarget
	}
	mgr.mu.Unlock()

	newCX := int32(int64(math.Floor(x)) >> 4)
	newCZ := int32(int64(math.Floor(z)) >> 4)
	if oldDim != normTarget {
		s.BroadcastDimensionChunk(oldDim, oldCX, oldCZ, protocol.PlayRemoveEntities,
			encodeRemoveEntitiesPacket(nil, []int32{entityID}))
		if updated := s.entities.Get(entityID); updated != nil {
			s.BroadcastDimensionChunk(normTarget, newCX, newCZ, protocol.PlayAddEntity,
				encodeAddEntityPacket(nil, updated))
		}
	} else {
		if updated := s.entities.Get(entityID); updated != nil {
			s.BroadcastDimensionChunk(normTarget, newCX, newCZ, protocol.PlayTeleportEntity,
				encodeTeleportEntityPacket(nil, updated))
		}
	}
	return nil
}

// ChangeVehicleDimensionWithPassengers transitions a vehicle entity and all of its
// passengers (players and/or mobs) to targetDim at (x, y, z) and preserves the
// mounted passenger relationships in targetDim.
func (s *Server) ChangeVehicleDimensionWithPassengers(vehicleID int32, targetDim string, x, y, z float64, yaw float32) error {
	if s == nil || vehicleID <= 0 {
		return errors.New("server: invalid vehicle ID")
	}
	normTarget := world.NormalizeDimension(targetDim)
	passengers := s.VehiclePassengers(vehicleID)
	if err := s.ChangeEntityDimension(vehicleID, normTarget, x, y, z, yaw, 0); err != nil {
		return err
	}
	seatY := y + 0.35
	for _, pid := range passengers {
		if pSession := s.playerByEntityID(pid); pSession != nil {
			prevDim := pSession.Dimension()
			pSnap := pSession.Snapshot()
			pst := getPlayerPortalState(pSession)
			pst.mu.Lock()
			pst.inPortal = true
			pst.portalCooldown = DefaultPortalCooldownTicks
			pst.portalTime = 0
			pst.mu.Unlock()
			_ = s.ChangePlayerDimension(pSession, normTarget, x, seatY, z, yaw, pSnap.Pitch)
			if prevDim != normTarget {
				s.TriggerChangeDimension(pSession, normTarget)
			}
		} else if s.entities != nil && s.entities.Get(pid) != nil {
			_ = s.ChangeEntityDimension(pid, normTarget, x, seatY, z, yaw, 0)
		}
	}
	if len(passengers) > 0 {
		cx := int32(int64(math.Floor(x)) >> 4)
		cz := int32(int64(math.Floor(z)) >> 4)
		s.BroadcastDimensionChunk(normTarget, cx, cz, protocol.PlaySetPassengers,
			EncodeVehiclePassengersPacket(vehicleID, passengers))
	}
	return nil
}

// CheckEntityPortal inspects the blocks overlapping entityID in its current dimension
// and triggers Nether portal, End portal, or End gateway travel when eligible.
// If entityID is a vehicle carrying passengers, the vehicle and all passengers travel together.
func (s *Server) CheckEntityPortal(entityID int32) (PortalTravelResult, error) {
	if s == nil || s.entities == nil || entityID <= 0 {
		return PortalTravelResult{}, nil
	}
	// If this entity is riding a vehicle, let the root vehicle drive portal travel.
	if vID := s.EntityMountedVehicle(entityID); vID > 0 && vID != entityID {
		return s.CheckEntityPortal(vID)
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return PortalTravelResult{}, nil
	}
	fromDim := ent.EffectiveDimension()
	cache := s.DimensionChunks(fromDim)
	if cache == nil {
		return PortalTravelResult{}, nil
	}
	bx := int(math.Floor(ent.X))
	by := int(math.Floor(ent.Y))
	bz := int(math.Floor(ent.Z))

	feetName := world.BlockName(cache.GetBlock(bx, by, bz))
	bodyName := world.BlockName(cache.GetBlock(bx, by+1, bz))

	inNetherPortal := feetName == "minecraft:nether_portal" || bodyName == "minecraft:nether_portal"
	inEndPortal := feetName == "minecraft:end_portal" || bodyName == "minecraft:end_portal"
	inEndGateway := feetName == "minecraft:end_gateway" || bodyName == "minecraft:end_gateway"

	if !inNetherPortal && !inEndPortal && !inEndGateway {
		s.entities.Update(entityID, func(e *world.Entity) {
			e.InPortal = false
			if e.PortalTime > 0 {
				e.PortalTime -= 4
				if e.PortalTime < 0 {
					e.PortalTime = 0
				}
			}
			if e.PortalCooldown > 0 {
				e.PortalCooldown--
			}
		})
		return PortalTravelResult{}, nil
	}

	if ent.InPortal || ent.PortalCooldown > 0 {
		return PortalTravelResult{}, nil
	}

	if inEndGateway {
		gy := by
		if feetName != "minecraft:end_gateway" && bodyName == "minecraft:end_gateway" {
			gy = by + 1
		}
		gw := s.GetOrCreateEndGatewayAt(fromDim, bx, gy, bz)
		if gw == nil {
			return PortalTravelResult{}, nil
		}
		destX, destY, destZ := resolveEndGatewayArrival(cache, gw)
		normDim := world.NormalizeDimension(fromDim)
		key := dimBlockKey{dim: normDim, pos: world.BlockPos{X: bx, Y: gy, Z: bz}}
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
			s.BroadcastDimensionChunk(normDim, int32(bx>>4), int32(bz>>4), PlayBlockEntityDataCB,
				EncodeEndGatewayBlockEntityPacket(updatedGW))
		}
		s.broadcastEndGatewayBeamEvent(fromDim, bx, gy, bz)
		if ent.IsVehicle() {
			passengers := s.VehiclePassengers(entityID)
			if err := s.ChangeVehicleDimensionWithPassengers(entityID, fromDim, destX, destY, destZ, ent.Yaw); err != nil {
				return PortalTravelResult{}, err
			}
			for _, pid := range passengers {
				if pSession := s.playerByEntityID(pid); pSession != nil {
					s.TriggerEnterEndGateway(pSession)
				}
			}
		} else {
			if err := s.ChangeEntityDimension(entityID, fromDim, destX, destY, destZ, ent.Yaw, ent.Pitch); err != nil {
				return PortalTravelResult{}, err
			}
		}
		return PortalTravelResult{
			Travelled:     true,
			FromDimension: fromDim,
			ToDimension:   fromDim,
			DestX:         destX,
			DestY:         destY,
			DestZ:         destZ,
		}, nil
	}

	if inEndPortal {
		var toDim string
		var destX, destY, destZ float64
		if fromDim == world.DimensionEnd {
			toDim = world.DimensionOverworld
			wx, wy, wz, _ := s.WorldSpawn()
			destX, destY, destZ = float64(wx)+0.5, float64(wy), float64(wz)+0.5
		} else {
			toDim = world.DimensionEnd
			endCache := s.DimensionChunks(toDim)
			if endCache != nil {
				world.EnsureEndSpawnPlatform(endCache)
			}
			destX = float64(world.EndSpawnX) + 0.5
			destY = float64(world.EndSpawnY)
			destZ = float64(world.EndSpawnZ) + 0.5
		}
		if ent.IsVehicle() {
			if err := s.ChangeVehicleDimensionWithPassengers(entityID, toDim, destX, destY, destZ, ent.Yaw); err != nil {
				return PortalTravelResult{}, err
			}
		} else {
			if err := s.ChangeEntityDimension(entityID, toDim, destX, destY, destZ, ent.Yaw, ent.Pitch); err != nil {
				return PortalTravelResult{}, err
			}
		}
		return PortalTravelResult{
			Travelled:     true,
			FromDimension: fromDim,
			ToDimension:   toDim,
			DestX:         destX,
			DestY:         destY,
			DestZ:         destZ,
		}, nil
	}

	// Nether portal travel for entity/vehicle.
	var toDim string
	switch fromDim {
	case world.DimensionOverworld:
		toDim = world.DimensionNether
	case world.DimensionNether:
		toDim = world.DimensionOverworld
	default:
		return PortalTravelResult{}, nil
	}
	axis := world.PortalAxisX
	if _, props, ok := world.BlockStateProperties(cache.GetBlock(bx, by, bz)); ok {
		if a := props["axis"]; a == world.PortalAxisX || a == world.PortalAxisZ {
			axis = a
		}
	}
	scaledX, scaledY, scaledZ, _ := world.ScalePortalCoordinates(fromDim, toDim, ent.X, ent.Y, ent.Z)
	if wb := s.WorldBorder(); wb != nil {
		scaledX, scaledY, scaledZ = wb.ClampToBounds(scaledX, scaledY, scaledZ)
	}
	destCache := s.DimensionChunks(toDim)
	if destCache == nil {
		return PortalTravelResult{}, nil
	}
	shape, created := s.findOrCreatePortalWithinWorldBorder(destCache, toDim, int(math.Floor(scaledX)), int(math.Floor(scaledY)), int(math.Floor(scaledZ)), axis)
	destX, destY, destZ := shape.SpawnPosition()
	if wb := s.WorldBorder(); wb != nil {
		destX, destY, destZ = wb.ClampToBounds(destX, destY, destZ)
	}
	if ent.IsVehicle() {
		if err := s.ChangeVehicleDimensionWithPassengers(entityID, toDim, destX, destY, destZ, ent.Yaw); err != nil {
			return PortalTravelResult{}, err
		}
	} else {
		if err := s.ChangeEntityDimension(entityID, toDim, destX, destY, destZ, ent.Yaw, ent.Pitch); err != nil {
			return PortalTravelResult{}, err
		}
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

// --- Portal POI & End Gateway Persistence (<worldDir>/data/portals.nbt) ---

func (s *Server) portalsDataFilePath() string {
	if s == nil || s.cfg.WorldDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.WorldDir, "data", "portals.nbt")
}

// SavePortalsFile writes all dimensions' Portal POIs and EndGatewayBlockEntities
// to <worldDir>/data/portals.nbt.
func (s *Server) SavePortalsFile() error {
	path := s.portalsDataFilePath()
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	root := nbt.NewCompound()

	var poiElems []nbt.Tag
	for _, dim := range s.Dimensions() {
		cache := s.DimensionChunks(dim)
		if cache == nil {
			continue
		}
		for _, poi := range cache.PortalPOIs() {
			c := nbt.NewCompound()
			c.Set("Dimension", nbt.String(world.NormalizeDimension(dim)))
			c.Set("X", nbt.Int(int32(poi.Pos.X)))
			c.Set("Y", nbt.Int(int32(poi.Pos.Y)))
			c.Set("Z", nbt.Int(int32(poi.Pos.Z)))
			c.Set("Axis", nbt.String(poi.Axis))
			poiElems = append(poiElems, c)
		}
	}
	poiElemID := byte(nbt.TagCompound)
	if len(poiElems) == 0 {
		poiElemID = nbt.TagEnd
	}
	root.Set("PortalPOIs", nbt.List{ElemID: poiElemID, Elems: poiElems})

	mgr := s.portalManager()
	mgr.mu.Lock()
	gwElems := make([]nbt.Tag, 0, len(mgr.gateways))
	for _, gw := range mgr.gateways {
		if gw == nil {
			continue
		}
		c := nbt.NewCompound()
		c.Set("Dimension", nbt.String(world.NormalizeDimension(gw.Dimension)))
		c.Set("X", nbt.Int(int32(gw.X)))
		c.Set("Y", nbt.Int(int32(gw.Y)))
		c.Set("Z", nbt.Int(int32(gw.Z)))
		c.Set("Age", nbt.Long(gw.Age))
		c.Set("TeleportCooldown", nbt.Int(int32(gw.TeleportCooldown)))
		if gw.HasExitPortal {
			c.Set("exit_portal", nbt.IntArray([]int32{int32(gw.ExitPortal.X), int32(gw.ExitPortal.Y), int32(gw.ExitPortal.Z)}))
		}
		if gw.ExactTeleport {
			c.Set("ExactTeleport", nbt.Byte(1))
		}
		gwElems = append(gwElems, c)
	}
	dragonArr := make([]int32, len(mgr.dragonGateways))
	for i, idx := range mgr.dragonGateways {
		dragonArr[i] = int32(idx)
	}
	mgr.mu.Unlock()
	gwElemID := byte(nbt.TagCompound)
	if len(gwElems) == 0 {
		gwElemID = nbt.TagEnd
	}
	root.Set("EndGateways", nbt.List{ElemID: gwElemID, Elems: gwElems})
	root.Set("DragonGateways", nbt.IntArray(dragonArr))

	return writeFileAtomic(path, nbt.MarshalNamed("", root), 0o644)
}

// LoadPortalsFile restores Portal POIs and EndGatewayBlockEntities from <worldDir>/data/portals.nbt.
func (s *Server) LoadPortalsFile() error {
	path := s.portalsDataFilePath()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	_, tag, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		return err
	}
	root, ok := tag.(*nbt.Compound)
	if !ok || root == nil {
		return nil
	}

	if poiTag, ok := root.Get("PortalPOIs"); ok {
		if poiList, ok := poiTag.(nbt.List); ok {
			byDim := make(map[string][]world.PortalPOIEntry)
			for _, el := range poiList.Elems {
				c, ok := el.(*nbt.Compound)
				if !ok || c == nil {
					continue
				}
				dimTag, _ := c.Get("Dimension")
				xTag, _ := c.Get("X")
				yTag, _ := c.Get("Y")
				zTag, _ := c.Get("Z")
				axisTag, _ := c.Get("Axis")
				dimStr, _ := dimTag.(nbt.String)
				xi, okX := xTag.(nbt.Int)
				yi, okY := yTag.(nbt.Int)
				zi, okZ := zTag.(nbt.Int)
				axisStr, _ := axisTag.(nbt.String)
				if !okX || !okY || !okZ {
					continue
				}
				normDim := world.NormalizeDimension(string(dimStr))
				byDim[normDim] = append(byDim[normDim], world.PortalPOIEntry{
					Pos:  world.BlockPos{X: int(xi), Y: int(yi), Z: int(zi)},
					Axis: string(axisStr),
				})
			}
			for dim, entries := range byDim {
				if cache := s.DimensionChunks(dim); cache != nil {
					cache.LoadPortalPOIs(entries)
				}
			}
		}
	}

	if gwTag, ok := root.Get("EndGateways"); ok {
		if gwList, ok := gwTag.(nbt.List); ok {
			mgr := s.portalManager()
			mgr.mu.Lock()
			mgr.gateways = make(map[dimBlockKey]*EndGatewayBlockEntity, len(gwList.Elems))
			for _, el := range gwList.Elems {
				c, ok := el.(*nbt.Compound)
				if !ok || c == nil {
					continue
				}
				dimTag, _ := c.Get("Dimension")
				xTag, _ := c.Get("X")
				yTag, _ := c.Get("Y")
				zTag, _ := c.Get("Z")
				xi, okX := xTag.(nbt.Int)
				yi, okY := yTag.(nbt.Int)
				zi, okZ := zTag.(nbt.Int)
				if !okX || !okY || !okZ {
					continue
				}
				dimStr, _ := dimTag.(nbt.String)
				normDim := world.NormalizeDimension(string(dimStr))
				gw := &EndGatewayBlockEntity{
					Dimension: normDim,
					X:         int(xi),
					Y:         int(yi),
					Z:         int(zi),
				}
				if ageTag, ok := c.Get("Age"); ok {
					if v, ok := ageTag.(nbt.Long); ok {
						gw.Age = int64(v)
					}
				}
				if cdTag, ok := c.Get("TeleportCooldown"); ok {
					if v, ok := cdTag.(nbt.Int); ok {
						gw.TeleportCooldown = int(v)
					}
				}
				if epTag, ok := c.Get("exit_portal"); ok {
					if arr, ok := epTag.(nbt.IntArray); ok && len(arr) == 3 {
						gw.ExitPortal = world.BlockPos{X: int(arr[0]), Y: int(arr[1]), Z: int(arr[2])}
						gw.HasExitPortal = true
					}
				}
				if exTag, ok := c.Get("ExactTeleport"); ok {
					if v, ok := exTag.(nbt.Byte); ok && v != 0 {
						gw.ExactTeleport = true
					}
				}
				key := dimBlockKey{dim: normDim, pos: world.BlockPos{X: gw.X, Y: gw.Y, Z: gw.Z}}
				mgr.gateways[key] = gw
			}
			mgr.mu.Unlock()
		}
	}

	if dgTag, ok := root.Get("DragonGateways"); ok {
		if arr, ok := dgTag.(nbt.IntArray); ok {
			mgr := s.portalManager()
			mgr.mu.Lock()
			mgr.dragonGateways = make([]int, len(arr))
			for i, v := range arr {
				mgr.dragonGateways[i] = int(v)
			}
			mgr.mu.Unlock()
		}
	}
	return nil
}
