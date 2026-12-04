// Container wire packet codecs, HashedStack/HashedPatchMap CRC32C hashing,
// and containerSlotData component serialization and storage adapters.

package server

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"sort"
	"unicode/utf16"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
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
func EncodeOpenScreenComponent(containerID, menuType int32, title ChatComponent) []byte {
	nbtBytes := title.MarshalNBT()
	w := protocol.NewWriter(len(nbtBytes) + 16)
	w.VarInt(containerID)
	w.VarInt(menuType)
	w.Raw(nbtBytes)
	return w.Bytes()
}

// DecodeOpenScreen decodes a clientbound open_screen (0x3b) packet body.
func DecodeOpenScreen(r *protocol.Reader) (containerID, menuType int32, title ChatComponent, err error) {
	if r == nil {
		return 0, 0, ChatComponent{}, errors.New("server: nil reader")
	}
	containerID, err = r.VarInt()
	if err != nil {
		return 0, 0, ChatComponent{}, err
	}
	menuType, err = r.VarInt()
	if err != nil {
		return 0, 0, ChatComponent{}, err
	}
	title, err = ReadChatComponentNBT(r)
	if err != nil {
		return 0, 0, ChatComponent{}, err
	}
	return containerID, menuType, title, nil
}

// EncodeContainerClose encodes a clientbound container_close (0x11) packet body.
func EncodeContainerClose(containerID int32) []byte {
	w := protocol.NewWriter(4)
	w.VarInt(containerID)
	return w.Bytes()
}

// EncodeContainerContent encodes a clientbound container_set_content (0x12) packet body.
func EncodeContainerContent(containerID, stateID int32, slots []world.ItemStack, carried world.ItemStack) []byte {
	w := protocol.NewWriter(32 + len(slots)*8)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.VarInt(int32(len(slots)))
	for _, st := range slots {
		writeContainerItemStack(w, st)
	}
	writeContainerItemStack(w, carried)
	return w.Bytes()
}

// EncodeContainerContentWithMetaAndTrim encodes a clientbound container_set_content (0x12)
// packet body including ItemMeta (damage, custom_name, enchantments, stored_enchantments,
// repair_cost) and ArmorTrim components for each slot and the carried stack.
func EncodeContainerContentWithMetaAndTrim(containerID, stateID int32, slots []world.ItemStack, metas []ItemMeta, trims []ArmorTrim, carried world.ItemStack, carriedMeta ItemMeta, carriedTrim ArmorTrim) []byte {
	w := protocol.NewWriter(32 + len(slots)*16)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.VarInt(int32(len(slots)))
	for i, st := range slots {
		var meta ItemMeta
		if i < len(metas) {
			meta = metas[i]
		}
		var trim ArmorTrim
		if i < len(trims) {
			trim = trims[i]
		}
		WriteSlotWithArmorTrim(w, st, meta, trim)
	}
	WriteSlotWithArmorTrim(w, carried, carriedMeta, carriedTrim)
	return w.Bytes()
}

// EncodeContainerSlot encodes a clientbound container_set_slot (0x14) packet body.
func EncodeContainerSlot(containerID, stateID int32, slot int, stack world.ItemStack) []byte {
	w := protocol.NewWriter(24)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.Uint16(uint16(int16(slot)))
	writeContainerItemStack(w, stack)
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

func writeContainerItemStack(w *protocol.Writer, stack world.ItemStack) {
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	w.VarInt(0) // added components
	w.VarInt(0) // removed components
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
			return click, errors.New("server: container_click changedSlots count out of range")
		}
		if changedCount > 0 {
			click.ChangedSlots = make(map[int]HashedStack, changedCount)
		}
		for i := int32(0); i < changedCount; i++ {
			slRaw, err := r.Uint16()
			if err != nil {
				return click, err
			}
			hs, err := readHashedStack(r)
			if err != nil {
				return click, err
			}
			click.ChangedSlots[int(int16(slRaw))] = hs
		}
		carried, err := readHashedStack(r)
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
		writeHashedStack(w, click.ChangedSlots[s])
	}
	writeHashedStack(w, click.Carried)
	return w.Bytes()
}

