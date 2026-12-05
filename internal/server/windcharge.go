package server

import (
	"errors"
	"math"
	"strings"
	"sync"
	"sync/atomic"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Wind Charge (minecraft:wind_charge & minecraft:breeze_wind_charge) constants,
// physics, knockback burst, block interactions, and sounds for Minecraft 26.1.2 (protocol 775).
const (
	WindChargeEntityType       = "minecraft:wind_charge"
	BreezeWindChargeEntityType = "minecraft:breeze_wind_charge"
	WindChargeItemID           = "minecraft:wind_charge"

	EntityTypeWindChargeID       = 143
	EntityTypeBreezeWindChargeID = 18

	// Flight speed and item cooldown.
	WindChargeFlightSpeed       float64 = 1.50
	BreezeWindChargeFlightSpeed float64 = 0.70 // Shoot.PROJECTILE_MOVEMENT_SCALE = 0.7F
	WindChargeItemCooldownTicks int64   = 10   // 0.5s cooldown between player throws
	WindChargeMaxLifetimeTicks  int     = 200  // 10.0s max flight duration
	WindChargeHitboxRadius      float64 = 0.65

	// Direct-hit damage and wind-burst knockback parameters (WindCharge.RADIUS = 1.2F, BreezeWindCharge.RADIUS = 3.0F).
	WindChargeDirectHitDamage     float32 = 1.0 // 0.5 heart on direct entity impact; 0 splash damage
	WindChargeBurstRadius         float64 = 1.2
	BreezeWindChargeBurstRadius   float64 = 3.0
	WindChargeHorizontalKnockback float64 = 1.20
	WindChargeVerticalKnockback   float64 = 0.65

	// Canonical Wind Charge sounds.
	SoundWindChargeThrow       = "minecraft:entity.wind_charge.throw"
	SoundWindChargeWindBurst   = "minecraft:entity.wind_charge.wind_burst"
	SoundBreezeWindChargeBurst = "minecraft:entity.breeze.wind_burst"
)

// WindChargeRedstoneHookFunc is invoked whenever a Wind Charge wind burst
// toggles or activates a block (door, trapdoor, fence gate, button, lever, or bell)
// at (x, y, z) in dimension so the redstone/block-update subsystem can propagate
// power changes and schedule button release ticks.
type WindChargeRedstoneHookFunc func(dim string, x, y, z int, blockName string, oldState, newState uint16)

// WindChargeProjectileState tracks an active Wind Charge or Breeze Wind Charge in flight.
type WindChargeProjectileState struct {
	EntityID        int32
	Dimension       string
	ShooterEntityID int32
	IsBreezeCharge  bool
	VX, VY, VZ      float64
	AgeTicks        int
}

type serverWindChargeManager struct {
	mu              sync.RWMutex
	charges         map[int32]*WindChargeProjectileState
	chargeCount     atomic.Int32
	playerCooldowns map[[16]byte]int64 // player UUID -> gameTime when cooldown expires
	redstoneHook    WindChargeRedstoneHookFunc
}

type windChargePlayerSnap struct {
	sess     *PlayerSession
	entityID int32
	dim      string
	x, y, z  float64
}

type windChargeTickScratch struct {
	ids      []int32
	players  []windChargePlayerSnap
	sessions []*PlayerSession
	entities []world.Entity
}

var windChargeTickScratchPool = sync.Pool{
	New: func() any {
		return &windChargeTickScratch{
			ids:      make([]int32, 0, 16),
			players:  make([]windChargePlayerSnap, 0, 16),
			sessions: make([]*PlayerSession, 0, 16),
			entities: make([]world.Entity, 0, 64),
		}
	},
}

var windChargeManagers sync.Map // map[*Server]*serverWindChargeManager

func (s *Server) peekWindChargeManager() *serverWindChargeManager {
	if v, ok := windChargeManagers.Load(s); ok {
		return v.(*serverWindChargeManager)
	}
	return nil
}

func (s *Server) windChargeManager() *serverWindChargeManager {
	if v, ok := windChargeManagers.Load(s); ok {
		return v.(*serverWindChargeManager)
	}
	actual, _ := windChargeManagers.LoadOrStore(s, &serverWindChargeManager{
		charges:         make(map[int32]*WindChargeProjectileState),
		playerCooldowns: make(map[[16]byte]int64),
	})
	return actual.(*serverWindChargeManager)
}

// SetWindChargeRedstoneHook registers a callback invoked whenever a wind charge
// burst toggles a door, trapdoor, fence gate, button, lever, or bell.
func (s *Server) SetWindChargeRedstoneHook(hook WindChargeRedstoneHookFunc) {
	if s == nil {
		return
	}
	mgr := s.windChargeManager()
	mgr.mu.Lock()
	mgr.redstoneHook = hook
	mgr.mu.Unlock()
}

// IsWindChargeEntityType reports whether typeName is minecraft:wind_charge or
// minecraft:breeze_wind_charge.
func IsWindChargeEntityType(typeName string) bool {
	switch typeName {
	case WindChargeEntityType, BreezeWindChargeEntityType:
		return true
	}
	switch canonicalNameFast(typeName) {
	case WindChargeEntityType, BreezeWindChargeEntityType:
		return true
	default:
		return false
	}
}

// SpawnWindCharge spawns a Wind Charge or Breeze Wind Charge projectile at
// (x, y, z) in dimension with velocity (vx, vy, vz) and broadcasts PlayAddEntity.
func (s *Server) SpawnWindCharge(
	dimension string,
	x, y, z float64,
	vx, vy, vz float64,
	shooterEntityID int32,
	isBreezeCharge bool,
) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	normDim := world.NormalizeDimension(dimension)
	typeName := WindChargeEntityType
	typeID := EntityTypeWindChargeID
	if isBreezeCharge {
		typeName = BreezeWindChargeEntityType
		typeID = EntityTypeBreezeWindChargeID
	}
	if resolved := ResolveEntityTypeID(typeName); resolved >= 0 {
		typeID = resolved
	}

	yaw := yawToward(vx, vz)
	if math.IsNaN(float64(yaw)) {
		yaw = 0
	}
	id := s.entities.Add(&world.Entity{
		TypeID:    typeID,
		TypeName:  typeName,
		Dimension: normDim,
		X:         x,
		Y:         y,
		Z:         z,
		Yaw:       yaw,
		HeadYaw:   yaw,
		VelocityX: clampVelocityShort(vx),
		VelocityY: clampVelocityShort(vy),
		VelocityZ: clampVelocityShort(vz),
		OnGround:  false,
	})

	mgr := s.windChargeManager()
	mgr.mu.Lock()
	mgr.charges[id] = &WindChargeProjectileState{
		EntityID:        id,
		Dimension:       normDim,
		ShooterEntityID: shooterEntityID,
		IsBreezeCharge:  isBreezeCharge,
		VX:              vx,
		VY:              vy,
		VZ:              vz,
	}
	mgr.chargeCount.Store(int32(len(mgr.charges)))
	mgr.mu.Unlock()

	if ent := s.entities.Get(id); ent != nil {
		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		s.BroadcastDimensionChunk(normDim, cp.X, cp.Z, protocol.PlaySetEntityMotion,
			EncodeSetEntityMotionPacket(id, vx, vy, vz))
	}
	return id, nil
}

