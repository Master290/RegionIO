package server

import (
	"errors"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// EnchantmentMenu ContainerData property indices in ClientboundContainerSetDataPacket (0x13).
const (
	EnchantDataCost0   int16 = 0
	EnchantDataCost1   int16 = 1
	EnchantDataCost2   int16 = 2
	EnchantDataXPSeed  int16 = 3
	EnchantDataClueID0 int16 = 4
	EnchantDataClueID1 int16 = 5
	EnchantDataClueID2 int16 = 6
	EnchantDataLevel0  int16 = 7
	EnchantDataLevel1  int16 = 8
	EnchantDataLevel2  int16 = 9
)

// OpenEnchantingTable opens the Enchanting Table UI at (x, y, z) for session
// and sends open_screen, container_set_content, and the 10 enchantment data properties.
func (s *Server) OpenEnchantingTable(session *PlayerSession, x, y, z int) (int32, error) {
	if s == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	_ = s.CloseContainer(session, 0, false)

	metaTr := getItemMetaTracker(session)
	metaTr.mu.Lock()
	metaTr.enchantMeta = [2]ItemMeta{}
	metaTr.enchantTrim = [2]ArmorTrim{}
	metaTr.mu.Unlock()

	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	open := &OpenContainerState{
		ContainerID:  cid,
		MenuType:     MenuTypeEnchantment,
		BlockX:       x,
		BlockY:       y,
		BlockZ:       z,
		EnchantClues: [3]int16{-1, -1, -1},
		LevelClues:   [3]int16{-1, -1, -1},
	}
	tr.open = open
	tr.mu.Unlock()

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreen(cid, MenuTypeEnchantment, "Enchant")); err != nil {
			return cid, err
		}
		if err := s.syncOpenContainer(session); err != nil {
			return cid, err
		}
	}
	return cid, nil
}

func (s *Server) buildEnchantingMenuSlots(session *PlayerSession, inputs [2]world.ItemStack) []world.ItemStack {
	inv := session.Inventory()
	slots := make([]world.ItemStack, EnchantingMenuSlotCount)
	slots[0] = inputs[0]
	slots[1] = inputs[1]
	copy(slots[2:29], inv[9:36])
	copy(slots[29:38], inv[36:45])
	return slots
}

func (s *Server) recomputeEnchantingOffersLocked(session *PlayerSession, tr *playerContainerTracker) {
	if tr == nil || tr.open == nil || tr.open.MenuType != MenuTypeEnchantment {
		return
	}
	metaTr := getItemMetaTracker(session)
	metaTr.mu.Lock()
	itemMeta := metaTr.enchantMeta[0].Clone()
	metaTr.mu.Unlock()

	bookshelves := s.CountEnchantingBookshelvesAt(session.Dimension(), tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ)
	offers := CalculateEnchantmentOffers(tr.open.EnchantSlots[0], itemMeta, bookshelves, session.EnchantmentSeed())
	for i := 0; i < 3; i++ {
		tr.open.EnchantCosts[i] = offers[i].Cost
		tr.open.EnchantClues[i] = offers[i].ClueEnchantID
		tr.open.LevelClues[i] = offers[i].ClueLevel
	}
}

