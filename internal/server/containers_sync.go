// Container menu slot snapshot builders, remote inventory state tracking,
// active/open container synchronization, multi-viewer broadcasts, and map-slot sync.

package server

import (
	"regionio/internal/protocol"
	"regionio/internal/world"
)

func (s *Server) buildChestMenuSlotDataInDim(session *PlayerSession, dim string, x, y, z int) []containerSlotData {
	slots := make([]containerSlotData, ChestMenuSlotCount)
	for i := 0; i < ChestSlotCount; i++ {
		slots[i] = s.getStorageSlotData(dim, x, y, z, i)
	}
	for i := 0; i < 27; i++ {
		slots[27+i] = getPlayerSlotData(session, 9+i)
	}
	for i := 0; i < 9; i++ {
		slots[54+i] = getPlayerSlotData(session, 36+i)
	}
	return slots
}

func (s *Server) buildDoubleChestMenuSlotDataInDim(session *PlayerSession, dim string, x1, y1, z1, x2, y2, z2 int) []containerSlotData {
	slots := make([]containerSlotData, DoubleChestMenuSlotCount)
	for i := 0; i < ChestSlotCount; i++ {
		slots[i] = s.getStorageSlotData(dim, x1, y1, z1, i)
		slots[ChestSlotCount+i] = s.getStorageSlotData(dim, x2, y2, z2, i)
	}
	for i := 0; i < 27; i++ {
		slots[54+i] = getPlayerSlotData(session, 9+i)
	}
	for i := 0; i < 9; i++ {
		slots[81+i] = getPlayerSlotData(session, 36+i)
	}
	return slots
}

func (s *Server) buildEnderChestMenuSlotData(session *PlayerSession, tr *playerContainerTracker) []containerSlotData {
	slots := make([]containerSlotData, ChestMenuSlotCount)
	for i := 0; i < ChestSlotCount; i++ {
		if !tr.enderChest[i].IsEmpty() {
			slots[i] = containerSlotData{Stack: tr.enderChest[i]}
		}
	}
	for i := 0; i < 27; i++ {
		slots[27+i] = getPlayerSlotData(session, 9+i)
	}
	for i := 0; i < 9; i++ {
		slots[54+i] = getPlayerSlotData(session, 36+i)
	}
	return slots
}

func (s *Server) buildCraftingMenuSlotData(session *PlayerSession, open *OpenContainerState) []containerSlotData {
	slots := make([]containerSlotData, CraftingMenuSlotCount)
	if !open.Result.IsEmpty() {
		d := containerSlotData{Stack: open.Result}
		if IsPotionOrTippedArrowItem(open.Result) {
			d.Potion = open.CraftingPotions[4]
		}
		if exp, ok := GetSlotFireworkStar(session, 0); ok && open.Result.ResolvedID() == FireworkStarItemID {
			d.Star = &exp
		}
		if fw, ok := GetSlotFireworks(session, 0); ok && open.Result.ResolvedID() == FireworkRocketItemID {
			d.Fireworks = &fw
		}
		slots[0] = d
	}
	for i := 0; i < CraftingGridSlotCount; i++ {
		if !open.Crafting[i].IsEmpty() {
			var d containerSlotData
			if !open.CraftingSlots[i].IsEmpty() && open.CraftingSlots[i].Stack.ResolvedItemID() == open.Crafting[i].ResolvedItemID() {
				d = open.CraftingSlots[i].WithCount(open.Crafting[i].Count)
			} else {
				d = containerSlotData{Stack: open.Crafting[i], Potion: open.CraftingPotions[i]}
				if len(open.CraftingStars[i].Colors) > 0 || len(open.CraftingStars[i].FadeColors) > 0 {
					stCopy := open.CraftingStars[i].Clone()
					d.Star = &stCopy
				}
			}
			slots[1+i] = d
		}
	}
	for i := 0; i < 27; i++ {
		slots[10+i] = getPlayerSlotData(session, 9+i)
	}
	for i := 0; i < 9; i++ {
		slots[37+i] = getPlayerSlotData(session, 36+i)
	}
	return slots
}

