// Survival core state, inventory/pickup/drop/swap actions, pick-block/pick-entity
// handlers, and survival clientbound packet encoders.
package server

import (
	"math"
	"strings"
	"sync"
	"sync/atomic"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Serverbound player_action status values (protocol 775).
const (
	PlayerActionStartDestroyBlock   = 0
	PlayerActionAbortDestroyBlock   = 1
	PlayerActionStopDestroyBlock    = 2
	PlayerActionDropAllItems        = 3
	PlayerActionDropItem            = 4
	PlayerActionSwapItemWithOffHand = 6
)

// Serverbound client_command action values (protocol 775).
const (
	ClientCommandPerformRespawn = 0
	ClientCommandRequestStats   = 1
)

// Survival gameplay constants.
const (
	MaxItemStackSize           int32   = 64
	ItemPickupHorizontalRadius float64 = 1.5
	ItemPickupVerticalRadius   float64 = 1.5
	ItemMaxAgeTicks            int     = 6000
	FallDamageThreshold        float64 = 3.0
)

type playerSurvivalState struct {
	mu                   sync.Mutex
	fallDistance         float64
	dead                 bool
	deathTicks           int
	removedAfterDeath    bool
	hasLastDeathLocation bool
	lastDeathDim         string
	lastDeathPos         [3]int32
	respawnSeq           uint32
	entitySyncFn         func()
	drawingWeapon        string
	drawingHand          int32
	usingSpyglass        bool
	spyglassHand         int32
	ticksFrozen          int
	freezeTickCounter    int
	bubbleVX             float64
	bubbleVY             float64
	bubbleVZ             float64
	inBubble             atomic.Bool
	hasCooldowns         atomic.Bool
	itemCooldowns        map[string]int
}

var playerSurvivalStates sync.Map // map[*PlayerSession]*playerSurvivalState

func peekSurvivalState(session *PlayerSession) *playerSurvivalState {
	if session == nil {
		return nil
	}
	if v, ok := playerSurvivalStates.Load(session); ok {
		return v.(*playerSurvivalState)
	}
	return nil
}

func getSurvivalState(session *PlayerSession) *playerSurvivalState {
	if session == nil {
		return nil
	}
	if v, ok := playerSurvivalStates.Load(session); ok {
		return v.(*playerSurvivalState)
	}
	actual, _ := playerSurvivalStates.LoadOrStore(session, &playerSurvivalState{})
	return actual.(*playerSurvivalState)
}

// IsItemOnCooldown reports whether itemID (or its canonical cooldown group) is currently on cooldown for session.
func (session *PlayerSession) IsItemOnCooldown(itemID string) bool {
	if session == nil {
		return false
	}
	st := peekSurvivalState(session)
	if st == nil || !st.hasCooldowns.Load() {
		return false
	}
	key := canonicalResourceName(itemID)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.itemCooldowns == nil {
		return false
	}
	return st.itemCooldowns[key] > 0
}

// SetItemCooldown sets a cooldown in ticks for itemID on session.
func (session *PlayerSession) SetItemCooldown(itemID string, ticks int) {
	if session == nil {
		return
	}
	key := canonicalResourceName(itemID)
	st := getSurvivalState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.itemCooldowns == nil {
		if ticks <= 0 {
			return
		}
		st.itemCooldowns = make(map[string]int)
	}
	if ticks <= 0 {
		delete(st.itemCooldowns, key)
	} else {
		st.itemCooldowns[key] = ticks
	}
	st.hasCooldowns.Store(len(st.itemCooldowns) > 0)
}

// TickItemCooldowns decrements active item cooldown timers by 1 tick.
func (session *PlayerSession) TickItemCooldowns() {
	if session == nil {
		return
	}
	st := peekSurvivalState(session)
	if st == nil || !st.hasCooldowns.Load() {
		return
	}
	st.mu.Lock()
	for k, v := range st.itemCooldowns {
		if v <= 1 {
			delete(st.itemCooldowns, k)
		} else {
			st.itemCooldowns[k] = v - 1
		}
	}
	if len(st.itemCooldowns) == 0 {
		st.hasCooldowns.Store(false)
	}
	st.mu.Unlock()
}

// Health returns the player's current health points.
func (session *PlayerSession) Health() float32 {
	if session == nil {
		return 0
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	return session.health
}

// AddItemToInventory merges stack into the player's inventory (preferring hotbar
// slots 36..44, then main inventory slots 9..35) and returns the number of items
// added along with the container slot indices that changed.
func (session *PlayerSession) AddItemToInventory(stack world.ItemStack) (added int32, changedSlots []int) {
	if session == nil || stack.IsEmpty() {
		return 0, nil
	}
	itemID := stack.ResolvedItemID()
	if itemID <= 0 {
		return 0, nil
	}
	remaining := stack.Count
	maxStack := int32(MaxItemStackSize)
	if IsShulkerBoxItemOrBlock(stack.ResolvedID()) {
		maxStack = 1
	}

	session.mu.Lock()
	defer session.mu.Unlock()

	// 1. Merge into existing non-full stacks of the same item: hotbar first, then main inventory.
	mergeSlotRange := func(start, end int) {
		for slot := start; slot < end && remaining > 0; slot++ {
			cur := session.inventory[slot]
			if cur.IsEmpty() || cur.ResolvedItemID() != itemID || cur.Count >= maxStack {
				continue
			}
			space := maxStack - cur.Count
			take := remaining
			if take > space {
				take = space
			}
			cur.Count += take
			session.inventory[slot] = world.NewItemStack(itemID, cur.Count)
			remaining -= take
			added += take
			changedSlots = append(changedSlots, slot)
		}
	}
	if maxStack > 1 {
		mergeSlotRange(world.HotbarContainerOffset, world.HotbarContainerOffset+world.HotbarSlotCount)
		mergeSlotRange(9, world.HotbarContainerOffset)
	}

	// 2. Fill empty slots: hotbar first, then main inventory.
	fillEmptyRange := func(start, end int) {
		for slot := start; slot < end && remaining > 0; slot++ {
			if !session.inventory[slot].IsEmpty() {
				continue
			}
			take := remaining
			if take > maxStack {
				take = maxStack
			}
			session.inventory[slot] = world.NewItemStack(itemID, take)
			remaining -= take
			added += take
			changedSlots = append(changedSlots, slot)
		}
	}
	fillEmptyRange(world.HotbarContainerOffset, world.HotbarContainerOffset+world.HotbarSlotCount)
	fillEmptyRange(9, world.HotbarContainerOffset)

	return added, changedSlots
}

// SpawnItemEntity spawns a minecraft:item entity carrying stack at (x, y, z)
// in the Overworld and broadcasts its creation and item metadata to nearby players.
func (s *Server) SpawnItemEntity(x, y, z float64, stack world.ItemStack) (int32, *world.Entity) {
	return s.SpawnItemEntityInDimension(world.DimensionOverworld, x, y, z, stack)
}

// SpawnItemEntityInDimension spawns a minecraft:item entity carrying stack at (x, y, z)
// in dim and broadcasts its creation and item metadata to nearby players in dim.
func (s *Server) SpawnItemEntityInDimension(dim string, x, y, z float64, stack world.ItemStack) (int32, *world.Entity) {
	if s == nil || s.entities == nil || stack.IsEmpty() {
		return 0, nil
	}
	itemID := stack.ResolvedItemID()
	if itemID <= 0 {
		return 0, nil
	}
	dim = world.NormalizeDimension(dim)
	normalized := world.NewItemStack(itemID, stack.Count)
	typeID := ResolveEntityTypeID(world.ItemEntityTypeName)
	if typeID < 0 {
		typeID = 0
	}
	ent := world.NewItemEntity(x, y, z, normalized, typeID)
	ent.Dimension = dim
	id := s.entities.Add(ent)
	saved := s.entities.Get(id)
	if saved != nil {
		pos := saved.ChunkPos()
		s.BroadcastDimensionChunk(dim, pos.X, pos.Z, protocol.PlayAddEntity, encodeAddEntityPacket(nil, saved))
		s.BroadcastDimensionChunk(dim, pos.X, pos.Z, protocol.PlaySetEntityData, EncodeItemEntityData(id, normalized))
	}
	return id, saved
}

// EncodeItemEntityData encodes a clientbound set_entity_data packet body for a
// minecraft:item entity's ItemStack (synched entity data index 8, serializer 7).
func EncodeItemEntityData(entityID int32, stack world.ItemStack) []byte {
	w := protocol.NewWriter(24)
	w.VarInt(entityID)
	w.Byte(8)   // ItemEntity.DATA_ITEM accessor ID
	w.VarInt(7) // EntityDataSerializers.ITEM_STACK
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
	} else {
		w.VarInt(stack.Count)
		w.VarInt(itemID)
		w.VarInt(0) // added components
		w.VarInt(0) // removed components
	}
	w.Byte(0xFF) // end of synched entity data list
	return w.Bytes()
}

// EncodeTakeItemEntity encodes a clientbound take_item_entity (0x7c) packet body.
func EncodeTakeItemEntity(itemEntityID, collectorEntityID, amount int32) []byte {
	w := protocol.NewWriter(16)
	w.VarInt(itemEntityID)
	w.VarInt(collectorEntityID)
	w.VarInt(amount)
	return w.Bytes()
}

// EncodeHurtAnimation encodes a clientbound hurt_animation (0x2a) packet body.
func EncodeHurtAnimation(entityID int32, yaw float32) []byte {
	w := protocol.NewWriter(12)
	w.VarInt(entityID)
	w.Float32(yaw)
	return w.Bytes()
}

// EncodeSetHealth encodes a clientbound set_health (0x68) packet body.
func EncodeSetHealth(health float32, food int32, saturation float32) []byte {
	w := protocol.NewWriter(16)
	w.Float32(health)
	w.VarInt(food)
	w.Float32(saturation)
	return w.Bytes()
}

// EncodePlayerCombatKill encodes a clientbound player_combat_kill (0x44) packet body.
func EncodePlayerCombatKill(playerEntityID int32, message string) []byte {
	w := protocol.NewWriter(len(message) + 16)
	w.VarInt(playerEntityID)
	w.Raw(nbt.Marshal(nbt.String(message)))
	return w.Bytes()
}

// EncodeRespawnPacket encodes a clientbound respawn (0x52) packet body for
// protocol 775 (CommonPlayerSpawnInfo + dataToKeep).
func EncodeRespawnPacket(gameMode uint8) []byte {
	return EncodeDimensionRespawnPacket(world.DimensionOverworld, gameMode, 0, 0)
}

func encodeContainerSetSlotPacket(stateID int32, slot int, stack world.ItemStack) []byte {
	w := protocol.NewWriter(32)
	w.VarInt(0) // containerId 0 = player inventory
	w.VarInt(stateID)
	w.Uint16(uint16(int16(slot)))
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
	} else {
		w.VarInt(stack.Count)
		w.VarInt(itemID)
		w.VarInt(0)
		w.VarInt(0)
	}
	return w.Bytes()
}

