// Player movement processing, chunk-scoped entity and player visibility
// tracking, and entity spawn/delta/teleport/tab-list packet senders.
package network

import (
	"errors"
	"math"
	"time"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/server"
	"regionio/internal/world"
)

// ErrFlyingNotEnabled is returned when a Survival/Adventure player exceeds the
// server's floating-tick limit while allow-flight=false.
var ErrFlyingNotEnabled = errors.New("multiplayer.disconnect.flying")

// onPlayerMove recenters the streamer when the player crosses into a new chunk.
// It is a non-blocking push; the read loop never waits on generation.
func (h *handler) onPlayerMove(x, y, z float64, yaw, pitch float32, onGround bool) error {
	if math.IsNaN(x) || math.IsNaN(y) || math.IsNaN(z) ||
		math.IsInf(x, 0) || math.IsInf(y, 0) || math.IsInf(z, 0) ||
		math.IsNaN(float64(yaw)) || math.IsNaN(float64(pitch)) ||
		math.IsInf(float64(yaw), 0) || math.IsInf(float64(pitch), 0) {
		return errors.New("invalid player position")
	}
	if math.Abs(x) > maxPlayerXZ || math.Abs(z) > maxPlayerXZ || math.Abs(y) > maxPlayerY {
		return errors.New("player position outside world bounds")
	}
	if h.session != nil && h.session.IsDead() {
		return nil
	}
	var prev server.PlayerSnapshot
	if h.session != nil {
		prev = h.session.Snapshot()
		if !h.srv.ValidatePlayerMoveStep(h.session, prev.X, prev.Y, prev.Z, x, y, z) {
			_ = h.sendPlayerPosition(0)
			return nil
		}
		if x != prev.X || y != prev.Y || z != prev.Z || yaw != prev.Yaw || pitch != prev.Pitch {
			h.session.MarkActive()
		}
	}
	h.srv.SetPlayerTransform(h.session, x, y, z, yaw, pitch, onGround)
	if h.session != nil {
		_, _, _, _, inWater := h.srv.StepPlayerFluidAndBubbleColumn(h.session)
		h.srv.RecordPlayerMovementExhaustion(h.session, prev.X, prev.Y, prev.Z, x, y, z, prev.OnGround, onGround)
		h.srv.RecordPlayerMovementStats(h.session, prev.X, prev.Y, prev.Z, x, y, z, prev.OnGround, onGround)
		if h.session.IsFallFlying() {
			h.srv.HandlePlayerElytraMove(h.session, prev.X, prev.Y, prev.Z, x, y, z, prev.OnGround, onGround)
		} else {
			h.srv.HandlePlayerFall(h.session, prev.Y, y, prev.OnGround, onGround)
		}
		h.srv.TryPickupItems(h.session)
		h.srv.PickupNearbyExperienceOrbs(h.session)
		bx, by, bz := int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z))
		if !prev.OnGround && onGround {
			h.srv.EmitPlayerMovementVibration(h.session, server.GameEventHitGround, x, y, z)
			// Survival/Adventure falls are handled by HandlePlayerFall above; also
			// trample farmland on Creative/Elytra landings from > 0.5 blocks.
			if fallDist := prev.Y - y; fallDist > 0.5 && !h.session.IsFlying() &&
				(prev.GameMode == server.GameModeCreative || h.session.IsFallFlying()) {
				if trampled, res := h.srv.CheckPlayerFarmlandTrample(h.session, fallDist, nil); trampled && len(res.Changes) > 0 {
					h.broadcastBlockChanges(h.session.Dimension(), h.srv.PlayerChunks(h.session), res)
				}
			}
		}
		if (x-prev.X)*(x-prev.X)+(z-prev.Z)*(z-prev.Z) > 1e-4 {
			if !inWater {
				if cache := h.srv.PlayerChunks(h.session); cache != nil {
					st := cache.GetBlock(bx, by, bz)
					inWater = st == world.StateWater || world.IsBubbleColumnBlock(st) || world.IsWaterlogged(st)
				}
			}
			if inWater {
				h.srv.TriggerEnterBlock(h.session, "minecraft:water")
				h.srv.EmitPlayerMovementVibration(h.session, server.GameEventSwim, x, y, z)
			} else if onGround {
				h.srv.EmitPlayerMovementVibration(h.session, server.GameEventStep, x, y, z)
			}
		}
		h.srv.HandlePlayerStepOnSculkShrieker(h.session, x, y, z)
		if prev.GameMode != server.GameModeSpectator {
			if cache := h.srv.PlayerChunks(h.session); cache != nil {
				if st := cache.GetBlock(bx, by, bz); st != world.StateAir && server.IsSculkSensorBlock(st) {
					h.srv.StepOnSculkSensor(h.session, h.session.EntityID, bx, by, bz, h.session.IsSneaking())
				} else if by > world.MinY {
					if stBelow := cache.GetBlock(bx, by-1, bz); stBelow != world.StateAir && server.IsSculkSensorBlock(stBelow) {
						h.srv.StepOnSculkSensor(h.session, h.session.EntityID, bx, by-1, bz, h.session.IsSneaking())
					}
				}
			}
		}
		h.srv.StepPressurePlateAt(h.session.Dimension(), bx, by, bz)
		h.srv.OnEntityStepTripwire(h.session.Dimension(), bx, by, bz)
		h.srv.ApplyCampfireContactDamageToPlayer(h.session)
		h.srv.HandlePlayerInsideCauldron(h.session, bx, by, bz, false)
		if onGround {
			h.srv.ApplyPlayerFrostWalker(h.session, bx, by, bz)
			h.srv.CheckPlayerWalkOnPowderSnowWithLeatherBoots(h.session)
		}
		h.srv.StepPlayerPowderSnow(h.session)
		res, err := h.srv.HandlePlayerMovePortal(h.session)
		if err != nil {
			return err
		}
		if res.Travelled {
			h.srv.ResetPlayerFloatingTicks(h.session)
			return nil
		}
		if af := h.srv.StepPlayerAntiFlight(h.session, prev.Y, y, onGround); af.ShouldKickForFlying {
			if h.conn != nil {
				_ = h.conn.Send(protocol.PlayDisconnect, server.EncodeDisconnectPacket(server.TranslatableComponent("multiplayer.disconnect.flying")))
			}
			return ErrFlyingNotEnabled
		}
	}
	cx := int32(int64(math.Floor(x)) >> 4)
	cz := int32(int64(math.Floor(z)) >> 4)
	if h.streamer != nil {
		prevCX := int32(int64(math.Floor(prev.X)) >> 4)
		prevCZ := int32(int64(math.Floor(prev.Z)) >> 4)
		if h.session == nil || cx != prevCX || cz != prevCZ {
			h.streamer.requestRecenter(cx, cz)
		}
	}
	return nil
}

