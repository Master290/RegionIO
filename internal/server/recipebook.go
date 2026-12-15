package server

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

// RecipeBookType enum ordinals (net.minecraft.world.inventory.RecipeBookType)
// in protocol 775 (Minecraft 26.1.2).
const (
	RecipeBookTypeCrafting     int32 = recipes.RecipeBookTypeCrafting
	RecipeBookTypeFurnace      int32 = recipes.RecipeBookTypeFurnace
	RecipeBookTypeBlastFurnace int32 = recipes.RecipeBookTypeBlastFurnace
	RecipeBookTypeSmoker       int32 = recipes.RecipeBookTypeSmoker
)

// BuiltInRegistries.RECIPE_BOOK_CATEGORY IDs in protocol 775 (26.1.2).
const (
	RecipeCategoryCraftingBuildingBlocks int32 = recipes.RecipeCategoryCraftingBuildingBlocks
	RecipeCategoryCraftingRedstone       int32 = recipes.RecipeCategoryCraftingRedstone
	RecipeCategoryCraftingEquipment      int32 = recipes.RecipeCategoryCraftingEquipment
	RecipeCategoryCraftingMisc           int32 = recipes.RecipeCategoryCraftingMisc
	RecipeCategoryFurnaceFood            int32 = recipes.RecipeCategoryFurnaceFood
	RecipeCategoryFurnaceBlocks          int32 = recipes.RecipeCategoryFurnaceBlocks
	RecipeCategoryFurnaceMisc            int32 = recipes.RecipeCategoryFurnaceMisc
	RecipeCategoryBlastFurnaceBlocks     int32 = recipes.RecipeCategoryBlastFurnaceBlocks
	RecipeCategoryBlastFurnaceMisc       int32 = recipes.RecipeCategoryBlastFurnaceMisc
	RecipeCategorySmokerFood             int32 = recipes.RecipeCategorySmokerFood
	RecipeCategoryStonecutter            int32 = recipes.RecipeCategoryStonecutter
	RecipeCategorySmithing               int32 = recipes.RecipeCategorySmithing
	RecipeCategoryCampfire               int32 = recipes.RecipeCategoryCampfire
)

// BuiltInRegistries.RECIPE_DISPLAY IDs in protocol 775 (26.1.2).
const (
	RecipeDisplayTypeCraftingShapeless int32 = recipes.RecipeDisplayTypeCraftingShapeless
	RecipeDisplayTypeCraftingShaped    int32 = recipes.RecipeDisplayTypeCraftingShaped
	RecipeDisplayTypeFurnace           int32 = recipes.RecipeDisplayTypeFurnace
	RecipeDisplayTypeStonecutter       int32 = recipes.RecipeDisplayTypeStonecutter
	RecipeDisplayTypeSmithing          int32 = recipes.RecipeDisplayTypeSmithing
)

// BuiltInRegistries.SLOT_DISPLAY IDs in protocol 775 (26.1.2).
const (
	SlotDisplayTypeEmpty             int32 = recipes.SlotDisplayTypeEmpty
	SlotDisplayTypeAnyFuel           int32 = recipes.SlotDisplayTypeAnyFuel
	SlotDisplayTypeWithAnyPotion     int32 = recipes.SlotDisplayTypeWithAnyPotion
	SlotDisplayTypeOnlyWithComponent int32 = recipes.SlotDisplayTypeOnlyWithComponent
	SlotDisplayTypeItem              int32 = recipes.SlotDisplayTypeItem
	SlotDisplayTypeItemStack         int32 = recipes.SlotDisplayTypeItemStack
	SlotDisplayTypeTag               int32 = recipes.SlotDisplayTypeTag
	SlotDisplayTypeDyed              int32 = recipes.SlotDisplayTypeDyed
	SlotDisplayTypeSmithingTrim      int32 = recipes.SlotDisplayTypeSmithingTrim
	SlotDisplayTypeWithRemainder     int32 = recipes.SlotDisplayTypeWithRemainder
	SlotDisplayTypeComposite         int32 = recipes.SlotDisplayTypeComposite
)

// ClientboundRecipeBookAddPacket.Entry bitflags in protocol 775 (26.1.2).
const (
	RecipeBookAddFlagNotification byte = recipes.RecipeBookAddFlagNotification
	RecipeBookAddFlagHighlight    byte = recipes.RecipeBookAddFlagHighlight
)

// Type aliases preserving backwards compatibility with internal/server and internal/network.
type (
	RecipeBookTypeSettings = recipes.RecipeBookTypeSettings
	RecipeBookSettings     = recipes.RecipeBookSettings
	RecipeBookAddEntry     = recipes.RecipeBookAddEntry
	recipeDisplayIndex     = recipes.RecipeDisplayIndex
)

func getRecipeDisplayIndex() *recipeDisplayIndex {
	return recipes.DefaultRecipeDisplayIndex()
}

// RecipeByDisplayID looks up a CraftingRecipe by its protocol 775 RecipeDisplayId index.
func RecipeByDisplayID(displayID int32) (*CraftingRecipe, bool) {
	return recipes.RecipeByDisplayID(displayID)
}

