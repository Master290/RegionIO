package server

import (
	"math"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/world"
)

// InteractPacket represents a decoded serverbound interact (0x1a) or attack (0x01) packet.
type InteractPacket struct {
	EntityID             int32
	Action               int32
	Hand                 int32
	TargetX              float32
	TargetY              float32
	TargetZ              float32
	HasTarget            bool
	UsingSecondaryAction bool
	unified2612          bool
}

// DecodeInteractPacket decodes either a 26.1.2 ServerboundAttackPacket (0x01:
// VarInt(entityID)), a classic ServerboundInteractPacket (VarInt(entityID),
// VarInt(action), ...), or a 26.1.2 ServerboundInteractPacket (0x1a).
func DecodeInteractPacket(r *protocol.Reader) (InteractPacket, error) {
	entityID, err := r.VarInt()
	if err != nil {
		return InteractPacket{}, err
	}
	// 26.1.2 ServerboundAttackPacket (0x01) contains only the target entity ID.
	if r.Remaining() == 0 {
		return InteractPacket{
			EntityID: entityID,
			Action:   InteractActionAttack,
		}, nil
	}

	actionOrHand, err := r.VarInt()
	if err != nil {
		return InteractPacket{}, err
	}

	// Classic interact packet with action == ATTACK (1) followed by optional sneaking bool.
	if actionOrHand == InteractActionAttack && r.Remaining() <= 1 {
		var sneaking bool
		if r.Remaining() == 1 {
			sneaking, _ = r.Bool()
		}
		return InteractPacket{
			EntityID:             entityID,
			Action:               InteractActionAttack,
			UsingSecondaryAction: sneaking,
		}, nil
	}

	// Classic interact_at (action == 2) with 3 float32 coordinates + hand + sneaking.
	if actionOrHand == InteractActionInteractAt && r.Remaining() >= 13 {
		tx, err := r.Float32()
		if err != nil {
			return InteractPacket{}, err
		}
		ty, err := r.Float32()
		if err != nil {
			return InteractPacket{}, err
		}
		tz, err := r.Float32()
		if err != nil {
			return InteractPacket{}, err
		}
		hand, err := r.VarInt()
		if err != nil {
			return InteractPacket{}, err
		}
		var sneaking bool
		if r.Remaining() > 0 {
			sneaking, _ = r.Bool()
		}
		return InteractPacket{
			EntityID:             entityID,
			Action:               InteractActionInteractAt,
			Hand:                 hand,
			TargetX:              tx,
			TargetY:              ty,
			TargetZ:              tz,
			HasTarget:            true,
			UsingSecondaryAction: sneaking,
		}, nil
	}

	// Classic interact (action == 0): VarInt(hand) + Bool(sneaking).
	// Also matches 26.1.2 interact with hand == 0 and zero LPVec3 (0x00) + Bool(sneaking).
	if actionOrHand == InteractActionInteract && r.Remaining() <= 2 {
		var hand int32
		if r.Remaining() > 1 {
			hand, _ = r.VarInt()
		}
		var sneaking bool
		if r.Remaining() > 0 {
			sneaking, _ = r.Bool()
		}
		return InteractPacket{
			EntityID:             entityID,
			Action:               InteractActionInteract,
			Hand:                 hand,
			UsingSecondaryAction: sneaking,
		}, nil
	}

	// Protocol 775 (MC 26.1.2) ServerboundInteractPacket (0x1a):
	// VarInt(entityID), VarInt(hand), LPVec3(location), Bool(usingSecondaryAction).
	tx, ty, tz, err := r.LPVec3()
	if err != nil {
		return InteractPacket{}, err
	}
	var sneaking bool
	if r.Remaining() > 0 {
		sneaking, err = r.Bool()
		if err != nil {
			return InteractPacket{}, err
		}
	}
	return InteractPacket{
		EntityID:             entityID,
		Action:               InteractActionInteractAt,
		Hand:                 actionOrHand,
		TargetX:              float32(tx),
		TargetY:              float32(ty),
		TargetZ:              float32(tz),
		HasTarget:            true,
		UsingSecondaryAction: sneaking,
		unified2612:          true,
	}, nil
}

