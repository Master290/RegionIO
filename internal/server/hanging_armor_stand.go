package server

import (
	"errors"
	"math"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// SpawnArmorStand spawns an armor_stand entity at (x, y, z) with yaw in dim.
func (s *Server) SpawnArmorStand(dim string, x, y, z float64, yaw float32) (int32, error) {
	if s == nil || s.entities == nil {
		return 0, errors.New("server: nil entity manager")
	}
	dim = world.NormalizeDimension(dim)
	typeID := ResolveEntityTypeID(EntityTypeArmorStand)
	if typeID < 0 {
		typeID = EntityTypeArmorStandID
	}
	ent := &world.Entity{
		TypeID:    typeID,
		TypeName:  EntityTypeArmorStand,
		Dimension: dim,
		X:         x,
		Y:         y,
		Z:         z,
		Yaw:       yaw,
		Pitch:     0,
		HeadYaw:   yaw,
		OnGround:  true,
		Health:    20.0,
		MaxHealth: 20.0,
	}
	entityID := s.entities.Add(ent)

	dt := s.decorationTracker()
	dt.mu.Lock()
	dt.armorStands[entityID] = &ArmorStandState{
		EntityID:     entityID,
		Dimension:    dim,
		Flags:        ArmorStandFlagShowArms, // enable arms so both armor & held items can be equipped/displayed
		HeadPose:     DefaultArmorStandHeadPose,
		BodyPose:     DefaultArmorStandBodyPose,
		LeftArmPose:  DefaultArmorStandLArmPose,
		RightArmPose: DefaultArmorStandRArmPose,
		LeftLegPose:  DefaultArmorStandLLegPose,
		RightLegPose: DefaultArmorStandRLegPose,
		Health:       DefaultArmorStandMaxHealth,
		LastHitTick:  -1000,
	}
	dt.mu.Unlock()

	if spawned := s.entities.Get(entityID); spawned != nil {
		cp := spawned.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayAddEntity,
			encodeAddEntityPacket(nil, spawned))
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySetEntityDataCB,
			s.DecorationEntityDataPacket(entityID))
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:entity.armor_stand.place", SoundSourceBlocks, x, y, z, 1.0, 1.0, 0))
	}
	return entityID, nil
}

// PlaceArmorStand places an armor stand when session right-clicks block
// (clickedX, clickedY, clickedZ) on face (0..5).
func (s *Server) PlaceArmorStand(session *PlayerSession, clickedX, clickedY, clickedZ, face int) (int32, bool) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return 0, false
	}
	if face < DirectionDown || face > DirectionEast {
		return 0, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.GameMode == GameModeAdventure {
		return 0, false
	}
	dim := world.NormalizeDimension(snap.Dimension)
	dx, dy, dz := DirectionOffset(face)
	posX, posY, posZ := clickedX+dx, clickedY+dy, clickedZ+dz
	if posY < world.MinY || posY+1 >= world.MinY+world.WorldHeight {
		return 0, false
	}
	// Armor stand is 1.975 blocks tall, so both (posX, posY, posZ) and (posX, posY+1, posZ) must be passable.
	if !s.isHangingCellUnobstructedAt(dim, posX, posY, posZ) || !s.isHangingCellUnobstructedAt(dim, posX, posY+1, posZ) {
		return 0, false
	}

	// Vanilla ArmorStandItem snaps yaw to 22.5-degree increments facing the player:
	// floor((playerYaw + 180 + 11.25) * 16 / 360) * 22.5
	rawYaw := math.Mod(float64(snap.Yaw)+180.0, 360.0)
	if rawYaw < 0 {
		rawYaw += 360.0
	}
	snappedYaw := float32(math.Floor((rawYaw+11.25)*16.0/360.0) * 22.5)

	entityID, err := s.SpawnArmorStand(dim, float64(posX)+0.5, float64(posY), float64(posZ)+0.5, snappedYaw)
	if err != nil || entityID == 0 {
		return 0, false
	}
	s.consumeDecorationItemFromPlayer(session, ArmorStandItemID)
	return entityID, true
}

