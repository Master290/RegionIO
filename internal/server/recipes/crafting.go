package recipes

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"sync"

	"regionio/internal/world"
)

var (
	defaultRecipeDataMu sync.RWMutex
	defaultRecipeData   []byte
)

// SetDefaultRecipeData registers the embedded vanilla recipe_data.zip archive
// used by DefaultRecipePack and the default singleton recipe books.
// Callers (such as internal/server init or standalone package tests) should
// invoke this before requesting DefaultRecipePack().
func SetDefaultRecipeData(data []byte) {
	defaultRecipeDataMu.Lock()
	defaultRecipeData = data
	defaultRecipeDataMu.Unlock()
}

// DefaultRecipeData returns the currently registered recipe_data.zip bytes.
func DefaultRecipeData() []byte {
	defaultRecipeDataMu.RLock()
	data := defaultRecipeData
	defaultRecipeDataMu.RUnlock()
	return data
}

// Ingredient represents one slot requirement in a shaped or shapeless recipe.
// An empty Allowed map means the slot must be empty (in a shaped pattern).
type Ingredient struct {
	Allowed map[string]bool
}

// IsEmpty reports whether this pattern cell requires an empty slot.
func (ing Ingredient) IsEmpty() bool {
	return len(ing.Allowed) == 0
}

// Matches reports whether stack satisfies this ingredient.
func (ing Ingredient) Matches(stack world.ItemStack) bool {
	if ing.IsEmpty() {
		return stack.IsEmpty()
	}
	if stack.IsEmpty() {
		return false
	}
	return ing.Allowed[stack.ResolvedID()]
}

// CraftingRecipe represents one parsed vanilla shaped or shapeless crafting recipe.
type CraftingRecipe struct {
	Name        string
	Type        string
	Category    string
	Group       string
	Width       int
	Height      int
	Pattern     []Ingredient // Row-major Width*Height for crafting_shaped
	Ingredients []Ingredient // Unordered list for crafting_shapeless
	Result      world.ItemStack
}

// RecipeBook holds the loaded item tags and crafting recipes from the datapack.
type RecipeBook struct {
	tags    map[string][]string
	recipes []*CraftingRecipe
	byName  map[string]*CraftingRecipe
	// matchIndex narrows MatchGrid to the recipes that can possibly match a
	// grid; nil (hand-built books) falls back to scanning every recipe.
	matchIndex *craftMatchIndex
}

var (
	defaultBookOnce sync.Once
	defaultBook     *RecipeBook
)

const (
	recipeTypeShaped    = "minecraft:crafting_shaped"
	recipeTypeShapeless = "minecraft:crafting_shapeless"
)

// craftMatchIndex buckets recipes by (matched box width, box height, number of
// non-empty stacks in the box). Every bucket keeps the recipes in the book's
// original order, so the first match in a bucket is exactly the first match a
// linear scan of the whole book would have found:
//
//   - a shaped recipe can only match a grid whose tight bounding box equals its
//     Width x Height and whose non-empty stack count equals the number of
//     non-empty pattern cells (empty cells demand empty slots);
//   - a shapeless recipe can only match when its ingredient count equals the
//     non-empty stack count, whatever the box.
type craftMatchIndex struct {
	buckets [craftIndexMaxDim + 1][craftIndexMaxDim + 1][craftIndexMaxStacks + 1][]*CraftingRecipe
}

const (
	craftIndexMaxDim    = 3
	craftIndexMaxStacks = 9
)

func buildCraftMatchIndex(recipes []*CraftingRecipe) *craftMatchIndex {
	idx := &craftMatchIndex{}
	for _, rec := range recipes {
		switch rec.Type {
		case recipeTypeShaped:
			if rec.Width < 1 || rec.Width > craftIndexMaxDim || rec.Height < 1 || rec.Height > craftIndexMaxDim {
				continue
			}
			n := 0
			for _, ing := range rec.Pattern {
				if !ing.IsEmpty() {
					n++
				}
			}
			if n < 1 || n > craftIndexMaxStacks {
				continue
			}
			idx.buckets[rec.Width][rec.Height][n] = append(idx.buckets[rec.Width][rec.Height][n], rec)
		case recipeTypeShapeless:
			n := len(rec.Ingredients)
			if n < 1 || n > craftIndexMaxStacks {
				continue
			}
			for w := 1; w <= craftIndexMaxDim; w++ {
				for h := 1; h <= craftIndexMaxDim; h++ {
					if w*h >= n {
						idx.buckets[w][h][n] = append(idx.buckets[w][h][n], rec)
					}
				}
			}
		}
	}
	return idx
}

