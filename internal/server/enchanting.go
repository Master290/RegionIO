package server

import (
	"math"
	"math/rand"
	"strings"
	"sync"

	"regionio/internal/registry"
	"regionio/internal/world"
)

// Enchanting table container layout constants (MenuTypeEnchantment = 13).
const (
	EnchantingSlotItem       = 0
	EnchantingSlotLapis      = 1
	EnchantingInputSlotCount = 2
	EnchantingMenuSlotCount  = 38 // 2 enchanting + 27 main inventory + 9 hotbar
	MaxEnchantingBookshelves = 15
)

// ItemCategory classifies items for enchantment compatibility.
type ItemCategory string

const (
	CategoryArmor      ItemCategory = "armor"
	CategoryHelmet     ItemCategory = "helmet"
	CategoryChestplate ItemCategory = "chestplate"
	CategoryLeggings   ItemCategory = "leggings"
	CategoryBoots      ItemCategory = "boots"
	CategorySword      ItemCategory = "sword"
	CategoryAxe        ItemCategory = "axe"
	CategoryPickaxe    ItemCategory = "pickaxe"
	CategoryShovel     ItemCategory = "shovel"
	CategoryHoe        ItemCategory = "hoe"
	CategoryDigger     ItemCategory = "digger"
	CategoryWeapon     ItemCategory = "weapon"
	CategoryBow        ItemCategory = "bow"
	CategoryCrossbow   ItemCategory = "crossbow"
	CategoryTrident    ItemCategory = "trident"
	CategoryFishingRod ItemCategory = "fishing_rod"
	CategoryMace       ItemCategory = "mace"
	CategorySpear      ItemCategory = "spear"
	CategoryShears     ItemCategory = "shears"
	CategoryBreakable  ItemCategory = "breakable"
	CategoryVanishable ItemCategory = "vanishable"
)

// EnchantmentDef describes one vanilla 26.1.2 enchantment definition.
type EnchantmentDef struct {
	ID                string
	RegistryIndex     int
	Weight            int
	MaxLevel          int
	AnvilCost         int
	MinCostBase       int
	MinCostPerLevel   int
	MaxCostBase       int
	MaxCostPerLevel   int
	PrimaryCategories []ItemCategory
	AnvilCategories   []ItemCategory
	IncompatibleGroup string
	InTable           bool
	Curse             bool
}

// MinCost returns the minimum modified enchantment level required to roll level (1..MaxLevel).
func (d *EnchantmentDef) MinCost(level int) int {
	if d == nil || level < 1 {
		return 1
	}
	return d.MinCostBase + (level-1)*d.MinCostPerLevel
}

// MaxCost returns the maximum modified enchantment level at which level (1..MaxLevel) can be rolled.
func (d *EnchantmentDef) MaxCost(level int) int {
	if d == nil || level < 1 {
		return 50
	}
	return d.MaxCostBase + (level-1)*d.MaxCostPerLevel
}

// EnchantmentInstance pairs a canonical enchantment ID with its 1-based level.
type EnchantmentInstance struct {
	ID    string
	Level int
}

// EnchantmentOffer represents one of the three rows in an Enchanting Table UI.
type EnchantmentOffer struct {
	Slot          int
	Cost          int16
	LapisCost     int16
	LevelCost     int16
	Enchantments  []EnchantmentInstance
	ClueEnchantID int16
	ClueLevel     int16
}

// EnchantmentRegistry holds the ordered vanilla 26.1.2 enchantment definitions.
type EnchantmentRegistry struct {
	defs    []*EnchantmentDef
	byID    map[string]*EnchantmentDef
	byIndex map[int]*EnchantmentDef
}

var (
	defaultEnchantRegOnce sync.Once
	defaultEnchantReg     *EnchantmentRegistry
)

// DefaultEnchantmentRegistry returns the singleton vanilla 26.1.2 enchantment registry.
func DefaultEnchantmentRegistry() *EnchantmentRegistry {
	defaultEnchantRegOnce.Do(func() {
		defaultEnchantReg = buildVanillaEnchantmentRegistry()
	})
	return defaultEnchantReg
}

// All returns a copy of all registered enchantment definitions in registry order.
func (r *EnchantmentRegistry) All() []*EnchantmentDef {
	if r == nil {
		return nil
	}
	out := make([]*EnchantmentDef, len(r.defs))
	copy(out, r.defs)
	return out
}

// ByID looks up an enchantment definition by canonical or short name.
func (r *EnchantmentRegistry) ByID(id string) (*EnchantmentDef, bool) {
	if r == nil {
		return nil, false
	}
	def, ok := r.byID[canonicalEnchantmentID(id)]
	return def, ok
}

// ByIndex looks up an enchantment definition by its numeric registry index (0..42).
func (r *EnchantmentRegistry) ByIndex(idx int) (*EnchantmentDef, bool) {
	if r == nil {
		return nil, false
	}
	def, ok := r.byIndex[idx]
	return def, ok
}

