// Container wire packet codecs, HashedStack/HashedPatchMap CRC32C hashing,
// and containerSlotData component serialization and storage adapters.

package server

import (
	"regionio/internal/protocol"
	"regionio/internal/server/containers"
	"regionio/internal/world"
)

// HashedPatchMap, HashedStack, ContainerClick, and containerSlotData re-export
// the pure protocol 775 container types from internal/server/containers.
type (
	HashedPatchMap    = containers.HashedPatchMap
	HashedStack       = containers.HashedStack
	ContainerClick    = containers.ContainerClick
	containerSlotData = containers.SlotData
)

func serverEnchantIndex(id string) (int32, bool) {
	if def, ok := EnchantmentByID(id); ok {
		return int32(def.RegistryIndex), true
	}
	return 0, false
}

func EncodeOpenScreen(containerID, menuType int32, title string) []byte {
	return containers.EncodeOpenScreen(containerID, menuType, title)
}

func EncodeOpenScreenComponent(containerID, menuType int32, title ChatComponent) []byte {
	return containers.EncodeOpenScreenComponent(containerID, menuType, title)
}

func DecodeOpenScreen(r *protocol.Reader) (containerID, menuType int32, title ChatComponent, err error) {
	return containers.DecodeOpenScreen(r)
}

func EncodeContainerClose(containerID int32) []byte {
	return containers.EncodeContainerClose(containerID)
}

func EncodeContainerContent(containerID, stateID int32, slots []world.ItemStack, carried world.ItemStack) []byte {
	return containers.EncodeContainerContent(containerID, stateID, slots, carried)
}

func EncodeContainerContentWithMetaAndTrim(containerID, stateID int32, slots []world.ItemStack, metas []ItemMeta, trims []ArmorTrim, carried world.ItemStack, carriedMeta ItemMeta, carriedTrim ArmorTrim) []byte {
	return containers.EncodeContainerContentWithMetaAndTrim(containerID, stateID, slots, metas, trims, carried, carriedMeta, carriedTrim, serverEnchantIndex)
}

func EncodeContainerSlot(containerID, stateID int32, slot int, stack world.ItemStack) []byte {
	return containers.EncodeContainerSlot(containerID, stateID, slot, stack)
}

func EncodeContainerSetData(containerID int32, propID, value int16) []byte {
	return containers.EncodeContainerSetData(containerID, propID, value)
}

func writeContainerItemStack(w *protocol.Writer, stack world.ItemStack) {
	containers.WriteContainerItemStack(w, stack)
}

func DecodeContainerClickPacket(r *protocol.Reader) (ContainerClick, error) {
	return containers.DecodeContainerClickPacket(r)
}

func EncodeContainerClickPacket(click ContainerClick) []byte {
	return containers.EncodeContainerClickPacket(click)
}

func readHashedStack(r *protocol.Reader) (HashedStack, error) {
	return containers.ReadHashedStack(r)
}

func writeHashedStack(w *protocol.Writer, hs HashedStack) {
	containers.WriteHashedStack(w, hs)
}

func hashOpsInt(v int32) uint32             { return containers.HashOpsInt(v) }
func hashOpsString(s string) uint32         { return containers.HashOpsString(s) }
func hashOpsMap(entries [][2]uint32) uint32 { return containers.HashOpsMap(entries) }
func hashOpsList(hashes []uint32) uint32    { return containers.HashOpsList(hashes) }
func intMapEqual(a, b map[string]int) bool  { return containers.IntMapEqual(a, b) }
func stringSliceEqual(a, b []string) bool   { return containers.StringSliceEqual(a, b) }

func encodeContainerContentFromSlotData(containerID, stateID int32, slots []containerSlotData, carried containerSlotData) []byte {
	return containers.EncodeContainerContentFromSlotData(containerID, stateID, slots, carried, serverEnchantIndex)
}

func encodeContainerSlotFromSlotData(containerID, stateID int32, slot int, d containerSlotData) []byte {
	return containers.EncodeContainerSlotFromSlotData(containerID, stateID, slot, d, serverEnchantIndex)
}