func (s *Server) buildPlayerMenuSlotData(session *PlayerSession, tr *playerContainerTracker) []containerSlotData {
	slots := make([]containerSlotData, world.PlayerInventorySlots)
	for i := 0; i < world.PlayerInventorySlots; i++ {
		slots[i] = getPlayerSlotData(session, i)
	}
	if !tr.invResult.IsEmpty() {
		d := containerSlotData{Stack: tr.invResult}
		if exp, ok := GetSlotFireworkStar(session, 0); ok && tr.invResult.ResolvedID() == FireworkStarItemID {
			d.Star = &exp
		}
		if fw, ok := GetSlotFireworks(session, 0); ok && tr.invResult.ResolvedID() == FireworkRocketItemID {
			d.Fireworks = &fw
		}
		slots[0] = d
	}
	for i := 0; i < 4; i++ {
		if !tr.invCraft[i].IsEmpty() && slots[1+i].IsEmpty() {
			slots[1+i] = containerSlotData{Stack: tr.invCraft[i]}
			if len(tr.invCraftStars[i].Colors) > 0 || len(tr.invCraftStars[i].FadeColors) > 0 {
				stCopy := tr.invCraftStars[i].Clone()
				slots[1+i].Star = &stCopy
			}
		}
	}
	return slots
}

func (s *Server) buildActiveMenuSlotDataLocked(session *PlayerSession, tr *playerContainerTracker) (cid int32, slots []containerSlotData, carried containerSlotData, supported bool) {
	if session == nil || tr == nil {
		return 0, nil, containerSlotData{}, false
	}
	carried = getCarriedSlotDataLocked(session, tr)
	if tr.open == nil {
		return 0, s.buildPlayerMenuSlotData(session, tr), carried, true
	}
	open := tr.open
	switch open.MenuType {
	case MenuTypeGeneric9x3, MenuTypeShulkerBox:
		if open.VehicleEntityID != 0 {
			raw := s.buildVehicleChestMenuSlots(session, open.VehicleEntityID)
			slots = make([]containerSlotData, len(raw))
			for i, st := range raw {
				slots[i] = containerSlotData{Stack: st}
			}
			return open.ContainerID, slots, carried, true
		}
		if open.IsEnderChest {
			return open.ContainerID, s.buildEnderChestMenuSlotData(session, tr), carried, true
		}
		dim := open.Dimension
		if dim == "" {
			dim = session.Dimension()
		}
		return open.ContainerID, s.buildChestMenuSlotDataInDim(session, dim, open.BlockX, open.BlockY, open.BlockZ), carried, true
	case MenuTypeGeneric9x6:
		dim := open.Dimension
		if dim == "" {
			dim = session.Dimension()
		}
		return open.ContainerID, s.buildDoubleChestMenuSlotDataInDim(session, dim, open.BlockX, open.BlockY, open.BlockZ, open.PartnerX, open.PartnerY, open.PartnerZ), carried, true
	case MenuTypeCrafting:
		return open.ContainerID, s.buildCraftingMenuSlotData(session, open), carried, true
	default:
		return open.ContainerID, nil, carried, false
	}
}

func setTrackerRemoteSnapshot(tr *playerContainerTracker, cid int32, slots []containerSlotData, carried containerSlotData) {
	if tr == nil {
		return
	}
	tr.remoteContainerID = cid
	if cap(tr.remoteSlots) < len(slots) {
		tr.remoteSlots = make([]HashedStack, len(slots))
	} else {
		tr.remoteSlots = tr.remoteSlots[:len(slots)]
	}
	for i, d := range slots {
		tr.remoteSlots[i] = d.ToHashedStack()
	}
	tr.remoteCarried = carried.ToHashedStack()
	tr.hasRemoteCarried = true
}

