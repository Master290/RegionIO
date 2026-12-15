package server

import (
	"errors"
	"fmt"
	"math"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

// Smithing Table menu and data component constants for Minecraft 26.1.2 (protocol 775).
const (
	// MenuTypeSmithing is BuiltInRegistries.MENU index 21 ("minecraft:smithing").
	MenuTypeSmithing int32 = 21

	SmithingSlotTemplate       = 0
	SmithingSlotBase           = 1
	SmithingSlotAddition       = 2
	SmithingSlotResult         = 3
	SmithingInputSlotCount     = 3
	SmithingContainerSlotCount = 4
	SmithingMenuSlotCount      = 40 // 4 smithing slots (0..3) + 27 main inventory (4..30) + 9 hotbar (31..39)

	// DataComponentDamageID is BuiltInRegistries.DATA_COMPONENT_TYPE index 3 ("minecraft:damage").
	DataComponentDamageID int32 = 3

	// DataComponentCustomNameID is BuiltInRegistries.DATA_COMPONENT_TYPE index 6 ("minecraft:custom_name").
	DataComponentCustomNameID int32 = 6

	// DataComponentEnchantmentsID is BuiltInRegistries.DATA_COMPONENT_TYPE index 13 ("minecraft:enchantments").
	DataComponentEnchantmentsID int32 = 13

	// DataComponentCanPlaceOnID is BuiltInRegistries.DATA_COMPONENT_TYPE index 14 ("minecraft:can_place_on").
	DataComponentCanPlaceOnID int32 = 14

	// DataComponentCanBreakID is BuiltInRegistries.DATA_COMPONENT_TYPE index 15 ("minecraft:can_break").
	DataComponentCanBreakID int32 = 15

	// DataComponentRepairCostID is BuiltInRegistries.DATA_COMPONENT_TYPE index 19 ("minecraft:repair_cost").
	DataComponentRepairCostID int32 = 19

	// DataComponentStoredEnchantmentsID is BuiltInRegistries.DATA_COMPONENT_TYPE index 42 ("minecraft:stored_enchantments").
	DataComponentStoredEnchantmentsID int32 = 42

	// DataComponentTrim is BuiltInRegistries.DATA_COMPONENT_TYPE index 56 ("minecraft:trim").
	DataComponentTrim int32 = 56

	SmithingTableBlockID = "minecraft:smithing_table"
)

// IsSmithingTableBlock reports whether state is a `minecraft:smithing_table` block.
func IsSmithingTableBlock(state uint16) bool {
	return world.BlockName(state) == SmithingTableBlockID
}

// Type aliases preserving backwards compatibility with internal/server and internal/network.
type (
	TrimPatternEntry  = recipes.TrimPatternEntry
	TrimMaterialEntry = recipes.TrimMaterialEntry
	ArmorTrim         = recipes.ArmorTrim
)

// AllTrimPatterns returns a copy of all 18 vanilla 26.1.2 trim pattern registry entries.
func AllTrimPatterns() []TrimPatternEntry { return recipes.AllTrimPatterns() }

// AllTrimMaterials returns a copy of all 11 vanilla 26.1.2 trim material registry entries.
func AllTrimMaterials() []TrimMaterialEntry { return recipes.AllTrimMaterials() }

// LookupTrimPattern finds a TrimPatternEntry by resource ID (e.g. "minecraft:silence" or "silence").
func LookupTrimPattern(id string) (TrimPatternEntry, bool) { return recipes.LookupTrimPattern(id) }

// LookupTrimPatternByIndex finds a TrimPatternEntry by its registry index (0..17).
func LookupTrimPatternByIndex(idx int32) (TrimPatternEntry, bool) {
	return recipes.LookupTrimPatternByIndex(idx)
}

// LookupTrimPatternByTemplateItem finds a TrimPatternEntry by its smithing template item ID.
func LookupTrimPatternByTemplateItem(itemID string) (TrimPatternEntry, bool) {
	return recipes.LookupTrimPatternByTemplateItem(itemID)
}

// LookupTrimMaterial finds a TrimMaterialEntry by resource ID (e.g. "minecraft:amethyst" or "amethyst").
func LookupTrimMaterial(id string) (TrimMaterialEntry, bool) { return recipes.LookupTrimMaterial(id) }

// LookupTrimMaterialByIndex finds a TrimMaterialEntry by its registry index (0..10).
func LookupTrimMaterialByIndex(idx int32) (TrimMaterialEntry, bool) {
	return recipes.LookupTrimMaterialByIndex(idx)
}

// LookupTrimMaterialByIngredientItem finds a TrimMaterialEntry by its addition ingredient item ID.
func LookupTrimMaterialByIngredientItem(itemID string) (TrimMaterialEntry, bool) {
	return recipes.LookupTrimMaterialByIngredientItem(itemID)
}

// EncodeArmorTrimComponent writes an ArmorTrim using the 26.1.2 network stream codec.
func EncodeArmorTrimComponent(w *protocol.Writer, trim ArmorTrim) error {
	return recipes.EncodeArmorTrimComponent(w, trim)
}

// EncodeArmorTrimPayload encodes an ArmorTrim into a byte slice using the 26.1.2 network stream codec.
func EncodeArmorTrimPayload(trim ArmorTrim) ([]byte, error) {
	return recipes.EncodeArmorTrimPayload(trim)
}

// DecodeArmorTrimComponent decodes an ArmorTrim from a protocol.Reader using the 26.1.2 network stream codec.
func DecodeArmorTrimComponent(r *protocol.Reader) (ArmorTrim, error) {
	return recipes.DecodeArmorTrimComponent(r)
}

// DecodeArmorTrimPayload decodes an ArmorTrim from raw bytes.
func DecodeArmorTrimPayload(raw []byte) (ArmorTrim, error) {
	return recipes.DecodeArmorTrimPayload(raw)
}

// WriteSlotWithArmorTrim writes a protocol 775 ItemStack slot with optional ItemMeta
// (damage, custom_name, enchantments/stored_enchantments, repair_cost) and `minecraft:trim` (component 56).
func WriteSlotWithArmorTrim(w *protocol.Writer, stack world.ItemStack, meta ItemMeta, trim ArmorTrim) {
	itemID := stack.ResolvedItemID()
	if stack.IsEmpty() || itemID <= 0 {
		w.VarInt(0)
		return
	}
	w.VarInt(stack.Count)
	w.VarInt(itemID)

	type rawComp struct {
		id   int32
		data []byte
	}
	var comps []rawComp

	if meta.Damage > 0 {
		cw := protocol.NewWriter(4)
		cw.VarInt(meta.Damage)
		comps = append(comps, rawComp{id: DataComponentDamageID, data: cw.Bytes()})
	}
	if meta.CustomName != "" {
		comps = append(comps, rawComp{id: DataComponentCustomNameID, data: TextComponent(meta.CustomName).MarshalNBT()})
	}
	if meta.HasEnchantments() {
		sorted := meta.SortedEnchantments()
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
		enchCompID := DataComponentEnchantmentsID
		if stack.ResolvedID() == "minecraft:enchanted_book" {
			enchCompID = DataComponentStoredEnchantmentsID
		}
		comps = append(comps, rawComp{id: enchCompID, data: cw.Bytes()})
	}
	if len(meta.CanPlaceOn) > 0 {
		comps = append(comps, rawComp{id: DataComponentCanPlaceOnID, data: EncodeAdventurePredicatePayload(meta.CanPlaceOn)})
	}
	if len(meta.CanBreak) > 0 {
		comps = append(comps, rawComp{id: DataComponentCanBreakID, data: EncodeAdventurePredicatePayload(meta.CanBreak)})
	}
	if meta.RepairCost > 0 {
		cw := protocol.NewWriter(4)
		cw.VarInt(meta.RepairCost)
		comps = append(comps, rawComp{id: DataComponentRepairCostID, data: cw.Bytes()})
	}
	if trim.IsValid() {
		if trimBytes, err := EncodeArmorTrimPayload(trim); err == nil {
			comps = append(comps, rawComp{id: DataComponentTrim, data: trimBytes})
		}
	}

	w.VarInt(int32(len(comps)))
	w.VarInt(0) // 0 removed components
	for _, c := range comps {
		w.VarInt(c.id)
		w.Raw(c.data)
	}
}

// EncodeSlotWithArmorTrim encodes a Slot (stack + ItemMeta + `minecraft:trim` component 56) into a byte slice.
func EncodeSlotWithArmorTrim(stack world.ItemStack, meta ItemMeta, trim ArmorTrim) []byte {
	w := protocol.NewWriter(32)
	WriteSlotWithArmorTrim(w, stack, meta, trim)
	return w.Bytes()
}

// ReadSlotWithArmorTrim decodes a protocol 775 Slot written by WriteSlotWithArmorTrim.
func ReadSlotWithArmorTrim(r *protocol.Reader) (world.ItemStack, ItemMeta, ArmorTrim, error) {
	count, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
	}
	if count <= 0 {
		return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, nil
	}
	itemID, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
	}
	stack := world.NewItemStack(itemID, count)

	addedCount, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
	}
	removedCount, err := r.VarInt()
	if err != nil {
		return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
	}

	var meta ItemMeta
	var trim ArmorTrim
	reg := DefaultEnchantmentRegistry()
	byIdx := make(map[int]string, len(reg.defs))
	for _, d := range reg.defs {
		byIdx[d.RegistryIndex] = d.ID
	}

	for i := int32(0); i < addedCount; i++ {
		compID, err := r.VarInt()
		if err != nil {
			return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
		}
		switch compID {
		case DataComponentDamageID:
			dmg, err := r.VarInt()
			if err != nil {
				return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
			}
			meta.Damage = dmg
		case DataComponentCustomNameID:
			chatComp, err := ReadChatComponentNBT(r)
			if err != nil {
				return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
			}
			meta.CustomName = chatComp.PlainText()
		case DataComponentEnchantmentsID, DataComponentStoredEnchantmentsID:
			enchCount, err := r.VarInt()
			if err != nil {
				return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
			}
			for j := int32(0); j < enchCount; j++ {
				eIdx, err := r.VarInt()
				if err != nil {
					return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
				}
				lvl, err := r.VarInt()
				if err != nil {
					return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
				}
				if id, ok := byIdx[int(eIdx)]; ok && lvl > 0 {
					meta.SetEnchantment(id, int(lvl))
				}
			}
		case DataComponentRepairCostID:
			rc, err := r.VarInt()
			if err != nil {
				return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
			}
			meta.RepairCost = rc
		case DataComponentCanPlaceOnID:
			entries, err := DecodeAdventurePredicatePayload(r)
			if err != nil {
				return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
			}
			meta.CanPlaceOn = entries
		case DataComponentCanBreakID:
			entries, err := DecodeAdventurePredicatePayload(r)
			if err != nil {
				return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
			}
			meta.CanBreak = entries
		case DataComponentTrim:
			t, err := DecodeArmorTrimComponent(r)
			if err != nil {
				return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
			}
			trim = t
		default:
			return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, fmt.Errorf("smithing: unsupported slot component ID %d", compID)
		}
	}
	for i := int32(0); i < removedCount; i++ {
		if _, err := r.VarInt(); err != nil {
			return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
		}
	}
	return stack, meta, trim, nil
}