func encodeContainerSetContentPacket(stateID int32, inv [world.PlayerInventorySlots]world.ItemStack) []byte {
	w := protocol.NewWriter(256)
	w.VarInt(0) // containerId 0 = player inventory
	w.VarInt(stateID)
	w.VarInt(world.PlayerInventorySlots)
	for i := 0; i < world.PlayerInventorySlots; i++ {
		stack := inv[i]
		itemID := stack.ResolvedItemID()
		if stack.IsEmpty() || itemID <= 0 {
			w.VarInt(0)
		} else {
			w.VarInt(stack.Count)
			w.VarInt(itemID)
			w.VarInt(0)
			w.VarInt(0)
		}
	}
	w.VarInt(0) // carried item (empty)
	return w.Bytes()
}

// HeldInventorySlot returns the container slot index (36..44, or fallback 0..8)
// of the player's currently selected hotbar slot, or -1 if session is nil.
func (session *PlayerSession) HeldInventorySlot() int {
	if session == nil {
		return -1
	}
	session.mu.RLock()
	defer session.mu.RUnlock()
	sel := int(session.selectedSlot)
	if sel < 0 || sel >= world.HotbarSlotCount {
		sel = 0
	}
	slot := world.HotbarContainerOffset + sel
	if session.inventory[slot].IsEmpty() && !session.inventory[sel].IsEmpty() {
		return sel
	}
	return slot
}

// HeldItemMeta returns the ItemMeta (enchantments, durability damage, custom name)
// associated with the player's currently held hotbar slot.
func (session *PlayerSession) HeldItemMeta() ItemMeta {
	slot := session.HeldInventorySlot()
	if slot < 0 {
		return ItemMeta{}
	}
	return GetSlotItemMeta(session, slot)
}

