package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// Furnace ContainerData property indices in ClientboundContainerSetDataPacket (0x13),
// matching vanilla AbstractFurnaceBlockEntity.dataAccess.
const (
	FurnaceDataLitTimeRemaining int16 = 0
	FurnaceDataLitTotalTime     int16 = 1
	FurnaceDataCookingTimer     int16 = 2
	FurnaceDataCookingTotalTime int16 = 3
)

// Default cooking durations in game ticks (20 ticks = 1 second).
const (
	DefaultSmeltingCookTime int16 = 200
	DefaultBlastingCookTime int16 = 100
	DefaultSmokingCookTime  int16 = 100
	DefaultCampfireCookTime int16 = 600
)

// SmeltingRecipe represents one parsed vanilla smelting, blasting, smoking, or campfire_cooking recipe.
type SmeltingRecipe struct {
	Name        string
	Type        string // "minecraft:smelting", "minecraft:blasting", "minecraft:smoking", or "minecraft:campfire_cooking"
	Category    string
	Group       string
	Ingredient  Ingredient
	Result      world.ItemStack
	Experience  float32
	CookingTime int16
}

const (
	smeltTypeInvalid  = -1
	smeltTypeSmelting = 0
	smeltTypeBlasting = 1
	smeltTypeSmoking  = 2
	smeltTypeCampfire = 3
	smeltTypeCount    = 4
)

var smeltTypeNames = [smeltTypeCount]string{
	smeltTypeSmelting: "minecraft:smelting",
	smeltTypeBlasting: "minecraft:blasting",
	smeltTypeSmoking:  "minecraft:smoking",
	smeltTypeCampfire: "minecraft:campfire_cooking",
}

func smeltTypeIndex(recipeType string) int {
	switch recipeType {
	case "minecraft:smelting":
		return smeltTypeSmelting
	case "minecraft:blasting":
		return smeltTypeBlasting
	case "minecraft:smoking":
		return smeltTypeSmoking
	case "minecraft:campfire_cooking":
		return smeltTypeCampfire
	}
	switch canonicalResourceName(recipeType) {
	case "minecraft:smelting":
		return smeltTypeSmelting
	case "minecraft:blasting":
		return smeltTypeBlasting
	case "minecraft:smoking":
		return smeltTypeSmoking
	case "minecraft:campfire_cooking":
		return smeltTypeCampfire
	default:
		return smeltTypeInvalid
	}
}

func furnaceRecipeTypeIndex(blockEntityID string) int {
	switch blockEntityID {
	case "minecraft:furnace":
		return smeltTypeSmelting
	case "minecraft:blast_furnace":
		return smeltTypeBlasting
	case "minecraft:smoker":
		return smeltTypeSmoking
	}
	switch canonicalResourceName(blockEntityID) {
	case "minecraft:blast_furnace":
		return smeltTypeBlasting
	case "minecraft:smoker":
		return smeltTypeSmoking
	default:
		return smeltTypeSmelting
	}
}

// SmeltingBook holds all smelting, blasting, and smoking recipes and fuel values
// loaded from the embedded 26.1.2 datapack.
type SmeltingBook struct {
	recipes []*SmeltingRecipe
	byName  map[string]*SmeltingRecipe
	byType  map[string][]*SmeltingRecipe
	fuels   map[string]int16

	// Precomputed O(1) lookup tables built once by buildSmeltingBook (read-only after build).
	indexed          bool
	byItemID         [smeltTypeCount][]*SmeltingRecipe
	byItemName       [smeltTypeCount]map[string]*SmeltingRecipe
	bySmeltResult    map[string]*SmeltingRecipe
	fuelByItemID     []int16
	bucketItemID     int32
	lavaBucketItemID int32
	wetSpongeItemID  int32
	bucketStack      world.ItemStack
	waterBucketStack world.ItemStack
}

var (
	defaultSmeltingOnce sync.Once
	defaultSmeltingBook *SmeltingBook
)

// DefaultSmeltingBook returns the singleton SmeltingBook loaded from the
// embedded vanilla 26.1.2 datapack archive.
func DefaultSmeltingBook() *SmeltingBook {
	defaultSmeltingOnce.Do(func() {
		// The shared pack registers all item IDs from items.json while it loads.
		pack := mustDefaultRecipePack("smelting recipes")
		book, err := pack.buildSmeltingBook()
		if err != nil {
			panic(fmt.Sprintf("server: loading embedded smelting recipes: %v", err))
		}
		defaultSmeltingBook = book
	})
	return defaultSmeltingBook
}

type rawCookingRecipeFile struct {
	Type        string          `json:"type"`
	Category    string          `json:"category"`
	Group       string          `json:"group"`
	Ingredient  json.RawMessage `json:"ingredient"`
	Result      rawRecipeResult `json:"result"`
	Experience  float32         `json:"experience"`
	CookingTime int             `json:"cookingtime"`
}

// LoadSmeltingBookFromZip parses smelting, blasting, and smoking recipes and
// builds the vanilla 26.1.2 fuel burn-time table from a datapack zip archive.
func LoadSmeltingBookFromZip(zipBytes []byte) (*SmeltingBook, error) {
	pack, err := loadRecipePack(zipBytes)
	if err != nil {
		return nil, err
	}
	return pack.buildSmeltingBook()
}

func (p *recipePack) buildSmeltingBook() (*SmeltingBook, error) {
	book := &SmeltingBook{
		recipes: make([]*SmeltingRecipe, 0, 128),
		byName:  make(map[string]*SmeltingRecipe, 128),
		byType:  make(map[string][]*SmeltingRecipe, 3),
		fuels:   buildVanillaFuelTable(p.tags),
	}

	for _, rf := range p.recipes {
		if rf.headerErr != nil {
			return nil, fmt.Errorf("smelting recipe %s: %w", rf.name, rf.headerErr)
		}
		switch rf.rtype {
		case "minecraft:smelting", "minecraft:blasting", "minecraft:smoking", "minecraft:campfire_cooking":
		default:
			continue
		}
		rec, ok, err := parseSmeltingRecipe(rf.name, rf.data, p.tags)
		if err != nil {
			return nil, fmt.Errorf("smelting recipe %s: %w", rf.name, err)
		}
		if !ok {
			continue
		}
		book.recipes = append(book.recipes, rec)
		book.byName[rec.Name] = rec
		book.byType[rec.Type] = append(book.byType[rec.Type], rec)
	}
	book.buildLookupIndexes()
	return book, nil
}

func (b *SmeltingBook) buildLookupIndexes() {
	b.bySmeltResult = make(map[string]*SmeltingRecipe, len(b.byType["minecraft:smelting"]))
	for _, rec := range b.byType["minecraft:smelting"] {
		resID := rec.Result.ResolvedID()
		if _, exists := b.bySmeltResult[resID]; !exists {
			b.bySmeltResult[resID] = rec
		}
	}

	for tIdx, rtype := range smeltTypeNames {
		recs := b.byType[rtype]
		byName := make(map[string]*SmeltingRecipe, len(recs)*2)
		maxID := int32(0)
		// Preserve exact first-match order from b.byType[rtype].
		for _, rec := range recs {
			for allowed := range rec.Ingredient.Allowed {
				if _, exists := byName[allowed]; !exists {
					byName[allowed] = rec
				}
				if id, ok := world.ItemNameToID(allowed); ok && id > maxID {
					maxID = id
				}
			}
		}
		var byID []*SmeltingRecipe
		if maxID > 0 {
			byID = make([]*SmeltingRecipe, int(maxID)+1)
			for _, rec := range recs {
				for allowed := range rec.Ingredient.Allowed {
					if id, ok := world.ItemNameToID(allowed); ok && id > 0 && byID[id] == nil {
						byID[id] = rec
					}
				}
			}
		}
		b.byItemName[tIdx] = byName
		b.byItemID[tIdx] = byID
	}

	maxFuelID := int32(0)
	for name := range b.fuels {
		if id, ok := world.ItemNameToID(name); ok && id > maxFuelID {
			maxFuelID = id
		}
	}
	if maxFuelID > 0 {
		b.fuelByItemID = make([]int16, int(maxFuelID)+1)
		for name, ticks := range b.fuels {
			if id, ok := world.ItemNameToID(name); ok && id > 0 {
				b.fuelByItemID[id] = ticks
			}
		}
	}

	if id, ok := world.ItemNameToID("minecraft:bucket"); ok && id > 0 {
		b.bucketItemID = id
	}
	if id, ok := world.ItemNameToID("minecraft:lava_bucket"); ok && id > 0 {
		b.lavaBucketItemID = id
	}
	if id, ok := world.ItemNameToID("minecraft:wet_sponge"); ok && id > 0 {
		b.wetSpongeItemID = id
	}
	b.bucketStack = world.NewNamedItemStack("minecraft:bucket", 1)
	b.waterBucketStack = world.NewNamedItemStack("minecraft:water_bucket", 1)
	b.indexed = true
}

func (b *SmeltingBook) isBucket(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	if b != nil && b.indexed && b.bucketItemID > 0 && stack.ItemID > 0 {
		return stack.ItemID == b.bucketItemID
	}
	return stack.ID == "minecraft:bucket" || stack.ResolvedID() == "minecraft:bucket"
}

func (b *SmeltingBook) isLavaBucket(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	if b != nil && b.indexed && b.lavaBucketItemID > 0 && stack.ItemID > 0 {
		return stack.ItemID == b.lavaBucketItemID
	}
	return stack.ID == "minecraft:lava_bucket" || stack.ResolvedID() == "minecraft:lava_bucket"
}

func (b *SmeltingBook) isWetSponge(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	if b != nil && b.indexed && b.wetSpongeItemID > 0 && stack.ItemID > 0 {
		return stack.ItemID == b.wetSpongeItemID
	}
	return stack.ID == "minecraft:wet_sponge" || stack.ResolvedID() == "minecraft:wet_sponge"
}

