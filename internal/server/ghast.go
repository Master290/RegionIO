package server

import (
	"errors"
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// ============================================================================
// 2. GHAST (FIREBALL AIM/EXPLODE, DEFLECTION, CRY SOUNDS, CHARGING FACE)
// ============================================================================

// GhastState tracks floating waypoints, `DATA_IS_CHARGING`, cry/warn/shoot
// timers, and target player for a `minecraft:ghast`.
type GhastState struct {
	EntityID       int32
	Dimension      string
	Charging       bool
	ChargeTicks    int
	ExplosionPower int
	HasWanted      bool
	WaypointX      float64
	WaypointY      float64
	WaypointZ      float64
	VX, VY, VZ     float64
	MoveCooldown   int
	CryCount       int
	TargetPlayer   *PlayerSession
	TickCounter    int
}

// FireballProjectileState tracks an active `minecraft:fireball` (Ghast large
// fireball) or `minecraft:small_fireball` (Blaze fireball) entity in flight.
type FireballProjectileState struct {
	EntityID       int32
	TypeName       string
	Dimension      string
	ShooterID      int32
	ShooterType    string
	VX, VY, VZ     float64
	ExplosionPower int
	Deflected      bool
	DeflectedBy    *PlayerSession
	AgeTicks       int
}

// IsFireballEntityType reports whether typeName is `minecraft:fireball` or `minecraft:small_fireball`.
func IsFireballEntityType(typeName string) bool {
	norm := canonicalResourceName(typeName)
	return norm == EntityTypeFireball || norm == EntityTypeSmallFireball
}

// ActiveFireballs returns snapshots of all currently active `minecraft:fireball`
// and `minecraft:small_fireball` projectiles.
func (s *Server) ActiveFireballs() []FireballProjectileState {
	if s == nil {
		return nil
	}
	mgr := s.netherHostileManager()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	out := make([]FireballProjectileState, 0, len(mgr.fireballs))
	for _, fb := range mgr.fireballs {
		if fb != nil {
			out = append(out, *fb)
		}
	}
	return out
}

// EncodeGhastEntityDataPacket encodes a ClientboundSetEntityDataPacket (0x63)
// updating Ghast.DATA_IS_CHARGING (index 16, BOOLEAN).
func EncodeGhastEntityDataPacket(entityID int32, charging bool) []byte {
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.Byte(EntityDataGhastChargingID)
	w.VarInt(EntityDataSerializerBool)
	w.Bool(charging)
	w.Byte(0xFF)
	return w.Bytes()
}

// DecodeGhastEntityDataPacket decodes a ClientboundSetEntityDataPacket (0x63)
// produced by EncodeGhastEntityDataPacket.
func DecodeGhastEntityDataPacket(data []byte) (entityID int32, charging bool, err error) {
	r := protocol.NewReader(data)
	entityID, err = r.VarInt()
	if err != nil {
		return 0, false, err
	}
	idx, err := r.ReadByte()
	if err != nil || idx != EntityDataGhastChargingID {
		return 0, false, errors.New("ghast: unexpected entity data index")
	}
	ser, err := r.VarInt()
	if err != nil || ser != EntityDataSerializerBool {
		return 0, false, errors.New("ghast: unexpected entity data serializer")
	}
	charging, err = r.Bool()
	if err != nil {
		return 0, false, err
	}
	term, err := r.ReadByte()
	if err != nil || term != 0xFF {
		return 0, false, errors.New("ghast: missing 0xFF terminator")
	}
	return entityID, charging, nil
}

// SpawnGhast spawns a `minecraft:ghast` at (x, y, z) in dimension, initializes
// its 10 HP health and floating/charging state, and broadcasts PlayAddEntity.
func (s *Server) SpawnGhast(dimension string, x, y, z float64) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeID := ResolveEntityTypeID(MobTypeGhast)
	if typeID < 0 {
		typeID = EntityTypeGhastID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  MobTypeGhast,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		OnGround:  false,
	})

	tr := s.entityTracker()
	tr.mu.Lock()
	mem := tr.mobStateFor(id, tr.aiTickID)
	mem.healthInit = true
	mem.health = DefaultGhastMaxHealth
	mem.lastHealth = DefaultGhastMaxHealth
	tr.mu.Unlock()

	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	mgr.ghasts[id] = &GhastState{
		EntityID:       id,
		Dimension:      normDim,
		ExplosionPower: GhastDefaultExplosionPower,
		WaypointX:      x,
		WaypointY:      y,
		WaypointZ:      z,
	}
	mgr.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySetEntityDataCB, EncodeGhastEntityDataPacket(id, false))
	}
	return id, nil
}

