// Special survival item mechanics: projectiles (bow/trident/throwables),
// fluid buckets and bubble columns, Totem of Undying, Spyglass, Goat Horn,
// milk/thrown potions, bundles, brush excavation, and written/writable books.
package server

import (
	"math"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// UseProjectileItem handles starting a bow/trident draw or immediately throwing
// a throwable projectile (snowball, egg, ender pearl, wind charge) on serverbound
// use_item. It also emits projectile vibrations for charged crossbows and
// aerial firework rockets before HandleUseItemPacket processes them.
func (s *Server) UseProjectileItem(session *PlayerSession, hand int32) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	slot, stack := session.handSlotAndStack(hand)
	if stack.IsEmpty() {
		return false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return false
	}
	itemID := canonicalItemName(stack.ResolvedID())

	if IsBoatItem(itemID) {
		if _, placed := s.UseBoatItemInAir(session, hand); placed {
			return true
		}
	}

	switch itemID {
	case "minecraft:bucket":
		if _, ok := s.UseEmptyBucketInAir(session, hand); ok {
			return true
		}
		return false

	case GoatHornItemID:
		if s.UseGoatHornItem(session, hand, "") {
			s.RecordItemUsed(session, itemID, 1)
			return true
		}
		return false

	case WindChargeItemID:
		if chargeID, used := s.UseWindChargeItem(session, hand); used {
			s.RecordItemUsed(session, itemID, 1)
			s.EmitVibration(VibrationEvent{
				Dimension:          snap.Dimension,
				Type:               GameEventProjectileShoot,
				X:                  snap.X,
				Y:                  snap.Y + 1.5,
				Z:                  snap.Z,
				SourceEntityID:     snap.EntityID,
				ProjectileEntityID: chargeID,
				Player:             session,
				Sneaking:           session.IsSneaking(),
				BlockOrItemID:      WindChargeItemID,
			})
			return true
		}
		return false

	case "minecraft:snowball", "minecraft:egg", "minecraft:ender_pearl":
		if itemID == "minecraft:ender_pearl" && session.IsItemOnCooldown("minecraft:ender_pearl") {
			return false
		}
		if !s.consumeHandItemOne(session, hand) {
			return false
		}
		if itemID == "minecraft:ender_pearl" {
			session.SetItemCooldown("minecraft:ender_pearl", 20)
			if session.send != nil {
				_ = session.send(protocol.PlayCooldown, EncodeCooldownPacket("minecraft:ender_pearl", 20))
			}
		}
		s.RecordItemUsed(session, itemID, 1)
		cause := "thrown"
		if itemID == "minecraft:Snowball" || itemID == "minecraft:snowball" {
			cause = "snowball"
		}
		s.traceAndResolveProjectileShot(session, -1, itemID, 0.0, cause, 24.0)
		return true

	case "minecraft:bow", "minecraft:trident":
		s.StartDrawingRangedWeapon(session, hand)
		return false

	case CrossbowItemID:
		charged := GetSlotChargedProjectiles(session, slot)
		if len(charged) > 0 {
			projItemID := canonicalItemName(charged[0].Stack.ResolvedID())
			if projItemID == FireworkRocketItemID {
				s.EmitVibration(VibrationEvent{
					Dimension:          snap.Dimension,
					Type:               GameEventProjectileShoot,
					X:                  snap.X,
					Y:                  snap.Y + 1.5,
					Z:                  snap.Z,
					SourceEntityID:     snap.EntityID,
					ProjectileEntityID: -1,
					Player:             session,
					Sneaking:           session.IsSneaking(),
					BlockOrItemID:      FireworkRocketItemID,
				})
			}
		} else {
			s.StartDrawingRangedWeapon(session, hand)
		}
		return false

	case FireworkRocketItemID:
		if session.IsFallFlying() {
			s.EmitVibration(VibrationEvent{
				Dimension:          snap.Dimension,
				Type:               GameEventProjectileShoot,
				X:                  snap.X,
				Y:                  snap.Y,
				Z:                  snap.Z,
				SourceEntityID:     snap.EntityID,
				ProjectileEntityID: -1,
				Player:             session,
				Sneaking:           session.IsSneaking(),
				BlockOrItemID:      FireworkRocketItemID,
			})
		}
		return false
	}
	return false
}

// ReleaseProjectileWeapon handles PlayerActionReleaseUseItem for a drawn bow,
// trident, or progressively charged crossbow, consuming ammo/durability as
// appropriate, resolving projectile trajectories, and emitting vibrations.
func (s *Server) ReleaseProjectileWeapon(session *PlayerSession) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	st := getSurvivalState(session)
	var weapon string
	var hand int32
	if st != nil {
		st.mu.Lock()
		weapon = st.drawingWeapon
		hand = st.drawingHand
		st.drawingWeapon = ""
		st.mu.Unlock()
	}

	var (
		drawTicks       int
		explicitlyTimed bool
	)
	if ds := s.playerDrawState(session); ds != nil {
		ds.mu.Lock()
		if ds.active {
			if weapon == "" {
				weapon = ds.weapon
				hand = ds.hand
			}
			drawTicks = ds.drawTicks
			explicitlyTimed = ds.explicitlyTimed
		} else if ds.explicitlyTimed {
			drawTicks = ds.drawTicks
			explicitlyTimed = true
		}
		ds.active = false
		ds.weapon = ""
		ds.drawTicks = 0
		ds.explicitlyTimed = false
		ds.mu.Unlock()
	}

	_, stack := session.handSlotAndStack(hand)
	itemID := canonicalItemName(stack.ResolvedID())
	if itemID != BowItemID && itemID != TridentItemID && itemID != CrossbowItemID {
		_, stack = session.handSlotAndStack(HandMain)
		itemID = canonicalItemName(stack.ResolvedID())
		if itemID == BowItemID || itemID == TridentItemID || itemID == CrossbowItemID {
			hand = HandMain
		} else {
			_, stack = session.handSlotAndStack(HandOffHand)
			itemID = canonicalItemName(stack.ResolvedID())
			if itemID == BowItemID || itemID == TridentItemID || itemID == CrossbowItemID {
				hand = HandOffHand
			}
		}
	}
	if weapon == "" && (itemID == BowItemID || itemID == TridentItemID || itemID == CrossbowItemID) {
		weapon = itemID
	}
	if stack.IsEmpty() || canonicalItemName(stack.ResolvedID()) != weapon {
		return false
	}

	switch weapon {
	case CrossbowItemID:
		if !explicitlyTimed && drawTicks <= 0 {
			drawTicks = CrossbowBaseChargeTicks
		}
		return s.ReleaseCrossbowDraw(session, hand, drawTicks)

	case BowItemID:
		if !explicitlyTimed && drawTicks <= 0 {
			drawTicks = BowFullChargeTicks
		}
		_, ok := s.ShootBow(session, hand, drawTicks, nil)
		return ok

	case TridentItemID:
		if !explicitlyTimed && drawTicks <= 0 {
			drawTicks = TridentMinChargeTicks
		}
		_, ok := s.ThrowTrident(session, hand, drawTicks)
		return ok
	}
	return false
}