// DecodeSlotWithArmorTrim decodes a Slot byte slice produced by EncodeSlotWithArmorTrim.
func DecodeSlotWithArmorTrim(raw []byte) (world.ItemStack, ItemMeta, ArmorTrim, error) {
	return ReadSlotWithArmorTrim(protocol.NewReader(raw))
}

// ArmorTrimToNBT serializes an ArmorTrim to its vanilla NBT compound representation
// (`{material: "minecraft:...", pattern: "minecraft:..."}`).
func ArmorTrimToNBT(trim ArmorTrim) *nbt.Compound {
	return recipes.ArmorTrimToNBT(trim)
}

// ArmorTrimFromNBT parses an ArmorTrim from a vanilla `minecraft:trim` NBT compound.
func ArmorTrimFromNBT(c *nbt.Compound) (ArmorTrim, bool) {
	return recipes.ArmorTrimFromNBT(c)
}

// Per-player ArmorTrim tracking (keyed by PlayerSession pointer).
type playerArmorTrimState struct {
	mu      sync.RWMutex
	slots   map[int]ArmorTrim
	carried ArmorTrim
	// Open Smithing Table input slot metadata & trims while a Smithing window is open.
	smithingInputMeta [SmithingInputSlotCount]ItemMeta
	smithingInputTrim [SmithingInputSlotCount]ArmorTrim
}