func (s *Server) sendEnchantingDataProperties(
	session *PlayerSession,
	containerID int32,
	costs [3]int16,
	xpSeed int16,
	clues [3]int16,
	levels [3]int16,
) error {
	if session == nil || session.send == nil {
		return nil
	}
	props := [][2]int16{
		{EnchantDataCost0, costs[0]},
		{EnchantDataCost1, costs[1]},
		{EnchantDataCost2, costs[2]},
		{EnchantDataXPSeed, xpSeed},
		{EnchantDataClueID0, clues[0]},
		{EnchantDataClueID1, clues[1]},
		{EnchantDataClueID2, clues[2]},
		{EnchantDataLevel0, levels[0]},
		{EnchantDataLevel1, levels[1]},
		{EnchantDataLevel2, levels[2]},
	}
	for _, p := range props {
		if err := session.send(protocol.PlayContainerSetData, EncodeContainerSetData(containerID, p[0], p[1])); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) applyEnchantingTableClickLocked(session *PlayerSession, tr *playerContainerTracker, slot int, button int8, mode int32) {
	if slot < 0 || slot >= EnchantingMenuSlotCount || tr.open == nil {
		return
	}
	slots := s.buildEnchantingMenuSlots(session, tr.open.EnchantSlots)
	metas := buildEnchantingMenuMetas(session)
	trims := buildEnchantingMenuTrims(session)

	switch mode {
	case ContainerInputPickup:
		carriedMeta := GetCarriedItemMeta(session)
		carriedTrim, _ := GetCarriedArmorTrim(session)
		slots[slot], metas[slot], trims[slot], tr.carried, carriedMeta, carriedTrim = applyPickupSlotWithMetaAndTrim(
			slots[slot], metas[slot], trims[slot], tr.carried, carriedMeta, carriedTrim, button,
		)
		SetCarriedItemMeta(session, carriedMeta)
		SetCarriedArmorTrim(session, carriedTrim)
	case ContainerInputQuickMove:
		if slot < EnchantingInputSlotCount {
			slots[slot], metas[slot], trims[slot] = mergeIntoSlotSliceWithMetaAndTrim(slots, metas, trims, slots[slot], metas[slot], trims[slot], 29, 38)
			slots[slot], metas[slot], trims[slot] = mergeIntoSlotSliceWithMetaAndTrim(slots, metas, trims, slots[slot], metas[slot], trims[slot], 2, 29)
		} else {
			st := slots[slot]
			prevCount := st.Count
			if st.ResolvedID() == "minecraft:lapis_lazuli" {
				slots[slot], metas[slot], trims[slot] = mergeIntoSlotSliceWithMetaAndTrim(slots, metas, trims, st, metas[slot], trims[slot], 1, 2)
			} else if slots[0].IsEmpty() && st.Count >= 1 {
				one := world.NewItemStack(st.ResolvedItemID(), 1)
				slots[0] = one
				metas[0] = metas[slot].Clone()
				trims[0] = trims[slot]
				if st.Count <= 1 {
					slots[slot] = world.ItemStack{}
					metas[slot] = ItemMeta{}
					trims[slot] = ArmorTrim{}
				} else {
					slots[slot] = world.NewItemStack(st.ResolvedItemID(), st.Count-1)
				}
			}
			if slots[slot].Count == prevCount && prevCount > 0 {
				if slot >= 2 && slot < 29 {
					slots[slot], metas[slot], trims[slot] = mergeIntoSlotSliceWithMetaAndTrim(slots, metas, trims, slots[slot], metas[slot], trims[slot], 29, 38)
				} else if slot >= 29 && slot < 38 {
					slots[slot], metas[slot], trims[slot] = mergeIntoSlotSliceWithMetaAndTrim(slots, metas, trims, slots[slot], metas[slot], trims[slot], 2, 29)
				}
			}
		}
	case ContainerInputSwap:
		if button >= 0 && button < 9 {
			hotbarIdx := 29 + int(button)
			slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
			metas[slot], metas[hotbarIdx] = metas[hotbarIdx], metas[slot]
			trims[slot], trims[hotbarIdx] = trims[hotbarIdx], trims[slot]
		} else if button == 40 {
			offStack := session.InventorySlot(OffHandContainerSlot)
			offMeta := GetSlotItemMeta(session, OffHandContainerSlot)
			offTrim, _ := GetSlotArmorTrim(session, OffHandContainerSlot)
			slots[slot], offStack = offStack, slots[slot]
			metas[slot], offMeta = offMeta, metas[slot]
			trims[slot], offTrim = offTrim, trims[slot]
			session.SetInventorySlot(OffHandContainerSlot, offStack)
			if offStack.IsEmpty() {
				SetSlotItemMeta(session, OffHandContainerSlot, ItemMeta{})
				ClearSlotArmorTrim(session, OffHandContainerSlot)
			} else {
				SetSlotItemMeta(session, OffHandContainerSlot, offMeta)
				SetSlotArmorTrim(session, OffHandContainerSlot, offTrim)
			}
		}
	case ContainerInputClone:
		if session.Snapshot().GameMode == GameModeCreative && tr.carried.IsEmpty() && !slots[slot].IsEmpty() {
			maxSt := MaxItemStackSize
			if MaxItemDurability(slots[slot].ResolvedID()) > 0 || slots[slot].ResolvedID() == "minecraft:enchanted_book" {
				maxSt = 1
			}
			tr.carried = world.NewItemStack(slots[slot].ResolvedItemID(), maxSt)
			SetCarriedItemMeta(session, metas[slot].Clone())
			SetCarriedArmorTrim(session, trims[slot])
		}
	case ContainerInputThrow:
		if !slots[slot].IsEmpty() {
			dropCount := int32(1)
			if button == 1 {
				dropCount = slots[slot].Count
			}
			dropStack := world.NewItemStack(slots[slot].ResolvedItemID(), dropCount)
			rem := slots[slot].Count - dropCount
			if rem <= 0 {
				slots[slot] = world.ItemStack{}
				metas[slot] = ItemMeta{}
				trims[slot] = ArmorTrim{}
			} else {
				slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), rem)
			}
			snap := session.Snapshot()
			s.SpawnItemEntity(snap.X, snap.Y+0.5, snap.Z, dropStack)
		}
	case ContainerInputPickupAll:
		if GetCarriedItemMeta(session).IsEmpty() {
			applyPickupAllSlice(slots, &tr.carried, 0)
		}
	}

	tr.open.EnchantSlots[0] = slots[0]
	tr.open.EnchantSlots[1] = slots[1]
	writeBackEnchantingMenuMetas(session, slots, metas)
	writeBackEnchantingMenuTrims(session, slots, trims)
	s.recomputeEnchantingOffersLocked(session, tr)
}