// EncodeInteractPacket2612 encodes a protocol 775 (MC 26.1.2) serverbound
// interact (0x1a) packet body: VarInt(entityID), VarInt(hand), LPVec3(tx,ty,tz),
// Bool(sneaking).
func EncodeInteractPacket2612(entityID, hand int32, tx, ty, tz float64, sneaking bool) []byte {
	w := protocol.NewWriter(16)
	w.VarInt(entityID)
	w.VarInt(hand)
	w.LPVec3(tx, ty, tz)
	w.Bool(sneaking)
	return w.Bytes()
}

// EncodeInteractAttackPacket encodes a serverbound interact (attack) packet body:
// VarInt(entityID), VarInt(InteractActionAttack=1), Bool(sneaking).
func EncodeInteractAttackPacket(entityID int32, sneaking bool) []byte {
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.VarInt(InteractActionAttack)
	w.Bool(sneaking)
	return w.Bytes()
}

// EncodeAttackPacket encodes a 26.1.2 serverbound attack (0x01) packet body:
// VarInt(entityID).
func EncodeAttackPacket(entityID int32) []byte {
	w := protocol.NewWriter(8)
	w.VarInt(entityID)
	return w.Bytes()
}

// HandleInteractPacket decodes a serverbound interact or attack packet and
// executes a melee attack when Action == InteractActionAttack, or right-click
// entity interaction (e.g. opening villager trading UI, rotating/inserting
// item frames, or equipping armor stands) when interacting with the main hand.
func (s *Server) HandleInteractPacket(session *PlayerSession, r *protocol.Reader) error {
	pkt, err := DecodeInteractPacket(r)
	if err != nil {
		return err
	}
	if s != nil && session != nil {
		if pkt.Action == InteractActionAttack {
			s.AttackEntity(session, pkt.EntityID)
		} else {
			if pkt.HasTarget || pkt.Action == InteractActionInteractAt {
				s.recordInteractAtY(session, pkt.EntityID, float64(pkt.TargetY))
			}
			if pkt.Hand == HandMain || pkt.Hand == HandOffHand {
				_, _, _ = s.InteractWithEntityHand(session, pkt.EntityID, pkt.Hand)
			}
		}
	}
	return nil
}

// HandleAttackPacket decodes a 26.1.2 serverbound attack (0x01) packet and
// executes a melee attack against the target entity.
func (s *Server) HandleAttackPacket(session *PlayerSession, r *protocol.Reader) error {
	entityID, err := r.VarInt()
	if err != nil {
		return err
	}
	if s != nil && session != nil {
		s.AttackEntity(session, entityID)
	}
	return nil
}

// EncodeEntityEventPacket encodes a clientbound entity_event (0x22) packet body:
// Int32(entityID), Byte(eventID).
func EncodeEntityEventPacket(entityID int32, eventID byte) []byte {
	w := protocol.NewWriter(8)
	w.Int32(entityID)
	w.Byte(eventID)
	return w.Bytes()
}

// EncodeDamageEventPacket encodes a clientbound damage_event (0x19) packet body
// for protocol 775.
func EncodeDamageEventPacket(entityID, attackerEntityID int32) []byte {
	damageTypeID := registry.Index("minecraft:damage_type", "minecraft:player_attack")
	if damageTypeID < 0 {
		damageTypeID = 0
	}
	var causeID int32
	if attackerEntityID > 0 {
		causeID = attackerEntityID + 1 // OptionalEntityId: entityID + 1 (0 = absent)
	}
	w := protocol.NewWriter(20)
	w.VarInt(entityID)
	w.VarInt(int32(damageTypeID))
	w.VarInt(causeID)
	w.VarInt(causeID)
	w.Bool(false) // no explicit source position Vec3
	return w.Bytes()
}

// EncodeAnimatePacket encodes a clientbound animate (0x02) packet body:
// VarInt(entityID), Byte(action).
func EncodeAnimatePacket(entityID int32, action byte) []byte {
	w := protocol.NewWriter(8)
	w.VarInt(entityID)
	w.Byte(action)
	return w.Bytes()
}

