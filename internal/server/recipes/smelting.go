package recipes

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"sync"

	"regionio/internal/world"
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

// SmeltTypeIndex returns the compact index (0..3) for a cooking recipe type, or -1 if unknown.
func SmeltTypeIndex(recipeType string) int {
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
	switch CanonicalResourceName(recipeType) {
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

// FurnaceRecipeTypeIndex maps a furnace block entity ID to its compact cooking recipe type index.
func FurnaceRecipeTypeIndex(blockEntityID string) int {
	switch blockEntityID {
	case "minecraft:furnace":
		return smeltTypeSmelting
	case "minecraft:blast_furnace":
		return smeltTypeBlasting
	case "minecraft:smoker":
		return smeltTypeSmoking
	}
	switch CanonicalResourceName(blockEntityID) {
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

	// Precomputed O(1) lookup tables built once by BuildSmeltingBook (read-only after build).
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

// NewSmeltingBook constructs a custom SmeltingBook from caller-supplied recipes
// and fuel table. When buildIndexes is true, O(1) lookup tables are precomputed.
func NewSmeltingBook(recs []*SmeltingRecipe, fuels map[string]int16, buildIndexes bool) *SmeltingBook {
	book := &SmeltingBook{
		recipes: make([]*SmeltingRecipe, 0, len(recs)),
		byName:  make(map[string]*SmeltingRecipe, len(recs)),
		byType:  make(map[string][]*SmeltingRecipe, 4),
		fuels:   make(map[string]int16, len(fuels)),
	}
	for k, v := range fuels {
		book.fuels[CanonicalResourceName(k)] = v
	}
	for _, rec := range recs {
		if rec == nil {
			continue
		}
		book.recipes = append(book.recipes, rec)
		book.byName[rec.Name] = rec
		book.byType[rec.Type] = append(book.byType[rec.Type], rec)
	}
	if buildIndexes {
		book.buildLookupIndexes()
	}
	return book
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
		pack := MustDefaultRecipePack("smelting recipes")
		book, err := pack.BuildSmeltingBook()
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
	pack, err := LoadRecipePack(zipBytes)
	if err != nil {
		return nil, err
	}
	return pack.BuildSmeltingBook()
}

// BuildSmeltingBook builds a SmeltingBook from the pre-parsed RecipePack.
func (p *RecipePack) BuildSmeltingBook() (*SmeltingBook, error) {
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

// IsIndexed reports whether O(1) lookup tables are populated on b.
func (b *SmeltingBook) IsIndexed() bool {
	return b != nil && b.indexed
}

// All returns a copy of all loaded cooking recipes.
func (b *SmeltingBook) All() []*SmeltingRecipe {
	if b == nil {
		return nil
	}
	out := make([]*SmeltingRecipe, len(b.recipes))
	copy(out, b.recipes)
	return out
}

// ByType returns a copy of all loaded cooking recipes of the given type.
func (b *SmeltingBook) ByType(recipeType string) []*SmeltingRecipe {
	if b == nil {
		return nil
	}
	recs := b.byType[CanonicalResourceName(recipeType)]
	out := make([]*SmeltingRecipe, len(recs))
	copy(out, recs)
	return out
}

// RecipeTypes returns the sorted list of cooking recipe types present in b.
func (b *SmeltingBook) RecipeTypes() []string {
	if b == nil {
		return nil
	}
	types := make([]string, 0, len(b.byType))
	for t := range b.byType {
		types = append(types, t)
	}
	sort.Strings(types)
	return types
}

// Fuels returns a copy of the fuel burn-time table (canonical item ID -> ticks).
func (b *SmeltingBook) Fuels() map[string]int16 {
	if b == nil {
		return nil
	}
	out := make(map[string]int16, len(b.fuels))
	for k, v := range b.fuels {
		out[k] = v
	}
	return out
}

// BucketStack returns the pre-resolved single empty bucket stack.
func (b *SmeltingBook) BucketStack() world.ItemStack {
	if b == nil {
		return world.ItemStack{}
	}
	return b.bucketStack
}

// WaterBucketStack returns the pre-resolved single water bucket stack.
func (b *SmeltingBook) WaterBucketStack() world.ItemStack {
	if b == nil {
		return world.ItemStack{}
	}
	return b.waterBucketStack
}

// IsBucket reports whether stack is an empty minecraft:bucket.
func (b *SmeltingBook) IsBucket(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	if b != nil && b.indexed && b.bucketItemID > 0 && stack.ItemID > 0 {
		return stack.ItemID == b.bucketItemID
	}
	return stack.ID == "minecraft:bucket" || stack.ResolvedID() == "minecraft:bucket"
}

// IsLavaBucket reports whether stack is a minecraft:lava_bucket.
func (b *SmeltingBook) IsLavaBucket(stack world.ItemStack) bool {
	if stack.IsEmpty() {
		return false
	}
	if b != nil && b.indexed && b.lavaBucketItemID > 0 && stack.ItemID > 0 {
		return stack.ItemID == b.lavaBucketItemID
	}
	return stack.ID == "minecraft:lava_bucket" || stack.ResolvedID() == "minecraft:lava_bucket"
}

// IsWetSponge reports whether stack is a minecraft:wet_sponge.
func (b *SmeltingBook) IsWetSponge(stack world.ItemStack) bool {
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
	rtype := CanonicalResourceName(header.Type)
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
		Name:        CanonicalResourceName(name),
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
		fuels[CanonicalResourceName(id)] = ticks
	}
	addTag := func(tag string, ticks int16) {
		for _, item := range tags[CanonicalResourceName(tag)] {
			fuels[CanonicalResourceName(item)] = ticks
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
		delete(fuels, CanonicalResourceName(nonFlammable))
	}
	return fuels
}

// DefaultCookTimeForRecipeType returns the default cooking duration in ticks for
// a cooking recipe type.
func DefaultCookTimeForRecipeType(recipeType string) int16 {
	switch SmeltTypeIndex(recipeType) {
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
	return smeltTypeNames[FurnaceRecipeTypeIndex(blockEntityID)]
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
	canonical := CanonicalResourceName(name)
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

// MatchByTypeIndex finds the cooking recipe matching compact typeIdx and input.
func (b *SmeltingBook) MatchByTypeIndex(typeIdx int, input world.ItemStack) (*SmeltingRecipe, bool) {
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
	tIdx := SmeltTypeIndex(recipeType)
	if tIdx != smeltTypeInvalid {
		return b.MatchByTypeIndex(tIdx, input)
	}
	rtype := CanonicalResourceName(recipeType)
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

// FurnaceFuelBurnDurationByType returns the burn duration in ticks for stack
// inside the furnace identified by compact typeIdx.
func (b *SmeltingBook) FurnaceFuelBurnDurationByType(typeIdx int, stack world.ItemStack) int16 {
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
	return DefaultSmeltingBook().FurnaceFuelBurnDurationByType(FurnaceRecipeTypeIndex(blockEntityID), stack)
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
	return book.FuelBurnDuration(stack) > 0 || book.IsBucket(stack)
}

// MatchSmeltingRecipe finds the matching recipe for input in a furnace of type
// blockEntityID ("minecraft:furnace", "minecraft:blast_furnace", or "minecraft:smoker").
func MatchSmeltingRecipe(blockEntityID string, input world.ItemStack) (*SmeltingRecipe, bool) {
	return DefaultSmeltingBook().MatchByTypeIndex(FurnaceRecipeTypeIndex(blockEntityID), input)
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