// InitPlayerInventoryRemoteState initializes remoteSlots/remoteCarried for container 0 after initial login content sync.
func (s *Server) InitPlayerInventoryRemoteState(session *PlayerSession) {
	if s == nil || session == nil {
		return
	}
	tr := getContainerTracker(session)
	tr.syncMu.Lock()
	defer tr.syncMu.Unlock()
	tr.mu.Lock()
	if tr.open == nil {
		slots := s.buildPlayerMenuSlotData(session, tr)
		carried := getCarriedSlotDataLocked(session, tr)
		setTrackerRemoteSnapshot(tr, 0, slots, carried)
	}
	tr.mu.Unlock()
}

func syncRemotePlayerInventorySlot(_ *Server, session *PlayerSession, slot int) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	tr := getContainerTracker(session)
	tr.syncMu.Lock()
	defer tr.syncMu.Unlock()
	tr.mu.Lock()
	if tr.open == nil && tr.remoteContainerID == 0 && slot < len(tr.remoteSlots) {
		tr.remoteSlots[slot] = getPlayerSlotData(session, slot).ToHashedStack()
	}
	tr.mu.Unlock()
}

// WritePlayerInventorySlot encodes player inventory slot including all 26.1.2 item components.
func (s *Server) WritePlayerInventorySlot(w *protocol.Writer, session *PlayerSession, slot int) {
	if s == nil || session == nil {
		w.VarInt(0)
		return
	}
	getPlayerSlotData(session, slot).WriteProtocolSlot(w, serverEnchantIndex)
}

func (s *Server) buildChestMenuSlots(session *PlayerSession, x, y, z int) []world.ItemStack {
	dim := world.DimensionOverworld
	if session != nil && session.Dimension() != "" {
		dim = session.Dimension()
	}
	return s.buildChestMenuSlotsInDim(session, dim, x, y, z)
}

func (s *Server) buildChestMenuSlotsInDim(session *PlayerSession, dim string, x, y, z int) []world.ItemStack {
	chest := s.ChestSlotsInDim(dim, x, y, z)
	inv := session.Inventory()
	slots := make([]world.ItemStack, ChestMenuSlotCount)
	copy(slots[0:27], chest[:])
	copy(slots[27:54], inv[9:36])
	copy(slots[54:63], inv[36:45])
	return slots
}

func (s *Server) buildDoubleChestMenuSlots(session *PlayerSession, x1, y1, z1, x2, y2, z2 int) []world.ItemStack {
	dim := world.DimensionOverworld
	if session != nil && session.Dimension() != "" {
		dim = session.Dimension()
	}
	return s.buildDoubleChestMenuSlotsInDim(session, dim, x1, y1, z1, x2, y2, z2)
}

func (s *Server) buildDoubleChestMenuSlotsInDim(session *PlayerSession, dim string, x1, y1, z1, x2, y2, z2 int) []world.ItemStack {
	first := s.ChestSlotsInDim(dim, x1, y1, z1)
	second := s.ChestSlotsInDim(dim, x2, y2, z2)
	inv := session.Inventory()
	slots := make([]world.ItemStack, DoubleChestMenuSlotCount)
	copy(slots[0:27], first[:])
	copy(slots[27:54], second[:])
	copy(slots[54:81], inv[9:36])
	copy(slots[81:90], inv[36:45])
	return slots
}

func (s *Server) buildEnderChestMenuSlots(session *PlayerSession) []world.ItemStack {
	ec := session.EnderChestSlots()
	inv := session.Inventory()
	slots := make([]world.ItemStack, ChestMenuSlotCount)
	copy(slots[0:27], ec[:])
	copy(slots[27:54], inv[9:36])
	copy(slots[54:63], inv[36:45])
	return slots
}

func (s *Server) buildCraftingMenuSlots(session *PlayerSession, grid [CraftingGridSlotCount]world.ItemStack, result world.ItemStack) []world.ItemStack {
	inv := session.Inventory()
	slots := make([]world.ItemStack, CraftingMenuSlotCount)
	slots[0] = result
	copy(slots[1:10], grid[:])
	copy(slots[10:37], inv[9:36])
	copy(slots[37:46], inv[36:45])
	return slots
}