func (s *Server) traceAndResolveProjectileShot(
	session *PlayerSession,
	projID int32,
	itemID string,
	damage float32,
	cause string,
	maxRange float64,
) {
	if s == nil || session == nil {
		return
	}
	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)
	startX, startY, startZ := snap.X, snap.Y+1.5, snap.Z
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
		BlockOrItemID:      itemID,
	})

	lx, ly, lz := ElytraLookVector(snap.Yaw, snap.Pitch)
	landX := startX + lx*maxRange
	landY := startY + ly*maxRange
	landZ := startZ + lz*maxRange

	cache := s.DimensionChunks(dim)
	steps := int(maxRange * 2.0)
	if steps < 1 {
		steps = 1
	}
	for step := 1; step <= steps; step++ {
		dist := float64(step) * 0.5
		rx := startX + lx*dist
		ry := startY + ly*dist
		rz := startZ + lz*dist

		if s.entities != nil {
			cx := int32(int64(math.Floor(rx)) >> 4)
			cz := int32(int64(math.Floor(rz)) >> 4)
			nearby := s.entities.AppendInChunkRange(nil, cx, cz, 1)
			hitEntity := false
			for i := range nearby {
				ent := &nearby[i]
				if ent.ID == snap.EntityID || ent.ID == projID || ent.IsItem() || ent.IsExperienceOrb() ||
					ent.TypeName == EntityTypeFireworkRocket || IsHangingEntity(ent.TypeName) {
					continue
				}
				if ent.EffectiveDimension() != dim {
					continue
				}
				if math.Abs(ent.X-rx) <= 0.8 && ry >= ent.Y-0.5 && ry <= ent.Y+2.0 && math.Abs(ent.Z-rz) <= 0.8 {
					if canonicalResourceName(ent.TypeName) == EntityTypeShulkerBullet {
						s.DestroyShulkerBullet(ent.ID)
						hitEntity = true
						break
					}
					if ent.TypeName == EntityTypeArmorStand {
						dmg := damage
						if dmg <= 0 {
							dmg = 1.0
						}
						s.DamageArmorStand(ent.ID, dmg, cause, session)
						hitEntity = true
						break
					}
					if IsVehicleEntity(ent.TypeName) {
						dmg := damage
						if dmg <= 0 {
							dmg = 1.0
						}
						s.DamageVehicle(ent.ID, dmg, session)
						hitEntity = true
						break
					}
					if damage > 0 {
						switch ent.TypeName {
						case MobTypeWither:
							s.DamageWither(ent.ID, damage, session, true)
						case MobTypeEnderDragon:
							s.DamageEnderDragon(ent.ID, damage, session, true)
						default:
							s.applyDamageToMob(ent, damage, session, 0.3, false, false)
						}
					}
					hitEntity = true
					break
				}
			}
			if hitEntity {
				landX, landY, landZ = rx, ry, rz
				break
			}
		}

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
			if IsCampfireBlock(hitState) && itemID == "minecraft:arrow" && s.PlayerFireTicks(session) > 0 {
				s.TryIgniteCampfireWithProjectile(dim, bx, by, bz, true)
			}
			if IsDecoratedPotBlock(hitState) && s.ProjectilesCanBreakBlocks() {
				s.HitDecoratedPotWithProjectile(dim, bx, by, bz, projID)
				landX, landY, landZ = rx, ry, rz
				break
			}
			if world.BlockName(hitState) == "minecraft:chorus_flower" && s.ProjectilesCanBreakBlocks() {
				if valid, lc := cache.SetBlockWithLight(bx, by, bz, world.StateAir); valid {
					s.BroadcastDimensionBlocks(dim, []world.BlockChange{
						{Pos: world.BlockPos{X: bx, Y: by, Z: bz}, OldState: hitState, NewState: world.StateAir},
					}, lc)
					if s.DoTileDrops() {
						if drop := world.NewNamedItemStack("minecraft:chorus_flower", 1); !drop.IsEmpty() {
							s.SpawnItemEntityInDimension(dim, float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, drop)
						}
					}
				}
				landX, landY, landZ = rx, ry, rz
				break
			}
			if !isPassableBlock(hitState) {
				landX, landY, landZ = rx, ry, rz
				break
			}
		}
	}

	if itemID == "minecraft:ender_pearl" && !(session.IsDead() && s.EnderPearlsVanishOnDeath()) {
		if _, travelled := s.CheckEnderPearlGateway(session, dim, landX, landY, landZ); !travelled {
			_ = s.TeleportPlayer(session, landX, landY, landZ, snap.Yaw, snap.Pitch)
			if snap.GameMode != GameModeCreative && snap.GameMode != GameModeSpectator {
				s.DamagePlayerWithEffects(session, 5.0, "fall")
			}
		}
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
		BlockOrItemID:      itemID,
	})
}

var bucketFaceOffsets = [6][3]int{
	{0, -1, 0}, {0, 1, 0}, {0, 0, -1}, {0, 0, 1}, {-1, 0, 0}, {1, 0, 0},
}

func isWaterOrBubbleOrWaterloggedState(st uint16) bool {
	if st == world.StateAir {
		return false
	}
	if st == world.StateWater || world.IsBubbleColumnBlock(st) || world.IsWaterlogged(st) {
		return true
	}
	if kind, _, _, _, _, ok := world.ClassifyFluidState(st); ok && kind == world.FluidWater {
		return true
	}
	return false
}

func isWaterOrBubbleOrWaterloggedAt(cache *world.Cache, x, y, z int) bool {
	if cache == nil || y < world.MinY || y >= world.MinY+world.WorldHeight {
		return false
	}
	return isWaterOrBubbleOrWaterloggedState(cache.GetBlock(x, y, z))
}