// ---- shared recipe_data.zip pack -------------------------------------------

// recipePackEntry is one recipe JSON file of the datapack whose "type" is
// handled by one of the recipe books.
type recipePackEntry struct {
	name      string // canonical-ish "minecraft:<path>" name, sorted ascending
	rtype     string // canonical recipe type, "" when the header failed to parse
	headerErr error
	data      []byte
}

// RecipePack is the single-pass parse of a datapack zip shared by the crafting,
// smelting, stonecutting and smithing books: items.json registered once, item
// tags resolved once, and the recipe files classified by type and sorted by
// name once. Entries of types no book consumes are dropped so their JSON is not
// retained.
type RecipePack struct {
	tags    map[string][]string
	recipes []recipePackEntry
}

// RecipeCount returns the number of handled recipe entries retained in the pack.
func (p *RecipePack) RecipeCount() int {
	if p == nil {
		return 0
	}
	return len(p.recipes)
}

func isPackRecipeType(rtype string) bool {
	switch rtype {
	case recipeTypeShaped, recipeTypeShapeless,
		"minecraft:smelting", "minecraft:blasting", "minecraft:smoking", "minecraft:campfire_cooking",
		"minecraft:stonecutting",
		"minecraft:smithing_transform", "minecraft:smithing_trim":
		return true
	}
	return false
}

// LoadRecipePack scans zipBytes exactly once. It registers the item table from
// data/minecraft/items.json as a side effect, like the per-book loaders it
// replaces did.
func LoadRecipePack(zipBytes []byte) (*RecipePack, error) {
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, err
	}

	rawTags := make(map[string][]string, 256)
	var recipeFiles []recipePackEntry

	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !strings.HasSuffix(f.Name, ".json") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}

		switch {
		case f.Name == "data/minecraft/items.json":
			var items map[string]int32
			if err := json.Unmarshal(data, &items); err != nil {
				return nil, fmt.Errorf("parsing items.json: %w", err)
			}
			world.RegisterItems(items)

		case strings.HasPrefix(f.Name, "data/minecraft/tags/item/"):
			rel := strings.TrimPrefix(f.Name, "data/minecraft/tags/item/")
			tagName := "minecraft:" + strings.TrimSuffix(rel, ".json")
			var tf RawTagFile
			if err := json.Unmarshal(data, &tf); err != nil {
				return nil, fmt.Errorf("parsing item tag %s: %w", f.Name, err)
			}
			rawTags[tagName] = tf.Values

		case strings.HasPrefix(f.Name, "data/minecraft/recipe/"):
			rel := strings.TrimPrefix(f.Name, "data/minecraft/recipe/")
			recName := "minecraft:" + strings.TrimSuffix(path.Clean(rel), ".json")
			var header struct {
				Type string `json:"type"`
			}
			entry := recipePackEntry{name: recName, data: data}
			if err := json.Unmarshal(data, &header); err != nil {
				entry.headerErr = err
			} else {
				entry.rtype = CanonicalResourceName(header.Type)
				if !isPackRecipeType(entry.rtype) {
					continue
				}
			}
			recipeFiles = append(recipeFiles, entry)
		}
	}

	sort.Slice(recipeFiles, func(i, j int) bool { return recipeFiles[i].name < recipeFiles[j].name })
	return &RecipePack{
		tags:    ResolveAllItemTags(rawTags),
		recipes: recipeFiles,
	}, nil
}

var (
	sharedRecipePackOnce sync.Once
	sharedRecipePack     *RecipePack
	sharedRecipePackErr  error
)

// DefaultRecipePack returns the singleton pack parsed from the registered
// recipe_data.zip; the archive is scanned at most once for all four books.
func DefaultRecipePack() (*RecipePack, error) {
	sharedRecipePackOnce.Do(func() {
		data := DefaultRecipeData()
		if len(data) == 0 {
			sharedRecipePackErr = fmt.Errorf("recipes: default recipe_data.zip not registered")
			return
		}
		sharedRecipePack, sharedRecipePackErr = LoadRecipePack(data)
	})
	return sharedRecipePack, sharedRecipePackErr
}

// MustDefaultRecipePack returns DefaultRecipePack or panics with a contextual
// message if loading fails.
func MustDefaultRecipePack(what string) *RecipePack {
	pack, err := DefaultRecipePack()
	if err != nil {
		panic(fmt.Sprintf("server: loading embedded %s: %v", what, err))
	}
	return pack
}

