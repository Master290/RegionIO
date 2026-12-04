// Bundle item rules (minecraft:bundle and 16 colored variants, vanilla 26.1.2),
// weight and nesting calculations, per-session and dropped bundle trackers,
// packet handling, wire encoding, and click insertion/extraction.

package server

import (
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

const (
	// DataComponentBundleContents is BuiltInRegistries.DATA_COMPONENT_TYPE index 50 ("minecraft:bundle_contents").
	DataComponentBundleContents int32 = 50

	// MaxBundleWeight is the maximum total weight a bundle can hold (64 weight units).
	MaxBundleWeight int32 = 64

	// BundleNestingBaseWeight is the base weight overhead of an empty nested bundle inside another bundle (4 units).
	BundleNestingBaseWeight int32 = 4

	// BundleItemID is the canonical item ID for the uncolored bundle.
	BundleItemID = "minecraft:bundle"
)

// IsBundleItem reports whether itemID is `minecraft:bundle` or one of the 16 colored `minecraft:*_bundle` items.
func IsBundleItem(itemID string) bool {
	norm := canonicalResourceName(itemID)
	switch norm {
	case "minecraft:bundle",
		"minecraft:white_bundle",
		"minecraft:orange_bundle",
		"minecraft:magenta_bundle",
		"minecraft:light_blue_bundle",
		"minecraft:yellow_bundle",
		"minecraft:lime_bundle",
		"minecraft:pink_bundle",
		"minecraft:gray_bundle",
		"minecraft:light_gray_bundle",
		"minecraft:cyan_bundle",
		"minecraft:purple_bundle",
		"minecraft:blue_bundle",
		"minecraft:brown_bundle",
		"minecraft:green_bundle",
		"minecraft:red_bundle",
		"minecraft:black_bundle":
		return true
	default:
		return false
	}
}

// CanInsertIntoBundle reports whether an item of type itemID can be placed inside a bundle.
// In vanilla 26.1.2, shulker boxes cannot be placed inside bundles, whereas nested bundles are allowed.
func CanInsertIntoBundle(itemID string) bool {
	norm := canonicalResourceName(itemID)
	if norm == "" || norm == "minecraft:air" {
		return false
	}
	if norm == "minecraft:shulker_box" || strings.HasSuffix(norm, "_shulker_box") {
		return false
	}
	return true
}

// MaxStackSizeForBundleWeight returns the vanilla maximum stack size (1, 16, or 64)
// of itemID for bundle weight calculation (`64 / maxStackSize`).
func MaxStackSizeForBundleWeight(itemID string) int32 {
	norm := canonicalResourceName(itemID)
	if norm == "" {
		return 64
	}
	if IsBundleItem(norm) || IsShulkerBoxItemOrBlock(norm) || MaxItemDurability(norm) > 0 {
		return 1
	}
	switch norm {
	case "minecraft:enchanted_book",
		"minecraft:writable_book",
		"minecraft:knowledge_book",
		"minecraft:potion",
		"minecraft:splash_potion",
		"minecraft:lingering_potion",
		"minecraft:milk_bucket",
		"minecraft:water_bucket",
		"minecraft:lava_bucket",
		"minecraft:powder_snow_bucket",
		"minecraft:axolotl_bucket",
		"minecraft:cod_bucket",
		"minecraft:salmon_bucket",
		"minecraft:tropical_fish_bucket",
		"minecraft:pufferfish_bucket",
		"minecraft:tadpole_bucket",
		"minecraft:totem_of_undying",
		"minecraft:spyglass",
		"minecraft:goat_horn",
		"minecraft:brush",
		"minecraft:saddle",
		"minecraft:mushroom_stew",
		"minecraft:rabbit_stew",
		"minecraft:beetroot_soup",
		"minecraft:suspicious_stew",
		"minecraft:cake",
		"minecraft:Minecart",
		"minecraft:minecart",
		"minecraft:chest_minecart",
		"minecraft:furnace_minecart",
		"minecraft:tnt_minecart",
		"minecraft:hopper_minecart":
		return 1
	case "minecraft:ender_pearl",
		"minecraft:egg",
		"minecraft:snowball",
		"minecraft:honey_bottle",
		"minecraft:bucket",
		"minecraft:armor_stand",
		"minecraft:written_book":
		return 16
	}
	if strings.HasPrefix(norm, "minecraft:music_disc_") ||
		strings.HasSuffix(norm, "_boat") ||
		strings.HasSuffix(norm, "_raft") ||
		strings.HasSuffix(norm, "_bed") ||
		strings.HasSuffix(norm, "_horse_armor") ||
		strings.HasSuffix(norm, "_banner_pattern") {
		return 1
	}
	if strings.HasSuffix(norm, "_banner") || strings.HasSuffix(norm, "_sign") {
		return 16
	}
	return 64
}

// BundleSingleItemWeight returns the weight (1..64) of a single item of type itemID.
// For a nested bundle, weight is `4 + BundleTotalWeight(nestedContents)`.
func BundleSingleItemWeight(itemID string, nestedContents []world.ItemStack) int32 {
	if IsBundleItem(itemID) {
		w := BundleNestingBaseWeight + BundleTotalWeight(nestedContents)
		if w > MaxBundleWeight {
			w = MaxBundleWeight
		}
		return w
	}
	maxStack := MaxStackSizeForBundleWeight(itemID)
	if maxStack <= 1 {
		return MaxBundleWeight
	}
	return MaxBundleWeight / maxStack
}

// BundleTotalWeight computes the total weight of all stacks stored inside a bundle.
func BundleTotalWeight(items []world.ItemStack) int32 {
	var total int32
	for _, st := range items {
		if st.IsEmpty() || st.Count <= 0 {
			continue
		}
		unit := BundleSingleItemWeight(st.ResolvedID(), nil)
		total += unit * st.Count
	}
	return total
}

type sessionBundleTracker struct {
	mu          sync.Mutex
	slotItems   [world.PlayerInventorySlots][]world.ItemStack
	selectedIdx [world.PlayerInventorySlots]int
	carried     []world.ItemStack
}

type serverDroppedBundleStore struct {
	mu    sync.Mutex
	items map[int32][]world.ItemStack
}

var (
	playerBundles        sync.Map // map[*PlayerSession]*sessionBundleTracker
	serverDroppedBundles sync.Map // map[*Server]*serverDroppedBundleStore
)

func getBundleTracker(session *PlayerSession) *sessionBundleTracker {
	if session == nil {
		return nil
	}
	if v, ok := playerBundles.Load(session); ok {
		return v.(*sessionBundleTracker)
	}
	tr := &sessionBundleTracker{}
	for i := range tr.selectedIdx {
		tr.selectedIdx[i] = -1
	}
	actual, _ := playerBundles.LoadOrStore(session, tr)
	return actual.(*sessionBundleTracker)
}

func (s *Server) droppedBundleStore() *serverDroppedBundleStore {
	if s == nil {
		return nil
	}
	if v, ok := serverDroppedBundles.Load(s); ok {
		return v.(*serverDroppedBundleStore)
	}
	actual, _ := serverDroppedBundles.LoadOrStore(s, &serverDroppedBundleStore{
		items: make(map[int32][]world.ItemStack),
	})
	return actual.(*serverDroppedBundleStore)
}

func cloneBundleItems(items []world.ItemStack) []world.ItemStack {
	if len(items) == 0 {
		return nil
	}
	out := make([]world.ItemStack, 0, len(items))
	for _, st := range items {
		if !st.IsEmpty() && st.Count > 0 {
			out = append(out, world.NewItemStack(st.ResolvedItemID(), st.Count))
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// GetSlotBundleContents returns a copy of the items stored inside the bundle in slot (0..45).
func GetSlotBundleContents(session *PlayerSession, slot int) []world.ItemStack {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return nil
	}
	tr := getBundleTracker(session)
	tr.mu.Lock()
	cp := cloneBundleItems(tr.slotItems[slot])
	tr.mu.Unlock()
	return cp
}

// SetSlotBundleContents sets the items stored inside the bundle in slot (0..45).
func SetSlotBundleContents(session *PlayerSession, slot int, items []world.ItemStack) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	tr := getBundleTracker(session)
	tr.mu.Lock()
	tr.slotItems[slot] = cloneBundleItems(items)
	if len(tr.slotItems[slot]) == 0 {
		tr.selectedIdx[slot] = -1
	} else if tr.selectedIdx[slot] >= len(tr.slotItems[slot]) {
		tr.selectedIdx[slot] = len(tr.slotItems[slot]) - 1
	}
	tr.mu.Unlock()
}

// ClearSlotBundleContents clears any bundle contents and selected index on slot (0..45).
func ClearSlotBundleContents(session *PlayerSession, slot int) {
	SetSlotBundleContents(session, slot, nil)
}

// GetSlotBundleSelectedIndex returns the currently selected item index inside the bundle at slot (-1 if none).
func GetSlotBundleSelectedIndex(session *PlayerSession, slot int) int {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return -1
	}
	tr := getBundleTracker(session)
	tr.mu.Lock()
	idx := tr.selectedIdx[slot]
	tr.mu.Unlock()
	return idx
}

// SetSlotBundleSelectedIndex sets the selected item index inside the bundle at slot.
func SetSlotBundleSelectedIndex(session *PlayerSession, slot int, selectedIndex int) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	tr := getBundleTracker(session)
	tr.mu.Lock()
	if selectedIndex < 0 || selectedIndex >= len(tr.slotItems[slot]) {
		tr.selectedIdx[slot] = -1
	} else {
		tr.selectedIdx[slot] = selectedIndex
	}
	tr.mu.Unlock()
}