var (
	playerArmorTrimMu sync.Mutex
	playerArmorTrims  = make(map[*PlayerSession]*playerArmorTrimState)
)

func getPlayerArmorTrimState(session *PlayerSession) *playerArmorTrimState {
	if session == nil {
		return nil
	}
	playerArmorTrimMu.Lock()
	defer playerArmorTrimMu.Unlock()
	st, ok := playerArmorTrims[session]
	if !ok {
		st = &playerArmorTrimState{
			slots: make(map[int]ArmorTrim),
		}
		playerArmorTrims[session] = st
	}
	return st
}

// GetSlotArmorTrim returns the ArmorTrim stored on player inventory slot `slot` (0..45).
func GetSlotArmorTrim(session *PlayerSession, slot int) (ArmorTrim, bool) {
	st := getPlayerArmorTrimState(session)
	if st == nil {
		return ArmorTrim{}, false
	}
	st.mu.RLock()
	defer st.mu.RUnlock()
	t, ok := st.slots[slot]
	if !ok || !t.IsValid() {
		return ArmorTrim{}, false
	}
	return t, true
}

// SetSlotArmorTrim sets or clears the ArmorTrim stored on player inventory slot `slot` (0..45).
func SetSlotArmorTrim(session *PlayerSession, slot int, trim ArmorTrim) {
	st := getPlayerArmorTrimState(session)
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if !trim.IsValid() {
		delete(st.slots, slot)
		return
	}
	st.slots[slot] = ArmorTrim{
		Material: canonicalResourceName(trim.Material),
		Pattern:  canonicalResourceName(trim.Pattern),
	}
}

// ClearSlotArmorTrim removes any ArmorTrim stored on player inventory slot `slot`.
func ClearSlotArmorTrim(session *PlayerSession, slot int) {
	SetSlotArmorTrim(session, slot, ArmorTrim{})
}

// GetCarriedArmorTrim returns the ArmorTrim on the player's cursor stack.
func GetCarriedArmorTrim(session *PlayerSession) (ArmorTrim, bool) {
	st := getPlayerArmorTrimState(session)
	if st == nil {
		return ArmorTrim{}, false
	}
	st.mu.RLock()
	defer st.mu.RUnlock()
	if !st.carried.IsValid() {
		return ArmorTrim{}, false
	}
	return st.carried, true
}

// SetCarriedArmorTrim sets or clears the ArmorTrim on the player's cursor stack.
func SetCarriedArmorTrim(session *PlayerSession, trim ArmorTrim) {
	st := getPlayerArmorTrimState(session)
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if !trim.IsValid() {
		st.carried = ArmorTrim{}
		return
	}
	st.carried = ArmorTrim{
		Material: canonicalResourceName(trim.Material),
		Pattern:  canonicalResourceName(trim.Pattern),
	}
}

// Type aliases preserving backwards compatibility with internal/server and internal/network.
type (
	SmithingTransformRecipe = recipes.SmithingTransformRecipe
	SmithingTrimRecipe      = recipes.SmithingTrimRecipe
	SmithingBook            = recipes.SmithingBook
)

// SmithingEvaluation holds the computed output of a Smithing Table recipe match.
type SmithingEvaluation struct {
	RecipeName string
	IsTrim     bool
	Result     world.ItemStack
	ResultMeta ItemMeta
	ResultTrim ArmorTrim
}

// DefaultSmithingBook returns the singleton SmithingBook loaded from the
// embedded vanilla 26.1.2 datapack archive.
func DefaultSmithingBook() *SmithingBook {
	return recipes.DefaultSmithingBook()
}

// LoadSmithingBookFromZip parses all `minecraft:smithing_transform` and
// `minecraft:smithing_trim` recipes from a zip archive structured like the
// vanilla 26.1.2 datapack.
func LoadSmithingBookFromZip(zipBytes []byte) (*SmithingBook, error) {
	return recipes.LoadSmithingBookFromZip(zipBytes)
}