// StepPlayerFluidAndBubbleColumn checks whether session is inside a
// `minecraft:bubble_column`, `minecraft:water`, or a `waterlogged="true"` block:
//   - In `minecraft:bubble_column`: computes updated velocity via
//     `cache.BubbleColumnVelocityAt`, resets `FallDistance` to `0`, extinguishes
//     player fire ticks, and sends `PlaySetEntityMotion` to session.
//   - In `water` or `waterlogged="true"` block: resets `FallDistance` to `0`
//     and extinguishes player fire ticks (or evaporates waterlogged water in
//     ultrawarm dimensions such as the Nether).
func (s *Server) StepPlayerFluidAndBubbleColumn(session *PlayerSession) (vx, vy, vz float64, inBubbleColumn, inWater bool) {
	if s == nil || session == nil {
		return 0, 0, 0, false, false
	}
	session.mu.RLock()
	health := session.health
	gm := session.gameMode
	px, py, pz := session.position[0], session.position[1], session.position[2]
	send := session.send
	session.mu.RUnlock()
	if health <= 0 || gm == GameModeSpectator {
		if session.IsSwimming() {
			session.SetSwimming(false)
			s.syncPlayerEntityFlagsAndPose(session)
		}
		return 0, 0, 0, false, false
	}
	dim := session.Dimension()
	if dim != world.DimensionOverworld {
		dim = world.NormalizeDimension(dim)
	}
	cache := s.chunksForDim(dim)
	if cache == nil {
		if session.IsSwimming() {
			session.SetSwimming(false)
			s.syncPlayerEntityFlagsAndPose(session)
		}
		return 0, 0, 0, false, false
	}
	bx, by, bz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
	minY := cache.MinY()
	maxY := cache.MaxY()
	blk0 := world.StateAir
	if by >= minY && by < maxY {
		blk0 = cache.GetBlock(bx, by, bz)
	}
	blk1 := world.StateAir
	if by+1 >= minY && by+1 < maxY {
		blk1 = cache.GetBlock(bx, by+1, bz)
	}

	// Fast path: player feet and head are both in air (99% of ticks).
	if blk0 == world.StateAir && blk1 == world.StateAir {
		if st := peekSurvivalState(session); st != nil && st.inBubble.Load() {
			st.mu.Lock()
			st.bubbleVX = 0
			st.bubbleVY = 0
			st.bubbleVZ = 0
			st.inBubble.Store(false)
			st.mu.Unlock()
		}
		if session.IsSwimming() {
			session.SetSwimming(false)
			s.syncPlayerEntityFlagsAndPose(session)
		}
		return 0, 0, 0, false, false
	}

	// Check bubble column only when at least one of the two blocks is a bubble column.
	isBC0 := world.IsBubbleColumnBlock(blk0)
	isBC1 := !isBC0 && world.IsBubbleColumnBlock(blk1)
	if isBC0 || isBC1 {
		st := getSurvivalState(session)
		st.mu.Lock()
		curVX, curVY, curVZ := st.bubbleVX, st.bubbleVY, st.bubbleVZ
		st.mu.Unlock()
		bcY := by
		if !isBC0 {
			bcY = by + 1
		}
		if nx, ny, nz, ok := cache.BubbleColumnVelocityAt(bx, bcY, bz, curVX, curVY, curVZ); ok {
			st.mu.Lock()
			st.fallDistance = 0
			st.bubbleVX = nx
			st.bubbleVY = ny
			st.bubbleVZ = nz
			st.inBubble.Store(true)
			st.mu.Unlock()
			if s.PlayerFireTicks(session) > 0 {
				s.SetPlayerFireTicks(session, 0)
			}
			wantSwim := session.IsSprinting() && !session.IsFlying() && !session.IsFallFlying() && s.PlayerMountedVehicle(session) == 0
			if session.IsSwimming() != wantSwim {
				session.SetSwimming(wantSwim)
				s.syncPlayerEntityFlagsAndPose(session)
			}
			if send != nil {
				_ = send(protocol.PlaySetEntityMotion, EncodeSetEntityMotionPacket(session.EntityID, nx, ny, nz))
			}
			return nx, ny, nz, true, true
		}
	}

	if st := peekSurvivalState(session); st != nil && st.inBubble.Load() {
		st.mu.Lock()
		st.bubbleVX = 0
		st.bubbleVY = 0
		st.bubbleVZ = 0
		st.inBubble.Store(false)
		st.mu.Unlock()
	}

	evaporates := cache.IsWaterEvaporatingDimension()
	blks := [2]uint16{blk0, blk1}
	for i := 0; i < 2; i++ {
		blk := blks[i]
		if blk == world.StateAir {
			continue
		}
		cy := by + i
		if world.IsWaterlogged(blk) && evaporates {
			if dry, changed := world.SetWaterlogged(blk, false); changed {
				if applied, upd := cache.ApplyBlockWithUpdates(bx, cy, bz, dry); applied {
					s.broadcastDimensionBlockChanges(dim, cache, upd.Changes, upd.LightChanged)
					s.BroadcastDimensionChunk(dim, int32(bx>>4), int32(bz>>4), PlaySoundPacketID,
						EncodeSoundPacket("minecraft:block.fire.extinguish", SoundSourceBlocks, float64(bx)+0.5, float64(cy)+0.5, float64(bz)+0.5, 0.5, 2.6, 0))
				}
			}
			continue
		}
		if isWaterOrBubbleOrWaterloggedState(blk) {
			inWater = true
		}
	}

	if inWater {
		st := getSurvivalState(session)
		st.mu.Lock()
		st.fallDistance = 0
		st.mu.Unlock()
		if s.PlayerFireTicks(session) > 0 {
			s.SetPlayerFireTicks(session, 0)
		}
	}
	wantSwim := inWater && session.IsSprinting() && !session.IsFlying() && !session.IsFallFlying() && s.PlayerMountedVehicle(session) == 0
	if session.IsSwimming() != wantSwim {
		session.SetSwimming(wantSwim)
		s.syncPlayerEntityFlagsAndPose(session)
	}
	return 0, 0, 0, false, inWater
}

func (s *Server) giveOrReplaceFilledBucket(session *PlayerSession, invSlot int, heldStack world.ItemStack, bucketItem string) world.ItemStack {
	filledStack := world.NewNamedItemStack(bucketItem, 1)
	if session == nil || invSlot < 0 || invSlot >= world.PlayerInventorySlots {
		return filledStack
	}
	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)
	if snap.GameMode != GameModeCreative {
		if heldStack.Count <= 1 {
			session.SetInventorySlot(invSlot, filledStack)
			if session.send != nil {
				_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, session.NextContainerStateID(), invSlot, filledStack))
			}
		} else {
			remStack := world.NewItemStack(heldStack.ResolvedItemID(), heldStack.Count-1)
			session.SetInventorySlot(invSlot, remStack)
			added, changedSlots := session.AddItemToInventory(filledStack)
			if added <= 0 && s != nil {
				_, _ = s.SpawnItemEntityInDimension(dim, snap.X, snap.Y+0.5, snap.Z, filledStack)
			}
			if session.send != nil {
				_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, session.NextContainerStateID(), invSlot, session.InventorySlot(invSlot)))
				for _, cs := range changedSlots {
					_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, session.NextContainerStateID(), cs, session.InventorySlot(cs)))
				}
			}
		}
	}
	if s != nil {
		s.RecordItemUsed(session, "minecraft:bucket", 1)
		s.TriggerItemAcquired(session, filledStack)
		s.TriggerInventoryChanged(session)
	}
	return filledStack
}

// UseFluidBucketOnBlock handles right-clicking block (x, y, z) on face (0..5)
// with an empty bucket ("minecraft:bucket"), water bucket ("minecraft:water_bucket"),
// or lava bucket ("minecraft:lava_bucket"):
//   - "minecraft:bucket": calls cache.PickupFluidAt at (x, y, z) (and if not
//     found, at the adjacent cell along face), broadcasts res.Changes and
//     res.LightChanged, and gives the filled bucket to session.
//   - "minecraft:water_bucket" / "minecraft:lava_bucket": resolves the target
//     cell (waterlogging (x, y, z) when CanBlockBeWaterlogged and not sneaking,
//     or placing at the adjacent cell along face), calls cache.PlaceFluidAt
//     (handling water evaporation in the Nether and extinguishing fire/campfires),
//     broadcasts res.Changes and res.LightChanged, and replaces the held bucket
//     with "minecraft:bucket" in survival mode.
func (s *Server) UseFluidBucketOnBlock(session *PlayerSession, hand int32, x, y, z int, face int32) (res world.BlockUpdateResult, evaporated bool, handled bool) {
	if s == nil || session == nil || session.IsDead() {
		return res, false, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return res, false, false
	}
	invSlot, heldStack := session.handSlotAndStack(hand)
	if heldStack.IsEmpty() {
		return res, false, false
	}
	itemID := canonicalItemName(heldStack.ResolvedID())
	if itemID != "minecraft:bucket" && itemID != "minecraft:water_bucket" && itemID != "minecraft:lava_bucket" {
		return res, false, false
	}
	dim := world.NormalizeDimension(snap.Dimension)
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return res, false, false
	}
	if snap.GameMode == GameModeAdventure {
		if invSlot < 0 || !CanPlaceOnBlockInAdventure(GetSlotItemMeta(session, invSlot), cache.GetBlock(x, y, z)) {
			return res, false, false
		}
	}

	if itemID == "minecraft:bucket" {
		tx, ty, tz := x, y, z
		bucketItem, ok, pickupRes := cache.PickupFluidAt(tx, ty, tz)
		if !ok && face >= 0 && int(face) < len(bucketFaceOffsets) {
			off := bucketFaceOffsets[face]
			tx, ty, tz = x+off[0], y+off[1], z+off[2]
			bucketItem, ok, pickupRes = cache.PickupFluidAt(tx, ty, tz)
		}
		if !ok {
			return res, false, false
		}
		res = pickupRes
		s.InvalidatePortalPOIs(dim, res.Changes)
		if len(res.Changes) > 0 || len(res.LightChanged) > 0 {
			s.broadcastDimensionBlockChanges(dim, cache, res.Changes, res.LightChanged)
		}
		s.giveOrReplaceFilledBucket(session, invSlot, heldStack, bucketItem)
		s.EmitPlayerBlockVibration(session, GameEventFluidPickup, dim, tx, ty, tz, bucketItem)
		return res, false, true
	}

	kind := world.FluidWater
	if itemID == "minecraft:lava_bucket" {
		kind = world.FluidLava
	}
	clickedState := cache.GetBlock(x, y, z)
	tx, ty, tz := x, y, z
	if kind == world.FluidWater && !session.IsSneaking() && world.CanBlockBeWaterlogged(clickedState) && !world.IsWaterlogged(clickedState) {
		tx, ty, tz = x, y, z
	} else if face >= 0 && int(face) < len(bucketFaceOffsets) {
		off := bucketFaceOffsets[face]
		tx, ty, tz = x+off[0], y+off[1], z+off[2]
	}

	prevTargetState := cache.GetBlock(tx, ty, tz)
	if kind == world.FluidWater && !cache.IsWaterEvaporatingDimension() && IsCampfireBlock(prevTargetState) && CampfireStateLit(prevTargetState) {
		s.ExtinguishCampfire(dim, tx, ty, tz, false)
	}

	placed, evap, placeRes := cache.PlaceFluidAt(tx, ty, tz, kind)
	if !placed {
		return res, false, false
	}
	res = placeRes
	evaporated = evap
	s.InvalidatePortalPOIs(dim, res.Changes)
	if len(res.Changes) > 0 || len(res.LightChanged) > 0 {
		s.broadcastDimensionBlockChanges(dim, cache, res.Changes, res.LightChanged)
	}
	if evaporated {
		s.BroadcastDimensionChunk(dim, int32(tx>>4), int32(tz>>4), PlaySoundPacketID,
			EncodeSoundPacket("minecraft:block.fire.extinguish", SoundSourceBlocks, float64(tx)+0.5, float64(ty)+0.5, float64(tz)+0.5, 0.5, 2.6, 0))
	}
	if snap.GameMode != GameModeCreative && invSlot >= 0 && invSlot < world.PlayerInventorySlots {
		emptyBucket := world.NewNamedItemStack("minecraft:bucket", 1)
		session.SetInventorySlot(invSlot, emptyBucket)
		SetSlotItemMeta(session, invSlot, ItemMeta{})
		syncRemotePlayerInventorySlot(s, session, invSlot)
		if session.send != nil {
			_ = session.send(protocol.PlayContainerSetSlot, EncodePlayerSlotSetPacket(session, invSlot))
		}
	}
	s.RecordItemUsed(session, itemID, 1)
	s.TriggerInventoryChanged(session)
	s.EmitPlayerBlockVibration(session, GameEventFluidPlace, dim, tx, ty, tz, itemID)
	return res, evaporated, true
}