// ConsumeHeldItem decrements the player's currently selected hotbar stack by
// count when in survival mode and sends container_set_slot to the client.
func (s *Server) ConsumeHeldItem(session *PlayerSession, count int32) (slot int, updated world.ItemStack, ok bool) {
	if session == nil || count <= 0 {
		return -1, world.ItemStack{}, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeCreative {
		return int(world.HotbarContainerOffset + snap.SelectedSlot), session.HeldItem(), true
	}
	if snap.GameMode != GameModeSurvival {
		return -1, world.ItemStack{}, false
	}

	session.mu.Lock()
	sel := int(session.selectedSlot)
	if sel < 0 || sel >= world.HotbarSlotCount {
		sel = 0
	}
	slot = world.HotbarContainerOffset + sel
	cur := session.inventory[slot]
	if cur.IsEmpty() {
		// Fallback to legacy slot index 0..8 if used.
		if !session.inventory[sel].IsEmpty() {
			slot = sel
			cur = session.inventory[sel]
		} else {
			session.mu.Unlock()
			return -1, world.ItemStack{}, false
		}
	}
	if cur.Count < count {
		session.mu.Unlock()
		return -1, world.ItemStack{}, false
	}
	remaining := cur.Count - count
	if remaining <= 0 {
		updated = world.ItemStack{}
	} else {
		updated = world.NewItemStack(cur.ResolvedItemID(), remaining)
	}
	session.inventory[slot] = updated
	session.containerStateID++
	if session.containerStateID <= 0 {
		session.containerStateID = 1
	}
	stateID := session.containerStateID
	send := session.send
	session.mu.Unlock()
	if updated.IsEmpty() {
		ClearSlotShulkerBoxData(session, slot)
		SetSlotItemMeta(session, slot, ItemMeta{})
	}

	if send != nil {
		_ = send(protocol.PlayContainerSetSlot, encodeContainerSetSlotPacket(stateID, slot, updated))
	}
	return slot, updated, true
}

// ConsumeInventorySlotItem decrements the item stack in a specific player
// inventory slot (including hotbar and OffHandContainerSlot) by count when in
// Survival or Adventure mode, clears slot metadata when depleted, syncs remote
// tracking state, and sends PlayContainerSetSlot with full item components.
func (s *Server) ConsumeInventorySlotItem(session *PlayerSession, slot int, count int32) (updated world.ItemStack, ok bool) {
	if s == nil || session == nil || count <= 0 || slot < 0 || slot >= world.PlayerInventorySlots {
		return world.ItemStack{}, false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeCreative {
		return session.InventorySlot(slot), true
	}
	if snap.GameMode != GameModeSurvival && snap.GameMode != GameModeAdventure {
		return world.ItemStack{}, false
	}

	session.mu.Lock()
	cur := session.inventory[slot]
	if cur.IsEmpty() || cur.Count < count {
		session.mu.Unlock()
		return world.ItemStack{}, false
	}
	remaining := cur.Count - count
	if remaining <= 0 {
		updated = world.ItemStack{}
	} else {
		updated = cur
		updated.Count = remaining
	}
	session.inventory[slot] = updated
	session.containerStateID++
	if session.containerStateID <= 0 {
		session.containerStateID = 1
	}
	send := session.send
	session.mu.Unlock()

	if updated.IsEmpty() {
		ClearSlotBannerMeta(session, slot)
		ClearSlotLodestoneTracker(session, slot)
		ClearSlotShulkerBoxData(session, slot)
		SetSlotItemMeta(session, slot, ItemMeta{})
	}
	syncRemotePlayerInventorySlot(s, session, slot)
	if send != nil {
		_ = send(protocol.PlayContainerSetSlot, EncodePlayerSlotSetPacket(session, slot))
	}
	return updated, true
}

// TryPickupItems checks for nearby dropped item entities around session, adds
// them to the player's inventory, sends take_item_entity + container_set_slot,
// and removes or decrements the picked-up item entities. Returns total items picked up.
func (s *Server) TryPickupItems(session *PlayerSession) int32 {
	if s == nil || s.entities == nil || session == nil {
		return 0
	}
	session.mu.RLock()
	gm := session.gameMode
	health := session.health
	px, py, pz := session.position[0], session.position[1], session.position[2]
	session.mu.RUnlock()
	if gm == GameModeSpectator || health <= 0 {
		return 0
	}
	playerDim := session.Dimension()
	if playerDim != world.DimensionOverworld {
		playerDim = world.NormalizeDimension(playerDim)
	}

	var totalPickedUp int32
	if s.entities.Count() > 0 {
		cx := int32(int64(math.Floor(px)) >> 4)
		cz := int32(int64(math.Floor(pz)) >> 4)
		var candIDsBuf [8]int32
		candIDs := candIDsBuf[:0]
		s.entities.ForEachInChunkRange(cx, cz, 1, func(ent world.Entity) {
			if !ent.IsItem() || ent.IsExperienceOrb() || ent.PickupDelay > 0 || ent.Item.IsEmpty() {
				return
			}
			if ent.EffectiveDimension() != playerDim {
				return
			}
			if math.Abs(ent.X-px) > ItemPickupHorizontalRadius ||
				math.Abs(ent.Z-pz) > ItemPickupHorizontalRadius ||
				math.Abs(ent.Y-py) > ItemPickupVerticalRadius {
				return
			}
			candIDs = append(candIDs, ent.ID)
		})

		for _, entID := range candIDs {
			// Re-fetch under lock to ensure the entity wasn't already picked up.
			live := s.entities.Get(entID)
			if live == nil || !live.IsItem() || live.IsExperienceOrb() || live.PickupDelay > 0 || live.Item.IsEmpty() || live.EffectiveDimension() != playerDim {
				continue
			}

			added, changedSlots := session.AddItemToInventory(live.Item)
			if added <= 0 {
				continue
			}
			if fishMeta, ok := s.DroppedFishingItemMeta(live.ID); ok && !fishMeta.IsEmpty() {
				for _, slot := range changedSlots {
					SetSlotItemMeta(session, slot, fishMeta)
				}
			}
			if hornInst, ok := s.DroppedGoatHornInstrument(live.ID); ok && hornInst != "" {
				for _, slot := range changedSlots {
					SetSlotGoatHornInstrument(session, slot, hornInst)
				}
			}
			if mapID, ok := s.DroppedMapEntityID(live.ID); ok {
				for _, slot := range changedSlots {
					SetSlotMapID(session, slot, mapID)
				}
			}
			if omenAmp, ok := s.DroppedOminousBottleAmplifier(live.ID); ok && IsOminousBottleItem(live.Item) {
				for _, slot := range changedSlots {
					SetSlotOminousBottleAmplifier(session, slot, omenAmp)
				}
				if added >= live.Item.Count {
					s.TakeDroppedOminousBottleAmplifier(live.ID)
				}
			}
			if potionType, ok := s.DroppedPotionEntityType(live.ID); ok && IsPotionOrTippedArrowItem(live.Item) {
				for _, slot := range changedSlots {
					SetSlotPotionType(session, slot, potionType)
				}
				if added >= live.Item.Count {
					s.TakeDroppedPotionEntityType(live.ID)
				}
			}
			hasBundleContents := false
			if bundleItems, ok := s.DroppedBundleContents(live.ID); ok && len(bundleItems) > 0 {
				hasBundleContents = true
				for _, slot := range changedSlots {
					SetSlotBundleContents(session, slot, bundleItems)
				}
			}
			if shData, ok := s.DroppedShulkerBoxItemData(live.ID); ok && IsShulkerBoxItemOrBlock(live.Item.ResolvedID()) {
				for _, slot := range changedSlots {
					SetSlotShulkerBoxData(session, slot, shData)
					if shData.CustomName != "" {
						meta := GetSlotItemMeta(session, slot)
						meta.CustomName = shData.CustomName
						SetSlotItemMeta(session, slot, meta)
					}
				}
				if added >= live.Item.Count {
					s.TakeDroppedShulkerBoxItemData(live.ID)
				}
			}
			if bPatterns, bName, ok := s.DroppedBannerData(live.ID); ok && IsBannerItem(live.Item.ResolvedID()) {
				for _, slot := range changedSlots {
					if !bPatterns.IsEmpty() {
						SetSlotBannerPatterns(session, slot, bPatterns)
					}
					if bName != nil && bName.PlainText() != "" {
						meta := GetSlotItemMeta(session, slot)
						meta.CustomName = bName.PlainText()
						SetSlotItemMeta(session, slot, meta)
					}
				}
				if added >= live.Item.Count {
					s.TakeDroppedBannerData(live.ID)
				}
			}
			totalPickedUp += added
			pickedStack := world.NewItemStack(live.Item.ResolvedItemID(), added)
			if pickedStack.ID == "" {
				pickedStack.ID = live.Item.ResolvedID()
			}
			s.RecordItemPickedUp(session, pickedStack.ResolvedID(), added)
			s.TriggerItemAcquired(session, pickedStack)
			s.UnlockRecipesForItem(session, pickedStack)

			chunkPos := live.ChunkPos()
			s.BroadcastDimensionChunk(playerDim, chunkPos.X, chunkPos.Z, protocol.PlayTakeItemEntity,
				EncodeTakeItemEntity(live.ID, session.EntityID, added))

			if session.send != nil {
				if hasBundleContents {
					s.syncPlayerInventoryContainer(session)
				} else {
					for _, slot := range changedSlots {
						stateID := session.NextContainerStateID()
						slotStack := session.InventorySlot(slot)
						_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithPotion(0, stateID, slot, slotStack, GetSlotPotionType(session, slot)))
					}
				}
			}

			if added >= live.Item.Count {
				s.entities.Remove(live.ID)
				s.BroadcastDimensionChunk(playerDim, chunkPos.X, chunkPos.Z, protocol.PlayRemoveEntities,
					encodeRemoveEntitiesPacket(nil, []int32{live.ID}))
			} else {
				remaining := world.NewItemStack(live.Item.ResolvedItemID(), live.Item.Count-added)
				s.entities.Update(live.ID, func(e *world.Entity) {
					e.Item = remaining
				})
				s.BroadcastDimensionChunk(playerDim, chunkPos.X, chunkPos.Z, protocol.PlaySetEntityData,
					EncodeItemEntityData(live.ID, remaining))
			}
		}
	}
	if v, ok := serverRangedManagers.Load(s); ok {
		mgr := v.(*rangedWeaponsManager)
		mgr.mu.Lock()
		hasProj := len(mgr.arrows) > 0 || len(mgr.tridents) > 0
		mgr.mu.Unlock()
		if hasProj {
			totalPickedUp += s.TryPickupGroundedProjectiles(session)
		}
	}
	if totalPickedUp > 0 {
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
	}
	return totalPickedUp
}

// DropSelectedItem drops 1 item (dropAll == false, Q) or the entire held stack
// (dropAll == true, Ctrl+Q) from session's selected hotbar slot into the world
// in front of the player, preserving metadata and recording drop statistics.
func (s *Server) DropSelectedItem(session *PlayerSession, dropAll bool) (int32, world.ItemStack) {
	if s == nil || session == nil || session.IsDead() {
		return 0, world.ItemStack{}
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return 0, world.ItemStack{}
	}
	invSlot := session.HeldInventorySlot()
	if invSlot < 0 || invSlot >= world.PlayerInventorySlots {
		return 0, world.ItemStack{}
	}
	cur := session.InventorySlot(invSlot)
	if cur.IsEmpty() {
		return 0, world.ItemStack{}
	}
	dropCount := int32(1)
	if dropAll || cur.Count <= 1 {
		dropCount = cur.Count
	}
	dropped := world.NewItemStack(cur.ResolvedItemID(), dropCount)
	fullData := getPlayerSlotData(session, invSlot)
	isOminousBottle := IsOminousBottleItem(cur)
	slotOminousAmp := GetSlotOminousBottleAmplifier(session, invSlot)
	s.StopUsingSpyglass(session)

	rem := cur.Count - dropCount
	if rem <= 0 {
		setPlayerSlotData(session, invSlot, containerSlotData{})
		clearSlotOminousBottleAmplifier(session, invSlot)
	} else {
		session.SetInventorySlot(invSlot, world.NewItemStack(cur.ResolvedItemID(), rem))
	}

	tr := getContainerTracker(session)
	tr.syncMu.Lock()
	updatedSlot := getPlayerSlotData(session, invSlot)
	if tr.remoteContainerID == 0 && invSlot >= 0 && invSlot < len(tr.remoteSlots) {
		tr.remoteSlots[invSlot] = updatedSlot.ToHashedStack()
	}
	if session.send != nil {
		_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSlotFromSlotData(0, session.NextContainerStateID(), invSlot, updatedSlot))
	}
	tr.syncMu.Unlock()
	s.TriggerInventoryChanged(session)

	entID, _ := s.SpawnPlayerDroppedItem(session, fullData.WithCount(dropCount))
	if entID > 0 && isOminousBottle {
		s.AssociateDroppedOminousBottleAmplifier(entID, slotOminousAmp)
	}
	s.RecordItemDropped(session, dropped.ResolvedID(), dropped.Count)
	return entID, dropped
}