// EvaluateSmithingResult evaluates (template, base, addition) using DefaultSmithingBook,
// preserving ItemMeta on the output stack.
func EvaluateSmithingResult(template, base, addition world.ItemStack, baseMeta ItemMeta, baseTrim ArmorTrim) (SmithingEvaluation, bool) {
	match, ok := DefaultSmithingBook().Match(template, base, addition, baseTrim)
	if !ok {
		return SmithingEvaluation{}, false
	}
	return SmithingEvaluation{
		RecipeName: match.RecipeName,
		IsTrim:     match.IsTrim,
		Result:     match.Result,
		ResultMeta: baseMeta.Clone(),
		ResultTrim: match.ResultTrim,
	}, true
}

// OpenSmithingTable opens the Smithing Table screen (MenuTypeSmithing = 21) for
// session at block position (bx, by, bz) and sends PlayOpenScreen and
// PlayContainerSetContent.
func (s *Server) OpenSmithingTable(session *PlayerSession, bx, by, bz int) (int32, error) {
	if s == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	if session.IsDead() {
		return 0, errors.New("server: dead player cannot open smithing table")
	}

	_ = s.CloseSmithingContainer(session, 0, false)

	st := getPlayerArmorTrimState(session)
	if st != nil {
		st.mu.Lock()
		st.smithingInputMeta = [SmithingInputSlotCount]ItemMeta{}
		st.smithingInputTrim = [SmithingInputSlotCount]ArmorTrim{}
		st.mu.Unlock()
	}

	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	tr.open = &OpenContainerState{
		ContainerID: cid,
		MenuType:    MenuTypeSmithing,
		BlockX:      bx,
		BlockY:      by,
		BlockZ:      bz,
	}
	tr.mu.Unlock()

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreen(cid, MenuTypeSmithing, "Upgrade Gear")); err != nil {
			return cid, err
		}
		if err := s.syncSmithingContainer(session); err != nil {
			return cid, err
		}
	}
	return cid, nil
}