// UseEmptyBucketInAir raycasts up to 5 blocks from session's eye along their
// look direction and picks up the first fluid source, bubble_column, or
// waterlogged block via cache.PickupFluidAt.
func (s *Server) UseEmptyBucketInAir(session *PlayerSession, hand int32) (res world.BlockUpdateResult, handled bool) {
	if s == nil || session == nil || session.IsDead() {
		return res, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.GameMode == GameModeAdventure {
		return res, false
	}
	invSlot, heldStack := session.handSlotAndStack(hand)
	if heldStack.IsEmpty() || canonicalItemName(heldStack.ResolvedID()) != "minecraft:bucket" {
		return res, false
	}
	dim := world.NormalizeDimension(snap.Dimension)
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return res, false
	}
	lx, ly, lz := ElytraLookVector(snap.Yaw, snap.Pitch)
	eyeX, eyeY, eyeZ := snap.X, snap.Y+1.62, snap.Z
	var lastBx, lastBy, lastBz int
	hasLast := false
	for step := 1; step <= 20; step++ {
		dist := float64(step) * 0.25
		bx := int(math.Floor(eyeX + lx*dist))
		by := int(math.Floor(eyeY + ly*dist))
		bz := int(math.Floor(eyeZ + lz*dist))
		if hasLast && bx == lastBx && by == lastBy && bz == lastBz {
			continue
		}
		lastBx, lastBy, lastBz = bx, by, bz
		hasLast = true
		if by < world.MinY || by >= world.MinY+world.WorldHeight {
			continue
		}
		if bucketItem, ok, pickupRes := cache.PickupFluidAt(bx, by, bz); ok {
			res = pickupRes
			s.InvalidatePortalPOIs(dim, res.Changes)
			if len(res.Changes) > 0 || len(res.LightChanged) > 0 {
				s.broadcastDimensionBlockChanges(dim, cache, res.Changes, res.LightChanged)
			}
			s.giveOrReplaceFilledBucket(session, invSlot, heldStack, bucketItem)
			s.EmitPlayerBlockVibration(session, GameEventFluidPickup, dim, bx, by, bz, bucketItem)
			return res, true
		}
		cur := cache.GetBlock(bx, by, bz)
		if !isPassableBlock(cur) {
			break
		}
	}
	return res, false
}

// --- Totem of Undying (minecraft:totem_of_undying) ---

const (
	// TotemOfUndyingItemID is the canonical item ID for Totem of Undying.
	TotemOfUndyingItemID = "minecraft:totem_of_undying"

	// EntityEventTotemActivated is ClientboundEntityEventPacket status 35 (totem activation animation & sound).
	EntityEventTotemActivated byte = 35

	// Vanilla Totem of Undying status effect durations (ticks) and amplifiers.
	TotemRegenerationDuration    int32 = 900 // 45s Regeneration II
	TotemRegenerationAmplifier   int32 = 1
	TotemAbsorptionDuration      int32 = 100 // 5s Absorption II
	TotemAbsorptionAmplifier     int32 = 1
	TotemFireResistanceDuration  int32 = 800 // 40s Fire Resistance I
	TotemFireResistanceAmplifier int32 = 0
)

var itemUseAdvancementsOnce sync.Once

func ensureItemUseAdvancementsRegistered() {
	itemUseAdvancementsOnce.Do(func() {
		reg := DefaultAdvancementRegistry()
		if reg == nil {
			return
		}
		register := func(id, parent, title, desc, icon string, frame int32, crit string) {
			reg.registerIfAbsent(&AdvancementDef{
				ID:       id,
				ParentID: parent,
				Display: &AdvancementDisplay{
					Title:          title,
					Description:    desc,
					IconItem:       icon,
					Frame:          frame,
					ShowToast:      true,
					AnnounceToChat: true,
				},
				Criteria:            []string{crit},
				Requirements:        [][]string{{crit}},
				SendsTelemetryEvent: true,
			})
		}
		register("minecraft:adventure/totem_of_undying", "minecraft:adventure/kill_a_mob",
			"Postmortal", "Use a Totem of Undying to cheat death", TotemOfUndyingItemID, AdvancementFrameGoal, "used_totem")
		register("minecraft:adventure/spyglass_at_parrot", "minecraft:adventure/root",
			"Is It a Bird?", "Look at a Parrot through a Spyglass", SpyglassItemID, AdvancementFrameTask, "look_at_parrot")
		register("minecraft:adventure/spyglass_at_ghast", "minecraft:adventure/spyglass_at_parrot",
			"Is It a Balloon?", "Look at a Ghast through a Spyglass", SpyglassItemID, AdvancementFrameTask, "look_at_ghast")
		register("minecraft:adventure/spyglass_at_dragon", "minecraft:adventure/spyglass_at_ghast",
			"Is It a Plane?", "Look at the Ender Dragon through a Spyglass", SpyglassItemID, AdvancementFrameTask, "look_at_dragon")
		register("minecraft:adventure/salvage_sherd", "minecraft:adventure/root",
			"Respecting the Remnants", "Brush a Suspicious block to obtain a Pottery Sherd", "minecraft:brush", AdvancementFrameTask, "has_sherd")
	})
}

// HasCriterion reports whether session has obtained criterion on advancementID.
func (s *Server) HasCriterion(session *PlayerSession, advancementID, criterion string) bool {
	if s == nil || session == nil {
		return false
	}
	ensureItemUseAdvancementsRegistered()
	advID := canonicalAdvancementID(advancementID)
	tr := getAdvancementTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	prog, ok := tr.progress[advID]
	if !ok || prog == nil {
		return false
	}
	cp, exists := prog.Criteria[criterion]
	return exists && cp.IsDone()
}