func (s *Server) buildPlayerMenuSlots(session *PlayerSession, grid [4]world.ItemStack, result world.ItemStack) []world.ItemStack {
	inv := session.Inventory()
	slots := make([]world.ItemStack, world.PlayerInventorySlots)
	copy(slots, inv[:])
	slots[0] = result
	for i := 0; i < 4; i++ {
		slots[1+i] = grid[i]
	}
	return slots
}

func (s *Server) syncActiveContainerLocked(session *PlayerSession, tr *playerContainerTracker) error {
	if s == nil || session == nil || tr == nil {
		return nil
	}
	tr.mu.Lock()
	cid, slots, carried, supported := s.buildActiveMenuSlotDataLocked(session, tr)
	var openMenuType int32
	var isEnderChest bool
	var vehID int32
	if tr.open != nil {
		openMenuType = tr.open.MenuType
		isEnderChest = tr.open.IsEnderChest
		vehID = tr.open.VehicleEntityID
	}
	tr.mu.Unlock()
	if !supported {
		return nil
	}
	setTrackerRemoteSnapshot(tr, cid, slots, carried)
	if session.send == nil {
		return nil
	}
	stateID := session.NextContainerStateID()
	if err := session.send(protocol.PlayContainerSetContent, encodeContainerContentFromSlotData(cid, stateID, slots, carried)); err != nil {
		return err
	}
	if openMenuType == MenuTypeGeneric9x3 && vehID == 0 && !isEnderChest {
		for i := 0; i < ChestSlotCount && i < len(slots); i++ {
			if slots[i].HasMap && slots[i].Stack.ResolvedID() == FilledMapItemID {
				if data, exists := s.GetMapData(slots[i].MapID); exists && data != nil {
					s.refreshMapDecorations(data)
					_ = session.send(PlayMapItemDataCB, EncodeMapItemDataPacket(slots[i].MapID, data.Scale, data.Locked, data.DecorationList(), data.FullMapColorPatch()))
				}
			}
		}
	}
	return nil
}