func encodeSetCursorItemFromSlotData(d containerSlotData) []byte {
	return containers.EncodeSetCursorItemFromSlotData(d, serverEnchantIndex)
}

func (s *Server) getStorageSlotData(dim string, x, y, z, slot int) containerSlotData {
	st, meta, trim, pot, sh, comp := s.getStorageSlotMetaAndComponents(dim, x, y, z, slot)
	if st.IsEmpty() {
		return containerSlotData{}
	}
	d := containerSlotData{
		Stack:   st,
		Meta:    meta,
		Trim:    trim,
		Potion:  pot,
		RawComp: comp,
	}
	if sh != nil {
		d.Shulker = &ShulkerBoxItemData{Slots: *sh}
	}
	if st.ResolvedID() == FilledMapItemID {
		if id, ok := s.GetChestSlotMapID(x, y, z, slot); ok {
			d.MapID = id
			d.HasMap = true
		}
	}
	return d
}

func (s *Server) setStorageSlotData(dim string, x, y, z, slot int, d containerSlotData) {
	if d.IsEmpty() {
		s.setStorageSlotMetaAndComponents(dim, x, y, z, slot, world.ItemStack{}, ItemMeta{}, ArmorTrim{}, "", nil, nil)
		s.ClearChestSlotMapID(x, y, z, slot)
		return
	}
	var sh *[ChestSlotCount]world.ItemStack
	if d.Shulker != nil {
		arr := d.Shulker.Slots
		sh = &arr
	}
	s.setStorageSlotMetaAndComponents(dim, x, y, z, slot, d.Stack, d.Meta, d.Trim, d.Potion, sh, d.RawComp)
	if d.Stack.ResolvedID() == FilledMapItemID && d.HasMap {
		s.SetChestSlotMapID(x, y, z, slot, d.MapID)
	} else {
		s.ClearChestSlotMapID(x, y, z, slot)
	}
}

func getPlayerSlotData(session *PlayerSession, slot int) containerSlotData {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return containerSlotData{}
	}
	st := session.InventorySlot(slot)
	if st.IsEmpty() {
		return containerSlotData{}
	}
	d := containerSlotData{
		Stack:  st,
		Meta:   GetSlotItemMeta(session, slot),
		Potion: GetSlotPotionType(session, slot),
		Horn:   GetSlotGoatHornInstrument(session, slot),
	}
	if tr, ok := GetSlotArmorTrim(session, slot); ok {
		d.Trim = tr
	}
	if st.ResolvedID() == FilledMapItemID {
		if mid, ok := GetSlotMapID(session, slot); ok {
			d.MapID = mid
			d.HasMap = true
		}
	}
	if sh, ok := GetSlotShulkerBoxData(session, slot); ok && sh != nil {
		d.Shulker = sh
	}
	if IsBundleItem(st.ResolvedID()) {
		if items := GetSlotBundleContents(session, slot); len(items) > 0 {
			d.Bundle = items
		}
	}
	if st.ResolvedID() == WritableBookItemID {
		if wb, ok := GetSlotWritableBook(session, slot); ok {
			d.Writable = &wb
		}
	}
	if st.ResolvedID() == WrittenBookItemID {
		if wrb, ok := GetSlotWrittenBook(session, slot); ok {
			d.Written = &wrb
		}
	}
	if st.ResolvedID() == FireworkRocketItemID {
		if fw, ok := GetSlotFireworks(session, slot); ok {
			d.Fireworks = &fw
		}
	}
	if st.ResolvedID() == FireworkStarItemID {
		if exp, ok := GetSlotFireworkStar(session, slot); ok {
			d.Star = &exp
		}
	}
	if IsCompassItem(st) {
		if lt, ok := GetSlotLodestoneTracker(session, slot); ok {
			d.Lodestone = &lt
		}
	}
	if id := st.ResolvedID(); IsBannerItem(id) || id == "minecraft:shield" {
		d.Banner = GetSlotBannerPatterns(session, slot)
		d.ShieldColor = GetSlotShieldBaseColor(session, slot)
	}
	return d
}