// DisplayIDForRecipe returns the protocol 775 RecipeDisplayId index for a recipe name.
func DisplayIDForRecipe(name string) (int32, bool) {
	return recipes.DisplayIDForRecipe(name)
}

// RecipeBookCategoryID maps a recipe's category string to its protocol 775
// BuiltInRegistries.RECIPE_BOOK_CATEGORY VarInt ID.
func RecipeBookCategoryID(category string) int32 {
	return recipes.RecipeBookCategoryID(category)
}

// --- Per-Player Recipe Book Tracker ---

type playerRecipeBookTracker struct {
	mu        sync.Mutex
	settings  RecipeBookSettings
	known     map[string]bool
	highlight map[string]bool
}

var playerRecipeBooks sync.Map // map[*PlayerSession]*playerRecipeBookTracker

func getRecipeBookTracker(session *PlayerSession) *playerRecipeBookTracker {
	if session == nil {
		return nil
	}
	if v, ok := playerRecipeBooks.Load(session); ok {
		return v.(*playerRecipeBookTracker)
	}
	tr := &playerRecipeBookTracker{
		known:     make(map[string]bool),
		highlight: make(map[string]bool),
	}
	actual, _ := playerRecipeBooks.LoadOrStore(session, tr)
	return actual.(*playerRecipeBookTracker)
}

// RecipeBookSettings returns session's current recipe book UI settings.
func (session *PlayerSession) RecipeBookSettings() RecipeBookSettings {
	if session == nil {
		return RecipeBookSettings{}
	}
	tr := getRecipeBookTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.settings
}

// SetRecipeBookSetting updates the open and filtering flags for bookType on session.
func (session *PlayerSession) SetRecipeBookSetting(bookType int32, open, filtering bool) bool {
	if session == nil {
		return false
	}
	tr := getRecipeBookTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	updated, ok := tr.settings.WithTypeSettings(bookType, open, filtering)
	if !ok {
		return false
	}
	tr.settings = updated
	return true
}

// HasUnlockedRecipe reports whether session has unlocked recipeName.
func (session *PlayerSession) HasUnlockedRecipe(recipeName string) bool {
	if session == nil {
		return false
	}
	name := canonicalResourceName(recipeName)
	tr := getRecipeBookTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.known[name]
}

// IsRecipeHighlighted reports whether recipeName is currently marked as
// newly unlocked (unseen) in session's recipe book.
func (session *PlayerSession) IsRecipeHighlighted(recipeName string) bool {
	if session == nil {
		return false
	}
	name := canonicalResourceName(recipeName)
	tr := getRecipeBookTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.highlight[name]
}