// CloseSmithingContainer returns any items in the Smithing Table input slots (0..2)
// and cursor back to session's inventory (preserving ItemMeta and ArmorTrim) and
// closes the window.
func (s *Server) CloseSmithingContainer(session *PlayerSession, containerID int32, notifyClient bool) error {
	if s == nil || session == nil {
		return nil
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	if tr.open == nil || tr.open.MenuType != MenuTypeSmithing ||
		(containerID != 0 && tr.open.ContainerID != containerID) {
		tr.mu.Unlock()
		return s.CloseContainer(session, containerID, notifyClient)
	}
	var inputs [SmithingInputSlotCount]world.ItemStack
	for i := 0; i < SmithingInputSlotCount; i++ {
		inputs[i] = tr.open.Crafting[i]
		tr.open.Crafting[i] = world.ItemStack{}
	}
	tr.open.Result = world.ItemStack{}
	tr.mu.Unlock()

	var inputMeta [SmithingInputSlotCount]ItemMeta
	var inputTrim [SmithingInputSlotCount]ArmorTrim
	if st := getPlayerArmorTrimState(session); st != nil {
		st.mu.Lock()
		inputMeta = st.smithingInputMeta
		inputTrim = st.smithingInputTrim
		st.smithingInputMeta = [SmithingInputSlotCount]ItemMeta{}
		st.smithingInputTrim = [SmithingInputSlotCount]ArmorTrim{}
		st.mu.Unlock()
	}

	snap := session.Snapshot()
	for i := 0; i < SmithingInputSlotCount; i++ {
		st := inputs[i]
		if st.IsEmpty() {
			continue
		}
		placed := returnStackWithMetaAndTrimToInventory(session, st, inputMeta[i], inputTrim[i])
		if rem := st.Count - placed; rem > 0 {
			_, _ = s.SpawnItemEntityInDimension(snap.Dimension, snap.X, snap.Y+0.25, snap.Z, world.NewItemStack(st.ResolvedItemID(), rem))
		}
	}

	return s.CloseContainer(session, containerID, notifyClient)
}

func returnStackWithMetaAndTrimToInventory(session *PlayerSession, stack world.ItemStack, meta ItemMeta, trim ArmorTrim) int32 {
	if session == nil || stack.IsEmpty() {
		return 0
	}
	// If the item has custom metadata or an armor trim, place it into an empty slot so we can attach its metadata/trim.
	if !meta.IsEmpty() || trim.IsValid() {
		inv := session.Inventory()
		// Prefer hotbar (36..44), then main inventory (9..35).
		order := make([]int, 0, 36)
		for i := 36; i < 45; i++ {
			order = append(order, i)
		}
		for i := 9; i < 36; i++ {
			order = append(order, i)
		}
		for _, idx := range order {
			if inv[idx].IsEmpty() {
				session.SetInventorySlot(idx, stack)
				if !meta.IsEmpty() {
					SetSlotItemMeta(session, idx, meta)
				}
				if trim.IsValid() {
					SetSlotArmorTrim(session, idx, trim)
				}
				return stack.Count
			}
		}
	}
	added, _ := session.AddItemToInventory(stack)
	return added
}

// HandleSmithingClick processes a ServerboundContainerClickPacket on an open
// Smithing Table window (MenuTypeSmithing = 21).
func (s *Server) HandleSmithingClick(session *PlayerSession, click ContainerClick) error {
	if s == nil || session == nil || session.IsDead() {
		return nil
	}

	tr := getContainerTracker(session)
	tr.mu.Lock()
	if tr.open == nil || tr.open.MenuType != MenuTypeSmithing ||
		(click.ContainerID != 0 && tr.open.ContainerID != click.ContainerID) {
		tr.mu.Unlock()
		return nil
	}

	slot := int(click.Slot)
	mode := click.Mode
	button := click.Button

	// Drop cursor outside window (-999).
	if slot == -999 && mode == ContainerInputPickup {
		if !tr.carried.IsEmpty() {
			dropCount := tr.carried.Count
			if button == 1 {
				dropCount = 1
			}
			dropStack := world.NewItemStack(tr.carried.ResolvedItemID(), dropCount)
			rem := tr.carried.Count - dropCount
			if rem <= 0 {
				tr.carried = world.ItemStack{}
				SetCarriedItemMeta(session, ItemMeta{})
				SetCarriedArmorTrim(session, ArmorTrim{})
			} else {
				tr.carried = world.NewItemStack(tr.carried.ResolvedItemID(), rem)
			}
			tr.mu.Unlock()
			snap := session.Snapshot()
			_, _ = s.SpawnItemEntityInDimension(snap.Dimension, snap.X, snap.Y+0.25, snap.Z, dropStack)
			return s.syncSmithingContainer(session)
		}
		tr.mu.Unlock()
		return nil
	}

	if slot < 0 || slot >= SmithingMenuSlotCount {
		tr.mu.Unlock()
		return nil
	}

	var inputs [SmithingInputSlotCount]world.ItemStack
	for i := 0; i < SmithingInputSlotCount; i++ {
		inputs[i] = tr.open.Crafting[i]
	}

	trimState := getPlayerArmorTrimState(session)
	var inputMeta [SmithingInputSlotCount]ItemMeta
	var inputTrim [SmithingInputSlotCount]ArmorTrim
	if trimState != nil {
		trimState.mu.RLock()
		for i := 0; i < SmithingInputSlotCount; i++ {
			inputMeta[i] = trimState.smithingInputMeta[i].Clone()
			inputTrim[i] = trimState.smithingInputTrim[i]
		}
		trimState.mu.RUnlock()
	}

	eval, hasResult := EvaluateSmithingResult(
		inputs[SmithingSlotTemplate],
		inputs[SmithingSlotBase],
		inputs[SmithingSlotAddition],
		inputMeta[SmithingSlotBase],
		inputTrim[SmithingSlotBase],
	)
	if hasResult {
		tr.open.Result = eval.Result
	} else {
		tr.open.Result = world.ItemStack{}
	}

	slots := s.buildSmithingMenuSlots(session, inputs, tr.open.Result)
	slotMeta := make([]ItemMeta, SmithingMenuSlotCount)
	slotTrim := make([]ArmorTrim, SmithingMenuSlotCount)
	for i := 0; i < SmithingInputSlotCount; i++ {
		slotMeta[i] = inputMeta[i].Clone()
		slotTrim[i] = inputTrim[i]
	}
	if hasResult {
		slotMeta[SmithingSlotResult] = eval.ResultMeta.Clone()
		slotTrim[SmithingSlotResult] = eval.ResultTrim
	}
	for i := 0; i < 27; i++ {
		slotMeta[4+i] = GetSlotItemMeta(session, 9+i)
		if t, ok := GetSlotArmorTrim(session, 9+i); ok {
			slotTrim[4+i] = t
		}
	}
	for i := 0; i < 9; i++ {
		slotMeta[31+i] = GetSlotItemMeta(session, 36+i)
		if t, ok := GetSlotArmorTrim(session, 36+i); ok {
			slotTrim[31+i] = t
		}
	}

	tookResult := false
	var craftedStack world.ItemStack
	bx, by, bz := tr.open.BlockX, tr.open.BlockY, tr.open.BlockZ

	if slot == SmithingSlotResult {
		if !hasResult || eval.Result.IsEmpty() {
			tr.mu.Unlock()
			return s.syncSmithingContainer(session)
		}

		switch mode {
		case ContainerInputPickup:
			canTake := false
			carriedTrim, _ := GetCarriedArmorTrim(session)
			if tr.carried.IsEmpty() {
				tr.carried = eval.Result
				SetCarriedItemMeta(session, eval.ResultMeta)
				SetCarriedArmorTrim(session, eval.ResultTrim)
				canTake = true
			} else if tr.carried.ResolvedItemID() == eval.Result.ResolvedItemID() &&
				GetCarriedItemMeta(session).IsEmpty() &&
				eval.ResultMeta.IsEmpty() &&
				!carriedTrim.IsValid() &&
				!eval.ResultTrim.IsValid() &&
				tr.carried.Count+eval.Result.Count <= MaxItemStackSize {
				tr.carried = world.NewItemStack(eval.Result.ResolvedItemID(), tr.carried.Count+eval.Result.Count)
				canTake = true
			}
			if canTake {
				consumeSmithingInputs(slots, slotMeta, slotTrim)
				tookResult = true
				craftedStack = eval.Result
			}

		case ContainerInputQuickMove:
			placed := placeSmithingResultInMenuSlots(slots, slotMeta, slotTrim, eval.Result, eval.ResultMeta, eval.ResultTrim)
			if placed {
				consumeSmithingInputs(slots, slotMeta, slotTrim)
				tookResult = true
				craftedStack = eval.Result
			}
		}
	} else {
		switch mode {
		case ContainerInputPickup:
			carriedMeta := GetCarriedItemMeta(session)
			carriedTrim, _ := GetCarriedArmorTrim(session)
			prevSlotStack := slots[slot]
			prevSlotMeta := slotMeta[slot].Clone()
			prevSlotTrim := slotTrim[slot]

			nextSlotStack, nextCarriedStack := applyPickupSlot(prevSlotStack, tr.carried, button)
			slots[slot] = nextSlotStack
			tr.carried = nextCarriedStack

			// Update metadata & trim when swapping or placing/picking up stacks.
			if prevSlotStack.IsEmpty() && !nextSlotStack.IsEmpty() {
				slotMeta[slot] = carriedMeta.Clone()
				slotTrim[slot] = carriedTrim
				if nextCarriedStack.IsEmpty() {
					SetCarriedItemMeta(session, ItemMeta{})
					SetCarriedArmorTrim(session, ArmorTrim{})
				}
			} else if !prevSlotStack.IsEmpty() && nextSlotStack.IsEmpty() {
				SetCarriedItemMeta(session, prevSlotMeta)
				SetCarriedArmorTrim(session, prevSlotTrim)
				slotMeta[slot] = ItemMeta{}
				slotTrim[slot] = ArmorTrim{}
			} else if !prevSlotStack.IsEmpty() && !nextSlotStack.IsEmpty() &&
				prevSlotStack.ResolvedItemID() != nextSlotStack.ResolvedItemID() {
				slotMeta[slot] = carriedMeta.Clone()
				slotTrim[slot] = carriedTrim
				SetCarriedItemMeta(session, prevSlotMeta)
				SetCarriedArmorTrim(session, prevSlotTrim)
			}

		case ContainerInputQuickMove:
			if slot >= 0 && slot < SmithingInputSlotCount {
				moveSmithingSlotToSlice(slots, slotMeta, slotTrim, slot, 31, 40)
				moveSmithingSlotToSlice(slots, slotMeta, slotTrim, slot, 4, 31)
			} else if slot >= 4 {
				clicked := slots[slot]
				book := DefaultSmithingBook()
				switch {
				case book.IsTemplateItem(clicked) && canMergeIntoSmithingSlot(slots, slotMeta, slotTrim, slot, SmithingSlotTemplate):
					moveSmithingSlotToSlice(slots, slotMeta, slotTrim, slot, SmithingSlotTemplate, SmithingSlotTemplate+1)
				case book.IsBaseItem(clicked) && canMergeIntoSmithingSlot(slots, slotMeta, slotTrim, slot, SmithingSlotBase):
					moveSmithingSlotToSlice(slots, slotMeta, slotTrim, slot, SmithingSlotBase, SmithingSlotBase+1)
				case book.IsAdditionItem(clicked) && canMergeIntoSmithingSlot(slots, slotMeta, slotTrim, slot, SmithingSlotAddition):
					moveSmithingSlotToSlice(slots, slotMeta, slotTrim, slot, SmithingSlotAddition, SmithingSlotAddition+1)
				case slot >= 4 && slot < 31:
					moveSmithingSlotToSlice(slots, slotMeta, slotTrim, slot, 31, 40)
				case slot >= 31 && slot < 40:
					moveSmithingSlotToSlice(slots, slotMeta, slotTrim, slot, 4, 31)
				}
			}

		case ContainerInputSwap:
			if button >= 0 && button < 9 {
				hotbarIdx := 31 + int(button)
				slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
				slotMeta[slot], slotMeta[hotbarIdx] = slotMeta[hotbarIdx], slotMeta[slot]
				slotTrim[slot], slotTrim[hotbarIdx] = slotTrim[hotbarIdx], slotTrim[slot]
			} else if button == 40 {
				offStack := session.InventorySlot(OffHandContainerSlot)
				offMeta := GetSlotItemMeta(session, OffHandContainerSlot)
				offTrim, _ := GetSlotArmorTrim(session, OffHandContainerSlot)
				slots[slot], offStack = offStack, slots[slot]
				slotMeta[slot], offMeta = offMeta, slotMeta[slot]
				slotTrim[slot], offTrim = offTrim, slotTrim[slot]
				session.SetInventorySlot(OffHandContainerSlot, offStack)
				if offStack.IsEmpty() {
					SetSlotItemMeta(session, OffHandContainerSlot, ItemMeta{})
					ClearSlotArmorTrim(session, OffHandContainerSlot)
				} else {
					SetSlotItemMeta(session, OffHandContainerSlot, offMeta)
					SetSlotArmorTrim(session, OffHandContainerSlot, offTrim)
				}
			}

		case ContainerInputClone:
			if session.Snapshot().GameMode == GameModeCreative && tr.carried.IsEmpty() && !slots[slot].IsEmpty() {
				maxSt := MaxItemStackSize
				if MaxItemDurability(slots[slot].ResolvedID()) > 0 || slots[slot].ResolvedID() == "minecraft:enchanted_book" {
					maxSt = 1
				}
				tr.carried = world.NewItemStack(slots[slot].ResolvedItemID(), maxSt)
				SetCarriedItemMeta(session, slotMeta[slot].Clone())
				SetCarriedArmorTrim(session, slotTrim[slot])
			}

		case ContainerInputThrow:
			if !slots[slot].IsEmpty() {
				dropCount := int32(1)
				if button == 1 {
					dropCount = slots[slot].Count
				}
				dropStack := world.NewItemStack(slots[slot].ResolvedItemID(), dropCount)
				rem := slots[slot].Count - dropCount
				if rem <= 0 {
					slots[slot] = world.ItemStack{}
					slotMeta[slot] = ItemMeta{}
					slotTrim[slot] = ArmorTrim{}
				} else {
					slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), rem)
				}
				snap := session.Snapshot()
				_, _ = s.SpawnItemEntityInDimension(snap.Dimension, snap.X, snap.Y+0.25, snap.Z, dropStack)
			}

		case ContainerInputPickupAll:
			if GetCarriedItemMeta(session).IsEmpty() {
				applyPickupAllSlice(slots, &tr.carried, 0)
			}
		}
	}

	// Write back player inventory slots (4..30 -> 9..35, 31..39 -> 36..44) along with ItemMeta and ArmorTrim.
	for i := 0; i < 27; i++ {
		invIdx := 9 + i
		menuIdx := 4 + i
		session.SetInventorySlot(invIdx, slots[menuIdx])
		if slots[menuIdx].IsEmpty() {
			SetSlotItemMeta(session, invIdx, ItemMeta{})
			ClearSlotArmorTrim(session, invIdx)
		} else {
			SetSlotItemMeta(session, invIdx, slotMeta[menuIdx])
			SetSlotArmorTrim(session, invIdx, slotTrim[menuIdx])
		}
	}
	for i := 0; i < 9; i++ {
		invIdx := 36 + i
		menuIdx := 31 + i
		session.SetInventorySlot(invIdx, slots[menuIdx])
		if slots[menuIdx].IsEmpty() {
			SetSlotItemMeta(session, invIdx, ItemMeta{})
			ClearSlotArmorTrim(session, invIdx)
		} else {
			SetSlotItemMeta(session, invIdx, slotMeta[menuIdx])
			SetSlotArmorTrim(session, invIdx, slotTrim[menuIdx])
		}
	}

	// Persist Smithing input slots (0..2) and their metadata/trims.
	for i := 0; i < SmithingInputSlotCount; i++ {
		tr.open.Crafting[i] = slots[i]
		if slots[i].IsEmpty() {
			slotMeta[i] = ItemMeta{}
			slotTrim[i] = ArmorTrim{}
		}
	}
	if trimState != nil {
		trimState.mu.Lock()
		for i := 0; i < SmithingInputSlotCount; i++ {
			trimState.smithingInputMeta[i] = slotMeta[i].Clone()
			trimState.smithingInputTrim[i] = slotTrim[i]
		}
		trimState.mu.Unlock()
	}

	nextEval, nextOK := EvaluateSmithingResult(
		slots[SmithingSlotTemplate],
		slots[SmithingSlotBase],
		slots[SmithingSlotAddition],
		slotMeta[SmithingSlotBase],
		slotTrim[SmithingSlotBase],
	)
	if nextOK {
		tr.open.Result = nextEval.Result
	} else {
		tr.open.Result = world.ItemStack{}
	}
	tr.mu.Unlock()

	if tookResult {
		snap := session.Snapshot()
		dim := world.NormalizeDimension(snap.Dimension)
		fx, fy, fz := float64(bx)+0.5, float64(by)+0.5, float64(bz)+0.5
		if bx == 0 && by == 0 && bz == 0 {
			fx, fy, fz = snap.X, snap.Y, snap.Z
		}
		cx := int32(int(math.Floor(fx)) >> 4)
		cz := int32(int(math.Floor(fz)) >> 4)
		s.BroadcastDimensionChunk(dim, cx, cz, PlaySoundPacketID,
			EncodeSoundPacket("minecraft:block.smithing_table.use", SoundSourceBlocks, fx, fy, fz, 1.0, 1.0, 0))
		if !craftedStack.IsEmpty() {
			s.TriggerRecipeCrafted(session, craftedStack)
		}
	}

	return s.syncSmithingContainer(session)
}

