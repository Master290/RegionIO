package blockstate

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

//go:embed item_blocks.json
var itemBlocksJSON []byte

// itemToBlock maps an item's network ID to the default block state placed when
// that item is used. Built from the item registry crossed with block defaults
// (items whose name is a block). Items with no block (tools, food) are absent.
var itemToBlock map[int32]uint16

func init() {
	raw := make(map[string]int)
	if err := json.Unmarshal(itemBlocksJSON, &raw); err != nil {
		panic(fmt.Sprintf("blockstate: parsing item_blocks.json: %v", err))
	}
	itemToBlock = make(map[int32]uint16, len(raw))
	for k, v := range raw {
		id, err := strconv.Atoi(k)
		if err != nil {
			panic(fmt.Sprintf("blockstate: bad item id %q: %v", k, err))
		}
		itemToBlock[int32(id)] = uint16(v)
	}
}

// ItemToBlock returns the block state placed by an item, and whether the item
// is a placeable block.
func ItemToBlock(itemID int32) (uint16, bool) {
	s, ok := itemToBlock[itemID]
	return s, ok
}

// ItemStack represents one inventory slot's item and stack size.
type ItemStack struct {
	ItemID int32  // Network item ID (> 0 when resolved)
	ID     string // Canonical item resource identifier (e.g. "minecraft:stone")
	Count  int32  // Stack count (<= 0 means empty)
}

// NewItemStack constructs an ItemStack from a network item ID and count.
func NewItemStack(itemID int32, count int32) ItemStack {
	if itemID < 0 || count <= 0 {
		return ItemStack{}
	}
	return ItemStack{
		ItemID: itemID,
		ID:     ItemIDToName(itemID),
		Count:  count,
	}
}

// NewNamedItemStack constructs an ItemStack from an item identifier and count.
func NewNamedItemStack(id string, count int32) ItemStack {
	id = NormalizeItemName(id)
	if count <= 0 || id == "" || id == "minecraft:air" {
		return ItemStack{}
	}
	itemID, ok := ItemNameToID(id)
	if !ok {
		itemID = -1
	}
	return ItemStack{
		ItemID: itemID,
		ID:     id,
		Count:  count,
	}
}

// IsEmpty reports whether the stack holds no items.
func (s ItemStack) IsEmpty() bool {
	if s.Count <= 0 {
		return true
	}
	if s.ItemID < 0 && (s.ID == "" || s.ID == "minecraft:air") {
		return true
	}
	if s.ItemID == 0 && (s.ID == "" || s.ID == "minecraft:air") {
		return true
	}
	return false
}

// ResolvedID returns the canonical resource name for this stack.
func (s ItemStack) ResolvedID() string {
	if s.IsEmpty() {
		return "minecraft:air"
	}
	if s.ID != "" && s.ID != "minecraft:air" {
		return NormalizeItemName(s.ID)
	}
	return ItemIDToName(s.ItemID)
}

// ResolvedItemID returns the network item ID for this stack, or -1 if empty/unknown.
func (s ItemStack) ResolvedItemID() int32 {
	if s.IsEmpty() {
		return -1
	}
	if s.ItemID > 0 {
		return s.ItemID
	}
	if s.ID != "" {
		if id, ok := ItemNameToID(s.ID); ok {
			return id
		}
	}
	return s.ItemID
}

var (
	itemTableOnce sync.Once
	itemTableMu   sync.RWMutex
	itemIDToName  map[int32]string
	itemNameToID  map[string]int32
)

func buildItemTable() {
	stateByIDOnce.Do(buildStateTable)
	itemIDToName = make(map[int32]string, len(itemToBlock)+1)
	itemNameToID = make(map[string]int32, len(itemToBlock)+1)
	itemIDToName[0] = "minecraft:air"
	itemNameToID["minecraft:air"] = 0

	for itemID, blockState := range itemToBlock {
		st, ok := stateByID(blockState)
		if !ok || st.Name == "" {
			continue
		}
		itemIDToName[itemID] = st.Name
		if prev, exists := itemNameToID[st.Name]; !exists || itemID < prev {
			itemNameToID[st.Name] = itemID
		}
	}
}

// RegisterItems merges a map of canonical item names to network IDs into the
// item lookup table so non-block items (sticks, tools, ingots, food, etc.)
// resolve to their protocol item IDs.
func RegisterItems(items map[string]int32) {
	itemTableOnce.Do(buildItemTable)
	itemTableMu.Lock()
	defer itemTableMu.Unlock()
	for rawName, id := range items {
		name := NormalizeItemName(rawName)
		if name == "" || id < 0 {
			continue
		}
		itemIDToName[id] = name
		itemNameToID[name] = id
	}
}

// NormalizeItemName canonicalizes an item identifier (trimmed, lowercased,
// defaulted to the "minecraft:" namespace).
func NormalizeItemName(name string) string {
	name = strings.TrimSpace(strings.ToLower(name))
	if name == "" {
		return ""
	}
	if !strings.Contains(name, ":") {
		return "minecraft:" + name
	}
	return name
}

func normalizeItemName(name string) string { return NormalizeItemName(name) }

// ItemIDToName converts a network item ID into its resource location string.
func ItemIDToName(itemID int32) string {
	if itemID <= 0 {
		return "minecraft:air"
	}
	itemTableOnce.Do(buildItemTable)
	itemTableMu.RLock()
	name, ok := itemIDToName[itemID]
	itemTableMu.RUnlock()
	if ok {
		return name
	}
	return fmt.Sprintf("minecraft:item_%d", itemID)
}

// ItemNameByID is an alias for ItemIDToName.
func ItemNameByID(itemID int32) string {
	return ItemIDToName(itemID)
}

// ItemNameToID resolves an item resource location string to its network item ID.
func ItemNameToID(name string) (int32, bool) {
	name = NormalizeItemName(name)
	if name == "" || name == "minecraft:air" {
		return 0, false
	}
	itemTableOnce.Do(buildItemTable)
	itemTableMu.RLock()
	id, ok := itemNameToID[name]
	itemTableMu.RUnlock()
	if ok {
		return id, true
	}
	if strings.HasPrefix(name, "minecraft:item_") {
		raw := strings.TrimPrefix(name, "minecraft:item_")
		if parsed, err := strconv.ParseInt(raw, 10, 32); err == nil && parsed > 0 {
			return int32(parsed), true
		}
	}
	return -1, false
}