func (s *Server) syncOpenContainer(session *PlayerSession) error {
	if session == nil || session.send == nil {
		return nil
	}
	tr := getContainerTracker(session)
	tr.syncMu.Lock()
	tr.mu.Lock()
	if tr.open == nil {
		tr.mu.Unlock()
		err := s.syncPlayerInventoryContainerLocked(session, tr)
		tr.syncMu.Unlock()
		return err
	}
	_, _, _, supported := s.buildActiveMenuSlotDataLocked(session, tr)
	if supported {
		tr.mu.Unlock()
		err := s.syncActiveContainerLocked(session, tr)
		tr.syncMu.Unlock()
		return err
	}
	carried := tr.carried
	cp := *tr.open
	openCopy := &cp
	tr.mu.Unlock()
	tr.syncMu.Unlock()
	var slots []world.ItemStack
	var slotMetas []ItemMeta
	var slotTrims []ArmorTrim
	hasMetaAndTrim := false
	isFurnace := false
	isEnchant := false
	isAnvil := false
	isBrewingStand := false
	isLoom := false
	isCrafter := false
	switch openCopy.MenuType {
	case MenuTypeGeneric9x3, MenuTypeShulkerBox:
		if openCopy.VehicleEntityID != 0 {
			slots = s.buildVehicleChestMenuSlots(session, openCopy.VehicleEntityID)
		} else if openCopy.IsEnderChest {
			slots = s.buildEnderChestMenuSlots(session)
		} else {
			slots = s.buildChestMenuSlotsInDim(session, openCopy.Dimension, openCopy.BlockX, openCopy.BlockY, openCopy.BlockZ)
		}
	case MenuTypeGeneric9x6:
		slots = s.buildDoubleChestMenuSlotsInDim(
			session,
			openCopy.Dimension,
			openCopy.BlockX, openCopy.BlockY, openCopy.BlockZ,
			openCopy.PartnerX, openCopy.PartnerY, openCopy.PartnerZ,
		)
	case MenuTypeHopper:
		if openCopy.VehicleEntityID != 0 {
			slots = s.buildVehicleHopperMenuSlots(session, openCopy.VehicleEntityID)
		} else {
			slots = s.BuildHopperWindowSlots(session, openCopy.BlockX, openCopy.BlockY, openCopy.BlockZ)
		}
	case CrafterMenuType:
		slots = s.BuildCrafterMenuSlots(session, session.Dimension(), openCopy.BlockX, openCopy.BlockY, openCopy.BlockZ)
		isCrafter = true
	case MenuTypeHorse:
		slots = s.BuildEquineMenuSlots(session, openCopy.VehicleEntityID)
	case MenuTypeGeneric3x3:
		slots = s.BuildDispenserMenuSlots(session, openCopy.BlockX, openCopy.BlockY, openCopy.BlockZ)
	case MenuTypeCrafting:
		slots = s.buildCraftingMenuSlots(session, openCopy.Crafting, openCopy.Result)
	case MenuTypeFurnace, MenuTypeBlastFurnace, MenuTypeSmoker:
		slots = s.buildFurnaceMenuSlotsInDim(session, openCopy.Dimension, openCopy.BlockX, openCopy.BlockY, openCopy.BlockZ)
		isFurnace = true
	case MenuTypeEnchantment:
		slots = s.buildEnchantingMenuSlots(session, openCopy.EnchantSlots)
		slotMetas = buildEnchantingMenuMetas(session)
		slotTrims = buildEnchantingMenuTrims(session)
		hasMetaAndTrim = true
		isEnchant = true
	case MenuTypeAnvil:
		slots = s.buildCombinerMenuSlots(session, openCopy.CombinerInputs, openCopy.Result)
		slotMetas = buildCombinerMenuMetas(session)
		slotTrims = buildCombinerMenuTrims(session)
		hasMetaAndTrim = true
		isAnvil = true
	case MenuTypeGrindstone:
		slots = s.buildCombinerMenuSlots(session, openCopy.CombinerInputs, openCopy.Result)
		slotMetas = buildCombinerMenuMetas(session)
		slotTrims = buildCombinerMenuTrims(session)
		hasMetaAndTrim = true
	case MenuTypeBrewingStand:
		return s.syncOpenBrewingStand(session)
	case MenuTypeLoom:
		slots = s.buildLoomMenuSlots(
			session,
			openCopy.Crafting[LoomSlotBanner],
			openCopy.Crafting[LoomSlotDye],
			openCopy.Crafting[LoomSlotPattern],
			openCopy.Result,
		)
		isLoom = true
	case MenuTypeCartographyTable:
		return s.syncCartographyContainer(session)
	case MenuTypeStonecutter:
		return s.syncStonecutterContainer(session)
	case MenuTypeSmithing:
		return s.syncSmithingContainer(session)
	case MenuTypeBeacon:
		return s.syncOpenBeacon(session)
	case MenuTypeMerchant:
		slots = s.buildMerchantMenuSlots(
			session,
			openCopy.Crafting[MerchantSlotPayment1],
			openCopy.Crafting[MerchantSlotPayment2],
			openCopy.Result,
		)
		slotMetas, slotTrims = buildMerchantMenuMetasAndTrims(session, openCopy)
		hasMetaAndTrim = true
	default:
		return nil
	}
	stateID := session.NextContainerStateID()
	var contentPkt []byte
	if hasMetaAndTrim {
		carriedTrim, _ := GetCarriedArmorTrim(session)
		contentPkt = EncodeContainerContentWithMetaAndTrim(
			openCopy.ContainerID,
			stateID,
			slots,
			slotMetas,
			slotTrims,
			carried,
			GetCarriedItemMeta(session),
			carriedTrim,
		)
	} else {
		contentPkt = EncodeContainerContent(openCopy.ContainerID, stateID, slots, carried)
	}
	if err := session.send(protocol.PlayContainerSetContent, contentPkt); err != nil {
		return err
	}
	if openCopy.MenuType == MenuTypeCrafting && !openCopy.Result.IsEmpty() && IsPotionOrTippedArrowItem(openCopy.Result) {
		_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithPotion(openCopy.ContainerID, session.NextContainerStateID(), 0, openCopy.Result, openCopy.CraftingPotions[4]))
	}
	if openCopy.MenuType == MenuTypeGeneric9x3 && openCopy.VehicleEntityID == 0 && !openCopy.IsEnderChest {
		s.syncChestMapSlots(session, openCopy.ContainerID, openCopy.BlockX, openCopy.BlockY, openCopy.BlockZ)
	}
	if isCrafter {
		return s.sendCrafterDataProperties(session, openCopy.ContainerID, session.Dimension(), openCopy.BlockX, openCopy.BlockY, openCopy.BlockZ)
	}
	if isFurnace {
		return s.sendFurnaceDataPropertiesInDim(session, openCopy.ContainerID, openCopy.Dimension, openCopy.BlockX, openCopy.BlockY, openCopy.BlockZ)
	}
	if isEnchant {
		return s.sendEnchantingDataProperties(
			session,
			openCopy.ContainerID,
			openCopy.EnchantCosts,
			int16(session.EnchantmentSeed()),
			openCopy.EnchantClues,
			openCopy.LevelClues,
		)
	}
	if isAnvil {
		return session.send(protocol.PlayContainerSetData, EncodeContainerSetData(openCopy.ContainerID, AnvilDataLevelCost, openCopy.AnvilCost))
	}
	if isBrewingStand {
		return s.sendBrewingStandDataProperties(session, openCopy.ContainerID, openCopy.BlockX, openCopy.BlockY, openCopy.BlockZ)
	}
	if isLoom {
		if err := session.send(protocol.PlayContainerSetData, EncodeContainerSetData(openCopy.ContainerID, 0, openCopy.AnvilCost)); err != nil {
			return err
		}
		if !openCopy.Result.IsEmpty() {
			btr := getBannerMetaTracker(session)
			btr.mu.Lock()
			resPats := btr.loomResult.Clone()
			btr.mu.Unlock()
			return session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithBanner(openCopy.ContainerID, session.NextContainerStateID(), LoomSlotResult, openCopy.Result, resPats, ""))
		}
	}
	return nil
}