// SwapHeldWithOffhand swaps the player's currently selected hotbar slot with
// OffHandContainerSlot (slot 45), preserving all item metadata/components and
// broadcasting updated equipment to nearby players.
func (s *Server) SwapHeldWithOffhand(session *PlayerSession) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	if session.Snapshot().GameMode == GameModeSpectator {
		return false
	}
	mainSlot := session.HeldInventorySlot()
	if mainSlot < 0 || mainSlot >= world.PlayerInventorySlots {
		return false
	}
	offSlot := OffHandContainerSlot
	mainStack := session.InventorySlot(mainSlot)
	offStack := session.InventorySlot(offSlot)
	if mainStack.IsEmpty() && offStack.IsEmpty() {
		return false
	}

	mainMeta := GetSlotItemMeta(session, mainSlot)
	offMeta := GetSlotItemMeta(session, offSlot)
	mainPotion := GetSlotPotionType(session, mainSlot)
	offPotion := GetSlotPotionType(session, offSlot)
	mainTrim, _ := GetSlotArmorTrim(session, mainSlot)
	offTrim, _ := GetSlotArmorTrim(session, offSlot)
	mainStar, hasMainStar := GetSlotFireworkStar(session, mainSlot)
	offStar, hasOffStar := GetSlotFireworkStar(session, offSlot)
	mainFW, hasMainFW := GetSlotFireworks(session, mainSlot)
	offFW, hasOffFW := GetSlotFireworks(session, offSlot)
	mainBanner := GetSlotBannerPatterns(session, mainSlot)
	offBanner := GetSlotBannerPatterns(session, offSlot)
	mainHorn := GetSlotGoatHornInstrument(session, mainSlot)
	offHorn := GetSlotGoatHornInstrument(session, offSlot)
	mainMapID, hasMainMap := GetSlotMapID(session, mainSlot)
	offMapID, hasOffMap := GetSlotMapID(session, offSlot)
	mainBundle := GetSlotBundleContents(session, mainSlot)
	offBundle := GetSlotBundleContents(session, offSlot)
	mainBundleSel := GetSlotBundleSelectedIndex(session, mainSlot)
	offBundleSel := GetSlotBundleSelectedIndex(session, offSlot)
	mainWB, hasMainWB := GetSlotWritableBook(session, mainSlot)
	offWB, hasOffWB := GetSlotWritableBook(session, offSlot)
	mainWrB, hasMainWrB := GetSlotWrittenBook(session, mainSlot)
	offWrB, hasOffWrB := GetSlotWrittenBook(session, offSlot)
	mainShulker, _ := GetSlotShulkerBoxData(session, mainSlot)
	offShulker, _ := GetSlotShulkerBoxData(session, offSlot)
	s.StopUsingSpyglass(session)

	session.SetInventorySlot(mainSlot, offStack)
	session.SetInventorySlot(offSlot, mainStack)
	SetSlotItemMeta(session, mainSlot, offMeta)
	SetSlotItemMeta(session, offSlot, mainMeta)
	SetSlotShulkerBoxData(session, mainSlot, offShulker)
	SetSlotShulkerBoxData(session, offSlot, mainShulker)
	SetSlotPotionType(session, mainSlot, offPotion)
	SetSlotPotionType(session, offSlot, mainPotion)
	SetSlotArmorTrim(session, mainSlot, offTrim)
	SetSlotArmorTrim(session, offSlot, mainTrim)
	SetSlotGoatHornInstrument(session, mainSlot, offHorn)
	SetSlotGoatHornInstrument(session, offSlot, mainHorn)
	if hasOffMap {
		SetSlotMapID(session, mainSlot, offMapID)
	} else {
		ClearSlotMapID(session, mainSlot)
	}
	if hasMainMap {
		SetSlotMapID(session, offSlot, mainMapID)
	} else {
		ClearSlotMapID(session, offSlot)
	}
	SetSlotBundleContents(session, mainSlot, offBundle)
	SetSlotBundleContents(session, offSlot, mainBundle)
	SetSlotBundleSelectedIndex(session, mainSlot, offBundleSel)
	SetSlotBundleSelectedIndex(session, offSlot, mainBundleSel)
	if hasOffWB {
		SetSlotWritableBook(session, mainSlot, offWB)
	} else {
		ClearSlotWritableBook(session, mainSlot)
	}
	if hasMainWB {
		SetSlotWritableBook(session, offSlot, mainWB)
	} else {
		ClearSlotWritableBook(session, offSlot)
	}
	if hasOffWrB {
		SetSlotWrittenBook(session, mainSlot, offWrB)
	} else {
		ClearSlotWrittenBook(session, mainSlot)
	}
	if hasMainWrB {
		SetSlotWrittenBook(session, offSlot, mainWrB)
	} else {
		ClearSlotWrittenBook(session, offSlot)
	}
	if hasOffStar {
		SetSlotFireworkStar(session, mainSlot, offStar)
	} else {
		ClearSlotFireworkStar(session, mainSlot)
	}
	if hasMainStar {
		SetSlotFireworkStar(session, offSlot, mainStar)
	} else {
		ClearSlotFireworkStar(session, offSlot)
	}
	if hasOffFW {
		SetSlotFireworks(session, mainSlot, offFW)
	} else {
		ClearSlotFireworks(session, mainSlot)
	}
	if hasMainFW {
		SetSlotFireworks(session, offSlot, mainFW)
	} else {
		ClearSlotFireworks(session, offSlot)
	}
	SetSlotBannerPatterns(session, mainSlot, offBanner)
	SetSlotBannerPatterns(session, offSlot, mainBanner)
	SwapSlotOminousBottleAmplifier(session, mainSlot, offSlot)

	if session.send != nil {
		stateID := session.NextContainerStateID()
		_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, stateID, mainSlot, offStack))
		_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, stateID, offSlot, mainStack))
	}
	s.syncPlayerInventoryContainer(session)
	s.TriggerInventoryChanged(session)
	return true
}