// ArmorStandState returns a snapshot of the armor stand state for entityID.
func (s *Server) ArmorStandState(entityID int32) (ArmorStandState, bool) {
	if s == nil {
		return ArmorStandState{}, false
	}
	dt := s.decorationTracker()
	dt.mu.RLock()
	defer dt.mu.RUnlock()
	st, ok := dt.armorStands[entityID]
	if !ok || st == nil {
		return ArmorStandState{}, false
	}
	cp := *st
	for i := 0; i < EquipmentSlotCount; i++ {
		cp.EquipmentMeta[i] = st.EquipmentMeta[i].Clone()
	}
	return cp, true
}

// SetArmorStandEquipment sets an equipment slot (EquipmentSlotMainHand..EquipmentSlotHead)
// on the armor stand with entityID and broadcasts ClientboundSetEquipmentPacket (0x66).
func (s *Server) SetArmorStandEquipment(entityID int32, equipSlot int, stack world.ItemStack) bool {
	if s == nil || equipSlot < 0 || equipSlot >= EquipmentSlotCount {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || ent.TypeName != EntityTypeArmorStand {
		return false
	}
	dt := s.decorationTracker()
	dt.mu.Lock()
	st := dt.armorStands[entityID]
	if st == nil {
		dt.mu.Unlock()
		return false
	}
	st.Equipment[equipSlot] = stack
	st.EquipmentMeta[equipSlot] = ItemMeta{}
	eq := st.Equipment
	dim := st.Dimension
	dt.mu.Unlock()

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEquipment,
		EncodeArmorStandEquipmentPacket(entityID, eq))
	return true
}

// EquipmentSlotForItem determines the target ArmorStand EquipmentSlot (0..5)
// for a held item:
//   - Helmets / turtle_helmet / carved_pumpkin / player_head / skull -> EquipmentSlotHead (5)
//   - Chestplates / elytra -> EquipmentSlotChest (4)
//   - Leggings -> EquipmentSlotLegs (3)
//   - Boots -> EquipmentSlotFeet (2)
//   - Shield -> EquipmentSlotOffHand (1)
//   - Everything else (weapons, tools, blocks, items) -> EquipmentSlotMainHand (0)
func EquipmentSlotForItem(itemName string) int {
	norm := canonicalResourceName(itemName)
	if stats, ok := ArmorItemStats(norm); ok {
		switch stats.Slot {
		case ArmorSlotHead:
			return EquipmentSlotHead
		case ArmorSlotChest:
			return EquipmentSlotChest
		case ArmorSlotLegs:
			return EquipmentSlotLegs
		case ArmorSlotFeet:
			return EquipmentSlotFeet
		}
	}
	switch {
	case strings.HasSuffix(norm, "_helmet"),
		norm == "minecraft:carved_pumpkin",
		strings.HasSuffix(norm, "_head"),
		strings.HasSuffix(norm, "_skull"):
		return EquipmentSlotHead
	case strings.HasSuffix(norm, "_chestplate"),
		norm == "minecraft:elytra":
		return EquipmentSlotChest
	case strings.HasSuffix(norm, "_leggings"):
		return EquipmentSlotLegs
	case strings.HasSuffix(norm, "_boots"):
		return EquipmentSlotFeet
	case norm == "minecraft:shield":
		return EquipmentSlotOffHand
	default:
		return EquipmentSlotMainHand
	}
}

// ArmorStandClickedSlot maps a local vertical click offset relY (relative to
// the armor stand's feet Y) to an EquipmentSlot, matching vanilla
// ArmorStand.getClickedSlot:
//   - relY < 0.1 || relY >= 0.55 && relY < 0.9 -> Legs (or Feet if < 0.55)
//   - Specifically in vanilla:
//     [0.1, 0.55)  -> EquipmentSlotFeet (2)
//     [0.4, 1.2)   -> EquipmentSlotLegs (3) / [0.9, 1.6) -> EquipmentSlotChest (4)
//     >= 1.6       -> EquipmentSlotHead (5)
func ArmorStandClickedSlot(relY float64, isSmall bool) int {
	if isSmall {
		relY *= 2.0
	}
	switch {
	case relY >= 0.1 && relY < 0.55:
		return EquipmentSlotFeet
	case relY >= 0.9 && relY < 1.6:
		return EquipmentSlotChest
	case relY >= 0.4 && relY < 1.2:
		return EquipmentSlotLegs
	case relY >= 1.6:
		return EquipmentSlotHead
	default:
		return EquipmentSlotMainHand
	}
}