// EnchantmentByID looks up an enchantment in DefaultEnchantmentRegistry by ID.
func EnchantmentByID(id string) (*EnchantmentDef, bool) {
	return DefaultEnchantmentRegistry().ByID(id)
}

// EnchantmentByIndex looks up an enchantment in DefaultEnchantmentRegistry by numeric index.
func EnchantmentByIndex(idx int) (*EnchantmentDef, bool) {
	return DefaultEnchantmentRegistry().ByIndex(idx)
}

func canonicalEnchantmentID(id string) string {
	id = strings.TrimSpace(strings.ToLower(id))
	if id == "" {
		return ""
	}
	if !strings.Contains(id, ":") {
		return "minecraft:" + id
	}
	return id
}

func buildVanillaEnchantmentRegistry() *EnchantmentRegistry {
	defs := []*EnchantmentDef{
		{ID: "minecraft:aqua_affinity", Weight: 2, MaxLevel: 1, AnvilCost: 4, MinCostBase: 1, MinCostPerLevel: 0, MaxCostBase: 41, MaxCostPerLevel: 0, PrimaryCategories: []ItemCategory{CategoryHelmet}, InTable: true},
		{ID: "minecraft:bane_of_arthropods", Weight: 5, MaxLevel: 5, AnvilCost: 2, MinCostBase: 5, MinCostPerLevel: 8, MaxCostBase: 25, MaxCostPerLevel: 8, PrimaryCategories: []ItemCategory{CategorySword}, AnvilCategories: []ItemCategory{CategoryAxe}, IncompatibleGroup: "damage", InTable: true},
		{ID: "minecraft:binding_curse", Weight: 1, MaxLevel: 1, AnvilCost: 8, MinCostBase: 25, MinCostPerLevel: 0, MaxCostBase: 50, MaxCostPerLevel: 0, PrimaryCategories: []ItemCategory{CategoryArmor}, InTable: false, Curse: true},
		{ID: "minecraft:blast_protection", Weight: 2, MaxLevel: 4, AnvilCost: 4, MinCostBase: 5, MinCostPerLevel: 8, MaxCostBase: 13, MaxCostPerLevel: 8, PrimaryCategories: []ItemCategory{CategoryArmor}, IncompatibleGroup: "protection", InTable: true},
		{ID: "minecraft:breach", Weight: 2, MaxLevel: 4, AnvilCost: 4, MinCostBase: 15, MinCostPerLevel: 9, MaxCostBase: 65, MaxCostPerLevel: 9, PrimaryCategories: []ItemCategory{CategoryMace}, IncompatibleGroup: "damage", InTable: true},
		{ID: "minecraft:channeling", Weight: 1, MaxLevel: 1, AnvilCost: 8, MinCostBase: 25, MinCostPerLevel: 0, MaxCostBase: 50, MaxCostPerLevel: 0, PrimaryCategories: []ItemCategory{CategoryTrident}, IncompatibleGroup: "trident_riptide", InTable: true},
		{ID: "minecraft:density", Weight: 5, MaxLevel: 5, AnvilCost: 2, MinCostBase: 5, MinCostPerLevel: 8, MaxCostBase: 25, MaxCostPerLevel: 8, PrimaryCategories: []ItemCategory{CategoryMace}, IncompatibleGroup: "damage", InTable: true},
		{ID: "minecraft:depth_strider", Weight: 2, MaxLevel: 3, AnvilCost: 4, MinCostBase: 10, MinCostPerLevel: 10, MaxCostBase: 25, MaxCostPerLevel: 10, PrimaryCategories: []ItemCategory{CategoryBoots}, IncompatibleGroup: "boots_walk", InTable: true},
		{ID: "minecraft:efficiency", Weight: 10, MaxLevel: 5, AnvilCost: 1, MinCostBase: 1, MinCostPerLevel: 10, MaxCostBase: 51, MaxCostPerLevel: 10, PrimaryCategories: []ItemCategory{CategoryDigger}, AnvilCategories: []ItemCategory{CategoryShears}, InTable: true},
		{ID: "minecraft:feather_falling", Weight: 5, MaxLevel: 4, AnvilCost: 2, MinCostBase: 5, MinCostPerLevel: 6, MaxCostBase: 11, MaxCostPerLevel: 6, PrimaryCategories: []ItemCategory{CategoryBoots}, InTable: true},
		{ID: "minecraft:fire_aspect", Weight: 2, MaxLevel: 2, AnvilCost: 4, MinCostBase: 10, MinCostPerLevel: 20, MaxCostBase: 60, MaxCostPerLevel: 20, PrimaryCategories: []ItemCategory{CategorySword}, AnvilCategories: []ItemCategory{CategoryMace}, InTable: true},
		{ID: "minecraft:fire_protection", Weight: 5, MaxLevel: 4, AnvilCost: 2, MinCostBase: 10, MinCostPerLevel: 8, MaxCostBase: 18, MaxCostPerLevel: 8, PrimaryCategories: []ItemCategory{CategoryArmor}, IncompatibleGroup: "protection", InTable: true},
		{ID: "minecraft:flame", Weight: 2, MaxLevel: 1, AnvilCost: 4, MinCostBase: 20, MinCostPerLevel: 0, MaxCostBase: 50, MaxCostPerLevel: 0, PrimaryCategories: []ItemCategory{CategoryBow}, InTable: true},
		{ID: "minecraft:fortune", Weight: 2, MaxLevel: 3, AnvilCost: 4, MinCostBase: 15, MinCostPerLevel: 9, MaxCostBase: 65, MaxCostPerLevel: 9, PrimaryCategories: []ItemCategory{CategoryDigger}, IncompatibleGroup: "mining", InTable: true},
		{ID: "minecraft:frost_walker", Weight: 2, MaxLevel: 2, AnvilCost: 4, MinCostBase: 10, MinCostPerLevel: 10, MaxCostBase: 25, MaxCostPerLevel: 10, PrimaryCategories: []ItemCategory{CategoryBoots}, IncompatibleGroup: "boots_walk", InTable: false},
		{ID: "minecraft:impaling", Weight: 2, MaxLevel: 5, AnvilCost: 4, MinCostBase: 1, MinCostPerLevel: 8, MaxCostBase: 21, MaxCostPerLevel: 8, PrimaryCategories: []ItemCategory{CategoryTrident}, IncompatibleGroup: "damage", InTable: true},
		{ID: "minecraft:infinity", Weight: 1, MaxLevel: 1, AnvilCost: 8, MinCostBase: 20, MinCostPerLevel: 0, MaxCostBase: 50, MaxCostPerLevel: 0, PrimaryCategories: []ItemCategory{CategoryBow}, IncompatibleGroup: "bow_mending", InTable: true},
		{ID: "minecraft:knockback", Weight: 5, MaxLevel: 2, AnvilCost: 2, MinCostBase: 5, MinCostPerLevel: 20, MaxCostBase: 55, MaxCostPerLevel: 20, PrimaryCategories: []ItemCategory{CategorySword}, InTable: true},
		{ID: "minecraft:looting", Weight: 2, MaxLevel: 3, AnvilCost: 4, MinCostBase: 15, MinCostPerLevel: 9, MaxCostBase: 65, MaxCostPerLevel: 9, PrimaryCategories: []ItemCategory{CategorySword}, InTable: true},
		{ID: "minecraft:loyalty", Weight: 5, MaxLevel: 3, AnvilCost: 2, MinCostBase: 12, MinCostPerLevel: 7, MaxCostBase: 50, MaxCostPerLevel: 0, PrimaryCategories: []ItemCategory{CategoryTrident}, IncompatibleGroup: "trident_riptide", InTable: true},
		{ID: "minecraft:luck_of_the_sea", Weight: 2, MaxLevel: 3, AnvilCost: 4, MinCostBase: 15, MinCostPerLevel: 9, MaxCostBase: 65, MaxCostPerLevel: 9, PrimaryCategories: []ItemCategory{CategoryFishingRod}, InTable: true},
		{ID: "minecraft:lunge", Weight: 5, MaxLevel: 3, AnvilCost: 2, MinCostBase: 5, MinCostPerLevel: 8, MaxCostBase: 25, MaxCostPerLevel: 8, PrimaryCategories: []ItemCategory{CategorySpear}, InTable: true},
		{ID: "minecraft:lure", Weight: 2, MaxLevel: 3, AnvilCost: 4, MinCostBase: 15, MinCostPerLevel: 9, MaxCostBase: 65, MaxCostPerLevel: 9, PrimaryCategories: []ItemCategory{CategoryFishingRod}, InTable: true},
		{ID: "minecraft:mending", Weight: 2, MaxLevel: 1, AnvilCost: 4, MinCostBase: 25, MinCostPerLevel: 0, MaxCostBase: 75, MaxCostPerLevel: 0, PrimaryCategories: []ItemCategory{CategoryBreakable}, IncompatibleGroup: "bow_mending", InTable: false},
		{ID: "minecraft:multishot", Weight: 2, MaxLevel: 1, AnvilCost: 4, MinCostBase: 20, MinCostPerLevel: 0, MaxCostBase: 50, MaxCostPerLevel: 0, PrimaryCategories: []ItemCategory{CategoryCrossbow}, IncompatibleGroup: "crossbow", InTable: true},
		{ID: "minecraft:piercing", Weight: 10, MaxLevel: 4, AnvilCost: 1, MinCostBase: 1, MinCostPerLevel: 10, MaxCostBase: 50, MaxCostPerLevel: 0, PrimaryCategories: []ItemCategory{CategoryCrossbow}, IncompatibleGroup: "crossbow", InTable: true},
		{ID: "minecraft:power", Weight: 10, MaxLevel: 5, AnvilCost: 1, MinCostBase: 1, MinCostPerLevel: 10, MaxCostBase: 16, MaxCostPerLevel: 10, PrimaryCategories: []ItemCategory{CategoryBow}, InTable: true},
		{ID: "minecraft:projectile_protection", Weight: 5, MaxLevel: 4, AnvilCost: 2, MinCostBase: 3, MinCostPerLevel: 6, MaxCostBase: 9, MaxCostPerLevel: 6, PrimaryCategories: []ItemCategory{CategoryArmor}, IncompatibleGroup: "protection", InTable: true},
		{ID: "minecraft:protection", Weight: 10, MaxLevel: 4, AnvilCost: 1, MinCostBase: 1, MinCostPerLevel: 11, MaxCostBase: 12, MaxCostPerLevel: 11, PrimaryCategories: []ItemCategory{CategoryArmor}, IncompatibleGroup: "protection", InTable: true},
		{ID: "minecraft:punch", Weight: 2, MaxLevel: 2, AnvilCost: 4, MinCostBase: 12, MinCostPerLevel: 20, MaxCostBase: 37, MaxCostPerLevel: 20, PrimaryCategories: []ItemCategory{CategoryBow}, InTable: true},
		{ID: "minecraft:quick_charge", Weight: 5, MaxLevel: 3, AnvilCost: 2, MinCostBase: 12, MinCostPerLevel: 20, MaxCostBase: 50, MaxCostPerLevel: 0, PrimaryCategories: []ItemCategory{CategoryCrossbow}, InTable: true},
		{ID: "minecraft:respiration", Weight: 2, MaxLevel: 3, AnvilCost: 4, MinCostBase: 10, MinCostPerLevel: 10, MaxCostBase: 40, MaxCostPerLevel: 10, PrimaryCategories: []ItemCategory{CategoryHelmet}, InTable: true},
		{ID: "minecraft:riptide", Weight: 2, MaxLevel: 3, AnvilCost: 4, MinCostBase: 17, MinCostPerLevel: 7, MaxCostBase: 50, MaxCostPerLevel: 0, PrimaryCategories: []ItemCategory{CategoryTrident}, IncompatibleGroup: "trident_riptide", InTable: true},
		{ID: "minecraft:sharpness", Weight: 10, MaxLevel: 5, AnvilCost: 1, MinCostBase: 1, MinCostPerLevel: 11, MaxCostBase: 21, MaxCostPerLevel: 11, PrimaryCategories: []ItemCategory{CategorySword}, AnvilCategories: []ItemCategory{CategoryAxe}, IncompatibleGroup: "damage", InTable: true},
		{ID: "minecraft:silk_touch", Weight: 1, MaxLevel: 1, AnvilCost: 8, MinCostBase: 15, MinCostPerLevel: 0, MaxCostBase: 65, MaxCostPerLevel: 0, PrimaryCategories: []ItemCategory{CategoryDigger}, AnvilCategories: []ItemCategory{CategoryShears}, IncompatibleGroup: "mining", InTable: true},
		{ID: "minecraft:smite", Weight: 5, MaxLevel: 5, AnvilCost: 2, MinCostBase: 5, MinCostPerLevel: 8, MaxCostBase: 25, MaxCostPerLevel: 8, PrimaryCategories: []ItemCategory{CategorySword}, AnvilCategories: []ItemCategory{CategoryAxe}, IncompatibleGroup: "damage", InTable: true},
		{ID: "minecraft:soul_speed", Weight: 1, MaxLevel: 3, AnvilCost: 8, MinCostBase: 10, MinCostPerLevel: 10, MaxCostBase: 25, MaxCostPerLevel: 10, PrimaryCategories: []ItemCategory{CategoryBoots}, InTable: false},
		{ID: "minecraft:sweeping_edge", Weight: 2, MaxLevel: 3, AnvilCost: 4, MinCostBase: 5, MinCostPerLevel: 9, MaxCostBase: 20, MaxCostPerLevel: 9, PrimaryCategories: []ItemCategory{CategorySword}, InTable: true},
		{ID: "minecraft:swift_sneak", Weight: 1, MaxLevel: 3, AnvilCost: 8, MinCostBase: 25, MinCostPerLevel: 25, MaxCostBase: 75, MaxCostPerLevel: 25, PrimaryCategories: []ItemCategory{CategoryLeggings}, InTable: false},
		{ID: "minecraft:thorns", Weight: 1, MaxLevel: 3, AnvilCost: 8, MinCostBase: 10, MinCostPerLevel: 20, MaxCostBase: 60, MaxCostPerLevel: 20, PrimaryCategories: []ItemCategory{CategoryChestplate}, AnvilCategories: []ItemCategory{CategoryArmor}, InTable: true},
		{ID: "minecraft:unbreaking", Weight: 5, MaxLevel: 3, AnvilCost: 2, MinCostBase: 5, MinCostPerLevel: 8, MaxCostBase: 55, MaxCostPerLevel: 8, PrimaryCategories: []ItemCategory{CategoryBreakable}, InTable: true},
		{ID: "minecraft:vanishing_curse", Weight: 1, MaxLevel: 1, AnvilCost: 8, MinCostBase: 25, MinCostPerLevel: 0, MaxCostBase: 50, MaxCostPerLevel: 0, PrimaryCategories: []ItemCategory{CategoryVanishable}, InTable: false, Curse: true},
		{ID: "minecraft:wind_burst", Weight: 2, MaxLevel: 3, AnvilCost: 4, MinCostBase: 15, MinCostPerLevel: 9, MaxCostBase: 65, MaxCostPerLevel: 9, PrimaryCategories: []ItemCategory{CategoryMace}, InTable: false},
	}

	reg := &EnchantmentRegistry{
		defs:    defs,
		byID:    make(map[string]*EnchantmentDef, len(defs)),
		byIndex: make(map[int]*EnchantmentDef, len(defs)),
	}
	for i, d := range defs {
		idx := registry.Index("minecraft:enchantment", d.ID)
		if idx < 0 {
			idx = i
		}
		d.RegistryIndex = idx
		reg.byID[d.ID] = d
		reg.byIndex[idx] = d
	}
	return reg
}