func (s *Server) syncPlayerInventoryContainerLocked(session *PlayerSession, tr *playerContainerTracker) error {
	if s == nil || session == nil || tr == nil {
		return nil
	}
	tr.mu.Lock()
	slots := s.buildPlayerMenuSlotData(session, tr)
	carried := getCarriedSlotDataLocked(session, tr)
	tr.mu.Unlock()
	setTrackerRemoteSnapshot(tr, 0, slots, carried)
	if session.send == nil {
		return nil
	}
	stateID := session.NextContainerStateID()
	return session.send(protocol.PlayContainerSetContent, encodeContainerContentFromSlotData(0, stateID, slots, carried))
}

// SyncPlayerInventory pushes session's current player inventory contents and
// cursor item over TCP and updates its remote container snapshot.
func (s *Server) SyncPlayerInventory(session *PlayerSession) error {
	return s.syncPlayerInventoryContainer(session)
}

func (s *Server) syncPlayerInventoryContainer(session *PlayerSession) error {
	if session == nil {
		return nil
	}
	tr := getContainerTracker(session)
	tr.syncMu.Lock()
	defer tr.syncMu.Unlock()
	return s.syncPlayerInventoryContainerLocked(session, tr)
}

func (s *Server) syncOtherStorageViewers(actor *PlayerSession, dim string, bx, by, bz int) error {
	if s == nil {
		return nil
	}
	normDim := world.NormalizeDimension(dim)
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		if sess != nil && sess != actor && sess.send != nil {
			sessions = append(sessions, sess)
		}
	}
	s.playersMu.RUnlock()

	var firstErr error
	for _, sess := range sessions {
		otherTr := getContainerTracker(sess)
		otherTr.syncMu.Lock()
		otherTr.mu.Lock()
		open := otherTr.open
		matches := open != nil && !open.IsEnderChest && open.VehicleEntityID == 0 &&
			(open.MenuType == MenuTypeGeneric9x3 || open.MenuType == MenuTypeGeneric9x6 || open.MenuType == MenuTypeShulkerBox) &&
			((open.BlockX == bx && open.BlockY == by && open.BlockZ == bz) ||
				(open.HasPartner && open.PartnerX == bx && open.PartnerY == by && open.PartnerZ == bz))
		if matches && normDim != "" {
			otherDim := open.Dimension
			if otherDim == "" {
				otherDim = sess.Dimension()
			}
			if world.NormalizeDimension(otherDim) != normDim {
				matches = false
			}
		}
		if !matches {
			otherTr.mu.Unlock()
			otherTr.syncMu.Unlock()
			continue
		}
		cid, slots, carried, supported := s.buildActiveMenuSlotDataLocked(sess, otherTr)
		storageCount := ChestSlotCount
		if open.MenuType == MenuTypeGeneric9x6 {
			storageCount = DoubleChestSlotCount
		}
		otherTr.mu.Unlock()

		if supported {
			if otherTr.remoteContainerID != cid || len(otherTr.remoteSlots) != len(slots) {
				setTrackerRemoteSnapshot(otherTr, cid, slots, carried)
				stateID := sess.NextContainerStateID()
				if err := sess.send(protocol.PlayContainerSetContent, encodeContainerContentFromSlotData(cid, stateID, slots, carried)); err != nil && firstErr == nil {
					firstErr = err
				}
			} else {
				for i := 0; i < storageCount && i < len(slots); i++ {
					actualHS := slots[i].ToHashedStack()
					if !actualHS.Matches(otherTr.remoteSlots[i]) {
						stateID := sess.NextContainerStateID()
						if err := sess.send(protocol.PlayContainerSetSlot, encodeContainerSlotFromSlotData(cid, stateID, i, slots[i])); err != nil && firstErr == nil {
							firstErr = err
						}
						otherTr.remoteSlots[i] = actualHS
					}
				}
			}
		}
		otherTr.syncMu.Unlock()
	}
	return firstErr
}

