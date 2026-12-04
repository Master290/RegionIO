package server

import (
	"math"

	"regionio/internal/protocol"
	"regionio/internal/registry"
	"regionio/internal/world"
)

// ---------------------------------------------------------------------------
// 3. Trident Mechanics (Throw, Loyalty, Riptide, Channeling, Impaling)
// ---------------------------------------------------------------------------

// IsAquaticMobForImpaling reports whether `typeName` takes extra damage from
// the `minecraft:impaling` enchantment in vanilla 26.1.2 (all aquatic mobs).
func IsAquaticMobForImpaling(typeName string) bool {
	switch canonicalResourceName(typeName) {
	case MobTypeAxolotl,
		MobTypeCod,
		MobTypeDolphin,
		MobTypeDrowned,
		MobTypeElderGuardian,
		MobTypeGlowSquid,
		MobTypeGuardian,
		MobTypePufferfish,
		MobTypeSalmon,
		MobTypeSquid,
		MobTypeTadpole,
		MobTypeTropicalFish,
		MobTypeTurtle:
		return true
	default:
		return false
	}
}

// ImpalingDamageBonus returns the extra damage (`+2.5 * level`) dealt by a
// weapon with `minecraft:impaling` level `impalingLevel` against `targetType`
// (or any target in water/rain when `targetInWaterOrRain` is true).
func ImpalingDamageBonus(impalingLevel int, targetType string, targetInWaterOrRain bool) float32 {
	if impalingLevel <= 0 {
		return 0
	}
	if IsAquaticMobForImpaling(targetType) || targetInWaterOrRain {
		return float32(impalingLevel) * TridentImpalingBonusPerLvl
	}
	return 0
}

// CanUseRiptide reports whether `session` is currently in water, a bubble
// column, or exposed to rain/thunder, allowing a `minecraft:riptide` trident
// to launch the player.
func (s *Server) CanUseRiptide(session *PlayerSession) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)
	cache := s.DimensionChunks(dim)
	bx := int(math.Floor(snap.X))
	by := int(math.Floor(snap.Y))
	bz := int(math.Floor(snap.Z))
	if cache != nil {
		if isWaterOrBubbleOrWaterloggedAt(cache, bx, by, bz) || isWaterOrBubbleOrWaterloggedAt(cache, bx, by+1, bz) {
			return true
		}
	}
	if dim == world.DimensionOverworld && (s.IsRaining() || s.IsThundering()) {
		if cache == nil || isSkyExposedAt(cache, bx, by+1, bz) {
			return true
		}
	}
	return false
}

func isSkyExposedAt(cache *world.Cache, bx, by, bz int) bool {
	if cache == nil {
		return true
	}
	maxY := world.MinY + world.WorldHeight - 1
	for y := by; y <= maxY; y++ {
		st := cache.GetBlock(bx, y, bz)
		if st != world.StateAir && !isPassableBlock(st) {
			return false
		}
	}
	return true
}

// TridentRiptideLaunchSpeed returns the launch speed for a `minecraft:riptide`
// trident at level `riptideLevel` (`3.0 * (1 + level) / 4.0`: `1.5`, `2.25`, `3.0`).
func TridentRiptideLaunchSpeed(riptideLevel int) float64 {
	if riptideLevel <= 0 {
		return 0
	}
	return 3.0 * float64(1+riptideLevel) / 4.0
}

// ExecuteRiptideLaunch launches `session` along their look vector using a
// `minecraft:riptide` trident in `slot`, sending `PlaySetEntityMotion`,
// broadcasting `minecraft:item.trident.riptide_1..3`, applying 1 durability wear,
// and executing a spin-attack sweep along the launch path.
func (s *Server) ExecuteRiptideLaunch(session *PlayerSession, slot int, riptideLevel int) bool {
	if s == nil || session == nil || riptideLevel <= 0 || !s.CanUseRiptide(session) {
		return false
	}
	snap := session.Snapshot()
	speed := TridentRiptideLaunchSpeed(riptideLevel)
	lx, ly, lz := ElytraLookVector(snap.Yaw, snap.Pitch)
	vx, vy, vz := lx*speed, ly*speed, lz*speed

	if session.send != nil {
		_ = session.send(protocol.PlaySetEntityMotion, EncodeSetEntityMotionPacket(snap.EntityID, vx, vy, vz))
	}

	meta := GetSlotItemMeta(session, slot)
	impaling := meta.EnchantmentLevel("minecraft:impaling")

	if snap.GameMode == GameModeSurvival || snap.GameMode == GameModeAdventure {
		s.DamagePlayerItem(session, slot, 1)
	}
	s.RecordItemUsed(session, TridentItemID, 1)

	soundName := "minecraft:item.trident.riptide_1"
	if riptideLevel == 2 {
		soundName = "minecraft:item.trident.riptide_2"
	} else if riptideLevel >= 3 {
		soundName = "minecraft:item.trident.riptide_3"
	}
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(snap.Dimension, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(soundName, SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))

	if ds := s.playerDrawState(session); ds != nil {
		ds.mu.Lock()
		ds.riptideTicks = TridentRiptideSpinTicks
		ds.riptideImpaling = impaling
		ds.mu.Unlock()
	}

	// Perform immediate spin-attack check along the Riptide dash vector.
	s.executeRiptideSpinSweep(session, snap.X, snap.Y, snap.Z, vx, vy, vz, impaling)
	return true
}