func consumeSmithingInputs(slots []world.ItemStack, slotMeta []ItemMeta, slotTrim []ArmorTrim) {
	for i := 0; i < SmithingInputSlotCount; i++ {
		if slots[i].IsEmpty() {
			continue
		}
		rem := slots[i].Count - 1
		if rem <= 0 {
			slots[i] = world.ItemStack{}
			slotMeta[i] = ItemMeta{}
			slotTrim[i] = ArmorTrim{}
		} else {
			slots[i] = world.NewItemStack(slots[i].ResolvedItemID(), rem)
		}
	}
}

func canMergeIntoSmithingSlot(slots []world.ItemStack, slotMeta []ItemMeta, slotTrim []ArmorTrim, srcIdx, dstIdx int) bool {
	src := slots[srcIdx]
	if src.IsEmpty() {
		return false
	}
	dst := slots[dstIdx]
	if dst.IsEmpty() {
		return true
	}
	return dst.ResolvedItemID() == src.ResolvedItemID() &&
		dst.Count < MaxItemStackSize &&
		slotMeta[srcIdx].IsEmpty() &&
		slotMeta[dstIdx].IsEmpty() &&
		!slotTrim[srcIdx].IsValid() &&
		!slotTrim[dstIdx].IsValid()
}

func moveSmithingSlotToSlice(slots []world.ItemStack, slotMeta []ItemMeta, slotTrim []ArmorTrim, srcIdx, start, end int) {
	src := slots[srcIdx]
	if src.IsEmpty() {
		return
	}
	srcMeta := slotMeta[srcIdx].Clone()
	srcTrim := slotTrim[srcIdx]

	// If stack has no custom metadata or trim, first try merging with existing stacks.
	if srcMeta.IsEmpty() && !srcTrim.IsValid() {
		for i := start; i < end && !src.IsEmpty(); i++ {
			if !slots[i].IsEmpty() &&
				slots[i].ResolvedItemID() == src.ResolvedItemID() &&
				slotMeta[i].IsEmpty() &&
				!slotTrim[i].IsValid() &&
				slots[i].Count < MaxItemStackSize {
				space := MaxItemStackSize - slots[i].Count
				move := src.Count
				if move > space {
					move = space
				}
				slots[i] = world.NewItemStack(slots[i].ResolvedItemID(), slots[i].Count+move)
				src.Count -= move
				if src.Count <= 0 {
					src = world.ItemStack{}
				}
			}
		}
	}

	// Place remaining into first empty slot.
	for i := start; i < end && !src.IsEmpty(); i++ {
		if slots[i].IsEmpty() {
			slots[i] = src
			slotMeta[i] = srcMeta.Clone()
			slotTrim[i] = srcTrim
			src = world.ItemStack{}
			srcMeta = ItemMeta{}
			srcTrim = ArmorTrim{}
			break
		}
	}

	slots[srcIdx] = src
	if src.IsEmpty() {
		slotMeta[srcIdx] = ItemMeta{}
		slotTrim[srcIdx] = ArmorTrim{}
	}
}