// visibleEntity is the comparable state retained by one client's visibility
// tracker. OnGround is separate because mobs currently always use true.
type visibleEntity struct {
	entity     world.Entity
	onGround   bool
	respawnSeq uint32
}

// entitySyncLoop maintains tab-list membership and chunk-scoped entity state at 20 Hz.
func (h *handler) entitySyncLoop() {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-h.ctx.Done():
			return
		case <-ticker.C:
			if err := h.syncVisibleEntities(); err != nil {
				return
			}
		}
	}
}

// syncVisibleEntities performs one deterministic visibility pass. Keeping it
// separate from the ticker makes the four-client workflow integration-testable.
func (h *handler) syncVisibleEntities() error {
	if h.session == nil {
		return nil
	}
	h.entitySyncMu.Lock()
	defer h.entitySyncMu.Unlock()

	if h.knownPlayers == nil {
		h.knownPlayers = make(map[[16]byte]bool)
	}
	if h.knownEntities == nil {
		h.knownEntities = make(map[int32]visibleEntity)
	}

	viewer := h.session.Snapshot()
	radius := viewer.ViewDistance
	if radius <= 0 {
		radius = h.visibilityRadius()
	}
	players := h.srv.PlayerSnapshots()
	currentPlayers := make(map[[16]byte]bool, len(players))
	for _, player := range players {
		currentPlayers[player.Profile.UUID] = true
		if !h.knownPlayers[player.Profile.UUID] {
			if err := h.sendPlayerInfoAdd(player.Profile); err != nil {
				return err
			}
			h.knownPlayers[player.Profile.UUID] = true
		}
	}

	currentEntities := make(map[int32]visibleEntity, len(h.knownEntities))
	var deadPlayers map[int32]bool
	for _, player := range players {
		if player.EntityID == viewer.EntityID || player.RemovedAfterDeath || !playerVisible(viewer, player, radius) ||
			!h.entityChunkResident(player.X, player.Z) {
			continue
		}
		if player.Health <= 0 {
			if deadPlayers == nil {
				deadPlayers = make(map[int32]bool, 1)
			}
			deadPlayers[player.EntityID] = true
		}
		currentEntities[player.EntityID] = visibleEntity{
			entity: world.Entity{
				ID: player.EntityID, UUID: player.Profile.UUID,
				TypeID: registry.EntityTypeIndex("minecraft:player"), TypeName: "minecraft:player",
				X: player.X, Y: player.Y, Z: player.Z,
				Yaw: player.Yaw, Pitch: player.Pitch, HeadYaw: player.Yaw,
				Dimension: world.NormalizeDimension(player.Dimension),
			},
			onGround:   player.OnGround,
			respawnSeq: player.RespawnSeq,
		}
	}
	for _, entity := range h.srv.Entities().All() {
		if entityVisible(viewer, entity, radius) && h.entityChunkResident(entity.X, entity.Z) {
			currentEntities[entity.ID] = visibleEntity{entity: entity, onGround: true}
		}
	}

	for id, current := range currentEntities {
		known, exists := h.knownEntities[id]
		if exists && known.respawnSeq != current.respawnSeq {
			if err := h.sendRemoveEntity(id); err != nil {
				return err
			}
			exists = false
		}
		if !exists {
			entity := current.entity
			if err := h.sendAddEntity(&entity); err != nil {
				return err
			}
			if entity.IsItem() && !entity.IsExperienceOrb() {
				if err := h.conn.Send(protocol.PlaySetEntityData, server.EncodeItemEntityData(entity.ID, entity.Item)); err != nil {
					return err
				}
			}
			if entity.IsExperienceOrb() && h.srv != nil {
				if metaPkt := h.srv.ExperienceOrbEntityDataPacket(entity.ID); len(metaPkt) > 0 {
					if err := h.conn.Send(protocol.PlaySetEntityData, metaPkt); err != nil {
						return err
					}
				}
			}
			if entity.IsVillager() && h.srv != nil {
				if err := h.conn.Send(protocol.PlaySetEntityData, h.srv.VillagerEntityDataPacket(entity.ID)); err != nil {
					return err
				}
			}
			if server.IsBossOrBossSupportEntity(entity.TypeName) && h.srv != nil {
				if metaPkt := h.srv.BossOrSupportEntityDataPacket(entity.ID, entity.TypeName); len(metaPkt) > 0 {
					if err := h.conn.Send(protocol.PlaySetEntityData, metaPkt); err != nil {
						return err
					}
				}
			}
			if server.IsDecorationEntity(entity.TypeName) && h.srv != nil {
				if metaPkt := h.srv.DecorationEntityDataPacket(entity.ID); len(metaPkt) > 0 {
					if err := h.conn.Send(protocol.PlaySetEntityData, metaPkt); err != nil {
						return err
					}
				}
				if entity.TypeName == server.EntityTypeArmorStand {
					if eqPkt := h.srv.ArmorStandEquipmentPacket(entity.ID); len(eqPkt) > 0 {
						if err := h.conn.Send(protocol.PlaySetEquipment, eqPkt); err != nil {
							return err
						}
					}
				}
			}
			if entity.TypeName == server.MobTypeWarden && h.srv != nil {
				if metaPkt := h.srv.WardenEntityDataPacket(entity.ID); len(metaPkt) > 0 {
					if err := h.conn.Send(protocol.PlaySetEntityData, metaPkt); err != nil {
						return err
					}
				}
			}
			if (server.IsRaiderMobType(entity.TypeName) || entity.TypeName == server.MobTypeVex) && h.srv != nil {
				if metaPkt := h.srv.RaiderEntityDataPacket(entity.ID); len(metaPkt) > 0 {
					if err := h.conn.Send(protocol.PlaySetEntityData, metaPkt); err != nil {
						return err
					}
				}
				if eqPkt := h.srv.RaiderEquipmentPacket(entity.ID); len(eqPkt) > 0 {
					if err := h.conn.Send(protocol.PlaySetEquipment, eqPkt); err != nil {
						return err
					}
				}
			}
			if entity.TypeName == server.EntityTypeFishingBobber && h.srv != nil {
				if metaPkt := h.srv.FishingBobberEntityDataPacket(entity.ID); len(metaPkt) > 0 {
					if err := h.conn.Send(protocol.PlaySetEntityData, metaPkt); err != nil {
						return err
					}
				}
			}
			if entity.TypeName == server.EntityTypeFireworkRocket && h.srv != nil {
				if metaPkt := h.srv.FireworkRocketEntityDataPacket(entity.ID); len(metaPkt) > 0 {
					if err := h.conn.Send(protocol.PlaySetEntityData, metaPkt); err != nil {
						return err
					}
				}
			}
			if entity.IsVehicle() && h.srv != nil {
				for _, metaPkt := range h.srv.VehicleEntityDataPackets(entity.ID) {
					if len(metaPkt) > 0 {
						if err := h.conn.Send(protocol.PlaySetEntityData, metaPkt); err != nil {
							return err
						}
					}
				}
				if passengers := h.srv.VehiclePassengers(entity.ID); len(passengers) > 0 {
					if err := h.conn.Send(protocol.PlaySetPassengers, server.EncodeVehiclePassengersPacket(entity.ID, passengers)); err != nil {
						return err
					}
				}
			}
			if entity.TypeName == "minecraft:player" && h.srv != nil {
				if metaPkt := h.srv.PlayerAvatarEntityDataPacketByEntityID(entity.ID); len(metaPkt) > 0 {
					_, mh, sp, decErr := server.DecodePlayerAvatarEntityDataPacket(protocol.NewReader(metaPkt))
					if decErr == nil && (mh != server.PlayerMainHandRight || sp != server.DefaultPlayerSkinParts) {
						if err := h.conn.Send(protocol.PlaySetEntityData, metaPkt); err != nil {
							return err
						}
					}
				}
				if flagsPkt := h.srv.PlayerSharedFlagsAndPosePacketByEntityID(entity.ID); len(flagsPkt) > 0 {
					if err := h.conn.Send(protocol.PlaySetEntityData, flagsPkt); err != nil {
						return err
					}
				}
				if deadPlayers[entity.ID] {
					if err := h.conn.Send(protocol.PlaySetEntityData, server.EncodePlayerDeathEntityDataPacket(entity.ID)); err != nil {
						return err
					}
				}
				if eqPkt := h.srv.PlayerEquipmentPacketByEntityID(entity.ID); len(eqPkt) > 0 {
					if err := h.conn.Send(protocol.PlaySetEquipment, eqPkt); err != nil {
						return err
					}
				}
			}
			if h.srv != nil {
				for _, metaPkt := range h.srv.EntitySpawnMetadataPackets(&entity) {
					if err := h.conn.Send(protocol.PlaySetEntityData, metaPkt); err != nil {
						return err
					}
				}
				for _, eqPkt := range h.srv.EntitySpawnEquipmentPackets(&entity) {
					if err := h.conn.Send(protocol.PlaySetEquipment, eqPkt); err != nil {
						return err
					}
				}
			}
		} else if known != current {
			entity := current.entity
			if err := h.sendEntityDeltaOrTeleport(known, current); err != nil {
				return err
			}
			if byte(known.entity.HeadYaw*256.0/360.0) != byte(entity.HeadYaw*256.0/360.0) {
				if err := h.conn.Send(protocol.PlayRotateHead, server.EncodeRotateHeadPacket(entity.ID, entity.HeadYaw)); err != nil {
					return err
				}
			}
		}
	}
	for id := range h.knownEntities {
		if _, visible := currentEntities[id]; !visible {
			if err := h.sendRemoveEntity(id); err != nil {
				return err
			}
		}
	}
	h.knownEntities = currentEntities

	for uuid := range h.knownPlayers {
		if !currentPlayers[uuid] {
			if err := h.sendPlayerInfoRemove(uuid); err != nil {
				return err
			}
			delete(h.knownPlayers, uuid)
		}
	}
	return nil
}