// InteractWithArmorStand handles right-clicking an armor stand to equip, swap,
// or unequip armor and hand items. If hasClickY is true, clickY is the local Y
// offset from InteractAt; otherwise when unequipping with an empty hand it
// removes the first non-empty piece in order Head -> Chest -> Legs -> Feet -> MainHand -> OffHand.
func (s *Server) InteractWithArmorStand(session *PlayerSession, entityID int32, hand int32, clickY float64, hasClickY bool) bool {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil || ent.TypeName != EntityTypeArmorStand {
		return false
	}
	if !isWithinDecorationReach(snap, ent) {
		return false
	}

	dt := s.decorationTracker()
	dt.mu.Lock()
	st := dt.armorStands[entityID]
	if st == nil || (st.Flags&ArmorStandFlagMarker) != 0 {
		dt.mu.Unlock()
		return false
	}

	invSlot, held := session.handSlotAndStack(hand)
	heldMeta := GetSlotItemMeta(session, invSlot)
	isSmall := (st.Flags & ArmorStandFlagSmall) != 0

	targetSlot := -1
	if !held.IsEmpty() {
		if canonicalResourceName(held.ResolvedID()) == "minecraft:name_tag" {
			dt.mu.Unlock()
			return false
		}
		targetSlot = EquipmentSlotForItem(held.ResolvedID())
		if (targetSlot == EquipmentSlotMainHand || targetSlot == EquipmentSlotOffHand) && (st.Flags&ArmorStandFlagShowArms) == 0 {
			dt.mu.Unlock()
			return false
		}
	} else {
		// Empty hand: unequip clicked slot if occupied, else find first occupied slot.
		if hasClickY {
			clicked := ArmorStandClickedSlot(clickY, isSmall)
			if !st.Equipment[clicked].IsEmpty() {
				targetSlot = clicked
			}
		}
		if targetSlot < 0 {
			for _, candidate := range []int{
				EquipmentSlotHead,
				EquipmentSlotChest,
				EquipmentSlotLegs,
				EquipmentSlotFeet,
				EquipmentSlotMainHand,
				EquipmentSlotOffHand,
			} {
				if !st.Equipment[candidate].IsEmpty() {
					targetSlot = candidate
					break
				}
			}
		}
		if targetSlot < 0 {
			dt.mu.Unlock()
			return false
		}
	}

	prevStandItem := st.Equipment[targetSlot]
	prevStandMeta := st.EquipmentMeta[targetSlot].Clone()

	// Check disabled slots mask (both simple 1<<slot and vanilla 1<<(slot+8) / 1<<(slot+16)).
	if IsArmorStandSlotDisabled(st.DisabledSlots, targetSlot, held.IsEmpty(), !prevStandItem.IsEmpty()) {
		dt.mu.Unlock()
		return false
	}

	if held.IsEmpty() {
		// Unequip from armor stand into player's hand (or inventory).
		st.Equipment[targetSlot] = world.ItemStack{}
		st.EquipmentMeta[targetSlot] = ItemMeta{}
		eq := st.Equipment
		dim := st.Dimension
		dt.mu.Unlock()

		session.SetInventorySlot(invSlot, prevStandItem)
		SetSlotItemMeta(session, invSlot, prevStandMeta)

		cp := ent.ChunkPos()
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEquipment,
			EncodeArmorStandEquipmentPacket(entityID, eq))
		return true
	}

	// Equipping or swapping 1 item from player's hand into targetSlot.
	if held.Count > 1 && !prevStandItem.IsEmpty() && snap.GameMode != GameModeCreative {
		// Vanilla swapItem refuses to swap a stacked held item (count > 1) into an already occupied slot.
		dt.mu.Unlock()
		return false
	}

	equipStack := world.NewItemStack(held.ResolvedItemID(), 1)
	if equipStack.IsEmpty() {
		equipStack = world.NewNamedItemStack(held.ResolvedID(), 1)
	}
	st.Equipment[targetSlot] = equipStack
	st.EquipmentMeta[targetSlot] = heldMeta.Clone()
	eq := st.Equipment
	dim := st.Dimension
	dt.mu.Unlock()

	if !prevStandItem.IsEmpty() {
		// Direct swap with the single held item.
		session.SetInventorySlot(invSlot, prevStandItem)
		SetSlotItemMeta(session, invSlot, prevStandMeta)
	} else if held.Count <= 1 {
		session.SetInventorySlot(invSlot, world.ItemStack{})
		SetSlotItemMeta(session, invSlot, ItemMeta{})
	} else {
		session.SetInventorySlot(invSlot, world.NewItemStack(held.ResolvedItemID(), held.Count-1))
	}

	cp := ent.ChunkPos()
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlaySetEquipment,
		EncodeArmorStandEquipmentPacket(entityID, eq))
	s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
		EncodeSoundPacket("minecraft:item.armor.equip_generic", SoundSourcePlayers, ent.X, ent.Y+1.0, ent.Z, 1.0, 1.0, 0))
	return true
}

