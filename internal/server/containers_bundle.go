// Bundle item rules (minecraft:bundle and 16 colored variants, vanilla 26.1.2),
// weight and nesting calculations, per-session and dropped bundle trackers,
// packet handling, wire encoding, and click insertion/extraction.

package server

import (
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/server/itemmeta"
	"regionio/internal/world"
)

const (
	// DataComponentBundleContents is BuiltInRegistries.DATA_COMPONENT_TYPE index 50 ("minecraft:bundle_contents").
	DataComponentBundleContents = itemmeta.DataComponentBundleContents

	// MaxBundleWeight is the maximum total weight a bundle can hold (64 weight units).
	MaxBundleWeight = itemmeta.MaxBundleWeight

	// BundleNestingBaseWeight is the base weight overhead of an empty nested bundle inside another bundle (4 units).
	BundleNestingBaseWeight = itemmeta.BundleNestingBaseWeight

	// BundleItemID is the canonical item ID for the uncolored bundle.
	BundleItemID = itemmeta.BundleItemID
)

func IsBundleItem(itemID string) bool { return itemmeta.IsBundleItem(itemID) }

func CanInsertIntoBundle(itemID string) bool { return itemmeta.CanInsertIntoBundle(itemID) }

func MaxStackSizeForBundleWeight(itemID string) int32 {
	return itemmeta.MaxStackSizeForBundleWeight(itemID)
}

func BundleSingleItemWeight(itemID string, nestedContents []world.ItemStack) int32 {
	return itemmeta.BundleSingleItemWeight(itemID, nestedContents)
}

func BundleTotalWeight(items []world.ItemStack) int32 { return itemmeta.BundleTotalWeight(items) }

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

func getBundleTracker(session *PlayerSession) *sessionBundleTracker {
	if session == nil {
		return nil
	}
	return loadOrInitCore(&session.state.bundles, func() *sessionBundleTracker {
		tr := &sessionBundleTracker{}
		for i := range tr.selectedIdx {
			tr.selectedIdx[i] = -1
		}
		return tr
	})
}

func (s *Server) droppedBundleStore() *serverDroppedBundleStore {
	if s == nil {
		return nil
	}
	return loadOrInitCore(&s.blockEntities.droppedBundles, func() *serverDroppedBundleStore {
		return &serverDroppedBundleStore{
			items: make(map[int32][]world.ItemStack),
		}
	})
}

func cloneBundleItems(items []world.ItemStack) []world.ItemStack {
	return itemmeta.CloneBundleItems(items)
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

func EncodeBundleContentsComponent(w *protocol.Writer, items []world.ItemStack) {
	itemmeta.EncodeBundleContentsComponent(w, items)
}

func EncodeSlotWithBundleContents(w *protocol.Writer, stack world.ItemStack, items []world.ItemStack) {
	itemmeta.EncodeSlotWithBundleContents(w, stack, items)
}

func insertStackIntoBundleList(bundleItems []world.ItemStack, incoming world.ItemStack, incomingNested []world.ItemStack) (updated []world.ItemStack, inserted int32) {
	return itemmeta.InsertStackIntoBundleList(bundleItems, incoming, incomingNested)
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
