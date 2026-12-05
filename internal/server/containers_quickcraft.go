// QuickCraft drag state machine and slot distribution across container menus.

package server

import "regionio/internal/world"

func distributeQuickCraftOnSlotData(slots []containerSlotData, carried *containerSlotData, dragSlots []int, dragType int8, slotMaxStack func(slot int, item containerSlotData) int32) {
	if carried == nil || carried.IsEmpty() || len(dragSlots) == 0 {
		return
	}
	origCarried := carried.Clone()
	defaultMax := origCarried.MaxStackSize()
	placePerSlot := QuickCraftPlaceCount(len(dragSlots), dragType, origCarried.Stack)
	if placePerSlot <= 0 {
		return
	}
	remaining := origCarried.Stack.Count
	for _, sl := range dragSlots {
		if sl < 0 || sl >= len(slots) {
			continue
		}
		cur := slots[sl]
		if !cur.IsEmpty() && !cur.SameItemSameComponents(origCarried) {
			continue
		}
		maxForSlot := defaultMax
		if slotMaxStack != nil {
			if m := slotMaxStack(sl, origCarried); m < maxForSlot {
				maxForSlot = m
			}
		}
		curCount := int32(0)
		if !cur.IsEmpty() {
			curCount = cur.Stack.Count
		}
		if curCount >= maxForSlot {
			continue
		}
		add := placePerSlot
		if curCount+add > maxForSlot {
			add = maxForSlot - curCount
		}
		if dragType != QuickCraftTypeClone {
			if add > remaining {
				add = remaining
			}
			remaining -= add
		}
		if add > 0 {
			slots[sl] = origCarried.WithCount(curCount + add)
		}
	}
	if dragType != QuickCraftTypeClone {
		*carried = origCarried.WithCount(remaining)
	}
}

// QuickcraftType extracts the drag type ((button >> 2) & 3) from a QuickCraft click button.
func QuickcraftType(button int8) int8 {
	return (button >> 2) & 3
}

// QuickcraftHeader extracts the drag phase header (button & 3) from a QuickCraft click button.
func QuickcraftHeader(button int8) int8 {
	return button & 3
}

// QuickcraftMask packs a QuickCraft header (0..2) and drag type (0..2) into a button byte.
func QuickcraftMask(header, dragType int8) int8 {
	return (header & 3) | ((dragType & 3) << 2)
}

// IsValidQuickcraftType reports whether dragType is allowed for gameMode
// (matching AbstractContainerMenu.isValidQuickcraftType in 26.1.2).
func IsValidQuickcraftType(dragType int8, gameMode uint8) bool {
	if dragType == QuickCraftTypeClone {
		return gameMode == GameModeCreative
	}
	return dragType == QuickCraftTypeCharitable || dragType == QuickCraftTypeGreedy
}

// QuickCraftPlaceCount computes the number of items placed into each dragged slot
// (matching AbstractContainerMenu.getQuickCraftPlaceCount in 26.1.2).
func QuickCraftPlaceCount(numSlots int, dragType int8, carried world.ItemStack) int32 {
	if carried.IsEmpty() || numSlots <= 0 {
		return 0
	}
	maxStack := MaxStackSizeForBundleWeight(carried.ResolvedID())
	switch dragType {
	case QuickCraftTypeCharitable:
		return carried.Count / int32(numSlots)
	case QuickCraftTypeGreedy:
		return 1
	case QuickCraftTypeClone:
		return maxStack
	default:
		return carried.Count
	}
}