// GetWindChargeState returns a snapshot of the WindChargeProjectileState for entityID.
func (s *Server) GetWindChargeState(entityID int32) (WindChargeProjectileState, bool) {
	if s == nil {
		return WindChargeProjectileState{}, false
	}
	mgr := s.windChargeManager()
	mgr.mu.RLock()
	st, ok := mgr.charges[entityID]
	var out WindChargeProjectileState
	if ok && st != nil {
		out = *st
	}
	mgr.mu.RUnlock()
	return out, ok && st != nil
}

// UseWindChargeItem throws a minecraft:wind_charge projectile from session's hand
// along the player's look vector, enforcing the 10-tick (0.5s) cooldown and
// consuming 1 wind_charge in Survival/Adventure mode.
func (s *Server) UseWindChargeItem(session *PlayerSession, hand int32) (entityID int32, used bool) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return 0, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return 0, false
	}
	slotIdx, stack := session.handSlotAndStack(hand)
	if stack.IsEmpty() || canonicalResourceName(stack.ResolvedID()) != WindChargeItemID {
		return 0, false
	}

	gameTime, _ := s.WorldTime()
	mgr := s.windChargeManager()
	mgr.mu.Lock()
	if until, ok := mgr.playerCooldowns[session.Profile.UUID]; ok && gameTime < until {
		mgr.mu.Unlock()
		return 0, false
	}
	mgr.playerCooldowns[session.Profile.UUID] = gameTime + WindChargeItemCooldownTicks
	mgr.mu.Unlock()

	yawRad := float64(snap.Yaw) * (math.Pi / 180.0)
	pitchRad := float64(snap.Pitch) * (math.Pi / 180.0)
	cosPitch := math.Cos(pitchRad)
	dirX := -math.Sin(yawRad) * cosPitch
	dirY := -math.Sin(pitchRad)
	dirZ := math.Cos(yawRad) * cosPitch

	spawnX := snap.X + dirX*0.5
	spawnY := snap.Y + 1.52 + dirY*0.3
	spawnZ := snap.Z + dirZ*0.5
	vx := dirX * WindChargeFlightSpeed
	vy := dirY * WindChargeFlightSpeed
	vz := dirZ * WindChargeFlightSpeed

	id, err := s.SpawnWindCharge(snap.Dimension, spawnX, spawnY, spawnZ, vx, vy, vz, snap.EntityID, false)
	if err != nil {
		return 0, false
	}

	if snap.GameMode != GameModeCreative {
		rem := stack.Count - 1
		if rem <= 0 {
			session.SetInventorySlot(slotIdx, world.ItemStack{})
		} else {
			session.SetInventorySlot(slotIdx, world.NewItemStack(stack.ResolvedItemID(), rem))
		}
	}

	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(SoundWindChargeThrow, SoundSourcePlayers, snap.X, snap.Y, snap.Z, 0.5, 1.0, 0))
	s.EmitVibration(VibrationEvent{
		Dimension:      snap.Dimension,
		Type:           GameEventProjectileShoot,
		X:              spawnX,
		Y:              spawnY,
		Z:              spawnZ,
		Player:         session,
		SourceEntityID: snap.EntityID,
	})
	return id, true
}

