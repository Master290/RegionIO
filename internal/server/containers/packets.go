// Package containers provides pure, cycle-free Minecraft 26.1.2 (protocol 775)
// container wire codecs, HashedStack/HashedPatchMap CRC32C hashing, and
// SlotData component serialization helpers.
package containers

import (
	"errors"
	"sort"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server/itemmeta"
	"regionio/internal/world"
)

// HashedPatchMap represents vanilla 26.1.2 `net.minecraft.network.HashedPatchMap`.
type HashedPatchMap struct {
	Added   map[int32]int32
	Removed []int32
}

// HashedStack represents vanilla 26.1.2 `net.minecraft.network.HashedStack`.
type HashedStack struct {
	Present    bool
	ItemID     int32
	Count      int32
	Components HashedPatchMap
}

// Matches reports whether h equals actual under RemoteSlot$Synchronized semantics.
func (h HashedStack) Matches(actual HashedStack) bool {
	if !h.Present || h.Count <= 0 || h.ItemID <= 0 {
		return !actual.Present || actual.Count <= 0 || actual.ItemID <= 0
	}
	if !actual.Present || h.ItemID != actual.ItemID || h.Count != actual.Count {
		return false
	}
	if len(h.Components.Added) != len(actual.Components.Added) {
		return false
	}
	for k, v := range h.Components.Added {
		if av, ok := actual.Components.Added[k]; !ok || av != v {
			return false
		}
	}
	if len(h.Components.Removed) != len(actual.Components.Removed) {
		return false
	}
	if len(h.Components.Removed) > 0 {
		remSet := make(map[int32]struct{}, len(actual.Components.Removed))
		for _, id := range actual.Components.Removed {
			remSet[id] = struct{}{}
		}
		for _, id := range h.Components.Removed {
			if _, ok := remSet[id]; !ok {
				return false
			}
		}
	}
	return true
}

// WithCount1 returns a copy of h with Count normalized to 1 when present.
func (h HashedStack) WithCount1() HashedStack {
	if !h.Present {
		return h
	}
	h.Count = 1
	return h
}

// ContainerClick holds the decoded fields of a serverbound container_click packet.
type ContainerClick struct {
	ContainerID       int32
	StateID           int32
	Slot              int16
	Button            int8
	Mode              int32
	ChangedSlots      map[int]HashedStack
	Carried           HashedStack
	HasWirePrediction bool
}

// EncodeOpenScreen encodes a clientbound open_screen (0x3b) packet body.
func EncodeOpenScreen(containerID, menuType int32, title string) []byte {
	w := protocol.NewWriter(len(title) + 16)
	w.VarInt(containerID)
	w.VarInt(menuType)
	w.Raw(nbt.Marshal(nbt.String(title)))
	return w.Bytes()
}

// EncodeOpenScreenComponent encodes a clientbound open_screen (0x3b) packet
// body using a full vanilla ChatComponent title (e.g. TranslatableComponent("container.chest")).
func EncodeOpenScreenComponent(containerID, menuType int32, title itemmeta.ChatComponent) []byte {
	nbtBytes := title.MarshalNBT()
	w := protocol.NewWriter(len(nbtBytes) + 16)
	w.VarInt(containerID)
	w.VarInt(menuType)
	w.Raw(nbtBytes)
	return w.Bytes()
}

// DecodeOpenScreen decodes a clientbound open_screen (0x3b) packet body.
func DecodeOpenScreen(r *protocol.Reader) (containerID, menuType int32, title itemmeta.ChatComponent, err error) {
	if r == nil {
		return 0, 0, itemmeta.ChatComponent{}, errors.New("containers: nil reader")
	}
	containerID, err = r.VarInt()
	if err != nil {
		return 0, 0, itemmeta.ChatComponent{}, err
	}
	menuType, err = r.VarInt()
	if err != nil {
		return 0, 0, itemmeta.ChatComponent{}, err
	}
	title, err = itemmeta.ReadChatComponentNBT(r)
	if err != nil {
		return 0, 0, itemmeta.ChatComponent{}, err
	}
	return containerID, menuType, title, nil
}

// EncodeContainerClose encodes a clientbound container_close (0x11) packet body.
func EncodeContainerClose(containerID int32) []byte {
	w := protocol.NewWriter(4)
	w.VarInt(containerID)
	return w.Bytes()
}

// WriteContainerItemStack writes a simple protocol 775 ItemStack with zero component patches.
func WriteContainerItemStack(w *protocol.Writer, stack world.ItemStack) {
	itemmeta.WriteSimpleItemStack(w, stack)
}

// ReadContainerItemStack reads a simple protocol 775 ItemStack with zero component patches.
func ReadContainerItemStack(r *protocol.Reader) (world.ItemStack, error) {
	return itemmeta.ReadSimpleItemStack(r)
}