func buildEnchantingMenuMetas(session *PlayerSession) []ItemMeta {
	metas := make([]ItemMeta, EnchantingMenuSlotCount)
	metaTr := getItemMetaTracker(session)
	metaTr.mu.Lock()
	metas[0] = metaTr.enchantMeta[0].Clone()
	metas[1] = metaTr.enchantMeta[1].Clone()
	for i := 0; i < 27; i++ {
		metas[2+i] = metaTr.invMeta[9+i].Clone()
	}
	for i := 0; i < 9; i++ {
		metas[29+i] = metaTr.invMeta[36+i].Clone()
	}
	metaTr.mu.Unlock()
	return metas
}

func buildEnchantingMenuTrims(session *PlayerSession) []ArmorTrim {
	trims := make([]ArmorTrim, EnchantingMenuSlotCount)
	metaTr := getItemMetaTracker(session)
	metaTr.mu.Lock()
	trims[0] = metaTr.enchantTrim[0]
	trims[1] = metaTr.enchantTrim[1]
	metaTr.mu.Unlock()
	for i := 0; i < 27; i++ {
		if t, ok := GetSlotArmorTrim(session, 9+i); ok {
			trims[2+i] = t
		}
	}
	for i := 0; i < 9; i++ {
		if t, ok := GetSlotArmorTrim(session, 36+i); ok {
			trims[29+i] = t
		}
	}
	return trims
}