// DefaultRecipeBook returns the singleton RecipeBook loaded from the embedded
// vanilla 26.1.2 datapack archive.
func DefaultRecipeBook() *RecipeBook {
	defaultBookOnce.Do(func() {
		pack := MustDefaultRecipePack("recipe datapack")
		book, err := pack.BuildRecipeBook()
		if err != nil {
			panic(fmt.Sprintf("server: loading embedded recipe datapack: %v", err))
		}
		defaultBook = book
	})
	return defaultBook
}

// RawTagFile represents the JSON structure of a Minecraft item tag file.
type RawTagFile struct {
	Values []string `json:"values"`
}

type rawRecipeResult struct {
	ID    string `json:"id"`
	Count int32  `json:"count"`
}

type rawRecipeFile struct {
	Type        string                     `json:"type"`
	Category    string                     `json:"category"`
	Group       string                     `json:"group"`
	Key         map[string]json.RawMessage `json:"key"`
	Pattern     []string                   `json:"pattern"`
	Ingredients []json.RawMessage          `json:"ingredients"`
	Result      rawRecipeResult            `json:"result"`
}

// LoadRecipeBookFromZip parses item IDs, item tags, and shaped/shapeless
// crafting recipes from a zip archive structured like the vanilla datapack.
func LoadRecipeBookFromZip(zipBytes []byte) (*RecipeBook, error) {
	pack, err := LoadRecipePack(zipBytes)
	if err != nil {
		return nil, err
	}
	return pack.BuildRecipeBook()
}

// BuildRecipeBook builds a crafting RecipeBook from the pre-parsed RecipePack.
func (p *RecipePack) BuildRecipeBook() (*RecipeBook, error) {
	book := &RecipeBook{
		tags:    p.tags,
		recipes: make([]*CraftingRecipe, 0, len(p.recipes)),
		byName:  make(map[string]*CraftingRecipe, len(p.recipes)),
	}

	for _, rf := range p.recipes {
		if rf.headerErr != nil {
			return nil, fmt.Errorf("recipe %s: %w", rf.name, rf.headerErr)
		}
		if rf.rtype != recipeTypeShaped && rf.rtype != recipeTypeShapeless {
			continue
		}
		rec, ok, err := parseCraftingRecipe(rf.name, rf.data, p.tags)
		if err != nil {
			return nil, fmt.Errorf("recipe %s: %w", rf.name, err)
		}
		if !ok {
			continue
		}
		book.recipes = append(book.recipes, rec)
		book.byName[rec.Name] = rec
	}
	book.matchIndex = buildCraftMatchIndex(book.recipes)
	return book, nil
}

// ResolveAllItemTags recursively expands tag references (#namespace:tag) into
// deduplicated canonical item identifiers.
func ResolveAllItemTags(raw map[string][]string) map[string][]string {
	resolved := make(map[string][]string, len(raw))
	visiting := make(map[string]bool)

	var expand func(tag string) []string
	expand = func(tag string) []string {
		tag = CanonicalResourceName(tag)
		if items, ok := resolved[tag]; ok {
			return items
		}
		if visiting[tag] {
			return nil
		}
		visiting[tag] = true
		defer delete(visiting, tag)

		seen := make(map[string]bool)
		var out []string
		for _, entry := range raw[tag] {
			entry = strings.TrimSpace(entry)
			if strings.HasPrefix(entry, "#") {
				for _, sub := range expand(strings.TrimPrefix(entry, "#")) {
					if !seen[sub] {
						seen[sub] = true
						out = append(out, sub)
					}
				}
			} else {
				norm := CanonicalResourceName(entry)
				if norm != "" && !seen[norm] {
					seen[norm] = true
					out = append(out, norm)
				}
			}
		}
		resolved[tag] = out
		return out
	}

	for tag := range raw {
		expand(tag)
	}
	return resolved
}

// CanonicalResourceName normalizes a Minecraft resource identifier to lowercase
// "namespace:path" form, defaulting to the "minecraft:" namespace.
func CanonicalResourceName(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return ""
	}
	if !strings.Contains(s, ":") {
		return "minecraft:" + s
	}
	return s
}

func parseIngredientSpec(raw json.RawMessage, tags map[string][]string) (Ingredient, error) {
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return buildIngredientFromTokens([]string{single}, tags), nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return buildIngredientFromTokens(list, tags), nil
	}
	return Ingredient{}, fmt.Errorf("unsupported ingredient JSON: %s", string(raw))
}