// AreEnchantmentsCompatible reports whether two enchantments can coexist on the
// same item, matching vanilla exclusive_set tag rules.
func AreEnchantmentsCompatible(idA, idB string) bool {
	a := canonicalEnchantmentID(idA)
	b := canonicalEnchantmentID(idB)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return false
	}
	defA, okA := EnchantmentByID(a)
	defB, okB := EnchantmentByID(b)
	if !okA || !okB {
		return false
	}
	// Riptide is mutually exclusive with both Loyalty and Channeling, while
	// Loyalty and Channeling ARE compatible with each other.
	if (a == "minecraft:riptide" && (b == "minecraft:loyalty" || b == "minecraft:channeling")) ||
		(b == "minecraft:riptide" && (a == "minecraft:loyalty" || a == "minecraft:channeling")) {
		return false
	}
	if defA.IncompatibleGroup != "" && defA.IncompatibleGroup == defB.IncompatibleGroup {
		if defA.IncompatibleGroup == "trident_riptide" {
			return true
		}
		return false
	}
	return true
}

// CanEnchantItem reports whether enchantID can be applied to itemName.
// When isAnvil is true, secondary anvil categories (such as Sharpness on an axe
// or Thorns on any armor piece) and books are also accepted.
func CanEnchantItem(enchantID, itemName string, isAnvil bool) bool {
	def, ok := EnchantmentByID(enchantID)
	if !ok {
		return false
	}
	itemName = canonicalEnchantmentID(itemName)
	if itemName == "minecraft:book" || (isAnvil && itemName == "minecraft:enchanted_book") {
		return true
	}
	cats := itemCategories(itemName)
	for _, want := range def.PrimaryCategories {
		if hasCategory(cats, want) {
			return true
		}
	}
	if isAnvil {
		for _, want := range def.AnvilCategories {
			if hasCategory(cats, want) {
				return true
			}
		}
	}
	return false
}

