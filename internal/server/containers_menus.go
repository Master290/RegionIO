// Storage, workstation, vehicle, and equine container menu handlers:
// single/double/ender chests, crafting table, brewing stand, crafter, vehicles, and equines.

package server

import (
	"errors"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

func (s *Server) applyChestClickDataLocked(session *PlayerSession, tr *playerContainerTracker, bx, by, bz, slot int, button int8, mode int32) (pendingDrop containerSlotData, mutated bool) {
	if slot < 0 || slot >= ChestMenuSlotCount {
		return containerSlotData{}, false
	}
	openDim := world.DimensionOverworld
	isShulker := false
	if tr.open != nil {
		if tr.open.Dimension != "" {
			openDim = tr.open.Dimension
		}
		isShulker = tr.open.MenuType == MenuTypeShulkerBox
	} else if session != nil && session.Dimension() != "" {
		openDim = session.Dimension()
	}
	if !isShulker {
		s.HydrateChestExplorerMaps(bx, by, bz, "buried_treasure")
	}
	slots := s.buildChestMenuSlotDataInDim(session, openDim, bx, by, bz)
	orig := append([]containerSlotData(nil), slots...)
	carried := getCarriedSlotDataLocked(session, tr)

	switch mode {
	case ContainerInputPickup:
		// ShulkerBoxSlot.mayPlace: prevent placing a shulker box inside a shulker box.
		if isShulker && slot < ChestSlotCount && !carried.IsEmpty() && IsShulkerBoxItemOrBlock(carried.Stack.ResolvedID()) {
			break
		}
		slots[slot], carried = applyPickupSlotData(slots[slot], carried, button, MaxItemStackSize)
		mutated = true
	case ContainerInputQuickMove:
		if slot < ChestSlotCount {
			slots[slot], mutated = moveSlotDataSlice(slots, slots[slot], ChestSlotCount, ChestMenuSlotCount, true, nil)
		} else if !isShulker || !IsShulkerBoxItemOrBlock(slots[slot].Stack.ResolvedID()) {
			slots[slot], mutated = moveSlotDataSlice(slots, slots[slot], 0, ChestSlotCount, false, nil)
		}
	case ContainerInputSwap:
		if button >= 0 && button < 9 {
			hotbarIdx := 54 + int(button)
			if isShulker && slot < ChestSlotCount && !slots[hotbarIdx].IsEmpty() && IsShulkerBoxItemOrBlock(slots[hotbarIdx].Stack.ResolvedID()) {
				break
			}
			slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
			mutated = true
		} else if button == 40 {
			offData := getPlayerSlotData(session, OffHandContainerSlot)
			if isShulker && slot < ChestSlotCount && !offData.IsEmpty() && IsShulkerBoxItemOrBlock(offData.Stack.ResolvedID()) {
				break
			}
			slots[slot], offData = offData, slots[slot]
			setPlayerSlotData(session, OffHandContainerSlot, offData)
			mutated = true
		}
	case ContainerInputClone:
		if session.Snapshot().GameMode == GameModeCreative && carried.IsEmpty() && !slots[slot].IsEmpty() {
			carried = slots[slot].WithCount(slots[slot].MaxStackSize())
			mutated = true
		}
	case ContainerInputThrow:
		if carried.IsEmpty() && !slots[slot].IsEmpty() {
			dropCount := int32(1)
			if button == 1 {
				dropCount = slots[slot].Stack.Count
			}
			pendingDrop = slots[slot].WithCount(dropCount)
			slots[slot] = slots[slot].WithCount(slots[slot].Stack.Count - dropCount)
			mutated = true
		}
	case ContainerInputPickupAll:
		if !carried.IsEmpty() {
			applyPickupAllSlotData(slots, &carried, 0, nil)
			mutated = true
		}
	}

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
	return pendingDrop, mutated
}

func (s *Server) applyChestClickLocked(session *PlayerSession, tr *playerContainerTracker, bx, by, bz, slot int, button int8, mode int32) {
	pendingDrop, _ := s.applyChestClickDataLocked(session, tr, bx, by, bz, slot, button, mode)
	if !pendingDrop.IsEmpty() {
		_, _ = s.SpawnPlayerDroppedItem(session, pendingDrop)
		s.RecordItemDropped(session, pendingDrop.Stack.ResolvedID(), pendingDrop.Stack.Count)
	}
}

func (s *Server) applyDoubleChestClickDataLocked(
	session *PlayerSession,
	tr *playerContainerTracker,
	x1, y1, z1, x2, y2, z2, slot int,
	button int8,
	mode int32,
) (pendingDrop containerSlotData, mutated bool) {
	if slot < 0 || slot >= DoubleChestMenuSlotCount {
		return containerSlotData{}, false
	}
	openDim := world.DimensionOverworld
	if tr.open != nil && tr.open.Dimension != "" {
		openDim = tr.open.Dimension
	} else if session != nil && session.Dimension() != "" {
		openDim = session.Dimension()
	}
	slots := s.buildDoubleChestMenuSlotDataInDim(session, openDim, x1, y1, z1, x2, y2, z2)
	orig := append([]containerSlotData(nil), slots...)
	carried := getCarriedSlotDataLocked(session, tr)

	switch mode {
	case ContainerInputPickup:
		slots[slot], carried = applyPickupSlotData(slots[slot], carried, button, MaxItemStackSize)
		mutated = true
	case ContainerInputQuickMove:
		if slot < DoubleChestSlotCount {
			slots[slot], mutated = moveSlotDataSlice(slots, slots[slot], DoubleChestSlotCount, DoubleChestMenuSlotCount, true, nil)
		} else {
			slots[slot], mutated = moveSlotDataSlice(slots, slots[slot], 0, DoubleChestSlotCount, false, nil)
		}
	case ContainerInputSwap:
		if button >= 0 && button < 9 {
			hotbarIdx := 81 + int(button)
			slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
			mutated = true
		} else if button == 40 {
			offData := getPlayerSlotData(session, OffHandContainerSlot)
			slots[slot], offData = offData, slots[slot]
			setPlayerSlotData(session, OffHandContainerSlot, offData)
			mutated = true
		}
	case ContainerInputClone:
		if session.Snapshot().GameMode == GameModeCreative && carried.IsEmpty() && !slots[slot].IsEmpty() {
			carried = slots[slot].WithCount(slots[slot].MaxStackSize())
			mutated = true
		}
	case ContainerInputThrow:
		if carried.IsEmpty() && !slots[slot].IsEmpty() {
			dropCount := int32(1)
			if button == 1 {
				dropCount = slots[slot].Stack.Count
			}
			pendingDrop = slots[slot].WithCount(dropCount)
			slots[slot] = slots[slot].WithCount(slots[slot].Stack.Count - dropCount)
			mutated = true
		}
	case ContainerInputPickupAll:
		if !carried.IsEmpty() {
			applyPickupAllSlotData(slots, &carried, 0, nil)
			mutated = true
		}
	}
	for i := 0; i < ChestSlotCount; i++ {
		if !slots[i].SameItemSameComponents(orig[i]) || slots[i].Stack.Count != orig[i].Stack.Count {
			s.setStorageSlotData(openDim, x1, y1, z1, i, slots[i])
		}
		hi := ChestSlotCount + i
		if !slots[hi].SameItemSameComponents(orig[hi]) || slots[hi].Stack.Count != orig[hi].Stack.Count {
			s.setStorageSlotData(openDim, x2, y2, z2, i, slots[hi])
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
	return pendingDrop, mutated
}

func (s *Server) applyDoubleChestClickLocked(
	session *PlayerSession,
	tr *playerContainerTracker,
	x1, y1, z1, x2, y2, z2, slot int,
	button int8,
	mode int32,
) {
	pendingDrop, _ := s.applyDoubleChestClickDataLocked(session, tr, x1, y1, z1, x2, y2, z2, slot, button, mode)
	if !pendingDrop.IsEmpty() {
		_, _ = s.SpawnPlayerDroppedItem(session, pendingDrop)
		s.RecordItemDropped(session, pendingDrop.Stack.ResolvedID(), pendingDrop.Stack.Count)
	}
}

func (s *Server) applyEnderChestClickDataLocked(
	session *PlayerSession,
	tr *playerContainerTracker,
	slot int,
	button int8,
	mode int32,
) (pendingDrop containerSlotData, mutated bool) {
	if slot < 0 || slot >= ChestMenuSlotCount {
		return containerSlotData{}, false
	}
	slots := s.buildEnderChestMenuSlotData(session, tr)
	orig := append([]containerSlotData(nil), slots...)
	carried := getCarriedSlotDataLocked(session, tr)

	switch mode {
	case ContainerInputPickup:
		slots[slot], carried = applyPickupSlotData(slots[slot], carried, button, MaxItemStackSize)
		mutated = true
	case ContainerInputQuickMove:
		if slot < ChestSlotCount {
			slots[slot], mutated = moveSlotDataSlice(slots, slots[slot], ChestSlotCount, ChestMenuSlotCount, true, nil)
		} else {
			slots[slot], mutated = moveSlotDataSlice(slots, slots[slot], 0, ChestSlotCount, false, nil)
		}
	case ContainerInputSwap:
		if button >= 0 && button < 9 {
			hotbarIdx := 54 + int(button)
			slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
			mutated = true
		} else if button == 40 {
			offData := getPlayerSlotData(session, OffHandContainerSlot)
			slots[slot], offData = offData, slots[slot]
			setPlayerSlotData(session, OffHandContainerSlot, offData)
			mutated = true
		}
	case ContainerInputClone:
		if session.Snapshot().GameMode == GameModeCreative && carried.IsEmpty() && !slots[slot].IsEmpty() {
			carried = slots[slot].WithCount(slots[slot].MaxStackSize())
			mutated = true
		}
	case ContainerInputThrow:
		if carried.IsEmpty() && !slots[slot].IsEmpty() {
			dropCount := int32(1)
			if button == 1 {
				dropCount = slots[slot].Stack.Count
			}
			pendingDrop = slots[slot].WithCount(dropCount)
			slots[slot] = slots[slot].WithCount(slots[slot].Stack.Count - dropCount)
			mutated = true
		}
	case ContainerInputPickupAll:
		if !carried.IsEmpty() {
			applyPickupAllSlotData(slots, &carried, 0, nil)
			mutated = true
		}
	}
	for i := 0; i < ChestSlotCount; i++ {
		if slots[i].IsEmpty() {
			tr.enderChest[i] = world.ItemStack{}
		} else {
			tr.enderChest[i] = world.NewItemStack(slots[i].Stack.ResolvedItemID(), slots[i].Stack.Count)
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
	return pendingDrop, mutated
}

func (s *Server) applyEnderChestClickLocked(
	session *PlayerSession,
	tr *playerContainerTracker,
	slot int,
	button int8,
	mode int32,
) {
	pendingDrop, _ := s.applyEnderChestClickDataLocked(session, tr, slot, button, mode)
	if !pendingDrop.IsEmpty() {
		_, _ = s.SpawnPlayerDroppedItem(session, pendingDrop)
		s.RecordItemDropped(session, pendingDrop.Stack.ResolvedID(), pendingDrop.Stack.Count)
	}
}

func matchCraftingWithFireworks(
	grid []world.ItemStack,
	width, height int,
	gridStars []FireworkExplosion,
) (res world.ItemStack, starExp *FireworkExplosion, fwComp *FireworksComponent, ok bool) {
	if width == 3 && height == 3 && len(grid) >= 9 {
		if potOut, _, matched := MatchDecoratedPotRecipe(grid); matched {
			return potOut, nil, nil, true
		}
		if tippedOut, _, matched := MatchTippedArrowRecipe(grid[:9], ""); matched {
			return tippedOut, nil, nil, true
		}
	}
	if res, _, ok := MatchCraftingGrid(grid, width, height); ok {
		return res, nil, nil, true
	}
	if out, exp, matched := MatchFireworkStarRecipe(grid); matched {
		cp := exp.Clone()
		return out, &cp, nil, true
	}
	if out, exp, matched := MatchFireworkStarFadeRecipe(grid, gridStars); matched {
		cp := exp.Clone()
		return out, &cp, nil, true
	}
	if out, fw, matched := MatchFireworkRocketRecipe(grid, gridStars); matched {
		cp := fw.Clone()
		return out, nil, &cp, true
	}
	return world.ItemStack{}, nil, nil, false
}

func (s *Server) applyCraftingTableClickDataLocked(session *PlayerSession, tr *playerContainerTracker, slot int, button int8, mode int32) (pendingDrop containerSlotData, mutated bool) {
	if slot < 0 || slot >= CraftingMenuSlotCount || tr.open == nil {
		return containerSlotData{}, false
	}
	slots := s.buildCraftingMenuSlotData(session, tr.open)
	orig := append([]containerSlotData(nil), slots...)
	carried := getCarriedSlotDataLocked(session, tr)

	gridStacks := make([]world.ItemStack, CraftingGridSlotCount)
	gridStars := make([]FireworkExplosion, CraftingGridSlotCount)
	for i := 0; i < CraftingGridSlotCount; i++ {
		gridStacks[i] = slots[1+i].Stack
		if slots[1+i].Star != nil {
			gridStars[i] = slots[1+i].Star.Clone()
		} else if len(tr.open.CraftingStars[i].Colors) > 0 || len(tr.open.CraftingStars[i].FadeColors) > 0 {
			gridStars[i] = tr.open.CraftingStars[i].Clone()
		}
	}

	if slot == 0 {
		// Crafting output slot.
		_, matchedRec, _ := MatchCraftingGrid(gridStacks, 3, 3)
		_, tippedPotion, isTippedArrow := MatchTippedArrowRecipe(gridStacks, slots[5].Potion)
		if isTippedArrow && mode == ContainerInputPickup && !carried.IsEmpty() {
			if carried.Stack.ResolvedID() == "minecraft:tipped_arrow" && carried.Potion != "" && carried.Potion != tippedPotion {
				return containerSlotData{}, false
			}
		}
		crafted := s.clickCraftingOutputData(session, slots, 1, 9, 3, 3, 10, 46, gridStars, func(menuSlot int) int {
			return menuSlot - 1
		}, &carried, mode, func(res containerSlotData) containerSlotData {
			if isTippedArrow {
				res.Potion = tippedPotion
			}
			return res
		})
		if !crafted.IsEmpty() {
			mutated = true
			s.RecordItemCrafted(session, crafted.ResolvedID(), crafted.Count)
			s.TriggerRecipeCrafted(session, crafted)
			recName := ""
			if matchedRec != nil {
				recName = matchedRec.Name
			} else if isTippedArrow {
				recName = "minecraft:tipped_arrow"
			}
			s.UnlockRecipeOnCraft(session, recName, crafted)
		}
	} else {
		switch mode {
		case ContainerInputPickup:
			slots[slot], carried = applyPickupSlotData(slots[slot], carried, button, MaxItemStackSize)
			mutated = true
		case ContainerInputQuickMove:
			if slot >= 1 && slot <= 9 {
				slots[slot], mutated = moveSlotDataSlice(slots, slots[slot], 10, 46, false, nil)
			} else if slot >= 10 && slot < 46 {
				var moved bool
				slots[slot], moved = moveSlotDataSlice(slots, slots[slot], 1, 10, false, nil)
				if !moved {
					if slot < 37 {
						slots[slot], moved = moveSlotDataSlice(slots, slots[slot], 37, 46, false, nil)
					} else {
						slots[slot], moved = moveSlotDataSlice(slots, slots[slot], 10, 37, false, nil)
					}
				}
				mutated = moved
			}
		case ContainerInputSwap:
			if button >= 0 && button < 9 {
				hotbarIdx := 37 + int(button)
				slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
				mutated = true
			} else if button == 40 {
				offData := getPlayerSlotData(session, OffHandContainerSlot)
				slots[slot], offData = offData, slots[slot]
				setPlayerSlotData(session, OffHandContainerSlot, offData)
				mutated = true
			}
		case ContainerInputClone:
			if session.Snapshot().GameMode == GameModeCreative && carried.IsEmpty() && !slots[slot].IsEmpty() {
				carried = slots[slot].WithCount(slots[slot].MaxStackSize())
				mutated = true
			}
		case ContainerInputThrow:
			if carried.IsEmpty() && !slots[slot].IsEmpty() {
				dropCount := int32(1)
				if button == 1 {
					dropCount = slots[slot].Stack.Count
				}
				pendingDrop = slots[slot].WithCount(dropCount)
				slots[slot] = slots[slot].WithCount(slots[slot].Stack.Count - dropCount)
				mutated = true
			}
		case ContainerInputPickupAll:
			if !carried.IsEmpty() {
				applyPickupAllSlotData(slots, &carried, 1, nil)
				mutated = true
			}
		}
	}

	// Write back crafting grid (1..9), recompute result (0), and write back changed player inventory slots (10..45).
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
	return pendingDrop, mutated
}

func (s *Server) applyCraftingTableClickLocked(session *PlayerSession, tr *playerContainerTracker, slot int, button int8, mode int32) {
	pendingDrop, _ := s.applyCraftingTableClickDataLocked(session, tr, slot, button, mode)
	if !pendingDrop.IsEmpty() {
		_, _ = s.SpawnPlayerDroppedItem(session, pendingDrop)
		s.RecordItemDropped(session, pendingDrop.Stack.ResolvedID(), pendingDrop.Stack.Count)
	}
}

// CraftingRemainderItem returns the vanilla 26.1.2 Items.craftRemainder item (count 1)
// left behind when one unit of itemID is consumed in a crafting grid.
func CraftingRemainderItem(itemID string) (world.ItemStack, bool) {
	switch canonicalResourceName(itemID) {
	case "minecraft:water_bucket", "minecraft:lava_bucket", "minecraft:milk_bucket":
		st := world.NewNamedItemStack("minecraft:bucket", 1)
		return st, !st.IsEmpty()
	case "minecraft:dragon_breath", "minecraft:honey_bottle":
		st := world.NewNamedItemStack("minecraft:glass_bottle", 1)
		return st, !st.IsEmpty()
	default:
		return world.ItemStack{}, false
	}
}

func (s *Server) clickCraftingOutputData(
	session *PlayerSession,
	slots []containerSlotData,
	gridStart, gridCount, width, height int,
	invStart, invEnd int,
	gridStars []FireworkExplosion,
	menuSlotToSessionSlot func(menuSlot int) int,
	carried *containerSlotData,
	mode int32,
	resultDecorator func(res containerSlotData) containerSlotData,
) world.ItemStack {
	grid := make([]world.ItemStack, gridCount)
	for i := 0; i < gridCount; i++ {
		grid[i] = slots[gridStart+i].Stack
	}
	var potSherds *[4]string
	if width == 3 && height == 3 && len(grid) >= 9 {
		if _, sh, matchedPot := MatchDecoratedPotRecipe(grid); matchedPot {
			shCopy := sh
			potSherds = &shCopy
		}
	}
	res, starExp, fwComp, ok := matchCraftingWithFireworks(grid, width, height, gridStars)
	if !ok || res.IsEmpty() {
		return world.ItemStack{}
	}
	resID := res.ResolvedItemID()
	if resID <= 0 {
		return world.ItemStack{}
	}

	buildResultData := func(curRes world.ItemStack, curStar *FireworkExplosion, curFW *FireworksComponent) containerSlotData {
		d := containerSlotData{Stack: curRes}
		if curStar != nil {
			cp := curStar.Clone()
			d.Star = &cp
		} else if curFW != nil {
			cp := curFW.Clone()
			d.Fireworks = &cp
		}
		if resultDecorator != nil {
			d = resultDecorator(d)
		}
		return d
	}

	consumeGridOnce := func() {
		for i := 0; i < gridCount; i++ {
			cur := slots[gridStart+i]
			if cur.IsEmpty() {
				continue
			}
			remStack, hasRem := CraftingRemainderItem(cur.Stack.ResolvedID())
			next := cur.WithCount(cur.Stack.Count - 1)
			slots[gridStart+i] = next
			if hasRem && !remStack.IsEmpty() {
				remData := containerSlotData{Stack: remStack}
				switch {
				case next.IsEmpty():
					slots[gridStart+i] = remData
				case next.SameItemSameComponents(remData) && next.Stack.Count+remStack.Count <= next.MaxStackSize():
					slots[gridStart+i] = next.WithCount(next.Stack.Count + remStack.Count)
				default:
					leftover, _ := moveSlotDataSlice(slots, remData, invStart, invEnd, false, nil)
					if !leftover.IsEmpty() && s != nil && session != nil {
						snap := session.Snapshot()
						_, _ = s.SpawnItemEntityInDimension(world.NormalizeDimension(snap.Dimension), snap.X, snap.Y+0.25, snap.Z, leftover.Stack)
					}
				}
			}
		}
	}

	var crafted world.ItemStack
	switch mode {
	case ContainerInputPickup:
		resData := buildResultData(res, starExp, fwComp)
		resMax := resData.MaxStackSize()
		if carried.IsEmpty() {
			*carried = resData
			consumeGridOnce()
			crafted = res
			if potSherds != nil {
				s.SetLastCraftedDecoratedPotSherds(*potSherds)
			}
		} else if carried.SameItemSameComponents(resData) && carried.Stack.Count+res.Count <= resMax {
			*carried = carried.WithCount(carried.Stack.Count + res.Count)
			consumeGridOnce()
			crafted = res
			if potSherds != nil {
				s.SetLastCraftedDecoratedPotSherds(*potSherds)
			}
		}
	case ContainerInputQuickMove:
		var totalCrafted int32
		curGrid := make([]world.ItemStack, gridCount)
		for iter := 0; iter < 64; iter++ {
			for i := 0; i < gridCount; i++ {
				curGrid[i] = slots[gridStart+i].Stack
			}
			var curPotSherds *[4]string
			if width == 3 && height == 3 && gridCount >= 9 {
				if _, sh, matchedPot := MatchDecoratedPotRecipe(curGrid); matchedPot {
					shCopy := sh
					curPotSherds = &shCopy
				}
			}
			curRes, curStarExp, curFwComp, match := matchCraftingWithFireworks(curGrid, width, height, gridStars)
			if !match || curRes.IsEmpty() || curRes.ResolvedItemID() != resID {
				break
			}
			resData := buildResultData(curRes, curStarExp, curFwComp)
			if !canFitSlotDataInSlice(slots, resData, invStart, invEnd) {
				break
			}
			prevCounts := make([]int32, invEnd)
			for idx := invStart; idx < invEnd; idx++ {
				prevCounts[idx] = slots[idx].Stack.Count
			}
			rem, _ := moveSlotDataSlice(slots, resData, invStart, invEnd, true, nil)
			if curPotSherds != nil {
				s.SetLastCraftedDecoratedPotSherds(*curPotSherds)
				if menuSlotToSessionSlot != nil {
					for idx := invStart; idx < invEnd; idx++ {
						if slots[idx].Stack.Count > prevCounts[idx] {
							SetSlotDecoratedPotSherds(s, session, menuSlotToSessionSlot(idx), *curPotSherds)
						}
					}
				}
			}
			consumeGridOnce()
			totalCrafted += curRes.Count
			if !rem.IsEmpty() {
				break
			}
		}
		if totalCrafted > 0 {
			crafted = world.NewItemStack(resID, totalCrafted)
		}
	}
	return crafted
}

func (s *Server) clickCraftingOutput(
	session *PlayerSession,
	slots []world.ItemStack,
	gridStart, gridCount, width, height int,
	invStart, invEnd int,
	gridStars []FireworkExplosion,
	menuSlotToSessionSlot func(menuSlot int) int,
	carried *world.ItemStack,
	mode int32,
) world.ItemStack {
	grid := slots[gridStart : gridStart+gridCount]
	var potSherds *[4]string
	if width == 3 && height == 3 && len(grid) >= 9 {
		if _, sh, matchedPot := MatchDecoratedPotRecipe(grid); matchedPot {
			shCopy := sh
			potSherds = &shCopy
		}
	}
	res, starExp, fwComp, ok := matchCraftingWithFireworks(grid, width, height, gridStars)
	if !ok || res.IsEmpty() {
		return world.ItemStack{}
	}
	resID := res.ResolvedItemID()
	if resID <= 0 {
		return world.ItemStack{}
	}

	consumeGridOnce := func() {
		for i := 0; i < gridCount; i++ {
			cur := slots[gridStart+i]
			if cur.IsEmpty() {
				continue
			}
			remStack, hasRem := CraftingRemainderItem(cur.ResolvedID())
			if cur.Count <= 1 {
				slots[gridStart+i] = world.ItemStack{}
			} else {
				slots[gridStart+i] = world.NewItemStack(cur.ResolvedItemID(), cur.Count-1)
			}
			if hasRem && !remStack.IsEmpty() {
				remMax := MaxStackSizeForBundleWeight(remStack.ResolvedID())
				after := slots[gridStart+i]
				switch {
				case after.IsEmpty():
					slots[gridStart+i] = remStack
				case after.ResolvedItemID() == remStack.ResolvedItemID() && after.Count+remStack.Count <= remMax:
					slots[gridStart+i] = world.NewItemStack(remStack.ResolvedItemID(), after.Count+remStack.Count)
				default:
					leftover := mergeIntoSlotSlice(slots, remStack, invStart, invEnd)
					if !leftover.IsEmpty() && s != nil && session != nil {
						snap := session.Snapshot()
						_, _ = s.SpawnItemEntityInDimension(world.NormalizeDimension(snap.Dimension), snap.X, snap.Y+0.25, snap.Z, leftover)
					}
				}
			}
		}
	}

	var crafted world.ItemStack
	switch mode {
	case ContainerInputPickup:
		resMax := (containerSlotData{Stack: res}).MaxStackSize()
		if carried.IsEmpty() {
			*carried = world.NewItemStack(resID, res.Count)
			consumeGridOnce()
			crafted = res
			if potSherds != nil {
				s.SetLastCraftedDecoratedPotSherds(*potSherds)
			}
			if starExp != nil {
				setCarriedFireworkStar(session, starExp)
				setCarriedFireworks(session, nil)
			} else if fwComp != nil {
				setCarriedFireworks(session, fwComp)
				setCarriedFireworkStar(session, nil)
			}
		} else if carried.ResolvedItemID() == resID && carried.Count+res.Count <= resMax {
			*carried = world.NewItemStack(resID, carried.Count+res.Count)
			consumeGridOnce()
			crafted = res
			if potSherds != nil {
				s.SetLastCraftedDecoratedPotSherds(*potSherds)
			}
			if starExp != nil {
				setCarriedFireworkStar(session, starExp)
				setCarriedFireworks(session, nil)
			} else if fwComp != nil {
				setCarriedFireworks(session, fwComp)
				setCarriedFireworkStar(session, nil)
			}
		}
	case ContainerInputQuickMove:
		var totalCrafted int32
		for iter := 0; iter < 64; iter++ {
			var curPotSherds *[4]string
			if width == 3 && height == 3 && gridCount >= 9 {
				if _, sh, matchedPot := MatchDecoratedPotRecipe(slots[gridStart : gridStart+gridCount]); matchedPot {
					shCopy := sh
					curPotSherds = &shCopy
				}
			}
			curRes, curStarExp, curFwComp, match := matchCraftingWithFireworks(slots[gridStart:gridStart+gridCount], width, height, gridStars)
			if !match || curRes.IsEmpty() || curRes.ResolvedItemID() != resID {
				break
			}
			if !canFitInSlice(slots, curRes, invStart, invEnd) {
				break
			}
			prevCounts := make([]int32, invEnd)
			for idx := invStart; idx < invEnd; idx++ {
				prevCounts[idx] = slots[idx].Count
			}
			// Match vanilla AbstractContainerMenu.moveItemStackTo(res, invStart, invEnd, true): fill right-to-left (hotbar 8..0 then main).
			rem := curRes
			itemMax := MaxStackSizeForBundleWeight(curRes.ResolvedID())
			if curRes.Count <= itemMax && itemMax > 1 {
				for idx := invEnd - 1; idx >= invStart && !rem.IsEmpty(); idx-- {
					cur := slots[idx]
					if cur.IsEmpty() || cur.ResolvedItemID() != resID || cur.Count >= itemMax {
						continue
					}
					space := itemMax - cur.Count
					take := rem.Count
					if take > space {
						take = space
					}
					slots[idx] = world.NewItemStack(resID, cur.Count+take)
					if rem.Count-take <= 0 {
						rem = world.ItemStack{}
					} else {
						rem = world.NewItemStack(resID, rem.Count-take)
					}
				}
			}
			for idx := invEnd - 1; idx >= invStart && !rem.IsEmpty(); idx-- {
				if !slots[idx].IsEmpty() {
					continue
				}
				take := rem.Count
				if take > itemMax {
					take = itemMax
				}
				slots[idx] = world.NewItemStack(resID, take)
				if rem.Count-take <= 0 {
					rem = world.ItemStack{}
				} else {
					rem = world.NewItemStack(resID, rem.Count-take)
				}
			}
			if curPotSherds != nil {
				s.SetLastCraftedDecoratedPotSherds(*curPotSherds)
			}
			if menuSlotToSessionSlot != nil && (curStarExp != nil || curFwComp != nil || curPotSherds != nil) {
				for idx := invStart; idx < invEnd; idx++ {
					if slots[idx].Count > prevCounts[idx] {
						dstSlot := menuSlotToSessionSlot(idx)
						if curStarExp != nil {
							SetSlotFireworkStar(session, dstSlot, *curStarExp)
						}
						if curFwComp != nil {
							SetSlotFireworks(session, dstSlot, *curFwComp)
						}
						if curPotSherds != nil {
							SetSlotDecoratedPotSherds(s, session, dstSlot, *curPotSherds)
						}
					}
				}
			}
			consumeGridOnce()
			totalCrafted += curRes.Count
			if !rem.IsEmpty() {
				break
			}
		}
		if totalCrafted > 0 {
			crafted = world.NewItemStack(resID, totalCrafted)
		}
	}
	return crafted
}

func (s *Server) applyBrewingStandContainerClickLocked(
	session *PlayerSession,
	tr *playerContainerTracker,
	bx, by, bz, slot int,
	button int8,
	mode int32,
) {
	if slot < 0 || slot >= BrewingStandMenuSlotCount {
		return
	}

	bs := s.brewingState()
	bs.mu.Lock()
	stand := s.getOrCreateBrewingStandLocked(bs, bx, by, bz)
	stand.lastBrewer = session
	var slotPotions [BrewingStandMenuSlotCount]string
	for i := 0; i < 3; i++ {
		slotPotions[i] = stand.PotionTypes[i]
	}
	bs.mu.Unlock()

	slots := s.buildBrewingStandMenuSlots(session, bx, by, bz)
	for i := 0; i < 27; i++ {
		slotPotions[5+i] = GetSlotPotionType(session, 9+i)
	}
	for i := 0; i < 9; i++ {
		slotPotions[32+i] = GetSlotPotionType(session, 36+i)
	}
	carriedPotion := getCarriedPotionTypeForStack(session, tr.carried)

	switch mode {
	case ContainerInputPickup:
		switch {
		case slot >= 0 && slot < 3:
			if tr.carried.IsEmpty() {
				if !slots[slot].IsEmpty() {
					takenPotion := slotPotions[slot]
					tr.carried = slots[slot]
					carriedPotion = takenPotion
					slots[slot] = world.ItemStack{}
					slotPotions[slot] = ""
					if IsPotionItem(tr.carried) && takenPotion != "" && takenPotion != PotionWater {
						s.TriggerBrewedPotion(session, takenPotion)
					}
				}
			} else if CanPlaceInBrewingBottleSlot(tr.carried) {
				if slots[slot].IsEmpty() {
					slots[slot] = world.NewItemStack(tr.carried.ResolvedItemID(), 1)
					slotPotions[slot] = carriedPotion
					rem := tr.carried.Count - 1
					if rem <= 0 {
						tr.carried = world.ItemStack{}
						carriedPotion = ""
					} else {
						tr.carried = world.NewItemStack(tr.carried.ResolvedItemID(), rem)
					}
				} else if tr.carried.Count == 1 {
					slots[slot], tr.carried = tr.carried, slots[slot]
					slotPotions[slot], carriedPotion = carriedPotion, slotPotions[slot]
				}
			}

		case slot == BrewingStandSlotIngredient:
			if tr.carried.IsEmpty() || IsBrewingIngredient(tr.carried) {
				slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
			}

		case slot == BrewingStandSlotFuel:
			if tr.carried.IsEmpty() || IsBrewingFuel(tr.carried) {
				slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
			}

		default:
			prevSlotEmpty := slots[slot].IsEmpty()
			prevCarriedEmpty := tr.carried.IsEmpty()
			slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
			if prevSlotEmpty && !slots[slot].IsEmpty() {
				slotPotions[slot] = carriedPotion
				if tr.carried.IsEmpty() {
					carriedPotion = ""
				}
			} else if prevCarriedEmpty && !tr.carried.IsEmpty() {
				carriedPotion = slotPotions[slot]
				if slots[slot].IsEmpty() {
					slotPotions[slot] = ""
				}
			} else if !slots[slot].IsEmpty() && !tr.carried.IsEmpty() {
				slotPotions[slot], carriedPotion = carriedPotion, slotPotions[slot]
			}
		}

	case ContainerInputQuickMove:
		if slot < BrewingStandSlotCount {
			movedPotion := slotPotions[slot]
			wasBottleSlot := slot < 3 && IsPotionItem(slots[slot])
			for dst := 5; dst < BrewingStandMenuSlotCount && !slots[slot].IsEmpty(); dst++ {
				if slots[dst].IsEmpty() {
					slots[dst] = slots[slot]
					slotPotions[dst] = movedPotion
					slots[slot] = world.ItemStack{}
					slotPotions[slot] = ""
					if wasBottleSlot && movedPotion != "" && movedPotion != PotionWater {
						s.TriggerBrewedPotion(session, movedPotion)
					}
					break
				}
			}
		} else {
			clicked := slots[slot]
			clickedPotion := slotPotions[slot]
			if !clicked.IsEmpty() {
				switch {
				case IsBrewingFuel(clicked):
					slots[slot] = mergeIntoSlotSlice(slots, clicked, BrewingStandSlotFuel, BrewingStandSlotFuel+1)
				case IsBrewingIngredient(clicked):
					slots[slot] = mergeIntoSlotSlice(slots, clicked, BrewingStandSlotIngredient, BrewingStandSlotIngredient+1)
				case CanPlaceInBrewingBottleSlot(clicked):
					for bSlot := 0; bSlot < 3 && !slots[slot].IsEmpty(); bSlot++ {
						if slots[bSlot].IsEmpty() {
							slots[bSlot] = world.NewItemStack(slots[slot].ResolvedItemID(), 1)
							slotPotions[bSlot] = clickedPotion
							rem := slots[slot].Count - 1
							if rem <= 0 {
								slots[slot] = world.ItemStack{}
								slotPotions[slot] = ""
							} else {
								slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), rem)
							}
						}
					}
				}
			}
		}
	}

	for i := 0; i < BrewingStandSlotCount; i++ {
		pType := ""
		if i < 3 {
			pType = slotPotions[i]
		}
		s.SetBrewingSlot(bx, by, bz, i, slots[i], pType)
	}
	for i := 0; i < 27; i++ {
		session.SetInventorySlot(9+i, slots[5+i])
		SetSlotPotionType(session, 9+i, slotPotions[5+i])
	}
	for i := 0; i < 9; i++ {
		session.SetInventorySlot(36+i, slots[32+i])
		SetSlotPotionType(session, 36+i, slotPotions[32+i])
	}
	SetCarriedPotionType(session, carriedPotion)
}

// OpenVehicleContainer opens the container menu for a chest minecart (27 slots),
// hopper minecart (5 slots), or chest boat/raft (27 slots).
func (s *Server) OpenVehicleContainer(session *PlayerSession, entityID int32) (int32, error) {
	if s == nil || s.entities == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsContainerVehicleEntity(ent.TypeName) {
		return 0, errors.New("server: entity is not a vehicle container")
	}

	_ = s.CloseContainer(session, 0, false)

	menuType := MenuTypeGeneric9x3
	title := "Minecart with Chest"
	switch {
	case ent.TypeName == EntityTypeHopperMinecart:
		menuType = MenuTypeHopper
		title = "Minecart with Hopper"
	case ent.TypeName == "minecraft:bamboo_chest_raft":
		title = "Raft with Chest"
	case IsChestBoatEntity(ent.TypeName):
		title = "Boat with Chest"
	}

	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	tr.open = &OpenContainerState{
		ContainerID:     cid,
		MenuType:        menuType,
		BlockX:          int(ent.X),
		BlockY:          int(ent.Y),
		BlockZ:          int(ent.Z),
		VehicleEntityID: entityID,
	}
	carried := tr.carried
	tr.mu.Unlock()

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreen(cid, menuType, title)); err != nil {
			return cid, err
		}
		var slots []world.ItemStack
		if menuType == MenuTypeHopper {
			slots = s.buildVehicleHopperMenuSlots(session, entityID)
		} else {
			slots = s.buildVehicleChestMenuSlots(session, entityID)
		}
		stateID := session.NextContainerStateID()
		if err := session.send(protocol.PlayContainerSetContent, EncodeContainerContent(cid, stateID, slots, carried)); err != nil {
			return cid, err
		}
	}
	return cid, nil
}

func (s *Server) buildVehicleChestMenuSlots(session *PlayerSession, entityID int32) []world.ItemStack {
	vehSlots := s.VehicleContainerSlots(entityID)
	inv := session.Inventory()
	slots := make([]world.ItemStack, ChestMenuSlotCount)
	copy(slots[0:ChestSlotCount], vehSlots[:])
	copy(slots[27:54], inv[9:36])
	copy(slots[54:63], inv[36:45])
	return slots
}

func (s *Server) buildVehicleHopperMenuSlots(session *PlayerSession, entityID int32) []world.ItemStack {
	vehSlots := s.VehicleContainerSlots(entityID)
	inv := session.Inventory()
	slots := make([]world.ItemStack, HopperMenuSlotCount)
	copy(slots[0:HopperSlotCount], vehSlots[:HopperSlotCount])
	copy(slots[5:32], inv[9:36])
	copy(slots[32:41], inv[36:45])
	return slots
}

func (s *Server) applyVehicleChestClickLocked(session *PlayerSession, tr *playerContainerTracker, entityID int32, slot int, button int8, mode int32) {
	if slot < 0 || slot >= ChestMenuSlotCount {
		return
	}
	slots := s.buildVehicleChestMenuSlots(session, entityID)

	switch mode {
	case ContainerInputPickup:
		slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
	case ContainerInputQuickMove:
		if slot < ChestSlotCount {
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 54, 63)
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 27, 54)
		} else {
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 0, ChestSlotCount)
		}
	case ContainerInputSwap:
		if button >= 0 && button < 9 {
			hotbarIdx := 54 + int(button)
			slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
		} else if button == 40 {
			offStack := session.InventorySlot(OffHandContainerSlot)
			slots[slot], offStack = offStack, slots[slot]
			session.SetInventorySlot(OffHandContainerSlot, offStack)
		}
	case ContainerInputClone:
		if session.Snapshot().GameMode == GameModeCreative && tr.carried.IsEmpty() && !slots[slot].IsEmpty() {
			tr.carried = world.NewItemStack(slots[slot].ResolvedItemID(), MaxItemStackSize)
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
			} else {
				slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), rem)
			}
			snap := session.Snapshot()
			s.SpawnItemEntity(snap.X, snap.Y+0.5, snap.Z, dropStack)
			s.RecordItemDropped(session, dropStack.ResolvedID(), dropStack.Count)
		}
	}

	for i := 0; i < ChestSlotCount; i++ {
		s.SetVehicleContainerSlot(entityID, i, slots[i])
	}
	for i := 0; i < 27; i++ {
		session.SetInventorySlot(9+i, slots[27+i])
	}
	for i := 0; i < 9; i++ {
		session.SetInventorySlot(36+i, slots[54+i])
	}
}

