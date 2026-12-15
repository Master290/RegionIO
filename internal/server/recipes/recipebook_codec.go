package recipes

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

// RecipeBookType enum ordinals (net.minecraft.world.inventory.RecipeBookType)
// in protocol 775 (Minecraft 26.1.2).
const (
	RecipeBookTypeCrafting     int32 = 0
	RecipeBookTypeFurnace      int32 = 1
	RecipeBookTypeBlastFurnace int32 = 2
	RecipeBookTypeSmoker       int32 = 3
)

// BuiltInRegistries.RECIPE_BOOK_CATEGORY IDs in protocol 775 (26.1.2).
const (
	RecipeCategoryCraftingBuildingBlocks int32 = 0
	RecipeCategoryCraftingRedstone       int32 = 1
	RecipeCategoryCraftingEquipment      int32 = 2
	RecipeCategoryCraftingMisc           int32 = 3
	RecipeCategoryFurnaceFood            int32 = 4
	RecipeCategoryFurnaceBlocks          int32 = 5
	RecipeCategoryFurnaceMisc            int32 = 6
	RecipeCategoryBlastFurnaceBlocks     int32 = 7
	RecipeCategoryBlastFurnaceMisc       int32 = 8
	RecipeCategorySmokerFood             int32 = 9
	RecipeCategoryStonecutter            int32 = 10
	RecipeCategorySmithing               int32 = 11
	RecipeCategoryCampfire               int32 = 12
)

// BuiltInRegistries.RECIPE_DISPLAY IDs in protocol 775 (26.1.2).
const (
	RecipeDisplayTypeCraftingShapeless int32 = 0
	RecipeDisplayTypeCraftingShaped    int32 = 1
	RecipeDisplayTypeFurnace           int32 = 2
	RecipeDisplayTypeStonecutter       int32 = 3
	RecipeDisplayTypeSmithing          int32 = 4
)

// BuiltInRegistries.SLOT_DISPLAY IDs in protocol 775 (26.1.2).
const (
	SlotDisplayTypeEmpty             int32 = 0
	SlotDisplayTypeAnyFuel           int32 = 1
	SlotDisplayTypeWithAnyPotion     int32 = 2
	SlotDisplayTypeOnlyWithComponent int32 = 3
	SlotDisplayTypeItem              int32 = 4
	SlotDisplayTypeItemStack         int32 = 5
	SlotDisplayTypeTag               int32 = 6
	SlotDisplayTypeDyed              int32 = 7
	SlotDisplayTypeSmithingTrim      int32 = 8
	SlotDisplayTypeWithRemainder     int32 = 9
	SlotDisplayTypeComposite         int32 = 10
)

// ClientboundRecipeBookAddPacket.Entry bitflags in protocol 775 (26.1.2).
const (
	RecipeBookAddFlagNotification byte = 1 << 0 // 0x01: show toast notification
	RecipeBookAddFlagHighlight    byte = 1 << 1 // 0x02: highlight in recipe book until seen
)

// RecipeBookTypeSettings holds the GUI open and craftable-filter flags for one
// RecipeBookType tab.
type RecipeBookTypeSettings struct {
	Open      bool
	Filtering bool
}

// RecipeBookSettings holds the four vanilla recipe book UI settings matching
// net.minecraft.stats.RecipeBookSettings.
type RecipeBookSettings struct {
	Crafting     RecipeBookTypeSettings
	Furnace      RecipeBookTypeSettings
	BlastFurnace RecipeBookTypeSettings
	Smoker       RecipeBookTypeSettings
}

// TypeSettings returns the settings for the given RecipeBookType ordinal.
func (s RecipeBookSettings) TypeSettings(bookType int32) RecipeBookTypeSettings {
	switch bookType {
	case RecipeBookTypeCrafting:
		return s.Crafting
	case RecipeBookTypeFurnace:
		return s.Furnace
	case RecipeBookTypeBlastFurnace:
		return s.BlastFurnace
	case RecipeBookTypeSmoker:
		return s.Smoker
	default:
		return RecipeBookTypeSettings{}
	}
}