// TriggerUsedTotem fires the "Postmortal" advancement
// (`minecraft:adventure/totem_of_undying`, criterion `"used_totem"`).
func (s *Server) TriggerUsedTotem(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	ensureItemUseAdvancementsRegistered()
	s.GrantCriterion(session, "minecraft:adventure/totem_of_undying", "used_totem")
}

// TryConsumeTotemOfUndying checks whether fatal damage from cause can be
// prevented by a `minecraft:totem_of_undying` in session's main hand or off-hand.
// In vanilla 26.1.2, void (`out_of_world`), `/kill` (`generic_kill`), and world
// border bypass Totem of Undying. When activated:
//   - Consumes 1 totem from main hand (checked first) or off-hand in non-Creative mode
//   - Sets player health to 1.0
//   - Clears all existing status effects (`ClearPlayerEffects`)
//   - Applies Regeneration II (900t), Absorption II (100t), Fire Resistance I (800t)
//   - Broadcasts `PlayEntityEvent` (status 35) and records `used:totem_of_undying` + `minecraft:adventure/totem_of_undying`
func (s *Server) TryConsumeTotemOfUndying(session *PlayerSession, cause string) bool {
	if s == nil || session == nil {
		return false
	}
	switch cause {
	case "kill", "generic_kill", "void", "out_of_world", "out_of_border", "outside_border", "world_border":
		return false
	}

	mainSlot := session.HeldInventorySlot()
	checkSlots := [2]int{mainSlot, OffHandContainerSlot}
	totemSlot := -1
	var totemStack world.ItemStack
	for _, sl := range checkSlots {
		if sl < 0 || sl >= world.PlayerInventorySlots {
			continue
		}
		st := session.InventorySlot(sl)
		if !st.IsEmpty() && canonicalItemName(st.ResolvedID()) == TotemOfUndyingItemID {
			totemSlot = sl
			totemStack = st
			break
		}
	}
	if totemSlot < 0 {
		return false
	}

	dim := world.NormalizeDimension(session.Dimension())
	session.mu.Lock()
	session.health = 1.0
	gm := session.gameMode
	entityID := session.EntityID
	pos := session.position
	send := session.send
	session.mu.Unlock()

	st := getSurvivalState(session)
	st.mu.Lock()
	st.dead = false
	st.mu.Unlock()

	if gm != GameModeCreative {
		var updated world.ItemStack
		if totemStack.Count > 1 {
			updated = world.NewItemStack(totemStack.ResolvedItemID(), totemStack.Count-1)
		}
		session.SetInventorySlot(totemSlot, updated)
		if updated.IsEmpty() {
			SetSlotItemMeta(session, totemSlot, ItemMeta{})
		}
		if send != nil {
			_ = send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, session.NextContainerStateID(), totemSlot, updated))
		}
	}

	s.ClearPlayerEffects(session)
	s.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectRegeneration, TotemRegenerationDuration, TotemRegenerationAmplifier))
	s.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectAbsorption, TotemAbsorptionDuration, TotemAbsorptionAmplifier))
	s.ApplyPlayerEffect(session, NewStatusEffectInstance(EffectFireResistance, TotemFireResistanceDuration, TotemFireResistanceAmplifier))

	evPkt := EncodeEntityEventPacket(entityID, EntityEventTotemActivated)
	if send != nil {
		_ = send(protocol.PlayEntityEvent, evPkt)
	}
	cx := int32(int64(math.Floor(pos[0])) >> 4)
	cz := int32(int64(math.Floor(pos[2])) >> 4)
	s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlayEntityEvent, evPkt)

	s.RecordItemUsed(session, TotemOfUndyingItemID, 1)
	s.TriggerUsedTotem(session)
	s.TriggerInventoryChanged(session)
	return true
}

// --- Spyglass (minecraft:spyglass) ---

const (
	// SpyglassItemID is the canonical item ID for Spyglass.
	SpyglassItemID = "minecraft:spyglass"

	// SpyglassMaxLookRange is the maximum distance (blocks) for spyglass look advancements.
	SpyglassMaxLookRange = 64.0
)

// EncodeLivingEntityUsingFlagsPacket encodes a ClientboundSetEntityDataPacket (0x61)
// updating LivingEntity `DATA_LIVING_ENTITY_FLAGS` (index 8, Byte serializer 0):
// bit 0x01 = isUsingItem, bit 0x02 = off-hand.
func EncodeLivingEntityUsingFlagsPacket(entityID int32, usingItem bool, hand int32) []byte {
	var flags byte
	if usingItem {
		flags |= 0x01
		if hand == HandOffHand {
			flags |= 0x02
		}
	}
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.Byte(8) // LivingEntity DATA_LIVING_ENTITY_FLAGS index
	w.VarInt(0)
	w.Byte(flags)
	w.Byte(0xff)
	return w.Bytes()
}

// IsUsingSpyglass reports whether session is currently looking through a spyglass.
func (s *Server) IsUsingSpyglass(session *PlayerSession) bool {
	if session == nil {
		return false
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	using := st.usingSpyglass
	st.mu.Unlock()
	return using
}

// StartUsingSpyglass starts using a `minecraft:spyglass` in `hand`, sets the
// player's LivingEntity using-item metadata flag (for third-person animation and
// client FOV zoom), plays `minecraft:item.spyglass.use`, records item-used stats,
// and checks line-of-sight up to 64 blocks for "Is It a Bird?" (`parrot`),
// "Is It a Balloon?" (`ghast`), and "Is It a Plane?" (`ender_dragon`).
func (s *Server) StartUsingSpyglass(session *PlayerSession, hand int32) (lookedAtType string, started bool) {
	if s == nil || session == nil || session.IsDead() {
		return "", false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return "", false
	}
	_, held := session.handSlotAndStack(hand)
	if held.IsEmpty() || canonicalItemName(held.ResolvedID()) != SpyglassItemID {
		return "", false
	}

	st := getSurvivalState(session)
	st.mu.Lock()
	st.usingSpyglass = true
	st.spyglassHand = hand
	st.mu.Unlock()

	dim := world.NormalizeDimension(snap.Dimension)
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	metaPkt := EncodeLivingEntityUsingFlagsPacket(snap.EntityID, true, hand)
	if session.send != nil {
		_ = session.send(protocol.PlaySetEntityData, metaPkt)
	}
	s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlaySetEntityData, metaPkt)
	s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:item.spyglass.use", SoundSourcePlayers, snap.X, snap.Y+1.62, snap.Z, 1.0, 1.0, 0))
	s.RecordItemUsed(session, SpyglassItemID, 1)

	lookedAtType = s.SpyglassLookAtEntity(session)
	switch lookedAtType {
	case "minecraft:parrot":
		ensureItemUseAdvancementsRegistered()
		s.GrantCriterion(session, "minecraft:adventure/spyglass_at_parrot", "look_at_parrot")
	case "minecraft:ghast":
		ensureItemUseAdvancementsRegistered()
		s.GrantCriterion(session, "minecraft:adventure/spyglass_at_ghast", "look_at_ghast")
	case "minecraft:ender_dragon":
		ensureItemUseAdvancementsRegistered()
		s.GrantCriterion(session, "minecraft:adventure/spyglass_at_dragon", "look_at_dragon")
	}
	return lookedAtType, true
}

// StopUsingSpyglass stops active spyglass usage for session, clearing the
// LivingEntity using-item flag and playing `minecraft:item.spyglass.stop_using`.
func (s *Server) StopUsingSpyglass(session *PlayerSession) bool {
	if s == nil || session == nil {
		return false
	}
	st := getSurvivalState(session)
	st.mu.Lock()
	if !st.usingSpyglass {
		st.mu.Unlock()
		return false
	}
	st.usingSpyglass = false
	st.mu.Unlock()

	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)
	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	metaPkt := EncodeLivingEntityUsingFlagsPacket(snap.EntityID, false, HandMain)
	if session.send != nil {
		_ = session.send(protocol.PlaySetEntityData, metaPkt)
	}
	s.BroadcastDimensionChunk(dim, cx, cz, protocol.PlaySetEntityData, metaPkt)
	s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:item.spyglass.stop_using", SoundSourcePlayers, snap.X, snap.Y+1.62, snap.Z, 1.0, 1.0, 0))
	return true
}