func (s *Server) executeRiptideSpinSweep(session *PlayerSession, startX, startY, startZ, vx, vy, vz float64, impalingLevel int) {
	if s == nil || s.entities == nil || session == nil {
		return
	}
	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)
	cx := int32(int64(math.Floor(startX)) >> 4)
	cz := int32(int64(math.Floor(startZ)) >> 4)
	nearby := s.entities.AppendInChunkRange(nil, cx, cz, 1)
	for i := range nearby {
		ent := &nearby[i]
		if ent.ID == snap.EntityID || ent.IsItem() || ent.IsExperienceOrb() || IsHangingEntity(ent.TypeName) {
			continue
		}
		if ent.EffectiveDimension() != dim {
			continue
		}
		// Check if entity is within the Riptide dash path.
		for step := 0; step <= 4; step++ {
			t := float64(step) * 0.25
			px := startX + vx*t
			py := startY + vy*t
			pz := startZ + vz*t
			if math.Abs(ent.X-px) <= 1.2 && math.Abs(ent.Y-py) <= 2.0 && math.Abs(ent.Z-pz) <= 1.2 {
				dmg := TridentMeleeBaseDamage + ImpalingDamageBonus(impalingLevel, ent.TypeName, true)
				s.applyDamageToMob(ent, dmg, session, BaseKnockbackStrength, false, true)
				break
			}
		}
	}
}