func pickBlockItemName(state uint16) string {
	bname := world.BlockName(state)
	if bname == "" || bname == "minecraft:air" || bname == "minecraft:cave_air" || bname == "minecraft:void_air" {
		return ""
	}
	switch bname {
	case "minecraft:redstone_wire":
		return "minecraft:redstone"
	case "minecraft:wheat":
		return "minecraft:wheat_seeds"
	case "minecraft:carrots":
		return "minecraft:carrot"
	case "minecraft:potatoes":
		return "minecraft:potato"
	case "minecraft:beetroots":
		return "minecraft:beetroot_seeds"
	case "minecraft:melon_stem", "minecraft:attached_melon_stem":
		return "minecraft:melon_seeds"
	case "minecraft:pumpkin_stem", "minecraft:attached_pumpkin_stem":
		return "minecraft:pumpkin_seeds"
	case "minecraft:sweet_berry_bush":
		return "minecraft:sweet_berries"
	case "minecraft:cave_vines", "minecraft:cave_vines_plant":
		return "minecraft:glow_berries"
	case "minecraft:kelp_plant":
		return "minecraft:kelp"
	case "minecraft:tall_seagrass":
		return "minecraft:seagrass"
	case "minecraft:bamboo_sapling":
		return "minecraft:bamboo"
	case "minecraft:cocoa":
		return "minecraft:cocoa_beans"
	case "minecraft:tripwire":
		return "minecraft:string"
	case "minecraft:powder_snow":
		return "minecraft:powder_snow_bucket"
	case "minecraft:wall_torch":
		return "minecraft:torch"
	case "minecraft:soul_wall_torch":
		return "minecraft:soul_torch"
	case "minecraft:redstone_wall_torch":
		return "minecraft:redstone_torch"
	case "minecraft:copper_wall_torch":
		return "minecraft:copper_torch"
	case "minecraft:water_cauldron", "minecraft:lava_cauldron", "minecraft:powder_snow_cauldron":
		return "minecraft:cauldron"
	case "minecraft:piston_head", "minecraft:moving_piston":
		return "minecraft:piston"
	}
	switch {
	case strings.HasSuffix(bname, "_wall_sign"):
		bname = strings.TrimSuffix(bname, "_wall_sign") + "_sign"
	case strings.HasSuffix(bname, "_wall_hanging_sign"):
		bname = strings.TrimSuffix(bname, "_wall_hanging_sign") + "_hanging_sign"
	case strings.HasSuffix(bname, "_wall_banner"):
		bname = strings.TrimSuffix(bname, "_wall_banner") + "_banner"
	case strings.HasSuffix(bname, "_wall_head"):
		bname = strings.TrimSuffix(bname, "_wall_head") + "_head"
	case strings.HasSuffix(bname, "_wall_skull"):
		bname = strings.TrimSuffix(bname, "_wall_skull") + "_skull"
	}
	if id, ok := world.ItemNameToID(bname); ok && id > 0 {
		return bname
	}
	return ""
}

