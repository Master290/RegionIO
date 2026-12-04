package server

import (
	"errors"
	"sort"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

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
				cp.Enchantments[canonicalEnchantmentID(k)] = v
			}
		}
	}
	if len(m.StoredEnchantments) > 0 {
		cp.StoredEnchantments = make(map[string]int, len(m.StoredEnchantments))
		for k, v := range m.StoredEnchantments {
			if v > 0 {
				cp.StoredEnchantments[canonicalEnchantmentID(k)] = v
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

// IsEmpty reports whether m carries no damage, enchantments, stored enchantments, Adventure predicates, custom name, repair cost, or bucket data.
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
		return nil, errors.New("enchanting: invalid adventure predicate count")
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
					return nil, errors.New("enchanting: adventure predicate holder set too large")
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
			if _, err := readAnonymousNBTTag(r); err != nil {
				return nil, err
			}
		}
		exactCount, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		if exactCount != 0 {
			return nil, errors.New("enchanting: unsupported exact data component matchers in adventure predicate")
		}
		partialCount, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		if partialCount != 0 {
			return nil, errors.New("enchanting: unsupported partial data component matchers in adventure predicate")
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
	return m.Enchantments[canonicalEnchantmentID(enchantID)]
}

// SetEnchantment sets or removes (when level <= 0) an enchantment on m.
func (m *ItemMeta) SetEnchantment(enchantID string, level int) {
	if m == nil {
		return
	}
	key := canonicalEnchantmentID(enchantID)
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
	return m.StoredEnchantments[canonicalEnchantmentID(enchantID)]
}

// SetStoredEnchantment sets or removes (when level <= 0) a stored enchantment on m.
func (m *ItemMeta) SetStoredEnchantment(enchantID string, level int) {
	if m == nil {
		return
	}
	key := canonicalEnchantmentID(enchantID)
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
			out = append(out, EnchantmentInstance{ID: canonicalEnchantmentID(k), Level: v})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].ID < out[j].ID
	})
	return out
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