// DeflectWindCharge redirects an in-flight Wind Charge projectile along
// (dirX, dirY, dirZ) and updates its shooter to newShooterID.
func (s *Server) DeflectWindCharge(entityID int32, dirX, dirY, dirZ float64, newShooterID int32) bool {
	if s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsWindChargeEntityType(ent.TypeName) {
		return false
	}
	norm := math.Sqrt(dirX*dirX + dirY*dirY + dirZ*dirZ)
	if norm < 1e-5 {
		dirX, dirY, dirZ = 0, 0.2, 1.0
		norm = math.Sqrt(dirX*dirX + dirY*dirY + dirZ*dirZ)
	}
	speed := WindChargeFlightSpeed
	vx := (dirX / norm) * speed
	vy := (dirY / norm) * speed
	vz := (dirZ / norm) * speed

	mgr := s.windChargeManager()
	mgr.mu.Lock()
	st, ok := mgr.charges[entityID]
	if ok && st != nil {
		st.VX = vx
		st.VY = vy
		st.VZ = vz
		if newShooterID != 0 {
			st.ShooterEntityID = newShooterID
		}
	}
	mgr.mu.Unlock()

	s.entities.Update(entityID, func(e *world.Entity) {
		e.VelocityX = clampVelocityShort(vx)
		e.VelocityY = clampVelocityShort(vy)
		e.VelocityZ = clampVelocityShort(vz)
	})
	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlaySetEntityMotion,
		EncodeSetEntityMotionPacket(entityID, vx, vy, vz))
	return true
}