func writeBackEnchantingMenuMetas(session *PlayerSession, slots []world.ItemStack, metas []ItemMeta) {
	for i := 0; i < 27; i++ {
		session.SetInventorySlot(9+i, slots[2+i])
	}
	for i := 0; i < 9; i++ {
		session.SetInventorySlot(36+i, slots[29+i])
	}
	metaTr := getItemMetaTracker(session)
	metaTr.mu.Lock()
	for i := 0; i < 2; i++ {
		if slots[i].IsEmpty() {
			metaTr.enchantMeta[i] = ItemMeta{}
		} else {
			metaTr.enchantMeta[i] = metas[i].Clone()
		}
	}
	for i := 0; i < 27; i++ {
		if slots[2+i].IsEmpty() {
			metaTr.invMeta[9+i] = ItemMeta{}
		} else {
			metaTr.invMeta[9+i] = metas[2+i].Clone()
		}
	}
	for i := 0; i < 9; i++ {
		if slots[29+i].IsEmpty() {
			metaTr.invMeta[36+i] = ItemMeta{}
		} else {
			metaTr.invMeta[36+i] = metas[29+i].Clone()
		}
	}
	metaTr.mu.Unlock()
}

func writeBackEnchantingMenuTrims(session *PlayerSession, slots []world.ItemStack, trims []ArmorTrim) {
	metaTr := getItemMetaTracker(session)
	metaTr.mu.Lock()
	for i := 0; i < 2; i++ {
		if slots[i].IsEmpty() {
			metaTr.enchantTrim[i] = ArmorTrim{}
		} else {
			metaTr.enchantTrim[i] = trims[i]
		}
	}
	metaTr.mu.Unlock()
	for i := 0; i < 27; i++ {
		if slots[2+i].IsEmpty() {
			ClearSlotArmorTrim(session, 9+i)
		} else {
			SetSlotArmorTrim(session, 9+i, trims[2+i])
		}
	}
	for i := 0; i < 9; i++ {
		if slots[29+i].IsEmpty() {
			ClearSlotArmorTrim(session, 36+i)
		} else {
			SetSlotArmorTrim(session, 36+i, trims[29+i])
		}
	}
}

// DecodeContainerButtonClickPacket parses a protocol 775 serverbound
// container_button_click (0x11) packet body.
func DecodeContainerButtonClickPacket(r *protocol.Reader) (containerID, buttonID int32, err error) {
	containerID, err = r.VarInt()
	if err != nil {
		return 0, 0, err
	}
	buttonID, err = r.VarInt()
	if err != nil {
		return 0, 0, err
	}
	return containerID, buttonID, nil
}