// AttackArmorStand handles a player left-clicking (attacking) an armor stand:
//   - In Creative mode: breaks on the first hit.
//   - In Survival/Adventure mode:
//   - First hit (or hit > 75 ticks after the previous hit): records the hit tick,
//     broadcasts EntityEventArmorStandHit (32) and entity.armor_stand.hit sound.
//   - Second hit within 75 ticks: breaks the armor stand, drops minecraft:armor_stand
//     and all equipped armor/hand items, and broadcasts entity.armor_stand.break.
func (s *Server) AttackArmorStand(session *PlayerSession, entityID int32) (handled bool, broken bool) {
	if s == nil || s.entities == nil {
		return false, false
	}
	isCreative := false
	if session != nil {
		snap := session.Snapshot()
		if snap.GameMode == GameModeSpectator || snap.Health <= 0 {
			return false, false
		}
		isCreative = snap.GameMode == GameModeCreative
	}
	ent := s.entities.Get(entityID)
	if ent == nil || ent.TypeName != EntityTypeArmorStand {
		return false, false
	}
	if session != nil && !isWithinDecorationReach(session.Snapshot(), ent) {
		return false, false
	}

	gameTime, _ := s.WorldTime()
	// Also combine with entity tracker tick ID so two-hit window works even when
	// tests don't advance the world clock between hits.
	nowTick := gameTime
	if tr := s.entityTracker(); tr != nil {
		if aiTick := int64(tr.currentAITickID()); aiTick > nowTick {
			nowTick = aiTick
		}
	}

	dt := s.decorationTracker()
	dt.mu.Lock()
	st := dt.armorStands[entityID]
	if st == nil || st.Invulnerable || (st.Flags&ArmorStandFlagMarker) != 0 {
		dt.mu.Unlock()
		return false, false
	}

	dim := st.Dimension
	cp := ent.ChunkPos()

	if !isCreative && nowTick-st.LastHitTick > ArmorStandTwoHitWindowTicks {
		st.LastHitTick = nowTick
		dt.mu.Unlock()

		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, protocol.PlayEntityEvent,
			EncodeEntityEventPacket(entityID, EntityEventArmorStandHit))
		s.BroadcastDimensionChunk(dim, cp.X, cp.Z, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:entity.armor_stand.hit", SoundSourceBlocks, ent.X, ent.Y+1.0, ent.Z, 1.0, 1.0, 0))
		return true, false
	}

	eq := st.Equipment
	delete(dt.armorStands, entityID)
	dt.mu.Unlock()

	s.destroyArmorStandWithDrops(ent, dim, cp.X, cp.Z, eq, !isCreative)
	return true, true
}