func parseSmeltingRecipe(name string, data []byte, tags map[string][]string) (*SmeltingRecipe, bool, error) {
	var header struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return nil, false, err
	}
	rtype := canonicalResourceName(header.Type)
	if rtype != "minecraft:smelting" && rtype != "minecraft:blasting" && rtype != "minecraft:smoking" && rtype != "minecraft:campfire_cooking" {
		return nil, false, nil
	}

	var raw rawCookingRecipeFile
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, false, err
	}
	if raw.Result.ID == "" || len(raw.Ingredient) == 0 {
		return nil, false, nil
	}
	ing, err := parseIngredientSpec(raw.Ingredient, tags)
	if err != nil || ing.IsEmpty() {
		return nil, false, err
	}
	count := raw.Result.Count
	if count <= 0 {
		count = 1
	}
	resultStack := world.NewNamedItemStack(raw.Result.ID, count)
	if resultStack.IsEmpty() {
		return nil, false, nil
	}

	cookTime := int16(raw.CookingTime)
	if cookTime <= 0 {
		cookTime = DefaultCookTimeForRecipeType(rtype)
	}

	return &SmeltingRecipe{
		Name:        canonicalResourceName(name),
		Type:        rtype,
		Category:    raw.Category,
		Group:       raw.Group,
		Ingredient:  ing,
		Result:      resultStack,
		Experience:  raw.Experience,
		CookingTime: cookTime,
	}, true, nil
}

// buildVanillaFuelTable mirrors FuelValues.vanillaBurnTimes(smeltTime=200) from
// Minecraft 26.1.2, expanding item tags and removing #minecraft:non_flammable_wood.
func buildVanillaFuelTable(tags map[string][]string) map[string]int16 {
	fuels := make(map[string]int16, 256)
	addItem := func(id string, ticks int16) {
		fuels[canonicalResourceName(id)] = ticks
	}
	addTag := func(tag string, ticks int16) {
		for _, item := range tags[canonicalResourceName(tag)] {
			fuels[canonicalResourceName(item)] = ticks
		}
	}

	addItem("minecraft:lava_bucket", 20000)
	addItem("minecraft:coal_block", 16000)
	addItem("minecraft:blaze_rod", 2400)
	addItem("minecraft:coal", 1600)
	addItem("minecraft:charcoal", 1600)
	addTag("minecraft:logs", 300)
	addTag("minecraft:bamboo_blocks", 300)
	addTag("minecraft:planks", 300)
	addItem("minecraft:bamboo_mosaic", 300)
	addTag("minecraft:wooden_stairs", 300)
	addItem("minecraft:bamboo_mosaic_stairs", 300)
	addTag("minecraft:wooden_slabs", 150)
	addItem("minecraft:bamboo_mosaic_slab", 150)
	addTag("minecraft:wooden_trapdoors", 300)
	addTag("minecraft:wooden_pressure_plates", 300)
	addTag("minecraft:wooden_shelves", 300)
	addTag("minecraft:wooden_fences", 300)
	addTag("minecraft:fence_gates", 300)
	addItem("minecraft:note_block", 300)
	addItem("minecraft:bookshelf", 300)
	addItem("minecraft:chiseled_bookshelf", 300)
	addItem("minecraft:lectern", 300)
	addItem("minecraft:jukebox", 300)
	addItem("minecraft:chest", 300)
	addItem("minecraft:trapped_chest", 300)
	addItem("minecraft:crafting_table", 300)
	addItem("minecraft:daylight_detector", 300)
	addTag("minecraft:banners", 300)
	addItem("minecraft:bow", 300)
	addItem("minecraft:fishing_rod", 300)
	addItem("minecraft:ladder", 300)
	addTag("minecraft:signs", 200)
	addTag("minecraft:hanging_signs", 800)
	addItem("minecraft:wooden_shovel", 200)
	addItem("minecraft:wooden_sword", 200)
	addItem("minecraft:wooden_spear", 200)
	addItem("minecraft:wooden_hoe", 200)
	addItem("minecraft:wooden_axe", 200)
	addItem("minecraft:wooden_pickaxe", 200)
	addTag("minecraft:wooden_doors", 200)
	addTag("minecraft:boats", 1200)
	addTag("minecraft:wool", 100)
	addTag("minecraft:wooden_buttons", 100)
	addItem("minecraft:stick", 100)
	addTag("minecraft:saplings", 100)
	addItem("minecraft:bowl", 100)
	addTag("minecraft:wool_carpets", 67)
	addItem("minecraft:dried_kelp_block", 4001)
	addItem("minecraft:crossbow", 300)
	addItem("minecraft:bamboo", 50)
	addItem("minecraft:dead_bush", 100)
	addItem("minecraft:short_dry_grass", 100)
	addItem("minecraft:tall_dry_grass", 100)
	addItem("minecraft:scaffolding", 50)
	addItem("minecraft:loom", 300)
	addItem("minecraft:barrel", 300)
	addItem("minecraft:cartography_table", 300)
	addItem("minecraft:fletching_table", 300)
	addItem("minecraft:smithing_table", 300)
	addItem("minecraft:composter", 300)
	addItem("minecraft:azalea", 100)
	addItem("minecraft:flowering_azalea", 100)
	addItem("minecraft:mangrove_roots", 300)
	addItem("minecraft:leaf_litter", 100)

	// FuelValues.Builder.remove(ItemTags.NON_FLAMMABLE_WOOD)
	for _, nonFlammable := range tags["minecraft:non_flammable_wood"] {
		delete(fuels, canonicalResourceName(nonFlammable))
	}
	return fuels
}

// DefaultCookTimeForRecipeType returns the default cooking duration in ticks for
// a cooking recipe type.
func DefaultCookTimeForRecipeType(recipeType string) int16 {
	switch smeltTypeIndex(recipeType) {
	case smeltTypeBlasting:
		return DefaultBlastingCookTime
	case smeltTypeSmoking:
		return DefaultSmokingCookTime
	case smeltTypeCampfire:
		return DefaultCampfireCookTime
	default:
		return DefaultSmeltingCookTime
	}
}

// RecipeTypeForFurnaceID returns the cooking recipe type corresponding to a
// furnace block entity ID ("minecraft:furnace", "minecraft:blast_furnace", or
// "minecraft:smoker").
func RecipeTypeForFurnaceID(blockEntityID string) string {
	return smeltTypeNames[furnaceRecipeTypeIndex(blockEntityID)]
}

// Count returns the total number of loaded smelting, blasting, and smoking recipes.
func (b *SmeltingBook) Count() int {
	if b == nil {
		return 0
	}
	return len(b.recipes)
}

// Recipe looks up a cooking recipe by its resource identifier.
func (b *SmeltingBook) Recipe(name string) (*SmeltingRecipe, bool) {
	if b == nil {
		return nil, false
	}
	if rec, ok := b.byName[name]; ok {
		return rec, true
	}
	if b.indexed {
		if rec, ok := b.bySmeltResult[name]; ok {
			return rec, true
		}
	}
	canonical := canonicalResourceName(name)
	if canonical != name {
		if rec, ok := b.byName[canonical]; ok {
			return rec, true
		}
		if b.indexed {
			if rec, ok := b.bySmeltResult[canonical]; ok {
				return rec, true
			}
		}
	}
	if !b.indexed {
		for _, rec := range b.byType["minecraft:smelting"] {
			if rec.Result.ResolvedID() == canonical {
				return rec, true
			}
		}
	}
	return nil, false
}

func (b *SmeltingBook) matchByTypeIndex(typeIdx int, input world.ItemStack) (*SmeltingRecipe, bool) {
	if b == nil || typeIdx < 0 || typeIdx >= smeltTypeCount || input.IsEmpty() {
		return nil, false
	}
	if !b.indexed {
		for _, rec := range b.byType[smeltTypeNames[typeIdx]] {
			if rec.Ingredient.Matches(input) {
				return rec, true
			}
		}
		return nil, false
	}
	if id := input.ItemID; id > 0 {
		tbl := b.byItemID[typeIdx]
		if int(id) < len(tbl) {
			rec := tbl[id]
			return rec, rec != nil
		}
		if input.ID == "" {
			return nil, false
		}
	}
	byName := b.byItemName[typeIdx]
	if input.ID != "" {
		if rec, ok := byName[input.ID]; ok {
			return rec, true
		}
	}
	if rec, ok := byName[input.ResolvedID()]; ok {
		return rec, true
	}
	return nil, false
}

// Match finds the cooking recipe of recipeType ("minecraft:smelting",
// "minecraft:blasting", or "minecraft:smoking") that accepts input.
func (b *SmeltingBook) Match(recipeType string, input world.ItemStack) (*SmeltingRecipe, bool) {
	if b == nil || input.IsEmpty() {
		return nil, false
	}
	tIdx := smeltTypeIndex(recipeType)
	if tIdx != smeltTypeInvalid {
		return b.matchByTypeIndex(tIdx, input)
	}
	rtype := canonicalResourceName(recipeType)
	for _, rec := range b.byType[rtype] {
		if rec.Ingredient.Matches(input) {
			return rec, true
		}
	}
	return nil, false
}

// FuelBurnDuration returns the burn duration in ticks for stack in a standard
// furnace (200-tick base), or 0 if stack is not a fuel. Blast furnaces and
// smokers divide this duration by 2 (matching vanilla FuelValues.burnDuration /
// AbstractFurnaceBlockEntity.getBurnDuration).
func (b *SmeltingBook) FuelBurnDuration(stack world.ItemStack) int16 {
	if b == nil || stack.IsEmpty() {
		return 0
	}
	if b.indexed {
		if id := stack.ItemID; id > 0 {
			if int(id) < len(b.fuelByItemID) {
				return b.fuelByItemID[id]
			}
			if stack.ID == "" {
				return 0
			}
		}
		if stack.ID != "" {
			if dur, ok := b.fuels[stack.ID]; ok {
				return dur
			}
		}
	}
	return b.fuels[stack.ResolvedID()]
}

func (b *SmeltingBook) furnaceFuelBurnDurationByType(typeIdx int, stack world.ItemStack) int16 {
	base := b.FuelBurnDuration(stack)
	if base <= 0 {
		return 0
	}
	if typeIdx == smeltTypeBlasting || typeIdx == smeltTypeSmoking {
		return base / 2
	}
	return base
}

// FuelBurnDuration returns the vanilla 26.1.2 burn time in ticks for stack in a
// standard furnace, or 0 if stack is not fuel.
func FuelBurnDuration(stack world.ItemStack) int16 {
	return DefaultSmeltingBook().FuelBurnDuration(stack)
}

// FurnaceFuelBurnDuration returns the burn duration in ticks for stack inside
// the given furnace type ("minecraft:furnace" uses full duration;
// "minecraft:blast_furnace" and "minecraft:smoker" halve the duration matching
// vanilla's getBurnDuration).
func FurnaceFuelBurnDuration(blockEntityID string, stack world.ItemStack) int16 {
	return DefaultSmeltingBook().furnaceFuelBurnDurationByType(furnaceRecipeTypeIndex(blockEntityID), stack)
}