func buildIngredientFromTokens(tokens []string, tags map[string][]string) Ingredient {
	allowed := make(map[string]bool)
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if strings.HasPrefix(tok, "#") {
			tagName := CanonicalResourceName(strings.TrimPrefix(tok, "#"))
			for _, item := range tags[tagName] {
				allowed[item] = true
			}
		} else {
			allowed[CanonicalResourceName(tok)] = true
		}
	}
	return Ingredient{Allowed: allowed}
}

func parseCraftingRecipe(name string, data []byte, tags map[string][]string) (*CraftingRecipe, bool, error) {
	var header struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return nil, false, err
	}
	rtype := CanonicalResourceName(header.Type)
	if rtype != "minecraft:crafting_shaped" && rtype != "minecraft:crafting_shapeless" {
		return nil, false, nil
	}
	var raw rawRecipeFile
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, false, err
	}
	if raw.Result.ID == "" {
		return nil, false, nil
	}
	count := raw.Result.Count
	if count <= 0 {
		count = 1
	}
	resultStack := world.NewNamedItemStack(raw.Result.ID, count)
	if resultStack.IsEmpty() {
		return nil, false, nil
	}

	rec := &CraftingRecipe{
		Name:     CanonicalResourceName(name),
		Type:     rtype,
		Category: raw.Category,
		Group:    raw.Group,
		Result:   resultStack,
	}

	if rtype == "minecraft:crafting_shaped" {
		if len(raw.Pattern) == 0 || len(raw.Pattern) > 3 {
			return nil, false, nil
		}
		keyMap := make(map[rune]Ingredient, len(raw.Key))
		for k, v := range raw.Key {
			runes := []rune(k)
			if len(runes) != 1 {
				continue
			}
			ing, err := parseIngredientSpec(v, tags)
			if err != nil || ing.IsEmpty() {
				return nil, false, err
			}
			keyMap[runes[0]] = ing
		}
		height := len(raw.Pattern)
		width := 0
		rowRunes := make([][]rune, height)
		for r, line := range raw.Pattern {
			rr := []rune(line)
			if len(rr) > width {
				width = len(rr)
			}
			rowRunes[r] = rr
		}
		if width == 0 || width > 3 {
			return nil, false, nil
		}
		pattern := make([]Ingredient, width*height)
		for r := 0; r < height; r++ {
			for c := 0; c < width; c++ {
				ch := ' '
				if c < len(rowRunes[r]) {
					ch = rowRunes[r][c]
				}
				if ch == ' ' {
					continue
				}
				ing, ok := keyMap[ch]
				if !ok {
					return nil, false, nil
				}
				pattern[r*width+c] = ing
			}
		}
		rec.Width = width
		rec.Height = height
		rec.Pattern = pattern
		return rec, true, nil
	}

	// minecraft:crafting_shapeless
	if len(raw.Ingredients) == 0 || len(raw.Ingredients) > 9 {
		return nil, false, nil
	}
	ings := make([]Ingredient, 0, len(raw.Ingredients))
	for _, rawIng := range raw.Ingredients {
		ing, err := parseIngredientSpec(rawIng, tags)
		if err != nil || ing.IsEmpty() {
			return nil, false, err
		}
		ings = append(ings, ing)
	}
	rec.Ingredients = ings
	return rec, true, nil
}

// Count returns the number of loaded crafting recipes in the book.
func (b *RecipeBook) Count() int {
	if b == nil {
		return 0
	}
	return len(b.recipes)
}

// All returns a copy of all loaded crafting recipes in book order.
func (b *RecipeBook) All() []*CraftingRecipe {
	if b == nil {
		return nil
	}
	out := make([]*CraftingRecipe, len(b.recipes))
	copy(out, b.recipes)
	return out
}