func pickEntityItemName(ent *world.Entity) string {
	if ent == nil {
		return ""
	}
	if ent.IsItem() && !ent.Item.IsEmpty() {
		return ent.Item.ResolvedID()
	}
	typeName := canonicalResourceName(ent.TypeName)
	if typeName == "" {
		return ""
	}
	switch typeName {
	case "minecraft:leash_knot":
		return "minecraft:lead"
	case "minecraft:armor_stand",
		"minecraft:end_crystal",
		"minecraft:item_frame",
		"minecraft:glow_item_frame",
		"minecraft:painting",
		"minecraft:minecart",
		"minecraft:chest_minecart",
		"minecraft:furnace_minecart",
		"minecraft:tnt_minecart",
		"minecraft:hopper_minecart":
		if id, ok := world.ItemNameToID(typeName); ok && id > 0 {
			return typeName
		}
	}
	if strings.HasSuffix(typeName, "_boat") || strings.HasSuffix(typeName, "_raft") {
		if id, ok := world.ItemNameToID(typeName); ok && id > 0 {
			return typeName
		}
	}
	eggName := typeName + "_spawn_egg"
	if id, ok := world.ItemNameToID(eggName); ok && id > 0 {
		return eggName
	}
	return ""
}

// SelectOrPickItem implements vanilla middle-click item selection:
// 1. If the item is already on the hotbar (slots 36..44), switch SelectedSlot to that hotbar slot.
// 2. If the item is in the main inventory (slots 9..35), swap it into an empty hotbar slot (or the current SelectedSlot).
// 3. In Creative mode, if the item is not in the inventory, place a 1-count stack into an empty hotbar slot (or SelectedSlot).
func (s *Server) SelectOrPickItem(session *PlayerSession, itemName string) bool {
	if s == nil || session == nil || session.IsDead() {
		return false
	}
	snap := session.Snapshot()
	if snap.GameMode == GameModeSpectator {
		return false
	}
	itemID, ok := world.ItemNameToID(itemName)
	if !ok || itemID <= 0 {
		return false
	}

	inv := session.Inventory()
	// 1. Check hotbar (slots 36..44)
	for hb := 0; hb < world.HotbarSlotCount; hb++ {
		slot := world.HotbarContainerOffset + hb
		if !inv[slot].IsEmpty() && inv[slot].ResolvedItemID() == itemID {
			session.SetSelectedSlot(int32(hb))
			if session.send != nil {
				w := protocol.NewWriter(2)
				w.VarInt(int32(hb))
				_ = session.send(protocol.PlaySetHeldSlot, w.Bytes())
			}
			return true
		}
	}

	targetHB := int(session.SelectedSlot())
	if targetHB < 0 || targetHB >= world.HotbarSlotCount {
		targetHB = 0
	}
	targetSlot := world.HotbarContainerOffset + targetHB
	if !inv[targetSlot].IsEmpty() {
		for hb := 0; hb < world.HotbarSlotCount; hb++ {
			sSlot := world.HotbarContainerOffset + hb
			if inv[sSlot].IsEmpty() {
				targetHB = hb
				targetSlot = sSlot
				break
			}
		}
	}

	// 2. Check main inventory (slots 9..35)
	for srcSlot := 9; srcSlot < world.HotbarContainerOffset; srcSlot++ {
		if !inv[srcSlot].IsEmpty() && inv[srcSlot].ResolvedItemID() == itemID {
			srcStack := inv[srcSlot]
			dstStack := inv[targetSlot]
			srcMeta := GetSlotItemMeta(session, srcSlot)
			dstMeta := GetSlotItemMeta(session, targetSlot)
			srcTrim, _ := GetSlotArmorTrim(session, srcSlot)
			dstTrim, _ := GetSlotArmorTrim(session, targetSlot)
			srcPotion := GetSlotPotionType(session, srcSlot)
			dstPotion := GetSlotPotionType(session, targetSlot)
			srcHorn := GetSlotGoatHornInstrument(session, srcSlot)
			dstHorn := GetSlotGoatHornInstrument(session, targetSlot)
			srcMapID, hasSrcMap := GetSlotMapID(session, srcSlot)
			dstMapID, hasDstMap := GetSlotMapID(session, targetSlot)
			srcBundle := GetSlotBundleContents(session, srcSlot)
			dstBundle := GetSlotBundleContents(session, targetSlot)
			srcBanner := GetSlotBannerPatterns(session, srcSlot)
			dstBanner := GetSlotBannerPatterns(session, targetSlot)
			srcWB, hasSrcWB := GetSlotWritableBook(session, srcSlot)
			dstWB, hasDstWB := GetSlotWritableBook(session, targetSlot)
			srcWrB, hasSrcWrB := GetSlotWrittenBook(session, srcSlot)
			dstWrB, hasDstWrB := GetSlotWrittenBook(session, targetSlot)

			session.SetInventorySlot(targetSlot, srcStack)
			session.SetInventorySlot(srcSlot, dstStack)
			SetSlotItemMeta(session, targetSlot, srcMeta)
			SetSlotItemMeta(session, srcSlot, dstMeta)
			SetSlotArmorTrim(session, targetSlot, srcTrim)
			SetSlotArmorTrim(session, srcSlot, dstTrim)
			SetSlotPotionType(session, targetSlot, srcPotion)
			SetSlotPotionType(session, srcSlot, dstPotion)
			SetSlotGoatHornInstrument(session, targetSlot, srcHorn)
			SetSlotGoatHornInstrument(session, srcSlot, dstHorn)
			if hasSrcMap {
				SetSlotMapID(session, targetSlot, srcMapID)
			} else {
				ClearSlotMapID(session, targetSlot)
			}
			if hasDstMap {
				SetSlotMapID(session, srcSlot, dstMapID)
			} else {
				ClearSlotMapID(session, srcSlot)
			}
			SetSlotBundleContents(session, targetSlot, srcBundle)
			SetSlotBundleContents(session, srcSlot, dstBundle)
			SetSlotBannerPatterns(session, targetSlot, srcBanner)
			SetSlotBannerPatterns(session, srcSlot, dstBanner)
			if hasSrcWB {
				SetSlotWritableBook(session, targetSlot, srcWB)
			} else {
				ClearSlotWritableBook(session, targetSlot)
			}
			if hasDstWB {
				SetSlotWritableBook(session, srcSlot, dstWB)
			} else {
				ClearSlotWritableBook(session, srcSlot)
			}
			if hasSrcWrB {
				SetSlotWrittenBook(session, targetSlot, srcWrB)
			} else {
				ClearSlotWrittenBook(session, targetSlot)
			}
			if hasDstWrB {
				SetSlotWrittenBook(session, srcSlot, dstWrB)
			} else {
				ClearSlotWrittenBook(session, srcSlot)
			}

			session.SetSelectedSlot(int32(targetHB))
			if session.send != nil {
				stateID := session.NextContainerStateID()
				_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, stateID, targetSlot, srcStack))
				_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, stateID, srcSlot, dstStack))
				w := protocol.NewWriter(2)
				w.VarInt(int32(targetHB))
				_ = session.send(protocol.PlaySetHeldSlot, w.Bytes())
			}
			s.syncPlayerInventoryContainer(session)
			return true
		}
	}

	// 3. Creative mode spawns the item into targetSlot.
	if snap.GameMode == GameModeCreative {
		newStack := world.NewItemStack(itemID, 1)
		session.SetInventorySlot(targetSlot, newStack)
		clearAllPickedSlotComponents(s, session, targetSlot)
		session.SetSelectedSlot(int32(targetHB))
		if session.send != nil {
			stateID := session.NextContainerStateID()
			_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, stateID, targetSlot, newStack))
			w := protocol.NewWriter(2)
			w.VarInt(int32(targetHB))
			_ = session.send(protocol.PlaySetHeldSlot, w.Bytes())
		}
		return true
	}
	return false
}