func (h *handler) entityChunkResident(x, z float64) bool {
	if h.streamer == nil {
		return true
	}
	cx := int32(int64(math.Floor(x)) >> 4)
	cz := int32(int64(math.Floor(z)) >> 4)
	return h.streamer.isResident(cx, cz)
}

func playerVisible(viewer, target server.PlayerSnapshot, radius int) bool {
	if world.NormalizeDimension(viewer.Dimension) != world.NormalizeDimension(target.Dimension) {
		return false
	}
	return chunksWithin(viewer.X, viewer.Z, target.X, target.Z, radius)
}

func entityVisible(viewer server.PlayerSnapshot, target world.Entity, radius int) bool {
	if world.NormalizeDimension(viewer.Dimension) != target.EffectiveDimension() {
		return false
	}
	return chunksWithin(viewer.X, viewer.Z, target.X, target.Z, radius)
}

func chunksWithin(ax, az, bx, bz float64, radius int) bool {
	acx := int32(int64(math.Floor(ax)) >> 4)
	acz := int32(int64(math.Floor(az)) >> 4)
	bcx := int32(int64(math.Floor(bx)) >> 4)
	bcz := int32(int64(math.Floor(bz)) >> 4)
	dx := acx - bcx
	if dx < 0 {
		dx = -dx
	}
	dz := acz - bcz
	if dz < 0 {
		dz = -dz
	}
	return dx <= int32(radius) && dz <= int32(radius)
}