// GetGhastState returns a snapshot of the GhastState for entityID.
func (s *Server) GetGhastState(entityID int32) (GhastState, bool) {
	if s == nil {
		return GhastState{}, false
	}
	mgr := s.netherHostileManager()
	mgr.mu.RLock()
	st, ok := mgr.ghasts[entityID]
	var out GhastState
	if ok && st != nil {
		out = *st
	}
	mgr.mu.RUnlock()
	return out, ok && st != nil
}

// SetGhastCharging sets whether the Ghast with entityID is in its pre-shot
// charging state (`DATA_IS_CHARGING`, index 16) and broadcasts entity data.
func (s *Server) SetGhastCharging(entityID int32, charging bool) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || canonicalResourceName(ent.TypeName) != MobTypeGhast {
		return false
	}
	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	st, ok := mgr.ghasts[entityID]
	if !ok || st == nil {
		mgr.mu.Unlock()
		return false
	}
	changed := st.Charging != charging
	st.Charging = charging
	mgr.mu.Unlock()

	if changed {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, PlaySetEntityDataCB,
			EncodeGhastEntityDataPacket(entityID, charging))
	}
	return true
}

// SpawnGhastFireball spawns a `minecraft:fireball` (large fireball, ID 52)
// launched by a Ghast at (x, y, z) along direction (dirX, dirY, dirZ).
func (s *Server) SpawnGhastFireball(dimension string, ghastID int32, x, y, z, dirX, dirY, dirZ float64, explosionPower int) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	if explosionPower <= 0 {
		explosionPower = GhastDefaultExplosionPower
	}
	normDim := world.NormalizeDimension(dimension)
	mag := math.Sqrt(dirX*dirX + dirY*dirY + dirZ*dirZ)
	if mag < 1e-6 {
		dirX, dirY, dirZ = 0, 0, 1
		mag = 1.0
	}
	vx := (dirX / mag) * GhastFireballSpeed
	vy := (dirY / mag) * GhastFireballSpeed
	vz := (dirZ / mag) * GhastFireballSpeed

	typeID := ResolveEntityTypeID(EntityTypeFireball)
	if typeID < 0 {
		typeID = EntityTypeFireballID
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  EntityTypeFireball,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		Yaw:       yawToward(vx, vz),
		VelocityX: clampVelocityShort(vx),
		VelocityY: clampVelocityShort(vy),
		VelocityZ: clampVelocityShort(vz),
		OnGround:  false,
	})

	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	mgr.fireballs[id] = &FireballProjectileState{
		EntityID:       id,
		TypeName:       EntityTypeFireball,
		Dimension:      normDim,
		ShooterID:      ghastID,
		ShooterType:    MobTypeGhast,
		VX:             vx,
		VY:             vy,
		VZ:             vz,
		ExplosionPower: explosionPower,
	}
	mgr.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundGhastShoot, SoundSourceHostile, x, y, z, 10.0, 1.0, 0))
	}
	return id, nil
}

// GetFireballProjectileState returns a snapshot of the FireballProjectileState
// for a `minecraft:fireball` or `minecraft:small_fireball` entity.
func (s *Server) GetFireballProjectileState(entityID int32) (FireballProjectileState, bool) {
	if s == nil {
		return FireballProjectileState{}, false
	}
	mgr := s.netherHostileManager()
	mgr.mu.RLock()
	st, ok := mgr.fireballs[entityID]
	var out FireballProjectileState
	if ok && st != nil {
		out = *st
	}
	mgr.mu.RUnlock()
	return out, ok && st != nil
}