// ThrowTrident throws or Riptide-launches a `minecraft:trident` held in `hand`
// after `chargeTicks` of draw time.
func (s *Server) ThrowTrident(session *PlayerSession, hand int32, chargeTicks int) (int32, bool) {
	if s == nil || session == nil || session.IsDead() {
		return 0, false
	}
	slot, stack := session.handSlotAndStack(hand)
	if stack.IsEmpty() || canonicalItemName(stack.ResolvedID()) != TridentItemID {
		return 0, false
	}
	if chargeTicks < TridentMinChargeTicks {
		return 0, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return 0, false
	}

	meta := GetSlotItemMeta(session, slot)
	riptideLevel := meta.EnchantmentLevel("minecraft:riptide")
	if riptideLevel > 0 {
		if s.ExecuteRiptideLaunch(session, slot, riptideLevel) {
			return snap.EntityID, true
		}
		return 0, false
	}

	loyaltyLevel := meta.EnchantmentLevel("minecraft:loyalty")
	hasChanneling := meta.EnchantmentLevel("minecraft:channeling") > 0
	impalingLevel := meta.EnchantmentLevel("minecraft:impaling")

	// Apply 1 durability wear before removing the thrown trident stack from the player's hand.
	tridentStack := world.NewNamedItemStack(TridentItemID, 1)
	tridentMeta := meta.Clone()
	if snap.GameMode == GameModeSurvival || snap.GameMode == GameModeAdventure {
		broken := s.DamagePlayerItem(session, slot, 1)
		tridentMeta = GetSlotItemMeta(session, slot).Clone()
		SetSlotItemMeta(session, slot, ItemMeta{})
		if !broken {
			var remaining world.ItemStack
			if stack.Count > 1 {
				remaining = world.NewItemStack(stack.ResolvedItemID(), stack.Count-1)
			}
			session.SetInventorySlot(slot, remaining)
			if session.send != nil {
				stID := session.NextContainerStateID()
				_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, stID, slot, remaining))
			}
		}
	}

	s.RecordItemUsed(session, TridentItemID, 1)
	vx, vy, vz := ComputeProjectileShootVector(snap.Yaw, snap.Pitch, TridentThrowVelocity, 1.0, nil)
	dim := world.NormalizeDimension(snap.Dimension)

	var tridentID int32 = -1
	if s.entities != nil {
		typeID := registry.EntityTypeIndex(EntityTypeTrident)
		if typeID < 0 {
			typeID = EntityTypeArrowID
		}
		tridentID = s.entities.Add(&world.Entity{
			TypeID:    typeID,
			TypeName:  EntityTypeTrident,
			Dimension: dim,
			X:         snap.X,
			Y:         snap.Y + 1.5,
			Z:         snap.Z,
			Yaw:       snap.Yaw,
			Pitch:     snap.Pitch,
			VelocityX: clampVelocityShort(vx),
			VelocityY: clampVelocityShort(vy),
			VelocityZ: clampVelocityShort(vz),
		})
		if ent := s.entities.Get(tridentID); ent != nil {
			cp := ent.ChunkPos()
			s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, ent))
		}
	}

	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:item.trident.throw", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))

	landX, landY, landZ, hitEntity := s.resolveTridentTrajectory(
		session,
		tridentID,
		snap.Yaw,
		snap.Pitch,
		impalingLevel,
		hasChanneling,
		32.0,
	)

	if tridentID > 0 && s.entities != nil {
		s.entities.Update(tridentID, func(e *world.Entity) {
			e.X = landX
			e.Y = landY
			e.Z = landZ
			e.VelocityX = 0
			e.VelocityY = 0
			e.VelocityZ = 0
			e.OnGround = true
		})
		mgr := s.rangedManager()
		mgr.mu.Lock()
		mgr.tridents[tridentID] = &ThrownTridentState{
			EntityID:      tridentID,
			Owner:         session,
			Dimension:     dim,
			X:             landX,
			Y:             landY,
			Z:             landZ,
			Stack:         tridentStack,
			Meta:          tridentMeta,
			OriginalSlot:  slot,
			LoyaltyLevel:  loyaltyLevel,
			Channeling:    hasChanneling,
			ImpalingLevel: impalingLevel,
			Grounded:      true,
			Returning:     loyaltyLevel > 0,
			DealtDamage:   hitEntity,
		}
		mgr.mu.Unlock()
	}

	return tridentID, true
}