// Tags returns a shallow copy of the resolved item tag map.
func (b *RecipeBook) Tags() map[string][]string {
	if b == nil {
		return nil
	}
	out := make(map[string][]string, len(b.tags))
	for k, v := range b.tags {
		cp := make([]string, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}

// HasMatchIndex reports whether the book has a prebuilt craft match index.
func (b *RecipeBook) HasMatchIndex() bool {
	return b != nil && b.matchIndex != nil
}

// Recipe looks up a loaded crafting recipe by its resource identifier.
func (b *RecipeBook) Recipe(name string) (*CraftingRecipe, bool) {
	if b == nil {
		return nil, false
	}
	r, ok := b.byName[CanonicalResourceName(name)]
	return r, ok
}

// TagItems returns the expanded list of item identifiers belonging to an item tag.
func (b *RecipeBook) TagItems(tag string) []string {
	if b == nil {
		return nil
	}
	tag = strings.TrimPrefix(strings.TrimSpace(tag), "#")
	items := b.tags[CanonicalResourceName(tag)]
	out := make([]string, len(items))
	copy(out, items)
	return out
}

// MatchGrid finds the first recipe matching the given width x height crafting
// grid (e.g. 2x2 for player inventory or 3x3 for a crafting table).
func (b *RecipeBook) MatchGrid(grid []world.ItemStack, width, height int) (world.ItemStack, *CraftingRecipe, bool) {
	if b == nil || width <= 0 || height <= 0 || len(grid) < width*height {
		return world.ItemStack{}, nil, false
	}

	minR, maxR := height, -1
	minC, maxC := width, -1
	var nonEmptyBuf [craftIndexMaxStacks]world.ItemStack
	nonEmpty := nonEmptyBuf[:0]
	// Resolved item IDs of nonEmpty, filled on first use by a shapeless
	// candidate (len(nonEmpty) <= 9 whenever a shapeless recipe can match).
	var idBuf [craftIndexMaxStacks]string
	idsReady := false

	for r := 0; r < height; r++ {
		for c := 0; c < width; c++ {
			st := grid[r*width+c]
			if st.IsEmpty() {
				continue
			}
			nonEmpty = append(nonEmpty, st)
			if r < minR {
				minR = r
			}
			if r > maxR {
				maxR = r
			}
			if c < minC {
				minC = c
			}
			if c > maxC {
				maxC = c
			}
		}
	}
	if len(nonEmpty) == 0 {
		return world.ItemStack{}, nil, false
	}

	boxW := maxC - minC + 1
	boxH := maxR - minR + 1

	candidates := b.recipes
	if idx := b.matchIndex; idx != nil && boxW <= craftIndexMaxDim && boxH <= craftIndexMaxDim && len(nonEmpty) <= craftIndexMaxStacks {
		candidates = idx.buckets[boxW][boxH][len(nonEmpty)]
	}

	for _, rec := range candidates {
		if rec.Type == recipeTypeShaped {
			if rec.Width != boxW || rec.Height != boxH {
				continue
			}
			if MatchShapedBox(rec, grid, width, minR, minC, false) ||
				(boxW > 1 && MatchShapedBox(rec, grid, width, minR, minC, true)) {
				return rec.Result, rec, true
			}
		} else if rec.Type == recipeTypeShapeless {
			if len(rec.Ingredients) != len(nonEmpty) {
				continue
			}
			if !idsReady {
				for i := range nonEmpty {
					idBuf[i] = nonEmpty[i].ResolvedID()
				}
				idsReady = true
			}
			if matchShapeless(rec.Ingredients, idBuf[:len(nonEmpty)]) {
				return rec.Result, rec, true
			}
		}
	}
	return world.ItemStack{}, nil, false
}

// MatchShapedBox reports whether rec matches the sub-box starting at (minR, minC)
// inside a grid of width gridW, optionally mirrored horizontally.
func MatchShapedBox(rec *CraftingRecipe, grid []world.ItemStack, gridW, minR, minC int, mirror bool) bool {
	for r := 0; r < rec.Height; r++ {
		for c := 0; c < rec.Width; c++ {
			patCol := c
			if mirror {
				patCol = rec.Width - 1 - c
			}
			ing := rec.Pattern[r*rec.Width+patCol]
			st := grid[(minR+r)*gridW+(minC+c)]
			if !ing.Matches(st) {
				return false
			}
		}
	}
	return true
}

// matchShapeless reports whether every ingredient can be assigned a distinct
// stack, where ids holds the resolved item ID of each non-empty stack. (A
// non-empty stack satisfies an ingredient exactly when its ID is allowed.)
func matchShapeless(ings []Ingredient, ids []string) bool {
	var used [craftIndexMaxStacks]bool
	return matchShapelessFrom(ings, ids, &used, 0)
}

func matchShapelessFrom(ings []Ingredient, ids []string, used *[craftIndexMaxStacks]bool, idx int) bool {
	if idx == len(ings) {
		return true
	}
	allowed := ings[idx].Allowed
	for i := 0; i < len(ids); i++ {
		if used[i] || !allowed[ids[i]] {
			continue
		}
		used[i] = true
		if matchShapelessFrom(ings, ids, used, idx+1) {
			return true
		}
		used[i] = false
	}
	return false
}

// MatchCraftingGrid matches a 2x2 or 3x3 crafting grid against DefaultRecipeBook().
func MatchCraftingGrid(grid []world.ItemStack, width, height int) (world.ItemStack, *CraftingRecipe, bool) {
	return DefaultRecipeBook().MatchGrid(grid, width, height)
}
