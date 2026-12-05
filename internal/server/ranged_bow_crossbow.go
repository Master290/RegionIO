package server

import (
	"fmt"
	"math"
	"math/rand"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/world"
)

// ---------------------------------------------------------------------------
// 1. Bow Mechanics (Draw Curve, Velocity/Inaccuracy, Power/Punch/Flame/Infinity, Pickup)
// ---------------------------------------------------------------------------

// BowPowerForTime implements vanilla `BowItem.getPowerForTime(int chargeTicks)`:
//
//	f = float32(chargeTicks) / 20.0
//	f = (f*f + f*2.0) / 3.0
//	if f < 0.1 { return 0 }
//	if f > 1.0 { return 1.0 }
func BowPowerForTime(chargeTicks int) float32 {
	if chargeTicks <= 0 {
		return 0
	}
	f := float32(chargeTicks) / float32(BowFullChargeTicks)
	f = (f*f + f*2.0) / 3.0
	if f < BowMinChargePower {
		return 0
	}
	if f > 1.0 {
		f = 1.0
	}
	return f
}

// ComputeBowArrowDamage computes the damage dealt by an arrow fired at charge
// factor `power` (in [0.1, 1.0]) with `minecraft:power` enchantment level `powerLevel`.
func ComputeBowArrowDamage(power float32, powerLevel int) float32 {
	if power <= 0 {
		return 0
	}
	base := float32(6.0) * power
	if powerLevel > 0 {
		base += (float32(powerLevel)*1.5 + 0.5) * power
	}
	if base < 1.0 {
		base = 1.0
	}
	return base
}

func (s *Server) findBowAmmo(session *PlayerSession, hand int32) (ammoSlot int, ammoStack world.ItemStack) {
	if session == nil {
		return -1, world.ItemStack{}
	}
	otherHand := HandOffHand
	if hand == HandOffHand {
		otherHand = HandMain
	}
	otherSlot, otherStack := session.handSlotAndStack(otherHand)
	if isCrossbowArrowProjectile(otherStack) {
		return otherSlot, otherStack
	}
	for idx := world.HotbarContainerOffset; idx < world.HotbarContainerOffset+world.HotbarSlotCount; idx++ {
		cand := session.InventorySlot(idx)
		if isCrossbowArrowProjectile(cand) {
			return idx, cand
		}
	}
	for idx := 0; idx < world.PlayerInventorySlots; idx++ {
		cand := session.InventorySlot(idx)
		if isCrossbowArrowProjectile(cand) {
			return idx, cand
		}
	}
	return -1, world.ItemStack{}
}