func (s *Server) applyVehicleHopperClickLocked(session *PlayerSession, tr *playerContainerTracker, entityID int32, slot int, button int8, mode int32) {
	if slot < 0 || slot >= HopperMenuSlotCount {
		return
	}
	slots := s.buildVehicleHopperMenuSlots(session, entityID)

	switch mode {
	case ContainerInputPickup:
		slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
	case ContainerInputQuickMove:
		if slot < HopperSlotCount {
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 32, 41)
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 5, 32)
		} else {
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 0, HopperSlotCount)
		}
	case ContainerInputSwap:
		if button >= 0 && button < 9 {
			hotbarIdx := 32 + int(button)
			slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
		} else if button == 40 {
			offStack := session.InventorySlot(OffHandContainerSlot)
			slots[slot], offStack = offStack, slots[slot]
			session.SetInventorySlot(OffHandContainerSlot, offStack)
		}
	case ContainerInputClone:
		if session.Snapshot().GameMode == GameModeCreative && tr.carried.IsEmpty() && !slots[slot].IsEmpty() {
			tr.carried = world.NewItemStack(slots[slot].ResolvedItemID(), MaxItemStackSize)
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
			} else {
				slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), rem)
			}
			snap := session.Snapshot()
			s.SpawnItemEntity(snap.X, snap.Y+0.5, snap.Z, dropStack)
			s.RecordItemDropped(session, dropStack.ResolvedID(), dropStack.Count)
		}
	}

	for i := 0; i < HopperSlotCount; i++ {
		s.SetVehicleContainerSlot(entityID, i, slots[i])
	}
	for i := 0; i < 27; i++ {
		session.SetInventorySlot(9+i, slots[5+i])
	}
	for i := 0; i < 9; i++ {
		session.SetInventorySlot(36+i, slots[32+i])
	}
}

