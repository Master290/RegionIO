package containers

import (
	"encoding/binary"
	"hash/crc32"
	"sort"
	"unicode/utf16"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server/itemmeta"
	"regionio/internal/server/persistence"
	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

var containerCRC32CTable = crc32.MakeTable(crc32.Castagnoli)

// HashOpsInt hashes a 32-bit integer under vanilla 26.1.2 HashOps (CRC32C).
func HashOpsInt(v int32) uint32 {
	var buf [5]byte
	buf[0] = 8
	binary.LittleEndian.PutUint32(buf[1:], uint32(v))
	return crc32.Checksum(buf[:], containerCRC32CTable)
}

// HashOpsString hashes a UTF-16 string under vanilla 26.1.2 HashOps (CRC32C).
func HashOpsString(s string) uint32 {
	units := utf16.Encode([]rune(s))
	buf := make([]byte, 5+len(units)*2)
	buf[0] = 12
	binary.LittleEndian.PutUint32(buf[1:5], uint32(len(units)))
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[5+i*2:], u)
	}
	return crc32.Checksum(buf, containerCRC32CTable)
}

// HashOpsMap hashes a map of key/value hash pairs under vanilla 26.1.2 HashOps (CRC32C).
func HashOpsMap(entries [][2]uint32) uint32 {
	if len(entries) == 0 {
		return crc32.Checksum([]byte{2, 3}, containerCRC32CTable)
	}
	sorted := append([][2]uint32(nil), entries...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i][0] != sorted[j][0] {
			return sorted[i][0] < sorted[j][0]
		}
		return sorted[i][1] < sorted[j][1]
	})
	buf := make([]byte, 2+len(sorted)*8)
	buf[0] = 2
	off := 1
	for _, e := range sorted {
		binary.LittleEndian.PutUint32(buf[off:], e[0])
		binary.LittleEndian.PutUint32(buf[off+4:], e[1])
		off += 8
	}
	buf[off] = 3
	return crc32.Checksum(buf, containerCRC32CTable)
}

// HashOpsList hashes a list of element hashes under vanilla 26.1.2 HashOps (CRC32C).
func HashOpsList(hashes []uint32) uint32 {
	buf := make([]byte, 2+len(hashes)*4)
	buf[0] = 4
	off := 1
	for _, h := range hashes {
		binary.LittleEndian.PutUint32(buf[off:], h)
		off += 4
	}
	buf[off] = 5
	return crc32.Checksum(buf, containerCRC32CTable)
}