// WithTypeSettings returns a copy of s with the specified bookType updated.
func (s RecipeBookSettings) WithTypeSettings(bookType int32, open, filtering bool) (RecipeBookSettings, bool) {
	ts := RecipeBookTypeSettings{Open: open, Filtering: filtering}
	switch bookType {
	case RecipeBookTypeCrafting:
		s.Crafting = ts
	case RecipeBookTypeFurnace:
		s.Furnace = ts
	case RecipeBookTypeBlastFurnace:
		s.BlastFurnace = ts
	case RecipeBookTypeSmoker:
		s.Smoker = ts
	default:
		return s, false
	}
	return s, true
}

// RecipeBookAddEntry represents one entry in ClientboundRecipeBookAddPacket.
type RecipeBookAddEntry struct {
	DisplayID    int32
	Recipe       *CraftingRecipe
	Notification bool
	Highlight    bool
}

// Flags returns the protocol 775 byte bitmask for this entry.
func (e RecipeBookAddEntry) Flags() byte {
	var flags byte
	if e.Notification {
		flags |= RecipeBookAddFlagNotification
	}
	if e.Highlight {
		flags |= RecipeBookAddFlagHighlight
	}
	return flags
}

// RecipeDisplayIndex maps protocol 775 RecipeDisplayId indices, recipe names,
// group IDs, and item-acquisition unlocks for the crafting recipe book.
type RecipeDisplayIndex struct {
	byDisplayID []*CraftingRecipe
	toDisplayID map[string]int32
	groupToID   map[string]int32
	byItemID    map[string][]string // itemID -> sorted recipe names unlocked by acquiring itemID
}

var (
	defaultDisplayIdxOnce sync.Once
	defaultDisplayIdx     *RecipeDisplayIndex
)

// DefaultRecipeDisplayIndex returns the singleton RecipeDisplayIndex built from DefaultRecipeBook.
func DefaultRecipeDisplayIndex() *RecipeDisplayIndex {
	defaultDisplayIdxOnce.Do(func() {
		book := DefaultRecipeBook()
		idx := &RecipeDisplayIndex{
			byDisplayID: make([]*CraftingRecipe, len(book.recipes)),
			toDisplayID: make(map[string]int32, len(book.recipes)),
			groupToID:   make(map[string]int32, 64),
			byItemID:    make(map[string][]string, 512),
		}
		itemSet := make(map[string]map[string]bool, 512)
		addUnlock := func(itemID, recipeName string) {
			itemID = CanonicalResourceName(itemID)
			recipeName = CanonicalResourceName(recipeName)
			if itemID == "" || recipeName == "" {
				return
			}
			m := itemSet[itemID]
			if m == nil {
				m = make(map[string]bool)
				itemSet[itemID] = m
			}
			m[recipeName] = true
		}

		var nextGroupID int32 = 1
		for i, rec := range book.recipes {
			displayID := int32(i)
			idx.byDisplayID[i] = rec
			idx.toDisplayID[rec.Name] = displayID
			if g := strings.TrimSpace(rec.Group); g != "" {
				if _, exists := idx.groupToID[g]; !exists {
					idx.groupToID[g] = nextGroupID
					nextGroupID++
				}
			}

			// Unlock this recipe whenever any of its ingredient items or its result item is acquired.
			for _, ing := range rec.Pattern {
				for itemID := range ing.Allowed {
					addUnlock(itemID, rec.Name)
				}
			}
			for _, ing := range rec.Ingredients {
				for itemID := range ing.Allowed {
					addUnlock(itemID, rec.Name)
				}
			}
			if resID := rec.Result.ResolvedID(); resID != "" {
				addUnlock(resID, rec.Name)
			}
		}

		// Also link logs/stems/bamboo -> planks & crafting_table & stick so players
		// picking up their first log immediately unlock planks and basic wood recipes.
		for _, logItem := range book.TagItems("minecraft:logs") {
			addUnlock(logItem, "minecraft:crafting_table")
			addUnlock(logItem, "minecraft:stick")
		}
		for _, plankItem := range book.TagItems("minecraft:planks") {
			addUnlock(plankItem, "minecraft:crafting_table")
			addUnlock(plankItem, "minecraft:stick")
			addUnlock(plankItem, "minecraft:chest")
			addUnlock(plankItem, "minecraft:bowl")
			addUnlock(plankItem, "minecraft:wooden_pickaxe")
			addUnlock(plankItem, "minecraft:wooden_axe")
			addUnlock(plankItem, "minecraft:wooden_shovel")
			addUnlock(plankItem, "minecraft:wooden_hoe")
			addUnlock(plankItem, "minecraft:wooden_sword")
		}

		for itemID, recMap := range itemSet {
			list := make([]string, 0, len(recMap))
			for rName := range recMap {
				if _, ok := idx.toDisplayID[rName]; ok {
					list = append(list, rName)
				}
			}
			sort.Strings(list)
			idx.byItemID[itemID] = list
		}

		defaultDisplayIdx = idx
	})
	return defaultDisplayIdx
}

