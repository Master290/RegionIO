package server

import (
	_ "embed"

	"regionio/internal/server/recipes"
	"regionio/internal/world"
)

//go:embed recipe_data.zip
var embeddedRecipeData []byte

func init() {
	// Register the single embedded copy of recipe_data.zip with the leaf recipes
	// package and warm DefaultRecipeBook so vanilla item IDs are registered early.
	recipes.SetDefaultRecipeData(embeddedRecipeData)
	_ = DefaultRecipeBook()
}

// Type aliases preserving backwards compatibility for internal/server and internal/network.
type (
	Ingredient     = recipes.Ingredient
	CraftingRecipe = recipes.CraftingRecipe
	RecipeBook     = recipes.RecipeBook
	recipePack     = recipes.RecipePack
	rawTagFile     = recipes.RawTagFile
)

func resolveAllItemTags(raw map[string][]string) map[string][]string {
	return recipes.ResolveAllItemTags(raw)
}

func loadRecipePack(zipBytes []byte) (*recipePack, error) {
	return recipes.LoadRecipePack(zipBytes)
}

func defaultRecipePack() (*recipePack, error) {
	return recipes.DefaultRecipePack()
}

func mustDefaultRecipePack(what string) *recipePack {
	return recipes.MustDefaultRecipePack(what)
}

// DefaultRecipeBook returns the singleton RecipeBook loaded from the embedded
// vanilla 26.1.2 datapack archive.
func DefaultRecipeBook() *RecipeBook {
	return recipes.DefaultRecipeBook()
}

// LoadRecipeBookFromZip parses item IDs, item tags, and shaped/shapeless
// crafting recipes from a zip archive structured like the vanilla datapack.
func LoadRecipeBookFromZip(zipBytes []byte) (*RecipeBook, error) {
	return recipes.LoadRecipeBookFromZip(zipBytes)
}

func canonicalResourceName(s string) string {
	return recipes.CanonicalResourceName(s)
}

func matchShapedBox(rec *CraftingRecipe, grid []world.ItemStack, gridW, minR, minC int, mirror bool) bool {
	return recipes.MatchShapedBox(rec, grid, gridW, minR, minC, mirror)
}

// MatchCraftingGrid matches a 2x2 or 3x3 crafting grid against DefaultRecipeBook().
func MatchCraftingGrid(grid []world.ItemStack, width, height int) (world.ItemStack, *CraftingRecipe, bool) {
	return recipes.MatchCraftingGrid(grid, width, height)
}