// IsFurnaceFuel reports whether stack has a positive fuel burn duration.
func IsFurnaceFuel(stack world.ItemStack) bool {
	return DefaultSmeltingBook().FuelBurnDuration(stack) > 0
}

// CanPlaceInFurnaceFuelSlot reports whether stack is allowed in slot 1 (fuel
// slot), matching vanilla FurnaceFuelSlot.mayPlace (any fuel or empty bucket).
func CanPlaceInFurnaceFuelSlot(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	book := DefaultSmeltingBook()
	return book.FuelBurnDuration(stack) > 0 || book.isBucket(stack)
}

// MatchSmeltingRecipe finds the matching recipe for input in a furnace of type
// blockEntityID ("minecraft:furnace", "minecraft:blast_furnace", or "minecraft:smoker").
func MatchSmeltingRecipe(blockEntityID string, input world.ItemStack) (*SmeltingRecipe, bool) {
	return DefaultSmeltingBook().matchByTypeIndex(furnaceRecipeTypeIndex(blockEntityID), input)
}

// --- Precomputed Furnace Block State Lookup Tables (Zero-Alloc Hot Path) ---

const (
	furnaceMetaNone        uint8 = 0
	furnaceMetaKindFurnace uint8 = 1
	furnaceMetaKindBlast   uint8 = 2
	furnaceMetaKindSmoker  uint8 = 3
	furnaceMetaKindMask    uint8 = 0x03
	furnaceMetaFacingShift uint8 = 2
	furnaceMetaFacingMask  uint8 = 0x03
	furnaceMetaLitBit      uint8 = 0x10
)

var (
	furnaceBlockEntityIDs = [4]string{
		"",
		"minecraft:furnace",
		"minecraft:blast_furnace",
		"minecraft:smoker",
	}
	furnaceMenuTypes = [4]int32{
		0,
		MenuTypeFurnace,
		MenuTypeBlastFurnace,
		MenuTypeSmoker,
	}
	furnaceMenuTitles = [4]string{
		"",
		"Furnace",
		"Blast Furnace",
		"Smoker",
	}

	furnaceLookupOnce           sync.Once
	furnaceBlockMetaTable       [65536]uint8
	furnaceStateByKindFacingLit [4][4][2]uint16
)

func initFurnaceLookupTables() {
	furnaceLookupOnce.Do(func() {
		facings := [4]string{"north", "south", "west", "east"}
		lits := [2]string{"false", "true"}
		props := map[string]string{"facing": "", "lit": ""}
		for kind := uint8(1); kind <= 3; kind++ {
			name := furnaceBlockEntityIDs[kind]
			for fIdx, facing := range facings {
				props["facing"] = facing
				for litIdx, litStr := range lits {
					props["lit"] = litStr
					st, ok := world.BlockStateIDByProperties(name, props)
					if !ok {
						continue
					}
					meta := kind | (uint8(fIdx) << furnaceMetaFacingShift)
					if litIdx == 1 {
						meta |= furnaceMetaLitBit
					}
					furnaceBlockMetaTable[st] = meta
					furnaceStateByKindFacingLit[kind][fIdx][litIdx] = st
				}
			}
		}
	})
}

func furnaceStateSetLitFast(state uint16, lit bool) (uint16, bool) {
	initFurnaceLookupTables()
	meta := furnaceBlockMetaTable[state]
	if meta == 0 {
		return state, false
	}
	kind := meta & furnaceMetaKindMask
	facing := (meta >> furnaceMetaFacingShift) & furnaceMetaFacingMask
	litIdx := 0
	if lit {
		litIdx = 1
	}
	next := furnaceStateByKindFacingLit[kind][facing][litIdx]
	if next == 0 {
		return world.SetFurnaceStateLit(state, lit)
	}
	return next, true
}

// IsFurnaceBlock reports whether state is a furnace, blast_furnace, or smoker.
func IsFurnaceBlock(state uint16) bool {
	initFurnaceLookupTables()
	return furnaceBlockMetaTable[state] != 0
}

// FurnaceMenuInfo returns the MenuType ID, canonical block entity ID, and
// default window title for a furnace, blast_furnace, or smoker block state.
func FurnaceMenuInfo(state uint16) (menuType int32, blockEntityID, title string, ok bool) {
	initFurnaceLookupTables()
	meta := furnaceBlockMetaTable[state]
	if meta == 0 {
		return 0, "", "", false
	}
	kind := meta & furnaceMetaKindMask
	return furnaceMenuTypes[kind], furnaceBlockEntityIDs[kind], furnaceMenuTitles[kind], true
}

func furnaceMenuAndTitleForID(blockEntityID string) (int32, string) {
	switch blockEntityID {
	case "minecraft:furnace":
		return MenuTypeFurnace, "Furnace"
	case "minecraft:blast_furnace":
		return MenuTypeBlastFurnace, "Blast Furnace"
	case "minecraft:smoker":
		return MenuTypeSmoker, "Smoker"
	}
	switch canonicalResourceName(blockEntityID) {
	case "minecraft:blast_furnace":
		return MenuTypeBlastFurnace, "Blast Furnace"
	case "minecraft:smoker":
		return MenuTypeSmoker, "Smoker"
	default:
		return MenuTypeFurnace, "Furnace"
	}
}

func furnaceIDForMenuType(menuType int32) string {
	switch menuType {
	case MenuTypeBlastFurnace:
		return "minecraft:blast_furnace"
	case MenuTypeSmoker:
		return "minecraft:smoker"
	default:
		return "minecraft:furnace"
	}
}

type furnaceKey struct {
	x, y, z int
}

type furnaceEntry struct {
	key furnaceKey
	f   *world.FurnaceBlockEntity
}

func compareFurnaceEntry(a, b furnaceEntry) int {
	if c := cmp.Compare(a.key.y, b.key.y); c != 0 {
		return c
	}
	if c := cmp.Compare(a.key.z, b.key.z); c != 0 {
		return c
	}
	return cmp.Compare(a.key.x, b.key.x)
}

type serverFurnaceState struct {
	mu             sync.Mutex
	loadedStore    bool
	loadedChunk    map[[2]int32]bool
	furnaces       map[furnaceKey]*world.FurnaceBlockEntity
	cachedEntries  []furnaceEntry
	entriesGen     uint64
	cachedGen      uint64
	boundOverworld atomic.Pointer[world.Cache]
}

var serverFurnaces sync.Map // map[*Server]*serverFurnaceState

type furnaceLitUpdate struct {
	x, y, z int
	isLit   bool
}

type furnaceViewerUpdate struct {
	x, y, z      int
	slotsChanged bool
	litRem       int16
	litTotal     int16
	cookTimer    int16
	cookTotal    int16
}

type activeFurnaceViewer struct {
	sess        *PlayerSession
	containerID int32
	key         furnaceKey
}

type furnaceTickContext struct {
	removed       []furnaceKey
	litUpdates    []furnaceLitUpdate
	compUpdates   []furnaceKey
	dirtyChunks   [][2]int32
	viewerUpdates []furnaceViewerUpdate
	blockChanges  []world.BlockChange
	lightChunks   []world.ChunkPos
	sessions      []*PlayerSession
	activeViewers []activeFurnaceViewer
}

func (ctx *furnaceTickContext) reset() {
	ctx.removed = ctx.removed[:0]
	ctx.litUpdates = ctx.litUpdates[:0]
	ctx.compUpdates = ctx.compUpdates[:0]
	ctx.dirtyChunks = ctx.dirtyChunks[:0]
	ctx.viewerUpdates = ctx.viewerUpdates[:0]
	ctx.blockChanges = ctx.blockChanges[:0]
	ctx.lightChunks = ctx.lightChunks[:0]
	clear(ctx.sessions)
	ctx.sessions = ctx.sessions[:0]
	clear(ctx.activeViewers)
	ctx.activeViewers = ctx.activeViewers[:0]
}

func (ctx *furnaceTickContext) addDirtyChunk(cx, cz int32) {
	ck := [2]int32{cx, cz}
	for _, existing := range ctx.dirtyChunks {
		if existing == ck {
			return
		}
	}
	ctx.dirtyChunks = append(ctx.dirtyChunks, ck)
}

func (ctx *furnaceTickContext) addLightChunk(cp world.ChunkPos) {
	for _, existing := range ctx.lightChunks {
		if existing == cp {
			return
		}
	}
	ctx.lightChunks = append(ctx.lightChunks, cp)
}

var furnaceTickCtxPool = sync.Pool{
	New: func() any {
		return &furnaceTickContext{}
	},
}

func acquireFurnaceTickContext() *furnaceTickContext {
	ctx := furnaceTickCtxPool.Get().(*furnaceTickContext)
	ctx.reset()
	return ctx
}

func releaseFurnaceTickContext(ctx *furnaceTickContext) {
	ctx.reset()
	furnaceTickCtxPool.Put(ctx)
}

func (s *Server) furnaceState() *serverFurnaceState {
	if v, ok := serverFurnaces.Load(s); ok {
		return v.(*serverFurnaceState)
	}
	actual, _ := serverFurnaces.LoadOrStore(s, &serverFurnaceState{
		loadedChunk: make(map[[2]int32]bool),
		furnaces:    make(map[furnaceKey]*world.FurnaceBlockEntity),
	})
	return actual.(*serverFurnaceState)
}

func (s *Server) furnaceOverworldCache(fs *serverFurnaceState) *world.Cache {
	if s == nil || s.chunks == nil {
		return nil
	}
	if fs.boundOverworld.Load() == s.chunks {
		return s.chunks
	}
	cache := s.BindNoteBlockAndJukeboxRedstone(world.DimensionOverworld)
	if cache != nil && cache == s.chunks {
		fs.boundOverworld.Store(cache)
	}
	return cache
}

func (fs *serverFurnaceState) rebuildCachedEntriesLocked() {
	n := len(fs.furnaces)
	if cap(fs.cachedEntries) < n {
		fs.cachedEntries = make([]furnaceEntry, 0, n)
	} else {
		clear(fs.cachedEntries)
		fs.cachedEntries = fs.cachedEntries[:0]
	}
	for k, f := range fs.furnaces {
		fs.cachedEntries = append(fs.cachedEntries, furnaceEntry{key: k, f: f})
	}
	if len(fs.cachedEntries) > 1 {
		slices.SortFunc(fs.cachedEntries, compareFurnaceEntry)
	}
	fs.cachedGen = fs.entriesGen
}