// ShootBow fires an arrow from a `minecraft:bow` held in `hand` after `chargeTicks`
// of draw time, applying BowPowerForTime, `power`, `punch`, `flame`, `infinity`,
// spectral/tipped arrow effects, grounded arrow pickup registration, and
// `TriggerShotArrow` / `TriggerTargetHit`.
func (s *Server) ShootBow(session *PlayerSession, hand int32, chargeTicks int, rng *rand.Rand) (int32, bool) {
	if s == nil || session == nil || session.IsDead() {
		return 0, false
	}
	slot, stack := session.handSlotAndStack(hand)
	if stack.IsEmpty() || canonicalItemName(stack.ResolvedID()) != BowItemID {
		return 0, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return 0, false
	}

	power := BowPowerForTime(chargeTicks)
	if power < BowMinChargePower {
		return 0, false
	}

	meta := GetSlotItemMeta(session, slot)
	hasInfinity := meta.EnchantmentLevel("minecraft:infinity") > 0
	powerLevel := meta.EnchantmentLevel("minecraft:power")
	punchLevel := meta.EnchantmentLevel("minecraft:punch")
	hasFlame := meta.EnchantmentLevel("minecraft:flame") > 0

	ammoSlot, ammoStack := s.findBowAmmo(session, hand)
	if ammoSlot < 0 && snap.GameMode != GameModeCreative {
		return 0, false
	}
	arrowItemID := "minecraft:arrow"
	var potionType string
	if !ammoStack.IsEmpty() {
		arrowItemID = canonicalItemName(ammoStack.ResolvedID())
		if arrowItemID == TippedArrowItemID && ammoSlot >= 0 {
			potionType = GetSlotArrowPotionType(session, ammoSlot)
		}
	}

	// Determine arrow pickup rule and consume ammo unless Creative or Infinity on regular arrow.
	pickupRule := ArrowPickupAllowed
	if snap.GameMode == GameModeCreative {
		pickupRule = ArrowPickupCreativeOnly
	} else {
		isRegularArrow := arrowItemID == "minecraft:arrow"
		if hasInfinity && isRegularArrow {
			pickupRule = ArrowPickupCreativeOnly
		} else if ammoSlot >= 0 {
			var updated world.ItemStack
			if ammoStack.Count > 1 {
				updated = world.NewItemStack(ammoStack.ResolvedItemID(), ammoStack.Count-1)
			} else if arrowItemID == TippedArrowItemID {
				SetSlotPotionType(session, ammoSlot, "")
			}
			session.SetInventorySlot(ammoSlot, updated)
			if session.send != nil {
				stID := session.NextContainerStateID()
				_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, stID, ammoSlot, updated))
			}
		}
		s.DamagePlayerItem(session, slot, 1)
	}

	s.RecordItemUsed(session, BowItemID, 1)
	dmg := ComputeBowArrowDamage(power, powerLevel)
	velocity := float64(power) * BowMaxArrowVelocity
	vx, vy, vz := ComputeProjectileShootVector(snap.Yaw, snap.Pitch, velocity, BowDefaultInaccuracy, rng)

	entTypeName := MobTypeArrow
	if arrowItemID == SpectralArrowItemID {
		entTypeName = EntityTypeSpectralArrow
	}
	var projID int32 = -1
	if s.entities != nil {
		typeID := registry.EntityTypeIndex(entTypeName)
		if typeID < 0 {
			typeID = EntityTypeArrowID
		}
		projID = s.entities.Add(&world.Entity{
			TypeID:    typeID,
			TypeName:  entTypeName,
			Dimension: world.NormalizeDimension(snap.Dimension),
			X:         snap.X,
			Y:         snap.Y + 1.5,
			Z:         snap.Z,
			Yaw:       snap.Yaw,
			Pitch:     snap.Pitch,
			VelocityX: clampVelocityShort(vx),
			VelocityY: clampVelocityShort(vy),
			VelocityZ: clampVelocityShort(vz),
		})
		if ent := s.entities.Get(projID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(ent.Dimension, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		}
	}
	if hasFlame && projID > 0 {
		s.SetEntityFireTicks(projID, FlameArrowFireTicks)
	}

	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:entity.arrow.shoot", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))

	s.resolveArrowTrajectory(
		session,
		projID,
		arrowItemID,
		potionType,
		snap.Yaw,
		snap.Pitch,
		dmg,
		punchLevel,
		hasFlame,
		0, // piercingLevel
		pickupRule,
		32.0,
	)
	return projID, true
}

