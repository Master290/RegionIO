package server

import (
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ShootDragonFireball spawns and launches a minecraft:dragon_fireball from the
// Ender Dragon toward (targetX, targetY, targetZ).
func (s *Server) ShootDragonFireball(dragonID int32, startX, startY, startZ, targetX, targetY, targetZ float64) (int32, bool) {
	if s == nil || s.entities == nil {
		return 0, false
	}
	dx := targetX - startX
	dy := targetY - startY
	dz := targetZ - startZ
	dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
	if dist < 1e-4 {
		dx, dy, dz, dist = 0, -1, 0, 1
	}
	vx := (dx / dist) * DragonFireballSpeed
	vy := (dy / dist) * DragonFireballSpeed
	vz := (dz / dist) * DragonFireballSpeed

	typeID := ResolveEntityTypeID(EntityTypeDragonFireball)
	if typeID < 0 {
		typeID = EntityTypeDragonFireballID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  EntityTypeDragonFireball,
		Dimension: world.DimensionEnd,
		X:         startX,
		Y:         startY,
		Z:         startZ,
		VelocityX: clampVelocityShort(vx),
		VelocityY: clampVelocityShort(vy),
		VelocityZ: clampVelocityShort(vz),
		OnGround:  false,
	})
	fb := &DragonFireballProjectile{
		EntityID:      id,
		OwnerEntityID: dragonID,
		Dimension:     world.DimensionEnd,
		X:             startX,
		Y:             startY,
		Z:             startZ,
		VX:            vx,
		VY:            vy,
		VZ:            vz,
	}
	mgr := s.dragonManager()
	mgr.mu.Lock()
	mgr.fireballs[id] = fb
	mgr.mu.Unlock()

	cx := int32(int64(math.Floor(startX)) >> 4)
	cz := int32(int64(math.Floor(startZ)) >> 4)
	if ent := s.entities.Get(id); ent != nil {
		s.BroadcastDimensionChunk(world.DimensionEnd, cx, cz, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
	}
	s.BroadcastDimensionChunk(world.DimensionEnd, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.ender_dragon.shoot", SoundSourceHostile, startX, startY, startZ, 5.0, 1.0, 0))
	return id, true
}

// SpawnDragonBreathCloud spawns a Dragon's Breath minecraft:area_effect_cloud at
// (x, y, z) in dimension.
func (s *Server) SpawnDragonBreathCloud(dimension string, x, y, z float64, ownerID int32) int32 {
	if s == nil || s.entities == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(EntityTypeAreaEffectCloud)
	if typeID < 0 {
		typeID = EntityTypeAreaEffectCloudID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  EntityTypeAreaEffectCloud,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  true,
	})
	cloud := &DragonBreathCloud{
		EntityID:       id,
		OwnerEntityID:  ownerID,
		Dimension:      normDim,
		X:              x,
		Y:              y,
		Z:              z,
		Radius:         DragonBreathCloudRadius,
		RemainingTicks: DragonBreathCloudDurationTicks,
	}
	mgr := s.dragonManager()
	mgr.mu.Lock()
	mgr.clouds[id] = cloud
	mgr.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
	}
	return id
}

// TryCollectDragonBreath checks if session is holding a minecraft:glass_bottle
// near an active Dragon's Breath cloud and fills it into 1x minecraft:dragon_breath.
func (s *Server) TryCollectDragonBreath(session *PlayerSession) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	held := session.HeldItem()
	if held.IsEmpty() || canonicalResourceName(held.ResolvedID()) != "minecraft:glass_bottle" {
		return false
	}
	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)

	mgr := s.dragonManager()
	mgr.mu.Lock()
	var matchedID int32
	for id, cl := range mgr.clouds {
		if cl == nil || cl.Dimension != dim {
			continue
		}
		dx := snap.X - cl.X
		dy := snap.Y - cl.Y
		dz := snap.Z - cl.Z
		if dx*dx+dy*dy+dz*dz <= (cl.Radius+2.0)*(cl.Radius+2.0) {
			matchedID = id
			cl.Radius -= 0.5
			if cl.Radius < 1.0 {
				delete(mgr.clouds, id)
			}
			break
		}
	}
	stillExists := mgr.clouds[matchedID] != nil
	mgr.mu.Unlock()

	if matchedID == 0 {
		return false
	}
	if !stillExists && s.entities != nil {
		s.entities.Remove(matchedID)
		cx := int32(int64(math.Floor(snap.X)) >> 4)
		cz := int32(int64(math.Floor(snap.Z)) >> 4)
		s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlayRemoveEntities, encodeRemoveEntitiesPacket(nil, []int32{matchedID}))
	}

	breath := world.NewNamedItemStack(DragonBreathItemID, 1)
	if breath.IsEmpty() {
		return false
	}
	s.ConsumeHeldItem(session, 1)
	added, changed := session.AddItemToInventory(breath)
	if session.send != nil {
		for _, slot := range changed {
			stID := session.NextContainerStateID()
			_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotPacket(stID, slot, session.InventorySlot(slot)))
		}
	}
	if added < 1 {
		s.SpawnItemEntityInDimension(dim, snap.X, snap.Y+0.5, snap.Z, breath)
	}
	s.GrantCriterion(session, "minecraft:end/dragon_breath", "dragon_breath")
	return true
}

