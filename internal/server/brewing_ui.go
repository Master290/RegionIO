package server

import (
	"errors"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// --- Brewing Stand Container UI (Open / Click / Sync) ---

// OpenBrewingStand opens the brewing stand UI at (x, y, z) for session and
// sends open_screen (MenuTypeBrewingStand = 11), container_set_content, and
// the two container_set_data properties (brew time and fuel charges).
func (s *Server) OpenBrewingStand(session *PlayerSession, x, y, z int) (int32, error) {
	if s == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	_ = s.CloseContainer(session, 0, false)

	dim := session.Dimension()
	if dim == "" {
		dim = world.DimensionOverworld
	}
	normDim := world.NormalizeDimension(dim)

	bs := s.brewingState()
	bs.mu.Lock()
	b := s.getOrCreateBrewingStandInDimLocked(bs, normDim, x, y, z)
	b.lastBrewer = session
	title := "Brewing Stand"
	if b.CustomName != "" {
		title = b.CustomName
	}
	bs.mu.Unlock()

	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	tr.open = &OpenContainerState{
		ContainerID: cid,
		MenuType:    MenuTypeBrewingStand,
		BlockX:      x,
		BlockY:      y,
		BlockZ:      z,
	}
	carried := tr.carried
	tr.mu.Unlock()

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreen(cid, MenuTypeBrewingStand, title)); err != nil {
			return cid, err
		}
		slots := s.buildBrewingStandMenuSlots(session, x, y, z)
		stateID := session.NextContainerStateID()
		if err := session.send(protocol.PlayContainerSetContent, s.encodeBrewingStandContainerContent(session, cid, stateID, x, y, z, slots, carried)); err != nil {
			return cid, err
		}
		if err := s.sendBrewingStandDataProperties(session, cid, x, y, z); err != nil {
			return cid, err
		}
	}
	return cid, nil
}

func (s *Server) encodeBrewingStandContainerContent(
	session *PlayerSession,
	containerID, stateID int32,
	x, y, z int,
	slots []world.ItemStack,
	carried world.ItemStack,
) []byte {
	dim := world.DimensionOverworld
	if session != nil && session.Dimension() != "" {
		dim = session.Dimension()
	}
	stand, _ := s.BrewingStandAtInDim(dim, x, y, z)

	w := protocol.NewWriter(32 + len(slots)*14)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.VarInt(int32(len(slots)))
	for i, st := range slots {
		if IsPotionOrTippedArrowItem(st) {
			var pot string
			switch {
			case i < 3:
				pot = stand.PotionTypes[i]
			case i >= 5 && i < 32 && session != nil:
				pot = GetSlotPotionType(session, 9+(i-5))
			case i >= 32 && i < 41 && session != nil:
				pot = GetSlotPotionType(session, 36+(i-32))
			}
			EncodeSlotWithPotionContents(w, st, pot)
			continue
		}
		writeContainerItemStack(w, st)
	}
	if IsPotionOrTippedArrowItem(carried) && session != nil {
		EncodeSlotWithPotionContents(w, carried, getCarriedPotionTypeForStack(session, carried))
	} else {
		writeContainerItemStack(w, carried)
	}
	return w.Bytes()
}

func (s *Server) buildBrewingStandMenuSlots(session *PlayerSession, x, y, z int) []world.ItemStack {
	dim := world.DimensionOverworld
	if session != nil && session.Dimension() != "" {
		dim = session.Dimension()
	}
	standSlots := s.BrewingStandSlotsInDim(dim, x, y, z)
	inv := session.Inventory()
	slots := make([]world.ItemStack, BrewingStandMenuSlotCount)
	copy(slots[0:5], standSlots[:])
	copy(slots[5:32], inv[9:36])
	copy(slots[32:41], inv[36:45])
	return slots
}

func (s *Server) sendBrewingStandDataProperties(session *PlayerSession, containerID int32, x, y, z int) error {
	if session == nil || session.send == nil {
		return nil
	}
	dim := session.Dimension()
	if dim == "" {
		dim = world.DimensionOverworld
	}
	b, _ := s.BrewingStandAtInDim(dim, x, y, z)
	if err := session.send(protocol.PlayContainerSetData, EncodeContainerSetData(containerID, BrewingDataBrewTime, b.BrewTime)); err != nil {
		return err
	}
	return session.send(protocol.PlayContainerSetData, EncodeContainerSetData(containerID, BrewingDataFuelUses, b.Fuel))
}