func clearAllPickedSlotComponents(s *Server, session *PlayerSession, slot int) {
	SetSlotItemMeta(session, slot, ItemMeta{})
	SetSlotArmorTrim(session, slot, ArmorTrim{})
	SetSlotPotionType(session, slot, "")
	ClearSlotGoatHornInstrument(session, slot)
	ClearSlotMapID(session, slot)
	ClearSlotBundleContents(session, slot)
	ClearSlotBannerMeta(session, slot)
	ClearSlotWritableBook(session, slot)
	ClearSlotWrittenBook(session, slot)
	if s != nil {
		SetSlotDecoratedPotSherds(s, session, slot, DefaultDecoratedPotSherds())
	}
}

func allocateCreativePickHotbarSlot(s *Server, session *PlayerSession, itemID int32) int {
	inv := session.Inventory()
	targetHB := int(session.SelectedSlot())
	if targetHB < 0 || targetHB >= world.HotbarSlotCount {
		targetHB = 0
	}
	targetSlot := world.HotbarContainerOffset + targetHB
	if !inv[targetSlot].IsEmpty() {
		for hb := 0; hb < world.HotbarSlotCount; hb++ {
			sSlot := world.HotbarContainerOffset + hb
			if inv[sSlot].IsEmpty() {
				targetHB = hb
				targetSlot = sSlot
				break
			}
		}
	}
	newStack := world.NewItemStack(itemID, 1)
	session.SetInventorySlot(targetSlot, newStack)
	clearAllPickedSlotComponents(s, session, targetSlot)
	session.SetSelectedSlot(int32(targetHB))
	if session.send != nil {
		w := protocol.NewWriter(2)
		w.VarInt(int32(targetHB))
		_ = session.send(protocol.PlaySetHeldSlot, w.Bytes())
	}
	return targetSlot
}