// DetonateWindCharge triggers the wind burst of a Wind Charge (`radius = 1.2`,
// `knockbackMultiplier = 1.22`) or Breeze Wind Charge (`radius = 3.0`,
// `knockbackMultiplier = 1.0`) at its current position, dealing 1.0 HP direct-hit
// damage to directHitEntityID (`0` splash damage), applying `ServerExplosion`
// radial + upward knockback within `2 * radius`, and triggering interactive blocks
// (`DoorBlock`, `TrapDoorBlock`, `FenceGateBlock`, `ButtonBlock`, `LeverBlock`,
// `BellBlock`, `AbstractCandleBlock`) per `26.1.2.jar`.
func (s *Server) DetonateWindCharge(entityID int32, directHitEntityID int32) (knockedEntities int, toggledBlocks [][3]int) {
	if s == nil || s.entities == nil {
		return 0, nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return 0, nil
	}
	dim := ent.EffectiveDimension()
	bx, by, bz := ent.X, ent.Y, ent.Z
	cp := ent.ChunkPos()

	mgr := s.windChargeManager()
	mgr.mu.Lock()
	st := mgr.charges[entityID]
	delete(mgr.charges, entityID)
	mgr.chargeCount.Store(int32(len(mgr.charges)))
	mgr.mu.Unlock()

	isBreeze := ent.TypeName == BreezeWindChargeEntityType || (st != nil && st.IsBreezeCharge)
	var shooterID int32
	if st != nil {
		shooterID = st.ShooterEntityID
	}
	shooterPlayer := s.playerByEntityID(shooterID)
	var shooterEntityType string
	if shooterEnt := s.entities.Get(shooterID); shooterEnt != nil {
		shooterEntityType = shooterEnt.TypeName
	}

	// Remove the wind charge projectile entity.
	s.entities.Remove(entityID)
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{entityID}))

	burstSound := SoundWindChargeWindBurst
	if isBreeze {
		burstSound = SoundBreezeWindChargeBurst
	}
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket(burstSound, SoundSourceNeutral, bx, by, bz, 1.2, 1.0, 0))
	s.EmitVibration(VibrationEvent{
		Dimension:      dim,
		Type:           GameEventExplode,
		X:              bx,
		Y:              by,
		Z:              bz,
		Player:         shooterPlayer,
		SourceEntityID: shooterID,
	})

	// 1. Direct-hit entity damage (1.0 HP `wind_charge`; `end_crystal` cannot be hit,
	// and `Breeze.isInvulnerableTo` ignores damage from another Breeze).
	if directHitEntityID != 0 {
		if hitPlayer := s.playerByEntityID(directHitEntityID); hitPlayer != nil {
			s.DamagePlayerWithArmor(hitPlayer, WindChargeDirectHitDamage, "wind_charge")
		} else if hitEnt := s.entities.Get(directHitEntityID); hitEnt != nil && !hitEnt.IsItem() && !hitEnt.IsExperienceOrb() {
			hitType := canonicalResourceName(hitEnt.TypeName)
			if hitType != "minecraft:end_crystal" && !(hitType == MobTypeBreeze && IsBreezeInvulnerableTo(shooterEntityType, false)) {
				s.applyDamageToMob(hitEnt, WindChargeDirectHitDamage, shooterPlayer, 0, false, false)
			}
		}
	}

	burstRadius := WindChargeBurstRadius
	if isBreeze {
		burstRadius = BreezeWindChargeBurstRadius
	}
	cache := s.chunksForDim(dim)

	scratch := windChargeTickScratchPool.Get().(*windChargeTickScratch)
	defer func() {
		clear(scratch.sessions)
		scratch.sessions = scratch.sessions[:0]
		clear(scratch.entities)
		scratch.entities = scratch.entities[:0]
		windChargeTickScratchPool.Put(scratch)
	}()

	// 2. Apply `ServerExplosion.hurtEntities()` wind-burst knockback to nearby players (0 splash damage).
	sessions := scratch.sessions[:0]
	s.playersMu.RLock()
	for _, sess := range s.players {
		if sess != nil && sess.IsJoined() {
			sessions = append(sessions, sess)
		}
	}
	s.playersMu.RUnlock()
	scratch.sessions = sessions

	for _, sess := range sessions {
		if sess.IsDead() {
			continue
		}
		snap := sess.Snapshot()
		if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
			continue
		}
		if world.NormalizeDimension(snap.Dimension) != dim {
			continue
		}
		creativeFlying := snap.GameMode == GameModeCreative && sess.IsFlying()
		dvx, dvy, dvz, affected := ComputeWindChargeEntityImpulse2612(
			cache, bx, by, bz,
			snap.X, snap.Y, snap.Z, 1.62,
			isBreeze, creativeFlying, sess.KnockbackResistance(),
		)
		if !affected {
			continue
		}
		if st := getSurvivalState(sess); st != nil {
			st.mu.Lock()
			st.fallDistance = 0
			st.mu.Unlock()
		}
		if sess.send != nil {
			_ = sess.send(protocol.PlaySetEntityMotion, EncodeSetEntityMotionPacket(sess.EntityID, dvx, dvy, dvz))
		}
		knockedEntities++
	}

	// 3. Apply `ServerExplosion.hurtEntities()` wind-burst knockback to nearby mobs/entities (0 splash damage).
	// Maximum impulse radius is 2 * burstRadius (<= 6.0 blocks), so chunk radius 1 covers 100% of affected entities.
	nearbyEnts := s.entities.AppendInChunkRange(scratch.entities[:0], cp.X, cp.Z, 1)
	scratch.entities = nearbyEnts
	for i := range nearbyEnts {
		other := &nearbyEnts[i]
		if other.ID == entityID || other.EffectiveDimension() != dim || other.IsExperienceOrb() ||
			IsDecorationEntity(other.TypeName) || IsWindChargeEntityType(other.TypeName) ||
			canonicalNameFast(other.TypeName) == "minecraft:end_crystal" {
			continue
		}
		eyeH := 0.85
		if spec, ok := LookupMobCompletenessSpec2612(other.TypeName); ok && spec.EyeHeight > 0 {
			eyeH = spec.EyeHeight
		} else if other.IsItem() {
			eyeH = 0.2125
		}
		var kbRes float64
		if attr, ok := ResolveMobHitboxAndAttributes2612(other.TypeName); ok {
			kbRes = attr.KnockbackResistance
		}
		dvx, dvy, dvz, affected := ComputeWindChargeEntityImpulse2612(
			cache, bx, by, bz,
			other.X, other.Y, other.Z, eyeH,
			isBreeze, false, kbRes,
		)
		if !affected {
			continue
		}
		vx := float64(other.VelocityX)/8000.0 + dvx
		vy := float64(other.VelocityY)/8000.0 + dvy
		vz := float64(other.VelocityZ)/8000.0 + dvz
		velX := clampVelocityShort(vx)
		velY := clampVelocityShort(vy)
		velZ := clampVelocityShort(vz)

		feetY := int(math.Floor(other.Y + 0.01))
		nx := other.X + dvx*0.5
		ny := other.Y
		nz := other.Z + dvz*0.5
		if cache != nil && !other.IsItem() {
			if stepX, stepY, stepZ, ok := tryApplyHorizontalStep(cache, other.X, feetY, other.Z, nx, nz); ok {
				nx, ny, nz = stepX, float64(stepY), stepZ
			} else {
				nx, nz = other.X, other.Z
			}
		}
		s.entities.Update(other.ID, func(e *world.Entity) {
			e.X = nx
			e.Y = ny
			e.Z = nz
			e.VelocityX = velX
			e.VelocityY = velY
			e.VelocityZ = velZ
		})
		ocp := other.ChunkPos()
		s.BroadcastDimensionChunk(dim, ocp.X, ocp.Z, protocol.PlaySetEntityMotion,
			EncodeSetEntityMotionPacket(other.ID, vx, vy, vz))
		knockedEntities++
	}

	// 4. `ServerExplosion.canTriggerBlocks()`: for `BREEZE_WIND_CHARGE`, requires `GameRules.MOB_GRIEFING`!
	if !isBreeze || s.MobGriefing() {
		toggledBlocks = s.InteractWindChargeWithBlocks(dim, bx, by, bz, burstRadius)
	}
	return knockedEntities, toggledBlocks
}