// GetCarriedBundleContents returns a copy of the bundle contents on the player's cursor.
func GetCarriedBundleContents(session *PlayerSession) []world.ItemStack {
	if session == nil {
		return nil
	}
	tr := getBundleTracker(session)
	tr.mu.Lock()
	cp := cloneBundleItems(tr.carried)
	tr.mu.Unlock()
	return cp
}

// SetCarriedBundleContents sets the bundle contents on the player's cursor.
func SetCarriedBundleContents(session *PlayerSession, items []world.ItemStack) {
	if session == nil {
		return
	}
	tr := getBundleTracker(session)
	tr.mu.Lock()
	tr.carried = cloneBundleItems(items)
	tr.mu.Unlock()
}

// AssociateDroppedBundleEntity records the bundle contents for a dropped bundle item entity.
func (s *Server) AssociateDroppedBundleEntity(entityID int32, items []world.ItemStack) {
	if s == nil || entityID <= 0 || len(items) == 0 {
		return
	}
	st := s.droppedBundleStore()
	st.mu.Lock()
	st.items[entityID] = cloneBundleItems(items)
	st.mu.Unlock()
}

// DroppedBundleContents returns the bundle contents associated with a dropped item entity.
func (s *Server) DroppedBundleContents(entityID int32) ([]world.ItemStack, bool) {
	if s == nil || entityID <= 0 {
		return nil, false
	}
	st := s.droppedBundleStore()
	st.mu.Lock()
	items, ok := st.items[entityID]
	cp := cloneBundleItems(items)
	st.mu.Unlock()
	return cp, ok && len(cp) > 0
}