// EncodeSetEntityMotionPacket encodes a clientbound set_entity_motion (0x65)
// packet body in protocol 775 (VarInt entityID + LPVec3 velocity).
func EncodeSetEntityMotionPacket(entityID int32, vx, vy, vz float64) []byte {
	w := protocol.NewWriter(16)
	w.VarInt(entityID)
	w.LPVec3(vx, vy, vz)
	return w.Bytes()
}

// EncodeSoundPacket encodes a clientbound sound (0x75) packet body for protocol
// 775 using an inline Holder<SoundEvent> (id=0 + resource identifier + no fixed range).
func EncodeSoundPacket(soundName string, source int32, x, y, z float64, volume, pitch float32, seed int64) []byte {
	soundName = normalizeFoodItemID(soundName)
	w := protocol.NewWriter(len(soundName) + 36)
	w.VarInt(0) // inline Holder<SoundEvent>
	w.String(soundName)
	w.Bool(false) //fixedRange = Optional.empty()
	w.VarInt(source)
	w.Int32(int32(x * 8.0))
	w.Int32(int32(y * 8.0))
	w.Int32(int32(z * 8.0))
	w.Float32(volume)
	w.Float32(pitch)
	w.Int64(seed)
	return w.Bytes()
}

// IsStandardProjectileEntityType reports whether typeName is a standard thrown
// or shot projectile entity (`arrow`, `spectral_arrow`, `trident`, `snowball`,
// `egg`, `ender_pearl`, `fireball`, `small_fireball`).
func IsStandardProjectileEntityType(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case "minecraft:arrow", "minecraft:spectral_arrow", "minecraft:trident",
		"minecraft:snowball", "minecraft:egg", "minecraft:ender_pearl",
		"minecraft:fireball", "minecraft:small_fireball":
		return true
	default:
		return false
	}
}

func projectileImpactBlockFace(prevX, prevY, prevZ, hitX, hitY, hitZ float64, bx, by, bz int) string {
	prevBX := int(math.Floor(prevX))
	prevBY := int(math.Floor(prevY))
	prevBZ := int(math.Floor(prevZ))
	if prevBY > by {
		return "up"
	}
	if prevBY < by {
		return "down"
	}
	if prevBX < bx {
		return "west"
	}
	if prevBX > bx {
		return "east"
	}
	if prevBZ < bz {
		return "north"
	}
	if prevBZ > bz {
		return "south"
	}
	fx := hitX - float64(bx)
	fy := hitY - float64(by)
	fz := hitZ - float64(bz)
	dx := math.Abs(fx - 0.5)
	dy := math.Abs(fy - 0.5)
	dz := math.Abs(fz - 0.5)
	if dy >= dx && dy >= dz {
		if fy >= 0.5 {
			return "up"
		}
		return "down"
	}
	if dx >= dz {
		if fx >= 0.5 {
			return "east"
		}
		return "west"
	}
	if fz >= 0.5 {
		return "south"
	}
	return "north"
}

// TryIgniteTNTByBurningProjectile primes a `minecraft:tnt` block at (bx, by, bz)
// in dimension when hit by a burning projectile (`onFire == true`) or fire
// projectile (`fireball` / `small_fireball`).
func (s *Server) TryIgniteTNTByBurningProjectile(dimension string, bx, by, bz int, projectileType string, onFire bool) (int32, bool) {
	if s == nil {
		return 0, false
	}
	return s.IgniteTNTWithProjectile(dimension, bx, by, bz, onFire, projectileType, nil)
}

// TryIgniteTNTAlongProjectileSegment steps along segment (x0, y0, z0) -> (x1, y1, z1)
// and primes the first `minecraft:tnt` block encountered by a burning/fiery projectile.
func (s *Server) TryIgniteTNTAlongProjectileSegment(dimension string, x0, y0, z0, x1, y1, z1 float64, projectileType string, onFire bool) (int32, bool) {
	if s == nil {
		return 0, false
	}
	const steps = 8
	var lastCell [3]int
	hasLast := false
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		bx := int(math.Floor(x0 + (x1-x0)*t))
		by := int(math.Floor(y0 + (y1-y0)*t))
		bz := int(math.Floor(z0 + (z1-z0)*t))
		cell := [3]int{bx, by, bz}
		if hasLast && cell == lastCell {
			continue
		}
		lastCell = cell
		hasLast = true
		if entID, ok := s.TryIgniteTNTByBurningProjectile(dimension, bx, by, bz, projectileType, onFire); ok {
			return entID, true
		}
	}
	return 0, false
}