func hasCategory(cats []ItemCategory, want ItemCategory) bool {
	for _, c := range cats {
		if c == want {
			return true
		}
	}
	return false
}

func itemCategories(itemName string) []ItemCategory {
	name := strings.TrimPrefix(strings.ToLower(itemName), "minecraft:")
	var cats []ItemCategory
	switch {
	case strings.HasSuffix(name, "_helmet") || name == "turtle_helmet":
		cats = append(cats, CategoryHelmet, CategoryArmor, CategoryBreakable, CategoryVanishable)
	case strings.HasSuffix(name, "_chestplate"):
		cats = append(cats, CategoryChestplate, CategoryArmor, CategoryBreakable, CategoryVanishable)
	case strings.HasSuffix(name, "_leggings"):
		cats = append(cats, CategoryLeggings, CategoryArmor, CategoryBreakable, CategoryVanishable)
	case strings.HasSuffix(name, "_boots"):
		cats = append(cats, CategoryBoots, CategoryArmor, CategoryBreakable, CategoryVanishable)
	case strings.HasSuffix(name, "_sword"):
		cats = append(cats, CategorySword, CategoryWeapon, CategoryBreakable, CategoryVanishable)
	case strings.HasSuffix(name, "_axe"):
		cats = append(cats, CategoryAxe, CategoryDigger, CategoryWeapon, CategoryBreakable, CategoryVanishable)
	case strings.HasSuffix(name, "_pickaxe"):
		cats = append(cats, CategoryPickaxe, CategoryDigger, CategoryBreakable, CategoryVanishable)
	case strings.HasSuffix(name, "_shovel"):
		cats = append(cats, CategoryShovel, CategoryDigger, CategoryBreakable, CategoryVanishable)
	case strings.HasSuffix(name, "_hoe"):
		cats = append(cats, CategoryHoe, CategoryDigger, CategoryBreakable, CategoryVanishable)
	case strings.HasSuffix(name, "_spear"):
		cats = append(cats, CategorySpear, CategoryWeapon, CategoryBreakable, CategoryVanishable)
	case name == "bow":
		cats = append(cats, CategoryBow, CategoryBreakable, CategoryVanishable)
	case name == "crossbow":
		cats = append(cats, CategoryCrossbow, CategoryBreakable, CategoryVanishable)
	case name == "trident":
		cats = append(cats, CategoryTrident, CategoryWeapon, CategoryBreakable, CategoryVanishable)
	case name == "mace":
		cats = append(cats, CategoryMace, CategoryWeapon, CategoryBreakable, CategoryVanishable)
	case name == "fishing_rod":
		cats = append(cats, CategoryFishingRod, CategoryBreakable, CategoryVanishable)
	case name == "shears":
		cats = append(cats, CategoryShears, CategoryBreakable, CategoryVanishable)
	case MaxItemDurability("minecraft:"+name) > 0:
		cats = append(cats, CategoryBreakable, CategoryVanishable)
	}
	return cats
}