func (h *handler) sendPlayerInfoAdd(profile server.Profile) error {
	entry := server.TabListEntry{
		UUID:     profile.UUID,
		Name:     profile.Name,
		GameMode: server.GameModeCreative,
		Listed:   true,
		ShowHat:  true,
	}
	if h.srv != nil {
		if p := h.srv.PlayerByName(profile.Name); p != nil {
			entry = h.srv.BuildTabListEntry(p)
		}
	}
	return h.conn.Send(protocol.PlayPlayerInfoUpdate, server.EncodePlayerInfoUpdatePacket(server.PlayerInfoActionAll, []server.TabListEntry{entry}))
}

func (h *handler) sendPlayerInfoRemove(uuid [16]byte) error {
	w := protocol.NewWriter(20)
	w.VarInt(1)
	w.UUID(uuid)
	return h.conn.SendWriter(protocol.PlayPlayerInfoRemove, w)
}

// sendAddEntity sends the minecraft:add_entity packet.
func (h *handler) sendAddEntity(e *world.Entity) error {
	if h.srv != nil && server.IsDecorationEntity(e.TypeName) {
		return h.conn.Send(protocol.PlayAddEntity, h.srv.EncodeDecorationAddEntityPacket(nil, e))
	}
	if h.srv != nil && e.TypeName == server.EntityTypeFishingBobber {
		return h.conn.Send(protocol.PlayAddEntity, h.srv.EncodeFishingBobberAddEntityPacket(nil, e))
	}
	if h.srv != nil && e.IsExperienceOrb() {
		return h.conn.Send(protocol.PlayAddEntity, h.srv.EncodeExperienceOrbAddEntityPacket(nil, e))
	}
	w := protocol.NewWriter(64)
	w.VarInt(e.ID)
	w.UUID(e.UUID)
	w.VarInt(int32(e.TypeID))
	w.Float64(e.X).Float64(e.Y).Float64(e.Z)
	w.LPVec3(
		float64(e.VelocityX)/8000.0,
		float64(e.VelocityY)/8000.0,
		float64(e.VelocityZ)/8000.0,
	)
	w.Byte(byte(e.Pitch * 256.0 / 360.0))
	w.Byte(byte(e.Yaw * 256.0 / 360.0))
	w.Byte(byte(e.HeadYaw * 256.0 / 360.0))
	var data int32
	if h.srv != nil {
		data = h.srv.EntityAddData(e)
	}
	w.VarInt(data)
	return h.conn.SendWriter(protocol.PlayAddEntity, w)
}