// OnProjectileBlockImpact handles any projectile striking block (bx, by, bz) in
// dim at impact coordinates (hitX, hitY, hitZ) from (prevX, prevY, prevZ):
//   - Primes `minecraft:tnt` when hit by a burning projectile or fireball via IgniteTNTWithProjectile
//   - Activates buttons/bells/doors/trapdoors/fence_gates/levers via HitBlockWithProjectileMechanism
//   - Detonates Ghast `minecraft:fireball` (radius 1.0, createFire=true) via DetonateGhastFireball
//   - Shatters `minecraft:decorated_pot` via HitDecoratedPotWithProjectile
//   - Powers `minecraft:target` (1..15) via HitTargetBlockWithProjectile
func (s *Server) OnProjectileBlockImpact(
	dim string,
	bx, by, bz int,
	prevX, prevY, prevZ float64,
	hitX, hitY, hitZ float64,
	projectileEntityID int32,
	projectileType string,
) (shatteredPot bool, targetPower int) {
	if s == nil {
		return false, 0
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil || by < world.MinY || by >= world.MinY+world.WorldHeight {
		return false, 0
	}
	blk := cache.GetBlock(bx, by, bz)
	onFire := projectileEntityID > 0 && s.IsEntityOnFire(projectileEntityID)
	if onFire && world.IsPowderSnowBlock(blk) {
		if s.ExtinguishBurningProjectileInPowderSnow(normDim, bx, by, bz, true, s.MobGriefing()) {
			blk = cache.GetBlock(bx, by, bz)
		}
		s.SetEntityFireTicks(projectileEntityID, 0)
		onFire = false
	}
	if world.IsTNTBlock(blk) {
		_, _ = s.IgniteTNTWithProjectile(normDim, bx, by, bz, onFire, projectileType, nil)
	}
	if world.IsChorusFlowerBlock(blk) {
		if drop, hitOK, res := cache.HitChorusFlowerWithProjectile(bx, by, bz); hitOK {
			for _, ch := range res.Changes {
				s.broadcastMobBlockUpdate(normDim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.NewState)
			}
			s.broadcastMobBlockUpdate(normDim, bx, by, bz, cache.GetBlock(bx, by, bz))
			if !drop.IsEmpty() {
				_, _ = s.SpawnItemEntityInDimension(normDim, float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, drop)
			}
		} else {
			drops := world.ChorusBlockDrops(blk, true, nil)
			_, res := cache.ApplyBlockWithUpdates(bx, by, bz, world.StateAir)
			for _, ch := range res.Changes {
				s.broadcastMobBlockUpdate(normDim, ch.Pos.X, ch.Pos.Y, ch.Pos.Z, ch.NewState)
			}
			s.broadcastMobBlockUpdate(normDim, bx, by, bz, world.StateAir)
			for _, d := range drops {
				if !d.IsEmpty() {
					_, _ = s.SpawnItemEntityInDimension(normDim, float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, d)
				}
			}
		}
	}
	_ = s.HitBlockWithProjectileMechanism(normDim, bx, by, bz, projectileType, projectileEntityID)
	if canonicalResourceName(projectileType) == "minecraft:fireball" {
		_ = s.DetonateGhastFireball(normDim, hitX, hitY, hitZ, projectileEntityID)
	}
	if IsDecoratedPotBlock(blk) {
		shattered, _ := s.HitDecoratedPotWithProjectile(normDim, bx, by, bz, projectileEntityID)
		return shattered, 0
	}
	if world.BlockName(blk) == "minecraft:target" {
		face := projectileImpactBlockFace(prevX, prevY, prevZ, hitX, hitY, hitZ, bx, by, bz)
		power, _ := s.HitTargetBlockWithProjectile(normDim, bx, by, bz, face, hitX, hitY, hitZ, projectileType)
		return false, power
	}
	return false, 0
}