func setPlayerSlotData(session *PlayerSession, slot int, d containerSlotData) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	if d.IsEmpty() {
		session.SetInventorySlot(slot, world.ItemStack{})
		SetSlotItemMeta(session, slot, ItemMeta{})
		SetSlotArmorTrim(session, slot, ArmorTrim{})
		SetSlotPotionType(session, slot, "")
		ClearSlotMapID(session, slot)
		ClearSlotShulkerBoxData(session, slot)
		ClearSlotBundleContents(session, slot)
		ClearSlotGoatHornInstrument(session, slot)
		ClearSlotWritableBook(session, slot)
		ClearSlotWrittenBook(session, slot)
		ClearSlotFireworks(session, slot)
		ClearSlotFireworkStar(session, slot)
		ClearSlotLodestoneTracker(session, slot)
		ClearSlotBannerMeta(session, slot)
		return
	}
	id := d.Stack.ResolvedID()
	session.SetInventorySlot(slot, world.NewItemStack(d.Stack.ResolvedItemID(), d.Stack.Count))
	SetSlotItemMeta(session, slot, d.Meta)
	if d.Trim.IsValid() {
		SetSlotArmorTrim(session, slot, d.Trim)
	} else {
		ClearSlotArmorTrim(session, slot)
	}
	SetSlotPotionType(session, slot, d.Potion)
	if d.HasMap && id == FilledMapItemID {
		SetSlotMapID(session, slot, d.MapID)
	} else {
		ClearSlotMapID(session, slot)
	}
	if d.Shulker != nil && IsShulkerBoxItemOrBlock(id) {
		SetSlotShulkerBoxData(session, slot, d.Shulker)
	} else {
		ClearSlotShulkerBoxData(session, slot)
	}
	if len(d.Bundle) > 0 && IsBundleItem(id) {
		SetSlotBundleContents(session, slot, d.Bundle)
	} else {
		ClearSlotBundleContents(session, slot)
	}
	SetSlotGoatHornInstrument(session, slot, d.Horn)
	if d.Writable != nil && id == WritableBookItemID {
		SetSlotWritableBook(session, slot, *d.Writable)
	} else {
		ClearSlotWritableBook(session, slot)
	}
	if d.Written != nil && id == WrittenBookItemID {
		SetSlotWrittenBook(session, slot, *d.Written)
	} else {
		ClearSlotWrittenBook(session, slot)
	}
	if d.Fireworks != nil && id == FireworkRocketItemID {
		SetSlotFireworks(session, slot, *d.Fireworks)
	} else {
		ClearSlotFireworks(session, slot)
	}
	if d.Star != nil && id == FireworkStarItemID {
		SetSlotFireworkStar(session, slot, *d.Star)
	} else {
		ClearSlotFireworkStar(session, slot)
	}
	if d.Lodestone != nil && IsCompassItem(d.Stack) {
		SetSlotLodestoneTracker(session, slot, *d.Lodestone)
	} else {
		ClearSlotLodestoneTracker(session, slot)
	}
	if (!d.Banner.IsEmpty() || d.ShieldColor != "") && (IsBannerItem(id) || id == "minecraft:shield") {
		SetSlotBannerPatterns(session, slot, d.Banner)
		SetSlotShieldBaseColor(session, slot, d.ShieldColor)
	} else {
		ClearSlotBannerMeta(session, slot)
	}
}