// DeflectGhastFireball deflects an active `minecraft:fireball` along player's
// look direction when the player attacks or hits it with a projectile, marking
// `Deflected = true` and `DeflectedBy = player` (enabling the `"Return to Sender"`
// `minecraft:nether/return_to_sender` advancement if it kills a Ghast!).
func (s *Server) DeflectGhastFireball(fireballID int32, player *PlayerSession) bool {
	if s == nil || s.entities == nil || player == nil || player.IsDead() {
		return false
	}
	ent := s.entities.Get(fireballID)
	if ent == nil || canonicalResourceName(ent.TypeName) != EntityTypeFireball {
		return false
	}
	pSnap := player.Snapshot()
	lx, ly, lz := ElytraLookVector(pSnap.Yaw, pSnap.Pitch)
	vx := lx * (GhastFireballSpeed * 1.25)
	vy := ly * (GhastFireballSpeed * 1.25)
	vz := lz * (GhastFireballSpeed * 1.25)

	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	st, ok := mgr.fireballs[fireballID]
	if !ok || st == nil {
		st = &FireballProjectileState{
			EntityID:       fireballID,
			TypeName:       EntityTypeFireball,
			Dimension:      ent.EffectiveDimension(),
			ExplosionPower: GhastDefaultExplosionPower,
		}
		mgr.fireballs[fireballID] = st
	}
	st.VX = vx
	st.VY = vy
	st.VZ = vz
	st.Deflected = true
	st.DeflectedBy = player
	st.ShooterID = pSnap.EntityID
	st.ShooterType = "minecraft:player"
	mgr.mu.Unlock()

	yaw := yawToward(vx, vz)
	s.entities.Update(fireballID, func(e *world.Entity) {
		e.Yaw = yaw
		e.VelocityX = clampVelocityShort(vx)
		e.VelocityY = clampVelocityShort(vy)
		e.VelocityZ = clampVelocityShort(vz)
	})
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlaySetEntityMotion,
		EncodeSetEntityMotionPacket(fireballID, vx, vy, vz))
	return true
}

// OnGhastKilled cleans up state when a Ghast dies.
func (s *Server) OnGhastKilled(entityID int32) {
	if s == nil {
		return
	}
	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	delete(mgr.ghasts, entityID)
	mgr.mu.Unlock()
}

// RollGhastDeathLoot rolls vanilla 26.1.2 `minecraft:ghast` death loot:
//   - 0..1 `minecraft:ghast_tear` (+ 0..lootingLevel bonus)
//   - 0..2 `minecraft:gunpowder` (+ 0..lootingLevel bonus)
func RollGhastDeathLoot(rng *rand.Rand, lootingLevel int) []world.ItemStack {
	if lootingLevel < 0 {
		lootingLevel = 0
	}
	tears := int32(1)
	powder := int32(1)
	if rng != nil {
		tears = int32(rng.Intn(2))  // 0..1
		powder = int32(rng.Intn(3)) // 0..2
		if lootingLevel > 0 {
			tears += int32(rng.Intn(lootingLevel + 1))
			powder += int32(rng.Intn(lootingLevel + 1))
		}
	} else if lootingLevel > 0 {
		tears += int32(lootingLevel)
		powder += int32(lootingLevel)
	}
	var out []world.ItemStack
	if tears > 0 {
		if s1 := world.NewNamedItemStack("minecraft:ghast_tear", tears); !s1.IsEmpty() {
			out = append(out, s1)
		}
	}
	if powder > 0 {
		if s2 := world.NewNamedItemStack("minecraft:gunpowder", powder); !s2.IsEmpty() {
			out = append(out, s2)
		}
	}
	return out
}