func (s *Server) resolveTridentTrajectory(
	session *PlayerSession,
	tridentID int32,
	yaw, pitch float32,
	impalingLevel int,
	hasChanneling bool,
	maxRange float64,
) (landX, landY, landZ float64, hitAnyEntity bool) {
	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)
	startX, startY, startZ := snap.X, snap.Y+1.5, snap.Z
	projID := tridentID
	if projID == 0 {
		projID = -1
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
		BlockOrItemID:      TridentItemID,
	})

	lx, ly, lz := ElytraLookVector(yaw, pitch)
	landX = startX + lx*maxRange
	landY = startY + ly*maxRange
	landZ = startZ + lz*maxRange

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

		// 1. Check online players.
		for _, targetPlayer := range s.onlinePlayersSnapshot() {
			if targetPlayer == nil || targetPlayer == session || targetPlayer.IsDead() {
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
				hitAnyEntity = true
				landX, landY, landZ = rx, ry, rz
				if !s.DeflectArrowFromSource(targetPlayer, projID, TridentThrownBaseDamage, snap.X, snap.Z, true, 0) {
					inWaterOrRain := s.CanUseRiptide(targetPlayer)
					dmg := TridentThrownBaseDamage + ImpalingDamageBonus(impalingLevel, "minecraft:player", inWaterOrRain)
					s.DamagePlayerWithArmorBypassShield(targetPlayer, dmg, "trident")
					s.TriggerThrownTridentHit(session, false)
					if hasChanneling {
						s.tryStrikeChannelingLightningOnEntity(session, dim, tSnap.X, tSnap.Y, tSnap.Z, 0, "minecraft:player")
					}
				}
				break
			}
		}
		if hitAnyEntity {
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
				if ent.ID == snap.EntityID || ent.ID == projID || ent.IsItem() || ent.IsExperienceOrb() ||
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
					hitAnyEntity = true
					landX, landY, landZ = rx, ry, rz
					if canonEntType == EntityTypeShulkerBullet {
						s.DestroyShulkerBullet(ent.ID)
						break
					}
					if canonEntType == EntityTypeFireball {
						s.DeflectGhastFireballByProjectile2612(ent.ID, session, lx, ly, lz)
						break
					}
					if ent.TypeName == EntityTypeArmorStand {
						s.DamageArmorStand(ent.ID, TridentThrownBaseDamage, "trident", session)
						break
					}
					if IsVehicleEntity(ent.TypeName) {
						s.DamageVehicle(ent.ID, TridentThrownBaseDamage, session)
						break
					}
					normType := canonicalResourceName(ent.TypeName)
					if normType == MobTypeEnderman {
						s.TryEndermanDodgeProjectile(ent.ID, "minecraft:trident", nil)
						break
					}
					if normType == MobTypeShulker && s.IsShulkerClosed(ent.ID) {
						// ThrownTrident extends AbstractArrow -> 0 damage when Shulker isClosed()!
						cp := ent.ChunkPos()
						s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
							EncodeSoundPacket(SoundShulkerHurtClosed, SoundSourceHostile, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))
						break
					}
					inWaterOrRain := s.IsEntityInWaterOrRainAt(dim, ent.X, ent.Y, ent.Z)
					dmg := TridentThrownBaseDamage + ImpalingDamageBonus(impalingLevel, normType, inWaterOrRain)
					switch ent.TypeName {
					case MobTypeWither:
						s.DamageWither(ent.ID, dmg, session, true)
					case MobTypeEnderDragon:
						s.DamageEnderDragon(ent.ID, dmg, session, true)
					default:
						s.applyDamageToMob(ent, dmg, session, 0.3, false, true)
					}

					tcx := int32(int64(math.Floor(ent.X)) >> 4)
					tcz := int32(int64(math.Floor(ent.Z)) >> 4)
					s.BroadcastDimensionChunk(dim, tcx, tcz, PlaySoundPacketID,
						EncodeSoundPacket("minecraft:item.trident.hit", SoundSourcePlayers, ent.X, ent.Y, ent.Z, 1.0, 1.0, 0))

					struckVillager := false
					if hasChanneling {
						struckVillager = s.tryStrikeChannelingLightningOnEntity(session, dim, ent.X, ent.Y, ent.Z, ent.ID, normType)
					}
					s.TriggerThrownTridentHit(session, struckVillager)
					break
				}
			}
			if hitAnyEntity {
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
			if !isPassableBlock(hitState) && !isFluidProjectilePassable2612(hitState) {
				_, targetPower := s.OnProjectileBlockImpact(dim, bx, by, bz, prevX, prevY, prevZ, rx, ry, rz, projID, TridentItemID)
				if targetPower > 0 {
					s.TriggerTargetHit(session, targetPower, math.Hypot(rx-startX, rz-startZ))
				}
				if hasChanneling && world.BlockName(hitState) == "minecraft:lightning_rod" && s.IsThundering() && isSkyExposedAt(cache, bx, by+1, bz) {
					s.strikeChannelingLightningOnRod(session, dim, bx, by, bz)
				}
				bcx := int32(bx >> 4)
				bcz := int32(bz >> 4)
				s.BroadcastDimensionChunk(dim, bcx, bcz, PlaySoundPacketID,
					EncodeSoundPacket("minecraft:item.trident.hit_ground", SoundSourcePlayers, rx, ry, rz, 1.0, 1.0, 0))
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
		BlockOrItemID:      TridentItemID,
	})
	return landX, landY, landZ, hitAnyEntity
}