// HandleContainerButtonClick processes a serverbound container_button_click
// packet (such as clicking enchantment row 0, 1, or 2 in an Enchanting Table).
func (s *Server) HandleContainerButtonClick(session *PlayerSession, containerID, buttonID int32) error {
	if s == nil || session == nil || session.IsDead() {
		return nil
	}
	if buttonID < 0 || buttonID > 2 {
		return nil
	}

	tr := getContainerTracker(session)
	tr.mu.Lock()
	if tr.open == nil || tr.open.ContainerID != containerID || tr.open.MenuType != MenuTypeEnchantment {
		tr.mu.Unlock()
		return nil
	}

	bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
	item := tr.open.EnchantSlots[0]
	lapis := tr.open.EnchantSlots[1]
	if item.IsEmpty() || item.Count != 1 {
		tr.mu.Unlock()
		return nil
	}

	metaTr := getItemMetaTracker(session)
	metaTr.mu.Lock()
	itemMeta := metaTr.enchantMeta[0].Clone()
	metaTr.mu.Unlock()
	if itemMeta.HasEnchantments() {
		tr.mu.Unlock()
		return nil
	}

	bookshelves := s.CountEnchantingBookshelvesAt(session.Dimension(), bx, by, bz)
	offers := CalculateEnchantmentOffers(item, itemMeta, bookshelves, session.EnchantmentSeed())
	offer := offers[buttonID]
	if offer.Cost <= 0 || len(offer.Enchantments) == 0 {
		tr.mu.Unlock()
		return nil
	}

	levelCost := buttonID + 1 // 1, 2, or 3 levels & lapis
	creative := session.Snapshot().GameMode == GameModeCreative
	if !creative {
		if lapis.IsEmpty() || lapis.ResolvedID() != "minecraft:lapis_lazuli" || lapis.Count < levelCost {
			tr.mu.Unlock()
			return nil
		}
		if session.ExperienceLevel() < int32(offer.Cost) {
			tr.mu.Unlock()
			return nil
		}
	}

	// Deduct lapis in survival mode.
	if !creative {
		remLapis := lapis.Count - levelCost
		if remLapis <= 0 {
			tr.open.EnchantSlots[1] = world.ItemStack{}
		} else {
			tr.open.EnchantSlots[1] = world.NewItemStack(lapis.ResolvedItemID(), remLapis)
		}
	}

	// Apply enchantments to item (converting book -> enchanted_book if needed).
	for _, ench := range offer.Enchantments {
		itemMeta.SetEnchantment(ench.ID, ench.Level)
	}
	if item.ResolvedID() == "minecraft:book" {
		if eb := world.NewNamedItemStack("minecraft:enchanted_book", 1); !eb.IsEmpty() {
			tr.open.EnchantSlots[0] = eb
		}
	}

	metaTr.mu.Lock()
	metaTr.enchantMeta[0] = itemMeta.Clone()
	metaTr.mu.Unlock()

	session.RollEnchantmentSeed()
	s.recomputeEnchantingOffersLocked(session, tr)
	tr.mu.Unlock()

	if !creative {
		_ = s.AddPlayerExperienceLevels(session, -levelCost)
	}
	dim := world.NormalizeDimension(session.Dimension())
	s.BroadcastDimensionChunk(dim, int32(bx>>4), int32(bz>>4), PlaySoundPacketID,
		EncodeSoundPacket("minecraft:block.enchantment_table.use", SoundSourceBlocks, float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, 1.0, 1.0, 0))
	s.TriggerEnchantedItem(session)
	return s.syncOpenContainer(session)
}

func applyPickupSlotWithMeta(
	slotStack world.ItemStack,
	slotMeta ItemMeta,
	carried world.ItemStack,
	carriedMeta ItemMeta,
	button int8,
) (newSlot world.ItemStack, newSlotMeta ItemMeta, newCarried world.ItemStack, newCarriedMeta ItemMeta) {
	newSlot, newSlotMeta, _, newCarried, newCarriedMeta, _ = applyPickupSlotWithMetaAndTrim(
		slotStack, slotMeta, ArmorTrim{}, carried, carriedMeta, ArmorTrim{}, button,
	)
	return newSlot, newSlotMeta, newCarried, newCarriedMeta
}