func getCarriedSlotDataLocked(session *PlayerSession, tr *playerContainerTracker) containerSlotData {
	if session == nil || tr == nil || tr.carried.IsEmpty() {
		return containerSlotData{}
	}
	d := containerSlotData{
		Stack:  tr.carried,
		Meta:   GetCarriedItemMeta(session),
		Potion: getCarriedPotionTypeForStack(session, tr.carried),
		Horn:   GetCarriedGoatHornInstrument(session),
	}
	if trm, ok := GetCarriedArmorTrim(session); ok {
		d.Trim = trm
	}
	if mid, ok := GetCarriedMapID(session); ok && tr.carried.ResolvedID() == FilledMapItemID {
		d.MapID = mid
		d.HasMap = true
	}
	if sh, ok := GetCarriedShulkerBoxData(session); ok && sh != nil {
		d.Shulker = sh
	}
	if IsBundleItem(tr.carried.ResolvedID()) {
		d.Bundle = GetCarriedBundleContents(session)
	}
	if tr.carried.ResolvedID() == WritableBookItemID {
		if wb, ok := GetCarriedWritableBook(session); ok {
			d.Writable = &wb
		}
	}
	if tr.carried.ResolvedID() == WrittenBookItemID {
		if wrb, ok := GetCarriedWrittenBook(session); ok {
			d.Written = &wrb
		}
	}
	if tr.carried.ResolvedID() == FireworkRocketItemID {
		if fw, ok := getCarriedFireworks(session); ok {
			d.Fireworks = &fw
		}
	}
	if tr.carried.ResolvedID() == FireworkStarItemID {
		if exp, ok := getCarriedFireworkStar(session); ok {
			d.Star = &exp
		}
	}
	if IsCompassItem(tr.carried) {
		if lt, ok := GetCarriedLodestoneTracker(session); ok {
			d.Lodestone = &lt
		}
	}
	return d
}

func setCarriedSlotDataLocked(session *PlayerSession, tr *playerContainerTracker, d containerSlotData) {
	if session == nil || tr == nil {
		return
	}
	if d.IsEmpty() {
		tr.carried = world.ItemStack{}
		SetCarriedItemMeta(session, ItemMeta{})
		SetCarriedPotionType(session, "")
		SetCarriedArmorTrim(session, ArmorTrim{})
		SetCarriedMapID(session, 0, false)
		SetCarriedWritableBook(session, WritableBookContent{}, false)
		SetCarriedWrittenBook(session, WrittenBookContent{}, false)
		SetCarriedGoatHornInstrument(session, "")
		SetCarriedBundleContents(session, nil)
		SetCarriedLodestoneTracker(session, LodestoneTracker{}, false)
		SetCarriedShulkerBoxData(session, nil)
		setCarriedFireworkStar(session, nil)
		setCarriedFireworks(session, nil)
		return
	}
	id := d.Stack.ResolvedID()
	tr.carried = world.NewItemStack(d.Stack.ResolvedItemID(), d.Stack.Count)
	SetCarriedItemMeta(session, d.Meta)
	SetCarriedPotionType(session, d.Potion)
	if d.Trim.IsValid() {
		SetCarriedArmorTrim(session, d.Trim)
	} else {
		SetCarriedArmorTrim(session, ArmorTrim{})
	}
	SetCarriedMapID(session, d.MapID, d.HasMap && id == FilledMapItemID)
	if d.Writable != nil && id == WritableBookItemID {
		SetCarriedWritableBook(session, *d.Writable, true)
	} else {
		SetCarriedWritableBook(session, WritableBookContent{}, false)
	}
	if d.Written != nil && id == WrittenBookItemID {
		SetCarriedWrittenBook(session, *d.Written, true)
	} else {
		SetCarriedWrittenBook(session, WrittenBookContent{}, false)
	}
	SetCarriedGoatHornInstrument(session, d.Horn)
	if len(d.Bundle) > 0 && IsBundleItem(id) {
		SetCarriedBundleContents(session, d.Bundle)
	} else {
		SetCarriedBundleContents(session, nil)
	}
	if d.Lodestone != nil && IsCompassItem(d.Stack) {
		SetCarriedLodestoneTracker(session, *d.Lodestone, true)
	} else {
		SetCarriedLodestoneTracker(session, LodestoneTracker{}, false)
	}
	if d.Shulker != nil && IsShulkerBoxItemOrBlock(id) {
		SetCarriedShulkerBoxData(session, d.Shulker)
	} else {
		SetCarriedShulkerBoxData(session, nil)
	}
	if d.Star != nil && id == FireworkStarItemID {
		setCarriedFireworkStar(session, d.Star)
	} else {
		setCarriedFireworkStar(session, nil)
	}
	if d.Fireworks != nil && id == FireworkRocketItemID {
		setCarriedFireworks(session, d.Fireworks)
	} else {
		setCarriedFireworks(session, nil)
	}
}