func readHashedStack(r *protocol.Reader) (HashedStack, error) {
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
		return HashedStack{}, errors.New("server: HashedPatchMap added count out of range")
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
		return HashedStack{}, errors.New("server: HashedPatchMap removed count out of range")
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

func writeHashedStack(w *protocol.Writer, hs HashedStack) {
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

var containerCRC32CTable = crc32.MakeTable(crc32.Castagnoli)

func hashOpsInt(v int32) uint32 {
	var buf [5]byte
	buf[0] = 8
	binary.LittleEndian.PutUint32(buf[1:], uint32(v))
	return crc32.Checksum(buf[:], containerCRC32CTable)
}

func hashOpsString(s string) uint32 {
	units := utf16.Encode([]rune(s))
	buf := make([]byte, 5+len(units)*2)
	buf[0] = 12
	binary.LittleEndian.PutUint32(buf[1:5], uint32(len(units)))
	for i, u := range units {
		binary.LittleEndian.PutUint16(buf[5+i*2:], u)
	}
	return crc32.Checksum(buf, containerCRC32CTable)
}

func hashOpsMap(entries [][2]uint32) uint32 {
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

func intMapEqual(a, b map[string]int) bool {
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

func stringSliceEqual(a, b []string) bool {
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

func hashOpsList(hashes []uint32) uint32 {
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

// containerSlotData bundles an ItemStack together with all associated 26.1.2
// data components so slot moves, swaps, drops, packets, and HashedStack hashes
// preserve components uniformly.
type containerSlotData struct {
	Stack       world.ItemStack
	Meta        ItemMeta
	Trim        ArmorTrim
	Potion      string
	MapID       int32
	HasMap      bool
	Shulker     *ShulkerBoxItemData
	Bundle      []world.ItemStack
	Horn        string
	Writable    *WritableBookContent
	Written     *WrittenBookContent
	Fireworks   *FireworksComponent
	Star        *FireworkExplosion
	Lodestone   *LodestoneTracker
	Banner      BannerPatternsComponent
	ShieldColor string
	RawComp     *nbt.Compound
}

func (d containerSlotData) IsEmpty() bool {
	return d.Stack.IsEmpty() || d.Stack.Count <= 0 || d.Stack.ResolvedItemID() <= 0
}

func (d containerSlotData) MaxStackSize() int32 {
	if d.IsEmpty() {
		return MaxItemStackSize
	}
	return MaxStackSizeForBundleWeight(d.Stack.ResolvedID())
}

func (d containerSlotData) WithCount(count int32) containerSlotData {
	if count <= 0 || d.IsEmpty() {
		return containerSlotData{}
	}
	cp := d.Clone()
	cp.Stack = world.NewItemStack(d.Stack.ResolvedItemID(), count)
	return cp
}

func (d containerSlotData) Clone() containerSlotData {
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
func (d containerSlotData) HasCustomComponents() bool {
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

func (d containerSlotData) SameItemSameComponents(other containerSlotData) bool {
	if d.IsEmpty() || other.IsEmpty() {
		return false
	}
	if d.Stack.ResolvedItemID() != other.Stack.ResolvedItemID() {
		return false
	}
	if d.Meta.Damage != other.Meta.Damage ||
		d.Meta.CustomName != other.Meta.CustomName ||
		d.Meta.RepairCost != other.Meta.RepairCost ||
		!intMapEqual(d.Meta.Enchantments, other.Meta.Enchantments) ||
		!intMapEqual(d.Meta.StoredEnchantments, other.Meta.StoredEnchantments) ||
		!stringSliceEqual(d.Meta.CanPlaceOn, other.Meta.CanPlaceOn) ||
		!stringSliceEqual(d.Meta.CanBreak, other.Meta.CanBreak) {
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

func (d containerSlotData) effectiveEnchantments() ([]EnchantmentInstance, int32) {
	if d.Stack.ResolvedID() == "minecraft:enchanted_book" && len(d.Meta.StoredEnchantments) > 0 {
		out := make([]EnchantmentInstance, 0, len(d.Meta.StoredEnchantments))
		for k, v := range d.Meta.StoredEnchantments {
			if v > 0 {
				out = append(out, EnchantmentInstance{ID: canonicalEnchantmentID(k), Level: v})
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		return out, DataComponentStoredEnchantmentsID
	}
	if d.Meta.HasEnchantments() {
		compID := DataComponentEnchantmentsID
		if d.Stack.ResolvedID() == "minecraft:enchanted_book" {
			compID = DataComponentStoredEnchantmentsID
		}
		return d.Meta.SortedEnchantments(), compID
	}
	return nil, 0
}

func (d containerSlotData) ToHashedStack() HashedStack {
	if d.IsEmpty() {
		return HashedStack{}
	}
	added := make(map[int32]int32)
	if d.Meta.Damage > 0 {
		added[DataComponentDamageID] = int32(hashOpsInt(d.Meta.Damage))
	}
	if d.Meta.CustomName != "" {
		added[DataComponentCustomNameID] = int32(hashOpsString(d.Meta.CustomName))
	}
	if sorted, enchCompID := d.effectiveEnchantments(); len(sorted) > 0 {
		entries := make([][2]uint32, 0, len(sorted))
		for _, inst := range sorted {
			entries = append(entries, [2]uint32{hashOpsString(canonicalResourceName(inst.ID)), hashOpsInt(int32(inst.Level))})
		}
		added[enchCompID] = int32(hashOpsMap(entries))
	}
	if d.Meta.RepairCost > 0 {
		added[DataComponentRepairCostID] = int32(hashOpsInt(d.Meta.RepairCost))
	}
	if len(d.Meta.CanPlaceOn) > 0 {
		hashes := make([]uint32, 0, len(d.Meta.CanPlaceOn))
		for _, e := range d.Meta.CanPlaceOn {
			hashes = append(hashes, hashOpsMap([][2]uint32{{hashOpsString("blocks"), hashOpsString(e)}}))
		}
		added[DataComponentCanPlaceOnID] = int32(hashOpsList(hashes))
	}
	if len(d.Meta.CanBreak) > 0 {
		hashes := make([]uint32, 0, len(d.Meta.CanBreak))
		for _, e := range d.Meta.CanBreak {
			hashes = append(hashes, hashOpsMap([][2]uint32{{hashOpsString("blocks"), hashOpsString(e)}}))
		}
		added[DataComponentCanBreakID] = int32(hashOpsList(hashes))
	}
	if d.Trim.IsValid() {
		added[DataComponentTrim] = int32(hashOpsMap([][2]uint32{
			{hashOpsString("material"), hashOpsString(canonicalResourceName(d.Trim.Material))},
			{hashOpsString("pattern"), hashOpsString(canonicalResourceName(d.Trim.Pattern))},
		}))
	}
	if d.Potion != "" && IsPotionOrTippedArrowItem(d.Stack) {
		added[DataComponentPotionContents] = int32(hashOpsMap([][2]uint32{
			{hashOpsString("potion"), hashOpsString(canonicalPotionID(d.Potion))},
		}))
	}
	if d.HasMap && d.Stack.ResolvedID() == FilledMapItemID {
		added[DataComponentMapID] = int32(hashOpsInt(d.MapID))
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

func (d containerSlotData) WriteProtocolSlot(w *protocol.Writer) {
	if d.IsEmpty() {
		w.VarInt(0)
		return
	}
	id := d.Stack.ResolvedID()
	if IsBundleItem(id) && len(d.Bundle) > 0 {
		EncodeSlotWithBundleContents(w, d.Stack, d.Bundle)
		return
	}
	if id == FireworkRocketItemID && d.Fireworks != nil {
		EncodeSlotWithFireworks(w, d.Stack, *d.Fireworks)
		return
	}
	if id == FireworkStarItemID && d.Star != nil {
		EncodeSlotWithFireworkStar(w, d.Stack, *d.Star)
		return
	}
	if id == CompassItemID && d.Lodestone != nil {
		EncodeSlotWithLodestoneTracker(w, d.Stack, d.Lodestone)
		return
	}
	if (id == WritableBookItemID && d.Writable != nil) || (id == WrittenBookItemID && d.Written != nil) {
		EncodeSlotWithBookContent(w, d.Stack, d.Writable, d.Written)
		return
	}
	if (IsBannerItem(id) || id == "minecraft:shield") && (!d.Banner.IsEmpty() || d.ShieldColor != "") {
		EncodeSlotWithBannerPatterns(w, d.Stack, d.Banner, d.ShieldColor)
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
		comps = append(comps, rawComp{id: DataComponentDamageID, data: cw.Bytes()})
	}
	if d.Meta.CustomName != "" {
		comps = append(comps, rawComp{id: DataComponentCustomNameID, data: TextComponent(d.Meta.CustomName).MarshalNBT()})
	}
	if sorted, enchCompID := d.effectiveEnchantments(); len(sorted) > 0 {
		cw := protocol.NewWriter(4 + len(sorted)*4)
		cw.VarInt(int32(len(sorted)))
		for _, inst := range sorted {
			def, ok := EnchantmentByID(inst.ID)
			idx := int32(0)
			if ok {
				idx = int32(def.RegistryIndex)
			}
			cw.VarInt(idx)
			cw.VarInt(int32(inst.Level))
		}
		comps = append(comps, rawComp{id: enchCompID, data: cw.Bytes()})
	}
	if len(d.Meta.CanPlaceOn) > 0 {
		comps = append(comps, rawComp{id: DataComponentCanPlaceOnID, data: EncodeAdventurePredicatePayload(d.Meta.CanPlaceOn)})
	}
	if len(d.Meta.CanBreak) > 0 {
		comps = append(comps, rawComp{id: DataComponentCanBreakID, data: EncodeAdventurePredicatePayload(d.Meta.CanBreak)})
	}
	if d.Meta.RepairCost > 0 {
		cw := protocol.NewWriter(4)
		cw.VarInt(d.Meta.RepairCost)
		comps = append(comps, rawComp{id: DataComponentRepairCostID, data: cw.Bytes()})
	}
	if d.HasMap && id == FilledMapItemID {
		cw := protocol.NewWriter(4)
		cw.VarInt(d.MapID)
		comps = append(comps, rawComp{id: DataComponentMapID, data: cw.Bytes()})
	}
	if IsPotionOrTippedArrowItem(d.Stack) && d.Potion != "" {
		cw := protocol.NewWriter(16)
		EncodePotionContentsComponent(cw, PotionContentsComponent{PotionID: canonicalPotionID(d.Potion)})
		comps = append(comps, rawComp{id: DataComponentPotionContents, data: cw.Bytes()})
	}
	if d.Trim.IsValid() {
		if trimBytes, err := EncodeArmorTrimPayload(d.Trim); err == nil {
			comps = append(comps, rawComp{id: DataComponentTrim, data: trimBytes})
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

func encodeContainerContentFromSlotData(containerID, stateID int32, slots []containerSlotData, carried containerSlotData) []byte {
	w := protocol.NewWriter(32 + len(slots)*16)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.VarInt(int32(len(slots)))
	for _, sl := range slots {
		sl.WriteProtocolSlot(w)
	}
	carried.WriteProtocolSlot(w)
	return w.Bytes()
}

func encodeContainerSlotFromSlotData(containerID, stateID int32, slot int, d containerSlotData) []byte {
	w := protocol.NewWriter(32)
	w.VarInt(containerID)
	w.VarInt(stateID)
	w.Uint16(uint16(int16(slot)))
	d.WriteProtocolSlot(w)
	return w.Bytes()
}

func encodeSetCursorItemFromSlotData(d containerSlotData) []byte {
	w := protocol.NewWriter(32)
	d.WriteProtocolSlot(w)
	return w.Bytes()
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
	writeContainerItemStack(w, stack)
	return w.Bytes()
}

// DecodeSetCursorItemPacket decodes ClientboundSetCursorItemPacket (0x60 in protocol 775).
func DecodeSetCursorItemPacket(r *protocol.Reader) (world.ItemStack, error) {
	return readContainerItemStack(r)
}

// EncodeSetPlayerInventoryPacket encodes ClientboundSetPlayerInventoryPacket (0x6c in protocol 775):
// VarInt(slot), ItemStack.OPTIONAL_STREAM_CODEC(contents).
func EncodeSetPlayerInventoryPacket(slot int32, stack world.ItemStack) []byte {
	w := protocol.NewWriter(20)
	w.VarInt(slot)
	writeContainerItemStack(w, stack)
	return w.Bytes()
}

// DecodeSetPlayerInventoryPacket decodes ClientboundSetPlayerInventoryPacket (0x6c in protocol 775).
func DecodeSetPlayerInventoryPacket(r *protocol.Reader) (int32, world.ItemStack, error) {
	if r == nil {
		return 0, world.ItemStack{}, errors.New("server: nil reader")
	}
	slot, err := r.VarInt()
	if err != nil {
		return 0, world.ItemStack{}, err
	}
	st, err := readContainerItemStack(r)
	if err != nil {
		return 0, world.ItemStack{}, err
	}
	return slot, st, nil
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