// RecipeByDisplayID looks up a CraftingRecipe by its protocol 775 RecipeDisplayId index.
func (idx *RecipeDisplayIndex) RecipeByDisplayID(displayID int32) (*CraftingRecipe, bool) {
	if idx == nil || displayID < 0 || int(displayID) >= len(idx.byDisplayID) {
		return nil, false
	}
	return idx.byDisplayID[displayID], true
}

// DisplayIDForRecipe returns the protocol 775 RecipeDisplayId index for a canonical recipe name.
func (idx *RecipeDisplayIndex) DisplayIDForRecipe(name string) (int32, bool) {
	if idx == nil {
		return 0, false
	}
	id, ok := idx.toDisplayID[CanonicalResourceName(name)]
	return id, ok
}

// HasRecipe reports whether the canonical recipe name exists in the display index.
func (idx *RecipeDisplayIndex) HasRecipe(name string) bool {
	_, ok := idx.DisplayIDForRecipe(name)
	return ok
}

// GroupID returns the assigned numeric group ID for a recipe group name.
func (idx *RecipeDisplayIndex) GroupID(group string) (int32, bool) {
	if idx == nil {
		return 0, false
	}
	gid, ok := idx.groupToID[strings.TrimSpace(group)]
	return gid, ok
}

// UnlocksForItem returns the sorted slice of recipe names unlocked when acquiring itemID.
func (idx *RecipeDisplayIndex) UnlocksForItem(itemID string) []string {
	if idx == nil {
		return nil
	}
	return idx.byItemID[CanonicalResourceName(itemID)]
}

// AllRecipes returns all indexed recipes in display-ID order (read-only).
func (idx *RecipeDisplayIndex) AllRecipes() []*CraftingRecipe {
	if idx == nil {
		return nil
	}
	return idx.byDisplayID
}

// RecipeByDisplayID looks up a CraftingRecipe by its protocol 775 RecipeDisplayId index.
func RecipeByDisplayID(displayID int32) (*CraftingRecipe, bool) {
	return DefaultRecipeDisplayIndex().RecipeByDisplayID(displayID)
}

// DisplayIDForRecipe returns the protocol 775 RecipeDisplayId index for a recipe name.
func DisplayIDForRecipe(name string) (int32, bool) {
	return DefaultRecipeDisplayIndex().DisplayIDForRecipe(name)
}