// IsEnchantingTableBlock reports whether state is a minecraft:enchanting_table block.
func IsEnchantingTableBlock(state uint16) bool {
	return world.BlockName(state) == "minecraft:enchanting_table"
}

// IsEnchantingBookshelfBlock reports whether state provides enchanting power
// (vanilla #minecraft:enchantment_power_provider, i.e. minecraft:bookshelf).
func IsEnchantingBookshelfBlock(state uint16) bool {
	return world.BlockName(state) == "minecraft:bookshelf"
}

// IsValidEnchantingBookshelfOffset reports whether (dx, dy, dz) is one of the 32
// canonical vanilla EnchantingTableBlock.BOOKSHELF_OFFSETS (dy in {0, 1} and
// max(|dx|, |dz|) == 2).
func IsValidEnchantingBookshelfOffset(dx, dy, dz int) bool {
	if dy < 0 || dy > 1 || dx < -2 || dx > 2 || dz < -2 || dz > 2 {
		return false
	}
	return absInt(dx) == 2 || absInt(dz) == 2
}

// EnchantingBookshelfOffsets returns the 32 canonical relative (dx, dy, dz)
// positions checked around an enchanting table for bookshelves.
func EnchantingBookshelfOffsets() [][3]int {
	offsets := make([][3]int, 0, 32)
	for dy := 0; dy <= 1; dy++ {
		for dz := -2; dz <= 2; dz++ {
			for dx := -2; dx <= 2; dx++ {
				if IsValidEnchantingBookshelfOffset(dx, dy, dz) {
					offsets = append(offsets, [3]int{dx, dy, dz})
				}
			}
		}
	}
	return offsets
}