func (s *Server) findExistingEnderDragonEntity2612() *world.Entity {
	if s == nil || s.entities == nil {
		return nil
	}
	for _, ent := range s.entities.AppendAll(nil) {
		if canonicalResourceName(ent.TypeName) == MobTypeEnderDragon &&
			ent.EffectiveDimension() == world.DimensionEnd {
			cp := ent
			return &cp
		}
	}
	return nil
}

func (s *Server) attachExistingEnderDragon2612(ent *world.Entity, previouslyKilled bool, portalY int) {
	if s == nil || ent == nil {
		return
	}
	hp := s.MobHealth(ent.ID)
	if hp <= 0 {
		hp = DefaultEnderDragonMaxHealth
		s.SetMobHealth(ent.ID, hp)
	}
	bar := s.CreateEntityBossBar(
		ent.ID,
		ChatComponent{Translate: "entity.minecraft.ender_dragon"},
		BossBarColorPink,
		BossBarOverlayProgress,
		false,
		true,
		true,
	)
	s.UpdateRuntimeBossBarHealth(bar.UUID, hp, DefaultEnderDragonMaxHealth)
	s.SyncRuntimeBossBarPlayersInRange(bar.UUID, world.DimensionEnd, 0, 128, 0, EnderDragonBossBarRange)

	mgr := s.dragonManager()
	mgr.mu.Lock()
	if portalY > 0 {
		mgr.fight.PortalY = portalY
	} else if mgr.fight.PortalY <= 0 {
		mgr.fight.PortalY = s.ResolveEndPortalY()
	}
	mgr.fight.Initialized = true
	mgr.fight.DragonEntityID = ent.ID
	mgr.fight.DragonAlive = true
	mgr.fight.DragonKilled = false
	if previouslyKilled {
		mgr.fight.PreviouslyKilled = true
	}
	mgr.fight.Health = hp
	mgr.fight.MaxHealth = DefaultEnderDragonMaxHealth
	mgr.fight.BossBarUUID = bar.UUID
	mgr.mu.Unlock()
}