// PickItemFromBlock handles middle-click block picking at (x, y, z).
// When includeData == true in Creative mode (Ctrl + Pick Block), block entity
// data (Banner patterns & CustomName, DecoratedPot sherds, Furnace/Hopper/BrewingStand
// CustomName) is copied onto the picked hotbar item.
func (s *Server) PickItemFromBlock(session *PlayerSession, x, y, z int, includeData bool) bool {
	if s == nil || session == nil {
		return false
	}
	cache := s.PlayerChunks(session)
	if cache == nil {
		return false
	}
	state := cache.GetBlock(x, y, z)
	itemName := pickBlockItemName(state)
	if itemName == "" {
		return false
	}
	snap := session.Snapshot()
	if !includeData || snap.GameMode != GameModeCreative {
		return s.SelectOrPickItem(session, itemName)
	}
	itemID, ok := world.ItemNameToID(itemName)
	if !ok || itemID <= 0 {
		return false
	}
	targetSlot := allocateCreativePickHotbarSlot(s, session, itemID)
	dim := world.NormalizeDimension(snap.Dimension)

	if IsBannerBlock(state) {
		if b, exists := s.GetBannerAt(dim, x, y, z); exists && b != nil {
			SetSlotBannerPatterns(session, targetSlot, b.Patterns)
			if b.CustomName != nil && b.CustomName.PlainText() != "" {
				meta := GetSlotItemMeta(session, targetSlot)
				meta.CustomName = b.CustomName.PlainText()
				SetSlotItemMeta(session, targetSlot, meta)
			}
		}
	}
	if IsDecoratedPotBlock(state) {
		if dp, exists := s.GetDecoratedPotAt(dim, x, y, z); exists && dp != nil {
			SetSlotDecoratedPotSherds(s, session, targetSlot, dp.Sherds)
		}
	}
	if fbe, exists := s.FurnaceAt(x, y, z); exists && fbe.CustomName != "" {
		meta := GetSlotItemMeta(session, targetSlot)
		meta.CustomName = fbe.CustomName
		SetSlotItemMeta(session, targetSlot, meta)
	}
	if hbe, exists := s.HopperAt(dim, x, y, z); exists && hbe != nil && hbe.CustomName != "" {
		meta := GetSlotItemMeta(session, targetSlot)
		meta.CustomName = hbe.CustomName
		SetSlotItemMeta(session, targetSlot, meta)
	}
	if bs, exists := s.BrewingStandAtInDim(dim, x, y, z); exists && bs.CustomName != "" {
		meta := GetSlotItemMeta(session, targetSlot)
		meta.CustomName = bs.CustomName
		SetSlotItemMeta(session, targetSlot, meta)
	}
	if sbe, exists := s.StorageBlockEntityAt(dim, x, y, z); exists && sbe != nil {
		if sbe.CustomName != "" {
			meta := GetSlotItemMeta(session, targetSlot)
			meta.CustomName = sbe.CustomName
			SetSlotItemMeta(session, targetSlot, meta)
		}
		if IsShulkerBoxItemOrBlock(world.BlockName(state)) {
			SetSlotShulkerBoxData(session, targetSlot, ShulkerBoxDataFromBlockEntity(sbe))
		}
	}

	if session.send != nil {
		stateID := session.NextContainerStateID()
		_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, stateID, targetSlot, session.InventorySlot(targetSlot)))
	}
	s.syncPlayerInventoryContainer(session)
	return true
}

// PickItemFromEntity handles middle-click entity picking for entityID.
// For non-empty item frames (`minecraft:item_frame` / `minecraft:glow_item_frame`),
// picks the framed item first; when includeData == true in Creative mode, also
// copies entity/item-frame custom name, metadata, map ID, goat horn instrument,
// or bundle contents.
func (s *Server) PickItemFromEntity(session *PlayerSession, entityID int32, includeData bool) bool {
	if s == nil || session == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return false
	}
	frameSt, isFrame := s.ItemFrameState(entityID)
	hasFramedItem := isFrame && !frameSt.Item.IsEmpty()

	var itemName string
	if hasFramedItem {
		itemName = frameSt.Item.ResolvedID()
	} else {
		itemName = pickEntityItemName(ent)
	}
	if itemName == "" {
		return false
	}
	snap := session.Snapshot()
	if !includeData || snap.GameMode != GameModeCreative {
		return s.SelectOrPickItem(session, itemName)
	}
	itemID, ok := world.ItemNameToID(itemName)
	if !ok || itemID <= 0 {
		return false
	}
	targetSlot := allocateCreativePickHotbarSlot(s, session, itemID)

	if hasFramedItem {
		if !frameSt.ItemMeta.IsEmpty() {
			SetSlotItemMeta(session, targetSlot, frameSt.ItemMeta)
		}
		if frameSt.HasMapID {
			SetSlotMapID(session, targetSlot, frameSt.MapID)
		}
	} else if ent.IsItem() {
		if fishMeta, exists := s.DroppedFishingItemMeta(ent.ID); exists && !fishMeta.IsEmpty() {
			SetSlotItemMeta(session, targetSlot, fishMeta)
		}
		if hornInst, exists := s.DroppedGoatHornInstrument(ent.ID); exists && hornInst != "" {
			SetSlotGoatHornInstrument(session, targetSlot, hornInst)
		}
		if mapID, exists := s.DroppedMapEntityID(ent.ID); exists {
			SetSlotMapID(session, targetSlot, mapID)
		}
		if bundleItems, exists := s.DroppedBundleContents(ent.ID); exists && len(bundleItems) > 0 {
			SetSlotBundleContents(session, targetSlot, bundleItems)
		}
		if shData, exists := s.DroppedShulkerBoxItemData(ent.ID); exists && IsShulkerBoxItemOrBlock(itemName) {
			SetSlotShulkerBoxData(session, targetSlot, shData)
		}
	} else if vst, exists := s.VehicleStateByID(ent.ID); exists && vst.CustomName != "" {
		meta := GetSlotItemMeta(session, targetSlot)
		meta.CustomName = vst.CustomName
		SetSlotItemMeta(session, targetSlot, meta)
	}

	if session.send != nil {
		stateID := session.NextContainerStateID()
		_ = session.send(protocol.PlayContainerSetSlot, EncodeContainerSlot(0, stateID, targetSlot, session.InventorySlot(targetSlot)))
	}
	s.syncPlayerInventoryContainer(session)
	return true
}

// HandlePickItemFromBlockPacket decodes ServerboundPickItemFromBlockPacket (0x24):
// Position(pos), Bool(includeData).
func (s *Server) HandlePickItemFromBlockPacket(session *PlayerSession, r *protocol.Reader) error {
	if s == nil || session == nil || r == nil {
		return nil
	}
	x, y, z, err := r.Position()
	if err != nil {
		return err
	}
	includeData, err := r.Bool()
	if err != nil {
		return err
	}
	s.PickItemFromBlock(session, x, y, z, includeData)
	return nil
}

// HandlePickItemFromEntityPacket decodes ServerboundPickItemFromEntityPacket (0x25):
// VarInt(entityID), Bool(includeData).
func (s *Server) HandlePickItemFromEntityPacket(session *PlayerSession, r *protocol.Reader) error {
	if s == nil || session == nil || r == nil {
		return nil
	}
	entityID, err := r.VarInt()
	if err != nil {
		return err
	}
	includeData, err := r.Bool()
	if err != nil {
		return err
	}
	s.PickItemFromEntity(session, entityID, includeData)
	return nil
}