// InteractWindChargeWithBlocks triggers interactive blocks (`onExplosionHit` with
// `Explosion.canTriggerBlocks() == true` in `26.1.2.jar`):
//   - Non-iron unpowered doors (`BlockSetType.canOpenByWindCharge() && !POWERED`)
//   - Non-iron unpowered trapdoors (`BlockSetType.canOpenByWindCharge() && !POWERED`)
//   - Unpowered fence gates (`!POWERED`)
//   - Unpowered buttons (`!POWERED -> press`)
//   - Levers (`pull` toggle)
//   - Bells (`attemptToRing`)
//   - Lit candles and candle cakes (`AbstractCandleBlock`: `LIT -> extinguish`)
//
// Rays respect `#minecraft:blocks_wind_charge_explosions` (`barrier`, `bedrock`).
func (s *Server) InteractWindChargeWithBlocks(dimension string, cx, cy, cz, radius float64) [][3]int {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dimension)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return nil
	}

	mgr := s.windChargeManager()
	mgr.mu.RLock()
	hook := mgr.redstoneHook
	mgr.mu.RUnlock()

	explodedPositions := CalculateWindChargeExplodedPositions2612(cache, cx, cy, cz, radius)
	visitedDoors := make(map[[3]int]bool)
	var toggled [][3]int

	for _, pos := range explodedPositions {
		bx, by, bz := pos[0], pos[1], pos[2]
		state := cache.GetBlock(bx, by, bz)
		if state == world.StateAir {
			continue
		}
		name, props, ok := world.BlockStateProperties(state)
		if !ok || name == "" {
			continue
		}

		switch {
		// 1. Non-iron unpowered doors (`DoorBlock.onExplosionHit`: `canOpenByWindCharge && !POWERED`).
		case strings.HasSuffix(name, "_door") && name != "minecraft:iron_door":
			if props["powered"] == "true" {
				continue
			}
			lowerY := by
			if props["half"] == "upper" {
				lowerY = by - 1
			}
			doorKey := [3]int{bx, lowerY, bz}
			if visitedDoors[doorKey] {
				continue
			}
			visitedDoors[doorKey] = true
			newOpen := "true"
			if props["open"] == "true" {
				newOpen = "false"
			}
			if nextSt, valid := withCopiedBlockProp(name, props, "open", newOpen); valid {
				cache.SetBlock(bx, by, bz, nextSt)
				s.broadcastMobBlockUpdate(normDim, bx, by, bz, nextSt)
				otherY := lowerY + 1
				if by == lowerY+1 {
					otherY = lowerY
				}
				if otherY >= world.MinY && otherY < world.MinY+world.WorldHeight {
					otherSt := cache.GetBlock(bx, otherY, bz)
					if oName, oProps, oOK := world.BlockStateProperties(otherSt); oOK && oName == name {
						if nextOther, v2 := withCopiedBlockProp(oName, oProps, "open", newOpen); v2 {
							cache.SetBlock(bx, otherY, bz, nextOther)
							s.broadcastMobBlockUpdate(normDim, bx, otherY, bz, nextOther)
						}
					}
				}
				toggled = append(toggled, doorKey)
				if hook != nil {
					hook(normDim, bx, by, bz, name, state, nextSt)
				}
			}

		// 2. Non-iron unpowered trapdoors and unpowered fence gates (`!POWERED`).
		case (strings.HasSuffix(name, "_trapdoor") && name != "minecraft:iron_trapdoor") ||
			strings.HasSuffix(name, "_fence_gate"):
			if props["powered"] == "true" {
				continue
			}
			newOpen := "true"
			if props["open"] == "true" {
				newOpen = "false"
			}
			if nextSt, valid := withCopiedBlockProp(name, props, "open", newOpen); valid {
				cache.SetBlock(bx, by, bz, nextSt)
				s.broadcastMobBlockUpdate(normDim, bx, by, bz, nextSt)
				toggled = append(toggled, [3]int{bx, by, bz})
				if hook != nil {
					hook(normDim, bx, by, bz, name, state, nextSt)
				}
			}

		// 3. Lever (`minecraft:lever`) -> flips `powered` `true <-> false`.
		case name == "minecraft:lever":
			newPowered := "true"
			if props["powered"] == "true" {
				newPowered = "false"
			}
			if nextSt, valid := withCopiedBlockProp(name, props, "powered", newPowered); valid {
				cache.SetBlock(bx, by, bz, nextSt)
				s.broadcastMobBlockUpdate(normDim, bx, by, bz, nextSt)
				toggled = append(toggled, [3]int{bx, by, bz})
				if hook != nil {
					hook(normDim, bx, by, bz, name, state, nextSt)
				}
			}

		// 4. Buttons (`_button`) -> presses unpowered button (`powered = true`).
		case strings.HasSuffix(name, "_button"):
			if props["powered"] != "true" {
				if nextSt, valid := withCopiedBlockProp(name, props, "powered", "true"); valid {
					cache.SetBlock(bx, by, bz, nextSt)
					s.broadcastMobBlockUpdate(normDim, bx, by, bz, nextSt)
					toggled = append(toggled, [3]int{bx, by, bz})
					if hook != nil {
						hook(normDim, bx, by, bz, name, state, nextSt)
					}
				}
			}

		// 5. Bell (`minecraft:bell`) -> rings bell.
		case name == "minecraft:bell":
			s.BroadcastDimensionChunk(normDim, int32(bx>>4), int32(bz>>4), PlaySoundPacketID,
				EncodeSoundPacket("minecraft:block.bell.use", SoundSourceBlocks, float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, 2.0, 1.0, 0))
			toggled = append(toggled, [3]int{bx, by, bz})
			if hook != nil {
				hook(normDim, bx, by, bz, name, state, state)
			}

		// 6. Lit candles and candle cakes (`AbstractCandleBlock`) -> extinguishes (`lit = false`).
		case strings.HasSuffix(name, "_candle") || name == "minecraft:candle" ||
			strings.HasSuffix(name, "_candle_cake") || name == "minecraft:candle_cake":
			if props["lit"] == "true" {
				if nextSt, valid := withCopiedBlockProp(name, props, "lit", "false"); valid {
					cache.SetBlock(bx, by, bz, nextSt)
					s.broadcastMobBlockUpdate(normDim, bx, by, bz, nextSt)
					toggled = append(toggled, [3]int{bx, by, bz})
				}
			}
		}
	}
	return toggled
}