func (s *Server) resolveArrowTrajectory(
	session *PlayerSession,
	projID int32,
	arrowItemID string,
	potionType string,
	yaw, pitch float32,
	damage float32,
	punchLevel int,
	onFire bool,
	piercingLevel int,
	pickupRule ArrowPickupRule,
	maxRange float64,
) (killedMobTypes []string) {
	if s == nil || session == nil {
		return nil
	}
	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)
	startX, startY, startZ := snap.X, snap.Y+1.5, snap.Z
	if projID == 0 {
		projID = -1
	}
	if s.PlayerFireTicks(session) > 0 {
		onFire = true
	}
	if onFire && projID > 0 && !s.IsEntityOnFire(projID) {
		s.SetEntityFireTicks(projID, FlameArrowFireTicks)
	}

	s.EmitVibration(VibrationEvent{
		Dimension:          dim,
		Type:               GameEventProjectileShoot,
		X:                  startX,
		Y:                  startY,
		Z:                  startZ,
		SourceEntityID:     snap.EntityID,
		ProjectileEntityID: projID,
		Player:             session,
		Sneaking:           session.IsSneaking(),
		BlockOrItemID:      arrowItemID,
	})

	lx, ly, lz := ElytraLookVector(yaw, pitch)
	landX := startX + lx*maxRange
	landY := startY + ly*maxRange
	landZ := startZ + lz*maxRange

	maxEntityHits := 1
	if piercingLevel > 0 {
		maxEntityHits = piercingLevel + 1
	}
	hitEntities := make(map[int32]bool)
	entityHits := 0
	consumedArrowOnHit := false

	cache := s.DimensionChunks(dim)
	steps := int(maxRange * 2.0)
	if steps < 1 {
		steps = 1
	}
	prevX, prevY, prevZ := startX, startY, startZ

	for step := 1; step <= steps; step++ {
		dist := float64(step) * 0.5
		rx := startX + lx*dist
		ry := startY + ly*dist
		rz := startZ + lz*dist

		// 1. Check online players (PvP arrow hit + Shield directional deflection unless Piercing > 0).
		for _, targetPlayer := range s.onlinePlayersSnapshot() {
			if targetPlayer == nil || targetPlayer == session || targetPlayer.IsDead() || hitEntities[targetPlayer.EntityID] {
				continue
			}
			tSnap := targetPlayer.Snapshot()
			if world.NormalizeDimension(tSnap.Dimension) != dim {
				continue
			}
			if math.Abs(tSnap.X-rx) <= 0.8 && ry >= tSnap.Y-0.2 && ry <= tSnap.Y+2.0 && math.Abs(tSnap.Z-rz) <= 0.8 {
				if !s.CanAttackPlayer(session, targetPlayer) {
					continue
				}
				hitEntities[targetPlayer.EntityID] = true
				if s.DeflectArrowFromSource(targetPlayer, projID, damage, snap.X, snap.Z, true, piercingLevel) {
					landX, landY, landZ = rx, ry, rz
					entityHits = maxEntityHits
					break
				}
				dealt := s.DamagePlayerWithArmorBypassShield(targetPlayer, damage, "arrow")
				if dealt > 0 {
					if onFire {
						s.SetPlayerFireTicks(targetPlayer, FlameTargetFireTicks)
					}
					s.applyArrowPotionEffectsToPlayer(targetPlayer, arrowItemID, potionType)
					if punchLevel > 0 {
						kb := BaseKnockbackStrength + float64(punchLevel)*PunchKnockbackPerLvl
						kvx, kvy, kvz := ComputeKnockback(snap.X, snap.Z, yaw, tSnap.X, tSnap.Z, kb)
						if targetPlayer.send != nil {
							_ = targetPlayer.send(protocol.PlaySetEntityMotion, EncodeSetEntityMotionPacket(targetPlayer.EntityID, kvx, kvy, kvz))
						}
					}
					s.TriggerShotArrow(session, "minecraft:player", targetPlayer.IsDead(), math.Hypot(rx-startX, rz-startZ))
				}
				entityHits++
				if piercingLevel <= 0 {
					consumedArrowOnHit = true
				}
				if entityHits >= maxEntityHits {
					landX, landY, landZ = rx, ry, rz
					break
				}
			}
		}
		if entityHits >= maxEntityHits {
			break
		}

		// 2. Check world entities (mobs, armor stands, vehicles).
		if s.entities != nil {
			cx := int32(int64(math.Floor(rx)) >> 4)
			cz := int32(int64(math.Floor(rz)) >> 4)
			nearby := s.entities.AppendInChunkRange(nil, cx, cz, 1)
			for i := range nearby {
				ent := &nearby[i]
				canonEntType := canonicalResourceName(ent.TypeName)
				if ent.ID == snap.EntityID || ent.ID == projID || hitEntities[ent.ID] ||
					ent.IsItem() || ent.IsExperienceOrb() ||
					ent.TypeName == EntityTypeFireworkRocket || IsHangingEntity(ent.TypeName) ||
					(IsStandardProjectileEntityType(ent.TypeName) && canonEntType != EntityTypeFireball && canonEntType != EntityTypeShulkerBullet) {
					continue
				}
				if ent.EffectiveDimension() != dim {
					continue
				}
				minHitY := ent.Y - 0.2
				maxHitY := ent.Y + 2.0
				hitHalfW := 0.8
				if canonEntType == MobTypeEnderman {
					maxHitY = ent.Y + EndermanHeight
				} else if canonEntType == EntityTypeFireball {
					minHitY = ent.Y - 1.0
					maxHitY = ent.Y + 2.0
					hitHalfW = 1.0
				} else if canonEntType == EntityTypeShulkerBullet {
					minHitY = ent.Y - 0.6
					maxHitY = ent.Y + 0.8
					hitHalfW = 0.8
				}
				if math.Abs(ent.X-rx) <= hitHalfW && ry >= minHitY && ry <= maxHitY && math.Abs(ent.Z-rz) <= hitHalfW {
					hitEntities[ent.ID] = true
					if canonEntType == EntityTypeShulkerBullet {
						if s.DestroyShulkerBullet(ent.ID) {
							consumedArrowOnHit = piercingLevel <= 0
							entityHits++
							if entityHits >= maxEntityHits {
								landX, landY, landZ = rx, ry, rz
								break
							}
							continue
						}
					}
					if canonEntType == EntityTypeFireball {
						if s.DeflectGhastFireballByProjectile2612(ent.ID, session, lx, ly, lz) {
							consumedArrowOnHit = piercingLevel <= 0
							entityHits++
							if entityHits >= maxEntityHits {
								landX, landY, landZ = rx, ry, rz
								break
							}
							continue
						}
					}
					if ent.TypeName == EntityTypeArmorStand {
						dmg := damage
						if dmg <= 0 {
							dmg = 1.0
						}
						s.DamageArmorStand(ent.ID, dmg, "arrow", session)
						consumedArrowOnHit = true
						entityHits = maxEntityHits
						break
					}
					if IsVehicleEntity(ent.TypeName) {
						dmg := damage
						if dmg <= 0 {
							dmg = 1.0
						}
						s.DamageVehicle(ent.ID, dmg, session)
						consumedArrowOnHit = true
						entityHits = maxEntityHits
						break
					}
					normType := canonicalResourceName(ent.TypeName)
					if normType == MobTypeEnderman {
						// Vanilla EnderMan.hurtServer: immune to IS_PROJECTILE; dodges via teleport() without aggroing!
						s.TryEndermanDodgeProjectile(ent.ID, arrowItemID, nil)
						entityHits = maxEntityHits
						break
					}
					if normType == MobTypeBreeze {
						if _, _, _, deflected := s.TryDeflectProjectileByBreeze(ent.ID, arrowItemID, lx, ly, lz); deflected {
							entityHits = maxEntityHits
							break
						}
					}
					if normType == MobTypeShulker && s.IsShulkerClosed(ent.ID) {
						// Vanilla 26.1.2 Shulker.hurtServer: `if (isClosed() && source.getDirectEntity() instanceof AbstractArrow) return false;`
						cp := ent.ChunkPos()
						s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
							EncodeSoundPacket(SoundShulkerHurtClosed, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
						entityHits = maxEntityHits
						landX, landY, landZ = rx, ry, rz
						break
					}

					kb := 0.3 + float64(punchLevel)*PunchKnockbackPerLvl
					var killed bool
					switch ent.TypeName {
					case MobTypeWither:
						_, killed = s.DamageWither(ent.ID, damage, session, true)
					case MobTypeEnderDragon:
						_, killed = s.DamageEnderDragon(ent.ID, damage, session, true)
					default:
						killed = s.applyDamageToMob(ent, damage, session, kb, damage >= 6.0, true)
					}
					if !killed {
						if onFire {
							s.SetEntityFireTicks(ent.ID, FlameTargetFireTicks)
						}
						s.applyArrowPotionEffectsToEntity(ent.ID, arrowItemID, potionType)
					} else {
						killedMobTypes = append(killedMobTypes, normType)
					}
					s.TriggerShotArrow(session, normType, killed, math.Hypot(rx-startX, rz-startZ))
					entityHits++
					if piercingLevel <= 0 {
						consumedArrowOnHit = true
					}
					if entityHits >= maxEntityHits {
						break
					}
				}
			}
			if entityHits >= maxEntityHits {
				landX, landY, landZ = rx, ry, rz
				break
			}
		}

		// 3. Check block impact.
		if cache != nil {
			bx := int(math.Floor(rx))
			by := int(math.Floor(ry))
			bz := int(math.Floor(rz))
			hitState := cache.GetBlock(bx, by, bz)
			if world.IsBellBlock(hitState) {
				if s.RingBellAt(dim, bx, by, bz, "", projID, session) {
					s.OnVillageBellRung(dim, bx, by, bz)
				}
			}
			if IsCampfireBlock(hitState) && onFire {
				s.TryIgniteCampfireWithProjectile(dim, bx, by, bz, true)
			}
			if hitState == world.StateWater || canonicalResourceName(world.BlockName(hitState)) == "minecraft:water" || canonicalResourceName(world.BlockName(hitState)) == "minecraft:bubble_column" {
				onFire = false
				if projID > 0 {
					s.SetEntityFireTicks(projID, 0)
				}
			}
			if onFire && world.IsPowderSnowBlock(hitState) {
				if s.ExtinguishBurningProjectileInPowderSnow(dim, bx, by, bz, true, true) {
					hitState = cache.GetBlock(bx, by, bz)
				}
				onFire = false
				if projID > 0 {
					s.SetEntityFireTicks(projID, 0)
				}
			}
			if !isPassableBlock(hitState) && !isFluidProjectilePassable2612(hitState) {
				shattered, targetPower := s.OnProjectileBlockImpact(dim, bx, by, bz, prevX, prevY, prevZ, rx, ry, rz, projID, arrowItemID)
				if targetPower > 0 {
					s.TriggerTargetHit(session, targetPower, math.Hypot(rx-startX, rz-startZ))
				}
				if shattered {
					consumedArrowOnHit = true
				}
				landX, landY, landZ = rx, ry, rz
				break
			}
		}
		prevX, prevY, prevZ = rx, ry, rz
	}

	s.EmitVibration(VibrationEvent{
		Dimension:          dim,
		Type:               GameEventProjectileLand,
		X:                  landX,
		Y:                  landY,
		Z:                  landZ,
		SourceEntityID:     snap.EntityID,
		ProjectileEntityID: projID,
		Player:             session,
		Sneaking:           session.IsSneaking(),
		BlockOrItemID:      arrowItemID,
	})

	if projID > 0 && s.entities != nil {
		if consumedArrowOnHit {
			if ent := s.entities.Get(projID); ent != nil {
				cp := ent.ChunkPos()
				s.entities.Remove(projID)
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayRemoveEntities, encodeRemoveEntitiesPacket(nil, []int32{projID}))
			}
		} else {
			// Arrow embedded in ground/block (or pierced through targets and landed) -> register for pickup!
			s.entities.Update(projID, func(e *world.Entity) {
				e.X = landX
				e.Y = landY
				e.Z = landZ
				e.VelocityX = 0
				e.VelocityY = 0
				e.VelocityZ = 0
				e.OnGround = true
			})
			arrowStack := world.NewNamedItemStack(arrowItemID, 1)
			mgr := s.rangedManager()
			mgr.mu.Lock()
			mgr.arrows[projID] = &GroundedArrowState{
				EntityID:   projID,
				Dimension:  dim,
				X:          landX,
				Y:          landY,
				Z:          landZ,
				Stack:      arrowStack,
				PotionType: potionType,
				PickupRule: pickupRule,
				OwnerID:    snap.EntityID,
			}
			mgr.mu.Unlock()
		}
	}
	return killedMobTypes
}