func (s *Server) syncChestViewers(actor *PlayerSession, bx, by, bz int) error {
	var firstErr error
	dim := ""
	if actor != nil {
		if open := actor.OpenContainer(); open != nil && !open.IsEnderChest {
			dim = open.Dimension
		}
		if dim == "" {
			dim = actor.Dimension()
		}
		if err := s.syncOpenContainer(actor); err != nil {
			firstErr = err
		}
	}
	if err := s.syncOtherStorageViewers(actor, dim, bx, by, bz); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

func (s *Server) syncCartographyContainer(session *PlayerSession) error {
	if s == nil || session == nil || session.send == nil {
		return nil
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	if tr.open == nil || tr.open.MenuType != MenuTypeCartographyTable {
		tr.mu.Unlock()
		return nil
	}
	cid := tr.open.ContainerID
	mapSlot := tr.open.Crafting[0]
	addSlot := tr.open.Crafting[1]
	resSlot := tr.open.Result
	carried := tr.carried
	tr.mu.Unlock()

	slots := s.buildCartographyMenuSlots(session, mapSlot, addSlot, resSlot)
	stateID := session.NextContainerStateID()
	if err := session.send(protocol.PlayContainerSetContent, EncodeContainerContent(cid, stateID, slots, carried)); err != nil {
		return err
	}
	s.syncCartographyMapSlots(session, cid)
	return nil
}

func (s *Server) syncCartographyMapSlots(session *PlayerSession, containerID int32) {
	if s == nil || session == nil || session.send == nil {
		return
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	if tr.open == nil || tr.open.ContainerID != containerID || tr.open.MenuType != MenuTypeCartographyTable {
		tr.mu.Unlock()
		return
	}
	mapSlot := tr.open.Crafting[0]
	resSlot := tr.open.Result
	carried := tr.carried
	tr.mu.Unlock()

	mtr := getMapMetaTracker(session)
	mtr.mu.Lock()
	cartoMapID, hasCartoMap := mtr.cartoMapID, mtr.hasCartoMap
	resMapID, hasResMap := mtr.resMapID, mtr.hasResMap
	resPostProc, hasResPostProc := mtr.resPostProc, mtr.hasResPostProc
	carriedMapID, hasCarried := mtr.carriedMapID, mtr.hasCarried
	mtr.mu.Unlock()

	if !mapSlot.IsEmpty() && mapSlot.ResolvedID() == FilledMapItemID && hasCartoMap {
		_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithMapID(containerID, session.NextContainerStateID(), CartographySlotMap, mapSlot, cartoMapID, true))
	}
	if !resSlot.IsEmpty() && resSlot.ResolvedID() == FilledMapItemID && hasResMap {
		_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithMapIDAndPostProcessing(containerID, session.NextContainerStateID(), CartographySlotResult, resSlot, resMapID, true, resPostProc, hasResPostProc))
	}
	if !carried.IsEmpty() && carried.ResolvedID() == FilledMapItemID && hasCarried {
		_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithMapID(-1, session.NextContainerStateID(), -1, carried, carriedMapID, true))
	}
	inv := session.Inventory()
	for menuSlot := 3; menuSlot < CartographyMenuSlotCount; menuSlot++ {
		invSlot := 9 + (menuSlot - 3)
		st := inv[invSlot]
		if !st.IsEmpty() && st.ResolvedID() == FilledMapItemID {
			if id, ok := GetSlotMapID(session, invSlot); ok {
				_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithMapID(containerID, session.NextContainerStateID(), menuSlot, st, id, true))
			}
		}
	}
}