func (s *Server) tickSingleGhast(entityID int32, rng *rand.Rand) {
	ent := s.entities.Get(entityID)
	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	st, ok := mgr.ghasts[entityID]
	if !ok || st == nil || ent == nil {
		delete(mgr.ghasts, entityID)
		mgr.mu.Unlock()
		return
	}
	st.TickCounter++
	snap := *st
	mgr.mu.Unlock()

	dim := ent.EffectiveDimension()
	cache := s.DimensionChunks(dim)

	// 1. Periodic ambient crying sound (`minecraft:entity.ghast.ambient`).
	if snap.TickCounter%80 == 0 {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket(SoundGhastAmbient, SoundSourceHostile, ent.X, ent.Y, ent.Z, 5.0, 1.0, 0))
		mgr.mu.Lock()
		if cur, ok := mgr.ghasts[entityID]; ok && cur != nil {
			cur.CryCount++
		}
		mgr.mu.Unlock()
	}

	// 2. Free flight (`RandomFloatAroundGoal` ±16 blocks + `GhastMoveControl` 4x4x4 AABB sweep every `2..6` ticks):
	hasWanted := snap.HasWanted
	wx, wy, wz := snap.WaypointX, snap.WaypointY, snap.WaypointZ
	if hasWanted {
		ddx, ddy, ddz := wx-ent.X, wy-ent.Y, wz-ent.Z
		dSq := ddx*ddx + ddy*ddy + ddz*ddz
		if dSq < GhastRandomFloatMinDistSq2612 || dSq > GhastRandomFloatMaxDistSq2612 {
			hasWanted = false
		}
	}
	if !hasWanted {
		if rng != nil {
			wx = ent.X + float64((rng.Float32()*2.0-1.0)*float32(GhastRandomFloatRadius2612))
			wy = ent.Y + float64((rng.Float32()*2.0-1.0)*float32(GhastRandomFloatRadius2612))
			wz = ent.Z + float64((rng.Float32()*2.0-1.0)*float32(GhastRandomFloatRadius2612))
		} else {
			wx, wy, wz = ent.X+4.0, ent.Y+1.0, ent.Z
		}
		minFlightY := float64(world.FlatSurfaceY + 2)
		if wy < minFlightY {
			wy = ent.Y + math.Abs(ent.Y-wy)
		}
		hasWanted = true
	}

	moveCD := snap.MoveCooldown
	vx, vy, vz := snap.VX, snap.VY, snap.VZ
	if hasWanted {
		moveCD--
		if moveCD <= 0 {
			stepAdd := 3
			if rng != nil {
				stepAdd = GhastCourseCooldownMinTicks2612 + rng.Intn(GhastCourseCooldownMaxTicks2612-GhastCourseCooldownMinTicks2612+1)
			}
			moveCD += stepAdd
			ddx, ddy, ddz := wx-ent.X, wy-ent.Y, wz-ent.Z
			dist := math.Sqrt(ddx*ddx + ddy*ddy + ddz*ddz)
			if dist > 1e-6 && CanGhastBoxReach2612(cache, ent.X, ent.Y, ent.Z, wx, wy, wz) {
				vx += (ddx / dist) * GhastMoveImpulsePerStep2612
				vy += (ddy / dist) * GhastMoveImpulsePerStep2612
				vz += (ddz / dist) * GhastMoveImpulsePerStep2612
			} else {
				hasWanted = false
			}
		}
	}

	nx, ny, nz := ent.X+vx, ent.Y+vy, ent.Z+vz
	if !CanGhastBoxReach2612(cache, ent.X, ent.Y, ent.Z, nx, ny, nz) {
		nx, ny, nz = ent.X, ent.Y, ent.Z
		vx, vy, vz = 0, 0, 0
		hasWanted = false
	}
	nextVX := vx * GhastFlyingAirInertia2612
	nextVY := vy * GhastFlyingAirInertia2612
	nextVZ := vz * GhastFlyingAirInertia2612

	// 3. Acquire nearest survival/adventure target player within FOLLOW_RANGE (100 blocks, |dy| <= 4.0 on initial acquisition).
	target := snap.TargetPlayer
	if target != nil {
		if target.IsDead() || world.NormalizeDimension(target.Dimension()) != dim {
			target = nil
		} else {
			ts := target.Snapshot()
			dxT, dyT, dzT := ts.X-nx, ts.Y-ny, ts.Z-nz
			if ts.GameMode == GameModeCreative || ts.GameMode == GameModeSpectator ||
				dxT*dxT+dyT*dyT+dzT*dzT > GhastFollowRange2612*GhastFollowRange2612 {
				target = nil
			}
		}
	}
	if target == nil {
		bestSq := GhastFollowRange2612 * GhastFollowRange2612
		for _, p := range s.onlinePlayersSnapshot() {
			if p == nil || p.IsDead() {
				continue
			}
			ps := p.Snapshot()
			if world.NormalizeDimension(ps.Dimension) != dim || ps.GameMode == GameModeCreative || ps.GameMode == GameModeSpectator {
				continue
			}
			if math.Abs(ps.Y-ny) > 4.0 {
				continue
			}
			dxT, dyT, dzT := ps.X-nx, ps.Y-ny, ps.Z-nz
			dSq := dxT*dxT + dyT*dyT + dzT*dzT
			if dSq <= bestSq {
				bestSq = dSq
				target = p
			}
		}
	}

	// 4. `GhastLookGoal` (`Ghast.faceMovementDirection`):
	yaw := ent.Yaw
	if target != nil && !target.IsDead() {
		ts := target.Snapshot()
		dxT, dyT, dzT := ts.X-nx, ts.Y-ny, ts.Z-nz
		if dxT*dxT+dyT*dyT+dzT*dzT < GhastShootMaxDistSqr2612 && math.Hypot(dxT, dzT) > 1e-5 {
			yaw = yawToward(dxT, dzT)
		}
	} else if math.Hypot(vx, vz) > 1e-5 {
		yaw = yawToward(vx, vz)
	}

	s.entities.Update(entityID, func(e *world.Entity) {
		e.X = nx
		e.Y = ny
		e.Z = nz
		e.Yaw = yaw
		e.HeadYaw = yaw
		e.VelocityX = clampVelocityShort(vx)
		e.VelocityY = clampVelocityShort(vy)
		e.VelocityZ = clampVelocityShort(vz)
		e.OnGround = false
	})

	mgr.mu.Lock()
	if cur, ok := mgr.ghasts[entityID]; ok && cur != nil {
		cur.HasWanted = hasWanted
		cur.WaypointX = wx
		cur.WaypointY = wy
		cur.WaypointZ = wz
		cur.VX = nextVX
		cur.VY = nextVY
		cur.VZ = nextVZ
		cur.MoveCooldown = moveCD
		cur.TargetPlayer = target
	}
	mgr.mu.Unlock()

	// 5. `GhastShootFireballGoal` (`chargeTime` starts at 0, warn at 10, `DATA_IS_CHARGING = (chargeTime > 10)`, shoot at 20 -> reset -40):
	if target != nil && !target.IsDead() {
		tSnap := target.Snapshot()
		dx := tSnap.X - nx
		dy := tSnap.Y - ny
		dz := tSnap.Z - nz
		distSq := dx*dx + dy*dy + dz*dz
		hasLOS := distSq < GhastShootMaxDistSqr2612 &&
			hasColliderLineOfSight2612(cache, nx, ny+GhastEyeHeight2612, nz, tSnap.X, tSnap.Y+1.62, tSnap.Z)

		charge := snap.ChargeTicks
		if hasLOS {
			charge++
			cp := world.ChunkPos{X: int32(int64(math.Floor(nx)) >> 4), Z: int32(int64(math.Floor(nz)) >> 4)}
			if charge == GhastChargeWarnTicks {
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
					EncodeSoundPacket(SoundGhastWarn, SoundSourceHostile, nx, ny, nz, 10.0, 1.0, 0))
				mgr.mu.Lock()
				if cur, ok := mgr.ghasts[entityID]; ok && cur != nil {
					cur.CryCount++
				}
				mgr.mu.Unlock()
			}
			if charge == GhastChargeFireTicks {
				spawnX, spawnY, spawnZ, dirX, dirY, dirZ := ComputeGhastFireballSpawnAndAim2612(
					nx, ny, nz, yaw, 0, tSnap.X, tSnap.Y, tSnap.Z, 1.8,
				)
				_, _ = s.SpawnGhastFireball(dim, entityID, spawnX, spawnY, spawnZ, dirX, dirY, dirZ, snap.ExplosionPower)
				charge = GhastPostShotCooldownTicks // -40
			}
		} else if charge > 0 {
			charge--
		}
		mgr.mu.Lock()
		if cur, ok := mgr.ghasts[entityID]; ok && cur != nil {
			cur.ChargeTicks = charge
		}
		mgr.mu.Unlock()
		s.SetGhastCharging(entityID, charge > GhastChargeWarnTicks)
		return
	}

	// No target (`GhastShootFireballGoal.stop()`):
	mgr.mu.Lock()
	if cur, ok := mgr.ghasts[entityID]; ok && cur != nil {
		cur.ChargeTicks = 0
	}
	mgr.mu.Unlock()
	if snap.Charging {
		s.SetGhastCharging(entityID, false)
	}
}