func applyPickupSlotWithMetaAndTrim(
	slotStack world.ItemStack,
	slotMeta ItemMeta,
	slotTrim ArmorTrim,
	carried world.ItemStack,
	carriedMeta ItemMeta,
	carriedTrim ArmorTrim,
	button int8,
) (newSlot world.ItemStack, newSlotMeta ItemMeta, newSlotTrim ArmorTrim, newCarried world.ItemStack, newCarriedMeta ItemMeta, newCarriedTrim ArmorTrim) {
	if !slotStack.IsEmpty() && !carried.IsEmpty() &&
		slotStack.ResolvedItemID() == carried.ResolvedItemID() &&
		(!slotMeta.IsEmpty() || !carriedMeta.IsEmpty() || slotTrim.IsValid() || carriedTrim.IsValid() ||
			MaxItemDurability(slotStack.ResolvedID()) > 0 || slotStack.ResolvedID() == "minecraft:enchanted_book") {
		// Items with distinct non-empty metadata/trim or non-stackable items cannot stack together; swap them on left-click.
		if button == 0 {
			return carried, carriedMeta.Clone(), carriedTrim, slotStack, slotMeta.Clone(), slotTrim
		}
		return slotStack, slotMeta, slotTrim, carried, carriedMeta, carriedTrim
	}

	newSlot, newCarried = applyPickupSlot(slotStack, carried, button)
	switch {
	case slotStack.IsEmpty() && !carried.IsEmpty():
		if !newSlot.IsEmpty() {
			newSlotMeta = carriedMeta.Clone()
			newSlotTrim = carriedTrim
		}
		if !newCarried.IsEmpty() {
			newCarriedMeta = carriedMeta.Clone()
			newCarriedTrim = carriedTrim
		}
	case !slotStack.IsEmpty() && carried.IsEmpty():
		if !newSlot.IsEmpty() {
			newSlotMeta = slotMeta.Clone()
			newSlotTrim = slotTrim
		}
		if !newCarried.IsEmpty() {
			newCarriedMeta = slotMeta.Clone()
			newCarriedTrim = slotTrim
		}
	case !slotStack.IsEmpty() && !carried.IsEmpty() && slotStack.ResolvedItemID() != carried.ResolvedItemID():
		newSlotMeta = carriedMeta.Clone()
		newSlotTrim = carriedTrim
		newCarriedMeta = slotMeta.Clone()
		newCarriedTrim = slotTrim
	default:
		if !newSlot.IsEmpty() {
			newSlotMeta = slotMeta.Clone()
			newSlotTrim = slotTrim
		}
		if !newCarried.IsEmpty() {
			newCarriedMeta = carriedMeta.Clone()
			newCarriedTrim = carriedTrim
		}
	}
	return newSlot, newSlotMeta, newSlotTrim, newCarried, newCarriedMeta, newCarriedTrim
}

func mergeIntoSlotSliceWithMeta(
	slots []world.ItemStack,
	metas []ItemMeta,
	stack world.ItemStack,
	meta ItemMeta,
	start, end int,
) (world.ItemStack, ItemMeta) {
	trims := make([]ArmorTrim, len(slots))
	rem, remMeta, _ := mergeIntoSlotSliceWithMetaAndTrim(slots, metas, trims, stack, meta, ArmorTrim{}, start, end)
	return rem, remMeta
}

func mergeIntoSlotSliceWithMetaAndTrim(
	slots []world.ItemStack,
	metas []ItemMeta,
	trims []ArmorTrim,
	stack world.ItemStack,
	meta ItemMeta,
	trim ArmorTrim,
	start, end int,
) (world.ItemStack, ItemMeta, ArmorTrim) {
	if stack.IsEmpty() || start >= end {
		return stack, meta, trim
	}
	itemID := stack.ResolvedItemID()
	maxStack := MaxItemStackSize
	if MaxItemDurability(stack.ResolvedID()) > 0 || !meta.IsEmpty() || trim.IsValid() || stack.ResolvedID() == "minecraft:enchanted_book" {
		maxStack = 1
	}
	remaining := stack.Count

	if maxStack > 1 {
		for i := start; i < end && remaining > 0; i++ {
			cur := slots[i]
			if cur.IsEmpty() || cur.ResolvedItemID() != itemID || !metas[i].IsEmpty() || (i < len(trims) && trims[i].IsValid()) || cur.Count >= maxStack {
				continue
			}
			space := maxStack - cur.Count
			take := remaining
			if take > space {
				take = space
			}
			slots[i] = world.NewItemStack(itemID, cur.Count+take)
			remaining -= take
		}
	}
	for i := start; i < end && remaining > 0; i++ {
		if !slots[i].IsEmpty() {
			continue
		}
		take := remaining
		if take > maxStack {
			take = maxStack
		}
		slots[i] = world.NewItemStack(itemID, take)
		metas[i] = meta.Clone()
		if i < len(trims) {
			trims[i] = trim
		}
		remaining -= take
	}
	if remaining <= 0 {
		return world.ItemStack{}, ItemMeta{}, ArmorTrim{}
	}
	return world.NewItemStack(itemID, remaining), meta, trim
}