// HandleBrewingStandClick processes a ContainerClick on an open brewing stand
// screen, enforcing bottle/ingredient/fuel slot constraints, preserving potion
// type metadata across bottle moves, and syncing viewers.
func (s *Server) HandleBrewingStandClick(session *PlayerSession, click ContainerClick) error {
	if s == nil || session == nil || session.IsDead() {
		return nil
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	if tr.open == nil || tr.open.ContainerID != click.ContainerID || tr.open.MenuType != MenuTypeBrewingStand {
		tr.mu.Unlock()
		return nil
	}
	bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
	slot := int(click.Slot)

	if slot == -999 {
		if !tr.carried.IsEmpty() {
			dropCount := tr.carried.Count
			if click.Button == 1 {
				dropCount = 1
			}
			dropStack := world.NewItemStack(tr.carried.ResolvedItemID(), dropCount)
			droppedPotion := getCarriedPotionTypeForStack(session, tr.carried)
			rem := tr.carried.Count - dropCount
			if rem <= 0 {
				tr.carried = world.ItemStack{}
				SetCarriedPotionType(session, "")
			} else {
				tr.carried = world.NewItemStack(tr.carried.ResolvedItemID(), rem)
			}
			snap := session.Snapshot()
			entID, _ := s.SpawnItemEntityInDimension(snap.Dimension, snap.X, snap.Y+0.5, snap.Z, dropStack)
			if entID > 0 && IsPotionOrTippedArrowItem(dropStack) && droppedPotion != "" {
				s.AssociateDroppedPotionEntity(entID, droppedPotion)
			}
		}
		tr.mu.Unlock()
		return s.syncBrewingStandViewers(session, bx, by, bz)
	}

	s.applyBrewingStandClickLocked(session, tr, bx, by, bz, slot, click.Button, click.Mode)
	tr.mu.Unlock()
	return s.syncBrewingStandViewers(session, bx, by, bz)
}

func (s *Server) applyBrewingStandClickLocked(
	session *PlayerSession,
	tr *playerContainerTracker,
	bx, by, bz, slot int,
	button int8,
	mode int32,
) {
	if slot < 0 || slot >= BrewingStandMenuSlotCount {
		return
	}
	dim := session.Dimension()
	if dim == "" {
		dim = world.DimensionOverworld
	}
	normDim := world.NormalizeDimension(dim)

	bs := s.brewingState()
	bs.mu.Lock()
	stand := s.getOrCreateBrewingStandInDimLocked(bs, normDim, bx, by, bz)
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
			// Bottle slot (0..2): max stack size = 1, only potions / glass_bottle.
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
			prevSlotID := slots[slot].ResolvedItemID()
			prevCarriedID := tr.carried.ResolvedItemID()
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
			} else if !slots[slot].IsEmpty() && !tr.carried.IsEmpty() && prevSlotID != prevCarriedID {
				slotPotions[slot], carriedPotion = carriedPotion, slotPotions[slot]
			} else if tr.carried.IsEmpty() {
				carriedPotion = ""
			}
		}

	case ContainerInputQuickMove:
		if slot < BrewingStandSlotCount {
			// Move from brewing stand slot (0..4) -> player inventory (5..40).
			movedPotion := slotPotions[slot]
			wasBottleSlot := slot < 3 && IsPotionItem(slots[slot])
			if IsPotionItem(slots[slot]) {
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
				slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 5, BrewingStandMenuSlotCount)
				if slots[slot].IsEmpty() {
					slotPotions[slot] = ""
				}
			}
		} else {
			// Move from player inventory (5..40) -> brewing stand (fuel, ingredient, or bottle),
			// or fallback between main inventory (5..32) and hotbar (32..41).
			clicked := slots[slot]
			clickedPotion := slotPotions[slot]
			if !clicked.IsEmpty() {
				prevCount := clicked.Count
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
				if slots[slot].Count == prevCount {
					if slot >= 5 && slot < 32 {
						if IsPotionItem(slots[slot]) {
							for dst := 32; dst < BrewingStandMenuSlotCount && !slots[slot].IsEmpty(); dst++ {
								if slots[dst].IsEmpty() {
									slots[dst] = slots[slot]
									slotPotions[dst] = clickedPotion
									slots[slot] = world.ItemStack{}
									slotPotions[slot] = ""
									break
								}
							}
						} else {
							slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 32, BrewingStandMenuSlotCount)
						}
					} else if slot >= 32 && slot < BrewingStandMenuSlotCount {
						if IsPotionItem(slots[slot]) {
							for dst := 5; dst < 32 && !slots[slot].IsEmpty(); dst++ {
								if slots[dst].IsEmpty() {
									slots[dst] = slots[slot]
									slotPotions[dst] = clickedPotion
									slots[slot] = world.ItemStack{}
									slotPotions[slot] = ""
									break
								}
							}
						} else {
							slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 5, 32)
						}
					}
				}
			}
		}

	case ContainerInputSwap:
		if button >= 0 && button < 9 {
			hotbarIdx := 32 + int(button)
			hbStack := slots[hotbarIdx]
			canSwap := true
			switch {
			case slot >= 0 && slot < 3:
				canSwap = hbStack.IsEmpty() || (CanPlaceInBrewingBottleSlot(hbStack) && hbStack.Count == 1)
			case slot == BrewingStandSlotIngredient:
				canSwap = hbStack.IsEmpty() || IsBrewingIngredient(hbStack)
			case slot == BrewingStandSlotFuel:
				canSwap = hbStack.IsEmpty() || IsBrewingFuel(hbStack)
			}
			if canSwap {
				if slot < 3 && IsPotionItem(slots[slot]) && slotPotions[slot] != "" && slotPotions[slot] != PotionWater {
					s.TriggerBrewedPotion(session, slotPotions[slot])
				}
				slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
				slotPotions[slot], slotPotions[hotbarIdx] = slotPotions[hotbarIdx], slotPotions[slot]
			}
		} else if button == 40 {
			offStack := session.InventorySlot(OffHandContainerSlot)
			offPotion := GetSlotPotionType(session, OffHandContainerSlot)
			canSwap := true
			switch {
			case slot >= 0 && slot < 3:
				canSwap = offStack.IsEmpty() || (CanPlaceInBrewingBottleSlot(offStack) && offStack.Count == 1)
			case slot == BrewingStandSlotIngredient:
				canSwap = offStack.IsEmpty() || IsBrewingIngredient(offStack)
			case slot == BrewingStandSlotFuel:
				canSwap = offStack.IsEmpty() || IsBrewingFuel(offStack)
			}
			if canSwap {
				if slot < 3 && IsPotionItem(slots[slot]) && slotPotions[slot] != "" && slotPotions[slot] != PotionWater {
					s.TriggerBrewedPotion(session, slotPotions[slot])
				}
				slots[slot], offStack = offStack, slots[slot]
				slotPotions[slot], offPotion = offPotion, slotPotions[slot]
				session.SetInventorySlot(OffHandContainerSlot, offStack)
				SetSlotPotionType(session, OffHandContainerSlot, offPotion)
			}
		}

	case ContainerInputPickupAll:
		if !IsPotionItem(tr.carried) {
			applyPickupAllSlice(slots, &tr.carried, 0)
		}

	case ContainerInputClone:
		if session.Snapshot().GameMode == GameModeCreative && tr.carried.IsEmpty() && !slots[slot].IsEmpty() {
			maxSt := brewingItemMaxStackSize(slots[slot])
			tr.carried = world.NewItemStack(slots[slot].ResolvedItemID(), maxSt)
			carriedPotion = slotPotions[slot]
		}

	case ContainerInputThrow:
		if !slots[slot].IsEmpty() {
			dropCount := int32(1)
			if button == 1 {
				dropCount = slots[slot].Count
			}
			dropStack := world.NewItemStack(slots[slot].ResolvedItemID(), dropCount)
			droppedPotion := slotPotions[slot]
			rem := slots[slot].Count - dropCount
			if rem <= 0 {
				slots[slot] = world.ItemStack{}
				slotPotions[slot] = ""
			} else {
				slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), rem)
			}
			if slot < 3 && IsPotionItem(dropStack) && droppedPotion != "" && droppedPotion != PotionWater {
				s.TriggerBrewedPotion(session, droppedPotion)
			}
			snap := session.Snapshot()
			entID, _ := s.SpawnItemEntityInDimension(snap.Dimension, snap.X, snap.Y+0.5, snap.Z, dropStack)
			if entID > 0 && IsPotionOrTippedArrowItem(dropStack) && droppedPotion != "" {
				s.AssociateDroppedPotionEntity(entID, droppedPotion)
			}
		}
	}

	// Write updated slots back to the brewing stand and player inventory.
	for i := 0; i < BrewingStandSlotCount; i++ {
		pType := ""
		if i < 3 {
			pType = slotPotions[i]
		}
		s.SetBrewingSlotInDim(normDim, bx, by, bz, i, slots[i], pType)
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

func (s *Server) syncBrewingStandViewers(actor *PlayerSession, bx, by, bz int) error {
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	var firstErr error
	for _, sess := range sessions {
		open := sess.OpenContainer()
		if open != nil && open.MenuType == MenuTypeBrewingStand &&
			open.BlockX == bx && open.BlockY == by && open.BlockZ == bz {
			if err := s.syncOpenBrewingStand(sess); err != nil && firstErr == nil {
				firstErr = err
			}
		} else if sess == actor {
			if err := s.syncOpenBrewingStand(sess); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (s *Server) syncOpenBrewingStand(session *PlayerSession) error {
	if s == nil || session == nil || session.send == nil {
		return nil
	}
	open := session.OpenContainer()
	if open == nil || open.MenuType != MenuTypeBrewingStand {
		return nil
	}
	slots := s.buildBrewingStandMenuSlots(session, open.BlockX, open.BlockY, open.BlockZ)
	carried := session.CarriedItem()
	stateID := session.NextContainerStateID()
	if err := session.send(protocol.PlayContainerSetContent, s.encodeBrewingStandContainerContent(session, open.ContainerID, stateID, open.BlockX, open.BlockY, open.BlockZ, slots, carried)); err != nil {
		return err
	}
	return s.sendBrewingStandDataProperties(session, open.ContainerID, open.BlockX, open.BlockY, open.BlockZ)
}

func (s *Server) broadcastBrewingStandProgressToViewers(bx, by, bz int, slotsChanged bool) {
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	for _, sess := range sessions {
		open := sess.OpenContainer()
		if open == nil || open.MenuType != MenuTypeBrewingStand ||
			open.BlockX != bx || open.BlockY != by || open.BlockZ != bz {
			continue
		}
		if slotsChanged {
			_ = s.syncOpenBrewingStand(sess)
		} else {
			_ = s.sendBrewingStandDataProperties(sess, open.ContainerID, bx, by, bz)
		}
	}
}