// SpyglassLookAtEntity raycasts up to SpyglassMaxLookRange (64 blocks) along
// session's look vector and returns the canonical TypeName of the closest entity
// within the look cone (or "" if none).
func (s *Server) SpyglassLookAtEntity(session *PlayerSession) string {
	if s == nil || s.entities == nil || session == nil {
		return ""
	}
	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)
	lx, ly, lz := ElytraLookVector(snap.Yaw, snap.Pitch)
	eyeX, eyeY, eyeZ := snap.X, snap.Y+1.62, snap.Z

	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	ents := s.entities.AppendInChunkRange(nil, cx, cz, 4)

	bestDist := SpyglassMaxLookRange + 1.0
	bestType := ""
	for i := range ents {
		ent := &ents[i]
		if ent.EffectiveDimension() != dim || ent.IsItem() || ent.IsExperienceOrb() {
			continue
		}
		targetY := ent.Y + 0.5
		dx := ent.X - eyeX
		dy := targetY - eyeY
		dz := ent.Z - eyeZ
		proj := dx*lx + dy*ly + dz*lz
		if proj <= 0 || proj > SpyglassMaxLookRange || proj >= bestDist {
			continue
		}
		perpX := dx - proj*lx
		perpY := dy - proj*ly
		perpZ := dz - proj*lz
		perpDistSq := perpX*perpX + perpY*perpY + perpZ*perpZ
		hitRadius := 1.25
		if canonicalResourceName(ent.TypeName) == "minecraft:ghast" || canonicalResourceName(ent.TypeName) == "minecraft:ender_dragon" {
			hitRadius = 3.0
		}
		if perpDistSq <= hitRadius*hitRadius {
			bestDist = proj
			bestType = canonicalResourceName(ent.TypeName)
		}
	}
	return bestType
}

// --- Goat Horn Per-Slot Instrument & Protocol 775 Cooldown ---

type sessionGoatHornTracker struct {
	mu          sync.Mutex
	slotInst    [world.PlayerInventorySlots]string
	carriedInst string
}

var playerGoatHorns sync.Map // map[*PlayerSession]*sessionGoatHornTracker

func getGoatHornTracker(session *PlayerSession) *sessionGoatHornTracker {
	if session == nil {
		return nil
	}
	if v, ok := playerGoatHorns.Load(session); ok {
		return v.(*sessionGoatHornTracker)
	}
	actual, _ := playerGoatHorns.LoadOrStore(session, &sessionGoatHornTracker{})
	return actual.(*sessionGoatHornTracker)
}

// GetSlotGoatHornInstrument returns the goat horn instrument ID stored in
// session's inventory slot (0..45), or "" if none is set.
func GetSlotGoatHornInstrument(session *PlayerSession, slot int) string {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return ""
	}
	tr := getGoatHornTracker(session)
	tr.mu.Lock()
	inst := tr.slotInst[slot]
	tr.mu.Unlock()
	return inst
}

// SetSlotGoatHornInstrument associates a goat horn instrument ID with session's
// inventory slot (0..45).
func SetSlotGoatHornInstrument(session *PlayerSession, slot int, instrument string) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	tr := getGoatHornTracker(session)
	tr.mu.Lock()
	if instrument == "" {
		tr.slotInst[slot] = ""
	} else {
		tr.slotInst[slot] = canonicalResourceName(instrument)
	}
	tr.mu.Unlock()
}

// ClearSlotGoatHornInstrument clears any goat horn instrument on slot (0..45).
func ClearSlotGoatHornInstrument(session *PlayerSession, slot int) {
	SetSlotGoatHornInstrument(session, slot, "")
}

// GetCarriedGoatHornInstrument returns the goat horn instrument on the cursor.
func GetCarriedGoatHornInstrument(session *PlayerSession) string {
	if session == nil {
		return ""
	}
	tr := getGoatHornTracker(session)
	tr.mu.Lock()
	inst := tr.carriedInst
	tr.mu.Unlock()
	return inst
}

// SetCarriedGoatHornInstrument sets or clears the goat horn instrument on the cursor.
func SetCarriedGoatHornInstrument(session *PlayerSession, instrument string) {
	if session == nil {
		return
	}
	tr := getGoatHornTracker(session)
	tr.mu.Lock()
	if instrument == "" {
		tr.carriedInst = ""
	} else {
		tr.carriedInst = canonicalResourceName(instrument)
	}
	tr.mu.Unlock()
}

// AssociateDroppedGoatHornEntity records the goat horn instrument for a dropped item entity.
func (s *Server) AssociateDroppedGoatHornEntity(entityID int32, instrument string) {
	if s == nil || entityID <= 0 || instrument == "" {
		return
	}
	mgr := s.goatManager()
	mgr.mu.Lock()
	mgr.hornInstrument[entityID] = canonicalResourceName(instrument)
	mgr.mu.Unlock()
}

// DroppedGoatHornInstrument returns the goat horn instrument associated with a dropped item entity.
func (s *Server) DroppedGoatHornInstrument(entityID int32) (string, bool) {
	if s == nil || entityID <= 0 {
		return "", false
	}
	mgr := s.goatManager()
	mgr.mu.Lock()
	inst, ok := mgr.hornInstrument[entityID]
	mgr.mu.Unlock()
	return inst, ok && inst != ""
}

// UsePlayerGoatHorn plays the `minecraft:goat_horn` held in session's `hand`
// using the slot's stored instrument (or `ponder_goat_horn` by default),
// enforces the 140-tick cooldown, sends `protocol.PlayCooldown` (0x11 in protocol 775),
// and records `used:goat_horn`.
func (s *Server) UsePlayerGoatHorn(session *PlayerSession, hand int32) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	slot, held := session.handSlotAndStack(hand)
	if held.IsEmpty() || canonicalItemName(held.ResolvedID()) != GoatHornItemID {
		return false
	}
	inst := GetSlotGoatHornInstrument(session, slot)
	if !s.UseGoatHornItem(session, hand, inst) {
		return false
	}
	if session.send != nil {
		_ = session.send(protocol.PlayCooldown, EncodeCooldownPacket(GoatHornItemID, GoatHornCooldownTicks))
	}
	s.RecordItemUsed(session, GoatHornItemID, 1)
	return true
}

// --- Milk Bucket & Thrown Potion Trajectory / Water Splash Extinguish ---

// RaycastThrownPotionImpact traces along session's look vector up to 12 blocks
// to determine the impact point `(hitX, hitY, hitZ)` and any directly hit entity
// for a thrown splash or lingering potion.
func (s *Server) RaycastThrownPotionImpact(session *PlayerSession) (hitX, hitY, hitZ float64, directEntityID int32) {
	if s == nil || session == nil {
		return 0, 0, 0, 0
	}
	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)
	cache := s.DimensionChunks(dim)
	lx, ly, lz := ElytraLookVector(snap.Yaw, snap.Pitch)
	eyeX, eyeY, eyeZ := snap.X, snap.Y+1.5, snap.Z

	var ents []world.Entity
	if s.entities != nil {
		cx := int32(int64(math.Floor(snap.X)) >> 4)
		cz := int32(int64(math.Floor(snap.Z)) >> 4)
		ents = s.entities.AppendInChunkRange(nil, cx, cz, 2)
	}

	curX, curY, curZ := eyeX, eyeY, eyeZ
	for step := 1; step <= 24; step++ {
		dist := float64(step) * 0.5
		px := eyeX + lx*dist
		py := eyeY + ly*dist - 0.015*dist*dist // slight gravity arc
		pz := eyeZ + lz*dist

		for i := range ents {
			ent := &ents[i]
			if ent.EffectiveDimension() != dim || ent.IsItem() || ent.IsExperienceOrb() {
				continue
			}
			dx := ent.X - px
			dy := (ent.Y + 0.5) - py
			dz := ent.Z - pz
			if dx*dx+dy*dy+dz*dz <= 0.8*0.8 {
				return ent.X, ent.Y, ent.Z, ent.ID
			}
		}

		if cache != nil {
			bx, by, bz := int(math.Floor(px)), int(math.Floor(py)), int(math.Floor(pz))
			if by >= world.MinY && by < world.MinY+world.WorldHeight {
				st := cache.GetBlock(bx, by, bz)
				if !isPassableBlock(st) && st != world.StateWater {
					return curX, curY, curZ, 0
				}
			}
		}
		curX, curY, curZ = px, py, pz
	}
	return curX, curY, curZ, 0
}

