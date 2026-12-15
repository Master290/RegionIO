package itemmeta

import (
	"fmt"

	"regionio/internal/protocol"
	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

// ArmorTrim, TrimPatternEntry, and TrimMaterialEntry re-export the canonical
// vanilla 26.1.2 smithing trim types from internal/server/recipes so callers
// depending only on itemmeta have full access without import cycles.
type (
	TrimPatternEntry  = recipes.TrimPatternEntry
	TrimMaterialEntry = recipes.TrimMaterialEntry
	ArmorTrim         = recipes.ArmorTrim
)

// AllTrimPatterns returns a copy of all 18 vanilla 26.1.2 trim pattern registry entries.
func AllTrimPatterns() []TrimPatternEntry { return recipes.AllTrimPatterns() }

// AllTrimMaterials returns a copy of all 11 vanilla 26.1.2 trim material registry entries.
func AllTrimMaterials() []TrimMaterialEntry { return recipes.AllTrimMaterials() }

// LookupTrimPattern finds a TrimPatternEntry by resource ID.
func LookupTrimPattern(id string) (TrimPatternEntry, bool) { return recipes.LookupTrimPattern(id) }

// LookupTrimMaterial finds a TrimMaterialEntry by resource ID.
func LookupTrimMaterial(id string) (TrimMaterialEntry, bool) { return recipes.LookupTrimMaterial(id) }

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
// (damage, custom_name, enchantments/stored_enchantments, can_place_on, can_break,
// repair_cost) and `minecraft:trim` (component 56).
// enchantIndex resolves a canonical enchantment ID to its 0-based registry index.
func WriteSlotWithArmorTrim(w *protocol.Writer, stack world.ItemStack, meta ItemMeta, trim ArmorTrim, enchantIndex func(id string) (int32, bool)) {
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
			var idx int32
			if enchantIndex != nil {
				if v, ok := enchantIndex(inst.ID); ok {
					idx = v
				}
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

// ReadSlotWithArmorTrim decodes a protocol 775 Slot written by WriteSlotWithArmorTrim.
// enchantByIndex maps a 0-based enchantment registry index back to its canonical ID.
func ReadSlotWithArmorTrim(r *protocol.Reader, enchantByIndex func(idx int32) (string, bool)) (world.ItemStack, ItemMeta, ArmorTrim, error) {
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
				if enchantByIndex != nil && lvl > 0 {
					if id, ok := enchantByIndex(eIdx); ok {
						meta.SetEnchantment(id, int(lvl))
					}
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
			return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, fmt.Errorf("itemmeta: unsupported slot component ID %d", compID)
		}
	}
	for i := int32(0); i < removedCount; i++ {
		if _, err := r.VarInt(); err != nil {
			return world.ItemStack{}, ItemMeta{}, ArmorTrim{}, err
		}
	}
	return stack, meta, trim, nil
}