// IsEntityInWaterOrRainAt reports whether coordinates (x, y, z) in dim are
// inside water/bubble column or exposed to Overworld rain/thunder.
func (s *Server) IsEntityInWaterOrRainAt(dim string, x, y, z float64) bool {
	if s == nil {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	bx := int(math.Floor(x))
	by := int(math.Floor(y))
	bz := int(math.Floor(z))
	if cache != nil && (isWaterOrBubbleOrWaterloggedAt(cache, bx, by, bz) || isWaterOrBubbleOrWaterloggedAt(cache, bx, by+1, bz)) {
		return true
	}
	if normDim == world.DimensionOverworld && (s.IsRaining() || s.IsThundering()) {
		if cache == nil || isSkyExposedAt(cache, bx, by+1, bz) {
			return true
		}
	}
	return false
}

func (s *Server) tryStrikeChannelingLightningOnEntity(
	session *PlayerSession,
	dim string,
	x, y, z float64,
	targetEntityID int32,
	targetType string,
) (struckVillager bool) {
	if s == nil || !s.IsThundering() {
		return false
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	bx, by, bz := int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z))
	if cache != nil && !isSkyExposedAt(cache, bx, by+1, bz) {
		return false
	}

	boltID, sx, sy, sz, redirected := s.SpawnLightningBolt(normDim, x, y, z, nil)
	if boltID <= 0 {
		return false
	}
	cx := int32(int64(math.Floor(sx)) >> 4)
	cz := int32(int64(math.Floor(sz)) >> 4)
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:item.trident.thunder", SoundSourcePlayers, sx, sy, sz, 5.0, 1.0, 0))

	normTarget := canonicalResourceName(targetType)
	if redirected {
		if normTarget == MobTypeVillager {
			s.TriggerLightningStrike(session, true, true, false)
		}
		return false
	}

	if targetEntityID > 0 && s.entities != nil {
		switch normTarget {
		case MobTypeVillager:
			struckVillager = true
			_, _ = s.OnVillagerStruckByLightning(targetEntityID)
		case MobTypePig:
			if s.Difficulty() != DifficultyPeaceful {
				if ent := s.entities.Get(targetEntityID); ent != nil {
					px, py, pz := ent.X, ent.Y, ent.Z
					s.entities.Remove(targetEntityID)
					s.BroadcastDimensionChunk(normDim, cx, cz, protocol.PlayRemoveEntities, encodeRemoveEntitiesPacket(nil, []int32{targetEntityID}))
					_, _ = s.SpawnMobInDimension(normDim, px, py, pz, MobTypeZombifiedPiglin)
				}
			}
		case MobTypeCreeper:
			_ = s.ChargeCreepersNearLightning(normDim, sx, sy, sz)
		default:
			if ent := s.entities.Get(targetEntityID); ent != nil {
				s.applyDamageToMob(ent, ChannelingLightningDamage, session, 0, false, false)
			}
		}
	}
	return struckVillager
}

func (s *Server) strikeChannelingLightningOnRod(session *PlayerSession, dim string, bx, by, bz int) {
	normDim := world.NormalizeDimension(dim)
	sx := float64(bx) + 0.5
	sy := float64(by + 1)
	sz := float64(bz) + 0.5
	boltID, _, _, _, _ := s.SpawnLightningBolt(normDim, sx, sy, sz, nil)
	if boltID <= 0 {
		return
	}
	cx := int32(bx >> 4)
	cz := int32(bz >> 4)
	s.BroadcastDimensionChunk(normDim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:item.trident.thunder", SoundSourcePlayers, sx, sy, sz, 5.0, 1.0, 0))

	villagerNearby := false
	if s.entities != nil {
		nearby := s.entities.AppendInChunkRange(nil, cx, cz, 1)
		for i := range nearby {
			ent := &nearby[i]
			if canonicalResourceName(ent.TypeName) == MobTypeVillager &&
				math.Hypot(ent.X-sx, ent.Z-sz) <= 16.0 {
				villagerNearby = true
				break
			}
		}
	}
	s.TriggerLightningStrike(session, true, villagerNearby, false)
}

// ThrownTridentByID returns a copy of the ThrownTridentState for entityID if present.
func (s *Server) ThrownTridentByID(entityID int32) (ThrownTridentState, bool) {
	if s == nil || entityID <= 0 {
		return ThrownTridentState{}, false
	}
	mgr := s.rangedManager()
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	tr, ok := mgr.tridents[entityID]
	if !ok || tr == nil {
		return ThrownTridentState{}, false
	}
	copySt := *tr
	copySt.Meta = tr.Meta.Clone()
	return copySt, true
}

// ReturnThrownTrident returns the thrown trident with `tridentEntityID` to its
// owner's inventory (preferring `OriginalSlot` if empty), preserves its
// `ItemMeta` (durability and enchantments), broadcasts `PlayTakeItemEntity`,
// `PlayRemoveEntities`, and `minecraft:item.trident.return`.
func (s *Server) ReturnThrownTrident(tridentEntityID int32) bool {
	if s == nil || tridentEntityID <= 0 {
		return false
	}
	mgr := s.rangedManager()
	mgr.mu.Lock()
	tr, ok := mgr.tridents[tridentEntityID]
	if !ok || tr == nil || tr.Owner == nil || tr.Owner.IsDead() {
		mgr.mu.Unlock()
		return false
	}
	owner := tr.Owner
	snap := owner.Snapshot()
	if snap.GameMode == GameModeSpectator {
		mgr.mu.Unlock()
		return false
	}
	trCopy := *tr
	trCopy.Meta = tr.Meta.Clone()
	delete(mgr.tridents, tridentEntityID)
	mgr.mu.Unlock()

	targetSlot := -1
	if snap.GameMode != GameModeCreative {
		if trCopy.OriginalSlot >= 0 && trCopy.OriginalSlot < world.PlayerInventorySlots && owner.InventorySlot(trCopy.OriginalSlot).IsEmpty() {
			targetSlot = trCopy.OriginalSlot
			owner.SetInventorySlot(targetSlot, trCopy.Stack)
			SetSlotItemMeta(owner, targetSlot, trCopy.Meta)
		} else {
			added, slots := owner.AddItemToInventory(trCopy.Stack)
			if added > 0 && len(slots) > 0 {
				targetSlot = slots[0]
				SetSlotItemMeta(owner, targetSlot, trCopy.Meta)
			}
		}
	}

	dim := world.NormalizeDimension(snap.Dimension)
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)

	s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlayTakeItemEntity,
		EncodeTakeItemEntity(tridentEntityID, snap.EntityID, 1))
	if s.entities != nil {
		s.entities.Remove(tridentEntityID)
	}
	s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlayRemoveEntities,
		encodeRemoveEntitiesPacket(nil, []int32{tridentEntityID}))
	s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:item.trident.return", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))

	if targetSlot >= 0 && owner.send != nil {
		stID := owner.NextContainerStateID()
		_ = owner.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, stID, targetSlot, owner.InventorySlot(targetSlot)))
	}
	return true
}