func encodeEntityFixedCoord(v float64) int64 {
	return int64(math.Round(v * 4096.0))
}

func (h *handler) sendEntityDeltaOrTeleport(known, current visibleEntity) error {
	entity := current.entity
	dx := encodeEntityFixedCoord(entity.X) - encodeEntityFixedCoord(known.entity.X)
	dy := encodeEntityFixedCoord(entity.Y) - encodeEntityFixedCoord(known.entity.Y)
	dz := encodeEntityFixedCoord(entity.Z) - encodeEntityFixedCoord(known.entity.Z)
	curYaw := byte(entity.Yaw * 256.0 / 360.0)
	curPitch := byte(entity.Pitch * 256.0 / 360.0)
	prevYaw := byte(known.entity.Yaw * 256.0 / 360.0)
	prevPitch := byte(known.entity.Pitch * 256.0 / 360.0)
	moved := dx != 0 || dy != 0 || dz != 0
	rotated := curYaw != prevYaw || curPitch != prevPitch
	groundChanged := current.onGround != known.onGround
	velChanged := entity.VelocityX != known.entity.VelocityX ||
		entity.VelocityY != known.entity.VelocityY ||
		entity.VelocityZ != known.entity.VelocityZ

	if dx < math.MinInt16 || dx > math.MaxInt16 ||
		dy < math.MinInt16 || dy > math.MaxInt16 ||
		dz < math.MinInt16 || dz > math.MaxInt16 {
		return h.sendEntityTeleportState(&entity, current.onGround)
	}

	if moved && rotated {
		if err := h.conn.Send(protocol.PlayMoveEntityPosRot, server.EncodeMoveEntityPosRotPacket(entity.ID, int16(dx), int16(dy), int16(dz), curYaw, curPitch, current.onGround)); err != nil {
			return err
		}
	} else if moved {
		if err := h.conn.Send(protocol.PlayMoveEntityPos, server.EncodeMoveEntityPosPacket(entity.ID, int16(dx), int16(dy), int16(dz), current.onGround)); err != nil {
			return err
		}
	} else if rotated || groundChanged {
		if err := h.conn.Send(protocol.PlayMoveEntityRot, server.EncodeMoveEntityRotPacket(entity.ID, curYaw, curPitch, current.onGround)); err != nil {
			return err
		}
	}

	if velChanged {
		if err := h.conn.Send(protocol.PlaySetEntityMotion, server.EncodeSetEntityMotionPacket(
			entity.ID,
			float64(entity.VelocityX)/8000.0,
			float64(entity.VelocityY)/8000.0,
			float64(entity.VelocityZ)/8000.0,
		)); err != nil {
			return err
		}
	}
	return nil
}

func (h *handler) sendEntityTeleport(e *world.Entity) error {
	return h.sendEntityTeleportState(e, true)
}

func (h *handler) sendEntityTeleportState(e *world.Entity, onGround bool) error {
	w := protocol.NewWriter(64)
	w.VarInt(e.ID)
	// PositionMoveRotation: position, deltaMovement, yRot, xRot.
	w.Float64(e.X).Float64(e.Y).Float64(e.Z)
	w.Float64(float64(e.VelocityX) / 8000.0)
	w.Float64(float64(e.VelocityY) / 8000.0)
	w.Float64(float64(e.VelocityZ) / 8000.0)
	w.Float32(e.Yaw)
	w.Float32(e.Pitch)
	w.Int32(0) // Relative.SET_STREAM_CODEC uses ByteBufCodecs.INT; no relative flags.
	w.Bool(onGround)
	return h.conn.SendWriter(protocol.PlayTeleportEntity, w)
}

func (h *handler) sendRemoveEntity(id int32) error {
	w := protocol.NewWriter(16)
	w.VarInt(1) // count
	w.VarInt(id)
	return h.conn.SendWriter(protocol.PlayRemoveEntities, w)
}
