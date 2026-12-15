package server

import (
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/server/itemmeta"
	"regionio/internal/world"
)

// ItemMeta holds per-stack durability damage, enchantments, stored enchantments
// (for enchanted_book), Adventure mode block predicates, custom anvil name, and
// prior-work penalty cost.
type ItemMeta = itemmeta.ItemMeta

// NormalizeAdventureBlockEntries normalizes block names and `#tag` entries for
// `minecraft:can_place_on` / `minecraft:can_break` predicates.
func NormalizeAdventureBlockEntries(entries []string) []string {
	return itemmeta.NormalizeAdventureBlockEntries(entries)
}

// CanBreakBlockInAdventure reports whether meta allows breaking state in Adventure mode.
func CanBreakBlockInAdventure(meta ItemMeta, state uint16) bool {
	return itemmeta.CanBreakBlockInAdventure(meta, state)
}

// CanPlaceOnBlockInAdventure reports whether meta allows placing/using against clickedState in Adventure mode.
func CanPlaceOnBlockInAdventure(meta ItemMeta, clickedState uint16) bool {
	return itemmeta.CanPlaceOnBlockInAdventure(meta, clickedState)
}

// EncodeAdventurePredicatePayload encodes a protocol 775 `AdventureModePredicate`
// payload (`can_place_on` = 14 / `can_break` = 15).
func EncodeAdventurePredicatePayload(entries []string) []byte {
	return itemmeta.EncodeAdventurePredicatePayload(entries)
}

// DecodeAdventurePredicatePayload decodes a protocol 775 `AdventureModePredicate`
// payload (`can_place_on` = 14 / `can_break` = 15) into block/tag identifiers.
func DecodeAdventurePredicatePayload(r *protocol.Reader) ([]string, error) {
	return itemmeta.DecodeAdventurePredicatePayload(r)
}

type sessionItemMetaTracker struct {
	mu           sync.Mutex
	invMeta      [world.PlayerInventorySlots]ItemMeta
	carriedMeta  ItemMeta
	enchantMeta  [2]ItemMeta
	enchantTrim  [2]ArmorTrim
	combinerMeta [2]ItemMeta
	combinerTrim [2]ArmorTrim
	resultMeta   ItemMeta
	resultTrim   ArmorTrim
}

var playerItemMetas sync.Map // map[*PlayerSession]*sessionItemMetaTracker

func getItemMetaTracker(session *PlayerSession) *sessionItemMetaTracker {
	if session == nil {
		return nil
	}
	if v, ok := playerItemMetas.Load(session); ok {
		return v.(*sessionItemMetaTracker)
	}
	actual, _ := playerItemMetas.LoadOrStore(session, &sessionItemMetaTracker{})
	return actual.(*sessionItemMetaTracker)
}

// GetSlotItemMeta returns the ItemMeta associated with player inventory slot (0..45).
func GetSlotItemMeta(session *PlayerSession, slot int) ItemMeta {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return ItemMeta{}
	}
	if session.InventorySlot(slot).IsEmpty() {
		return ItemMeta{}
	}
	tr := getItemMetaTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.invMeta[slot].Clone()
}

// SetSlotItemMeta sets the ItemMeta associated with player inventory slot (0..45).
func SetSlotItemMeta(session *PlayerSession, slot int, meta ItemMeta) {
	if session == nil || slot < 0 || slot >= world.PlayerInventorySlots {
		return
	}
	tr := getItemMetaTracker(session)
	tr.mu.Lock()
	tr.invMeta[slot] = meta.Clone()
	tr.mu.Unlock()
}

// ClearSlotItemMeta removes any ItemMeta associated with player inventory slot (0..45).
func ClearSlotItemMeta(session *PlayerSession, slot int) {
	SetSlotItemMeta(session, slot, ItemMeta{})
}

// GetCarriedItemMeta returns the ItemMeta for the item on the player's cursor.
func GetCarriedItemMeta(session *PlayerSession) ItemMeta {
	if session == nil {
		return ItemMeta{}
	}
	tr := getItemMetaTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.carriedMeta.Clone()
}

// SetCarriedItemMeta sets the ItemMeta for the item on the player's cursor.
func SetCarriedItemMeta(session *PlayerSession, meta ItemMeta) {
	if session == nil {
		return
	}
	tr := getItemMetaTracker(session)
	tr.mu.Lock()
	tr.carriedMeta = meta.Clone()
	tr.mu.Unlock()
}
