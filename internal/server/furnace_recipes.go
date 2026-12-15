package server

import (
	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

// Default cooking durations in game ticks (20 ticks = 1 second).
const (
	DefaultSmeltingCookTime int16 = recipes.DefaultSmeltingCookTime
	DefaultBlastingCookTime int16 = recipes.DefaultBlastingCookTime
	DefaultSmokingCookTime  int16 = recipes.DefaultSmokingCookTime
	DefaultCampfireCookTime int16 = recipes.DefaultCampfireCookTime
)

// Type aliases preserving backwards compatibility for internal/server and internal/network.
type (
	SmeltingRecipe = recipes.SmeltingRecipe
	SmeltingBook   = recipes.SmeltingBook
)

func smeltTypeIndex(recipeType string) int {
	return recipes.SmeltTypeIndex(recipeType)
}

func furnaceRecipeTypeIndex(blockEntityID string) int {
	return recipes.FurnaceRecipeTypeIndex(blockEntityID)
}

// DefaultSmeltingBook returns the singleton SmeltingBook loaded from the
// embedded vanilla 26.1.2 datapack archive.
func DefaultSmeltingBook() *SmeltingBook {
	return recipes.DefaultSmeltingBook()
}

// LoadSmeltingBookFromZip parses smelting, blasting, and smoking recipes and
// builds the vanilla 26.1.2 fuel burn-time table from a datapack zip archive.
func LoadSmeltingBookFromZip(zipBytes []byte) (*SmeltingBook, error) {
	return recipes.LoadSmeltingBookFromZip(zipBytes)
}

// DefaultCookTimeForRecipeType returns the default cooking duration in ticks for
// a cooking recipe type.
func DefaultCookTimeForRecipeType(recipeType string) int16 {
	return recipes.DefaultCookTimeForRecipeType(recipeType)
}

// RecipeTypeForFurnaceID returns the cooking recipe type corresponding to a
// furnace block entity ID ("minecraft:furnace", "minecraft:blast_furnace", or
// "minecraft:smoker").
func RecipeTypeForFurnaceID(blockEntityID string) string {
	return recipes.RecipeTypeForFurnaceID(blockEntityID)
}

// FuelBurnDuration returns the vanilla 26.1.2 burn time in ticks for stack in a
// standard furnace, or 0 if stack is not fuel.
func FuelBurnDuration(stack world.ItemStack) int16 {
	return recipes.FuelBurnDuration(stack)
}

// FurnaceFuelBurnDuration returns the burn duration in ticks for stack inside
// the given furnace type.
func FurnaceFuelBurnDuration(blockEntityID string, stack world.ItemStack) int16 {
	return recipes.FurnaceFuelBurnDuration(blockEntityID, stack)
}

// IsFurnaceFuel reports whether stack has a positive fuel burn duration.
func IsFurnaceFuel(stack world.ItemStack) bool {
	return recipes.IsFurnaceFuel(stack)
}

// CanPlaceInFurnaceFuelSlot reports whether stack is allowed in slot 1 (fuel
// slot), matching vanilla FurnaceFuelSlot.mayPlace (any fuel or empty bucket).
func CanPlaceInFurnaceFuelSlot(stack world.ItemStack) bool {
	return recipes.CanPlaceInFurnaceFuelSlot(stack)
}

// MatchSmeltingRecipe finds the matching recipe for input in a furnace of type
// blockEntityID ("minecraft:furnace", "minecraft:blast_furnace", or "minecraft:smoker").
func MatchSmeltingRecipe(blockEntityID string, input world.ItemStack) (*SmeltingRecipe, bool) {
	return recipes.MatchSmeltingRecipe(blockEntityID, input)
}

func calculateFurnaceRecipesXP(used map[string]int32) int {
	return recipes.FurnaceRecipesUsedExperience(used)
}

// CalculateFurnaceRecipeExperience computes the exact vanilla 26.1.2
// AbstractFurnaceBlockEntity.createExperience XP award.
func CalculateFurnaceRecipeExperience(recipeCount int32, xp float32, randFloat float32) int {
	return recipes.CalculateFurnaceRecipeExperience(recipeCount, xp, randFloat)
}

// FurnaceRecipesUsedExperience returns the total smelting XP stored in used.
func FurnaceRecipesUsedExperience(used map[string]int32) int {
	return recipes.FurnaceRecipesUsedExperience(used)
}