func (s *Server) syncChestMapSlots(session *PlayerSession, containerID int32, bx, by, bz int) {
	if s == nil || session == nil || session.send == nil {
		return
	}
	chest := s.ChestSlots(bx, by, bz)
	for i := 0; i < ChestSlotCount; i++ {
		if !chest[i].IsEmpty() && chest[i].ResolvedID() == FilledMapItemID {
			if id, ok := s.GetChestSlotMapID(bx, by, bz, i); ok {
				_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithMapID(containerID, session.NextContainerStateID(), i, chest[i], id, true))
				if data, exists := s.GetMapData(id); exists && data != nil {
					s.refreshMapDecorations(data)
					_ = session.send(PlayMapItemDataCB, EncodeMapItemDataPacket(id, data.Scale, data.Locked, data.DecorationList(), data.FullMapColorPatch()))
				}
			}
		}
	}
	inv := session.Inventory()
	for i := 0; i < 27; i++ {
		st := inv[9+i]
		if !st.IsEmpty() && st.ResolvedID() == FilledMapItemID {
			if id, ok := GetSlotMapID(session, 9+i); ok {
				_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithMapID(containerID, session.NextContainerStateID(), 27+i, st, id, true))
			}
		}
	}
	for i := 0; i < 9; i++ {
		st := inv[36+i]
		if !st.IsEmpty() && st.ResolvedID() == FilledMapItemID {
			if id, ok := GetSlotMapID(session, 36+i); ok {
				_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithMapID(containerID, session.NextContainerStateID(), 54+i, st, id, true))
			}
		}
	}
	carried := session.CarriedItem()
	if !carried.IsEmpty() && carried.ResolvedID() == FilledMapItemID {
		if id, ok := GetCarriedMapID(session); ok {
			_ = session.send(protocol.PlayContainerSetSlot, encodeContainerSetSlotWithMapID(-1, session.NextContainerStateID(), -1, carried, id, true))
		}
	}
}