func placeSmithingResultInMenuSlots(slots []world.ItemStack, slotMeta []ItemMeta, slotTrim []ArmorTrim, res world.ItemStack, resMeta ItemMeta, resTrim ArmorTrim) bool {
	if res.IsEmpty() {
		return false
	}
	// Check hotbar (31..40) then main inventory (4..31) for an empty slot if metadata/trim is present.
	ranges := [][2]int{{31, 40}, {4, 31}}
	if resMeta.IsEmpty() && !resTrim.IsValid() {
		for _, rg := range ranges {
			for i := rg[0]; i < rg[1]; i++ {
				if !slots[i].IsEmpty() &&
					slots[i].ResolvedItemID() == res.ResolvedItemID() &&
					slotMeta[i].IsEmpty() &&
					!slotTrim[i].IsValid() &&
					slots[i].Count+res.Count <= MaxItemStackSize {
					slots[i] = world.NewItemStack(res.ResolvedItemID(), slots[i].Count+res.Count)
					return true
				}
			}
		}
	}
	for _, rg := range ranges {
		for i := rg[0]; i < rg[1]; i++ {
			if slots[i].IsEmpty() {
				slots[i] = res
				slotMeta[i] = resMeta.Clone()
				slotTrim[i] = resTrim
				return true
			}
		}
	}
	return false
}