// HandleBundleItemSelectedPacket decodes ServerboundBundleItemSelectedPacket (0x03 in protocol 775):
// VarInt(slotId), VarInt(selectedItemIndex).
func (s *Server) HandleBundleItemSelectedPacket(session *PlayerSession, r *protocol.Reader) error {
	if s == nil || session == nil || r == nil {
		return nil
	}
	slotID, err := r.VarInt()
	if err != nil {
		return err
	}
	selectedIdx, err := r.VarInt()
	if err != nil {
		return err
	}
	SetSlotBundleSelectedIndex(session, int(slotID), int(selectedIdx))
	return nil
}

// EncodeBundleContentsComponent writes the payload of `DataComponentBundleContents` (50):
// VarInt(len(items)), followed by each ItemStack.
func EncodeBundleContentsComponent(w *protocol.Writer, items []world.ItemStack) {
	w.VarInt(int32(len(items)))
	for _, it := range items {
		writeContainerItemStack(w, it)
	}
}

// EncodeSlotWithBundleContents writes a protocol 775 ItemStack carrying a
// `minecraft:bundle_contents` (50) component.
func EncodeSlotWithBundleContents(w *protocol.Writer, stack world.ItemStack, items []world.ItemStack) {
	if stack.IsEmpty() {
		w.VarInt(0)
		return
	}
	itemID := stack.ResolvedItemID()
	if itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	w.VarInt(1) // 1 added component
	w.VarInt(0) // 0 removed components
	w.VarInt(DataComponentBundleContents)
	EncodeBundleContentsComponent(w, items)
}

func insertStackIntoBundleList(bundleItems []world.ItemStack, incoming world.ItemStack, incomingNested []world.ItemStack) (updated []world.ItemStack, inserted int32) {
	if incoming.IsEmpty() || incoming.Count <= 0 || !CanInsertIntoBundle(incoming.ResolvedID()) {
		return bundleItems, 0
	}
	curWeight := BundleTotalWeight(bundleItems)
	unitWeight := BundleSingleItemWeight(incoming.ResolvedID(), incomingNested)
	if unitWeight <= 0 || curWeight+unitWeight > MaxBundleWeight {
		return bundleItems, 0
	}
	maxInsert := (MaxBundleWeight - curWeight) / unitWeight
	if maxInsert <= 0 {
		return bundleItems, 0
	}
	toInsert := incoming.Count
	if toInsert > maxInsert {
		toInsert = maxInsert
	}
	itemID := incoming.ResolvedItemID()
	maxStack := MaxStackSizeForBundleWeight(incoming.ResolvedID())

	out := cloneBundleItems(bundleItems)
	rem := toInsert
	if maxStack > 1 {
		for i := range out {
			if out[i].ResolvedItemID() == itemID && out[i].Count < maxStack {
				space := maxStack - out[i].Count
				add := rem
				if add > space {
					add = space
				}
				out[i] = world.NewItemStack(itemID, out[i].Count+add)
				rem -= add
				if rem <= 0 {
					break
				}
			}
		}
	}
	for rem > 0 {
		add := rem
		if add > maxStack {
			add = maxStack
		}
		// Prepend newly inserted stack at index 0 (most-recently-added item is extracted first in vanilla).
		out = append([]world.ItemStack{world.NewItemStack(itemID, add)}, out...)
		rem -= add
	}
	return out, toInsert
}

