package recipes

import (
	"encoding/json"
	"fmt"
	"sync"

	"regionio/internal/world"
)

// StonecuttingRecipe represents one parsed vanilla `minecraft:stonecutting` recipe.
type StonecuttingRecipe struct {
	Name       string
	Group      string
	Ingredient Ingredient
	Result     world.ItemStack
}

// StonecutterBook holds all `minecraft:stonecutting` recipes loaded from the
// embedded vanilla 26.1.2 datapack archive (`recipe_data.zip`).
type StonecutterBook struct {
	recipes []*StonecuttingRecipe
	byName  map[string]*StonecuttingRecipe
}

var (
	defaultStonecutterOnce sync.Once
	defaultStonecutterBook *StonecutterBook
)

// DefaultStonecutterBook returns the singleton StonecutterBook loaded from the
// embedded vanilla 26.1.2 datapack archive.
func DefaultStonecutterBook() *StonecutterBook {
	defaultStonecutterOnce.Do(func() {
		pack := MustDefaultRecipePack("stonecutting recipes")
		book, err := pack.BuildStonecutterBook()
		if err != nil {
			panic(fmt.Sprintf("server: loading embedded stonecutting recipes: %v", err))
		}
		defaultStonecutterBook = book
	})
	return defaultStonecutterBook
}

type rawStonecuttingRecipeFile struct {
	Type       string          `json:"type"`
	Group      string          `json:"group"`
	Ingredient json.RawMessage `json:"ingredient"`
	Result     rawRecipeResult `json:"result"`
}

// LoadStonecutterBookFromZip parses all `minecraft:stonecutting` recipes from
// a zip archive structured like the vanilla 26.1.2 datapack.
func LoadStonecutterBookFromZip(zipBytes []byte) (*StonecutterBook, error) {
	pack, err := LoadRecipePack(zipBytes)
	if err != nil {
		return nil, err
	}
	return pack.BuildStonecutterBook()
}

// BuildStonecutterBook builds a StonecutterBook from the pre-parsed RecipePack.
func (p *RecipePack) BuildStonecutterBook() (*StonecutterBook, error) {
	book := &StonecutterBook{
		recipes: make([]*StonecuttingRecipe, 0, 275),
		byName:  make(map[string]*StonecuttingRecipe, 275),
	}

	for _, rf := range p.recipes {
		if rf.headerErr != nil {
			return nil, fmt.Errorf("stonecutting recipe %s: %w", rf.name, rf.headerErr)
		}
		if rf.rtype != "minecraft:stonecutting" {
			continue
		}
		rec, ok, err := parseStonecuttingRecipe(rf.name, rf.data, p.tags)
		if err != nil {
			return nil, fmt.Errorf("stonecutting recipe %s: %w", rf.name, err)
		}
		if !ok {
			continue
		}
		book.recipes = append(book.recipes, rec)
		book.byName[rec.Name] = rec
	}
	return book, nil
}

func parseStonecuttingRecipe(name string, data []byte, tags map[string][]string) (*StonecuttingRecipe, bool, error) {
	var header struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return nil, false, err
	}
	if CanonicalResourceName(header.Type) != "minecraft:stonecutting" {
		return nil, false, nil
	}

	var raw rawStonecuttingRecipeFile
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

	return &StonecuttingRecipe{
		Name:       CanonicalResourceName(name),
		Group:      raw.Group,
		Ingredient: ing,
		Result:     resultStack,
	}, true, nil
}

// Count returns the total number of loaded `minecraft:stonecutting` recipes.
func (b *StonecutterBook) Count() int {
	if b == nil {
		return 0
	}
	return len(b.recipes)
}

// All returns a copy of all loaded `minecraft:stonecutting` recipes in sorted order.
func (b *StonecutterBook) All() []*StonecuttingRecipe {
	if b == nil {
		return nil
	}
	out := make([]*StonecuttingRecipe, len(b.recipes))
	copy(out, b.recipes)
	return out
}

// Recipe looks up a `minecraft:stonecutting` recipe by its resource identifier.
func (b *StonecutterBook) Recipe(name string) (*StonecuttingRecipe, bool) {
	if b == nil {
		return nil, false
	}
	rec, ok := b.byName[CanonicalResourceName(name)]
	return rec, ok
}

// RecipesForInput returns the ordered list of `minecraft:stonecutting` recipes
// that accept input, matching `StonecutterMenu.recipesForInput`.
func (b *StonecutterBook) RecipesForInput(input world.ItemStack) []*StonecuttingRecipe {
	if b == nil || input.IsEmpty() {
		return nil
	}
	var out []*StonecuttingRecipe
	for _, rec := range b.recipes {
		if rec.Ingredient.Matches(input) {
			out = append(out, rec)
		}
	}
	return out
}

// CanStonecut reports whether input matches at least one `minecraft:stonecutting` recipe.
func (b *StonecutterBook) CanStonecut(input world.ItemStack) bool {
	if b == nil || input.IsEmpty() {
		return false
	}
	for _, rec := range b.recipes {
		if rec.Ingredient.Matches(input) {
			return true
		}
	}
	return false
}

// AvailableStonecutterRecipes returns the ordered stonecutting recipes for input
// from DefaultStonecutterBook.
func AvailableStonecutterRecipes(input world.ItemStack) []*StonecuttingRecipe {
	return DefaultStonecutterBook().RecipesForInput(input)
}

// EvaluateStonecutterResult computes the output stack for input and selectedIndex
// in a StonecutterMenu.
func EvaluateStonecutterResult(input world.ItemStack, selectedIndex int) (result world.ItemStack, recipe *StonecuttingRecipe, validIndex int, ok bool) {
	recs := AvailableStonecutterRecipes(input)
	if len(recs) == 0 || selectedIndex < 0 || selectedIndex >= len(recs) {
		return world.ItemStack{}, nil, -1, false
	}
	rec := recs[selectedIndex]
	return rec.Result, rec, selectedIndex, true
}