func (s *Server) buildSmithingMenuSlots(session *PlayerSession, inputs [SmithingInputSlotCount]world.ItemStack, result world.ItemStack) []world.ItemStack {
	inv := session.Inventory()
	slots := make([]world.ItemStack, SmithingMenuSlotCount)
	slots[SmithingSlotTemplate] = inputs[SmithingSlotTemplate]
	slots[SmithingSlotBase] = inputs[SmithingSlotBase]
	slots[SmithingSlotAddition] = inputs[SmithingSlotAddition]
	slots[SmithingSlotResult] = result
	copy(slots[4:31], inv[9:36])
	copy(slots[31:40], inv[36:45])
	return slots
}

func (s *Server) syncSmithingContainer(session *PlayerSession) error {
	if s == nil || session == nil || session.send == nil {
		return nil
	}
	tr := getContainerTracker(session)
	tr.mu.Lock()
	if tr.open == nil || tr.open.MenuType != MenuTypeSmithing {
		tr.mu.Unlock()
		return nil
	}
	cid := tr.open.ContainerID
	var inputs [SmithingInputSlotCount]world.ItemStack
	for i := 0; i < SmithingInputSlotCount; i++ {
		inputs[i] = tr.open.Crafting[i]
	}
	result := tr.open.Result
	carried := tr.carried
	tr.mu.Unlock()

	var inputMeta [SmithingInputSlotCount]ItemMeta
	var inputTrim [SmithingInputSlotCount]ArmorTrim
	if st := getPlayerArmorTrimState(session); st != nil {
		st.mu.RLock()
		for i := 0; i < SmithingInputSlotCount; i++ {
			inputMeta[i] = st.smithingInputMeta[i].Clone()
			inputTrim[i] = st.smithingInputTrim[i]
		}
		st.mu.RUnlock()
	}

	eval, hasResult := EvaluateSmithingResult(
		inputs[SmithingSlotTemplate],
		inputs[SmithingSlotBase],
		inputs[SmithingSlotAddition],
		inputMeta[SmithingSlotBase],
		inputTrim[SmithingSlotBase],
	)
	if hasResult {
		result = eval.Result
	}

	slots := s.buildSmithingMenuSlots(session, inputs, result)
	stateID := session.NextContainerStateID()

	// Encode container content including ItemMeta and ArmorTrim components on any slot or cursor item.
	w := protocol.NewWriter(32 + len(slots)*12)
	w.VarInt(cid)
	w.VarInt(stateID)
	w.VarInt(int32(len(slots)))
	for i, st := range slots {
		var meta ItemMeta
		var trim ArmorTrim
		switch {
		case i >= 0 && i < SmithingInputSlotCount:
			meta = inputMeta[i]
			trim = inputTrim[i]
		case i == SmithingSlotResult && hasResult:
			meta = eval.ResultMeta
			trim = eval.ResultTrim
		case i >= 4 && i < 31:
			meta = GetSlotItemMeta(session, 9+(i-4))
			trim, _ = GetSlotArmorTrim(session, 9+(i-4))
		case i >= 31 && i < 40:
			meta = GetSlotItemMeta(session, 36+(i-31))
			trim, _ = GetSlotArmorTrim(session, 36+(i-31))
		}
		WriteSlotWithArmorTrim(w, st, meta, trim)
	}
	carriedMeta := GetCarriedItemMeta(session)
	carriedTrim, _ := GetCarriedArmorTrim(session)
	WriteSlotWithArmorTrim(w, carried, carriedMeta, carriedTrim)

	return session.send(protocol.PlayContainerSetContent, w.Bytes())
}