func (s *Server) activeFurnaceStore() *world.Store {
	if s == nil {
		return nil
	}
	if s.store != nil {
		return s.store
	}
	if s.chunks != nil {
		return s.chunks.Store()
	}
	return nil
}

func (s *Server) ensureFurnacesLoadedLocked(fs *serverFurnaceState) {
	if fs.loadedStore {
		return
	}
	fs.loadedStore = true
	store := s.activeFurnaceStore()
	if store == nil {
		return
	}
	persisted, err := store.LoadAllFurnaces()
	if err != nil {
		return
	}
	for _, f := range persisted {
		key := furnaceKey{f.X, f.Y, f.Z}
		if _, exists := fs.furnaces[key]; !exists {
			cp := f.Clone()
			fs.furnaces[key] = &cp
			fs.entriesGen++
		}
		fs.loadedChunk[[2]int32{int32(f.X >> 4), int32(f.Z >> 4)}] = true
	}
}

func (s *Server) ensureChunkFurnacesLoadedLocked(fs *serverFurnaceState, cx, cz int32) {
	s.ensureFurnacesLoadedLocked(fs)
	ck := [2]int32{cx, cz}
	if fs.loadedChunk[ck] {
		return
	}
	fs.loadedChunk[ck] = true
	if s == nil {
		return
	}
	var persisted []world.FurnaceBlockEntity
	var err error
	if s.chunks != nil {
		persisted, err = s.chunks.LoadChunkFurnaces(cx, cz)
	} else if store := s.activeFurnaceStore(); store != nil {
		persisted, err = store.LoadChunkFurnaces(cx, cz)
	}
	if err != nil {
		return
	}
	for _, f := range persisted {
		key := furnaceKey{f.X, f.Y, f.Z}
		if _, exists := fs.furnaces[key]; !exists {
			cp := f.Clone()
			fs.furnaces[key] = &cp
			fs.entriesGen++
		}
	}
}

func (s *Server) resolveFurnaceIDAt(x, y, z int, fallback string) string {
	if s != nil && s.chunks != nil {
		initFurnaceLookupTables()
		if meta := furnaceBlockMetaTable[s.chunks.GetBlock(x, y, z)]; meta != 0 {
			return furnaceBlockEntityIDs[meta&furnaceMetaKindMask]
		}
	}
	switch fallback {
	case "minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker":
		return fallback
	}
	if world.IsFurnaceBlockID(fallback) {
		return canonicalResourceName(fallback)
	}
	return "minecraft:furnace"
}

func (s *Server) getOrCreateFurnaceWithIDLocked(fs *serverFurnaceState, x, y, z int, resolvedID string) *world.FurnaceBlockEntity {
	s.ensureChunkFurnacesLoadedLocked(fs, int32(x>>4), int32(z>>4))
	key := furnaceKey{x, y, z}
	f := fs.furnaces[key]
	if f == nil {
		f = &world.FurnaceBlockEntity{
			ID:          resolvedID,
			X:           x,
			Y:           y,
			Z:           z,
			RecipesUsed: make(map[string]int32),
		}
		fs.furnaces[key] = f
		fs.entriesGen++
	} else if resolvedID != "" {
		f.ID = resolvedID
	}
	return f
}

func (s *Server) getOrCreateFurnaceLocked(fs *serverFurnaceState, x, y, z int, fallbackID string) *world.FurnaceBlockEntity {
	resolvedID := s.resolveFurnaceIDAt(x, y, z, fallbackID)
	return s.getOrCreateFurnaceWithIDLocked(fs, x, y, z, resolvedID)
}

func (s *Server) collectChunkFurnacesLocked(fs *serverFurnaceState, cx, cz int32) []world.FurnaceBlockEntity {
	var out []world.FurnaceBlockEntity
	for key, f := range fs.furnaces {
		if int32(key.x>>4) == cx && int32(key.z>>4) == cz && f != nil {
			out = append(out, f.Clone())
		}
	}
	return out
}

func (s *Server) persistChunkFurnaces(cx, cz int32) {
	_ = s.SaveChunkFurnaces(cx, cz)
}