// TickEnderDragons steps the EndDragonFight manager, active Ender Dragon phase
// machine, End Crystal healing beam, Dragon Fireballs, and Dragon's Breath clouds
// by one game tick (20 TPS), matching `EnderDragonFight.tick()` & `scanState()` in 26.1.2.
func (s *Server) TickEnderDragons(rng *rand.Rand) {
	if s == nil || s.entities == nil {
		return
	}
	mgr := s.dragonManager()
	mgr.mu.RLock()
	initDone := mgr.fight.Initialized
	alive := mgr.fight.DragonAlive
	killed := mgr.fight.DragonKilled
	respawning := mgr.fight.Respawning
	portalY := mgr.fight.PortalY
	mgr.mu.RUnlock()

	hasPlayerInEnd := false
	for _, p := range s.onlinePlayersSnapshot() {
		if p != nil && !p.IsDead() && world.NormalizeDimension(p.Snapshot().Dimension) == world.DimensionEnd {
			hasPlayerInEnd = true
			break
		}
	}

	if !initDone && hasPlayerInEnd {
		// Vanilla `EnderDragonFight.scanState()`: check if an active Exit Portal already exists
		// before starting a fresh fight so legacy/untracked killed-dragon worlds keep their portal!
		endCache := s.DimensionChunks(world.DimensionEnd)
		if foundY, hasActivePortal := hasActiveExitPortal2612(endCache); hasActivePortal {
			if existing := s.findExistingEnderDragonEntity2612(); existing != nil {
				s.attachExistingEnderDragon2612(existing, true, foundY)
			} else {
				mgr.mu.Lock()
				mgr.fight.Initialized = true
				mgr.fight.PreviouslyKilled = true
				mgr.fight.DragonKilled = true
				mgr.fight.DragonAlive = false
				mgr.fight.DragonEntityID = 0
				mgr.fight.PortalY = foundY
				mgr.mu.Unlock()
				_ = s.SaveDragonFightFile()
			}
		} else {
			_, _ = s.StartEndDragonFight()
		}
		mgr.mu.RLock()
		alive = mgr.fight.DragonAlive
		respawning = mgr.fight.Respawning
		mgr.mu.RUnlock()
	} else if initDone && !killed && !alive && !respawning && hasPlayerInEnd {
		// Vanilla `EnderDragonFight.tick()` -> `findOrCreateDragon()` when restarting mid-fight (`dragonKilled == false`).
		if existing := s.findExistingEnderDragonEntity2612(); existing != nil {
			s.attachExistingEnderDragon2612(existing, false, portalY)
		} else {
			if portalY <= 0 {
				portalY = s.ResolveEndPortalY()
			}
			if endCache := s.DimensionChunks(world.DimensionEnd); endCache != nil {
				if _, hasActive := hasActiveExitPortal2612(endCache); !hasActive {
					changes := PlaceEndPodium(endCache, portalY, false, false)
					if len(changes) > 0 {
						s.broadcastDimensionBlockChanges(world.DimensionEnd, endCache, changes, nil)
					}
				}
			}
			if len(s.EndCrystalsInDimension(world.DimensionEnd)) == 0 {
				s.spawnEndSpikeCrystalEntities()
			}
			_, _ = s.SpawnEnderDragon(0.5, float64(portalY)+24.0, 0.5)
		}
		mgr.mu.RLock()
		alive = mgr.fight.DragonAlive
		mgr.mu.RUnlock()
	}

	if respawning {
		s.StepEnderDragonRespawnSequence()
	}
	if alive {
		s.tickActiveEnderDragon(rng)
	}
	s.tickDragonFireballs()
	s.tickDragonBreathClouds()
}