// GetSlotArrowPotionType returns the canonical potion ID stored on session's
// inventory slot (supporting `minecraft:tipped_arrow` as well as potion bottles).
func GetSlotArrowPotionType(session *PlayerSession, slot int) string {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return ""
	}
	if pot := GetSlotPotionType(session, slot); pot != "" {
		return pot
	}
	tr := getPotionMetaTracker(session)
	if tr == nil {
		return PotionWater
	}
	tr.mu.Lock()
	raw := tr.invPotions[slot]
	tr.mu.Unlock()
	if raw == "" {
		return PotionWater
	}
	return canonicalPotionID(raw)
}

func (s *Server) applyArrowPotionEffectsToPlayer(target *PlayerSession, arrowItemID, potionType string) {
	if s == nil || target == nil {
		return
	}
	switch canonicalItemName(arrowItemID) {
	case SpectralArrowItemID:
		s.ApplyPlayerEffect(target, NewStatusEffectInstance(EffectGlowing, SpectralGlowingTicks, 0))
	case TippedArrowItemID:
		if potionType == "" {
			return
		}
		for _, ef := range PotionEffects(potionType) {
			if def, ok := MobEffectByID(ef.ID); ok && def.Instantaneous {
				s.ApplyPlayerEffectScaled(target, ef, 1.0)
			} else {
				scaled := ef.Clone()
				scaled.Duration = ef.Duration / 8
				if scaled.Duration < 1 {
					scaled.Duration = 1
				}
				s.ApplyPlayerEffect(target, scaled)
			}
		}
	}
}