func (s *Server) tickSingleFireballProjectile(entityID int32, rng *rand.Rand) {
	ent := s.entities.Get(entityID)
	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	st, ok := mgr.fireballs[entityID]
	if !ok || st == nil || ent == nil {
		delete(mgr.fireballs, entityID)
		mgr.mu.Unlock()
		return
	}
	st.AgeTicks++
	snap := *st
	mgr.mu.Unlock()

	if snap.AgeTicks > 200 {
		s.despawnHostileEntityByID(entityID)
		mgr.mu.Lock()
		delete(mgr.fireballs, entityID)
		mgr.mu.Unlock()
		return
	}

	dim := ent.EffectiveDimension()
	nx := ent.X + snap.VX
	ny := ent.Y + snap.VY
	nz := ent.Z + snap.VZ

	// 1. Check collision against players.
	for _, p := range s.onlinePlayersSnapshot() {
		if p == nil || p.IsDead() {
			continue
		}
		pSnap := p.Snapshot()
		if world.NormalizeDimension(pSnap.Dimension) != dim || pSnap.GameMode == GameModeSpectator {
			continue
		}
		if math.Abs(pSnap.X-nx) <= 1.0 && ny >= pSnap.Y-0.3 && ny <= pSnap.Y+2.0 && math.Abs(pSnap.Z-nz) <= 1.0 {
			s.impactFireballAt(entityID, snap, dim, nx, ny, nz, p, nil)
			return
		}
	}

	// 2. Check collision against mobs (especially a deflected Ghast fireball hitting a Ghast!).
	allEnts := s.entities.AppendAll(nil)
	for i := range allEnts {
		other := &allEnts[i]
		if other.ID == entityID || other.EffectiveDimension() != dim || other.IsItem() || other.IsExperienceOrb() {
			continue
		}
		if !snap.Deflected && other.ID == snap.ShooterID {
			continue
		}
		halfW := 0.8
		height := 2.0
		if canonicalResourceName(other.TypeName) == MobTypeGhast {
			halfW = 2.2
			height = 4.0
		}
		if math.Abs(other.X-nx) <= halfW && ny >= other.Y-0.3 && ny <= other.Y+height && math.Abs(other.Z-nz) <= halfW {
			if canonicalResourceName(other.TypeName) == MobTypeEnderman && s.TryEndermanDodgeProjectile(other.ID, snap.TypeName, rng) {
				continue
			}
			live := s.entities.Get(other.ID)
			s.impactFireballAt(entityID, snap, dim, nx, ny, nz, nil, live)
			return
		}
	}

	// 3. Check collision against solid blocks.
	if cache := s.DimensionChunks(dim); cache != nil {
		bx, by, bz := int(math.Floor(nx)), int(math.Floor(ny)), int(math.Floor(nz))
		if by >= world.MinY && by < world.MinY+world.WorldHeight {
			blk := cache.GetBlock(bx, by, bz)
			if !isPassableBlock(blk) && blk != world.StateWater {
				s.impactFireballAt(entityID, snap, dim, nx, ny, nz, nil, nil)
				return
			}
		}
	}

	// 4. Advance fireball in flight.
	s.entities.Update(entityID, func(e *world.Entity) {
		e.X = nx
		e.Y = ny
		e.Z = nz
	})
}