// IsEnchantingPathClear reports whether the intermediate block between an
// enchanting table and a bookshelf is unobstructed air (vanilla
// #minecraft:enchantment_power_transmitter: air, cave_air, void_air).
// Any non-air block (torch, carpet, snow layer, water, cobweb, slab, etc.) blocks
// bookshelf power transmission.
func IsEnchantingPathClear(state uint16) bool {
	return isEnchantingPathClear(state)
}

// CountEnchantingBookshelves counts the valid bookshelves around an enchanting
// table at (x, y, z) in cache, up to MaxEnchantingBookshelves (15).
// Following vanilla EnchantingTableBlock.BOOKSHELF_OFFSETS, bookshelves must lie
// at horizontal distance 2 (max(|dx|, |dz|) == 2) and dy in {0, 1}, with an
// unobstructed (air) intermediate block at (x + dx/2, y + dy, z + dz/2).
func CountEnchantingBookshelves(cache *world.Cache, x, y, z int) int {
	if cache == nil {
		return 0
	}
	count := 0
	for dy := 0; dy <= 1; dy++ {
		for dz := -2; dz <= 2; dz++ {
			for dx := -2; dx <= 2; dx++ {
				if absInt(dx) != 2 && absInt(dz) != 2 {
					continue
				}
				midX := x + dx/2
				midY := y + dy
				midZ := z + dz/2
				if !isEnchantingPathClear(cache.GetBlock(midX, midY, midZ)) {
					continue
				}
				if IsEnchantingBookshelfBlock(cache.GetBlock(x+dx, y+dy, z+dz)) {
					count++
					if count >= MaxEnchantingBookshelves {
						return MaxEnchantingBookshelves
					}
				}
			}
		}
	}
	return count
}