func swapPlayerSlotExtendedComponents(session *PlayerSession, slotA, slotB int) {
	if session == nil || slotA < 0 || slotA >= world.PlayerInventorySlots || slotB < 0 || slotB >= world.PlayerInventorySlots || slotA == slotB {
		return
	}
	bundleA := GetSlotBundleContents(session, slotA)
	bundleB := GetSlotBundleContents(session, slotB)
	SetSlotBundleContents(session, slotA, bundleB)
	SetSlotBundleContents(session, slotB, bundleA)

	hornA := GetSlotGoatHornInstrument(session, slotA)
	hornB := GetSlotGoatHornInstrument(session, slotB)
	SetSlotGoatHornInstrument(session, slotA, hornB)
	SetSlotGoatHornInstrument(session, slotB, hornA)

	potA := GetSlotPotionType(session, slotA)
	potB := GetSlotPotionType(session, slotB)
	SetSlotPotionType(session, slotA, potB)
	SetSlotPotionType(session, slotB, potA)

	mapA, hasMapA := GetSlotMapID(session, slotA)
	mapB, hasMapB := GetSlotMapID(session, slotB)
	if hasMapB {
		SetSlotMapID(session, slotA, mapB)
	} else {
		ClearSlotMapID(session, slotA)
	}
	if hasMapA {
		SetSlotMapID(session, slotB, mapA)
	} else {
		ClearSlotMapID(session, slotB)
	}

	wbA, hasWBA := GetSlotWritableBook(session, slotA)
	wbB, hasWBB := GetSlotWritableBook(session, slotB)
	if hasWBB {
		SetSlotWritableBook(session, slotA, wbB)
	} else {
		ClearSlotWritableBook(session, slotA)
	}
	if hasWBA {
		SetSlotWritableBook(session, slotB, wbA)
	} else {
		ClearSlotWritableBook(session, slotB)
	}

	wrbA, hasWRBA := GetSlotWrittenBook(session, slotA)
	wrbB, hasWRBB := GetSlotWrittenBook(session, slotB)
	if hasWRBB {
		SetSlotWrittenBook(session, slotA, wrbB)
	} else {
		ClearSlotWrittenBook(session, slotA)
	}
	if hasWRBA {
		SetSlotWrittenBook(session, slotB, wrbA)
	} else {
		ClearSlotWrittenBook(session, slotB)
	}
}

func EncodeHorseScreenOpen(containerID, inventoryColumns, entityID int32) []byte {
	return containers.EncodeHorseScreenOpen(containerID, inventoryColumns, entityID)
}

func DecodeHorseScreenOpen(r *protocol.Reader) (containerID, inventoryColumns, entityID int32, err error) {
	return containers.DecodeHorseScreenOpen(r)
}

func EncodeSetCursorItemPacket(stack world.ItemStack) []byte {
	return containers.EncodeSetCursorItemPacket(stack)
}

func DecodeSetCursorItemPacket(r *protocol.Reader) (world.ItemStack, error) {
	return containers.DecodeSetCursorItemPacket(r)
}

func EncodeSetPlayerInventoryPacket(slot int32, stack world.ItemStack) []byte {
	return containers.EncodeSetPlayerInventoryPacket(slot, stack)
}

func DecodeSetPlayerInventoryPacket(r *protocol.Reader) (int32, world.ItemStack, error) {
	return containers.DecodeSetPlayerInventoryPacket(r)
}

// SendSetCursorItem sends ClientboundSetCursorItemPacket (0x60) for session's carried cursor item.
func (s *Server) SendSetCursorItem(session *PlayerSession) error {
	if session == nil || session.send == nil {
		return nil
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	carriedData := getCarriedSlotDataLocked(session, tr)
	tr.mu.Unlock()
	return session.send(protocol.PlaySetCursorItem, encodeSetCursorItemFromSlotData(carriedData))
}

// SendSetPlayerInventorySlot sends ClientboundSetPlayerInventoryPacket (0x6c) for a player inventory slot.
func (s *Server) SendSetPlayerInventorySlot(session *PlayerSession, slot int32, stack world.ItemStack) error {
	if session == nil || session.send == nil {
		return nil
	}
	return session.send(protocol.PlaySetPlayerInventory, EncodeSetPlayerInventoryPacket(slot, stack))
}