func (s *Server) impactFireballAt(
	fireballID int32,
	fb FireballProjectileState,
	dim string,
	x, y, z float64,
	hitPlayer *PlayerSession,
	hitMob *world.Entity,
) {
	mgr := s.netherHostileManager()
	mgr.mu.Lock()
	delete(mgr.fireballs, fireballID)
	mgr.mu.Unlock()
	s.despawnHostileEntityByID(fireballID)

	if fb.TypeName == EntityTypeSmallFireball {
		if hitPlayer != nil && !hitPlayer.IsDead() {
			pSnap := hitPlayer.Snapshot()
			if pSnap.GameMode != GameModeCreative && pSnap.GameMode != GameModeSpectator {
				scaled := ScaleDamageByDifficulty(BlazeSmallFireballDamage, s.Difficulty())
				s.DamagePlayerWithArmor(hitPlayer, scaled, "fireball")
				s.SetPlayerFireTicks(hitPlayer, BlazeSmallFireballIgniteTicks)
			}
		} else if hitMob != nil {
			if !IsFireImmuneMob(hitMob.TypeName) {
				s.applyDamageToMob(hitMob, BlazeSmallFireballDamage, fb.DeflectedBy, 0.2, false, false)
				s.SetEntityFireTicks(hitMob.ID, BlazeSmallFireballIgniteTicks)
			}
		} else if s.MobGriefing() {
			if cache := s.DimensionChunks(dim); cache != nil {
				bx, by, bz := int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z))
				if cache.GetBlock(bx, by, bz) == world.StateAir {
					if fireSt, ok := cache.ResolveFireStateForPlacement(bx, by, bz, 0); ok {
						if placed, upd := cache.ApplyBlockWithUpdates(bx, by, bz, fireSt); placed {
							s.broadcastDimensionBlockChanges(dim, cache, upd.Changes, upd.LightChanged)
						}
					}
				}
			}
		}
		return
	}

	// Large Ghast fireball (`minecraft:fireball`):
	if hitPlayer != nil && !hitPlayer.IsDead() {
		pSnap := hitPlayer.Snapshot()
		if pSnap.GameMode != GameModeCreative && pSnap.GameMode != GameModeSpectator {
			scaled := ScaleDamageByDifficulty(GhastFireballDirectHitDamage, s.Difficulty())
			s.DamagePlayerWithArmor(hitPlayer, scaled, "fireball")
		}
	}
	if hitMob != nil {
		dmg := GhastFireballDirectHitDamage
		if fb.Deflected && canonicalResourceName(hitMob.TypeName) == MobTypeGhast {
			dmg = GhastDeflectedFireballDamage
		}
		killed := s.applyDamageToMob(hitMob, dmg, fb.DeflectedBy, 0.4, false, false)
		if killed && fb.Deflected && fb.DeflectedBy != nil && canonicalResourceName(hitMob.TypeName) == MobTypeGhast {
			s.GrantCriterion(fb.DeflectedBy, "minecraft:nether/return_to_sender", "killed_ghast")
		}
	}
	radius := float64(fb.ExplosionPower)
	if radius <= 0 {
		radius = GhastFireballExplosionRadius
	}
	s.ExplodeMob(dim, x, y, z, radius, s.MobGriefing(), s.MobGriefing() && s.CreeperBlockGriefing(), fb.ShooterID)
}