// UnlockedRecipes returns a sorted slice of all recipe IDs unlocked by session.
func (session *PlayerSession) UnlockedRecipes() []string {
	if session == nil {
		return nil
	}
	tr := getRecipeBookTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	out := make([]string, 0, len(tr.known))
	for k := range tr.known {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// HighlightedRecipes returns a sorted slice of all recipe IDs highlighted in
// session's recipe book.
func (session *PlayerSession) HighlightedRecipes() []string {
	if session == nil {
		return nil
	}
	tr := getRecipeBookTracker(session)
	tr.mu.Lock()
	defer tr.mu.Unlock()
	out := make([]string, 0, len(tr.highlight))
	for k := range tr.highlight {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// --- NBT Persistence (Vanilla 26.1.2 ServerRecipeBook$Packed) ---

// EncodePlayerRecipeBookNBT serializes session's recipe book state into an NBT
// compound matching vanilla 26.1.2 ServerRecipeBook$Packed ("recipeBook").
func EncodePlayerRecipeBookNBT(session *PlayerSession) *nbt.Compound {
	root := nbt.NewCompound()
	if session == nil {
		return root
	}
	tr := getRecipeBookTracker(session)
	tr.mu.Lock()
	settings := tr.settings
	known := make([]string, 0, len(tr.known))
	for k := range tr.known {
		known = append(known, k)
	}
	highlight := make([]string, 0, len(tr.highlight))
	for k := range tr.highlight {
		highlight = append(highlight, k)
	}
	tr.mu.Unlock()

	sort.Strings(known)
	sort.Strings(highlight)

	boolByte := func(b bool) nbt.Byte {
		if b {
			return 1
		}
		return 0
	}
	root.Set("isGuiOpen", boolByte(settings.Crafting.Open))
	root.Set("isFilteringCraftable", boolByte(settings.Crafting.Filtering))
	root.Set("isFurnaceGuiOpen", boolByte(settings.Furnace.Open))
	root.Set("isFurnaceFilteringCraftable", boolByte(settings.Furnace.Filtering))
	root.Set("isBlastingFurnaceGuiOpen", boolByte(settings.BlastFurnace.Open))
	root.Set("isBlastingFurnaceFilteringCraftable", boolByte(settings.BlastFurnace.Filtering))
	root.Set("isSmokerGuiOpen", boolByte(settings.Smoker.Open))
	root.Set("isSmokerFilteringCraftable", boolByte(settings.Smoker.Filtering))

	recipesElems := make([]nbt.Tag, len(known))
	for i, name := range known {
		recipesElems[i] = nbt.String(name)
	}
	root.Set("recipes", nbt.List{
		ElemID: nbt.TagString,
		Elems:  recipesElems,
	})

	displayElems := make([]nbt.Tag, len(highlight))
	for i, name := range highlight {
		displayElems[i] = nbt.String(name)
	}
	root.Set("toBeDisplayed", nbt.List{
		ElemID: nbt.TagString,
		Elems:  displayElems,
	})
	return root
}

// DecodePlayerRecipeBookNBT restores session's recipe book state from a
// vanilla 26.1.2 "recipeBook" NBT compound.
func DecodePlayerRecipeBookNBT(session *PlayerSession, comp *nbt.Compound) {
	if session == nil || comp == nil {
		return
	}
	readBool := func(key string) bool {
		tag, ok := comp.Get(key)
		if !ok {
			return false
		}
		if b, ok := tag.(nbt.Byte); ok {
			return b != 0
		}
		return false
	}

	settings := RecipeBookSettings{
		Crafting: RecipeBookTypeSettings{
			Open:      readBool("isGuiOpen"),
			Filtering: readBool("isFilteringCraftable"),
		},
		Furnace: RecipeBookTypeSettings{
			Open:      readBool("isFurnaceGuiOpen"),
			Filtering: readBool("isFurnaceFilteringCraftable"),
		},
		BlastFurnace: RecipeBookTypeSettings{
			Open:      readBool("isBlastingFurnaceGuiOpen"),
			Filtering: readBool("isBlastingFurnaceFilteringCraftable"),
		},
		Smoker: RecipeBookTypeSettings{
			Open:      readBool("isSmokerGuiOpen"),
			Filtering: readBool("isSmokerFilteringCraftable"),
		},
	}

	extractStrings := func(key string) []string {
		tag, ok := comp.Get(key)
		if !ok {
			return nil
		}
		var elems []nbt.Tag
		switch v := tag.(type) {
		case *nbt.List:
			if v != nil && (v.ElemID == nbt.TagString || len(v.Elems) == 0) {
				elems = v.Elems
			}
		case nbt.List:
			if v.ElemID == nbt.TagString || len(v.Elems) == 0 {
				elems = v.Elems
			}
		}
		var out []string
		for _, el := range elems {
			if s, ok := el.(nbt.String); ok {
				out = append(out, string(s))
			}
		}
		return out
	}

	idx := getRecipeDisplayIndex()
	known := make(map[string]bool)
	for _, raw := range extractStrings("recipes") {
		name := canonicalResourceName(raw)
		if idx.HasRecipe(name) {
			known[name] = true
		}
	}

	highlight := make(map[string]bool)
	for _, raw := range extractStrings("toBeDisplayed") {
		name := canonicalResourceName(raw)
		if idx.HasRecipe(name) && known[name] {
			highlight[name] = true
		}
	}

	tr := getRecipeBookTracker(session)
	tr.mu.Lock()
	tr.settings = settings
	tr.known = known
	tr.highlight = highlight
	tr.mu.Unlock()
}

// SaveRecipeBookToPlayerCompound writes session's recipe book state under the
// "recipeBook" key of a playerdata root NBT compound.
func SaveRecipeBookToPlayerCompound(session *PlayerSession, root *nbt.Compound) {
	if session == nil || root == nil {
		return
	}
	root.Set("recipeBook", EncodePlayerRecipeBookNBT(session))
}

// LoadRecipeBookFromPlayerCompound restores session's recipe book state from
// the "recipeBook" key of a playerdata root NBT compound, if present.
func LoadRecipeBookFromPlayerCompound(session *PlayerSession, root *nbt.Compound) {
	if session == nil || root == nil {
		return
	}
	if tag, ok := root.Get("recipeBook"); ok {
		if comp, ok := tag.(*nbt.Compound); ok {
			DecodePlayerRecipeBookNBT(session, comp)
		}
	}
}

// --- Protocol 775 Packet Codecs ---

// EncodeRecipeBookSettingsPacket encodes a protocol 775 clientbound
// recipe_book_settings (0x4c) packet body.
func EncodeRecipeBookSettingsPacket(settings RecipeBookSettings) []byte {
	return recipes.EncodeRecipeBookSettingsPacket(settings)
}

// DecodeRecipeBookSettingsPacket decodes a protocol 775 clientbound
// recipe_book_settings (0x4c) packet body.
func DecodeRecipeBookSettingsPacket(r *protocol.Reader) (RecipeBookSettings, error) {
	return recipes.DecodeRecipeBookSettingsPacket(r)
}

// EncodeRecipeBookRemovePacket encodes a protocol 775 clientbound
// recipe_book_remove (0x4b) packet body.
func EncodeRecipeBookRemovePacket(displayIDs []int32) []byte {
	return recipes.EncodeRecipeBookRemovePacket(displayIDs)
}

// DecodeRecipeBookRemovePacket decodes a protocol 775 clientbound
// recipe_book_remove (0x4b) packet body.
func DecodeRecipeBookRemovePacket(r *protocol.Reader) ([]int32, error) {
	return recipes.DecodeRecipeBookRemovePacket(r)
}

// EncodeRecipeBookAddPacket encodes a protocol 775 clientbound
// recipe_book_add (0x4a) packet body.
func EncodeRecipeBookAddPacket(entries []RecipeBookAddEntry, replace bool) []byte {
	return recipes.EncodeRecipeBookAddPacket(entries, replace)
}

// EncodePlaceGhostRecipePacket encodes a protocol 775 clientbound
// place_ghost_recipe (0x3f) packet body.
func EncodePlaceGhostRecipePacket(containerID int32, rec *CraftingRecipe) []byte {
	return recipes.EncodePlaceGhostRecipePacket(containerID, rec)
}

// EncodeUpdateRecipesPacket encodes a protocol 775 clientbound
// update_recipes (0x85) packet body.
func EncodeUpdateRecipesPacket() []byte {
	return recipes.EncodeUpdateRecipesPacket()
}

// DecodePlaceRecipePacket parses a protocol 775 serverbound place_recipe (0x27)
// packet body.
func DecodePlaceRecipePacket(r *protocol.Reader) (containerID int32, recipeDisplayID int32, useMaxItems bool, err error) {
	return recipes.DecodePlaceRecipePacket(r)
}

// DecodeRecipeBookChangeSettingsPacket parses a protocol 775 serverbound
// recipe_book_change_settings (0x2e) packet body.
func DecodeRecipeBookChangeSettingsPacket(r *protocol.Reader) (bookType int32, isOpen bool, isFiltering bool, err error) {
	return recipes.DecodeRecipeBookChangeSettingsPacket(r)
}

// DecodeRecipeBookSeenRecipePacket parses a protocol 775 serverbound
// recipe_book_seen_recipe (0x2f) packet body.
func DecodeRecipeBookSeenRecipePacket(r *protocol.Reader) (recipeDisplayID int32, err error) {
	return recipes.DecodeRecipeBookSeenRecipePacket(r)
}

// --- Server Synchronization & Unlocking ---

// SendInitialRecipeBook sends ClientboundUpdateRecipesPacket (0x85),
// ClientboundRecipeBookSettingsPacket (0x4c), and a full replace
// ClientboundRecipeBookAddPacket (0x4a) to session upon login.
func (s *Server) SendInitialRecipeBook(session *PlayerSession) error {
	if session == nil {
		return errors.New("server: nil player session")
	}
	if session.send == nil {
		return nil
	}

	if err := session.send(protocol.PlayUpdateRecipes, EncodeUpdateRecipesPacket()); err != nil {
		return err
	}

	settings := session.RecipeBookSettings()
	if err := session.send(protocol.PlayRecipeBookSettings, EncodeRecipeBookSettingsPacket(settings)); err != nil {
		return err
	}

	idx := getRecipeDisplayIndex()
	tr := getRecipeBookTracker(session)
	tr.mu.Lock()
	names := make([]string, 0, len(tr.known))
	for name := range tr.known {
		names = append(names, name)
	}
	sort.Strings(names)

	entries := make([]RecipeBookAddEntry, 0, len(names))
	for _, name := range names {
		displayID, ok := idx.DisplayIDForRecipe(name)
		if !ok {
			continue
		}
		rec, _ := idx.RecipeByDisplayID(displayID)
		entries = append(entries, RecipeBookAddEntry{
			DisplayID:    displayID,
			Recipe:       rec,
			Notification: false,
			Highlight:    tr.highlight[name],
		})
	}
	tr.mu.Unlock()

	return session.send(protocol.PlayRecipeBookAdd, EncodeRecipeBookAddPacket(entries, true))
}

// UnlockRecipesByNames unlocks the specified recipe names for session, sending
// an incremental ClientboundRecipeBookAddPacket (replace=false) for any newly
// unlocked recipes. Returns the count of newly unlocked recipes.
func (s *Server) UnlockRecipesByNames(session *PlayerSession, names []string) int {
	if session == nil || len(names) == 0 {
		return 0
	}
	idx := getRecipeDisplayIndex()
	tr := getRecipeBookTracker(session)

	tr.mu.Lock()
	var added []RecipeBookAddEntry
	for _, rawName := range names {
		name := canonicalResourceName(rawName)
		displayID, ok := idx.DisplayIDForRecipe(name)
		if !ok || tr.known[name] {
			continue
		}
		rec, _ := idx.RecipeByDisplayID(displayID)
		tr.known[name] = true
		tr.highlight[name] = true
		added = append(added, RecipeBookAddEntry{
			DisplayID:    displayID,
			Recipe:       rec,
			Notification: true,
			Highlight:    true,
		})
	}
	tr.mu.Unlock()

	if len(added) > 0 && session.send != nil {
		_ = session.send(protocol.PlayRecipeBookAdd, EncodeRecipeBookAddPacket(added, false))
	}
	return len(added)
}

// LockRecipesByNames removes the specified recipe names from session's recipe
// book and sends ClientboundRecipeBookRemovePacket for any removed recipes.
// Returns the count of removed recipes.
func (s *Server) LockRecipesByNames(session *PlayerSession, names []string) int {
	if session == nil || len(names) == 0 {
		return 0
	}
	idx := getRecipeDisplayIndex()
	tr := getRecipeBookTracker(session)

	tr.mu.Lock()
	var removedIDs []int32
	for _, rawName := range names {
		name := canonicalResourceName(rawName)
		if !tr.known[name] {
			continue
		}
		delete(tr.known, name)
		delete(tr.highlight, name)
		if displayID, ok := idx.DisplayIDForRecipe(name); ok {
			removedIDs = append(removedIDs, displayID)
		}
	}
	tr.mu.Unlock()

	if len(removedIDs) > 0 && session.send != nil {
		_ = session.send(protocol.PlayRecipeBookRemove, EncodeRecipeBookRemovePacket(removedIDs))
	}
	return len(removedIDs)
}

// UnlockAllRecipes unlocks every registered crafting recipe for session.
func (s *Server) UnlockAllRecipes(session *PlayerSession) int {
	if session == nil {
		return 0
	}
	all := getRecipeDisplayIndex().AllRecipes()
	names := make([]string, len(all))
	for i, rec := range all {
		names[i] = rec.Name
	}
	return s.UnlockRecipesByNames(session, names)
}

// LockAllRecipes removes every unlocked recipe from session's recipe book.
func (s *Server) LockAllRecipes(session *PlayerSession) int {
	if session == nil {
		return 0
	}
	return s.LockRecipesByNames(session, session.UnlockedRecipes())
}

// UnlockRecipesForItem unlocks all crafting recipes associated with stack's item ID.
func (s *Server) UnlockRecipesForItem(session *PlayerSession, stack world.ItemStack) int {
	if session == nil || stack.IsEmpty() {
		return 0
	}
	itemID := canonicalResourceName(stack.ResolvedID())
	if itemID == "" {
		return 0
	}
	names := getRecipeDisplayIndex().UnlocksForItem(itemID)
	if len(names) == 0 {
		return 0
	}
	return s.UnlockRecipesByNames(session, names)
}

// UnlockRecipesForInventory scans session's inventory and cursor item and unlocks
// all recipes associated with the items currently held by the player.
func (s *Server) UnlockRecipesForInventory(session *PlayerSession) int {
	if session == nil {
		return 0
	}
	inv := session.Inventory()
	idx := getRecipeDisplayIndex()
	seenItems := make(map[string]bool, len(inv)+1)
	var toUnlock []string
	collect := func(st world.ItemStack) {
		if st.IsEmpty() {
			return
		}
		id := canonicalResourceName(st.ResolvedID())
		if id == "" || seenItems[id] {
			return
		}
		seenItems[id] = true
		toUnlock = append(toUnlock, idx.UnlocksForItem(id)...)
	}
	for _, st := range inv {
		collect(st)
	}
	collect(session.CarriedItem())
	return s.UnlockRecipesByNames(session, toUnlock)
}

// UnlockRecipeOnCraft unlocks the crafted recipe itself as well as any recipes
// unlocked by acquiring the crafted result stack.
func (s *Server) UnlockRecipeOnCraft(session *PlayerSession, recipeName string, result world.ItemStack) int {
	if session == nil {
		return 0
	}
	count := 0
	if recipeName != "" {
		count += s.UnlockRecipesByNames(session, []string{recipeName})
	}
	if !result.IsEmpty() {
		count += s.UnlockRecipesForItem(session, result)
	}
	return count
}

// UnlockWaterBoatRecipes unlocks all vanilla 26.1.2 boat, raft, and chest-boat
// crafting recipes when session enters water (`minecraft:enter_block` on `minecraft:water`).
func (s *Server) UnlockWaterBoatRecipes(session *PlayerSession) int {
	if session == nil {
		return 0
	}
	return s.UnlockRecipesByNames(session, []string{
		"minecraft:oak_boat", "minecraft:spruce_boat", "minecraft:birch_boat",
		"minecraft:jungle_boat", "minecraft:acacia_boat", "minecraft:cherry_boat",
		"minecraft:dark_oak_boat", "minecraft:mangrove_boat", "minecraft:pale_oak_boat",
		"minecraft:bamboo_raft",
		"minecraft:oak_chest_boat", "minecraft:spruce_chest_boat", "minecraft:birch_chest_boat",
		"minecraft:jungle_chest_boat", "minecraft:acacia_chest_boat", "minecraft:cherry_chest_boat",
		"minecraft:dark_oak_chest_boat", "minecraft:mangrove_chest_boat", "minecraft:pale_oak_chest_boat",
		"minecraft:bamboo_chest_raft",
	})
}

// CanPlayerCraftRecipe reports whether session is allowed to craft recipeName
// under the current `doLimitedCrafting` game rule.
func (s *Server) CanPlayerCraftRecipe(session *PlayerSession, recipeName string) bool {
	if session == nil {
		return false
	}
	if s != nil && s.DoLimitedCrafting() {
		return session.HasUnlockedRecipe(recipeName)
	}
	return true
}

// HandleRecipeBookChangeSettings processes a serverbound
// recipe_book_change_settings (0x2e) packet.
func (s *Server) HandleRecipeBookChangeSettings(session *PlayerSession, bookType int32, isOpen, isFiltering bool) error {
	if session == nil {
		return nil
	}
	session.SetRecipeBookSetting(bookType, isOpen, isFiltering)
	return nil
}

// HandleRecipeBookSeenRecipe processes a serverbound recipe_book_seen_recipe
// (0x2f) packet by clearing the highlight flag on the specified recipe.
func (s *Server) HandleRecipeBookSeenRecipe(session *PlayerSession, recipeDisplayID int32) error {
	if session == nil {
		return nil
	}
	rec, ok := RecipeByDisplayID(recipeDisplayID)
	if !ok || rec == nil {
		return nil
	}
	tr := getRecipeBookTracker(session)
	tr.mu.Lock()
	delete(tr.highlight, rec.Name)
	tr.mu.Unlock()
	return nil
}

// HandlePlaceRecipe processes a serverbound place_recipe (0x27) packet,
// implementing auto-crafting for both the 2x2 player inventory crafting grid
// (containerID == 0) and the 3x3 crafting table menu (MenuTypeCrafting).
// If the player lacks the required ingredients, a ClientboundPlaceGhostRecipePacket
// (0x3f) is sent instead.
func (s *Server) HandlePlaceRecipe(session *PlayerSession, containerID int32, recipeDisplayID int32, useMaxItems bool) error {
	if s == nil || session == nil {
		return nil
	}
	if session.Snapshot().GameMode == GameModeSpectator || session.IsDead() {
		return nil
	}
	rec, ok := RecipeByDisplayID(recipeDisplayID)
	if !ok || rec == nil {
		return nil
	}
	if !session.HasUnlockedRecipe(rec.Name) {
		return nil
	}

	tr := getContainerTracker(session)
	tr.mu.Lock()

	gridW, gridH := 2, 2
	isTable := false
	if containerID == 0 {
		gridW, gridH = 2, 2
	} else if tr.open != nil && tr.open.ContainerID == containerID && tr.open.MenuType == MenuTypeCrafting {
		gridW, gridH = 3, 3
		isTable = true
	} else {
		tr.mu.Unlock()
		return nil
	}

	// Verify the recipe fits inside the active crafting grid dimensions.
	if rec.Type == "minecraft:crafting_shaped" {
		if rec.Width > gridW || rec.Height > gridH {
			tr.mu.Unlock()
			return nil
		}
	} else if len(rec.Ingredients) > gridW*gridH {
		tr.mu.Unlock()
		return nil
	}

	// Build the target ingredient pattern across the gridW x gridH grid.
	gridCells := gridW * gridH
	targetPattern := make([]Ingredient, gridCells)
	if rec.Type == "minecraft:crafting_shaped" {
		for r := 0; r < rec.Height; r++ {
			for c := 0; c < rec.Width; c++ {
				targetPattern[r*gridW+c] = rec.Pattern[r*rec.Width+c]
			}
		}
	} else {
		for i, ing := range rec.Ingredients {
			targetPattern[i] = ing
		}
	}

	// Return any existing items in the crafting grid back to the player's inventory first.
	var returnEntries []containerSlotData
	if isTable {
		for i := 0; i < 9; i++ {
			if !tr.open.Crafting[i].IsEmpty() {
				var entry containerSlotData
				if !tr.open.CraftingSlots[i].IsEmpty() &&
					tr.open.CraftingSlots[i].Stack.ResolvedItemID() == tr.open.Crafting[i].ResolvedItemID() {
					entry = tr.open.CraftingSlots[i].WithCount(tr.open.Crafting[i].Count)
				} else {
					entry = containerSlotData{
						Stack:  tr.open.Crafting[i],
						Potion: tr.open.CraftingPotions[i],
					}
					if len(tr.open.CraftingStars[i].Colors) > 0 || len(tr.open.CraftingStars[i].FadeColors) > 0 {
						cp := tr.open.CraftingStars[i].Clone()
						entry.Star = &cp
					}
				}
				returnEntries = append(returnEntries, entry)
			}
			tr.open.Crafting[i] = world.ItemStack{}
			tr.open.CraftingSlots[i] = containerSlotData{}
			tr.open.CraftingPotions[i] = ""
			tr.open.CraftingStars[i] = FireworkExplosion{}
		}
		tr.open.Result = world.ItemStack{}
	} else {
		for i := 0; i < 4; i++ {
			entry := getPlayerSlotData(session, 1+i)
			if entry.IsEmpty() && !tr.invCraft[i].IsEmpty() {
				entry = containerSlotData{Stack: tr.invCraft[i]}
				if len(tr.invCraftStars[i].Colors) > 0 || len(tr.invCraftStars[i].FadeColors) > 0 {
					cp := tr.invCraftStars[i].Clone()
					entry.Star = &cp
				}
			}
			if !entry.IsEmpty() {
				returnEntries = append(returnEntries, entry)
			}
			tr.invCraft[i] = world.ItemStack{}
			tr.invCraftStars[i] = FireworkExplosion{}
			setPlayerSlotData(session, 1+i, containerSlotData{})
		}
		tr.invResult = world.ItemStack{}
		setPlayerSlotData(session, 0, containerSlotData{})
	}
	var overflowDrops []containerSlotData
	for _, entry := range returnEntries {
		if rem := returnSlotDataToInventoryForRecipe(session, entry); !rem.IsEmpty() {
			overflowDrops = append(overflowDrops, rem)
		}
	}

	// Work on a mutable copy of plain (no custom components) player storage slots (9..44),
	// matching vanilla StackedItemContents.accountSimpleStack.
	eligible := make([]bool, 36)
	storage := make([]world.ItemStack, 36)
	for i := 0; i < 36; i++ {
		d := getPlayerSlotData(session, 9+i)
		if !d.IsEmpty() && !d.HasCustomComponents() {
			eligible[i] = true
			storage[i] = d.Stack
		}
	}

	// Determine whether we can satisfy at least one craft of targetPattern from storage.
	newGrid := make([]world.ItemStack, gridCells)
	canCraftOnce := placeOneCraftFromStorage(storage, targetPattern, newGrid)
	if !canCraftOnce {
		// Ingredients missing: leave returned items in player inventory and send ghost recipe.
		tr.mu.Unlock()
		for _, drop := range overflowDrops {
			_, _ = s.SpawnPlayerDroppedItem(session, drop)
		}
		if isTable {
			_ = s.syncOpenContainer(session)
		} else {
			_ = s.syncPlayerInventoryContainer(session)
		}
		if session.send != nil {
			return session.send(protocol.PlayPlaceGhostRecipe, EncodePlaceGhostRecipePacket(containerID, rec))
		}
		return nil
	}

	// If useMaxItems (Shift-click in recipe book), stack additional crafts into newGrid.
	if useMaxItems {
		for {
			if !stackAdditionalCraftFromStorage(storage, newGrid) {
				break
			}
		}
	}

	// Commit updated plain player storage (9..44) and crafting grid slots.
	for i := 0; i < 36; i++ {
		if !eligible[i] {
			continue
		}
		session.SetInventorySlot(9+i, storage[i])
		if storage[i].IsEmpty() {
			clearAllSlotMetadata(session, 9+i)
		}
	}
	result, _, _ := MatchCraftingGrid(newGrid, gridW, gridH)
	if isTable {
		for i := 0; i < 9; i++ {
			tr.open.Crafting[i] = newGrid[i]
			tr.open.CraftingSlots[i] = containerSlotData{Stack: newGrid[i]}
		}
		tr.open.Result = result
		tr.mu.Unlock()
		for _, drop := range overflowDrops {
			_, _ = s.SpawnPlayerDroppedItem(session, drop)
		}
		return s.syncOpenContainer(session)
	}

	for i := 0; i < 4; i++ {
		tr.invCraft[i] = newGrid[i]
		session.SetInventorySlot(1+i, newGrid[i])
	}
	tr.invResult = result
	session.SetInventorySlot(0, result)
	tr.mu.Unlock()
	for _, drop := range overflowDrops {
		_, _ = s.SpawnPlayerDroppedItem(session, drop)
	}
	return s.syncPlayerInventoryContainer(session)
}

func returnSlotDataToInventoryForRecipe(session *PlayerSession, entry containerSlotData) containerSlotData {
	if session == nil || entry.IsEmpty() {
		return containerSlotData{}
	}
	if !entry.HasCustomComponents() {
		added, _ := session.AddItemToInventory(entry.Stack)
		return entry.WithCount(entry.Stack.Count - added)
	}
	inv := session.Inventory()
	for _, rg := range [][2]int{{9, 36}, {36, 45}} {
		for idx := rg[0]; idx < rg[1]; idx++ {
			if inv[idx].IsEmpty() {
				setPlayerSlotData(session, idx, entry)
				return containerSlotData{}
			}
		}
	}
	return entry
}

func placeOneCraftFromStorage(storage []world.ItemStack, pattern []Ingredient, gridOut []world.ItemStack) bool {
	return recipes.PlaceOneCraftFromStorage(storage, pattern, gridOut)
}

func stackAdditionalCraftFromStorage(storage []world.ItemStack, grid []world.ItemStack) bool {
	return recipes.StackAdditionalCraftFromStorage(storage, grid, MaxItemStackSize)
}

// HandleRecipeCommand executes the vanilla 26.1.2 /recipe command:
//   - /recipe give <targets> (<recipe>|*)
//   - /recipe take <targets> (<recipe>|*)
func (s *Server) HandleRecipeCommand(sender *PlayerSession, args []string) string {
	if s == nil {
		return "Server unavailable"
	}
	if !s.HasAdminPermission(sender) {
		return "You do not have permission to use this command"
	}
	if len(args) < 3 {
		return "Usage: /recipe <give|take> <targets> (<recipe>|*)"
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	if action != "give" && action != "take" {
		return "Usage: /recipe <give|take> <targets> (<recipe>|*)"
	}
	targets := s.resolveCommandPlayerTargets(sender, args[1])
	if len(targets) == 0 {
		return fmt.Sprintf("No player was found for %q", args[1])
	}
	spec := strings.TrimSpace(args[2])
	isWildcard := spec == "*"

	var recName string
	if !isWildcard {
		recName = canonicalResourceName(spec)
		if _, ok := DisplayIDForRecipe(recName); !ok {
			return fmt.Sprintf("Unknown recipe: %s", spec)
		}
	}

	totalChanged := 0
	for _, target := range targets {
		if action == "give" {
			if isWildcard {
				totalChanged += s.UnlockAllRecipes(target)
			} else {
				totalChanged += s.UnlockRecipesByNames(target, []string{recName})
			}
		} else {
			if isWildcard {
				totalChanged += s.LockAllRecipes(target)
			} else {
				totalChanged += s.LockRecipesByNames(target, []string{recName})
			}
		}
	}

	if action == "give" {
		if len(targets) == 1 {
			if isWildcard {
				return fmt.Sprintf("Unlocked %d recipes for %s", totalChanged, targets[0].Profile.Name)
			}
			return fmt.Sprintf("Unlocked recipe %s for %s", recName, targets[0].Profile.Name)
		}
		return fmt.Sprintf("Unlocked recipes for %d players", len(targets))
	}
	if len(targets) == 1 {
		if isWildcard {
			return fmt.Sprintf("Taken %d recipes from %s", totalChanged, targets[0].Profile.Name)
		}
		return fmt.Sprintf("Taken recipe %s from %s", recName, targets[0].Profile.Name)
	}
	return fmt.Sprintf("Taken recipes from %d players", len(targets))
}

// HandleAdvancementCommand executes the vanilla 26.1.2 /advancement command:
//   - /advancement <grant|revoke> <targets> everything
//   - /advancement <grant|revoke> <targets> only <advancement> [<criterion>]
func (s *Server) HandleAdvancementCommand(sender *PlayerSession, args []string) string {
	if s == nil {
		return "Server unavailable"
	}
	if !s.HasAdminPermission(sender) {
		return "You do not have permission to use this command"
	}
	if len(args) < 3 {
		return "Usage: /advancement <grant|revoke> <targets> <everything|only> [<advancement> [<criterion>]]"
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	if action != "grant" && action != "revoke" {
		return "Usage: /advancement <grant|revoke> <targets> <everything|only> [<advancement> [<criterion>]]"
	}
	targets := s.resolveCommandPlayerTargets(sender, args[1])
	if len(targets) == 0 {
		return fmt.Sprintf("No player was found for %q", args[1])
	}
	mode := strings.ToLower(strings.TrimSpace(args[2]))
	switch mode {
	case "everything":
		for _, t := range targets {
			if action == "grant" {
				s.GrantAllAdvancements(t)
			} else {
				s.RevokeAllAdvancements(t)
			}
		}
		if action == "grant" {
			return fmt.Sprintf("Granted every advancement to %d player(s)", len(targets))
		}
		return fmt.Sprintf("Revoked every advancement from %d player(s)", len(targets))

	case "only", "from", "through", "until":
		if len(args) < 4 {
			return fmt.Sprintf("Usage: /advancement %s <targets> %s <advancement> [<criterion>]", action, mode)
		}
		advID := canonicalAdvancementID(args[3])
		def, ok := AdvancementByID(advID)
		if !ok {
			return fmt.Sprintf("Unknown advancement: %s", args[3])
		}
		if len(args) >= 5 && mode == "only" {
			crit := args[4]
			for _, t := range targets {
				if action == "grant" {
					s.GrantCriterion(t, def.ID, crit)
				} else {
					s.RevokeCriterion(t, def.ID, crit)
				}
			}
			return fmt.Sprintf("Updated criterion %s on %s for %d player(s)", crit, def.ID, len(targets))
		}
		var advIDs []string
		switch mode {
		case "only":
			advIDs = []string{def.ID}
		case "from":
			advIDs = AdvancementDescendants(def.ID)
		case "until":
			advIDs = AdvancementAncestors(def.ID)
		case "through":
			seen := make(map[string]bool)
			for _, id := range AdvancementAncestors(def.ID) {
				if !seen[id] {
					seen[id] = true
					advIDs = append(advIDs, id)
				}
			}
			for _, id := range AdvancementDescendants(def.ID) {
				if !seen[id] {
					seen[id] = true
					advIDs = append(advIDs, id)
				}
			}
		}
		for _, t := range targets {
			for _, id := range advIDs {
				if action == "grant" {
					s.GrantAdvancement(t, id)
				} else {
					s.RevokeAdvancement(t, id)
				}
			}
		}
		if action == "grant" {
			return fmt.Sprintf("Granted advancement [%s] to %d player(s)", def.ID, len(targets))
		}
		return fmt.Sprintf("Revoked advancement [%s] from %d player(s)", def.ID, len(targets))

	default:
		return "Usage: /advancement <grant|revoke> <targets> <everything|only> [<advancement> [<criterion>]]"
	}
}

func (s *Server) resolveCommandPlayerTargets(sender *PlayerSession, selector string) []*PlayerSession {
	sel := strings.TrimSpace(selector)
	switch strings.ToLower(sel) {
	case "@s", "@p":
		if sender != nil {
			return []*PlayerSession{sender}
		}
		s.playersMu.RLock()
		defer s.playersMu.RUnlock()
		for _, p := range s.players {
			return []*PlayerSession{p}
		}
		return nil
	case "@a":
		s.playersMu.RLock()
		out := make([]*PlayerSession, 0, len(s.players))
		for _, p := range s.players {
			out = append(out, p)
		}
		s.playersMu.RUnlock()
		sort.Slice(out, func(i, j int) bool {
			return strings.ToLower(out[i].Profile.Name) < strings.ToLower(out[j].Profile.Name)
		})
		return out
	default:
		if p := s.PlayerByName(sel); p != nil {
			return []*PlayerSession{p}
		}
		return nil
	}
}