// CountEnchantingBookshelvesAt counts the valid bookshelves around an enchanting
// table at (x, y, z) in dim (up to MaxEnchantingBookshelves = 15), checking both
// that the intermediate cell (x + dx/2, y + dy, z + dz/2) is air and that no
// item or decoration entity occupies the intermediate block.
func (s *Server) CountEnchantingBookshelvesAt(dim string, x, y, z int) int {
	if s == nil {
		return 0
	}
	normDim := world.NormalizeDimension(dim)
	cache := s.DimensionChunks(normDim)
	if cache == nil {
		return 0
	}
	var nearby []world.Entity
	if s.entities != nil {
		nearby = s.entities.AppendInChunkRange(nil, int32(x>>4), int32(z>>4), 1)
	}
	count := 0
	for dy := 0; dy <= 1; dy++ {
		for dz := -2; dz <= 2; dz++ {
			for dx := -2; dx <= 2; dx++ {
				if absInt(dx) != 2 && absInt(dz) != 2 {
					continue
				}
				midX := x + dx/2
				midY := y + dy
				midZ := z + dz/2
				if !isEnchantingPathClear(cache.GetBlock(midX, midY, midZ)) {
					continue
				}
				if hasBlockingItemInCell(nearby, normDim, midX, midY, midZ) {
					continue
				}
				if IsEnchantingBookshelfBlock(cache.GetBlock(x+dx, y+dy, z+dz)) {
					count++
					if count >= MaxEnchantingBookshelves {
						return MaxEnchantingBookshelves
					}
				}
			}
		}
	}
	return count
}

func hasBlockingItemInCell(entities []world.Entity, dim string, bx, by, bz int) bool {
	for i := range entities {
		e := &entities[i]
		if e.EffectiveDimension() != dim {
			continue
		}
		if !e.IsItem() && e.TypeName != "minecraft:item_frame" && e.TypeName != "minecraft:glow_item_frame" {
			continue
		}
		if e.IsExperienceOrb() {
			continue
		}
		ex := int(math.Floor(e.X))
		ey := int(math.Floor(e.Y))
		ez := int(math.Floor(e.Z))
		if ex == bx && ey == by && ez == bz {
			return true
		}
	}
	return false
}

func isEnchantingPathClear(state uint16) bool {
	if state == world.StateAir {
		return true
	}
	switch world.BlockName(state) {
	case "", "minecraft:air", "minecraft:cave_air", "minecraft:void_air":
		return true
	default:
		return false
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// ItemEnchantability returns the vanilla enchantment value for itemName, or 0
// if the item cannot be enchanted at an enchanting table.
func ItemEnchantability(itemName string) int {
	name := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(itemName)), "minecraft:")
	if name == "book" {
		return 1
	}

	toolEnch := map[string]int{
		"wooden_":    15,
		"stone_":     5,
		"copper_":    13,
		"iron_":      14,
		"diamond_":   10,
		"netherite_": 15,
		"golden_":    22,
	}
	for prefix, val := range toolEnch {
		if strings.HasPrefix(name, prefix) {
			switch strings.TrimPrefix(name, prefix) {
			case "sword", "pickaxe", "axe", "shovel", "hoe", "spear":
				return val
			}
		}
	}

	armorEnch := map[string]int{
		"leather_":   15,
		"chainmail_": 12,
		"copper_":    8,
		"iron_":      9,
		"diamond_":   10,
		"netherite_": 15,
		"golden_":    25,
	}
	for prefix, val := range armorEnch {
		if strings.HasPrefix(name, prefix) {
			switch strings.TrimPrefix(name, prefix) {
			case "helmet", "chestplate", "leggings", "boots":
				return val
			}
		}
	}

	switch name {
	case "turtle_helmet":
		return 9
	case "mace":
		return 15
	case "bow", "crossbow", "trident", "fishing_rod":
		return 1
	default:
		return 0
	}
}