func (s *Server) tickActiveEnderDragon(rng *rand.Rand) {
	mgr := s.dragonManager()
	mgr.mu.Lock()
	if !mgr.fight.DragonAlive || mgr.fight.DragonEntityID <= 0 {
		mgr.mu.Unlock()
		return
	}
	dragonID := mgr.fight.DragonEntityID
	ent := s.entities.Get(dragonID)
	if ent == nil {
		mgr.fight.DragonAlive = false
		mgr.mu.Unlock()
		s.RemoveEntityBossBar(dragonID)
		return
	}

	mgr.fight.TickCounter++
	mgr.fight.PhaseTicks++
	portalY := mgr.fight.PortalY
	if portalY <= 0 {
		portalY = EnderDragonDefaultPortalY
		mgr.fight.PortalY = portalY
	}

	// 1. Check nearest End Crystal within 32 blocks for beam link + healing (+1 HP every 10 ticks).
	var nearestID int32
	bestDistSq := EnderDragonCrystalRange * EnderDragonCrystalRange
	for id, cr := range mgr.crystals {
		if cr == nil || cr.Dimension != world.DimensionEnd {
			continue
		}
		dx := cr.X - ent.X
		dy := cr.Y - ent.Y
		dz := cr.Z - ent.Z
		dSq := dx*dx + dy*dy + dz*dz
		if dSq <= bestDistSq {
			bestDistSq = dSq
			nearestID = id
		}
	}

	prevCrystalID := mgr.fight.NearestCrystalID
	mgr.fight.NearestCrystalID = nearestID
	var beamUpdates []EndCrystalState

	if prevCrystalID != nearestID {
		if prevCr, ok := mgr.crystals[prevCrystalID]; ok && prevCr != nil && prevCr.HasBeamTarget {
			prevCr.HasBeamTarget = false
			beamUpdates = append(beamUpdates, *prevCr)
		}
	}
	if nearestID > 0 {
		if curCr, ok := mgr.crystals[nearestID]; ok && curCr != nil {
			bx, by, bz := int(math.Floor(ent.X)), int(math.Floor(ent.Y))+2, int(math.Floor(ent.Z))
			if !curCr.HasBeamTarget || curCr.BeamX != bx || curCr.BeamY != by || curCr.BeamZ != bz {
				curCr.HasBeamTarget = true
				curCr.BeamX = bx
				curCr.BeamY = by
				curCr.BeamZ = bz
				beamUpdates = append(beamUpdates, *curCr)
			}
			if mgr.fight.TickCounter%EnderDragonCrystalHealInterval == 0 &&
				mgr.fight.Health > 0 && mgr.fight.Health < mgr.fight.MaxHealth {
				mgr.fight.Health += EnderDragonCrystalHealAmount
				if mgr.fight.Health > mgr.fight.MaxHealth {
					mgr.fight.Health = mgr.fight.MaxHealth
				}
			}
		}
	}

	// 2. Step the Ender Dragon's phase state machine.
	curX, curY, curZ := ent.X, ent.Y, ent.Z
	nextX, nextY, nextZ := curX, curY, curZ
	nextYaw := ent.Yaw
	prevPhase := mgr.fight.Phase
	var shootFireball bool
	var fbTargetX, fbTargetY, fbTargetZ float64
	var spawnBreathCloud bool
	var finishDeath bool

	targetPlayer := s.findNearestWitherTarget(world.DimensionEnd, curX, curY, curZ, 128.0)

	switch mgr.fight.Phase {
	case DragonPhaseHoldingPattern:
		stepAngle := 0.035
		if mgr.fight.OrbitClockwise {
			mgr.fight.OrbitAngle -= stepAngle
		} else {
			mgr.fight.OrbitAngle += stepAngle
		}
		goalX := math.Cos(mgr.fight.OrbitAngle) * EnderDragonOrbitRadius
		goalZ := math.Sin(mgr.fight.OrbitAngle) * EnderDragonOrbitRadius
		goalY := float64(portalY) + 18.0 + 4.0*math.Sin(mgr.fight.OrbitAngle*2.0)
		nextX, nextY, nextZ, nextYaw = stepFlightToward(curX, curY, curZ, goalX, goalY, goalZ, EnderDragonFlySpeed)

		if mgr.fight.PhaseTicks >= 100 {
			if targetPlayer != nil && mgr.fight.PhaseTicks%120 == 0 {
				tSnap := targetPlayer.Snapshot()
				mgr.fight.TargetX, mgr.fight.TargetY, mgr.fight.TargetZ = tSnap.X, tSnap.Y, tSnap.Z
				mgr.fight.Phase = DragonPhaseStrafePlayer
				mgr.fight.PhaseTicks = 0
			} else if mgr.fight.PhaseTicks >= 200 {
				mgr.fight.Phase = DragonPhaseLandingApproach
				mgr.fight.PhaseTicks = 0
			}
		}

	case DragonPhaseStrafePlayer:
		if targetPlayer != nil {
			tSnap := targetPlayer.Snapshot()
			mgr.fight.TargetX, mgr.fight.TargetY, mgr.fight.TargetZ = tSnap.X, tSnap.Y, tSnap.Z
		}
		nextX, nextY, nextZ, nextYaw = stepFlightToward(curX, curY, curZ, mgr.fight.TargetX, mgr.fight.TargetY+6.0, mgr.fight.TargetZ, EnderDragonFlySpeed)
		dist := math.Hypot(mgr.fight.TargetX-nextX, mgr.fight.TargetZ-nextZ)
		if (dist <= 24.0 && mgr.fight.PhaseTicks >= 20) || mgr.fight.PhaseTicks >= 60 {
			shootFireball = true
			fbTargetX, fbTargetY, fbTargetZ = mgr.fight.TargetX, mgr.fight.TargetY, mgr.fight.TargetZ
			mgr.fight.Phase = DragonPhaseHoldingPattern
			mgr.fight.PhaseTicks = 0
		}

	case DragonPhaseLandingApproach:
		goalX, goalY, goalZ := 0.5, float64(portalY)+10.0, 0.5
		nextX, nextY, nextZ, nextYaw = stepFlightToward(curX, curY, curZ, goalX, goalY, goalZ, EnderDragonFlySpeed)
		if math.Hypot(goalX-nextX, goalZ-nextZ) <= 4.0 || mgr.fight.PhaseTicks >= 80 {
			mgr.fight.Phase = DragonPhaseLanding
			mgr.fight.PhaseTicks = 0
		}

	case DragonPhaseLanding:
		perchX, perchY, perchZ := 0.5, float64(portalY)+4.0, 0.5
		nextX, nextY, nextZ, nextYaw = stepFlightToward(curX, curY, curZ, perchX, perchY, perchZ, EnderDragonFlySpeed*0.75)
		if math.Sqrt((perchX-nextX)*(perchX-nextX)+(perchY-nextY)*(perchY-nextY)+(perchZ-nextZ)*(perchZ-nextZ)) <= 1.2 || mgr.fight.PhaseTicks >= 60 {
			nextX, nextY, nextZ = perchX, perchY, perchZ
			mgr.fight.Phase = DragonPhaseSittingScanning
			mgr.fight.PhaseTicks = 0
			mgr.fight.SittingDamageTaken = 0
		}

	case DragonPhaseSittingScanning:
		nextX, nextY, nextZ = 0.5, float64(portalY)+4.0, 0.5
		if targetPlayer != nil {
			tSnap := targetPlayer.Snapshot()
			nextYaw = yawToward(tSnap.X-nextX, tSnap.Z-nextZ)
		}
		if mgr.fight.PhaseTicks >= 30 {
			mgr.fight.Phase = DragonPhaseSittingFlaming
			mgr.fight.PhaseTicks = 0
		}

	case DragonPhaseSittingFlaming:
		nextX, nextY, nextZ = 0.5, float64(portalY)+4.0, 0.5
		if mgr.fight.PhaseTicks == 10 {
			spawnBreathCloud = true
		}
		if mgr.fight.PhaseTicks >= EnderDragonSittingTicks {
			mgr.fight.Phase = DragonPhaseTakeoff
			mgr.fight.PhaseTicks = 0
		}

	case DragonPhaseSittingAttacking:
		nextX, nextY, nextZ = 0.5, float64(portalY)+4.0, 0.5
		if mgr.fight.PhaseTicks >= 20 {
			mgr.fight.Phase = DragonPhaseSittingFlaming
			mgr.fight.PhaseTicks = 0
		}

	case DragonPhaseChargingPlayer:
		if targetPlayer != nil && mgr.fight.PhaseTicks == 1 {
			tSnap := targetPlayer.Snapshot()
			mgr.fight.TargetX, mgr.fight.TargetY, mgr.fight.TargetZ = tSnap.X, tSnap.Y, tSnap.Z
		}
		nextX, nextY, nextZ, nextYaw = stepFlightToward(curX, curY, curZ, mgr.fight.TargetX, mgr.fight.TargetY, mgr.fight.TargetZ, EnderDragonChargeSpeed)
		if math.Hypot(mgr.fight.TargetX-nextX, mgr.fight.TargetZ-nextZ) <= 2.0 || mgr.fight.PhaseTicks >= 60 {
			mgr.fight.Phase = DragonPhaseHoldingPattern
			mgr.fight.PhaseTicks = 0
		}

	case DragonPhaseTakeoff:
		goalX, goalY, goalZ := 0.5, float64(portalY)+18.0, 0.5
		nextX, nextY, nextZ, nextYaw = stepFlightToward(curX, curY, curZ, goalX, goalY, goalZ, EnderDragonFlySpeed)
		if nextY >= goalY-1.0 || mgr.fight.PhaseTicks >= 40 {
			if targetPlayer != nil && rng != nil && rng.Float32() < 0.4 {
				tSnap := targetPlayer.Snapshot()
				mgr.fight.TargetX, mgr.fight.TargetY, mgr.fight.TargetZ = tSnap.X, tSnap.Y, tSnap.Z
				mgr.fight.Phase = DragonPhaseChargingPlayer
			} else {
				mgr.fight.Phase = DragonPhaseHoldingPattern
			}
			mgr.fight.PhaseTicks = 0
		}

	case DragonPhaseDying:
		perchX, perchY, perchZ := 0.5, float64(portalY)+4.0, 0.5
		nextX, nextY, nextZ, nextYaw = stepFlightToward(curX, curY, curZ, perchX, perchY, perchZ, EnderDragonFlySpeed)
		mgr.fight.DeathTicks++
		if mgr.fight.DeathTicks >= EnderDragonDyingDurationTicks {
			finishDeath = true
		}

	case DragonPhaseHovering:
		// Remain stationary while hovering.
	}

	hp := mgr.fight.Health
	maxHP := mgr.fight.MaxHealth
	curPhase := mgr.fight.Phase
	barUUID := mgr.fight.BossBarUUID
	tickCount := mgr.fight.TickCounter
	mgr.mu.Unlock()

	if finishDeath {
		s.completeEnderDragonDeath(nil)
		return
	}

	s.entities.Update(dragonID, func(e *world.Entity) {
		e.X = nextX
		e.Y = nextY
		e.Z = nextZ
		e.Yaw = nextYaw
		e.HeadYaw = nextYaw
	})
	s.SetMobHealth(dragonID, hp)
	s.UpdateRuntimeBossBarHealth(barUUID, hp, maxHP)
	s.SyncRuntimeBossBarPlayersInRange(barUUID, world.DimensionEnd, 0, 128, 0, EnderDragonBossBarRange)
	s.DestroyDragonCollidingBlocks(nextX, nextY, nextZ)

	for _, bu := range beamUpdates {
		cx := int32(int64(math.Floor(bu.X)) >> 4)
		cz := int32(int64(math.Floor(bu.Z)) >> 4)
		s.BroadcastDimensionChunk(world.DimensionEnd, cx, cz, PlaySetEntityDataCB,
			EncodeEndCrystalEntityDataPacket(bu.EntityID, bu.HasBeamTarget, bu.BeamX, bu.BeamY, bu.BeamZ, bu.ShowsBottom))
	}

	if curPhase != prevPhase || tickCount%10 == 0 {
		cx := int32(int64(math.Floor(nextX)) >> 4)
		cz := int32(int64(math.Floor(nextZ)) >> 4)
		s.BroadcastDimensionChunk(world.DimensionEnd, cx, cz, PlaySetEntityDataCB,
			EncodeEnderDragonEntityDataPacket(dragonID, hp, curPhase))
	}

	if shootFireball {
		s.ShootDragonFireball(dragonID, nextX, nextY+1.0, nextZ, fbTargetX, fbTargetY+0.5, fbTargetZ)
	}
	if spawnBreathCloud {
		s.SpawnDragonBreathCloud(world.DimensionEnd, 0.5, float64(portalY)+1.0, 2.5, dragonID)
	}

	// Melee / wing collision knockback when a survival player is within 3.0 blocks of the dragon.
	if tickCount%10 == 0 && !curPhase.IsSitting() && curPhase != DragonPhaseDying {
		for _, sess := range s.onlinePlayersSnapshot() {
			if sess == nil || sess.IsDead() {
				continue
			}
			pSnap := sess.Snapshot()
			if world.NormalizeDimension(pSnap.Dimension) != world.DimensionEnd ||
				pSnap.GameMode == GameModeCreative || pSnap.GameMode == GameModeSpectator || pSnap.Health <= 0 {
				continue
			}
			dx := pSnap.X - nextX
			dy := pSnap.Y - nextY
			dz := pSnap.Z - nextZ
			if dx*dx+dy*dy+dz*dz <= 9.0 {
				s.AttackPlayerFromMob(dragonID, MobTypeEnderDragon, nextX, nextZ, sess, EnderDragonMeleeDamage)
			}
		}
	}
}