// SaveChunkFurnaces persists all furnace block entities in chunk (cx, cz) into
// the chunk's `block_entities` NBT list.
func (s *Server) SaveChunkFurnaces(cx, cz int32) error {
	if s == nil || s.chunks == nil {
		return nil
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLocked(fs, cx, cz)
	list := s.collectChunkFurnacesLocked(fs, cx, cz)
	fs.mu.Unlock()
	return s.chunks.SaveChunkFurnaces(cx, cz, list)
}

// SaveFurnaces flushes all chunks containing furnace block entities to the
// underlying world store.
func (s *Server) SaveFurnaces() error {
	if s == nil || s.chunks == nil {
		return nil
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureFurnacesLoadedLocked(fs)
	byChunk := make(map[[2]int32][]world.FurnaceBlockEntity)
	for ck := range fs.loadedChunk {
		byChunk[ck] = nil
	}
	for key, f := range fs.furnaces {
		if f == nil {
			continue
		}
		ck := [2]int32{int32(key.x >> 4), int32(key.z >> 4)}
		byChunk[ck] = append(byChunk[ck], f.Clone())
	}
	fs.mu.Unlock()

	var firstErr error
	for ck, list := range byChunk {
		if err := s.chunks.SaveChunkFurnaces(ck[0], ck[1], list); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// FurnaceAt returns a snapshot of the furnace block entity at (x, y, z).
func (s *Server) FurnaceAt(x, y, z int) (world.FurnaceBlockEntity, bool) {
	if s == nil {
		return world.FurnaceBlockEntity{}, false
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLocked(fs, int32(x>>4), int32(z>>4))
	f := fs.furnaces[furnaceKey{x, y, z}]
	if f == nil {
		fs.mu.Unlock()
		if s.chunks != nil {
			initFurnaceLookupTables()
			if meta := furnaceBlockMetaTable[s.chunks.GetBlock(x, y, z)]; meta != 0 {
				return world.FurnaceBlockEntity{ID: furnaceBlockEntityIDs[meta&furnaceMetaKindMask], X: x, Y: y, Z: z}, true
			}
		}
		return world.FurnaceBlockEntity{}, false
	}
	cp := f.Clone()
	fs.mu.Unlock()
	return cp, true
}

// SetFurnaceState replaces or inserts the furnace block entity at (f.X, f.Y, f.Z)
// and persists it to the chunk's block_entities list.
func (s *Server) SetFurnaceState(f world.FurnaceBlockEntity) {
	if s == nil {
		return
	}
	fs := s.furnaceState()
	cache := s.furnaceOverworldCache(fs)
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLocked(fs, int32(f.X>>4), int32(f.Z>>4))
	cp := f.Clone()
	cp.ID = s.resolveFurnaceIDAt(f.X, f.Y, f.Z, f.ID)
	if cp.RecipesUsed == nil {
		cp.RecipesUsed = make(map[string]int32)
	}
	if cp.CookingTotalTime <= 0 && !cp.Items[world.FurnaceSlotInput].IsEmpty() {
		if rec, ok := MatchSmeltingRecipe(cp.ID, cp.Items[world.FurnaceSlotInput]); ok {
			cp.CookingTotalTime = rec.CookingTime
		}
	}
	fs.furnaces[furnaceKey{f.X, f.Y, f.Z}] = &cp
	fs.entriesGen++
	fs.mu.Unlock()
	s.syncFurnaceLitBlockStateAt(f.X, f.Y, f.Z, cp.LitTimeRemaining > 0)
	s.persistChunkFurnaces(int32(f.X>>4), int32(f.Z>>4))
	s.updateHopperComparatorsAndBroadcastWithCache(world.DimensionOverworld, cache, f.X, f.Y, f.Z, nil)
}

func (s *Server) syncFurnaceLitBlockStateAt(x, y, z int, wantLit bool) {
	if s == nil || s.chunks == nil {
		return
	}
	initFurnaceLookupTables()
	curState := s.chunks.GetBlock(x, y, z)
	meta := furnaceBlockMetaTable[curState]
	if meta == 0 {
		return
	}
	if ((meta & furnaceMetaLitBit) != 0) == wantLit {
		return
	}
	if nextState, ok := furnaceStateSetLitFast(curState, wantLit); ok && nextState != curState {
		_, _ = s.chunks.SetBlockWithLight(x, y, z, nextState)
		if s.hasConnectedPlayers() {
			s.broadcastBlockUpdateInDim(world.DimensionOverworld, x, y, z, nextState)
		}
	}
}

// FurnaceComparatorSignal returns the redstone comparator output (0..15) for a
// furnace block entity snapshot.
func FurnaceComparatorSignal(f world.FurnaceBlockEntity) int {
	return CalculateContainerComparatorSignal(f.Items[:])
}

// FurnaceComparatorSignalAt returns the redstone comparator output (0..15) for
// the furnace, blast_furnace, or smoker at (x, y, z).
func (s *Server) FurnaceComparatorSignalAt(x, y, z int) int {
	if s == nil {
		return 0
	}
	slots := s.FurnaceSlots(x, y, z)
	return CalculateContainerComparatorSignal(slots[:])
}

// FurnaceSlots returns a copy of the 3 slots (input, fuel, output) in the
// furnace at (x, y, z).
func (s *Server) FurnaceSlots(x, y, z int) [FurnaceSlotCount]world.ItemStack {
	if s == nil {
		return [FurnaceSlotCount]world.ItemStack{}
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLocked(fs, int32(x>>4), int32(z>>4))
	f := fs.furnaces[furnaceKey{x, y, z}]
	if f == nil {
		fs.mu.Unlock()
		return [FurnaceSlotCount]world.ItemStack{}
	}
	items := f.Items
	fs.mu.Unlock()
	return items
}

// SetFurnaceSlot updates slot (0=input, 1=fuel, 2=output) in the furnace at
// (x, y, z), resetting cooking progress when the input item changes (matching
// vanilla AbstractFurnaceBlockEntity.setItem).
func (s *Server) SetFurnaceSlot(x, y, z, slot int, stack world.ItemStack) bool {
	if s == nil || slot < 0 || slot >= FurnaceSlotCount {
		return false
	}
	fs := s.furnaceState()
	cache := s.furnaceOverworldCache(fs)
	var normalized world.ItemStack
	if !stack.IsEmpty() {
		normalized = world.NewItemStack(stack.ResolvedItemID(), stack.Count)
	}

	fs.mu.Lock()
	f := s.getOrCreateFurnaceLocked(fs, x, y, z, "")
	prev := f.Items[slot]
	f.Items[slot] = normalized
	if slot == world.FurnaceSlotInput {
		sameItem := !prev.IsEmpty() && !normalized.IsEmpty() && prev.ResolvedItemID() == normalized.ResolvedItemID()
		if !sameItem {
			f.CookingTimer = 0
			if rec, ok := MatchSmeltingRecipe(f.ID, normalized); ok {
				f.CookingTotalTime = rec.CookingTime
			} else {
				f.CookingTotalTime = 0
			}
		}
	}
	fs.mu.Unlock()

	s.persistChunkFurnaces(int32(x>>4), int32(z>>4))
	s.updateHopperComparatorsAndBroadcastWithCache(world.DimensionOverworld, cache, x, y, z, nil)
	return true
}

func (s *Server) setFurnaceSlotsBatch(x, y, z int, nextSlots [FurnaceSlotCount]world.ItemStack) {
	if s == nil {
		return
	}
	fs := s.furnaceState()
	cache := s.furnaceOverworldCache(fs)
	var norm [FurnaceSlotCount]world.ItemStack
	for i := 0; i < FurnaceSlotCount; i++ {
		if !nextSlots[i].IsEmpty() {
			norm[i] = world.NewItemStack(nextSlots[i].ResolvedItemID(), nextSlots[i].Count)
		}
	}

	fs.mu.Lock()
	f := s.getOrCreateFurnaceLocked(fs, x, y, z, "")
	anyChanged := false
	for slot := 0; slot < FurnaceSlotCount; slot++ {
		prev := f.Items[slot]
		if prev == norm[slot] {
			continue
		}
		anyChanged = true
		f.Items[slot] = norm[slot]
		if slot == world.FurnaceSlotInput {
			sameItem := !prev.IsEmpty() && !norm[slot].IsEmpty() && prev.ResolvedItemID() == norm[slot].ResolvedItemID()
			if !sameItem {
				f.CookingTimer = 0
				if rec, ok := MatchSmeltingRecipe(f.ID, norm[slot]); ok {
					f.CookingTotalTime = rec.CookingTime
				} else {
					f.CookingTotalTime = 0
				}
			}
		}
	}
	fs.mu.Unlock()

	if anyChanged {
		s.persistChunkFurnaces(int32(x>>4), int32(z>>4))
		s.updateHopperComparatorsAndBroadcastWithCache(world.DimensionOverworld, cache, x, y, z, nil)
	}
}

// DropFurnaceContents removes any stored furnace block entity at (x, y, z),
// closes any open furnace screens targeting that position, spawns non-empty
// input/fuel/output stacks as item entities in the world, spawns stored
// smelting XP orbs from RecipesUsed, and updates disk state.
func (s *Server) DropFurnaceContents(x, y, z int) {
	if s == nil {
		return
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLocked(fs, int32(x>>4), int32(z>>4))
	key := furnaceKey{x, y, z}
	f := fs.furnaces[key]
	if f != nil {
		delete(fs.furnaces, key)
		fs.entriesGen++
	}
	fs.mu.Unlock()

	// Close any viewer screens open on this furnace.
	if s.hasConnectedPlayers() {
		s.playersMu.RLock()
		sessions := make([]*PlayerSession, 0, len(s.players))
		for _, sess := range s.players {
			sessions = append(sessions, sess)
		}
		s.playersMu.RUnlock()
		for _, sess := range sessions {
			if cid, key, ok := openFurnaceForSession(sess); ok && key == (furnaceKey{x, y, z}) {
				_ = s.CloseContainer(sess, cid, true)
			}
		}
	}

	if f != nil {
		for _, st := range f.Items {
			if !st.IsEmpty() {
				s.SpawnItemEntity(float64(x)+0.5, float64(y)+0.25, float64(z)+0.5, st)
			}
		}
		if totalXP := calculateFurnaceRecipesXP(f.RecipesUsed); totalXP > 0 {
			s.SpawnExperienceOrbs(float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, int32(totalXP))
		}
		s.persistChunkFurnaces(int32(x>>4), int32(z>>4))
	}
	cache := s.furnaceOverworldCache(fs)
	s.updateHopperComparatorsAndBroadcastWithCache(world.DimensionOverworld, cache, x, y, z, nil)
}

func isFurnaceMenuType(menuType int32) bool {
	return menuType == MenuTypeFurnace || menuType == MenuTypeBlastFurnace || menuType == MenuTypeSmoker
}

// OpenFurnace opens the furnace, blast furnace, or smoker screen at (x, y, z)
// for session and sends open_screen, container_set_content, and the four
// container_set_data progress properties.
func (s *Server) OpenFurnace(session *PlayerSession, x, y, z int) (int32, error) {
	if s == nil || session == nil {
		return 0, errors.New("server: nil session")
	}
	_ = s.CloseContainer(session, 0, false)

	menuType := MenuTypeFurnace
	blockEntityID := "minecraft:furnace"
	title := "Furnace"
	if s.chunks != nil {
		if mt, id, t, ok := FurnaceMenuInfo(s.chunks.GetBlock(x, y, z)); ok {
			menuType, blockEntityID, title = mt, id, t
		}
	}

	fs := s.furnaceState()
	fs.mu.Lock()
	f := s.getOrCreateFurnaceLocked(fs, x, y, z, blockEntityID)
	menuType, title = furnaceMenuAndTitleForID(f.ID)
	if f.CustomName != "" {
		title = f.CustomName
	}
	fs.mu.Unlock()

	tr := getContainerTracker(session)
	tr.mu.Lock()
	tr.nextWindow = (tr.nextWindow % 100) + 1
	cid := tr.nextWindow
	tr.open = &OpenContainerState{
		ContainerID: cid,
		MenuType:    menuType,
		BlockX:      x,
		BlockY:      y,
		BlockZ:      z,
	}
	carried := tr.carried
	tr.mu.Unlock()

	if session.send != nil {
		if err := session.send(protocol.PlayOpenScreen, EncodeOpenScreen(cid, menuType, title)); err != nil {
			return cid, err
		}
		slots := s.buildFurnaceMenuSlots(session, x, y, z)
		stateID := session.NextContainerStateID()
		if err := session.send(protocol.PlayContainerSetContent, EncodeContainerContent(cid, stateID, slots, carried)); err != nil {
			return cid, err
		}
		if err := s.sendFurnaceDataProperties(session, cid, x, y, z); err != nil {
			return cid, err
		}
	}
	return cid, nil
}

func (s *Server) buildFurnaceMenuSlots(session *PlayerSession, x, y, z int) []world.ItemStack {
	furnaceSlots := s.FurnaceSlots(x, y, z)
	inv := session.Inventory()
	slots := make([]world.ItemStack, FurnaceMenuSlotCount)
	copy(slots[0:3], furnaceSlots[:])
	copy(slots[3:30], inv[9:36])
	copy(slots[30:39], inv[36:45])
	return slots
}

func (s *Server) sendFurnaceDataProperties(session *PlayerSession, containerID int32, x, y, z int) error {
	if session == nil || session.send == nil {
		return nil
	}
	var litRem, litTotal, cookTimer, cookTotal int16
	if s != nil {
		fs := s.furnaceState()
		fs.mu.Lock()
		s.ensureChunkFurnacesLoadedLocked(fs, int32(x>>4), int32(z>>4))
		if f := fs.furnaces[furnaceKey{x, y, z}]; f != nil {
			litRem = f.LitTimeRemaining
			litTotal = f.LitTotalTime
			cookTimer = f.CookingTimer
			cookTotal = f.CookingTotalTime
		}
		fs.mu.Unlock()
	}
	return sendFurnaceDataPropertyValues(session, containerID, litRem, litTotal, cookTimer, cookTotal)
}

func openFurnaceForSession(sess *PlayerSession) (containerID int32, key furnaceKey, ok bool) {
	if sess == nil {
		return 0, furnaceKey{}, false
	}
	v, loaded := playerContainers.Load(sess)
	if !loaded {
		return 0, furnaceKey{}, false
	}
	tr := v.(*playerContainerTracker)
	tr.mu.Lock()
	open := tr.open
	if open != nil && isFurnaceMenuType(open.MenuType) {
		containerID = open.ContainerID
		key = furnaceKey{open.BlockX, open.BlockY, open.BlockZ}
		ok = true
	}
	tr.mu.Unlock()
	return containerID, key, ok
}

func sendFurnaceDataPropertyValues(session *PlayerSession, containerID int32, litRem, litTotal, cookTimer, cookTotal int16) error {
	if session == nil || session.send == nil {
		return nil
	}
	if containerID >= 0 && containerID < 128 {
		cid := byte(containerID)
		buf := make([]byte, 20)
		// Property 0: LitTimeRemaining
		buf[0] = cid
		buf[1] = byte(uint16(FurnaceDataLitTimeRemaining) >> 8)
		buf[2] = byte(uint16(FurnaceDataLitTimeRemaining))
		buf[3] = byte(uint16(litRem) >> 8)
		buf[4] = byte(uint16(litRem))
		// Property 1: LitTotalTime
		buf[5] = cid
		buf[6] = byte(uint16(FurnaceDataLitTotalTime) >> 8)
		buf[7] = byte(uint16(FurnaceDataLitTotalTime))
		buf[8] = byte(uint16(litTotal) >> 8)
		buf[9] = byte(uint16(litTotal))
		// Property 2: CookingTimer
		buf[10] = cid
		buf[11] = byte(uint16(FurnaceDataCookingTimer) >> 8)
		buf[12] = byte(uint16(FurnaceDataCookingTimer))
		buf[13] = byte(uint16(cookTimer) >> 8)
		buf[14] = byte(uint16(cookTimer))
		// Property 3: CookingTotalTime
		buf[15] = cid
		buf[16] = byte(uint16(FurnaceDataCookingTotalTime) >> 8)
		buf[17] = byte(uint16(FurnaceDataCookingTotalTime))
		buf[18] = byte(uint16(cookTotal) >> 8)
		buf[19] = byte(uint16(cookTotal))

		if err := session.send(protocol.PlayContainerSetData, buf[0:5:5]); err != nil {
			return err
		}
		if err := session.send(protocol.PlayContainerSetData, buf[5:10:10]); err != nil {
			return err
		}
		if err := session.send(protocol.PlayContainerSetData, buf[10:15:15]); err != nil {
			return err
		}
		return session.send(protocol.PlayContainerSetData, buf[15:20:20])
	}
	props := [4]struct {
		id  int16
		val int16
	}{
		{FurnaceDataLitTimeRemaining, litRem},
		{FurnaceDataLitTotalTime, litTotal},
		{FurnaceDataCookingTimer, cookTimer},
		{FurnaceDataCookingTotalTime, cookTotal},
	}
	for _, p := range props {
		if err := session.send(protocol.PlayContainerSetData, EncodeContainerSetData(containerID, p.id, p.val)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) applyFurnaceClickLocked(session *PlayerSession, tr *playerContainerTracker, menuType int32, bx, by, bz, slot int, button int8, mode int32) {
	if slot < 0 || slot >= FurnaceMenuSlotCount {
		return
	}
	slots := s.buildFurnaceMenuSlots(session, bx, by, bz)
	prevOutput := slots[world.FurnaceSlotOutput]
	prevOutputCount := prevOutput.Count
	furnaceID := s.resolveFurnaceIDAt(bx, by, bz, furnaceIDForMenuType(menuType))

	switch mode {
	case ContainerInputPickup:
		switch slot {
		case world.FurnaceSlotOutput:
			// FurnaceResultSlot: players can only take items out, never place into slot 2.
			if !slots[slot].IsEmpty() {
				if tr.carried.IsEmpty() {
					if button == 1 {
						take := (slots[slot].Count + 1) / 2
						leave := slots[slot].Count - take
						tr.carried = world.NewItemStack(slots[slot].ResolvedItemID(), take)
						if leave <= 0 {
							slots[slot] = world.ItemStack{}
						} else {
							slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), leave)
						}
					} else {
						tr.carried = slots[slot]
						slots[slot] = world.ItemStack{}
					}
				} else if tr.carried.ResolvedItemID() == slots[slot].ResolvedItemID() {
					space := MaxItemStackSize - tr.carried.Count
					if space > 0 {
						take := slots[slot].Count
						if take > space {
							take = space
						}
						tr.carried = world.NewItemStack(tr.carried.ResolvedItemID(), tr.carried.Count+take)
						rem := slots[slot].Count - take
						if rem <= 0 {
							slots[slot] = world.ItemStack{}
						} else {
							slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), rem)
						}
					}
				}
			}
		case world.FurnaceSlotFuel:
			// FurnaceFuelSlot: taking out is always allowed; placing requires fuel or empty bucket.
			if tr.carried.IsEmpty() || CanPlaceInFurnaceFuelSlot(tr.carried) {
				if !tr.carried.IsEmpty() && tr.carried.ResolvedID() == "minecraft:bucket" && !slots[slot].IsEmpty() {
					break
				}
				slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
			}
		default:
			slots[slot], tr.carried = applyPickupSlot(slots[slot], tr.carried, button)
		}

	case ContainerInputQuickMove:
		if slot < FurnaceSlotCount {
			// Furnace slot (0..2) -> Player inventory (prefer hotbar 30..38, then main 3..29).
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 30, 39)
			slots[slot] = mergeIntoSlotSlice(slots, slots[slot], 3, 30)
		} else {
			// Player inventory (3..38) -> Furnace input (0), fuel (1), or toggle main/hotbar.
			clicked := slots[slot]
			if !clicked.IsEmpty() {
				if _, canSmelt := MatchSmeltingRecipe(furnaceID, clicked); canSmelt {
					slots[slot] = mergeIntoSlotSlice(slots, clicked, 0, 1)
				} else if CanPlaceInFurnaceFuelSlot(clicked) {
					slots[slot] = mergeIntoSlotSlice(slots, clicked, 1, 2)
				} else if slot >= 3 && slot < 30 {
					slots[slot] = mergeIntoSlotSlice(slots, clicked, 30, 39)
				} else if slot >= 30 && slot < 39 {
					slots[slot] = mergeIntoSlotSlice(slots, clicked, 3, 30)
				}
			}
		}

	case ContainerInputSwap:
		if slot != world.FurnaceSlotOutput {
			if button >= 0 && button < 9 {
				hotbarIdx := 30 + int(button)
				if slot == world.FurnaceSlotFuel && !slots[hotbarIdx].IsEmpty() && !CanPlaceInFurnaceFuelSlot(slots[hotbarIdx]) {
					break
				}
				slots[slot], slots[hotbarIdx] = slots[hotbarIdx], slots[slot]
			} else if button == 40 {
				offStack := session.InventorySlot(OffHandContainerSlot)
				if slot == world.FurnaceSlotFuel && !offStack.IsEmpty() && !CanPlaceInFurnaceFuelSlot(offStack) {
					break
				}
				slots[slot], offStack = offStack, slots[slot]
				session.SetInventorySlot(OffHandContainerSlot, offStack)
			}
		}

	case ContainerInputClone:
		if session.Snapshot().GameMode == GameModeCreative && tr.carried.IsEmpty() && !slots[slot].IsEmpty() {
			tr.carried = world.NewItemStack(slots[slot].ResolvedItemID(), MaxItemStackSize)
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
			} else {
				slots[slot] = world.NewItemStack(slots[slot].ResolvedItemID(), rem)
			}
			snap := session.Snapshot()
			s.SpawnItemEntity(snap.X, snap.Y+0.5, snap.Z, dropStack)
		}
	}

	s.setFurnaceSlotsBatch(bx, by, bz, [FurnaceSlotCount]world.ItemStack{slots[0], slots[1], slots[2]})
	if slots[world.FurnaceSlotOutput].Count < prevOutputCount {
		if xp := s.AwardFurnaceExperience(bx, by, bz); xp > 0 && session != nil {
			_ = s.AddPlayerExperience(session, int32(xp))
		}
		s.TriggerItemSmelted(session, prevOutput)
	}
	for i := 0; i < 27; i++ {
		session.SetInventorySlot(9+i, slots[3+i])
	}
	for i := 0; i < 9; i++ {
		session.SetInventorySlot(36+i, slots[30+i])
	}
}

func (s *Server) syncFurnaceViewers(actor *PlayerSession, bx, by, bz int) error {
	if !s.hasConnectedPlayers() {
		return nil
	}
	s.playersMu.RLock()
	sessions := make([]*PlayerSession, 0, len(s.players))
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	targetKey := furnaceKey{bx, by, bz}
	var firstErr error
	for _, sess := range sessions {
		if _, key, ok := openFurnaceForSession(sess); (ok && key == targetKey) || sess == actor {
			if err := s.syncOpenContainer(sess); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func (s *Server) broadcastFurnaceProgressValuesToViewers(bx, by, bz int, slotsChanged bool, litRem, litTotal, cookTimer, cookTotal int16) {
	s.playersMu.RLock()
	n := len(s.players)
	if n == 0 {
		s.playersMu.RUnlock()
		return
	}
	var stackSessions [8]*PlayerSession
	sessions := stackSessions[:0]
	if n > len(stackSessions) {
		sessions = make([]*PlayerSession, 0, n)
	}
	for _, sess := range s.players {
		sessions = append(sessions, sess)
	}
	s.playersMu.RUnlock()

	targetKey := furnaceKey{bx, by, bz}
	for _, sess := range sessions {
		cid, key, ok := openFurnaceForSession(sess)
		if !ok || key != targetKey {
			continue
		}
		if slotsChanged {
			_ = s.syncOpenContainer(sess)
		} else {
			_ = sendFurnaceDataPropertyValues(sess, cid, litRem, litTotal, cookTimer, cookTotal)
		}
	}
}

func isFurnaceIdleLocked(f *world.FurnaceBlockEntity) bool {
	return f.LitTimeRemaining <= 0 &&
		f.CookingTimer == 0 &&
		(f.Items[world.FurnaceSlotInput].IsEmpty() || f.Items[world.FurnaceSlotFuel].IsEmpty())
}

// TickFurnaceAt advances the furnace block entity at (x, y, z) by one game tick,
// matching vanilla 26.1.2 AbstractFurnaceBlockEntity.serverTick. It returns true
// if the furnace state, inventory, or lit block state changed.
func (s *Server) TickFurnaceAt(x, y, z int) bool {
	if s == nil {
		return false
	}
	initFurnaceLookupTables()
	resolvedID := ""
	if s.chunks != nil {
		state := s.chunks.GetBlock(x, y, z)
		meta := furnaceBlockMetaTable[state]
		if meta == 0 {
			// If a furnace block was removed from the world, drop its contents.
			s.DropFurnaceContents(x, y, z)
			return false
		}
		resolvedID = furnaceBlockEntityIDs[meta&furnaceMetaKindMask]
	}

	book := DefaultSmeltingBook()
	fs := s.furnaceState()
	fs.mu.Lock()
	f := s.getOrCreateFurnaceWithIDLocked(fs, x, y, z, resolvedID)
	changed, slotsChanged, litChanged, isLit := stepFurnaceTickLocked(f, book)
	litRem, litTotal, cookTimer, cookTotal := f.LitTimeRemaining, f.LitTotalTime, f.CookingTimer, f.CookingTotalTime
	fs.mu.Unlock()

	if !changed && !slotsChanged && !litChanged {
		return false
	}

	hasPlayers := s.hasConnectedPlayers()
	if litChanged && s.chunks != nil {
		curState := s.chunks.GetBlock(x, y, z)
		if newState, ok := furnaceStateSetLitFast(curState, isLit); ok && newState != curState {
			if valid, lightChunks := s.chunks.SetBlockWithLight(x, y, z, newState); valid && hasPlayers {
				s.broadcastBlockAndLightUpdate(x, y, z, newState, lightChunks)
			}
		}
	}

	if slotsChanged {
		cache := s.furnaceOverworldCache(fs)
		s.updateHopperComparatorsAndBroadcastWithCache(world.DimensionOverworld, cache, x, y, z, nil)
	}
	if (slotsChanged || litChanged) && s.chunks != nil && s.chunks.Store() != nil {
		s.persistChunkFurnaces(int32(x>>4), int32(z>>4))
	}
	if hasPlayers {
		s.broadcastFurnaceProgressValuesToViewers(x, y, z, slotsChanged, litRem, litTotal, cookTimer, cookTotal)
	}
	return changed
}

// TickFurnaces advances all tracked furnace block entities by one game tick and
// returns the number of furnaces whose state changed.
func (s *Server) TickFurnaces() int {
	if s == nil {
		return 0
	}
	initFurnaceLookupTables()
	book := DefaultSmeltingBook()
	fs := s.furnaceState()
	ctx := acquireFurnaceTickContext()
	defer releaseFurnaceTickContext(ctx)

	chunks := s.chunks
	hasBackingStore := chunks != nil && chunks.Store() != nil
	changedCount := 0

	fs.mu.Lock()
	if !fs.loadedStore {
		s.ensureFurnacesLoadedLocked(fs)
	}
	if len(fs.furnaces) == 0 {
		fs.mu.Unlock()
		return 0
	}
	if fs.cachedGen != fs.entriesGen || len(fs.cachedEntries) != len(fs.furnaces) {
		fs.rebuildCachedEntriesLocked()
	}

	for _, entry := range fs.cachedEntries {
		f := entry.f
		if f == nil || isFurnaceIdleLocked(f) {
			continue
		}
		k := entry.key
		if chunks != nil {
			st := chunks.GetBlock(k.x, k.y, k.z)
			meta := furnaceBlockMetaTable[st]
			if meta == 0 {
				ctx.removed = append(ctx.removed, k)
				continue
			}
			f.ID = furnaceBlockEntityIDs[meta&furnaceMetaKindMask]
		}
		changed, slotsChanged, litChanged, isLit := stepFurnaceTickLocked(f, book)
		if changed {
			changedCount++
		}
		if litChanged && chunks != nil {
			ctx.litUpdates = append(ctx.litUpdates, furnaceLitUpdate{
				x: k.x, y: k.y, z: k.z,
				isLit: isLit,
			})
		}
		if slotsChanged {
			ctx.compUpdates = append(ctx.compUpdates, k)
		}
		if (slotsChanged || litChanged) && hasBackingStore {
			ctx.addDirtyChunk(int32(k.x>>4), int32(k.z>>4))
		}
		if changed || slotsChanged {
			ctx.viewerUpdates = append(ctx.viewerUpdates, furnaceViewerUpdate{
				x: k.x, y: k.y, z: k.z,
				slotsChanged: slotsChanged,
				litRem:       f.LitTimeRemaining,
				litTotal:     f.LitTotalTime,
				cookTimer:    f.CookingTimer,
				cookTotal:    f.CookingTotalTime,
			})
		}
	}
	fs.mu.Unlock()

	if len(ctx.removed) == 0 && len(ctx.litUpdates) == 0 && len(ctx.compUpdates) == 0 &&
		len(ctx.dirtyChunks) == 0 && len(ctx.viewerUpdates) == 0 {
		return changedCount
	}

	for _, k := range ctx.removed {
		s.DropFurnaceContents(k.x, k.y, k.z)
	}

	hasPlayers := false
	if len(ctx.litUpdates) > 0 || len(ctx.viewerUpdates) > 0 {
		hasPlayers = s.hasConnectedPlayers()
	}

	if len(ctx.litUpdates) > 0 && chunks != nil {
		for _, lu := range ctx.litUpdates {
			curState := chunks.GetBlock(lu.x, lu.y, lu.z)
			if newState, ok := furnaceStateSetLitFast(curState, lu.isLit); ok && newState != curState {
				if valid, lightChunks := chunks.SetBlockWithLight(lu.x, lu.y, lu.z, newState); valid && hasPlayers {
					ctx.blockChanges = append(ctx.blockChanges, world.BlockChange{
						Pos:      world.BlockPos{X: lu.x, Y: lu.y, Z: lu.z},
						NewState: newState,
					})
					for _, lc := range lightChunks {
						ctx.addLightChunk(lc)
					}
				}
			}
		}
		if hasPlayers && (len(ctx.blockChanges) > 0 || len(ctx.lightChunks) > 0) {
			s.broadcastDimensionBlockChanges(world.DimensionOverworld, chunks, ctx.blockChanges, ctx.lightChunks)
		}
	}

	if len(ctx.compUpdates) > 0 {
		cache := s.furnaceOverworldCache(fs)
		for _, k := range ctx.compUpdates {
			s.updateHopperComparatorsAndBroadcastWithCache(world.DimensionOverworld, cache, k.x, k.y, k.z, nil)
		}
	}

	for _, ck := range ctx.dirtyChunks {
		s.persistChunkFurnaces(ck[0], ck[1])
	}

	if hasPlayers && len(ctx.viewerUpdates) > 0 {
		s.playersMu.RLock()
		for _, sess := range s.players {
			ctx.sessions = append(ctx.sessions, sess)
		}
		s.playersMu.RUnlock()

		for _, sess := range ctx.sessions {
			if cid, key, ok := openFurnaceForSession(sess); ok {
				ctx.activeViewers = append(ctx.activeViewers, activeFurnaceViewer{
					sess:        sess,
					containerID: cid,
					key:         key,
				})
			}
		}
		if len(ctx.activeViewers) > 0 {
			for _, vu := range ctx.viewerUpdates {
				vKey := furnaceKey{vu.x, vu.y, vu.z}
				for _, av := range ctx.activeViewers {
					if av.key != vKey {
						continue
					}
					if vu.slotsChanged {
						_ = s.syncOpenContainer(av.sess)
					} else {
						_ = sendFurnaceDataPropertyValues(av.sess, av.containerID, vu.litRem, vu.litTotal, vu.cookTimer, vu.cookTotal)
					}
				}
			}
		}
	}

	return changedCount
}

// StartFurnaceTicker runs a 20 TPS (50ms) background goroutine ticking all
// furnaces until ctx is cancelled or the server stops, then flushes furnace block entities.
func (s *Server) StartFurnaceTicker(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	if s == nil {
		close(done)
		return done
	}
	stopCh := s.StopCh()
	var ctxDone <-chan struct{}
	if ctx != nil {
		ctxDone = ctx.Done()
	}
	go func() {
		defer close(done)
		select {
		case <-ctxDone:
			if !s.closed.Load() {
				_ = s.SaveFurnaces()
			}
			return
		case <-stopCh:
			if !s.closed.Load() {
				_ = s.SaveFurnaces()
			}
			return
		default:
		}
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctxDone:
				if !s.closed.Load() {
					_ = s.SaveFurnaces()
				}
				return
			case <-stopCh:
				if !s.closed.Load() {
					_ = s.SaveFurnaces()
				}
				return
			case <-ticker.C:
				if s.closed.Load() {
					return
				}
				s.TickFurnaces()
			}
		}
	}()
	return done
}

func stepFurnaceTickLocked(f *world.FurnaceBlockEntity, book *SmeltingBook) (changed, slotsChanged, litChanged, isLit bool) {
	wasLit := f.LitTimeRemaining > 0
	if f.LitTimeRemaining > 0 {
		f.LitTimeRemaining--
		changed = true
	}
	isLit = f.LitTimeRemaining > 0

	input := f.Items[world.FurnaceSlotInput]
	fuel := f.Items[world.FurnaceSlotFuel]
	hasInput := !input.IsEmpty()
	hasFuel := !fuel.IsEmpty()

	if isLit || (hasFuel && hasInput) {
		typeIdx := furnaceRecipeTypeIndex(f.ID)
		var rec *SmeltingRecipe
		if hasInput {
			rec, _ = book.matchByTypeIndex(typeIdx, input)
		}
		if rec != nil && canFurnaceBurnOutput(f.Items[world.FurnaceSlotOutput], rec.Result) {
			if !isLit {
				burnDur := book.furnaceFuelBurnDurationByType(typeIdx, fuel)
				f.LitTimeRemaining = burnDur
				f.LitTotalTime = burnDur
				if burnDur > 0 {
					isLit = true
					changed = true
					slotsChanged = true
					consumeFurnaceFuel(&f.Items, book)
				}
			}
			if isLit {
				if f.CookingTotalTime <= 0 {
					f.CookingTotalTime = rec.CookingTime
				}
				f.CookingTimer++
				changed = true
				if f.CookingTimer >= f.CookingTotalTime {
					f.CookingTimer = 0
					f.CookingTotalTime = rec.CookingTime
					completeFurnaceBurn(&f.Items, rec.Result, book)
					if f.RecipesUsed == nil {
						f.RecipesUsed = make(map[string]int32)
					}
					f.RecipesUsed[rec.Name]++
					slotsChanged = true
				}
			} else if f.CookingTimer != 0 {
				f.CookingTimer = 0
				changed = true
			}
		} else if f.CookingTimer != 0 {
			f.CookingTimer = 0
			changed = true
		}
	} else if !isLit && f.CookingTimer > 0 {
		// Cool down by 2 ticks per tick when fuel runs out mid-smelt.
		next := f.CookingTimer - 2
		if next < 0 {
			next = 0
		}
		if f.CookingTotalTime > 0 && next > f.CookingTotalTime {
			next = f.CookingTotalTime
		}
		f.CookingTimer = next
		changed = true
	}

	litChanged = wasLit != isLit
	if litChanged {
		changed = true
	}
	return changed, slotsChanged, litChanged, isLit
}

func furnaceStackWithCount(stack world.ItemStack, count int32) world.ItemStack {
	if count <= 0 {
		return world.ItemStack{}
	}
	if stack.ItemID > 0 && stack.ID != "" {
		return world.ItemStack{ItemID: stack.ItemID, ID: stack.ID, Count: count}
	}
	return world.NewItemStack(stack.ResolvedItemID(), count)
}

func canFurnaceBurnOutput(currentOutput, recipeResult world.ItemStack) bool {
	if recipeResult.IsEmpty() {
		return false
	}
	if currentOutput.IsEmpty() {
		return true
	}
	if currentOutput.ItemID > 0 && recipeResult.ItemID > 0 {
		if currentOutput.ItemID != recipeResult.ItemID {
			return false
		}
	} else if currentOutput.ResolvedItemID() != recipeResult.ResolvedItemID() {
		return false
	}
	return currentOutput.Count+recipeResult.Count <= MaxItemStackSize
}

func consumeFurnaceFuel(items *[FurnaceSlotCount]world.ItemStack, book *SmeltingBook) {
	fuel := items[world.FurnaceSlotFuel]
	if fuel.IsEmpty() {
		return
	}
	wasLavaBucket := book.isLavaBucket(fuel)
	rem := fuel.Count - 1
	if rem <= 0 {
		if wasLavaBucket {
			if book != nil && !book.bucketStack.IsEmpty() {
				items[world.FurnaceSlotFuel] = book.bucketStack
			} else {
				items[world.FurnaceSlotFuel] = world.NewNamedItemStack("minecraft:bucket", 1)
			}
		} else {
			items[world.FurnaceSlotFuel] = world.ItemStack{}
		}
	} else {
		items[world.FurnaceSlotFuel] = furnaceStackWithCount(fuel, rem)
	}
}

func completeFurnaceBurn(items *[FurnaceSlotCount]world.ItemStack, result world.ItemStack, book *SmeltingBook) {
	input := items[world.FurnaceSlotInput]
	out := items[world.FurnaceSlotOutput]
	if out.IsEmpty() {
		items[world.FurnaceSlotOutput] = furnaceStackWithCount(result, result.Count)
	} else {
		items[world.FurnaceSlotOutput] = furnaceStackWithCount(out, out.Count+result.Count)
	}

	// Vanilla wet_sponge -> sponge special case: fills an empty bucket in the fuel slot with water.
	if book.isWetSponge(input) &&
		items[world.FurnaceSlotFuel].Count == 1 &&
		book.isBucket(items[world.FurnaceSlotFuel]) {
		if book != nil && !book.waterBucketStack.IsEmpty() {
			items[world.FurnaceSlotFuel] = book.waterBucketStack
		} else {
			items[world.FurnaceSlotFuel] = world.NewNamedItemStack("minecraft:water_bucket", 1)
		}
	}

	rem := input.Count - 1
	if rem <= 0 {
		items[world.FurnaceSlotInput] = world.ItemStack{}
	} else {
		items[world.FurnaceSlotInput] = furnaceStackWithCount(input, rem)
	}
}

func calculateFurnaceRecipesXP(used map[string]int32) int {
	if len(used) == 0 {
		return 0
	}
	book := DefaultSmeltingBook()
	totalXP := 0
	for recName, count := range used {
		if count <= 0 {
			continue
		}
		if rec, ok := book.Recipe(recName); ok && rec.Experience > 0 {
			raw := float64(count) * float64(rec.Experience)
			whole := int(math.Floor(raw))
			frac := raw - float64(whole)
			if frac >= 0.5 || (whole == 0 && frac > 0) {
				whole++
			}
			totalXP += whole
		}
	}
	return totalXP
}

// CalculateFurnaceRecipeExperience computes the exact vanilla 26.1.2
// AbstractFurnaceBlockEntity.createExperience XP award for recipeCount smelts
// of a recipe with per-item xp and random sample randFloat in [0, 1):
//
//	int i = Mth.floor((float)recipeCount * xp);
//	float f = Mth.frac((float)recipeCount * xp);
//	if (f != 0.0F && randFloat < f) ++i;
func CalculateFurnaceRecipeExperience(recipeCount int32, xp float32, randFloat float32) int {
	if recipeCount <= 0 || xp <= 0 {
		return 0
	}
	prod := float32(recipeCount) * xp
	whole := int(math.Floor(float64(prod)))
	frac := prod - float32(whole)
	if frac > 0 && randFloat < frac {
		whole++
	}
	return whole
}

// FurnaceRecipesUsedExperience returns the total smelting XP stored in used.
func FurnaceRecipesUsedExperience(used map[string]int32) int {
	return calculateFurnaceRecipesXP(used)
}

// AwardFurnaceExperience computes the total stored XP from a furnace's
// RecipesUsed map, clears the map, and spawns experience orbs at the furnace
// (matching AbstractFurnaceBlockEntity.getRecipesToAwardAndPopExperience).
func (s *Server) AwardFurnaceExperience(x, y, z int) int {
	if s == nil {
		return 0
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLocked(fs, int32(x>>4), int32(z>>4))
	f := fs.furnaces[furnaceKey{x, y, z}]
	if f == nil || len(f.RecipesUsed) == 0 {
		fs.mu.Unlock()
		return 0
	}
	used := f.RecipesUsed
	f.RecipesUsed = make(map[string]int32)
	fs.mu.Unlock()

	totalXP := calculateFurnaceRecipesXP(used)
	if totalXP > 0 {
		s.SpawnExperienceOrbs(float64(x)+0.5, float64(y)+0.5, float64(z)+0.5, int32(totalXP))
	}
	s.persistChunkFurnaces(int32(x>>4), int32(z>>4))
	return totalXP
}

// LoadFurnaces loads all persisted furnace block entities from disk and
// synchronizes their `lit` block states, cooking total times, and comparators.
func (s *Server) LoadFurnaces() error {
	if s == nil {
		return nil
	}
	s.BindNoteBlockAndJukeboxRedstone(world.DimensionOverworld)
	fs := s.furnaceState()
	fs.mu.Lock()
	fs.loadedStore = false
	s.ensureFurnacesLoadedLocked(fs)
	var loaded []world.FurnaceBlockEntity
	for _, f := range fs.furnaces {
		if f == nil {
			continue
		}
		if f.CookingTotalTime <= 0 && !f.Items[world.FurnaceSlotInput].IsEmpty() {
			if rec, ok := MatchSmeltingRecipe(f.ID, f.Items[world.FurnaceSlotInput]); ok {
				f.CookingTotalTime = rec.CookingTime
			}
		}
		loaded = append(loaded, f.Clone())
	}
	fs.mu.Unlock()

	for _, f := range loaded {
		s.syncFurnaceLitBlockStateAt(f.X, f.Y, f.Z, f.LitTimeRemaining > 0)
		s.updateHopperComparatorsAndBroadcast(world.DimensionOverworld, f.X, f.Y, f.Z)
	}
	return nil
}

// UnloadChunkFurnaces persists and removes all furnace block entities in chunk
// (cx, cz) from runtime memory when the chunk is unloaded.
func (s *Server) UnloadChunkFurnaces(cx, cz int32) error {
	if s == nil {
		return nil
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	list := s.collectChunkFurnacesLocked(fs, cx, cz)
	for key := range fs.furnaces {
		if int32(key.x>>4) == cx && int32(key.z>>4) == cz {
			delete(fs.furnaces, key)
			fs.entriesGen++
		}
	}
	delete(fs.loadedChunk, [2]int32{cx, cz})
	fs.mu.Unlock()

	if s.chunks != nil {
		return s.chunks.SaveChunkFurnaces(cx, cz, list)
	}
	return nil
}

// ReloadChunkFurnaces reloads furnace block entities for chunk (cx, cz) from
// disk and synchronizes their `lit` block states and comparator outputs.
func (s *Server) ReloadChunkFurnaces(cx, cz int32) error {
	if s == nil {
		return nil
	}
	s.BindNoteBlockAndJukeboxRedstone(world.DimensionOverworld)
	fs := s.furnaceState()
	fs.mu.Lock()
	delete(fs.loadedChunk, [2]int32{cx, cz})
	s.ensureChunkFurnacesLoadedLocked(fs, cx, cz)
	var chunkFurnaces []world.FurnaceBlockEntity
	for key, f := range fs.furnaces {
		if int32(key.x>>4) == cx && int32(key.z>>4) == cz && f != nil {
			if f.CookingTotalTime <= 0 && !f.Items[world.FurnaceSlotInput].IsEmpty() {
				if rec, ok := MatchSmeltingRecipe(f.ID, f.Items[world.FurnaceSlotInput]); ok {
					f.CookingTotalTime = rec.CookingTime
				}
			}
			chunkFurnaces = append(chunkFurnaces, f.Clone())
		}
	}
	fs.mu.Unlock()

	for _, f := range chunkFurnaces {
		s.syncFurnaceLitBlockStateAt(f.X, f.Y, f.Z, f.LitTimeRemaining > 0)
		s.updateHopperComparatorsAndBroadcast(world.DimensionOverworld, f.X, f.Y, f.Z)
	}
	return nil
}

// ChunkFurnaceBlockEntitiesNBT returns vanilla `block_entities` NBT compounds
// for all furnaces, blast furnaces, and smokers in chunk (cx, cz).
func (s *Server) ChunkFurnaceBlockEntitiesNBT(dim string, cx, cz int32) []*nbt.Compound {
	if s == nil {
		return nil
	}
	fs := s.furnaceState()
	fs.mu.Lock()
	s.ensureChunkFurnacesLoadedLocked(fs, cx, cz)
	list := s.collectChunkFurnacesLocked(fs, cx, cz)
	fs.mu.Unlock()

	out := make([]*nbt.Compound, 0, len(list))
	for _, f := range list {
		out = append(out, world.EncodeFurnaceBlockEntityNBT(f))
	}
	return out
}

// LoadChunkFurnaceBlockEntitiesNBT decodes and loads furnace block entities
// from a chunk's `block_entities` NBT list.
func (s *Server) LoadChunkFurnaceBlockEntitiesNBT(dim string, list []*nbt.Compound) int {
	if s == nil || len(list) == 0 {
		return 0
	}
	s.BindNoteBlockAndJukeboxRedstone(world.DimensionOverworld)
	fs := s.furnaceState()
	fs.mu.Lock()
	var loaded []world.FurnaceBlockEntity
	for _, c := range list {
		f, ok := world.DecodeFurnaceBlockEntityNBT(c)
		if !ok {
			continue
		}
		f.ID = s.resolveFurnaceIDAt(f.X, f.Y, f.Z, f.ID)
		if f.RecipesUsed == nil {
			f.RecipesUsed = make(map[string]int32)
		}
		if f.CookingTotalTime <= 0 && !f.Items[world.FurnaceSlotInput].IsEmpty() {
			if rec, ok := MatchSmeltingRecipe(f.ID, f.Items[world.FurnaceSlotInput]); ok {
				f.CookingTotalTime = rec.CookingTime
			}
		}
		cp := f.Clone()
		fs.furnaces[furnaceKey{f.X, f.Y, f.Z}] = &cp
		fs.entriesGen++
		fs.loadedChunk[[2]int32{int32(f.X >> 4), int32(f.Z >> 4)}] = true
		loaded = append(loaded, cp)
	}
	fs.mu.Unlock()

	for _, f := range loaded {
		s.syncFurnaceLitBlockStateAt(f.X, f.Y, f.Z, f.LitTimeRemaining > 0)
		s.updateHopperComparatorsAndBroadcast(world.DimensionOverworld, f.X, f.Y, f.Z)
	}
	return len(loaded)
}