func extractOneStackFromBundleList(bundleItems []world.ItemStack, selectedIdx int) (extracted world.ItemStack, remaining []world.ItemStack, ok bool) {
	if len(bundleItems) == 0 {
		return world.ItemStack{}, nil, false
	}
	idx := 0
	if selectedIdx >= 0 && selectedIdx < len(bundleItems) {
		idx = selectedIdx
	}
	extracted = bundleItems[idx]
	remaining = make([]world.ItemStack, 0, len(bundleItems)-1)
	remaining = append(remaining, bundleItems[:idx]...)
	remaining = append(remaining, bundleItems[idx+1:]...)
	return extracted, remaining, true
}

func (s *Server) tryApplyBundlePickupClick(
	session *PlayerSession,
	slot int,
	slots []world.ItemStack,
	metas []ItemMeta,
	carried *world.ItemStack,
) bool {
	if session == nil || slot < 0 || slot >= len(slots) || carried == nil {
		return false
	}
	slotStack := slots[slot]
	curCarried := *carried
	snap := session.Snapshot()
	dim := world.NormalizeDimension(snap.Dimension)
	cx := int32(snap.X) >> 4
	cz := int32(snap.Z) >> 4

	// 1. Bundle in slot: right-clicking with carried item inserts into slot bundle;
	//    right-clicking with empty cursor extracts selected/first item onto cursor.
	if !slotStack.IsEmpty() && IsBundleItem(slotStack.ResolvedID()) && slotStack.Count == 1 {
		bundleItems := GetSlotBundleContents(session, slot)
		if !curCarried.IsEmpty() {
			var nested []world.ItemStack
			if IsBundleItem(curCarried.ResolvedID()) {
				nested = GetCarriedBundleContents(session)
			}
			updated, inserted := insertStackIntoBundleList(bundleItems, curCarried, nested)
			if inserted <= 0 {
				return true
			}
			SetSlotBundleContents(session, slot, updated)
			rem := curCarried.Count - inserted
			if rem <= 0 {
				*carried = world.ItemStack{}
				SetCarriedItemMeta(session, ItemMeta{})
				SetCarriedBundleContents(session, nil)
			} else {
				*carried = world.NewItemStack(curCarried.ResolvedItemID(), rem)
			}
			if s != nil {
				s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
					EncodeSoundPacket("minecraft:item.bundle.insert", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))
			}
			return true
		}
		extracted, remItems, ok := extractOneStackFromBundleList(bundleItems, GetSlotBundleSelectedIndex(session, slot))
		if !ok {
			return false
		}
		SetSlotBundleContents(session, slot, remItems)
		SetSlotBundleSelectedIndex(session, slot, -1)
		*carried = extracted
		SetCarriedItemMeta(session, ItemMeta{})
		if s != nil {
			s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket("minecraft:item.bundle.remove_one", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))
		}
		return true
	}

	// 2. Bundle on cursor: right-clicking a non-empty slot inserts from slot into cursor bundle;
	//    right-clicking an empty slot extracts first item from cursor bundle into slot.
	if !curCarried.IsEmpty() && IsBundleItem(curCarried.ResolvedID()) && curCarried.Count == 1 {
		bundleItems := GetCarriedBundleContents(session)
		if !slotStack.IsEmpty() {
			var nested []world.ItemStack
			if IsBundleItem(slotStack.ResolvedID()) {
				nested = GetSlotBundleContents(session, slot)
			}
			updated, inserted := insertStackIntoBundleList(bundleItems, slotStack, nested)
			if inserted <= 0 {
				return true
			}
			SetCarriedBundleContents(session, updated)
			rem := slotStack.Count - inserted
			if rem <= 0 {
				slots[slot] = world.ItemStack{}
				metas[slot] = ItemMeta{}
				ClearSlotBundleContents(session, slot)
			} else {
				slots[slot] = world.NewItemStack(slotStack.ResolvedItemID(), rem)
			}
			if s != nil {
				s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
					EncodeSoundPacket("minecraft:item.bundle.remove_one", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))
			}
			return true
		}
		extracted, remItems, ok := extractOneStackFromBundleList(bundleItems, 0)
		if !ok {
			return false
		}
		SetCarriedBundleContents(session, remItems)
		slots[slot] = extracted
		metas[slot] = ItemMeta{}
		if s != nil {
			s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
				EncodeSoundPacket("minecraft:item.bundle.remove_one", SoundSourcePlayers, snap.X, snap.Y, snap.Z, 1.0, 1.0, 0))
		}
		return true
	}
	return false
}