func (s *Server) syncVehicleContainerViewers(actor *PlayerSession, entityID int32) error {
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	var firstErr error
	for _, sess := range sessions {
		open := sess.OpenContainer()
		if open != nil && open.VehicleEntityID == entityID {
			if err := s.syncOpenContainer(sess); err != nil && firstErr == nil {
				firstErr = err
			}
		} else if sess == actor {
			if err := s.syncOpenContainer(sess); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// OpenCrafter opens the 46-slot `minecraft:crafter_3x3` screen at (x, y, z)
// for session, sends `open_screen` + `container_set_content` + `container_set_data`,
// and emits `GameEventContainerOpen`.
func (s *Server) OpenCrafter(session *PlayerSession, x, y, z int) (int32, error) {
	if s == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	_ = s.CloseContainer(session, 0, false)

	dim := normalizeHopperDim(session.Dimension())
	s.EmitPlayerBlockVibration(session, GameEventContainerOpen, dim, x, y, z, "minecraft:crafter")

	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	tr.open = &OpenContainerState{
		ContainerID: cid,
		MenuType:    CrafterMenuType,
		BlockX:      x,
		BlockY:      y,
		BlockZ:      z,
	}
	carried := tr.carried
	tr.mu.Unlock()

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreen(cid, CrafterMenuType, "Crafter")); err != nil {
			return cid, err
		}
		slots := s.BuildCrafterMenuSlots(session, dim, x, y, z)
		stateID := session.NextContainerStateID()
		if err := session.send(protocol.PlayContainerSetContent, EncodeContainerContent(cid, stateID, slots, carried)); err != nil {
			return cid, err
		}
		if err := s.sendCrafterDataProperties(session, cid, dim, x, y, z); err != nil {
			return cid, err
		}
	}
	return cid, nil
}

func (s *Server) sendCrafterDataProperties(session *PlayerSession, cid int32, dim string, x, y, z int) error {
	if session == nil || session.send == nil {
		return nil
	}
	props := s.CrafterContainerData(dim, x, y, z)
	for i := int16(0); i < int16(len(props)); i++ {
		if err := session.send(protocol.PlayContainerSetData, EncodeContainerSetData(cid, i, props[i])); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) applyCrafterClickLocked(session *PlayerSession, tr *playerContainerTracker, bx, by, bz, slot int, button int8, mode int32) {
	if slot < 0 || slot >= CrafterMenuSlotCount || slot == CrafterMenuResultSlot {
		return
	}
	dim := normalizeHopperDim(session.Dimension())
	slots := s.BuildCrafterMenuSlots(session, dim, bx, by, bz)

	if slot >= 0 && slot < CrafterSlotCount {
		if mode == ContainerInputPickup && tr.carried.IsEmpty() && slots[slot].IsEmpty() {
			s.ToggleCrafterSlotDisabled(dim, bx, by, bz, slot)
			return
		}
		if !tr.carried.IsEmpty() && s.IsCrafterSlotDisabled(dim, bx, by, bz, slot) {
			s.SetCrafterSlotDisabled(dim, bx, by, bz, slot, false)
		}
	}

	switch mode {
	case ContainerInputPickup:
		slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
	case ContainerInputQuickMove:
		if slot < CrafterSlotCount {
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 36, 45)
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 9, 36)
		} else if slot >= 9 && slot < 45 {
			for dst := 0; dst < CrafterSlotCount && !slots[slot].IsEmpty(); dst++ {
				if s.IsCrafterSlotDisabled(dim, bx, by, bz, dst) {
					continue
				}
				slots[slot] = mergeIntoSlotSlice(slots, slots[slot], dst, dst+1)
			}
		}
	case ContainerInputSwap:
		if button >= 0 && button < 9 {
			hotbarIdx := 36 + int(button)
			if slot < CrafterSlotCount && !slots[hotbarIdx].IsEmpty() && s.IsCrafterSlotDisabled(dim, bx, by, bz, slot) {
				s.SetCrafterSlotDisabled(dim, bx, by, bz, slot, false)
			}
			slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
		} else if button == 40 {
			offStack := session.InventorySlot(OffHandContainerSlot)
			if slot < CrafterSlotCount && !offStack.IsEmpty() && s.IsCrafterSlotDisabled(dim, bx, by, bz, slot) {
				s.SetCrafterSlotDisabled(dim, bx, by, bz, slot, false)
			}
			slots[slot], offStack = offStack, slots[slot]
			session.SetInventorySlot(OffHandContainerSlot, offStack)
		}
	case ContainerInputClone:
		if session.Snapshot().GameMode == GameModeCreative && tr.carried.IsEmpty() && !slots[slot].IsEmpty() {
			tr.carried = world.NewItemStack(slots[slot].ResolvedItemID(), MaxItemStackSize)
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
			} else {
				slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), rem)
			}
			snap := session.Snapshot()
			s.SpawnItemEntityInDimension(dim, snap.X, snap.Y+0.5, snap.Z, dropStack)
			s.RecordItemDropped(session, dropStack.ResolvedID(), dropStack.Count)
		}
	}

	for i := 0; i < CrafterSlotCount; i++ {
		s.SetCrafterSlot(dim, bx, by, bz, i, slots[i], ItemMeta{})
	}
	for i := 0; i < 27; i++ {
		session.SetInventorySlot(9+i, slots[9+i])
	}
	for i := 0; i < 9; i++ {
		session.SetInventorySlot(36+i, slots[36+i])
	}
}

