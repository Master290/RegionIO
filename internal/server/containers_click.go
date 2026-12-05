// Container click entry points and dispatch, player inventory click handling,
// armor/curse and firework helpers, and low-level slot pickup/merge/move primitives.

package server

import (
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// HandleContainerClickWithState processes a slot click while checking whether the
// client's stateID matches the server's current ContainerStateID. On mismatch, a
// full container + cursor item resync is guaranteed after applying the click
// (matching ServerGamePacketListenerImpl.handleContainerClick in 26.1.2).
func (s *Server) HandleContainerClickWithState(session *PlayerSession, containerID, stateID int32, slot int, button int8, mode int32) error {
	if s == nil || session == nil || session.IsDead() {
		return nil
	}
	stateMismatch := stateID != session.ContainerStateID()
	prevStateID := session.ContainerStateID()
	err := s.HandleContainerClick(session, containerID, slot, button, mode)
	if err != nil {
		return err
	}
	if stateMismatch {
		if session.ContainerStateID() == prevStateID {
			if err := s.syncOpenContainer(session); err != nil {
				return err
			}
		}
		return s.SendSetCursorItem(session)
	}
	return nil
}

// HandleContainerClickPacket processes a protocol 775 serverbound container_click
// packet with HashedStack prediction verification and incremental/full remote state sync.
func (s *Server) HandleContainerClickPacket(session *PlayerSession, click ContainerClick) error {
	if s == nil || session == nil || session.IsDead() {
		return nil
	}
	tr := getContainerTracker(session)
	tr.syncMu.Lock()
	tr.mu.Lock()
	if click.ContainerID != 0 && (tr.open == nil || tr.open.ContainerID != click.ContainerID) {
		tr.mu.Unlock()
		tr.syncMu.Unlock()
		return nil
	}
	if click.ContainerID == 0 && tr.open != nil {
		tr.mu.Unlock()
		tr.syncMu.Unlock()
		return s.HandleContainerClickWithState(session, click.ContainerID, click.StateID, int(click.Slot), click.Button, click.Mode)
	}
	_, _, _, supported := s.buildActiveMenuSlotDataLocked(session, tr)
	if tr.open != nil && tr.open.VehicleEntityID != 0 {
		supported = false
	}
	if !supported {
		tr.mu.Unlock()
		tr.syncMu.Unlock()
		return s.HandleContainerClickWithState(session, click.ContainerID, click.StateID, int(click.Slot), click.Button, click.Mode)
	}
	if session.Snapshot().GameMode == GameModeSpectator {
		tr.mu.Unlock()
		err := s.syncActiveContainerLocked(session, tr)
		tr.syncMu.Unlock()
		return err
	}

	stateMismatch := click.StateID != session.ContainerStateID()
	activeCID, preSlots, preCarried, _ := s.buildActiveMenuSlotDataLocked(session, tr)
	if tr.remoteContainerID != activeCID || len(tr.remoteSlots) != len(preSlots) || !tr.hasRemoteCarried {
		setTrackerRemoteSnapshot(tr, activeCID, preSlots, preCarried)
	}

	pendingDrop, mutated, sharedStorage, sharedDim, sharedX, sharedY, sharedZ := s.mutateSupportedClickLocked(session, tr, click.ContainerID, int(click.Slot), click.Button, click.Mode)
	postCID, postSlots, postCarried, _ := s.buildActiveMenuSlotDataLocked(session, tr)

	if click.HasWirePrediction {
		for sl, hs := range click.ChangedSlots {
			if sl >= 0 && sl < len(tr.remoteSlots) {
				tr.remoteSlots[sl] = hs
			}
		}
		tr.remoteCarried = click.Carried
		tr.hasRemoteCarried = true
	}
	tr.mu.Unlock()

	if !pendingDrop.IsEmpty() {
		_, _ = s.SpawnPlayerDroppedItem(session, pendingDrop)
		s.RecordItemDropped(session, pendingDrop.Stack.ResolvedID(), pendingDrop.Stack.Count)
	}
	if mutated {
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
	}

	var sendErr error
	if stateMismatch || !click.HasWirePrediction {
		setTrackerRemoteSnapshot(tr, postCID, postSlots, postCarried)
		if session.send != nil {
			stateID := session.NextContainerStateID()
			if err := session.send(protocol.PlayContainerSetContent, encodeContainerContentFromSlotData(postCID, stateID, postSlots, postCarried)); err != nil {
				sendErr = err
			}
			if err := session.send(protocol.PlaySetCursorItem, encodeSetCursorItemFromSlotData(postCarried)); err != nil && sendErr == nil {
				sendErr = err
			}
		}
	} else {
		for i := 0; i < len(postSlots); i++ {
			actualHS := postSlots[i].ToHashedStack()
			if i >= len(tr.remoteSlots) || !actualHS.Matches(tr.remoteSlots[i]) {
				if session.send != nil {
					stateID := session.NextContainerStateID()
					if err := session.send(protocol.PlayContainerSetSlot, encodeContainerSlotFromSlotData(postCID, stateID, i, postSlots[i])); err != nil && sendErr == nil {
						sendErr = err
					}
				}
				if i < len(tr.remoteSlots) {
					tr.remoteSlots[i] = actualHS
				}
			}
		}
		actualCarriedHS := postCarried.ToHashedStack()
		if !tr.hasRemoteCarried || !actualCarriedHS.Matches(tr.remoteCarried) {
			if session.send != nil {
				if err := session.send(protocol.PlaySetCursorItem, encodeSetCursorItemFromSlotData(postCarried)); err != nil && sendErr == nil {
					sendErr = err
				}
			}
			tr.remoteCarried = actualCarriedHS
			tr.hasRemoteCarried = true
		}
	}
	tr.syncMu.Unlock()

	if sharedStorage {
		if err := s.syncOtherStorageViewers(session, sharedDim, sharedX, sharedY, sharedZ); err != nil && sendErr == nil {
			sendErr = err
		}
	}
	return sendErr
}

func (s *Server) mutateSupportedClickLocked(
	session *PlayerSession,
	tr *playerContainerTracker,
	containerID int32,
	slot int,
	button int8,
	mode int32,
) (pendingDrop containerSlotData, mutated bool, sharedStorage bool, sharedDim string, sharedX, sharedY, sharedZ int) {
	if mode == ContainerInputQuickCraft {
		var qcShared bool
		mutated, sharedDim, sharedX, sharedY, sharedZ, qcShared = s.handleQuickCraftMutateLocked(session, tr, containerID, slot, button)
		if qcShared && mutated {
			sharedStorage = true
		}
		return containerSlotData{}, mutated, sharedStorage, sharedDim, sharedX, sharedY, sharedZ
	}
	if tr.dragStatus != 0 {
		tr.dragStatus = 0
		tr.dragType = 0
		tr.dragSlots = nil
	}

	if slot == -999 && (mode == ContainerInputPickup || mode == ContainerInputThrow) {
		carried := getCarriedSlotDataLocked(session, tr)
		if !carried.IsEmpty() {
			dropCount := carried.Stack.Count
			if button == 1 {
				dropCount = 1
			}
			pendingDrop = carried.WithCount(dropCount)
			setCarriedSlotDataLocked(session, tr, carried.WithCount(carried.Stack.Count-dropCount))
			mutated = true
		}
		return pendingDrop, mutated, false, "", 0, 0, 0
	}

	if containerID == 0 {
		pendingDrop, mutated = s.applyPlayerInventoryClickDataLocked(session, tr, slot, button, mode)
		return pendingDrop, mutated, false, "", 0, 0, 0
	}
	if tr.open == nil || tr.open.ContainerID != containerID {
		return containerSlotData{}, false, false, "", 0, 0, 0
	}
	switch tr.open.MenuType {
	case MenuTypeGeneric9x3, MenuTypeShulkerBox:
		if tr.open.IsEnderChest {
			pendingDrop, mutated = s.applyEnderChestClickDataLocked(session, tr, slot, button, mode)
			return pendingDrop, mutated, false, "", 0, 0, 0
		}
		bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		openDim := tr.open.Dimension
		if openDim == "" {
			openDim = session.Dimension()
		}
		pendingDrop, mutated = s.applyChestClickDataLocked(session, tr, bx, by, bz, slot, button, mode)
		return pendingDrop, mutated, mutated, openDim, bx, by, bz
	case MenuTypeGeneric9x6:
		bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		px, py, pz := tr.open.PartnerX, tr.open.PartnerY, tr.open.PartnerZ
		openDim := tr.open.Dimension
		if openDim == "" {
			openDim = session.Dimension()
		}
		pendingDrop, mutated = s.applyDoubleChestClickDataLocked(session, tr, bx, by, bz, px, py, pz, slot, button, mode)
		return pendingDrop, mutated, mutated, openDim, bx, by, bz
	case MenuTypeCrafting:
		pendingDrop, mutated = s.applyCraftingTableClickDataLocked(session, tr, slot, button, mode)
		return pendingDrop, mutated, false, "", 0, 0, 0
	}
	return containerSlotData{}, false, false, "", 0, 0, 0
}

// HandleContainerClick processes a slot click on either the player's inventory
// container (containerID == 0) or the currently open chest / crafting table
// container, updating authoritative slot contents and synchronizing the client.
func (s *Server) HandleContainerClick(session *PlayerSession, containerID int32, slot int, button int8, mode int32) error {
	if s == nil || session == nil || session.IsDead() {
		return nil
	}
	if session.Snapshot().GameMode == GameModeSpectator {
		return s.syncOpenContainer(session)
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()

	if mode == ContainerInputQuickCraft {
		return s.handleQuickCraftClickLocked(session, tr, containerID, slot, button)
	}
	if tr.dragStatus != 0 {
		tr.dragStatus = 0
		tr.dragType = 0
		tr.dragSlots = nil
	}

	// Clicking outside the window (-999) with Pickup or Throw drops carried item(s).
	if slot == -999 && (mode == ContainerInputPickup || mode == ContainerInputThrow) {
		carried := getCarriedSlotDataLocked(session, tr)
		if !carried.IsEmpty() {
			dropCount := carried.Stack.Count
			if button == 1 {
				dropCount = 1
			}
			pendingDrop := carried.WithCount(dropCount)
			setCarriedSlotDataLocked(session, tr, carried.WithCount(carried.Stack.Count-dropCount))
			tr.mu.Unlock()
			_, _ = s.SpawnPlayerDroppedItem(session, pendingDrop)
			s.RecordItemDropped(session, pendingDrop.Stack.ResolvedID(), pendingDrop.Stack.Count)
			return s.syncOpenContainer(session)
		}
		tr.mu.Unlock()
		return s.syncOpenContainer(session)
	}

	if containerID == 0 {
		s.applyPlayerInventoryClickLocked(session, tr, slot, button, mode)
		tr.mu.Unlock()
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return s.syncPlayerInventoryContainer(session)
	}

	if tr.open == nil || tr.open.ContainerID != containerID {
		tr.mu.Unlock()
		return nil
	}

	switch tr.open.MenuType {
	case MenuTypeGeneric9x3, MenuTypeShulkerBox:
		if tr.open.VehicleEntityID != 0 {
			vehID := tr.open.VehicleEntityID
			s.applyVehicleChestClickLocked(session, tr, vehID, slot, button, mode)
			tr.mu.Unlock()
			s.TriggerInventoryChanged(session)
			s.UnlockRecipesForInventory(session)
			return s.syncVehicleContainerViewers(session, vehID)
		}
		if tr.open.IsEnderChest {
			s.applyEnderChestClickLocked(session, tr, slot, button, mode)
			tr.mu.Unlock()
			s.TriggerInventoryChanged(session)
			s.UnlockRecipesForInventory(session)
			return s.syncOpenContainer(session)
		}
		bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		s.applyChestClickLocked(session, tr, bx, by, bz, slot, button, mode)
		tr.mu.Unlock()
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return s.syncChestViewers(session, bx, by, bz)
	case MenuTypeGeneric9x6:
		bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		px, py, pz := tr.open.PartnerX, tr.open.PartnerY, tr.open.PartnerZ
		s.applyDoubleChestClickLocked(session, tr, bx, by, bz, px, py, pz, slot, button, mode)
		tr.mu.Unlock()
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return s.syncChestViewers(session, bx, by, bz)
	case MenuTypeHopper:
		if tr.open.VehicleEntityID != 0 {
			vehID := tr.open.VehicleEntityID
			s.applyVehicleHopperClickLocked(session, tr, vehID, slot, button, mode)
			tr.mu.Unlock()
			s.TriggerInventoryChanged(session)
			s.UnlockRecipesForInventory(session)
			return s.syncVehicleContainerViewers(session, vehID)
		}
		openCopy := *tr.open
		tr.mu.Unlock()
		return s.HandleHopperClick(session, &openCopy, slot, button, mode)
	case CrafterMenuType:
		bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		s.applyCrafterClickLocked(session, tr, bx, by, bz, slot, button, mode)
		tr.mu.Unlock()
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return s.SyncCrafterViewers(session, bx, by, bz)
	case MenuTypeGeneric3x3:
		bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		s.ApplyDispenserOrDropperClickLocked(session, tr, bx, by, bz, int(slot), button, mode)
		tr.mu.Unlock()
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return s.SyncDispenserViewers(session, bx, by, bz)
	case MenuTypeCrafting:
		s.applyCraftingTableClickLocked(session, tr, slot, button, mode)
		tr.mu.Unlock()
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return s.syncOpenContainer(session)
	case MenuTypeFurnace, MenuTypeBlastFurnace, MenuTypeSmoker:
		menuType := tr.open.MenuType
		dim := tr.open.Dimension
		bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		prevOut := s.FurnaceSlotsInDim(dim, bx, by, bz)[world.FurnaceSlotOutput]
		s.applyFurnaceClickLockedInDim(session, tr, dim, menuType, bx, by, bz, slot, button, mode)
		tr.mu.Unlock()
		if slot == world.FurnaceSlotOutput && !prevOut.IsEmpty() {
			newOut := s.FurnaceSlotsInDim(dim, bx, by, bz)[world.FurnaceSlotOutput]
			if taken := prevOut.Count - newOut.Count; taken > 0 {
				s.RecordItemCrafted(session, prevOut.ResolvedID(), taken)
			}
		}
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return s.syncFurnaceViewersInDim(session, dim, bx, by, bz)
	case MenuTypeEnchantment:
		s.applyEnchantingTableClickLocked(session, tr, slot, button, mode)
		tr.mu.Unlock()
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return s.syncOpenContainer(session)
	case MenuTypeAnvil:
		bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		tookResult, costPaid, _ := s.applyAnvilClickLocked(session, tr, slot, button, mode)
		tr.mu.Unlock()
		if costPaid > 0 {
			_ = s.AddPlayerExperienceLevels(session, -costPaid)
		}
		if tookResult {
			s.TriggerInventoryChanged(session)
			s.UnlockRecipesForInventory(session)
			if s.DamageAnvilBlockOnUse(session, bx, by, bz, nil) {
				return nil
			}
		} else {
			s.TriggerInventoryChanged(session)
			s.UnlockRecipesForInventory(session)
		}
		return s.syncOpenContainer(session)
	case MenuTypeGrindstone:
		bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		tookResult, xpAward := s.applyGrindstoneClickLocked(session, tr, slot, button, mode)
		tr.mu.Unlock()
		if tookResult && xpAward > 0 {
			dim := world.NormalizeDimension(session.Snapshot().Dimension)
			s.SpawnExperienceOrbsInDimension(dim, float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5, xpAward)
			_ = s.AddPlayerExperience(session, xpAward)
		}
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return s.syncOpenContainer(session)
	case MenuTypeBrewingStand:
		bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ
		s.applyBrewingStandClickLocked(session, tr, bx, by, bz, slot, button, mode)
		tr.mu.Unlock()
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return s.syncBrewingStandViewers(session, bx, by, bz)
	case MenuTypeCartographyTable:
		tr.mu.Unlock()
		if err := s.HandleCartographyContainerClick(session, containerID, slot, button, mode); err != nil {
			return err
		}
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return nil
	case MenuTypeLoom:
		tr.mu.Unlock()
		err := s.HandleLoomClick(session, ContainerClick{
			ContainerID: containerID,
			Slot:        int16(slot),
			Button:      button,
			Mode:        mode,
		})
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return err
	case MenuTypeStonecutter:
		tr.mu.Unlock()
		err := s.HandleStonecutterClick(session, ContainerClick{
			ContainerID: containerID,
			Slot:        int16(slot),
			Button:      button,
			Mode:        mode,
		})
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return err
	case MenuTypeSmithing:
		tr.mu.Unlock()
		err := s.HandleSmithingClick(session, ContainerClick{
			ContainerID: containerID,
			Slot:        int16(slot),
			Button:      button,
			Mode:        mode,
		})
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return err
	case MenuTypeBeacon:
		tr.mu.Unlock()
		err := s.HandleBeaconClick(session, ContainerClick{
			ContainerID: containerID,
			Slot:        int16(slot),
			Button:      button,
			Mode:        mode,
		})
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return err
	case MenuTypeHorse:
		equineID := tr.open.VehicleEntityID
		s.applyEquineContainerClickLocked(session, tr, equineID, slot, button, mode)
		tr.mu.Unlock()
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return s.syncOpenContainer(session)
	case MenuTypeMerchant:
		tr.mu.Unlock()
		err := s.handleMerchantClick(session, containerID, slot, button, mode)
		s.TriggerInventoryChanged(session)
		s.UnlockRecipesForInventory(session)
		return err
	default:
		tr.mu.Unlock()
		return nil
	}
}

func (s *Server) totalVillagerOfferUses(entityID int32) int32 {
	if s == nil || entityID <= 0 {
		return 0
	}
	vs, ok := s.VillagerState(entityID)
	if !ok {
		return 0
	}
	var total int32
	for _, off := range vs.Offers {
		total += off.Uses
	}
	return total
}

// WearableArmorSlotForItem returns the player inventory armor slot index
// (ArmorSlotHead..ArmorSlotFeet = 5..8) where itemID can be worn, or false if
// itemID is not wearable in an armor slot.
func WearableArmorSlotForItem(itemID string) (int, bool) {
	norm := canonicalResourceName(itemID)
	if stats, ok := ArmorItemStats(norm); ok {
		return stats.Slot, true
	}
	switch norm {
	case "minecraft:carved_pumpkin",
		"minecraft:skeleton_skull",
		"minecraft:wither_skeleton_skull",
		"minecraft:player_head",
		"minecraft:zombie_head",
		"minecraft:creeper_head",
		"minecraft:dragon_head",
		"minecraft:piglin_head":
		return ArmorSlotHead, true
	case "minecraft:elytra":
		return ArmorSlotChest, true
	default:
		return -1, false
	}
}

// HasBindingCurseOnSlot reports whether session is in a non-Creative game mode
// and the armor slot (5..8) holds an item enchanted with minecraft:binding_curse.
func HasBindingCurseOnSlot(session *PlayerSession, slot int) bool {
	if session == nil || slot < ArmorSlotHead || slot > ArmorSlotFeet {
		return false
	}
	if session.Snapshot().GameMode == GameModeCreative {
		return false
	}
	if session.InventorySlot(slot).IsEmpty() {
		return false
	}
	return GetSlotItemMeta(session, slot).EnchantmentLevel("minecraft:binding_curse") > 0
}

func applyPickupAllSlice(slots []world.ItemStack, carried *world.ItemStack, minSlot int) {
	if carried == nil || carried.IsEmpty() {
		return
	}
	itemID := carried.ResolvedItemID()
	maxStack := MaxItemStackSize
	if MaxItemDurability(carried.ResolvedID()) > 0 || carried.ResolvedID() == "minecraft:enchanted_book" {
		maxStack = 1
	}
	if carried.Count >= maxStack {
		return
	}
	// Vanilla AbstractContainerMenu.doClick (PICKUP_ALL) performs 2 passes:
	// Pass 0 collects only from partial stacks (st.Count < maxStack);
	// Pass 1 collects from any remaining matching stacks (including full stacks).
	for pass := 0; pass < 2 && carried.Count < maxStack; pass++ {
		for i := minSlot; i < len(slots) && carried.Count < maxStack; i++ {
			st := slots[i]
			if st.IsEmpty() || st.ResolvedItemID() != itemID {
				continue
			}
			if pass == 0 && st.Count >= maxStack {
				continue
			}
			space := maxStack - carried.Count
			take := st.Count
			if take > space {
				take = space
			}
			*carried = world.NewItemStack(itemID, carried.Count+take)
			if st.Count-take <= 0 {
				slots[i] = world.ItemStack{}
			} else {
				slots[i] = world.NewItemStack(itemID, st.Count-take)
			}
		}
	}
}

func getCarriedFireworkStar(session *PlayerSession) (FireworkExplosion, bool) {
	if session == nil {
		return FireworkExplosion{}, false
	}
	st := getFireworkSlotState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.carriedStar == nil {
		return FireworkExplosion{}, false
	}
	return st.carriedStar.Clone(), true
}

func setCarriedFireworkStar(session *PlayerSession, exp *FireworkExplosion) {
	if session == nil {
		return
	}
	st := getFireworkSlotState(session)
	st.mu.Lock()
	if exp == nil {
		st.carriedStar = nil
	} else {
		cp := exp.Clone()
		st.carriedStar = &cp
	}
	st.mu.Unlock()
}

func getCarriedFireworks(session *PlayerSession) (FireworksComponent, bool) {
	if session == nil {
		return FireworksComponent{}, false
	}
	st := getFireworkSlotState(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.carriedFW == nil {
		return FireworksComponent{}, false
	}
	return st.carriedFW.Clone(), true
}

func setCarriedFireworks(session *PlayerSession, fw *FireworksComponent) {
	if session == nil {
		return
	}
	st := getFireworkSlotState(session)
	st.mu.Lock()
	if fw == nil {
		st.carriedFW = nil
	} else {
		cp := fw.Clone()
		st.carriedFW = &cp
	}
	st.mu.Unlock()
}

func (s *Server) applyPlayerInventoryClickDataLocked(session *PlayerSession, tr *playerContainerTracker, slot int, button int8, mode int32) (pendingDrop containerSlotData, mutated bool) {
	if slot < 0 || slot >= world.PlayerInventorySlots {
		return containerSlotData{}, false
	}
	for i := 0; i < 4; i++ {
		if tr.invCraft[i].IsEmpty() {
			tr.invCraft[i] = session.InventorySlot(1 + i)
		}
		if len(tr.invCraftStars[i].Colors) == 0 && len(tr.invCraftStars[i].FadeColors) == 0 {
			if exp, ok := GetSlotFireworkStar(session, 1+i); ok {
				tr.invCraftStars[i] = exp
			}
		}
	}
	if res, _, _, ok := matchCraftingWithFireworks(tr.invCraft[:], 2, 2, tr.invCraftStars[:]); ok {
		tr.invResult = res
	} else {
		tr.invResult = world.ItemStack{}
	}
	slots := s.buildPlayerMenuSlots(session, tr.invCraft, tr.invResult)
	metas := make([]ItemMeta, world.PlayerInventorySlots)
	trims := make([]ArmorTrim, world.PlayerInventorySlots)
	for i := 0; i < world.PlayerInventorySlots; i++ {
		metas[i] = GetSlotItemMeta(session, i)
		if t, ok := GetSlotArmorTrim(session, i); ok {
			trims[i] = t
		}
	}

	if slot == 0 {
		_, matchedRec, _ := MatchCraftingGrid(slots[1:5], 2, 2)
		if crafted := s.clickCraftingOutput(session, slots, 1, 4, 2, 2, 9, 45, tr.invCraftStars[:], func(menuSlot int) int {
			return menuSlot
		}, &tr.carried, mode); !crafted.IsEmpty() {
			mutated = true
			s.RecordItemCrafted(session, crafted.ResolvedID(), crafted.Count)
			s.TriggerRecipeCrafted(session, crafted)
			recName := ""
			if matchedRec != nil {
				recName = matchedRec.Name
			}
			s.UnlockRecipeOnCraft(session, recName, crafted)
		}
	} else {
		isArmorSlot := slot >= ArmorSlotHead && slot <= ArmorSlotFeet
		switch mode {
		case ContainerInputPickup:
			if button == 1 && s.tryApplyBundlePickupClick(session, slot, slots, metas, &tr.carried) {
				mutated = true
				break
			}
			if isArmorSlot {
				if HasBindingCurseOnSlot(session, slot) && !slots[slot].IsEmpty() {
					return containerSlotData{}, false
				}
				if !tr.carried.IsEmpty() {
					if targetSlot, ok := WearableArmorSlotForItem(tr.carried.ResolvedID()); !ok || targetSlot != slot {
						return containerSlotData{}, false
					}
					if !slots[slot].IsEmpty() && tr.carried.Count > 1 {
						return containerSlotData{}, false
					}
				}
			}
			prevSlotEmpty := slots[slot].IsEmpty()
			prevCarriedEmpty := tr.carried.IsEmpty()
			var slotStar *FireworkExplosion
			if exp, ok := GetSlotFireworkStar(session, slot); ok {
				slotStar = &exp
			} else if slot >= 1 && slot <= 4 && (len(tr.invCraftStars[slot-1].Colors) > 0 || len(tr.invCraftStars[slot-1].FadeColors) > 0) {
				cp := tr.invCraftStars[slot-1].Clone()
				slotStar = &cp
			}
			var slotFW *FireworksComponent
			if fw, ok := GetSlotFireworks(session, slot); ok && slots[slot].ResolvedID() == FireworkRocketItemID {
				slotFW = &fw
			}
			var cStar *FireworkExplosion
			if exp, ok := getCarriedFireworkStar(session); ok {
				cStar = &exp
			}
			var cFW *FireworksComponent
			if fw, ok := getCarriedFireworks(session); ok {
				cFW = &fw
			}
			carriedMeta := GetCarriedItemMeta(session)
			carriedTrim, _ := GetCarriedArmorTrim(session)
			slotBundle := GetSlotBundleContents(session, slot)
			carriedBundle := GetCarriedBundleContents(session)
			slotMapID, hasSlotMap := GetSlotMapID(session, slot)
			carriedMapID, hasCarriedMap := GetCarriedMapID(session)
			slotHorn := GetSlotGoatHornInstrument(session, slot)
			carriedHorn := GetCarriedGoatHornInstrument(session)
			slotPotion := GetSlotPotionType(session, slot)
			carriedPotion := getCarriedPotionTypeForStack(session, tr.carried)
			slotWritable, hasSlotWritable := GetSlotWritableBook(session, slot)
			carriedWritable, hasCarriedWritable := GetCarriedWritableBook(session)
			slotWritten, hasSlotWritten := GetSlotWrittenBook(session, slot)
			carriedWritten, hasCarriedWritten := GetCarriedWrittenBook(session)

			if isArmorSlot && slots[slot].IsEmpty() && !tr.carried.IsEmpty() && tr.carried.Count > 1 {
				slots[slot] = world.NewItemStack(tr.carried.ResolvedItemID(), 1)
				metas[slot] = carriedMeta.Clone()
				trims[slot] = carriedTrim
				tr.carried = world.NewItemStack(tr.carried.ResolvedItemID(), tr.carried.Count-1)
			} else {
				slotTrim := trims[slot]
				slots[slot], metas[slot], tr.carried, carriedMeta = applyPickupSlotWithMeta(slots[slot], metas[slot], tr.carried, carriedMeta, button)
				switch {
				case prevSlotEmpty && !slots[slot].IsEmpty():
					trims[slot] = carriedTrim
					SetSlotBundleContents(session, slot, carriedBundle)
					SetSlotGoatHornInstrument(session, slot, carriedHorn)
					SetSlotPotionType(session, slot, carriedPotion)
					if hasCarriedMap {
						SetSlotMapID(session, slot, carriedMapID)
					} else {
						ClearSlotMapID(session, slot)
					}
					if hasCarriedWritable {
						SetSlotWritableBook(session, slot, carriedWritable)
					} else {
						ClearSlotWritableBook(session, slot)
					}
					if hasCarriedWritten {
						SetSlotWrittenBook(session, slot, carriedWritten)
					} else {
						ClearSlotWrittenBook(session, slot)
					}
					if tr.carried.IsEmpty() {
						carriedTrim = ArmorTrim{}
						SetCarriedBundleContents(session, nil)
						SetCarriedGoatHornInstrument(session, "")
						SetCarriedPotionType(session, "")
						SetCarriedMapID(session, 0, false)
						SetCarriedWritableBook(session, WritableBookContent{}, false)
						SetCarriedWrittenBook(session, WrittenBookContent{}, false)
					}
				case prevCarriedEmpty && !tr.carried.IsEmpty():
					carriedTrim = slotTrim
					SetCarriedBundleContents(session, slotBundle)
					SetCarriedGoatHornInstrument(session, slotHorn)
					SetCarriedPotionType(session, slotPotion)
					SetCarriedMapID(session, slotMapID, hasSlotMap)
					SetCarriedWritableBook(session, slotWritable, hasSlotWritable)
					SetCarriedWrittenBook(session, slotWritten, hasSlotWritten)
					if slots[slot].IsEmpty() {
						trims[slot] = ArmorTrim{}
						ClearSlotBundleContents(session, slot)
						ClearSlotGoatHornInstrument(session, slot)
						SetSlotPotionType(session, slot, "")
						ClearSlotMapID(session, slot)
						ClearSlotWritableBook(session, slot)
						ClearSlotWrittenBook(session, slot)
					}
				case !slots[slot].IsEmpty() && !tr.carried.IsEmpty() && slots[slot].ResolvedItemID() != tr.carried.ResolvedItemID():
					trims[slot], carriedTrim = carriedTrim, slotTrim
					SetSlotBundleContents(session, slot, carriedBundle)
					SetCarriedBundleContents(session, slotBundle)
					SetSlotGoatHornInstrument(session, slot, carriedHorn)
					SetCarriedGoatHornInstrument(session, slotHorn)
					SetSlotPotionType(session, slot, carriedPotion)
					SetCarriedPotionType(session, slotPotion)
					if hasCarriedMap {
						SetSlotMapID(session, slot, carriedMapID)
					} else {
						ClearSlotMapID(session, slot)
					}
					SetCarriedMapID(session, slotMapID, hasSlotMap)
					if hasCarriedWritable {
						SetSlotWritableBook(session, slot, carriedWritable)
					} else {
						ClearSlotWritableBook(session, slot)
					}
					SetCarriedWritableBook(session, slotWritable, hasSlotWritable)
					if hasCarriedWritten {
						SetSlotWrittenBook(session, slot, carriedWritten)
					} else {
						ClearSlotWrittenBook(session, slot)
					}
					SetCarriedWrittenBook(session, slotWritten, hasSlotWritten)
				}
				SetCarriedItemMeta(session, carriedMeta)
				SetCarriedArmorTrim(session, carriedTrim)
			}

			var newSlotStar *FireworkExplosion
			var newSlotFW *FireworksComponent
			var newCStar *FireworkExplosion
			var newCFW *FireworksComponent
			switch {
			case prevSlotEmpty && !slots[slot].IsEmpty():
				newSlotStar, newSlotFW = cStar, cFW
				if !tr.carried.IsEmpty() {
					newCStar, newCFW = cStar, cFW
				}
			case prevCarriedEmpty && !tr.carried.IsEmpty():
				newCStar, newCFW = slotStar, slotFW
				if !slots[slot].IsEmpty() {
					newSlotStar, newSlotFW = slotStar, slotFW
				}
			case !slots[slot].IsEmpty() && !tr.carried.IsEmpty():
				if slots[slot].ResolvedItemID() == tr.carried.ResolvedItemID() {
					newSlotStar, newSlotFW = slotStar, slotFW
					newCStar, newCFW = cStar, cFW
				} else {
					newSlotStar, newSlotFW = cStar, cFW
					newCStar, newCFW = slotStar, slotFW
				}
			}
			if newSlotStar != nil && slots[slot].ResolvedID() == FireworkStarItemID {
				SetSlotFireworkStar(session, slot, *newSlotStar)
				if slot >= 1 && slot <= 4 {
					tr.invCraftStars[slot-1] = newSlotStar.Clone()
				}
			} else if slots[slot].IsEmpty() || slots[slot].ResolvedID() != FireworkStarItemID {
				ClearSlotFireworkStar(session, slot)
				if slot >= 1 && slot <= 4 {
					tr.invCraftStars[slot-1] = FireworkExplosion{}
				}
			}
			if newSlotFW != nil && slots[slot].ResolvedID() == FireworkRocketItemID {
				SetSlotFireworks(session, slot, *newSlotFW)
			} else if slots[slot].IsEmpty() || slots[slot].ResolvedID() != FireworkRocketItemID {
				ClearSlotFireworks(session, slot)
			}
			setCarriedFireworkStar(session, newCStar)
			setCarriedFireworks(session, newCFW)

		case ContainerInputQuickMove:
			mutated = true
			if slot >= 1 && slot <= 4 {
				slots[slot], metas[slot] = mergeIntoSlotSliceWithMeta(slots, metas, slots[slot], metas[slot], 36, 45)
				slots[slot], metas[slot] = mergeIntoSlotSliceWithMeta(slots, metas, slots[slot], metas[slot], 9, 36)
			} else if isArmorSlot {
				if HasBindingCurseOnSlot(session, slot) {
					return containerSlotData{}, false
				}
				movedTrim := trims[slot]
				slots[slot], metas[slot] = mergeIntoSlotSliceWithMeta(slots, metas, slots[slot], metas[slot], 9, 36)
				slots[slot], metas[slot] = mergeIntoSlotSliceWithMeta(slots, metas, slots[slot], metas[slot], 36, 45)
				if slots[slot].IsEmpty() {
					trims[slot] = ArmorTrim{}
					if movedTrim.IsValid() {
						for dst := 9; dst < 45; dst++ {
							if !slots[dst].IsEmpty() && !trims[dst].IsValid() {
								trims[dst] = movedTrim
								break
							}
						}
					}
				}
			} else if slot == OffHandContainerSlot {
				slots[slot], metas[slot] = mergeIntoSlotSliceWithMeta(slots, metas, slots[slot], metas[slot], 9, 36)
				slots[slot], metas[slot] = mergeIntoSlotSliceWithMeta(slots, metas, slots[slot], metas[slot], 36, 45)
			} else if slot >= 9 && slot < 45 && !slots[slot].IsEmpty() {
				if targetArmor, ok := WearableArmorSlotForItem(slots[slot].ResolvedID()); ok && slots[targetArmor].IsEmpty() {
					slots[targetArmor] = world.NewItemStack(slots[slot].ResolvedItemID(), 1)
					metas[targetArmor] = metas[slot].Clone()
					trims[targetArmor] = trims[slot]
					if slots[slot].Count <= 1 {
						slots[slot] = world.ItemStack{}
						metas[slot] = ItemMeta{}
						trims[slot] = ArmorTrim{}
					} else {
						slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), slots[slot].Count-1)
					}
				} else if canonicalResourceName(slots[slot].ResolvedID()) == "minecraft:shield" && slots[OffHandContainerSlot].IsEmpty() {
					slots[OffHandContainerSlot] = world.NewItemStack(slots[slot].ResolvedItemID(), 1)
					metas[OffHandContainerSlot] = metas[slot].Clone()
					if slots[slot].Count <= 1 {
						slots[slot] = world.ItemStack{}
						metas[slot] = ItemMeta{}
					} else {
						slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), slots[slot].Count-1)
					}
				} else if slot >= 9 && slot < 36 {
					slots[slot], metas[slot] = mergeIntoSlotSliceWithMeta(slots, metas, slots[slot], metas[slot], 36, 45)
				} else if slot >= 36 && slot < 45 {
					slots[slot], metas[slot] = mergeIntoSlotSliceWithMeta(slots, metas, slots[slot], metas[slot], 9, 36)
				}
			}
		case ContainerInputSwap:
			targetIdx := -1
			if button >= 0 && button < 9 {
				targetIdx = 36 + int(button)
			} else if button == 40 {
				targetIdx = OffHandContainerSlot
			}
			if targetIdx >= 0 && targetIdx < world.PlayerInventorySlots {
				if isArmorSlot {
					if HasBindingCurseOnSlot(session, slot) {
						return containerSlotData{}, false
					}
					if !slots[targetIdx].IsEmpty() {
						if ws, ok := WearableArmorSlotForItem(slots[targetIdx].ResolvedID()); !ok || ws != slot || slots[targetIdx].Count > 1 {
							return containerSlotData{}, false
						}
					}
				}
				slots[slot], slots[targetIdx] = slots[targetIdx], slots[slot]
				metas[slot], metas[targetIdx] = metas[targetIdx], metas[slot]
				trims[slot], trims[targetIdx] = trims[targetIdx], trims[slot]
				swapPlayerSlotExtendedComponents(session, slot, targetIdx)
				mutated = true
			}
		case ContainerInputClone:
			if session.Snapshot().GameMode == GameModeCreative && tr.carried.IsEmpty() && !slots[slot].IsEmpty() {
				maxStack := MaxItemStackSize
				if IsBundleItem(slots[slot].ResolvedID()) || MaxItemDurability(slots[slot].ResolvedID()) > 0 {
					maxStack = 1
				}
				tr.carried = world.NewItemStack(slots[slot].ResolvedItemID(), maxStack)
				SetCarriedItemMeta(session, metas[slot].Clone())
				SetCarriedArmorTrim(session, trims[slot])
				SetCarriedPotionType(session, GetSlotPotionType(session, slot))
				if mapID, ok := GetSlotMapID(session, slot); ok {
					SetCarriedMapID(session, mapID, true)
				}
				if wb, ok := GetSlotWritableBook(session, slot); ok {
					SetCarriedWritableBook(session, wb, true)
				}
				if wrb, ok := GetSlotWrittenBook(session, slot); ok {
					SetCarriedWrittenBook(session, wrb, true)
				}
				SetCarriedGoatHornInstrument(session, GetSlotGoatHornInstrument(session, slot))
				SetCarriedBundleContents(session, GetSlotBundleContents(session, slot))
			}
		case ContainerInputThrow:
			if isArmorSlot && HasBindingCurseOnSlot(session, slot) {
				return containerSlotData{}, false
			}
			if tr.carried.IsEmpty() && !slots[slot].IsEmpty() {
				dropCount := int32(1)
				if button == 1 {
					dropCount = slots[slot].Count
				}
				fullSlot := getPlayerSlotData(session, slot)
				fullSlot.Stack = slots[slot]
				fullSlot.Meta = metas[slot].Clone()
				fullSlot.Trim = trims[slot]
				pendingDrop = fullSlot.WithCount(dropCount)
				rem := slots[slot].Count - dropCount
				if rem <= 0 {
					slots[slot] = world.ItemStack{}
					metas[slot] = ItemMeta{}
					trims[slot] = ArmorTrim{}
					setPlayerSlotData(session, slot, containerSlotData{})
				} else {
					slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), rem)
				}
				mutated = true
			}
		case ContainerInputPickupAll:
			if !tr.carried.IsEmpty() {
				carriedData := getCarriedSlotDataLocked(session, tr)
				maxStack := carriedData.MaxStackSize()
				for pass := 0; pass < 2 && tr.carried.Count < maxStack; pass++ {
					for i := 1; i < world.PlayerInventorySlots && tr.carried.Count < maxStack; i++ {
						if i >= ArmorSlotHead && i <= ArmorSlotFeet && HasBindingCurseOnSlot(session, i) {
							continue
						}
						st := slots[i]
						if st.IsEmpty() {
							continue
						}
						sd := getPlayerSlotData(session, i)
						sd.Stack = st
						sd.Meta = metas[i]
						sd.Trim = trims[i]
						if !sd.SameItemSameComponents(carriedData) {
							continue
						}
						if pass == 0 && st.Count >= maxStack {
							continue
						}
						space := maxStack - tr.carried.Count
						take := st.Count
						if take > space {
							take = space
						}
						tr.carried = world.NewItemStack(carriedData.Stack.ResolvedItemID(), tr.carried.Count+take)
						carriedData = carriedData.WithCount(tr.carried.Count)
						if st.Count-take <= 0 {
							slots[i] = world.ItemStack{}
							metas[i] = ItemMeta{}
							trims[i] = ArmorTrim{}
							setPlayerSlotData(session, i, containerSlotData{})
						} else {
							slots[i] = world.NewItemStack(st.ResolvedItemID(), st.Count-take)
						}
					}
				}
				mutated = true
			}
		}
	}
	if mode == ContainerInputPickup || mode == ContainerInputClone {
		mutated = true
	}

	for i := 0; i < 4; i++ {
		tr.invCraft[i] = slots[1+i]
		if tr.invCraft[i].IsEmpty() {
			tr.invCraftStars[i] = FireworkExplosion{}
			ClearSlotFireworkStar(session, 1+i)
		} else if len(tr.invCraftStars[i].Colors) == 0 && len(tr.invCraftStars[i].FadeColors) == 0 {
			if exp, ok := GetSlotFireworkStar(session, 1+i); ok {
				tr.invCraftStars[i] = exp
			}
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
	slots[0] = tr.invResult
	for i := 0; i < world.PlayerInventorySlots; i++ {
		session.SetInventorySlot(i, slots[i])
		if slots[i].IsEmpty() {
			SetSlotItemMeta(session, i, ItemMeta{})
			ClearSlotArmorTrim(session, i)
		} else {
			SetSlotItemMeta(session, i, metas[i])
			if trims[i].IsValid() {
				SetSlotArmorTrim(session, i, trims[i])
			} else {
				ClearSlotArmorTrim(session, i)
			}
		}
	}
	return pendingDrop, mutated
}

func (s *Server) applyPlayerInventoryClickLocked(session *PlayerSession, tr *playerContainerTracker, slot int, button int8, mode int32) {
	pendingDrop, _ := s.applyPlayerInventoryClickDataLocked(session, tr, slot, button, mode)
	if !pendingDrop.IsEmpty() {
		_, _ = s.SpawnPlayerDroppedItem(session, pendingDrop)
		s.RecordItemDropped(session, pendingDrop.Stack.ResolvedID(), pendingDrop.Stack.Count)
	}
}

func applyPickupSlot(slotStack, carried world.ItemStack, button int8) (newSlot, newCarried world.ItemStack) {
	if button == 1 {
		// Right-click
		if carried.IsEmpty() {
			if slotStack.IsEmpty() {
				return slotStack, carried
			}
			take := (slotStack.Count + 1) / 2
			leave := slotStack.Count - take
			newCarried = world.NewItemStack(slotStack.ResolvedItemID(), take)
			if leave <= 0 {
				newSlot = world.ItemStack{}
			} else {
				newSlot = world.NewItemStack(slotStack.ResolvedItemID(), leave)
			}
			return newSlot, newCarried
		}
		if slotStack.IsEmpty() {
			newSlot = world.NewItemStack(carried.ResolvedItemID(), 1)
			if carried.Count <= 1 {
				newCarried = world.ItemStack{}
			} else {
				newCarried = world.NewItemStack(carried.ResolvedItemID(), carried.Count-1)
			}
			return newSlot, newCarried
		}
		if slotStack.ResolvedItemID() == carried.ResolvedItemID() {
			if slotStack.Count < MaxItemStackSize {
				newSlot = world.NewItemStack(slotStack.ResolvedItemID(), slotStack.Count+1)
				if carried.Count <= 1 {
					newCarried = world.ItemStack{}
				} else {
					newCarried = world.NewItemStack(carried.ResolvedItemID(), carried.Count-1)
				}
				return newSlot, newCarried
			}
			return slotStack, carried
		}
		return carried, slotStack
	}

	// Left-click (button == 0)
	if carried.IsEmpty() {
		return world.ItemStack{}, slotStack
	}
	if slotStack.IsEmpty() {
		return carried, world.ItemStack{}
	}
	if slotStack.ResolvedItemID() == carried.ResolvedItemID() {
		space := MaxItemStackSize - slotStack.Count
		if space <= 0 {
			return slotStack, carried
		}
		move := carried.Count
		if move > space {
			move = space
		}
		newSlot = world.NewItemStack(slotStack.ResolvedItemID(), slotStack.Count+move)
		rem := carried.Count - move
		if rem <= 0 {
			newCarried = world.ItemStack{}
		} else {
			newCarried = world.NewItemStack(carried.ResolvedItemID(), rem)
		}
		return newSlot, newCarried
	}
	return carried, slotStack
}

func mergeIntoSlotSlice(slots []world.ItemStack, stack world.ItemStack, start, end int) world.ItemStack {
	if stack.IsEmpty() || start >= end {
		return stack
	}
	itemID := stack.ResolvedItemID()
	remaining := stack.Count

	for i := start; i < end && remaining > 0; i++ {
		cur := slots[i]
		if cur.IsEmpty() || cur.ResolvedItemID() != itemID || cur.Count >= MaxItemStackSize {
			continue
		}
		space := MaxItemStackSize - cur.Count
		take := remaining
		if take > space {
			take = space
		}
		slots[i] = world.NewItemStack(itemID, cur.Count+take)
		remaining -= take
	}
	for i := start; i < end && remaining > 0; i++ {
		if !slots[i].IsEmpty() {
			continue
		}
		take := remaining
		if take > MaxItemStackSize {
			take = MaxItemStackSize
		}
		slots[i] = world.NewItemStack(itemID, take)
		remaining -= take
	}
	if remaining <= 0 {
		return world.ItemStack{}
	}
	return world.NewItemStack(itemID, remaining)
}

func canFitInSlice(slots []world.ItemStack, stack world.ItemStack, start, end int) bool {
	if stack.IsEmpty() {
		return true
	}
	itemID := stack.ResolvedItemID()
	needed := stack.Count
	for i := start; i < end && needed > 0; i++ {
		cur := slots[i]
		if cur.IsEmpty() {
			needed -= MaxItemStackSize
		} else if cur.ResolvedItemID() == itemID && cur.Count < MaxItemStackSize {
			needed -= MaxItemStackSize - cur.Count
		}
	}
	return needed <= 0
}

func moveSlotDataSlice(slots []containerSlotData, d containerSlotData, start, end int, reverse bool, slotMax func(slot int, item containerSlotData) int32) (containerSlotData, bool) {
	if d.IsEmpty() || start >= end {
		return d, false
	}
	if start < 0 {
		start = 0
	}
	if end > len(slots) {
		end = len(slots)
	}
	if start >= end {
		return d, false
	}
	remaining := d.Stack.Count
	moved := false
	limitFor := func(i int) int32 {
		lim := d.MaxStackSize()
		if slotMax != nil {
			if sm := slotMax(i, d); sm < lim {
				lim = sm
			}
		}
		return lim
	}
	stepMerge := func(i int) bool {
		if remaining <= 0 {
			return false
		}
		cur := slots[i]
		lim := limitFor(i)
		if cur.IsEmpty() || lim <= 1 || cur.Stack.Count >= lim || !cur.SameItemSameComponents(d) {
			return true
		}
		space := lim - cur.Stack.Count
		take := remaining
		if take > space {
			take = space
		}
		if take > 0 {
			slots[i] = cur.WithCount(cur.Stack.Count + take)
			remaining -= take
			moved = true
		}
		return remaining > 0
	}
	if d.MaxStackSize() > 1 {
		if reverse {
			for i := end - 1; i >= start; i-- {
				if !stepMerge(i) {
					break
				}
			}
		} else {
			for i := start; i < end; i++ {
				if !stepMerge(i) {
					break
				}
			}
		}
	}
	stepEmpty := func(i int) bool {
		if remaining <= 0 {
			return false
		}
		if !slots[i].IsEmpty() {
			return true
		}
		lim := limitFor(i)
		if lim <= 0 {
			return true
		}
		take := remaining
		if take > lim {
			take = lim
		}
		if take > 0 {
			slots[i] = d.WithCount(take)
			remaining -= take
			moved = true
		}
		return remaining > 0
	}
	if remaining > 0 {
		if reverse {
			for i := end - 1; i >= start; i-- {
				if !stepEmpty(i) {
					break
				}
			}
		} else {
			for i := start; i < end; i++ {
				if !stepEmpty(i) {
					break
				}
			}
		}
	}
	return d.WithCount(remaining), moved
}

func canFitSlotDataInSlice(slots []containerSlotData, d containerSlotData, start, end int) bool {
	if d.IsEmpty() {
		return true
	}
	needed := d.Stack.Count
	lim := d.MaxStackSize()
	for i := start; i < end && needed > 0; i++ {
		cur := slots[i]
		if cur.IsEmpty() {
			needed -= lim
		} else if cur.SameItemSameComponents(d) && cur.Stack.Count < lim {
			needed -= lim - cur.Stack.Count
		}
	}
	return needed <= 0
}

func applyPickupSlotData(slotData, carried containerSlotData, button int8, slotLimit int32) (newSlot, newCarried containerSlotData) {
	if slotLimit <= 0 {
		slotLimit = MaxItemStackSize
	}
	maxFor := func(d containerSlotData) int32 {
		m := d.MaxStackSize()
		if slotLimit < m {
			m = slotLimit
		}
		if m < 1 {
			m = 1
		}
		return m
	}
	if button == 1 {
		if carried.IsEmpty() {
			if slotData.IsEmpty() {
				return slotData, carried
			}
			take := (slotData.Stack.Count + 1) / 2
			leave := slotData.Stack.Count - take
			return slotData.WithCount(leave), slotData.WithCount(take)
		}
		if slotData.IsEmpty() {
			return carried.WithCount(1), carried.WithCount(carried.Stack.Count - 1)
		}
		if slotData.SameItemSameComponents(carried) {
			maxStack := maxFor(slotData)
			if slotData.Stack.Count < maxStack {
				return slotData.WithCount(slotData.Stack.Count + 1), carried.WithCount(carried.Stack.Count - 1)
			}
			return slotData, carried
		}
		if carried.Stack.Count > slotLimit {
			return slotData, carried
		}
		return carried, slotData
	}

	if carried.IsEmpty() {
		return containerSlotData{}, slotData
	}
	if slotData.IsEmpty() {
		if carried.Stack.Count > slotLimit {
			return carried.WithCount(slotLimit), carried.WithCount(carried.Stack.Count - slotLimit)
		}
		return carried, containerSlotData{}
	}
	if slotData.SameItemSameComponents(carried) {
		maxStack := maxFor(slotData)
		space := maxStack - slotData.Stack.Count
		if space <= 0 {
			return slotData, carried
		}
		move := carried.Stack.Count
		if move > space {
			move = space
		}
		return slotData.WithCount(slotData.Stack.Count + move), carried.WithCount(carried.Stack.Count - move)
	}
	if carried.Stack.Count > slotLimit {
		return slotData, carried
	}
	return carried, slotData
}

func applyPickupAllSlotData(slots []containerSlotData, carried *containerSlotData, minSlot int, skipSlot func(i int) bool) {
	if carried == nil || carried.IsEmpty() {
		return
	}
	maxStack := carried.MaxStackSize()
	if carried.Stack.Count >= maxStack {
		return
	}
	for pass := 0; pass < 2 && carried.Stack.Count < maxStack; pass++ {
		for i := minSlot; i < len(slots) && carried.Stack.Count < maxStack; i++ {
			if skipSlot != nil && skipSlot(i) {
				continue
			}
			st := slots[i]
			if st.IsEmpty() || !st.SameItemSameComponents(*carried) {
				continue
			}
			if pass == 0 && st.Stack.Count >= maxStack {
				continue
			}
			space := maxStack - carried.Stack.Count
			take := st.Stack.Count
			if take > space {
				take = space
			}
			*carried = carried.WithCount(carried.Stack.Count + take)
			slots[i] = st.WithCount(st.Stack.Count - take)
		}
	}
}