// CalculateEnchantmentOffers deterministically computes the 3 enchanting table
// offers for stack/meta given bookshelves (0..15) and the player's enchantSeed.
func CalculateEnchantmentOffers(stack world.ItemStack, meta ItemMeta, bookshelves int, enchantSeed int32) [3]EnchantmentOffer {
	var offers [3]EnchantmentOffer
	for i := 0; i < 3; i++ {
		offers[i] = EnchantmentOffer{
			Slot:          i,
			Cost:          0,
			LapisCost:     0,
			LevelCost:     0,
			ClueEnchantID: -1,
			ClueLevel:     -1,
		}
	}
	if stack.IsEmpty() || stack.Count != 1 || meta.HasEnchantments() {
		return offers
	}
	itemName := stack.ResolvedID()
	enchantability := ItemEnchantability(itemName)
	if enchantability <= 0 {
		return offers
	}
	if bookshelves < 0 {
		bookshelves = 0
	} else if bookshelves > MaxEnchantingBookshelves {
		bookshelves = MaxEnchantingBookshelves
	}

	rng := rand.New(rand.NewSource(int64(uint32(enchantSeed))))
	for slot := 0; slot < 3; slot++ {
		cost := calcSlotEnchantCost(rng, slot, bookshelves)
		if cost <= 0 {
			continue
		}
		slotSeed := int64(uint32(enchantSeed)) + int64(slot)*0x9e3779b9
		enchs := selectTableEnchantments(itemName, cost, enchantability, rand.New(rand.NewSource(slotSeed)))
		if len(enchs) == 0 {
			continue
		}
		clueIdx := 0
		if len(enchs) > 1 {
			clueIdx = rand.New(rand.NewSource(slotSeed ^ 0x5f3759df)).Intn(len(enchs))
		}
		clue := enchs[clueIdx]
		clueRegID := int16(-1)
		if def, ok := EnchantmentByID(clue.ID); ok {
			clueRegID = int16(def.RegistryIndex)
		}
		tierCost := int16(slot + 1)
		offers[slot] = EnchantmentOffer{
			Slot:          slot,
			Cost:          int16(cost),
			LapisCost:     tierCost,
			LevelCost:     tierCost,
			Enchantments:  enchs,
			ClueEnchantID: clueRegID,
			ClueLevel:     int16(clue.Level),
		}
	}
	return offers
}

func calcSlotEnchantCost(rng *rand.Rand, slot, bookshelves int) int {
	base := rng.Intn(8) + 1 + (bookshelves >> 1) + rng.Intn(bookshelves+1)
	switch slot {
	case 0:
		c := base / 3
		if c < 1 {
			c = 1
		}
		return c
	case 1:
		return (base*2)/3 + 1
	default:
		minBottom := bookshelves * 2
		if base > minBottom {
			return base
		}
		return minBottom
	}
}

func selectTableEnchantments(itemName string, cost, enchantability int, rng *rand.Rand) []EnchantmentInstance {
	if enchantability <= 0 || cost <= 0 {
		return nil
	}
	// Vanilla modified enchantment level:
	// cost + 1 + rng.Intn(enchantability/4 + 1) + rng.Intn(enchantability/4 + 1),
	// scaled by a triangular bonus in [0.85, 1.15].
	q := enchantability/4 + 1
	modLevel := cost + 1 + rng.Intn(q) + rng.Intn(q)
	bonus := (rng.Float64() + rng.Float64() - 1.0) * 0.15
	finalLevel := int(math.Round(float64(modLevel) * (1.0 + bonus)))
	if finalLevel < 1 {
		finalLevel = 1
	}

	candidates := availableTableEnchantments(itemName, finalLevel)
	if len(candidates) == 0 {
		return nil
	}

	var chosen []EnchantmentInstance
	first, ok := pickWeightedEnchantment(candidates, rng)
	if !ok {
		return nil
	}
	chosen = append(chosen, first)

	// Chance for additional enchantments decreases as finalLevel is halved.
	for rng.Intn(50) <= finalLevel {
		// Filter out candidates incompatible with already-chosen enchantments.
		var filtered []EnchantmentInstance
		for _, cand := range candidates {
			compat := true
			for _, ex := range chosen {
				if !AreEnchantmentsCompatible(cand.ID, ex.ID) {
					compat = false
					break
				}
			}
			if compat {
				filtered = append(filtered, cand)
			}
		}
		if len(filtered) == 0 {
			break
		}
		next, ok := pickWeightedEnchantment(filtered, rng)
		if !ok {
			break
		}
		chosen = append(chosen, next)
		finalLevel /= 2
	}
	return chosen
}

func availableTableEnchantments(itemName string, modifiedLevel int) []EnchantmentInstance {
	reg := DefaultEnchantmentRegistry()
	var list []EnchantmentInstance
	for _, def := range reg.defs {
		if !def.InTable || def.Curse {
			continue
		}
		if !CanEnchantItem(def.ID, itemName, false) {
			continue
		}
		for lvl := def.MaxLevel; lvl >= 1; lvl-- {
			if modifiedLevel >= def.MinCost(lvl) && modifiedLevel <= def.MaxCost(lvl) {
				list = append(list, EnchantmentInstance{ID: def.ID, Level: lvl})
				break
			}
		}
	}
	return list
}

func pickWeightedEnchantment(candidates []EnchantmentInstance, rng *rand.Rand) (EnchantmentInstance, bool) {
	totalWeight := 0
	for _, c := range candidates {
		if def, ok := EnchantmentByID(c.ID); ok && def.Weight > 0 {
			totalWeight += def.Weight
		}
	}
	if totalWeight <= 0 {
		return EnchantmentInstance{}, false
	}
	roll := rng.Intn(totalWeight)
	for _, c := range candidates {
		def, ok := EnchantmentByID(c.ID)
		if !ok || def.Weight <= 0 {
			continue
		}
		roll -= def.Weight
		if roll < 0 {
			return c, true
		}
	}
	return candidates[0], true
}
