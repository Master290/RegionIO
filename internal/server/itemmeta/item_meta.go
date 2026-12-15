package itemmeta

import (
	"errors"
	"sort"
	"strings"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Protocol 775 (Minecraft 26.1.2) BuiltInRegistries.DATA_COMPONENT_TYPE indices.
const (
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
	// DataComponentMapColor is BuiltInRegistries.DATA_COMPONENT_TYPE index 45 ("minecraft:map_color").
	DataComponentMapColor int32 = 45
	// DataComponentMapID is BuiltInRegistries.DATA_COMPONENT_TYPE index 46 ("minecraft:map_id").
	DataComponentMapID int32 = 46
	// DataComponentMapDecorations is BuiltInRegistries.DATA_COMPONENT_TYPE index 47 ("minecraft:map_decorations").
	DataComponentMapDecorations int32 = 47
	// DataComponentMapPostProcessing is BuiltInRegistries.DATA_COMPONENT_TYPE index 48 ("minecraft:map_post_processing").
	DataComponentMapPostProcessing int32 = 48
	// DataComponentTrim is BuiltInRegistries.DATA_COMPONENT_TYPE index 56 ("minecraft:trim").
	DataComponentTrim int32 = 56
	// DataComponentWritableBookContent is BuiltInRegistries.DATA_COMPONENT_TYPE index 60 ("minecraft:writable_book_content").
	DataComponentWritableBookContent int32 = 60
	// DataComponentWrittenBookContent is BuiltInRegistries.DATA_COMPONENT_TYPE index 61 ("minecraft:written_book_content").
	DataComponentWrittenBookContent int32 = 61
	// DataComponentBannerPatterns is BuiltInRegistries.DATA_COMPONENT_TYPE index 80 ("minecraft:banner_patterns").
	DataComponentBannerPatterns int32 = 80
	// DataComponentBaseColor is BuiltInRegistries.DATA_COMPONENT_TYPE index 81 ("minecraft:base_color").
	DataComponentBaseColor int32 = 81
)

// EnchantmentInstance pairs a canonical enchantment ID with its 1-based level.
type EnchantmentInstance struct {
	ID    string
	Level int
}

// CanonicalEnchantmentID normalizes an enchantment resource identifier to lowercase
// "minecraft:<path>" form (or returns "" for empty input).
func CanonicalEnchantmentID(id string) string {
	id = strings.TrimSpace(strings.ToLower(id))
	if id == "" {
		return ""
	}
	if !strings.Contains(id, ":") {
		return "minecraft:" + id
	}
	return id
}

// AxolotlBucketData2612 stores per-item-stack entity data for `minecraft:axolotl_bucket`
// matching vanilla `Bucketable.saveDefaultDataToBucketTag` + `Axolotl.saveToBucketTag`.
type AxolotlBucketData2612 struct {
	Variant         int32
	AgeTicks        int
	AgeLocked       bool
	Health          float32
	HuntingCooldown int64
	NoAI            bool
	Silent          bool
	NoGravity       bool
	Glowing         bool
	Invulnerable    bool
	CustomName      string
}

// Clone returns a value copy of d.
func (d *AxolotlBucketData2612) Clone() *AxolotlBucketData2612 {
	if d == nil {
		return nil
	}
	cp := *d
	return &cp
}

// ItemMeta holds per-stack durability damage, enchantments, stored enchantments
// (for enchanted_book), Adventure mode block predicates, custom anvil name, and
// prior-work penalty cost.
type ItemMeta struct {
	Damage             int32
	Enchantments       map[string]int
	StoredEnchantments map[string]int
	CustomName         string
	RepairCost         int32
	CanPlaceOn         []string
	CanBreak           []string
	BucketAxolotl      *AxolotlBucketData2612
}

// Clone returns a deep copy of m.
func (m ItemMeta) Clone() ItemMeta {
	cp := ItemMeta{
		Damage:        m.Damage,
		CustomName:    m.CustomName,
		RepairCost:    m.RepairCost,
		BucketAxolotl: m.BucketAxolotl.Clone(),
	}
	if len(m.Enchantments) > 0 {
		cp.Enchantments = make(map[string]int, len(m.Enchantments))
		for k, v := range m.Enchantments {
			if v > 0 {
				cp.Enchantments[CanonicalEnchantmentID(k)] = v
			}
		}
	}
	if len(m.StoredEnchantments) > 0 {
		cp.StoredEnchantments = make(map[string]int, len(m.StoredEnchantments))
		for k, v := range m.StoredEnchantments {
			if v > 0 {
				cp.StoredEnchantments[CanonicalEnchantmentID(k)] = v
			}
		}
	}
	if len(m.CanPlaceOn) > 0 {
		cp.CanPlaceOn = NormalizeAdventureBlockEntries(m.CanPlaceOn)
	}
	if len(m.CanBreak) > 0 {
		cp.CanBreak = NormalizeAdventureBlockEntries(m.CanBreak)
	}
	return cp
}

// IsEmpty reports whether m carries no damage, enchantments, stored enchantments,
// Adventure predicates, custom name, repair cost, or bucket data.
func (m ItemMeta) IsEmpty() bool {
	return m.Damage == 0 && len(m.Enchantments) == 0 && len(m.StoredEnchantments) == 0 &&
		m.CustomName == "" && m.RepairCost == 0 && len(m.CanPlaceOn) == 0 && len(m.CanBreak) == 0 && m.BucketAxolotl == nil
}

// NormalizeAdventureBlockEntries normalizes block names and `#tag` entries for
// `minecraft:can_place_on` / `minecraft:can_break` predicates.
func NormalizeAdventureBlockEntries(entries []string) []string {
	if len(entries) == 0 {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		s := strings.ToLower(strings.TrimSpace(e))
		if s == "" {
			continue
		}
		if strings.HasPrefix(s, "#") {
			tag := strings.TrimSpace(strings.TrimPrefix(s, "#"))
			if tag == "" {
				continue
			}
			if !strings.Contains(tag, ":") {
				tag = "minecraft:" + tag
			}
			out = append(out, "#"+tag)
			continue
		}
		if !strings.Contains(s, ":") {
			s = "minecraft:" + s
		}
		out = append(out, s)
	}
	return out
}

// CanBreakBlockInAdventure reports whether meta allows breaking state in Adventure mode.
func CanBreakBlockInAdventure(meta ItemMeta, state uint16) bool {
	return matchesAdventureBlockEntries(meta.CanBreak, state)
}

// CanPlaceOnBlockInAdventure reports whether meta allows placing/using against clickedState in Adventure mode.
func CanPlaceOnBlockInAdventure(meta ItemMeta, clickedState uint16) bool {
	return matchesAdventureBlockEntries(meta.CanPlaceOn, clickedState)
}

func matchesAdventureBlockEntries(entries []string, state uint16) bool {
	if len(entries) == 0 || state == world.StateAir {
		return false
	}
	blockName := world.BlockName(state)
	for _, raw := range entries {
		e := strings.ToLower(strings.TrimSpace(raw))
		if e == "" {
			continue
		}
		if strings.HasPrefix(e, "#") {
			tag := strings.TrimPrefix(e, "#")
			if !strings.Contains(tag, ":") {
				tag = "minecraft:" + tag
			}
			if world.HasBlockTag(state, tag) || world.HasBlockNameTag(blockName, tag) {
				return true
			}
			continue
		}
		if !strings.Contains(e, ":") {
			e = "minecraft:" + e
		}
		if blockName == e {
			return true
		}
	}
	return false
}

// EncodeAdventurePredicatePayload encodes a protocol 775 `AdventureModePredicate`
// payload (`can_place_on` = 14 / `can_break` = 15).
func EncodeAdventurePredicatePayload(entries []string) []byte {
	norm := NormalizeAdventureBlockEntries(entries)
	w := protocol.NewWriter(16 + len(norm)*8)
	w.VarInt(int32(len(norm)))
	for _, entry := range norm {
		w.Bool(true) // Optional<HolderSet<Block>> present
		if strings.HasPrefix(entry, "#") {
			w.VarInt(0) // named HolderSet (tag)
			w.String(strings.TrimPrefix(entry, "#"))
		} else {
			regID, _ := world.BlockRegistryID(entry)
			w.VarInt(2) // direct HolderSet of length 1 (1 + 1)
			w.VarInt(regID)
		}
		w.Bool(false) // Optional<StatePropertiesPredicate> absent
		w.Bool(false) // Optional<NbtPredicate> absent
		w.VarInt(0)   // DataComponentExactPredicate empty
		w.VarInt(0)   // DataComponentPredicate partial map empty
	}
	return w.Bytes()
}

// DecodeAdventurePredicatePayload decodes a protocol 775 `AdventureModePredicate`
// payload (`can_place_on` = 14 / `can_break` = 15) into block/tag identifiers.
func DecodeAdventurePredicatePayload(r *protocol.Reader) ([]string, error) {
	predCount, err := r.VarInt()
	if err != nil {
		return nil, err
	}
	if predCount < 0 || predCount > 1024 {
		return nil, errors.New("itemmeta: invalid adventure predicate count")
	}
	var out []string
	for i := int32(0); i < predCount; i++ {
		hasBlocks, err := r.Bool()
		if err != nil {
			return nil, err
		}
		if hasBlocks {
			rawSetLen, err := r.VarInt()
			if err != nil {
				return nil, err
			}
			if rawSetLen == 0 {
				tagID, err := r.String()
				if err != nil {
					return nil, err
				}
				tagID = strings.ToLower(strings.TrimSpace(tagID))
				if tagID != "" {
					if !strings.Contains(tagID, ":") {
						tagID = "minecraft:" + tagID
					}
					out = append(out, "#"+tagID)
				}
			} else if rawSetLen > 1 {
				cnt := rawSetLen - 1
				if cnt > 4096 {
					return nil, errors.New("itemmeta: adventure predicate holder set too large")
				}
				for j := int32(0); j < cnt; j++ {
					regID, err := r.VarInt()
					if err != nil {
						return nil, err
					}
					if name, ok := world.BlockRegistryName(regID); ok {
						out = append(out, name)
					}
				}
			}
		}
		hasProps, err := r.Bool()
		if err != nil {
			return nil, err
		}
		if hasProps {
			propCount, err := r.VarInt()
			if err != nil {
				return nil, err
			}
			if propCount < 0 || propCount > 1024 {
				return nil, errors.New("itemmeta: adventure predicate property count out of range")
			}
			for j := int32(0); j < propCount; j++ {
				if _, err := r.String(); err != nil {
					return nil, err
				}
				exact, err := r.Bool()
				if err != nil {
					return nil, err
				}
				if exact {
					if _, err := r.String(); err != nil {
						return nil, err
					}
				} else {
					hasMin, err := r.Bool()
					if err != nil {
						return nil, err
					}
					if hasMin {
						if _, err := r.String(); err != nil {
							return nil, err
						}
					}
					hasMax, err := r.Bool()
					if err != nil {
						return nil, err
					}
					if hasMax {
						if _, err := r.String(); err != nil {
							return nil, err
						}
					}
				}
			}
		}
		hasNBT, err := r.Bool()
		if err != nil {
			return nil, err
		}
		if hasNBT {
			if _, err := ReadAnonymousNBTTag(r); err != nil {
				return nil, err
			}
		}
		exactCount, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		if exactCount != 0 {
			return nil, errors.New("itemmeta: unsupported exact data component matchers in adventure predicate")
		}
		partialCount, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		if partialCount != 0 {
			return nil, errors.New("itemmeta: unsupported partial data component matchers in adventure predicate")
		}
	}
	return out, nil
}

// HasEnchantments reports whether m has at least one enchantment with level > 0.
func (m ItemMeta) HasEnchantments() bool {
	for _, lvl := range m.Enchantments {
		if lvl > 0 {
			return true
		}
	}
	return false
}

// EnchantmentLevel returns the level of enchantID on m, or 0 if not present.
func (m ItemMeta) EnchantmentLevel(enchantID string) int {
	if len(m.Enchantments) == 0 {
		return 0
	}
	return m.Enchantments[CanonicalEnchantmentID(enchantID)]
}

// SetEnchantment sets or removes (when level <= 0) an enchantment on m.
func (m *ItemMeta) SetEnchantment(enchantID string, level int) {
	if m == nil {
		return
	}
	key := CanonicalEnchantmentID(enchantID)
	if key == "" {
		return
	}
	if level <= 0 {
		if m.Enchantments != nil {
			delete(m.Enchantments, key)
		}
		return
	}
	if m.Enchantments == nil {
		m.Enchantments = make(map[string]int)
	}
	m.Enchantments[key] = level
}

// StoredEnchantmentLevel returns the level of enchantID in StoredEnchantments on m, or 0 if not present.
func (m ItemMeta) StoredEnchantmentLevel(enchantID string) int {
	if len(m.StoredEnchantments) == 0 {
		return 0
	}
	return m.StoredEnchantments[CanonicalEnchantmentID(enchantID)]
}

// SetStoredEnchantment sets or removes (when level <= 0) a stored enchantment on m.
func (m *ItemMeta) SetStoredEnchantment(enchantID string, level int) {
	if m == nil {
		return
	}
	key := CanonicalEnchantmentID(enchantID)
	if key == "" {
		return
	}
	if level <= 0 {
		if m.StoredEnchantments != nil {
			delete(m.StoredEnchantments, key)
		}
		return
	}
	if m.StoredEnchantments == nil {
		m.StoredEnchantments = make(map[string]int)
	}
	m.StoredEnchantments[key] = level
}

// SortedEnchantments returns all active enchantments on m sorted by canonical ID.
func (m ItemMeta) SortedEnchantments() []EnchantmentInstance {
	if len(m.Enchantments) == 0 {
		return nil
	}
	out := make([]EnchantmentInstance, 0, len(m.Enchantments))
	for k, v := range m.Enchantments {
		if v > 0 {
			out = append(out, EnchantmentInstance{ID: CanonicalEnchantmentID(k), Level: v})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
}