// EncodeContainerContent encodes a clientbound container_set_content (0x12) packet body.
func EncodeContainerContent(containerID, stateID int32, slots []world.ItemStack, carried world.ItemStack) []byte {
	w := protocol.NewWriter(32 + len(slots)*8)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.VarInt(int32(len(slots)))
	for _, st := range slots {
		WriteContainerItemStack(w, st)
	}
	WriteContainerItemStack(w, carried)
	return w.Bytes()
}

// EncodeContainerContentWithMetaAndTrim encodes a clientbound container_set_content (0x12)
// packet body including ItemMeta and ArmorTrim components for each slot and the carried stack.
func EncodeContainerContentWithMetaAndTrim(
	containerID, stateID int32,
	slots []world.ItemStack,
	metas []itemmeta.ItemMeta,
	trims []itemmeta.ArmorTrim,
	carried world.ItemStack,
	carriedMeta itemmeta.ItemMeta,
	carriedTrim itemmeta.ArmorTrim,
	enchantIndex func(id string) (int32, bool),
) []byte {
	w := protocol.NewWriter(32 + len(slots)*16)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.VarInt(int32(len(slots)))
	for i, st := range slots {
		var meta itemmeta.ItemMeta
		if i < len(metas) {
			meta = metas[i]
		}
		var trim itemmeta.ArmorTrim
		if i < len(trims) {
			trim = trims[i]
		}
		itemmeta.WriteSlotWithArmorTrim(w, st, meta, trim, enchantIndex)
	}
	itemmeta.WriteSlotWithArmorTrim(w, carried, carriedMeta, carriedTrim, enchantIndex)
	return w.Bytes()
}

// EncodeContainerSlot encodes a clientbound container_set_slot (0x14) packet body.
func EncodeContainerSlot(containerID, stateID int32, slot int, stack world.ItemStack) []byte {
	w := protocol.NewWriter(24)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.Uint16(uint16(int16(slot)))
	WriteContainerItemStack(w, stack)
	return w.Bytes()
}

// EncodeContainerSetData encodes a clientbound container_set_data (0x13) packet body.
func EncodeContainerSetData(containerID int32, propID, value int16) []byte {
	w := protocol.NewWriter(8)
	w.VarInt(containerID)
	w.Uint16(uint16(propID))
	w.Uint16(uint16(value))
	return w.Bytes()
}

// DecodeContainerClickPacket parses a protocol 775 serverbound container_click packet.
func DecodeContainerClickPacket(r *protocol.Reader) (ContainerClick, error) {
	var click ContainerClick
	cid, err := r.VarInt()
	if err != nil {
		return click, err
	}
	stateID, err := r.VarInt()
	if err != nil {
		return click, err
	}
	slotRaw, err := r.Uint16()
	if err != nil {
		return click, err
	}
	btnRaw, err := r.ReadByte()
	if err != nil {
		return click, err
	}
	mode, err := r.VarInt()
	if err != nil {
		return click, err
	}
	click = ContainerClick{
		ContainerID: cid,
		StateID:     stateID,
		Slot:        int16(slotRaw),
		Button:      int8(btnRaw),
		Mode:        mode,
	}

	if r.Remaining() > 0 {
		click.HasWirePrediction = true
		changedCount, err := r.VarInt()
		if err != nil {
			return click, err
		}
		if changedCount < 0 || changedCount > 128 {
			return click, errors.New("containers: container_click changedSlots count out of range")
		}
		if changedCount > 0 {
			click.ChangedSlots = make(map[int]HashedStack, changedCount)
		}
		for i := int32(0); i < changedCount; i++ {
			slRaw, err := r.Uint16()
			if err != nil {
				return click, err
			}
			hs, err := ReadHashedStack(r)
			if err != nil {
				return click, err
			}
			click.ChangedSlots[int(int16(slRaw))] = hs
		}
		carried, err := ReadHashedStack(r)
		if err != nil {
			return click, err
		}
		click.Carried = carried
	}
	return click, nil
}

// EncodeContainerClickPacket encodes a protocol 775 serverbound container_click packet body.
func EncodeContainerClickPacket(click ContainerClick) []byte {
	w := protocol.NewWriter(64)
	w.VarInt(click.ContainerID)
	w.VarInt(click.StateID)
	w.Uint16(uint16(click.Slot))
	w.Byte(byte(click.Button))
	w.VarInt(click.Mode)
	slots := make([]int, 0, len(click.ChangedSlots))
	for s := range click.ChangedSlots {
		slots = append(slots, s)
	}
	sort.Ints(slots)
	w.VarInt(int32(len(slots)))
	for _, s := range slots {
		w.Uint16(uint16(int16(s)))
		WriteHashedStack(w, click.ChangedSlots[s])
	}
	WriteHashedStack(w, click.Carried)
	return w.Bytes()
}