func (s *Server) applyArrowPotionEffectsToEntity(entityID int32, arrowItemID, potionType string) {
	if s == nil || entityID <= 0 {
		return
	}
	switch canonicalItemName(arrowItemID) {
	case SpectralArrowItemID:
		s.ApplyEntityEffectScaled(entityID, NewStatusEffectInstance(EffectGlowing, SpectralGlowingTicks, 0), 1.0)
	case TippedArrowItemID:
		if potionType == "" {
			return
		}
		for _, ef := range PotionEffects(potionType) {
			if def, ok := MobEffectByID(ef.ID); ok && def.Instantaneous {
				s.ApplyEntityEffectScaled(entityID, ef, 1.0)
			} else {
				s.ApplyEntityEffectScaled(entityID, ef, 0.125)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// 2. Crossbow Mechanics (Quick Charge, Multishot, Piercing, ChargedProjectiles Codec)
// ---------------------------------------------------------------------------

// CrossbowChargeDuration returns the number of ticks required to charge a
// `minecraft:crossbow` with `quickChargeLevel` (`minecraft:quick_charge` 0..3+):
// `max(0, 25 - 5 * quickChargeLevel)`.
func CrossbowChargeDuration(quickChargeLevel int) int {
	if quickChargeLevel < 0 {
		quickChargeLevel = 0
	}
	dur := CrossbowBaseChargeTicks - CrossbowQuickChargeStep*quickChargeLevel
	if dur < 0 {
		return 0
	}
	return dur
}

// EncodeChargedProjectilesComponent writes the protocol 775 payload of
// DataComponentChargedProjectiles (49): VarInt(len) + ItemStack[len].
func EncodeChargedProjectilesComponent(w *protocol.Writer, projs []ChargedProjectile) {
	w.VarInt(int32(len(projs)))
	for _, p := range projs {
		if p.Fireworks != nil {
			EncodeSlotWithFireworks(w, p.Stack, *p.Fireworks)
		} else if p.Stack.IsEmpty() || p.Stack.ResolvedItemID() <= 0 {
			w.VarInt(0)
		} else {
			w.VarInt(p.Stack.Count)
			w.VarInt(p.Stack.ResolvedItemID())
			w.VarInt(0)
			w.VarInt(0)
		}
	}
}

// DecodeChargedProjectilesComponent reads the protocol 775 payload of
// DataComponentChargedProjectiles (49).
func DecodeChargedProjectilesComponent(r *protocol.Reader) ([]ChargedProjectile, error) {
	count, err := r.VarInt()
	if err != nil {
		return nil, err
	}
	if count < 0 || count > 16 {
		return nil, fmt.Errorf("server: invalid charged projectile count %d", count)
	}
	out := make([]ChargedProjectile, 0, count)
	for i := int32(0); i < count; i++ {
		itemCount, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		if itemCount <= 0 {
			out = append(out, ChargedProjectile{})
			continue
		}
		itemID, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		addComp, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		remComp, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		cp := ChargedProjectile{Stack: world.NewItemStack(itemID, itemCount)}
		for a := int32(0); a < addComp; a++ {
			compID, err := r.VarInt()
			if err != nil {
				return nil, err
			}
			if compID == DataComponentFireworks {
				fw, err := DecodeFireworksComponent(r)
				if err != nil {
					return nil, err
				}
				cp.Fireworks = &fw
			}
		}
		for rm := int32(0); rm < remComp; rm++ {
			if _, err := r.VarInt(); err != nil {
				return nil, err
			}
		}
		out = append(out, cp)
	}
	return out, nil
}

// EncodeSlotWithChargedProjectiles writes a protocol 775 ItemStack carrying a
// `minecraft:charged_projectiles` (49) component.
func EncodeSlotWithChargedProjectiles(w *protocol.Writer, stack world.ItemStack, projs []ChargedProjectile) {
	if stack.IsEmpty() {
		w.VarInt(0)
		return
	}
	itemID := stack.ResolvedItemID()
	if itemID <= 0 {
		w.VarInt(0)
		return
	}
	if len(projs) == 0 {
		w.VarInt(stack.Count)
		w.VarInt(itemID)
		w.VarInt(0)
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	w.VarInt(1) // 1 added component
	w.VarInt(0) // 0 removed components
	w.VarInt(DataComponentChargedProjectiles)
	EncodeChargedProjectilesComponent(w, projs)
}

func (s *Server) findCrossbowAmmo(session *PlayerSession, hand int32) (ammoSlot int, ammoStack world.ItemStack) {
	if session == nil {
		return -1, world.ItemStack{}
	}
	otherHand := HandOffHand
	if hand == HandOffHand {
		otherHand = HandMain
	}
	otherSlot, otherStack := session.handSlotAndStack(otherHand)
	if isCrossbowHeldProjectile(otherStack) {
		return otherSlot, otherStack
	}
	for idx := world.HotbarContainerOffset; idx < world.HotbarContainerOffset+world.HotbarSlotCount; idx++ {
		st := session.InventorySlot(idx)
		if isCrossbowArrowProjectile(st) {
			return idx, st
		}
	}
	for idx := 9; idx < world.HotbarContainerOffset; idx++ {
		st := session.InventorySlot(idx)
		if isCrossbowArrowProjectile(st) {
			return idx, st
		}
	}
	for idx := 0; idx < 9; idx++ {
		st := session.InventorySlot(idx)
		if isCrossbowArrowProjectile(st) {
			return idx, st
		}
	}
	if session.Snapshot().GameMode == GameModeCreative {
		return -1, world.NewNamedItemStack("minecraft:arrow", 1)
	}
	return -1, world.ItemStack{}
}

// ReleaseCrossbowDraw handles releasing `use_item` while charging a
// `minecraft:crossbow`: if `drawTicks >= CrossbowChargeDuration(quickChargeLevel)`,
// loads the projectile(s) into `ChargedProjectiles`; if released early, aborts
// charging without consuming ammo.
func (s *Server) ReleaseCrossbowDraw(session *PlayerSession, hand int32, drawTicks int) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	slot, stack := session.handSlotAndStack(hand)
	if stack.IsEmpty() || canonicalItemName(stack.ResolvedID()) != CrossbowItemID {
		return false
	}
	if len(GetSlotChargedProjectiles(session, slot)) > 0 {
		return false
	}
	meta := GetSlotItemMeta(session, slot)
	reqTicks := CrossbowChargeDuration(meta.EnchantmentLevel("minecraft:quick_charge"))
	if drawTicks < reqTicks {
		return false
	}
	return s.LoadCrossbowProjectile(session, hand)
}

// UnloadCrossbow clears any charged projectiles from the crossbow in `slot` and
// syncs the updated slot to `session`.
func (s *Server) UnloadCrossbow(session *PlayerSession, slot int) bool {
	if s == nil || session == nil {
		return false
	}
	if len(GetSlotChargedProjectiles(session, slot)) == 0 {
		return false
	}
	ClearSlotChargedProjectiles(session, slot)
	if session.send != nil {
		stID := session.NextContainerStateID()
		_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, stID, slot, session.InventorySlot(slot)))
	}
	return true
}