// ExtinguishBlocksWithWaterSplashAt extinguishes `minecraft:fire`, `minecraft:soul_fire`,
// lit campfires, and lit candles within 2 blocks of `(x, y, z)` in `dim`.
func (s *Server) ExtinguishBlocksWithWaterSplashAt(dim string, x, y, z float64) int {
	if s == nil {
		return 0
	}
	dim = world.NormalizeDimension(dim)
	cache := s.DimensionChunks(dim)
	if cache == nil {
		return 0
	}
	cx, cy, cz := int(math.Floor(x)), int(math.Floor(y)), int(math.Floor(z))
	extinguished := 0
	for dx := -2; dx <= 2; dx++ {
		for dy := -1; dy <= 1; dy++ {
			for dz := -2; dz <= 2; dz++ {
				bx, by, bz := cx+dx, cy+dy, cz+dz
				if by < world.MinY || by >= world.MinY+world.WorldHeight {
					continue
				}
				st := cache.GetBlock(bx, by, bz)
				if st == world.StateAir {
					continue
				}
				bname := world.BlockName(st)
				if bname == "minecraft:fire" || bname == "minecraft:soul_fire" {
					if s.ExtinguishFireAt(dim, bx, by, bz) {
						extinguished++
					}
					continue
				}
				if IsCampfireBlock(st) && CampfireStateLit(st) {
					if s.ExtinguishCampfire(dim, bx, by, bz, true) {
						extinguished++
					}
					continue
				}
				if strings.HasSuffix(bname, "candle") || strings.Contains(bname, "candle_cake") {
					props := world.BlockProperties(st)
					if props["lit"] == "true" {
						newProps := make(map[string]string, len(props))
						for k, v := range props {
							newProps[k] = v
						}
						newProps["lit"] = "false"
						if unlit, ok := world.BlockStateByName(bname, newProps); ok && unlit != st {
							if applied, upd := cache.ApplyBlockWithUpdates(bx, by, bz, unlit); applied {
								s.broadcastDimensionBlockChanges(dim, cache, upd.Changes, upd.LightChanged)
								extinguished++
							}
						}
					}
				}
			}
		}
	}
	return extinguished
}

// UseBeverageOrThrownPotion handles right-clicking (`use_item`) with a potion,
// milk bucket, ominous bottle, splash potion, or lingering potion, including
// look-vector trajectory raycasting and water splash block extinguishing.
func (s *Server) UseBeverageOrThrownPotion(session *PlayerSession, hand int32) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	slot, stack := session.handSlotAndStack(hand)
	if stack.IsEmpty() {
		return false
	}
	itemID := canonicalItemName(stack.ResolvedID())
	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)

	switch itemID {
	case "minecraft:potion":
		if s.DrinkPotion(session, hand) {
			s.RecordItemUsed(session, itemID, 1)
			return true
		}
		return false
	case "minecraft:milk_bucket":
		if _, ok := s.DrinkMilkBucket(session, hand); ok {
			s.RecordItemUsed(session, itemID, 1)
			return true
		}
		return false
	case "minecraft:ominous_bottle":
		if s.DrinkOminousBottle(session, hand) {
			s.RecordItemUsed(session, itemID, 1)
			return true
		}
		return false
	case "minecraft:splash_potion":
		potionID := GetSlotPotionType(session, slot)
		if potionID == "" {
			potionID = PotionWater
		}
		hitX, hitY, hitZ, directEntID := s.RaycastThrownPotionImpact(session)
		s.consumeThrownPotionSlot(session, slot, stack)
		s.ApplySplashPotionAt(dim, hitX, hitY, hitZ, potionID, directEntID)
		normPot := canonicalPotionID(potionID)
		if normPot == PotionWater || normPot == PotionMundane || normPot == PotionThick || normPot == PotionAwkward {
			s.ExtinguishBlocksWithWaterSplashAt(dim, hitX, hitY, hitZ)
		}
		s.RecordItemUsed(session, itemID, 1)
		return true
	case "minecraft:lingering_potion":
		potionID := GetSlotPotionType(session, slot)
		if potionID == "" {
			potionID = PotionWater
		}
		hitX, hitY, hitZ, _ := s.RaycastThrownPotionImpact(session)
		s.consumeThrownPotionSlot(session, slot, stack)
		s.broadcastPotionBreakEffect(dim, hitX, hitY, hitZ, potionID)
		s.SpawnLingeringPotionCloud(dim, hitX, hitY, hitZ, potionID)
		normPot := canonicalPotionID(potionID)
		if normPot == PotionWater || normPot == PotionMundane || normPot == PotionThick || normPot == PotionAwkward {
			s.ExtinguishBlocksWithWaterSplashAt(dim, hitX, hitY, hitZ)
		}
		s.RecordItemUsed(session, itemID, 1)
		return true
	default:
		return false
	}
}

// --- Bundle Use in Air (minecraft:bundle & colored *_bundle) ---

// UseBundleInAir handles right-clicking (`use_item`) with a `minecraft:bundle`
// (or any colored `*_bundle`) in `hand`: ejects the selected item stack (or the
// first item stack if SelectedIndex < 0) from the bundle into the world in front
// of the player, updates `SetSlotBundleContents`, plays `minecraft:item.bundle.drop_contents`,
// syncs the player's inventory container (`DataComponentBundleContents = 50`),
// and records `used:<bundle>`.
func (s *Server) UseBundleInAir(session *PlayerSession, hand int32) (dropped world.ItemStack, handled bool) {
	if s == nil || session == nil || session.IsDead() {
		return world.ItemStack{}, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return world.ItemStack{}, false
	}
	invSlot, held := session.handSlotAndStack(hand)
	if held.IsEmpty() || !IsBundleItem(held.ResolvedID()) {
		return world.ItemStack{}, false
	}
	contents := GetSlotBundleContents(session, invSlot)
	if len(contents) == 0 {
		return world.ItemStack{}, false
	}
	selIdx := GetSlotBundleSelectedIndex(session, invSlot)
	if selIdx < 0 || selIdx >= len(contents) {
		selIdx = 0
	}
	dropped = contents[selIdx]
	nextContents := make([]world.ItemStack, 0, len(contents)-1)
	nextContents = append(nextContents, contents[:selIdx]...)
	nextContents = append(nextContents, contents[selIdx+1:]...)
	SetSlotBundleContents(session, invSlot, nextContents)
	if selIdx >= len(nextContents) {
		SetSlotBundleSelectedIndex(session, invSlot, -1)
	}

	dim := world.NormalizeDimension(snap.Dimension)
	yawRad := float64(snap.Yaw) * (math.Pi / 180.0)
	pitchRad := float64(snap.Pitch) * (math.Pi / 180.0)
	dirX := -math.Sin(yawRad) * math.Cos(pitchRad)
	dirZ := math.Cos(yawRad) * math.Cos(pitchRad)
	spawnX := snap.X + dirX*0.3
	spawnY := snap.Y + 1.3
	spawnZ := snap.Z + dirZ*0.3

	_, _ = s.SpawnItemEntityInDimension(dim, spawnX, spawnY, spawnZ, dropped)

	cx := int32(int64(math.Floor(snap.X)) >> 4)
	cz := int32(int64(math.Floor(snap.Z)) >> 4)
	s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:item.bundle.drop_contents", SoundSourcePlayers, snap.X, snap.Y+1.0, snap.Z, 0.8, 0.8, 0))
	s.syncPlayerInventoryContainer(session)
	s.RecordItemUsed(session, canonicalItemName(held.ResolvedID()), 1)
	s.TriggerInventoryChanged(session)
	return dropped, true
}