// TickThrownTridents advances all Loyalty-returning tridents toward their
// owners and returns them upon arrival.
func (s *Server) TickThrownTridents() {
	if s == nil {
		return
	}
	mgr := s.rangedManager()
	mgr.mu.Lock()
	ids := make([]int32, 0, len(mgr.tridents))
	for id, tr := range mgr.tridents {
		if tr != nil && tr.Returning && tr.LoyaltyLevel > 0 {
			ids = append(ids, id)
		}
	}
	mgr.mu.Unlock()

	for _, id := range ids {
		mgr.mu.Lock()
		tr := mgr.tridents[id]
		if tr == nil || !tr.Returning || tr.Owner == nil || tr.Owner.IsDead() {
			mgr.mu.Unlock()
			continue
		}
		owner := tr.Owner
		oSnap := owner.Snapshot()
		if oSnap.GameMode == GameModeSpectator {
			mgr.mu.Unlock()
			continue
		}
		targetX, targetY, targetZ := oSnap.X, oSnap.Y+1.0, oSnap.Z
		dx := targetX - tr.X
		dy := targetY - tr.Y
		dz := targetZ - tr.Z
		dist := math.Sqrt(dx*dx + dy*dy + dz*dz)
		stepSpeed := TridentLoyaltyReturnStep * float64(tr.LoyaltyLevel)
		tr.ReturnTicks++

		if dist <= stepSpeed || dist <= 1.5 || tr.ReturnTicks >= 40 {
			mgr.mu.Unlock()
			s.ReturnThrownTrident(id)
			continue
		}

		vx := (dx / dist) * stepSpeed
		vy := (dy / dist) * stepSpeed
		vz := (dz / dist) * stepSpeed
		tr.X += vx
		tr.Y += vy
		tr.Z += vz
		tr.VX, tr.VY, tr.VZ = vx, vy, vz
		nx, ny, nz, dim := tr.X, tr.Y, tr.Z, tr.Dimension
		mgr.mu.Unlock()

		if s.entities != nil {
			s.entities.Update(id, func(e *world.Entity) {
				e.X = nx
				e.Y = ny
				e.Z = nz
				e.VelocityX = clampVelocityShort(vx)
				e.VelocityY = clampVelocityShort(vy)
				e.VelocityZ = clampVelocityShort(vz)
			})
			if ent := s.entities.Get(id); ent != nil {
				cp := ent.ChunkPos()
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayTeleportEntity, encodeTeleportEntityPacket(nil, ent))
				s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEntityMotion, EncodeSetEntityMotionPacket(id, vx, vy, vz))
			}
		}
	}
}
