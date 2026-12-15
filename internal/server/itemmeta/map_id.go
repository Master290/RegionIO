package itemmeta

import (
	"fmt"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server/persistence"
	"regionio/internal/world"
)

// Map item identifiers and post-processing enum constants (vanilla 26.1.2).
const (
	EmptyMapItemID  = "minecraft:map"
	FilledMapItemID = "minecraft:filled_map"

	// MapPostProcessing enum ordinal values for DataComponentMapPostProcessing (48).
	MapPostProcessingLock  int32 = 0
	MapPostProcessingScale int32 = 1
)

// MapID represents the `minecraft:map_id` (component 46) data component value
// on a `minecraft:filled_map` item stack.
type MapID int32

// Valid reports whether id is a valid non-negative vanilla map identifier.
func (id MapID) Valid() bool {
	return id >= 0
}

// ToNBT serializes id as an nbt.Int tag.
func (id MapID) ToNBT() nbt.Int {
	return nbt.Int(int32(id))
}

// MapIDFromNBT extracts a MapID from an NBT compound's `minecraft:map_id` or legacy `map` tag.
func MapIDFromNBT(comp *nbt.Compound) (MapID, bool) {
	if comp == nil {
		return 0, false
	}
	if v, ok := persistence.Int32(comp, "minecraft:map_id", "map_id", "map"); ok && v >= 0 {
		return MapID(v), true
	}
	return 0, false
}

// EncodeMapIDComponent writes a protocol 775 `minecraft:map_id` payload (VarInt).
func EncodeMapIDComponent(w *protocol.Writer, id MapID) {
	w.VarInt(int32(id))
}

// DecodeMapIDComponent reads a protocol 775 `minecraft:map_id` payload (VarInt).
func DecodeMapIDComponent(r *protocol.Reader) (MapID, error) {
	v, err := r.VarInt()
	if err != nil {
		return 0, err
	}
	if v < 0 {
		return 0, fmt.Errorf("itemmeta: negative map_id %d", v)
	}
	return MapID(v), nil
}

// EncodeSlotWithMapID writes a protocol 775 Slot carrying DataComponentMapID (46)
// when stack is a filled_map and hasMapID is true.
func EncodeSlotWithMapID(w *protocol.Writer, stack world.ItemStack, mapID int32, hasMapID bool) {
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	if hasMapID && stack.ResolvedID() == FilledMapItemID {
		w.VarInt(1)                  // 1 added component
		w.VarInt(0)                  // 0 removed components
		w.VarInt(DataComponentMapID) // minecraft:map_id (46)
		w.VarInt(mapID)              // MapId value
	} else {
		w.VarInt(0)
		w.VarInt(0)
	}
}

// EncodeSlotWithMapIDAndPostProcessing writes a protocol 775 Slot carrying DataComponentMapID (46)
// and optional DataComponentMapPostProcessing (48: Lock=0, Scale=1) when stack is a filled_map.
func EncodeSlotWithMapIDAndPostProcessing(w *protocol.Writer, stack world.ItemStack, mapID int32, hasMapID bool, postProc int32, hasPostProc bool) {
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)
	if stack.ResolvedID() != FilledMapItemID || (!hasMapID && !hasPostProc) {
		w.VarInt(0)
		w.VarInt(0)
		return
	}
	added := int32(0)
	if hasMapID {
		added++
	}
	if hasPostProc {
		added++
	}
	w.VarInt(added)
	w.VarInt(0)
	if hasMapID {
		w.VarInt(DataComponentMapID)
		w.VarInt(mapID)
	}
	if hasPostProc {
		w.VarInt(DataComponentMapPostProcessing)
		w.VarInt(postProc)
	}
}