// ReadHashedStack decodes a protocol 775 HashedStack from r.
func ReadHashedStack(r *protocol.Reader) (HashedStack, error) {
	present, err := r.Bool()
	if err != nil || !present {
		return HashedStack{}, err
	}
	itemID, err := r.VarInt()
	if err != nil {
		return HashedStack{}, err
	}
	count, err := r.VarInt()
	if err != nil {
		return HashedStack{}, err
	}
	addedCount, err := r.VarInt()
	if err != nil {
		return HashedStack{}, err
	}
	if addedCount < 0 || addedCount > 256 {
		return HashedStack{}, errors.New("containers: HashedPatchMap added count out of range")
	}
	var added map[int32]int32
	if addedCount > 0 {
		added = make(map[int32]int32, addedCount)
	}
	for i := int32(0); i < addedCount; i++ {
		compID, err := r.VarInt()
		if err != nil {
			return HashedStack{}, err
		}
		hashVal, err := r.Int32()
		if err != nil {
			return HashedStack{}, err
		}
		added[compID] = hashVal
	}
	removedCount, err := r.VarInt()
	if err != nil {
		return HashedStack{}, err
	}
	if removedCount < 0 || removedCount > 256 {
		return HashedStack{}, errors.New("containers: HashedPatchMap removed count out of range")
	}
	var removed []int32
	if removedCount > 0 {
		removed = make([]int32, 0, removedCount)
	}
	for i := int32(0); i < removedCount; i++ {
		compID, err := r.VarInt()
		if err != nil {
			return HashedStack{}, err
		}
		removed = append(removed, compID)
	}
	return HashedStack{
		Present: present,
		ItemID:  itemID,
		Count:   count,
		Components: HashedPatchMap{
			Added:   added,
			Removed: removed,
		},
	}, nil
}

// WriteHashedStack encodes a protocol 775 HashedStack to w.
func WriteHashedStack(w *protocol.Writer, hs HashedStack) {
	if !hs.Present || hs.Count <= 0 || hs.ItemID <= 0 {
		w.Bool(false)
		return
	}
	w.Bool(true)
	w.VarInt(hs.ItemID)
	w.VarInt(hs.Count)
	keys := make([]int32, 0, len(hs.Components.Added))
	for k := range hs.Components.Added {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	w.VarInt(int32(len(keys)))
	for _, k := range keys {
		w.VarInt(k)
		w.Int32(hs.Components.Added[k])
	}
	w.VarInt(int32(len(hs.Components.Removed)))
	for _, k := range hs.Components.Removed {
		w.VarInt(k)
	}
}

// EncodeHorseScreenOpen encodes a ClientboundHorseScreenOpenPacket (0x29 in protocol 775):
// VarInt(ContainerID), VarInt(InventoryColumns), Int32(EntityID).
func EncodeHorseScreenOpen(containerID, inventoryColumns, entityID int32) []byte {
	w := protocol.NewWriter(16)
	w.VarInt(containerID)
	w.VarInt(inventoryColumns)
	w.Int32(entityID)
	return w.Bytes()
}

// DecodeHorseScreenOpen decodes a ClientboundHorseScreenOpenPacket (0x29).
func DecodeHorseScreenOpen(r *protocol.Reader) (containerID, inventoryColumns, entityID int32, err error) {
	containerID, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, err
	}
	inventoryColumns, err = r.VarInt()
	if err != nil {
		return 0, 0, 0, err
	}
	entityID, err = r.Int32()
	if err != nil {
		return 0, 0, 0, err
	}
	return containerID, inventoryColumns, entityID, nil
}

// EncodeSetCursorItemPacket encodes ClientboundSetCursorItemPacket (0x60 in protocol 775):
// ItemStack.OPTIONAL_STREAM_CODEC.
func EncodeSetCursorItemPacket(stack world.ItemStack) []byte {
	w := protocol.NewWriter(16)
	WriteContainerItemStack(w, stack)
	return w.Bytes()
}

// DecodeSetCursorItemPacket decodes ClientboundSetCursorItemPacket (0x60 in protocol 775).
func DecodeSetCursorItemPacket(r *protocol.Reader) (world.ItemStack, error) {
	return ReadContainerItemStack(r)
}

// EncodeSetPlayerInventoryPacket encodes ClientboundSetPlayerInventoryPacket (0x6c in protocol 775):
// VarInt(slot), ItemStack.OPTIONAL_STREAM_CODEC(contents).
func EncodeSetPlayerInventoryPacket(slot int32, stack world.ItemStack) []byte {
	w := protocol.NewWriter(20)
	w.VarInt(slot)
	WriteContainerItemStack(w, stack)
	return w.Bytes()
}

// DecodeSetPlayerInventoryPacket decodes ClientboundSetPlayerInventoryPacket (0x6c in protocol 775).
func DecodeSetPlayerInventoryPacket(r *protocol.Reader) (int32, world.ItemStack, error) {
	if r == nil {
		return 0, world.ItemStack{}, errors.New("containers: nil reader")
	}
	slot, err := r.VarInt()
	if err != nil {
		return 0, world.ItemStack{}, err
	}
	st, err := ReadContainerItemStack(r)
	if err != nil {
		return 0, world.ItemStack{}, err
	}
	return slot, st, nil
}