func stepFlightToward(curX, curY, curZ, goalX, goalY, goalZ, speed float64) (nextX, nextY, nextZ float64, yaw float32) {
	dx := goalX - curX
	dy := goalY - curY
	dz := goalZ - curZ
	dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
	yaw = yawToward(dx, dz)
	if dist <= speed || dist < 1e-4 {
		return goalX, goalY, goalZ, yaw
	}
	scale := speed / dist
	return curX + dx*scale, curY + dy*scale, curZ + dz*scale, yaw
}

func (s *Server) tickDragonFireballs() {
	mgr := s.dragonManager()
	mgr.mu.RLock()
	ids := make([]int32, 0, len(mgr.fireballs))
	for id := range mgr.fireballs {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	for _, id := range ids {
		mgr.mu.Lock()
		fb, ok := mgr.fireballs[id]
		if !ok || fb == nil {
			mgr.mu.Unlock()
			continue
		}
		fb.AgeTicks++
		fb.X += fb.VX
		fb.Y += fb.VY
		fb.Z += fb.VZ
		snap := *fb
		mgr.mu.Unlock()

		if snap.AgeTicks > 200 {
			s.removeDragonFireball(id, snap.Dimension, snap.X, snap.Z)
			continue
		}
		s.entities.Update(id, func(e *world.Entity) {
			e.X = snap.X
			e.Y = snap.Y
			e.Z = snap.Z
		})

		impacted := false
		for _, sess := range s.onlinePlayersSnapshot() {
			if sess == nil || sess.IsDead() {
				continue
			}
			pSnap := sess.Snapshot()
			if world.NormalizeDimension(pSnap.Dimension) != snap.Dimension || pSnap.GameMode == GameModeSpectator {
				continue
			}
			dx := pSnap.X - snap.X
			dy := (pSnap.Y + 0.9) - snap.Y
			dz := pSnap.Z - snap.Z
			if dx*dx+dy*dy+dz*dz <= 2.25 {
				impacted = true
				break
			}
		}
		if !impacted {
			if cache := s.DimensionChunks(snap.Dimension); cache != nil {
				bx, by, bz := int(math.Floor(snap.X)), int(math.Floor(snap.Y)), int(math.Floor(snap.Z))
				if by >= world.MinY && by < world.MinY+world.WorldHeight {
					if blk := cache.GetBlock(bx, by, bz); !isPassableBlock(blk) {
						_, _ = s.OnProjectileBlockImpact(snap.Dimension, bx, by, bz, snap.X-snap.VX, snap.Y-snap.VY, snap.Z-snap.VZ, snap.X, snap.Y, snap.Z, id, EntityTypeDragonFireball)
						impacted = true
					}
				}
			}
		}
		if impacted {
			s.removeDragonFireball(id, snap.Dimension, snap.X, snap.Z)
			s.SpawnDragonBreathCloud(snap.Dimension, snap.X, snap.Y, snap.Z, snap.OwnerEntityID)
		}
	}
}

func (s *Server) removeDragonFireball(id int32, dim string, x, z float64) {
	mgr := s.dragonManager()
	mgr.mu.Lock()
	delete(mgr.fireballs, id)
	mgr.mu.Unlock()
	if s.entities != nil {
		s.entities.Remove(id)
	}
	cx := int32(int64(math.Floor(x)) >> 4)
	cz := int32(int64(math.Floor(z)) >> 4)
	s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlayRemoveEntities, encodeRemoveEntitiesPacket(nil, []int32{id}))
}