// RecipeBookCategoryID maps a recipe's category string to its protocol 775
// BuiltInRegistries.RECIPE_BOOK_CATEGORY VarInt ID.
func RecipeBookCategoryID(category string) int32 {
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "building", "crafting_building_blocks", "minecraft:crafting_building_blocks":
		return RecipeCategoryCraftingBuildingBlocks
	case "redstone", "crafting_redstone", "minecraft:crafting_redstone":
		return RecipeCategoryCraftingRedstone
	case "equipment", "crafting_equipment", "minecraft:crafting_equipment":
		return RecipeCategoryCraftingEquipment
	case "misc", "crafting_misc", "minecraft:crafting_misc", "":
		return RecipeCategoryCraftingMisc
	case "furnace_food", "minecraft:furnace_food":
		return RecipeCategoryFurnaceFood
	case "furnace_blocks", "minecraft:furnace_blocks":
		return RecipeCategoryFurnaceBlocks
	case "furnace_misc", "minecraft:furnace_misc":
		return RecipeCategoryFurnaceMisc
	case "blast_furnace_blocks", "minecraft:blast_furnace_blocks":
		return RecipeCategoryBlastFurnaceBlocks
	case "blast_furnace_misc", "minecraft:blast_furnace_misc":
		return RecipeCategoryBlastFurnaceMisc
	case "smoker_food", "minecraft:smoker_food":
		return RecipeCategorySmokerFood
	case "stonecutter", "minecraft:stonecutter":
		return RecipeCategoryStonecutter
	case "smithing", "minecraft:smithing":
		return RecipeCategorySmithing
	case "campfire", "minecraft:campfire":
		return RecipeCategoryCampfire
	default:
		return RecipeCategoryCraftingMisc
	}
}

// EncodeRecipeBookSettingsPacket encodes a protocol 775 clientbound
// recipe_book_settings (0x4c) packet body matching
// ClientboundRecipeBookSettingsPacket.STREAM_CODEC.
func EncodeRecipeBookSettingsPacket(settings RecipeBookSettings) []byte {
	w := protocol.NewWriter(8)
	w.Bool(settings.Crafting.Open)
	w.Bool(settings.Crafting.Filtering)
	w.Bool(settings.Furnace.Open)
	w.Bool(settings.Furnace.Filtering)
	w.Bool(settings.BlastFurnace.Open)
	w.Bool(settings.BlastFurnace.Filtering)
	w.Bool(settings.Smoker.Open)
	w.Bool(settings.Smoker.Filtering)
	return w.Bytes()
}

// DecodeRecipeBookSettingsPacket decodes a protocol 775 clientbound
// recipe_book_settings (0x4c) packet body.
func DecodeRecipeBookSettingsPacket(r *protocol.Reader) (RecipeBookSettings, error) {
	var s RecipeBookSettings
	var err error
	if s.Crafting.Open, err = r.Bool(); err != nil {
		return s, err
	}
	if s.Crafting.Filtering, err = r.Bool(); err != nil {
		return s, err
	}
	if s.Furnace.Open, err = r.Bool(); err != nil {
		return s, err
	}
	if s.Furnace.Filtering, err = r.Bool(); err != nil {
		return s, err
	}
	if s.BlastFurnace.Open, err = r.Bool(); err != nil {
		return s, err
	}
	if s.BlastFurnace.Filtering, err = r.Bool(); err != nil {
		return s, err
	}
	if s.Smoker.Open, err = r.Bool(); err != nil {
		return s, err
	}
	if s.Smoker.Filtering, err = r.Bool(); err != nil {
		return s, err
	}
	return s, nil
}

// EncodeRecipeBookRemovePacket encodes a protocol 775 clientbound
// recipe_book_remove (0x4b) packet body matching
// ClientboundRecipeBookRemovePacket.STREAM_CODEC.
func EncodeRecipeBookRemovePacket(displayIDs []int32) []byte {
	w := protocol.NewWriter(4 + len(displayIDs)*4)
	w.VarInt(int32(len(displayIDs)))
	for _, id := range displayIDs {
		w.VarInt(id)
	}
	return w.Bytes()
}

// DecodeRecipeBookRemovePacket decodes a protocol 775 clientbound
// recipe_book_remove (0x4b) packet body.
func DecodeRecipeBookRemovePacket(r *protocol.Reader) ([]int32, error) {
	n, err := r.VarInt()
	if err != nil {
		return nil, err
	}
	if n < 0 || n > 65536 {
		return nil, fmt.Errorf("invalid recipe_book_remove count %d", n)
	}
	ids := make([]int32, n)
	for i := int32(0); i < n; i++ {
		id, err := r.VarInt()
		if err != nil {
			return nil, err
		}
		ids[i] = id
	}
	return ids, nil
}