// IntMapEqual reports whether maps a and b contain the same key-value pairs.
func IntMapEqual(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// StringSliceEqual reports whether slices a and b are element-wise equal.
func StringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// SlotData bundles an ItemStack together with all associated 26.1.2
// data components so slot moves, swaps, drops, packets, and HashedStack hashes
// preserve components uniformly.
type SlotData struct {
	Stack       world.ItemStack
	Meta        itemmeta.ItemMeta
	Trim        itemmeta.ArmorTrim
	Potion      string
	MapID       int32
	HasMap      bool
	Shulker     *itemmeta.ShulkerBoxItemData
	Bundle      []world.ItemStack
	Horn        string
	Writable    *itemmeta.WritableBookContent
	Written     *itemmeta.WrittenBookContent
	Fireworks   *itemmeta.FireworksComponent
	Star        *itemmeta.FireworkExplosion
	Lodestone   *world.LodestoneTracker
	Banner      itemmeta.BannerPatternsComponent
	ShieldColor string
	RawComp     *nbt.Compound
}

// IsEmpty reports whether d represents an empty item slot.
func (d SlotData) IsEmpty() bool {
	return d.Stack.IsEmpty() || d.Stack.Count <= 0 || d.Stack.ResolvedItemID() <= 0
}

// MaxStackSize returns the vanilla maximum stack size for d's item.
func (d SlotData) MaxStackSize() int32 {
	if d.IsEmpty() {
		return itemmeta.MaxItemStackSize
	}
	return itemmeta.MaxStackSizeForBundleWeight(d.Stack.ResolvedID())
}

// WithCount returns a cloned SlotData with the stack count adjusted to count.
func (d SlotData) WithCount(count int32) SlotData {
	if count <= 0 || d.IsEmpty() {
		return SlotData{}
	}
	cp := d.Clone()
	cp.Stack = world.NewItemStack(d.Stack.ResolvedItemID(), count)
	return cp
}

// Clone returns a deep copy of d.
func (d SlotData) Clone() SlotData {
	cp := d
	cp.Meta = d.Meta.Clone()
	if d.Shulker != nil {
		cp.Shulker = d.Shulker.Clone()
	}
	if len(d.Bundle) > 0 {
		cp.Bundle = append([]world.ItemStack(nil), d.Bundle...)
	}
	if d.Writable != nil {
		w := d.Writable.Clone()
		cp.Writable = &w
	}
	if d.Written != nil {
		w := d.Written.Clone()
		cp.Written = &w
	}
	if d.Fireworks != nil {
		f := d.Fireworks.Clone()
		cp.Fireworks = &f
	}
	if d.Star != nil {
		s := d.Star.Clone()
		cp.Star = &s
	}
	if d.Lodestone != nil {
		l := *d.Lodestone
		cp.Lodestone = &l
	}
	if !d.Banner.IsEmpty() {
		cp.Banner = d.Banner.Clone()
	}
	if d.RawComp != nil {
		cp.RawComp = world.CloneNBTCompound(d.RawComp)
	}
	return cp
}

// HasCustomComponents reports whether d carries any non-default item metadata or data components.
func (d SlotData) HasCustomComponents() bool {
	if d.IsEmpty() {
		return false
	}
	return !d.Meta.IsEmpty() ||
		d.Trim.IsValid() ||
		d.Potion != "" ||
		d.HasMap ||
		d.Shulker != nil ||
		len(d.Bundle) > 0 ||
		d.Horn != "" ||
		d.Writable != nil ||
		d.Written != nil ||
		d.Fireworks != nil ||
		d.Star != nil ||
		d.Lodestone != nil ||
		!d.Banner.IsEmpty() ||
		d.ShieldColor != "" ||
		d.RawComp != nil
}

// SameItemSameComponents reports whether d and other have the same item ID and identical components.
func (d SlotData) SameItemSameComponents(other SlotData) bool {
	if d.IsEmpty() || other.IsEmpty() {
		return false
	}
	if d.Stack.ResolvedItemID() != other.Stack.ResolvedItemID() {
		return false
	}
	if d.Meta.Damage != other.Meta.Damage ||
		d.Meta.CustomName != other.Meta.CustomName ||
		d.Meta.RepairCost != other.Meta.RepairCost ||
		!IntMapEqual(d.Meta.Enchantments, other.Meta.Enchantments) ||
		!IntMapEqual(d.Meta.StoredEnchantments, other.Meta.StoredEnchantments) ||
		!StringSliceEqual(d.Meta.CanPlaceOn, other.Meta.CanPlaceOn) ||
		!StringSliceEqual(d.Meta.CanBreak, other.Meta.CanBreak) {
		return false
	}
	if d.Trim != other.Trim || d.Potion != other.Potion || d.HasMap != other.HasMap || (d.HasMap && d.MapID != other.MapID) {
		return false
	}
	if d.Horn != other.Horn || d.ShieldColor != other.ShieldColor {
		return false
	}
	if (d.Shulker != nil) != (other.Shulker != nil) || len(d.Bundle) != len(other.Bundle) {
		return false
	}
	if (d.Writable != nil) != (other.Writable != nil) || (d.Written != nil) != (other.Written != nil) {
		return false
	}
	if (d.Fireworks != nil) != (other.Fireworks != nil) || (d.Star != nil) != (other.Star != nil) || (d.Lodestone != nil) != (other.Lodestone != nil) {
		return false
	}
	if (d.Banner.IsEmpty()) != (other.Banner.IsEmpty()) {
		return false
	}
	return d.ToHashedStack().WithCount1().Matches(other.ToHashedStack().WithCount1())
}

// EffectiveEnchantments returns the sorted active enchantment list and its component ID
// (DataComponentStoredEnchantmentsID for enchanted books, DataComponentEnchantmentsID otherwise).
func (d SlotData) EffectiveEnchantments() ([]itemmeta.EnchantmentInstance, int32) {
	if d.Stack.ResolvedID() == "minecraft:enchanted_book" && len(d.Meta.StoredEnchantments) > 0 {
		out := make([]itemmeta.EnchantmentInstance, 0, len(d.Meta.StoredEnchantments))
		for k, v := range d.Meta.StoredEnchantments {
			if v > 0 {
				out = append(out, itemmeta.EnchantmentInstance{ID: itemmeta.CanonicalEnchantmentID(k), Level: v})
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		return out, itemmeta.DataComponentStoredEnchantmentsID
	}
	if d.Meta.HasEnchantments() {
		compID := itemmeta.DataComponentEnchantmentsID
		if d.Stack.ResolvedID() == "minecraft:enchanted_book" {
			compID = itemmeta.DataComponentStoredEnchantmentsID
		}
		return d.Meta.SortedEnchantments(), compID
	}
	return nil, 0
}

// ToHashedStack computes the protocol 775 HashedStack representation of d.
func (d SlotData) ToHashedStack() HashedStack {
	if d.IsEmpty() {
		return HashedStack{}
	}
	added := make(map[int32]int32)
	if d.Meta.Damage > 0 {
		added[itemmeta.DataComponentDamageID] = int32(HashOpsInt(d.Meta.Damage))
	}
	if d.Meta.CustomName != "" {
		added[itemmeta.DataComponentCustomNameID] = int32(HashOpsString(d.Meta.CustomName))
	}
	if sorted, enchCompID := d.EffectiveEnchantments(); len(sorted) > 0 {
		entries := make([][2]uint32, 0, len(sorted))
		for _, inst := range sorted {
			entries = append(entries, [2]uint32{HashOpsString(persistence.CanonicalResourceName(inst.ID)), HashOpsInt(int32(inst.Level))})
		}
		added[enchCompID] = int32(HashOpsMap(entries))
	}
	if d.Meta.RepairCost > 0 {
		added[itemmeta.DataComponentRepairCostID] = int32(HashOpsInt(d.Meta.RepairCost))
	}
	if len(d.Meta.CanPlaceOn) > 0 {
		hashes := make([]uint32, 0, len(d.Meta.CanPlaceOn))
		for _, e := range d.Meta.CanPlaceOn {
			hashes = append(hashes, HashOpsMap([][2]uint32{{HashOpsString("blocks"), HashOpsString(e)}}))
		}
		added[itemmeta.DataComponentCanPlaceOnID] = int32(HashOpsList(hashes))
	}
	if len(d.Meta.CanBreak) > 0 {
		hashes := make([]uint32, 0, len(d.Meta.CanBreak))
		for _, e := range d.Meta.CanBreak {
			hashes = append(hashes, HashOpsMap([][2]uint32{{HashOpsString("blocks"), HashOpsString(e)}}))
		}
		added[itemmeta.DataComponentCanBreakID] = int32(HashOpsList(hashes))
	}
	if d.Trim.IsValid() {
		added[itemmeta.DataComponentTrim] = int32(HashOpsMap([][2]uint32{
			{HashOpsString("material"), HashOpsString(persistence.CanonicalResourceName(d.Trim.Material))},
			{HashOpsString("pattern"), HashOpsString(persistence.CanonicalResourceName(d.Trim.Pattern))},
		}))
	}
	if d.Potion != "" && itemmeta.IsPotionOrTippedArrowItem(d.Stack) {
		added[itemmeta.DataComponentPotionContents] = int32(HashOpsMap([][2]uint32{
			{HashOpsString("potion"), HashOpsString(recipes.CanonicalPotionID(d.Potion))},
		}))
	}
	if d.HasMap && d.Stack.ResolvedID() == itemmeta.FilledMapItemID {
		added[itemmeta.DataComponentMapID] = int32(HashOpsInt(d.MapID))
	}
	if len(added) == 0 {
		added = nil
	}
	return HashedStack{
		Present: true,
		ItemID:  d.Stack.ResolvedItemID(),
		Count:   d.Stack.Count,
		Components: HashedPatchMap{
			Added: added,
		},
	}
}

// WriteProtocolSlot encodes d as a protocol 775 ItemStack with data components.
func (d SlotData) WriteProtocolSlot(w *protocol.Writer, enchantIndex func(id string) (int32, bool)) {
	if d.IsEmpty() {
		w.VarInt(0)
		return
	}
	id := d.Stack.ResolvedID()
	if itemmeta.IsBundleItem(id) && len(d.Bundle) > 0 {
		itemmeta.EncodeSlotWithBundleContents(w, d.Stack, d.Bundle)
		return
	}
	if id == itemmeta.FireworkRocketItemID && d.Fireworks != nil {
		itemmeta.EncodeSlotWithFireworks(w, d.Stack, *d.Fireworks)
		return
	}
	if id == itemmeta.FireworkStarItemID && d.Star != nil {
		itemmeta.EncodeSlotWithFireworkStar(w, d.Stack, *d.Star)
		return
	}
	if id == itemmeta.CompassItemID && d.Lodestone != nil {
		itemmeta.EncodeSlotWithLodestoneTracker(w, d.Stack, d.Lodestone)
		return
	}
	if (id == itemmeta.WritableBookItemID && d.Writable != nil) || (id == itemmeta.WrittenBookItemID && d.Written != nil) {
		itemmeta.EncodeSlotWithBookContent(w, d.Stack, d.Writable, d.Written)
		return
	}
	if (itemmeta.IsBannerItem(id) || id == "minecraft:shield") && (!d.Banner.IsEmpty() || d.ShieldColor != "") {
		itemmeta.EncodeSlotWithBannerPatterns(w, d.Stack, d.Banner, d.ShieldColor)
		return
	}

	type rawComp struct {
		id   int32
		data []byte
	}
	var comps []rawComp
	if d.Meta.Damage > 0 {
		cw := protocol.NewWriter(4)
		cw.VarInt(d.Meta.Damage)
		comps = append(comps, rawComp{id: itemmeta.DataComponentDamageID, data: cw.Bytes()})
	}
	if d.Meta.CustomName != "" {
		comps = append(comps, rawComp{id: itemmeta.DataComponentCustomNameID, data: itemmeta.TextComponent(d.Meta.CustomName).MarshalNBT()})
	}
	if sorted, enchCompID := d.EffectiveEnchantments(); len(sorted) > 0 {
		cw := protocol.NewWriter(4 + len(sorted)*4)
		cw.VarInt(int32(len(sorted)))
		for _, inst := range sorted {
			idx := int32(0)
			if enchantIndex != nil {
				if resolved, ok := enchantIndex(inst.ID); ok {
					idx = resolved
				}
			}
			cw.VarInt(idx)
			cw.VarInt(int32(inst.Level))
		}
		comps = append(comps, rawComp{id: enchCompID, data: cw.Bytes()})
	}
	if len(d.Meta.CanPlaceOn) > 0 {
		comps = append(comps, rawComp{id: itemmeta.DataComponentCanPlaceOnID, data: itemmeta.EncodeAdventurePredicatePayload(d.Meta.CanPlaceOn)})
	}
	if len(d.Meta.CanBreak) > 0 {
		comps = append(comps, rawComp{id: itemmeta.DataComponentCanBreakID, data: itemmeta.EncodeAdventurePredicatePayload(d.Meta.CanBreak)})
	}
	if d.Meta.RepairCost > 0 {
		cw := protocol.NewWriter(4)
		cw.VarInt(d.Meta.RepairCost)
		comps = append(comps, rawComp{id: itemmeta.DataComponentRepairCostID, data: cw.Bytes()})
	}
	if d.HasMap && id == itemmeta.FilledMapItemID {
		cw := protocol.NewWriter(4)
		cw.VarInt(d.MapID)
		comps = append(comps, rawComp{id: itemmeta.DataComponentMapID, data: cw.Bytes()})
	}
	if itemmeta.IsPotionOrTippedArrowItem(d.Stack) && d.Potion != "" {
		cw := protocol.NewWriter(16)
		itemmeta.EncodePotionContentsComponent(cw, itemmeta.PotionContentsComponent{PotionID: recipes.CanonicalPotionID(d.Potion)})
		comps = append(comps, rawComp{id: itemmeta.DataComponentPotionContents, data: cw.Bytes()})
	}
	if d.Trim.IsValid() {
		if trimBytes, err := itemmeta.EncodeArmorTrimPayload(d.Trim); err == nil {
			comps = append(comps, rawComp{id: itemmeta.DataComponentTrim, data: trimBytes})
		}
	}

	w.VarInt(d.Stack.Count)
	w.VarInt(d.Stack.ResolvedItemID())
	w.VarInt(int32(len(comps)))
	w.VarInt(0)
	for _, c := range comps {
		w.VarInt(c.id)
		w.Raw(c.data)
	}
}

// EncodeContainerContentFromSlotData encodes a clientbound container_set_content (0x12) body from SlotData slices.
func EncodeContainerContentFromSlotData(containerID, stateID int32, slots []SlotData, carried SlotData, enchantIndex func(id string) (int32, bool)) []byte {
	w := protocol.NewWriter(32 + len(slots)*16)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.VarInt(int32(len(slots)))
	for _, sl := range slots {
		sl.WriteProtocolSlot(w, enchantIndex)
	}
	carried.WriteProtocolSlot(w, enchantIndex)
	return w.Bytes()
}

// EncodeContainerSlotFromSlotData encodes a clientbound container_set_slot (0x14) body from SlotData.
func EncodeContainerSlotFromSlotData(containerID, stateID int32, slot int, d SlotData, enchantIndex func(id string) (int32, bool)) []byte {
	w := protocol.NewWriter(32)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.Uint16(uint16(int16(slot)))
	d.WriteProtocolSlot(w, enchantIndex)
	return w.Bytes()
}

// EncodeSetCursorItemFromSlotData encodes ClientboundSetCursorItemPacket (0x60) from SlotData.
func EncodeSetCursorItemFromSlotData(d SlotData, enchantIndex func(id string) (int32, bool)) []byte {
	w := protocol.NewWriter(32)
	d.WriteProtocolSlot(w, enchantIndex)
	return w.Bytes()
}