func (s *Server) tickDragonBreathClouds() {
	mgr := s.dragonManager()
	mgr.mu.RLock()
	ids := make([]int32, 0, len(mgr.clouds))
	for id := range mgr.clouds {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()

	for _, id := range ids {
		mgr.mu.Lock()
		cl, ok := mgr.clouds[id]
		if !ok || cl == nil {
			mgr.mu.Unlock()
			continue
		}
		cl.RemainingTicks--
		snap := *cl
		if cl.RemainingTicks <= 0 {
			delete(mgr.clouds, id)
		}
		mgr.mu.Unlock()

		if snap.RemainingTicks <= 0 {
			if s.entities != nil {
				s.entities.Remove(id)
			}
			cx := int32(int64(math.Floor(snap.X)) >> 4)
			cz := int32(int64(math.Floor(snap.Z)) >> 4)
			s.BroadcastDimensionChunk(snap.Dimension, cx, cz, protocol.PlayRemoveEntities, encodeRemoveEntitiesPacket(nil, []int32{id}))
			continue
		}

		// Apply Dragon's Breath magic damage every 10 ticks to players standing inside the cloud.
		if snap.RemainingTicks%10 == 0 {
			rSq := snap.Radius * snap.Radius
			for _, sess := range s.onlinePlayersSnapshot() {
				if sess == nil || sess.IsDead() {
					continue
				}
				pSnap := sess.Snapshot()
				if world.NormalizeDimension(pSnap.Dimension) != snap.Dimension ||
					pSnap.GameMode == GameModeCreative || pSnap.GameMode == GameModeSpectator || pSnap.Health <= 0 {
					continue
				}
				dx := pSnap.X - snap.X
				dy := pSnap.Y - snap.Y
				dz := pSnap.Z - snap.Z
				if dx*dx+dz*dz <= rSq && math.Abs(dy) <= 2.0 {
					scaled := ScaleDamageByDifficulty(EnderDragonBreathDamage, s.Difficulty())
					s.DamagePlayerWithEffects(sess, scaled, "dragon_breath")
					if sess.IsDead() {
						s.TriggerKilledByEntity(sess, MobTypeEnderDragon)
						s.BroadcastDeathMessage(sess, "dragon_breath", MobTypeEnderDragon)
					}
				}
			}
		}
	}
}