// EncodeRecipeBookAddPacket encodes a protocol 775 clientbound
// recipe_book_add (0x4a) packet body matching
// ClientboundRecipeBookAddPacket.STREAM_CODEC.
func EncodeRecipeBookAddPacket(entries []RecipeBookAddEntry, replace bool) []byte {
	w := protocol.NewWriter(64 + len(entries)*32)
	w.VarInt(int32(len(entries)))
	for _, entry := range entries {
		writeRecipeDisplayEntry(w, entry.DisplayID, entry.Recipe)
		w.Byte(entry.Flags())
	}
	w.Bool(replace)
	return w.Bytes()
}

// EncodePlaceGhostRecipePacket encodes a protocol 775 clientbound
// place_ghost_recipe (0x3f) packet body matching
// ClientboundPlaceGhostRecipePacket.STREAM_CODEC.
func EncodePlaceGhostRecipePacket(containerID int32, rec *CraftingRecipe) []byte {
	w := protocol.NewWriter(64)
	w.VarInt(containerID)
	writeCraftingRecipeDisplay(w, rec)
	return w.Bytes()
}

// EncodeUpdateRecipesPacket encodes a protocol 775 clientbound
// update_recipes (0x85) packet body matching
// ClientboundUpdateRecipesPacket.STREAM_CODEC.
func EncodeUpdateRecipesPacket() []byte {
	w := protocol.NewWriter(256)

	// 1. itemSets: Map<ResourceKey<RecipePropertySet>, RecipePropertySet>
	// Populate the 7 vanilla property sets so client container slots accept inputs.
	type propSet struct {
		key   string
		items []int32
	}
	collectIDs := func(names []string) []int32 {
		seen := make(map[int32]bool, len(names))
		var out []int32
		for _, name := range names {
			if id, ok := world.ItemNameToID(name); ok && id > 0 && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
		return out
	}

	var furnaceInputs, blastInputs, smokerInputs []string
	sb := DefaultSmeltingBook()
	if sb != nil {
		for _, rec := range sb.byType["minecraft:smelting"] {
			for inName := range rec.Ingredient.Allowed {
				furnaceInputs = append(furnaceInputs, inName)
			}
		}
		for _, rec := range sb.byType["minecraft:blasting"] {
			for inName := range rec.Ingredient.Allowed {
				blastInputs = append(blastInputs, inName)
			}
		}
		for _, rec := range sb.byType["minecraft:smoking"] {
			for inName := range rec.Ingredient.Allowed {
				smokerInputs = append(smokerInputs, inName)
			}
		}
	}

	smithingTemplates := []string{
		"minecraft:netherite_upgrade_smithing_template",
		"minecraft:sentry_armor_trim_smithing_template",
		"minecraft:dune_armor_trim_smithing_template",
		"minecraft:coast_armor_trim_smithing_template",
		"minecraft:wild_armor_trim_smithing_template",
		"minecraft:ward_armor_trim_smithing_template",
		"minecraft:eye_armor_trim_smithing_template",
		"minecraft:vex_armor_trim_smithing_template",
		"minecraft:tide_armor_trim_smithing_template",
		"minecraft:snout_armor_trim_smithing_template",
		"minecraft:rib_armor_trim_smithing_template",
		"minecraft:spire_armor_trim_smithing_template",
		"minecraft:wayfinder_armor_trim_smithing_template",
		"minecraft:shaper_armor_trim_smithing_template",
		"minecraft:silence_armor_trim_smithing_template",
		"minecraft:raiser_armor_trim_smithing_template",
		"minecraft:host_armor_trim_smithing_template",
		"minecraft:flow_armor_trim_smithing_template",
		"minecraft:bolt_armor_trim_smithing_template",
	}
	smithingBases := []string{
		"minecraft:diamond_helmet", "minecraft:diamond_chestplate", "minecraft:diamond_leggings", "minecraft:diamond_boots",
		"minecraft:diamond_sword", "minecraft:diamond_pickaxe", "minecraft:diamond_axe", "minecraft:diamond_shovel", "minecraft:diamond_hoe",
		"minecraft:leather_helmet", "minecraft:leather_chestplate", "minecraft:leather_leggings", "minecraft:leather_boots",
		"minecraft:chainmail_helmet", "minecraft:chainmail_chestplate", "minecraft:chainmail_leggings", "minecraft:chainmail_boots",
		"minecraft:iron_helmet", "minecraft:iron_chestplate", "minecraft:iron_leggings", "minecraft:iron_boots",
		"minecraft:golden_helmet", "minecraft:golden_chestplate", "minecraft:golden_leggings", "minecraft:golden_boots",
		"minecraft:netherite_helmet", "minecraft:netherite_chestplate", "minecraft:netherite_leggings", "minecraft:netherite_boots",
		"minecraft:turtle_helmet",
	}
	smithingAdditions := []string{
		"minecraft:netherite_ingot", "minecraft:iron_ingot", "minecraft:copper_ingot", "minecraft:gold_ingot",
		"minecraft:lapis_lazuli", "minecraft:emerald", "minecraft:diamond", "minecraft:redstone",
		"minecraft:amethyst_shard", "minecraft:quartz", "minecraft:resin_brick",
	}

	sets := []propSet{
		{key: "minecraft:furnace_input", items: collectIDs(furnaceInputs)},
		{key: "minecraft:blast_furnace_input", items: collectIDs(blastInputs)},
		{key: "minecraft:smoker_input", items: collectIDs(smokerInputs)},
		{key: "minecraft:campfire_input", items: collectIDs(smokerInputs)},
		{key: "minecraft:smithing_base", items: collectIDs(smithingBases)},
		{key: "minecraft:smithing_template", items: collectIDs(smithingTemplates)},
		{key: "minecraft:smithing_addition", items: collectIDs(smithingAdditions)},
	}

	w.VarInt(int32(len(sets)))
	for _, ps := range sets {
		w.String(ps.key)
		w.VarInt(int32(len(ps.items)))
		for _, id := range ps.items {
			w.VarInt(id)
		}
	}

	// 2. stonecutterRecipes: SelectableRecipe.SingleInputSet<StonecutterRecipe>
	scRecipes := DefaultStonecutterBook().All()
	w.VarInt(int32(len(scRecipes)))
	for _, sc := range scRecipes {
		writeIngredientContents(w, sc.Ingredient)
		writeItemStackSlotDisplay(w, sc.Result)
	}
	return w.Bytes()
}

func writeRecipeDisplayEntry(w *protocol.Writer, displayID int32, rec *CraftingRecipe) {
	// 1. id: RecipeDisplayId (VarInt)
	w.VarInt(displayID)

	// 2. display: RecipeDisplay
	writeCraftingRecipeDisplay(w, rec)

	// 3. group: OptionalInt (ByteBufCodecs.OPTIONAL_VAR_INT: 0 = empty, v+1 = present)
	idx := DefaultRecipeDisplayIndex()
	var groupOpt int32
	if rec != nil && rec.Group != "" {
		if gid, ok := idx.groupToID[strings.TrimSpace(rec.Group)]; ok && gid > 0 {
			groupOpt = gid + 1
		}
	}
	w.VarInt(groupOpt)

	// 4. category: RecipeBookCategory (VarInt registry ID)
	cat := RecipeCategoryCraftingMisc
	if rec != nil {
		cat = RecipeBookCategoryID(rec.Category)
	}
	w.VarInt(cat)

	// 5. craftingRequirements: Optional<List<Ingredient>>
	reqs := collectCraftingRequirements(rec)
	if len(reqs) == 0 {
		w.Bool(false)
		return
	}
	w.Bool(true)
	w.VarInt(int32(len(reqs)))
	for _, ing := range reqs {
		writeIngredientContents(w, ing)
	}
}

func collectCraftingRequirements(rec *CraftingRecipe) []Ingredient {
	if rec == nil {
		return nil
	}
	if rec.Type == "minecraft:crafting_shaped" {
		var out []Ingredient
		for _, ing := range rec.Pattern {
			if !ing.IsEmpty() {
				out = append(out, ing)
			}
		}
		return out
	}
	var out []Ingredient
	for _, ing := range rec.Ingredients {
		if !ing.IsEmpty() {
			out = append(out, ing)
		}
	}
	return out
}

func writeCraftingRecipeDisplay(w *protocol.Writer, rec *CraftingRecipe) {
	craftingTableID, ok := world.ItemNameToID("minecraft:crafting_table")
	if !ok || craftingTableID <= 0 {
		craftingTableID = 1
	}

	if rec != nil && rec.Type == "minecraft:crafting_shaped" {
		w.VarInt(RecipeDisplayTypeCraftingShaped)
		w.VarInt(int32(rec.Width))
		w.VarInt(int32(rec.Height))
		w.VarInt(int32(len(rec.Pattern)))
		for _, ing := range rec.Pattern {
			writeIngredientSlotDisplay(w, ing)
		}
		writeItemStackSlotDisplay(w, rec.Result)
		// craftingStation: SlotDisplay$ItemSlotDisplay(minecraft:crafting_table)
		w.VarInt(SlotDisplayTypeItem)
		w.VarInt(craftingTableID)
		return
	}

	// Default / minecraft:crafting_shapeless
	w.VarInt(RecipeDisplayTypeCraftingShapeless)
	if rec == nil {
		w.VarInt(0)
		w.VarInt(SlotDisplayTypeEmpty)
	} else {
		w.VarInt(int32(len(rec.Ingredients)))
		for _, ing := range rec.Ingredients {
			writeIngredientSlotDisplay(w, ing)
		}
		writeItemStackSlotDisplay(w, rec.Result)
	}
	// craftingStation: SlotDisplay$ItemSlotDisplay(minecraft:crafting_table)
	w.VarInt(SlotDisplayTypeItem)
	w.VarInt(craftingTableID)
}

func ingredientItemIDs(ing Ingredient) []int32 {
	if len(ing.Allowed) == 0 {
		return nil
	}
	ids := make([]int32, 0, len(ing.Allowed))
	for name := range ing.Allowed {
		if id, ok := world.ItemNameToID(name); ok && id > 0 {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func writeIngredientSlotDisplay(w *protocol.Writer, ing Ingredient) {
	ids := ingredientItemIDs(ing)
	switch len(ids) {
	case 0:
		w.VarInt(SlotDisplayTypeEmpty)
	case 1:
		w.VarInt(SlotDisplayTypeItem)
		w.VarInt(ids[0])
	default:
		w.VarInt(SlotDisplayTypeComposite)
		w.VarInt(int32(len(ids)))
		for _, id := range ids {
			w.VarInt(SlotDisplayTypeItem)
			w.VarInt(id)
		}
	}
}

func writeItemStackSlotDisplay(w *protocol.Writer, stack world.ItemStack) {
	itemID := stack.ResolvedItemID()
	if itemID <= 0 {
		itemID = 1 // fallback to non-air stone so ItemStackTemplate never sees air
	}
	count := stack.Count
	if count <= 0 {
		count = 1
	}
	if count > 99 {
		count = 99
	}
	w.VarInt(SlotDisplayTypeItemStack)
	w.VarInt(itemID)
	w.VarInt(count)
	w.VarInt(0) // added components
	w.VarInt(0) // removed components
}

func writeIngredientContents(w *protocol.Writer, ing Ingredient) {
	// ByteBufCodecs.holderSet(Registries.ITEM):
	// Direct HolderSet writes VarInt(size + 1) followed by each item's VarInt registry ID.
	ids := ingredientItemIDs(ing)
	if len(ids) == 0 {
		ids = []int32{1}
	}
	w.VarInt(int32(len(ids) + 1))
	for _, id := range ids {
		w.VarInt(id)
	}
}

// DecodePlaceRecipePacket parses a protocol 775 serverbound place_recipe (0x27)
// packet body matching ServerboundPlaceRecipePacket.STREAM_CODEC.
func DecodePlaceRecipePacket(r *protocol.Reader) (containerID int32, recipeDisplayID int32, useMaxItems bool, err error) {
	containerID, err = r.VarInt()
	if err != nil {
		return 0, 0, false, err
	}
	recipeDisplayID, err = r.VarInt()
	if err != nil {
		return containerID, 0, false, err
	}
	useMaxItems, err = r.Bool()
	if err != nil {
		return containerID, recipeDisplayID, false, err
	}
	return containerID, recipeDisplayID, useMaxItems, nil
}

// DecodeRecipeBookChangeSettingsPacket parses a protocol 775 serverbound
// recipe_book_change_settings (0x2e) packet body matching
// ServerboundRecipeBookChangeSettingsPacket.STREAM_CODEC.
func DecodeRecipeBookChangeSettingsPacket(r *protocol.Reader) (bookType int32, isOpen bool, isFiltering bool, err error) {
	bookType, err = r.VarInt()
	if err != nil {
		return 0, false, false, err
	}
	isOpen, err = r.Bool()
	if err != nil {
		return bookType, false, false, err
	}
	isFiltering, err = r.Bool()
	if err != nil {
		return bookType, isOpen, false, err
	}
	return bookType, isOpen, isFiltering, nil
}

// DecodeRecipeBookSeenRecipePacket parses a protocol 775 serverbound
// recipe_book_seen_recipe (0x2f) packet body matching
// ServerboundRecipeBookSeenRecipePacket.STREAM_CODEC.
func DecodeRecipeBookSeenRecipePacket(r *protocol.Reader) (recipeDisplayID int32, err error) {
	return r.VarInt()
}

// PlaceOneCraftFromStorage consumes one set of ingredients matching pattern from
// storage into gridOut. If any ingredient is missing, storage is left unchanged.
func PlaceOneCraftFromStorage(storage []world.ItemStack, pattern []Ingredient, gridOut []world.ItemStack) bool {
	// Work on a trial copy so partial matches don't mutate storage on failure.
	trial := make([]world.ItemStack, len(storage))
	copy(trial, storage)

	for cellIdx, ing := range pattern {
		if ing.IsEmpty() {
			gridOut[cellIdx] = world.ItemStack{}
			continue
		}
		found := -1
		for sIdx := range trial {
			if !trial[sIdx].IsEmpty() && ing.Matches(trial[sIdx]) {
				found = sIdx
				break
			}
		}
		if found < 0 {
			return false
		}
		picked := trial[found]
		gridOut[cellIdx] = world.NewItemStack(picked.ResolvedItemID(), 1)
		trial[found].Count--
		if trial[found].Count <= 0 {
			trial[found] = world.ItemStack{}
		}
	}
	copy(storage, trial)
	return true
}

// StackAdditionalCraftFromStorage adds one more matching item from storage into
// every occupied cell of grid, respecting maxStackSize.
func StackAdditionalCraftFromStorage(storage []world.ItemStack, grid []world.ItemStack, maxStackSize int32) bool {
	trial := make([]world.ItemStack, len(storage))
	copy(trial, storage)

	for _, cur := range grid {
		if cur.IsEmpty() {
			continue
		}
		if cur.Count >= maxStackSize {
			return false
		}
		found := -1
		for sIdx := range trial {
			if !trial[sIdx].IsEmpty() && trial[sIdx].ResolvedItemID() == cur.ResolvedItemID() {
				found = sIdx
				break
			}
		}
		if found < 0 {
			return false
		}
		trial[found].Count--
		if trial[found].Count <= 0 {
			trial[found] = world.ItemStack{}
		}
	}

	for cellIdx := range grid {
		if !grid[cellIdx].IsEmpty() {
			grid[cellIdx].Count++
		}
	}
	copy(storage, trial)
	return true
}