// SyncCrafterViewers synchronizes the open crafter container screen for all
// players currently viewing the crafter at (bx, by, bz).
func (s *Server) SyncCrafterViewers(actor *PlayerSession, bx, by, bz int) error {
	if s == nil {
		return nil
	}
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	var firstErr error
	for _, sess := range sessions {
		if sess == nil || sess.send == nil {
			continue
		}
		open := sess.OpenContainer()
		if open != nil && open.MenuType == CrafterMenuType &&
			open.BlockX == bx && open.BlockY == by && open.BlockZ == bz {
			if err := s.syncOpenContainer(sess); err != nil && firstErr == nil {
				firstErr = err
			}
		} else if sess == actor {
			if err := s.syncOpenContainer(sess); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// OpenEquineInventory opens a ClientboundHorseScreenOpenPacket (0x29) menu for
// a tamed horse, donkey, mule, skeleton_horse, zombie_horse, llama, or trader_llama.
func (s *Server) OpenEquineInventory(session *PlayerSession, entityID int32) (int32, error) {
	if s == nil || s.entities == nil || session == nil || session.IsDead() {
		return 0, nil
	}
	ent := s.entities.Get(entityID)
	if ent == nil || !IsHorseLikeMob(ent.TypeName) || !s.IsMobTamed(entityID) {
		return 0, nil
	}
	if open := session.OpenContainer(); open != nil {
		_ = s.CloseContainer(session, open.ContainerID, true)
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	tr.open = &OpenContainerState{
		ContainerID:     cid,
		MenuType:        MenuTypeHorse,
		VehicleEntityID: entityID,
	}
	tr.mu.Unlock()

	chestSlots := s.EquineChestSlotCountFor(entityID)
	columns := int32(chestSlots / 3)
	if session.send != nil {
		if err := session.send(protocol.PlayHorseScreenOpen, EncodeHorseScreenOpen(cid, columns, entityID)); err != nil {
			return cid, err
		}
	}
	return cid, s.syncOpenContainer(session)
}

// BuildEquineMenuSlots builds the container slot slice for a horse/llama screen:
//   - Slot 0: Saddle (`IsEquineSaddled`)
//   - Slot 1: Horse armor (`HorseArmorItem`) or Llama carpet (`LlamaCarpetItem`)
//   - Slots 2 .. 2+chestSlots-1: Chest slots when `HasEquineChest` (`EquineInventorySlot`)
//   - Remaining 36 slots: Player main inventory (9..35) + hotbar (36..44)
func (s *Server) BuildEquineMenuSlots(session *PlayerSession, entityID int32) []world.ItemStack {
	chestSlots := 0
	if s != nil && s.HasEquineChest(entityID) {
		chestSlots = s.EquineChestSlotCountFor(entityID)
	}
	equipAndChest := 2 + chestSlots
	slots := make([]world.ItemStack, equipAndChest+36)
	if s != nil && entityID > 0 {
		if s.IsEquineSaddled(entityID) {
			slots[0] = world.NewNamedItemStack("minecraft:saddle", 1)
		}
		if armorItem := s.HorseArmorItem(entityID); armorItem != "" {
			slots[1] = world.NewNamedItemStack(armorItem, 1)
		} else if carpetItem := s.LlamaCarpetItem(entityID); carpetItem != "" {
			slots[1] = world.NewNamedItemStack(carpetItem, 1)
		}
		for i := 0; i < chestSlots; i++ {
			slots[2+i] = s.EquineInventorySlot(entityID, i)
		}
	}
	if session != nil {
		for i := 0; i < 27; i++ {
			slots[equipAndChest+i] = session.InventorySlot(9 + i)
		}
		for i := 0; i < 9; i++ {
			slots[equipAndChest+27+i] = session.InventorySlot(36 + i)
		}
	}
	return slots
}

func (s *Server) canAcceptEquineSlot(entityID int32, slot int, stack world.ItemStack) bool {
	if stack.IsEmpty() || s == nil || s.entities == nil {
		return false
	}
	ent := s.entities.Get(entityID)
	if ent == nil {
		return false
	}
	norm := canonicalResourceName(ent.TypeName)
	itemName := canonicalResourceName(stack.ResolvedID())
	switch slot {
	case 0:
		if norm == MobTypeLlama || norm == MobTypeTraderLlama {
			return false
		}
		return itemName == "minecraft:saddle"
	case 1:
		if norm == MobTypeHorse {
			return IsHorseArmorItem(itemName)
		}
		if norm == MobTypeLlama || norm == MobTypeTraderLlama {
			_, ok := CarpetColorByItemName(itemName)
			return ok
		}
		return false
	default:
		return true
	}
}

func (s *Server) applyEquineContainerClickLocked(session *PlayerSession, tr *playerContainerTracker, entityID int32, slot int, button int8, mode int32) {
	if s == nil || session == nil || entityID <= 0 {
		return
	}
	slots := s.BuildEquineMenuSlots(session, entityID)
	chestSlots := 0
	if s.HasEquineChest(entityID) {
		chestSlots = s.EquineChestSlotCountFor(entityID)
	}
	equipAndChest := 2 + chestSlots
	totalSlots := equipAndChest + 36
	if slot < 0 || slot >= totalSlots {
		return
	}

	switch mode {
	case ContainerInputPickup:
		if (slot == 0 || slot == 1) && !tr.carried.IsEmpty() {
			if !s.canAcceptEquineSlot(entityID, slot, tr.carried) {
				return
			}
			if slots[slot].IsEmpty() {
				slots[slot] = world.NewItemStack(tr.carried.ResolvedItemID(), 1)
				if tr.carried.Count <= 1 {
					tr.carried = world.ItemStack{}
				} else {
					tr.carried.Count--
				}
			} else if tr.carried.Count == 1 {
				slots[slot], tr.carried = tr.carried, slots[slot]
			}
		} else {
			slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
		}
	case ContainerInputQuickMove:
		if slot < equipAndChest {
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], equipAndChest+27, totalSlots)
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], equipAndChest, equipAndChest+27)
		} else {
			cur := slots[slot]
			if !cur.IsEmpty() {
				if slots[0].IsEmpty() && s.canAcceptEquineSlot(entityID, 0, cur) {
					slots[0] = world.NewItemStack(cur.ResolvedItemID(), 1)
					if cur.Count <= 1 {
						slots[slot] = world.ItemStack{}
					} else {
						slots[slot].Count--
					}
				} else if slots[1].IsEmpty() && s.canAcceptEquineSlot(entityID, 1, cur) {
					slots[1] = world.NewItemStack(cur.ResolvedItemID(), 1)
					if cur.Count <= 1 {
						slots[slot] = world.ItemStack{}
					} else {
						slots[slot].Count--
					}
				} else if chestSlots > 0 {
					slots[slot] = mergeIntoSlotSlice(slots, cur, 2, equipAndChest)
				}
			}
		}
	case ContainerInputSwap:
		if button >= 0 && button < 9 {
			hotbarIdx := equipAndChest + 27 + int(button)
			if slot == 0 || slot == 1 {
				if !slots[hotbarIdx].IsEmpty() && (!s.canAcceptEquineSlot(entityID, slot, slots[hotbarIdx]) || slots[hotbarIdx].Count > 1) {
					return
				}
			}
			slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
		}
	case ContainerInputClone:
		if session.Snapshot().GameMode == GameModeCreative && tr.carried.IsEmpty() && !slots[slot].IsEmpty() {
			tr.carried = world.NewItemStack(slots[slot].ResolvedItemID(), MaxItemStackSize)
		}
	}

	// Sync slot 0: Saddle
	wantSaddled := !slots[0].IsEmpty() && canonicalResourceName(slots[0].ResolvedID()) == "minecraft:saddle"
	if wantSaddled != s.IsEquineSaddled(entityID) {
		s.EquipEquineSaddle(entityID, wantSaddled)
	}

	// Sync slot 1: Horse armor or Llama carpet
	if ent := s.entities.Get(entityID); ent != nil {
		norm := canonicalResourceName(ent.TypeName)
		switch norm {
		case MobTypeHorse:
			curArmor := s.HorseArmorItem(entityID)
			newItem := ""
			if !slots[1].IsEmpty() {
				newItem = canonicalResourceName(slots[1].ResolvedID())
			}
			if newItem != curArmor {
				if curArmor != "" {
					_, _ = s.RemoveHorseArmor(entityID)
				}
				if newItem != "" && IsHorseArmorItem(newItem) {
					s.EquipHorseArmor(entityID, slots[1])
				}
			}
		case MobTypeLlama, MobTypeTraderLlama:
			curCarpet := s.LlamaCarpetItem(entityID)
			newItem := ""
			if !slots[1].IsEmpty() {
				newItem = canonicalResourceName(slots[1].ResolvedID())
			}
			if newItem != curCarpet {
				if newItem == "" {
					mgr := s.equineManager()
					mgr.mu.Lock()
					if st := mgr.equines[entityID]; st != nil {
						st.CarpetColor = -1
					}
					mgr.mu.Unlock()
					cp := ent.ChunkPos()
					s.BroadcastDimensionChunk(ent.EffectiveDimension(), cp.X, cp.Z, protocol.PlaySetEquipment,
						EncodeBodyEquipmentPacket(entityID, world.ItemStack{}))
				} else if color, ok := CarpetColorByItemName(newItem); ok {
					s.EquipLlamaCarpet(entityID, color)
				}
			}
		}
	}

	// Sync chest slots 2 .. 2+chestSlots-1
	for i := 0; i < chestSlots; i++ {
		s.SetEquineInventorySlot(entityID, i, slots[2+i])
	}

	// Sync player inventory
	for i := 0; i < 27; i++ {
		session.SetInventorySlot(9+i, slots[equipAndChest+i])
	}
	for i := 0; i < 9; i++ {
		session.SetInventorySlot(36+i, slots[equipAndChest+27+i])
	}
}