func withCopiedBlockProp(name string, props map[string]string, key, val string) (uint16, bool) {
	cp := make(map[string]string, len(props)+1)
	for k, v := range props {
		cp[k] = v
	}
	cp[key] = val
	return world.BlockStateByName(name, cp)
}

// TickWindCharges advances all active Wind Charge projectiles by one tick along
// their straight-line zero-gravity trajectory and detonates on entity or block hit.
func (s *Server) TickWindCharges() {
	if s == nil || s.entities == nil {
		return
	}
	mgr := s.peekWindChargeManager()
	if mgr == nil || mgr.chargeCount.Load() == 0 {
		return
	}
	scratch := windChargeTickScratchPool.Get().(*windChargeTickScratch)
	ids := scratch.ids[:0]
	mgr.mu.RLock()
	for id := range mgr.charges {
		ids = append(ids, id)
	}
	mgr.mu.RUnlock()
	scratch.ids = ids

	defer func() {
		scratch.ids = scratch.ids[:0]
		clear(scratch.players)
		scratch.players = scratch.players[:0]
		clear(scratch.sessions)
		scratch.sessions = scratch.sessions[:0]
		clear(scratch.entities)
		scratch.entities = scratch.entities[:0]
		windChargeTickScratchPool.Put(scratch)
	}()

	if len(ids) == 0 {
		return
	}

	// Snapshot joined players once per tick instead of once per wind charge.
	sessions := scratch.sessions[:0]
	s.playersMu.RLock()
	for _, sess := range s.players {
		if sess != nil && sess.IsJoined() {
			sessions = append(sessions, sess)
		}
	}
	s.playersMu.RUnlock()
	scratch.sessions = sessions

	players := scratch.players[:0]
	for _, sess := range sessions {
		if sess.IsDead() {
			continue
		}
		sess.mu.RLock()
		gm := sess.gameMode
		hp := sess.health
		px, py, pz := sess.position[0], sess.position[1], sess.position[2]
		sess.mu.RUnlock()
		if gm == GameModeSpectator || hp <= 0 {
			continue
		}
		players = append(players, windChargePlayerSnap{
			sess:     sess,
			entityID: sess.EntityID,
			dim:      sess.Dimension(),
			x:        px,
			y:        py,
			z:        pz,
		})
	}
	scratch.players = players

	anyDetonated := false
	for _, id := range ids {
		ent := s.entities.Get(id)
		if ent == nil || !IsWindChargeEntityType(ent.TypeName) {
			mgr.mu.Lock()
			delete(mgr.charges, id)
			mgr.chargeCount.Store(int32(len(mgr.charges)))
			mgr.mu.Unlock()
			continue
		}
		mgr.mu.Lock()
		st := mgr.charges[id]
		if st == nil {
			mgr.mu.Unlock()
			continue
		}
		st.AgeTicks++
		vx, vy, vz := st.VX, st.VY, st.VZ
		shooterID := st.ShooterEntityID
		age := st.AgeTicks
		mgr.mu.Unlock()

		if age > WindChargeMaxLifetimeTicks {
			s.DetonateWindCharge(id, 0)
			anyDetonated = true
			continue
		}

		dim := ent.EffectiveDimension()
		nextX := ent.X + vx
		nextY := ent.Y + vy
		nextZ := ent.Z + vz

		segMinY := ent.Y
		segMaxY := nextY
		if segMaxY < segMinY {
			segMinY, segMaxY = segMaxY, segMinY
		}

		// Check collision with players (excluding shooter during the first 5 ticks).
		var hitTargetID int32
		for pi := range players {
			ps := &players[pi]
			if ps.dim != dim {
				continue
			}
			if ps.entityID == shooterID && age <= 5 {
				continue
			}
			if segMaxY < ps.y-0.3 || segMinY > ps.y+2.1 {
				continue
			}
			if anyDetonated {
				if ps.sess.IsDead() {
					continue
				}
				ps.sess.mu.RLock()
				hp := ps.sess.health
				ps.sess.mu.RUnlock()
				if hp <= 0 {
					continue
				}
			}
			if segmentIntersectsVerticalCylinder(ent.X, ent.Y, ent.Z, nextX, nextY, nextZ, ps.x, ps.y, ps.z, WindChargeHitboxRadius, 1.8) {
				hitTargetID = ps.entityID
				break
			}
		}

		// Check collision with mobs (excluding shooter during the first 5 ticks)
		// using exact chunk-range query covering the segment bounding box + hitbox radius.
		if hitTargetID == 0 {
			const pad = WindChargeHitboxRadius + 0.2
			minX, maxX := ent.X, nextX
			if maxX < minX {
				minX, maxX = maxX, minX
			}
			minZ, maxZ := ent.Z, nextZ
			if maxZ < minZ {
				minZ, maxZ = maxZ, minZ
			}
			minCX := int32(int64(math.Floor(minX-pad)) >> 4)
			maxCX := int32(int64(math.Floor(maxX+pad)) >> 4)
			minCZ := int32(int64(math.Floor(minZ-pad)) >> 4)
			maxCZ := int32(int64(math.Floor(maxZ+pad)) >> 4)
			midCX := (minCX + maxCX) >> 1
			midCZ := (minCZ + maxCZ) >> 1
			chunkRad := maxCX - midCX
			if d := midCX - minCX; d > chunkRad {
				chunkRad = d
			}
			if d := maxCZ - midCZ; d > chunkRad {
				chunkRad = d
			}
			if d := midCZ - minCZ; d > chunkRad {
				chunkRad = d
			}

			nearbyEnts := s.entities.AppendInChunkRange(scratch.entities[:0], midCX, midCZ, chunkRad)
			scratch.entities = nearbyEnts
			for i := range nearbyEnts {
				other := &nearbyEnts[i]
				if other.ID == id || other.EffectiveDimension() != dim || other.IsItem() || other.IsExperienceOrb() ||
					IsWindChargeEntityType(other.TypeName) || canonicalNameFast(other.TypeName) == "minecraft:end_crystal" {
					continue
				}
				if other.ID == shooterID && age <= 5 {
					continue
				}
				if segMaxY < other.Y-0.3 || segMinY > other.Y+2.1 {
					continue
				}
				if segmentIntersectsVerticalCylinder(ent.X, ent.Y, ent.Z, nextX, nextY, nextZ, other.X, other.Y, other.Z, pad, 1.8) {
					hitTargetID = other.ID
					break
				}
			}
		}

		if hitTargetID != 0 {
			s.entities.Update(id, func(e *world.Entity) {
				e.X, e.Y, e.Z = nextX, nextY, nextZ
			})
			s.DetonateWindCharge(id, hitTargetID)
			anyDetonated = true
			continue
		}

		// Check collision with non-air blocks (`AbstractWindCharge.onHitBlock` offsets center by `hitNormal * 0.25`).
		cache := s.chunksForDim(dim)
		if cache != nil {
			bx := int(math.Floor(nextX))
			by := int(math.Floor(nextY))
			bz := int(math.Floor(nextZ))
			if by < world.MinY || by >= world.MinY+world.WorldHeight {
				s.DetonateWindCharge(id, 0)
				anyDetonated = true
				continue
			}
			blk := cache.GetBlock(bx, by, bz)
			if (!isPassableBlock(blk) && blk != world.StateWater) || world.IsChorusFlowerBlock(blk) {
				_, _ = s.OnProjectileBlockImpact(dim, bx, by, bz, ent.X, ent.Y, ent.Z, nextX, nextY, nextZ, id, ent.TypeName)
				vMag := math.Sqrt(vx*vx + vy*vy + vz*vz)
				detX, detY, detZ := nextX, nextY, nextZ
				if vMag > 1e-6 {
					detX = ent.X + (nextX-ent.X)*0.5 - (vx/vMag)*WindChargeBlockHitNormalOffset
					detY = ent.Y + (nextY-ent.Y)*0.5 - (vy/vMag)*WindChargeBlockHitNormalOffset
					detZ = ent.Z + (nextZ-ent.Z)*0.5 - (vz/vMag)*WindChargeBlockHitNormalOffset
				}
				s.entities.Update(id, func(e *world.Entity) {
					e.X, e.Y, e.Z = detX, detY, detZ
				})
				s.DetonateWindCharge(id, 0)
				anyDetonated = true
				continue
			}
		}

		s.entities.Update(id, func(e *world.Entity) {
			e.X = nextX
			e.Y = nextY
			e.Z = nextZ
		})
	}
}

func segmentIntersectsVerticalCylinder(x0, y0, z0, x1, y1, z1, cx, cy, cz, radius, height float64) bool {
	const steps = 4
	rSq := radius * radius
	for i := 1; i <= steps; i++ {
		t := float64(i) / float64(steps)
		px := x0 + (x1-x0)*t
		py := y0 + (y1-y0)*t
		pz := z0 + (z1-z0)*t
		if py < cy-0.3 || py > cy+height+0.3 {
			continue
		}
		dx := px - cx
		dz := pz - cz
		if dx*dx+dz*dz <= rSq {
			return true
		}
	}
	return false
}