// ResetContainerQuickCraft clears any in-progress QuickCraft drag on session.
func ResetContainerQuickCraft(session *PlayerSession) {
	if session == nil {
		return
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.dragStatus = 0
	tr.dragType = 0
	tr.dragSlots = nil
	tr.mu.Unlock()
}

func isQuickCraftResultOrInvalidSlot(session *PlayerSession, tr *playerContainerTracker, containerID int32, slot int, carried world.ItemStack) bool {
	if slot < 0 || carried.IsEmpty() {
		return true
	}
	if containerID == 0 {
		if slot == 0 || slot >= world.PlayerInventorySlots {
			return true
		}
		if slot >= ArmorSlotHead && slot <= ArmorSlotFeet {
			if HasBindingCurseOnSlot(session, slot) {
				return true
			}
			if ws, ok := WearableArmorSlotForItem(carried.ResolvedID()); !ok || ws != slot {
				return true
			}
		}
		return false
	}
	if tr.open == nil || tr.open.ContainerID != containerID {
		return true
	}
	switch tr.open.MenuType {
	case MenuTypeGeneric9x3:
		return slot >= ChestMenuSlotCount
	case MenuTypeShulkerBox:
		if slot >= ChestMenuSlotCount {
			return true
		}
		if slot < ChestSlotCount && IsShulkerBoxItemOrBlock(carried.ResolvedID()) {
			return true
		}
		return false
	case MenuTypeGeneric9x6:
		return slot >= DoubleChestMenuSlotCount
	case MenuTypeHopper:
		return slot >= HopperMenuSlotCount
	case MenuTypeGeneric3x3:
		return slot >= 45
	case CrafterMenuType:
		return slot == CrafterMenuResultSlot || slot >= CrafterMenuSlotCount
	case MenuTypeCrafting:
		return slot == 0 || slot >= CraftingMenuSlotCount
	case MenuTypeFurnace, MenuTypeBlastFurnace, MenuTypeSmoker:
		if slot == world.FurnaceSlotOutput || slot >= FurnaceMenuSlotCount {
			return true
		}
		if slot == world.FurnaceSlotFuel && !CanPlaceInFurnaceFuelSlot(carried) {
			return true
		}
		return false
	default:
		return true
	}
}

func (s *Server) handleQuickCraftMutateLocked(
	session *PlayerSession,
	tr *playerContainerTracker,
	containerID int32,
	slot int,
	button int8,
) (mutated bool, sharedDim string, sharedX, sharedY, sharedZ int, hasShared bool) {
	oldStatus := tr.dragStatus
	header := QuickcraftHeader(button)
	dragType := QuickcraftType(button)
	gm := session.Snapshot().GameMode

	if oldStatus == 0 {
		if header == QuickCraftHeaderStart && IsValidQuickcraftType(dragType, gm) && !tr.carried.IsEmpty() {
			tr.dragStatus = 1
			tr.dragType = dragType
			tr.dragSlots = tr.dragSlots[:0]
		} else {
			tr.dragStatus = 0
			tr.dragType = 0
			tr.dragSlots = nil
		}
		return false, "", 0, 0, 0, false
	}

	if header == QuickCraftHeaderContinue {
		if oldStatus == 1 && dragType == tr.dragType && !tr.carried.IsEmpty() && !isQuickCraftResultOrInvalidSlot(session, tr, containerID, slot, tr.carried) {
			already := false
			for _, existing := range tr.dragSlots {
				if existing == slot {
					already = true
					break
				}
			}
			maxStack := MaxStackSizeForBundleWeight(tr.carried.ResolvedID())
			if !already && (tr.dragType == QuickCraftTypeClone || int32(len(tr.dragSlots)+1) <= tr.carried.Count) && maxStack > 1 {
				tr.dragSlots = append(tr.dragSlots, slot)
			} else if !already && len(tr.dragSlots) == 0 && maxStack == 1 {
				tr.dragSlots = append(tr.dragSlots, slot)
			}
		} else if header != QuickCraftHeaderContinue || oldStatus != 1 || dragType != tr.dragType {
			tr.dragStatus = 0
			tr.dragType = 0
			tr.dragSlots = nil
		}
		return false, "", 0, 0, 0, false
	}

	if header == QuickCraftHeaderEnd {
		dragSlots := append([]int(nil), tr.dragSlots...)
		finalType := tr.dragType
		tr.dragStatus = 0
		tr.dragType = 0
		tr.dragSlots = nil

		if oldStatus != 1 || tr.carried.IsEmpty() || len(dragSlots) == 0 {
			return false, "", 0, 0, 0, false
		}
		if len(dragSlots) == 1 && finalType != QuickCraftTypeClone {
			singleSlot := dragSlots[0]
			if containerID == 0 {
				_, mutated = s.applyPlayerInventoryClickDataLocked(session, tr, singleSlot, finalType, ContainerInputPickup)
				return mutated, "", 0, 0, 0, false
			}
			if tr.open != nil && tr.open.ContainerID == containerID {
				switch tr.open.MenuType {
				case MenuTypeGeneric9x3, MenuTypeShulkerBox:
					if tr.open.IsEnderChest {
						_, mutated = s.applyEnderChestClickDataLocked(session, tr, singleSlot, finalType, ContainerInputPickup)
					} else if tr.open.VehicleEntityID == 0 {
						bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
						dim := tr.open.Dimension
						if dim == "" {
							dim = session.Dimension()
						}
						_, mutated = s.applyChestClickDataLocked(session, tr, bx, by, bz, singleSlot, finalType, ContainerInputPickup)
						return mutated, dim, bx, by, bz, mutated
					}
					return mutated, "", 0, 0, 0, false
				case MenuTypeGeneric9x6:
					bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
					px, py, pz := tr.open.PartnerX, tr.open.PartnerY, tr.open.PartnerZ
					dim := tr.open.Dimension
					if dim == "" {
						dim = session.Dimension()
					}
					_, mutated = s.applyDoubleChestClickDataLocked(session, tr, bx, by, bz, px, py, pz, singleSlot, finalType, ContainerInputPickup)
					return mutated, dim, bx, by, bz, mutated
				case MenuTypeCrafting:
					_, mutated = s.applyCraftingTableClickDataLocked(session, tr, singleSlot, finalType, ContainerInputPickup)
					return mutated, "", 0, 0, 0, false
				}
			}
		}
		if finalType == QuickCraftTypeClone && gm != GameModeCreative {
			return false, "", 0, 0, 0, false
		}
		s.applyQuickCraftDistributeLocked(session, tr, containerID, dragSlots, finalType)
		if containerID != 0 && tr.open != nil && tr.open.ContainerID == containerID &&
			tr.open.VehicleEntityID == 0 && !tr.open.IsEnderChest &&
			(tr.open.MenuType == MenuTypeGeneric9x3 || tr.open.MenuType == MenuTypeGeneric9x6 || tr.open.MenuType == MenuTypeShulkerBox) {
			dim := tr.open.Dimension
			if dim == "" {
				dim = session.Dimension()
			}
			return true, dim, tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ, true
		}
		return true, "", 0, 0, 0, false
	}

	tr.dragStatus = 0
	tr.dragType = 0
	tr.dragSlots = nil
	return false, "", 0, 0, 0, false
}

func (s *Server) handleQuickCraftClickLocked(session *PlayerSession, tr *playerContainerTracker, containerID int32, slot int, button int8) error {
	header := QuickcraftHeader(button)
	oldStatus := tr.dragStatus
	if header == QuickCraftHeaderEnd && oldStatus == 1 && !tr.carried.IsEmpty() && len(tr.dragSlots) == 1 && tr.dragType != QuickCraftTypeClone && containerID != 0 {
		// Delegate single-slot non-supported menus (furnace/etc.) via HandleContainerClick.
		singleSlot := tr.dragSlots[0]
		finalType := tr.dragType
		isSupported := tr.open != nil && tr.open.ContainerID == containerID && tr.open.VehicleEntityID == 0 &&
			(tr.open.MenuType == MenuTypeGeneric9x3 || tr.open.MenuType == MenuTypeShulkerBox || tr.open.MenuType == MenuTypeGeneric9x6 || tr.open.MenuType == MenuTypeCrafting)
		if !isSupported {
			tr.dragStatus = 0
			tr.dragType = 0
			tr.dragSlots = nil
			tr.mu.Unlock()
			return s.HandleContainerClick(session, containerID, singleSlot, finalType, ContainerInputPickup)
		}
	}

	mutated, _, sharedX, sharedY, sharedZ, hasShared := s.handleQuickCraftMutateLocked(session, tr, containerID, slot, button)
	tr.mu.Unlock()
	if !mutated {
		if header == QuickCraftHeaderEnd {
			return s.syncOpenContainer(session)
		}
		return nil
	}
	s.TriggerInventoryChanged(session)
	s.UnlockRecipesForInventory(session)
	if containerID == 0 {
		return s.syncPlayerInventoryContainer(session)
	}
	if hasShared {
		return s.syncChestViewers(session, sharedX, sharedY, sharedZ)
	}
	return s.syncOpenContainer(session)
}

func distributeQuickCraftOnSlice(slots []world.ItemStack, carried *world.ItemStack, dragSlots []int, dragType int8, slotMaxStack func(slot int, defaultMax int32) int32) {
	if carried == nil || carried.IsEmpty() || len(dragSlots) == 0 {
		return
	}
	origCarried := *carried
	itemID := origCarried.ResolvedItemID()
	defaultMax := MaxStackSizeForBundleWeight(origCarried.ResolvedID())
	placePerSlot := QuickCraftPlaceCount(len(dragSlots), dragType, origCarried)
	if placePerSlot <= 0 {
		return
	}
	remaining := origCarried.Count
	for _, sl := range dragSlots {
		if sl < 0 || sl >= len(slots) {
			continue
		}
		cur := slots[sl]
		if !cur.IsEmpty() && cur.ResolvedItemID() != itemID {
			continue
		}
		maxForSlot := defaultMax
		if slotMaxStack != nil {
			maxForSlot = slotMaxStack(sl, defaultMax)
		}
		curCount := int32(0)
		if !cur.IsEmpty() {
			curCount = cur.Count
		}
		if curCount >= maxForSlot {
			continue
		}
		add := placePerSlot
		if curCount+add > maxForSlot {
			add = maxForSlot - curCount
		}
		if dragType != QuickCraftTypeClone {
			if add > remaining {
				add = remaining
			}
			remaining -= add
		}
		if add > 0 {
			slots[sl] = world.NewItemStack(itemID, curCount+add)
		}
	}
	if dragType != QuickCraftTypeClone {
		if remaining <= 0 {
			*carried = world.ItemStack{}
		} else {
			*carried = world.NewItemStack(itemID, remaining)
		}
	}
}

func (s *Server) applyQuickCraftDistributeLocked(session *PlayerSession, tr *playerContainerTracker, containerID int32, dragSlots []int, dragType int8) {
	if containerID == 0 {
		for i := 0; i < 4; i++ {
			if tr.invCraft[i].IsEmpty() {
				tr.invCraft[i] = session.InventorySlot(1 + i)
			}
		}
		slots := s.buildPlayerMenuSlotData(session, tr)
		orig := append([]containerSlotData(nil), slots...)
		carried := getCarriedSlotDataLocked(session, tr)
		distributeQuickCraftOnSlotData(slots, &carried, dragSlots, dragType, func(sl int, item containerSlotData) int32 {
			if sl >= ArmorSlotHead && sl <= ArmorSlotFeet {
				return 1
			}
			return item.MaxStackSize()
		})
		for i := 0; i < 4; i++ {
			tr.invCraft[i] = slots[1+i].Stack
			if slots[1+i].Star != nil {
				tr.invCraftStars[i] = slots[1+i].Star.Clone()
			} else if slots[1+i].IsEmpty() {
				tr.invCraftStars[i] = FireworkExplosion{}
			}
		}
		if res, starExp, fwComp, ok := matchCraftingWithFireworks(tr.invCraft[:], 2, 2, tr.invCraftStars[:]); ok {
			tr.invResult = res
			if starExp != nil {
				SetSlotFireworkStar(session, 0, *starExp)
				ClearSlotFireworks(session, 0)
			} else if fwComp != nil {
				SetSlotFireworks(session, 0, *fwComp)
				ClearSlotFireworkStar(session, 0)
			} else {
				ClearSlotFireworkStar(session, 0)
				ClearSlotFireworks(session, 0)
			}
		} else {
			tr.invResult = world.ItemStack{}
			ClearSlotFireworkStar(session, 0)
			ClearSlotFireworks(session, 0)
		}
		slots[0] = containerSlotData{Stack: tr.invResult}
		for i := 0; i < world.PlayerInventorySlots; i++ {
			if i == 0 {
				session.SetInventorySlot(0, tr.invResult)
				continue
			}
			if !slots[i].SameItemSameComponents(orig[i]) || slots[i].Stack.Count != orig[i].Stack.Count {
				setPlayerSlotData(session, i, slots[i])
			}
		}
		setCarriedSlotDataLocked(session, tr, carried)
		return
	}

	if tr.open == nil || tr.open.ContainerID != containerID {
		return
	}
	switch tr.open.MenuType {
	case MenuTypeGeneric9x3, MenuTypeShulkerBox:
		if tr.open.VehicleEntityID != 0 {
			vehID := tr.open.VehicleEntityID
			slots := s.buildVehicleChestMenuSlots(session, vehID)
			distributeQuickCraftOnSlice(slots, &tr.carried, dragSlots, dragType, nil)
			for i := 0; i < ChestSlotCount; i++ {
				s.SetVehicleContainerSlot(vehID, i, slots[i])
			}
			for i := 0; i < 27; i++ {
				session.SetInventorySlot(9+i, slots[27+i])
			}
			for i := 0; i < 9; i++ {
				session.SetInventorySlot(36+i, slots[54+i])
			}
			return
		}
		if tr.open.IsEnderChest {
			slots := s.buildEnderChestMenuSlotData(session, tr)
			orig := append([]containerSlotData(nil), slots...)
			carried := getCarriedSlotDataLocked(session, tr)
			distributeQuickCraftOnSlotData(slots, &carried, dragSlots, dragType, nil)
			for i := 0; i < ChestSlotCount; i++ {
				tr.enderChest[i] = slots[i].Stack
			}
			for i := 0; i < 27; i++ {
				idx := 27 + i
				if !slots[idx].SameItemSameComponents(orig[idx]) || slots[idx].Stack.Count != orig[idx].Stack.Count {
					setPlayerSlotData(session, 9+i, slots[idx])
				}
			}
			for i := 0; i < 9; i++ {
				idx := 54 + i
				if !slots[idx].SameItemSameComponents(orig[idx]) || slots[idx].Stack.Count != orig[idx].Stack.Count {
					setPlayerSlotData(session, 36+i, slots[idx])
				}
			}
			setCarriedSlotDataLocked(session, tr, carried)
			return
		}
		bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		openDim := tr.open.Dimension
		if openDim == "" && session != nil {
			openDim = session.Dimension()
		}
		slots := s.buildChestMenuSlotDataInDim(session, openDim, bx, by, bz)
		orig := append([]containerSlotData(nil), slots...)
		carried := getCarriedSlotDataLocked(session, tr)
		distributeQuickCraftOnSlotData(slots, &carried, dragSlots, dragType, nil)
		for i := 0; i < ChestSlotCount; i++ {
			if !slots[i].SameItemSameComponents(orig[i]) || slots[i].Stack.Count != orig[i].Stack.Count {
				s.setStorageSlotData(openDim, bx, by, bz, i, slots[i])
			}
		}
		for i := 0; i < 27; i++ {
			idx := 27 + i
			if !slots[idx].SameItemSameComponents(orig[idx]) || slots[idx].Stack.Count != orig[idx].Stack.Count {
				setPlayerSlotData(session, 9+i, slots[idx])
			}
		}
		for i := 0; i < 9; i++ {
			idx := 54 + i
			if !slots[idx].SameItemSameComponents(orig[idx]) || slots[idx].Stack.Count != orig[idx].Stack.Count {
				setPlayerSlotData(session, 36+i, slots[idx])
			}
		}
		setCarriedSlotDataLocked(session, tr, carried)
	case MenuTypeGeneric9x6:
		bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		px, py, pz := tr.open.PartnerX, tr.open.PartnerY, tr.open.PartnerZ
		openDim := tr.open.Dimension
		if openDim == "" && session != nil {
			openDim = session.Dimension()
		}
		slots := s.buildDoubleChestMenuSlotDataInDim(session, openDim, bx, by, bz, px, py, pz)
		orig := append([]containerSlotData(nil), slots...)
		carried := getCarriedSlotDataLocked(session, tr)
		distributeQuickCraftOnSlotData(slots, &carried, dragSlots, dragType, nil)
		for i := 0; i < ChestSlotCount; i++ {
			if !slots[i].SameItemSameComponents(orig[i]) || slots[i].Stack.Count != orig[i].Stack.Count {
				s.setStorageSlotData(openDim, bx, by, bz, i, slots[i])
			}
			hi := ChestSlotCount + i
			if !slots[hi].SameItemSameComponents(orig[hi]) || slots[hi].Stack.Count != orig[hi].Stack.Count {
				s.setStorageSlotData(openDim, px, py, pz, i, slots[hi])
			}
		}
		for i := 0; i < 27; i++ {
			idx := 54 + i
			if !slots[idx].SameItemSameComponents(orig[idx]) || slots[idx].Stack.Count != orig[idx].Stack.Count {
				setPlayerSlotData(session, 9+i, slots[idx])
			}
		}
		for i := 0; i < 9; i++ {
			idx := 81 + i
			if !slots[idx].SameItemSameComponents(orig[idx]) || slots[idx].Stack.Count != orig[idx].Stack.Count {
				setPlayerSlotData(session, 36+i, slots[idx])
			}
		}
		setCarriedSlotDataLocked(session, tr, carried)
	case MenuTypeCrafting:
		slots := s.buildCraftingMenuSlotData(session, tr.open)
		orig := append([]containerSlotData(nil), slots...)
		carried := getCarriedSlotDataLocked(session, tr)
		distributeQuickCraftOnSlotData(slots, &carried, dragSlots, dragType, nil)
		newGrid := make([]world.ItemStack, CraftingGridSlotCount)
		newStars := make([]FireworkExplosion, CraftingGridSlotCount)
		for i := 0; i < CraftingGridSlotCount; i++ {
			d := slots[1+i]
			tr.open.CraftingSlots[i] = d.Clone()
			tr.open.Crafting[i] = d.Stack
			newGrid[i] = d.Stack
			if d.IsEmpty() || !IsPotionOrTippedArrowItem(d.Stack) {
				tr.open.CraftingPotions[i] = ""
			} else {
				tr.open.CraftingPotions[i] = d.Potion
			}
			if d.Star != nil && d.Stack.ResolvedID() == FireworkStarItemID {
				cp := d.Star.Clone()
				tr.open.CraftingStars[i] = cp
				newStars[i] = cp
			} else {
				tr.open.CraftingStars[i] = FireworkExplosion{}
			}
		}
		if res, starExp, fwComp, ok := matchCraftingWithFireworks(newGrid, 3, 3, newStars); ok {
			tr.open.Result = res
			if starExp != nil {
				SetSlotFireworkStar(session, 0, *starExp)
				ClearSlotFireworks(session, 0)
			} else if fwComp != nil {
				SetSlotFireworks(session, 0, *fwComp)
				ClearSlotFireworkStar(session, 0)
			} else {
				ClearSlotFireworkStar(session, 0)
				ClearSlotFireworks(session, 0)
			}
		} else {
			tr.open.Result = world.ItemStack{}
			ClearSlotFireworkStar(session, 0)
			ClearSlotFireworks(session, 0)
		}
		for i := 0; i < 27; i++ {
			idx := 10 + i
			if !slots[idx].SameItemSameComponents(orig[idx]) || slots[idx].Stack.Count != orig[idx].Stack.Count {
				setPlayerSlotData(session, 9+i, slots[idx])
			}
		}
		for i := 0; i < 9; i++ {
			idx := 37 + i
			if !slots[idx].SameItemSameComponents(orig[idx]) || slots[idx].Stack.Count != orig[idx].Stack.Count {
				setPlayerSlotData(session, 36+i, slots[idx])
			}
		}
		setCarriedSlotDataLocked(session, tr, carried)
	case MenuTypeFurnace, MenuTypeBlastFurnace, MenuTypeSmoker:
		dim := tr.open.Dimension
		bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		slots := s.buildFurnaceMenuSlotsInDim(session, dim, bx, by, bz)
		distributeQuickCraftOnSlice(slots, &tr.carried, dragSlots, dragType, nil)
		for i := 0; i < FurnaceSlotCount; i++ {
			s.SetFurnaceSlotInDim(dim, bx, by, bz, i, slots[i])
		}
		for i := 0; i < 27; i++ {
			session.SetInventorySlot(9+i, slots[3+i])
		}
		for i := 0; i < 9; i++ {
			session.SetInventorySlot(36+i, slots[30+i])
		}
	}
}