// --- Brush on Suspicious Sand / Suspicious Gravel (minecraft:brush) ---

// UsePlayerBrushOnBlock handles using a `minecraft:brush` in `hand` on a
// `minecraft:suspicious_sand` or `minecraft:suspicious_gravel` block at `(x, y, z)`
// on `face` (0..5):
//   - Steps `dusted` (`0 -> 1 -> 2 -> 3`) and schedules a 40-tick `UpdateFalling`
//     decay timer (`world.BrushableCooldownTicks`) so idle blocks reset back toward 0.
//   - On the 4th brush step (`dusted == 3` -> completion), extracts the buried
//     item from `cache.StructureBlockEntityAt(x, y, z)` (or evaluates its
//     archaeology loot table via `world.EvaluateArchaeologyLoot`), removes the
//     structure block entity, converts the block into `minecraft:sand` or
//     `minecraft:gravel` (`world.BrushableBlockTurnsInto`), spawns the excavated
//     item entity outside `face`, damages the brush by 1 durability in non-Creative
//     mode, records `used:minecraft:brush`, and grants `minecraft:adventure/salvage_sherd`
//     (`"has_sherd"`) when a pottery sherd (`*_pottery_sherd`) is excavated.
func (s *Server) UsePlayerBrushOnBlock(session *PlayerSession, hand int32, x, y, z int, face int32) (dustedStage int, completed bool, poppedItem world.ItemStack, handled bool) {
	if s == nil || session == nil || session.IsDead() {
		return 0, false, world.ItemStack{}, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.GameMode == GameModeAdventure {
		return 0, false, world.ItemStack{}, false
	}
	invSlot, held := session.handSlotAndStack(hand)
	if held.IsEmpty() || canonicalItemName(held.ResolvedID()) != BrushItemID {
		return 0, false, world.ItemStack{}, false
	}
	dim := world.NormalizeDimension(snap.Dimension)
	cache := s.DimensionChunks(dim)
	if cache == nil || y < world.MinY || y >= world.MinY+world.WorldHeight {
		return 0, false, world.ItemStack{}, false
	}
	curState := cache.GetBlock(x, y, z)
	if !world.IsBrushableBlock(curState) {
		return 0, false, world.ItemStack{}, false
	}
	curDusted, ok := world.BrushableBlockDustedStage(curState)
	if !ok {
		return 0, false, world.ItemStack{}, false
	}
	bname := world.BlockName(curState)
	cx := int32(x >> 4)
	cz := int32(z >> 4)

	if curDusted < world.BrushableMaxDustedStage {
		nextDusted := curDusted + 1
		nextState := world.BrushableBlockState(bname, nextDusted)
		if applied, upd := cache.ApplyBlockWithUpdates(x, y, z, nextState); applied {
			s.broadcastDimensionBlockChanges(dim, cache, upd.Changes, upd.LightChanged)
		}
		cache.ScheduleBlockUpdate(x, y, z, world.UpdateFalling, world.BrushableCooldownTicks)
		snd := "minecraft:item.brush.brushing.sand"
		if bname == "minecraft:suspicious_gravel" {
			snd = "minecraft:item.brush.brushing.gravel"
		}
		s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket(snd, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))
		return nextDusted, false, world.ItemStack{}, true
	}

	// Completion step (curDusted == 3 -> turns into sand/gravel and pops item).
	if sbe, exists := cache.StructureBlockEntityAt(x, y, z); exists {
		for _, slot := range sbe.Items {
			if slot.ItemID != "" && slot.Count > 0 {
				poppedItem = world.NewNamedItemStack(slot.ItemID, int32(slot.Count))
				break
			}
		}
		if poppedItem.IsEmpty() && sbe.LootTable != "" {
			seed := sbe.LootTableSeed
			if seed == 0 {
				seed = int64(x)*3129871 ^ int64(z)*116129781 ^ int64(y)
			}
			poppedItem = world.EvaluateArchaeologyLoot(sbe.LootTable, seed)
		}
		cache.RemoveStructureBlockEntity(x, y, z)
	}

	turnsInto := world.BrushableBlockTurnsInto(curState)
	if applied, upd := cache.ApplyBlockWithUpdates(x, y, z, turnsInto); applied {
		s.broadcastDimensionBlockChanges(dim, cache, upd.Changes, upd.LightChanged)
	}

	if !poppedItem.IsEmpty() {
		var off [3]int = [3]int{0, 1, 0}
		if face >= 0 && int(face) < len(bucketFaceOffsets) {
			off = bucketFaceOffsets[face]
		}
		spawnX := float64(x) + 0.5 + float64(off[0])*0.65
		spawnY := float64(y) + 0.35 + float64(off[1])*0.65
		spawnZ := float64(z) + 0.5 + float64(off[2])*0.65
		s.SpawnItemEntityInDimension(dim, spawnX, spawnY, spawnZ, poppedItem)
		if strings.HasSuffix(canonicalItemName(poppedItem.ResolvedID()), "_pottery_sherd") {
			ensureItemUseAdvancementsRegistered()
			s.GrantCriterion(session, "minecraft:adventure/salvage_sherd", "has_sherd")
		}
	}

	completeSnd := "minecraft:item.brush.brushing.sand.complete"
	if bname == "minecraft:suspicious_gravel" {
		completeSnd = "minecraft:item.brush.brushing.gravel.complete"
	}
	s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
		EncodeSoundPacket(completeSnd, SoundSourceBlocks, float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, 1.0, 1.0, 0))

	if snap.GameMode != GameModeCreative && invSlot >= 0 && invSlot < world.PlayerInventorySlots {
		if s.DamagePlayerItem(session, invSlot, 1) {
			s.RecordItemBroken(session, BrushItemID)
		}
	}
	s.RecordItemUsed(session, BrushItemID, 1)
	return 0, true, poppedItem, true
}

// --- Written Book & Writable Book Right-Click Use ---

// OpenPlayerWrittenBook handles right-clicking (`use_item`) with a
// `minecraft:written_book` or `minecraft:writable_book` in `hand`:
//   - For `minecraft:written_book`: resolves the slot's `WrittenBookContent`,
//     syncs the slot (`DataComponentWrittenBookContent = 61`), sends
//     `protocol.PlayOpenBook` (`0x37` in protocol 775) as well as `UseBookItem`,
//     and records `used:minecraft:written_book`.
//   - For `minecraft:writable_book`: syncs the slot (`DataComponentWritableBookContent = 60`)
//     and records `used:minecraft:writable_book`.
func (s *Server) OpenPlayerWrittenBook(session *PlayerSession, hand int32) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	_, held := session.handSlotAndStack(hand)
	if held.IsEmpty() {
		return false
	}
	switch canonicalItemName(held.ResolvedID()) {
	case WrittenBookItemID:
		_ = s.UseBookItem(session, hand)
		if session.send != nil {
			_ = session.send(protocol.PlayOpenBook, EncodeOpenBookPacket(hand))
		}
		s.RecordItemUsed(session, WrittenBookItemID, 1)
		return true
	case WritableBookItemID:
		s.syncPlayerInventoryContainer(session)
		s.RecordItemUsed(session, WritableBookItemID, 1)
		return true
	default:
		return false
	}
}
