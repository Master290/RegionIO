package recipes

import (
	"encoding/json"
	"fmt"
	"sort"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
	"regionio/internal/world"
)

// TrimPatternEntry describes one entry in the synced 26.1.2 `minecraft:trim_pattern` registry.
type TrimPatternEntry struct {
	Index          int32
	ID             string
	AssetID        string
	TemplateItemID string
	Decal          bool
}

// TrimMaterialEntry describes one entry in the synced 26.1.2 `minecraft:trim_material` registry.
type TrimMaterialEntry struct {
	Index            int32
	ID               string
	AssetName        string
	IngredientItemID string
}

// Vanilla 26.1.2 `minecraft:trim_pattern` registry (indices 0..17 in alphabetical order).
var vanillaTrimPatterns = []TrimPatternEntry{
	{Index: 0, ID: "minecraft:bolt", AssetID: "minecraft:bolt", TemplateItemID: "minecraft:bolt_armor_trim_smithing_template", Decal: true},
	{Index: 1, ID: "minecraft:coast", AssetID: "minecraft:coast", TemplateItemID: "minecraft:coast_armor_trim_smithing_template", Decal: false},
	{Index: 2, ID: "minecraft:dune", AssetID: "minecraft:dune", TemplateItemID: "minecraft:dune_armor_trim_smithing_template", Decal: false},
	{Index: 3, ID: "minecraft:eye", AssetID: "minecraft:eye", TemplateItemID: "minecraft:eye_armor_trim_smithing_template", Decal: false},
	{Index: 4, ID: "minecraft:flow", AssetID: "minecraft:flow", TemplateItemID: "minecraft:flow_armor_trim_smithing_template", Decal: true},
	{Index: 5, ID: "minecraft:host", AssetID: "minecraft:host", TemplateItemID: "minecraft:host_armor_trim_smithing_template", Decal: false},
	{Index: 6, ID: "minecraft:raiser", AssetID: "minecraft:raiser", TemplateItemID: "minecraft:raiser_armor_trim_smithing_template", Decal: false},
	{Index: 7, ID: "minecraft:rib", AssetID: "minecraft:rib", TemplateItemID: "minecraft:rib_armor_trim_smithing_template", Decal: false},
	{Index: 8, ID: "minecraft:sentry", AssetID: "minecraft:sentry", TemplateItemID: "minecraft:sentry_armor_trim_smithing_template", Decal: false},
	{Index: 9, ID: "minecraft:shaper", AssetID: "minecraft:shaper", TemplateItemID: "minecraft:shaper_armor_trim_smithing_template", Decal: false},
	{Index: 10, ID: "minecraft:silence", AssetID: "minecraft:silence", TemplateItemID: "minecraft:silence_armor_trim_smithing_template", Decal: false},
	{Index: 11, ID: "minecraft:snout", AssetID: "minecraft:snout", TemplateItemID: "minecraft:snout_armor_trim_smithing_template", Decal: false},
	{Index: 12, ID: "minecraft:spire", AssetID: "minecraft:spire", TemplateItemID: "minecraft:spire_armor_trim_smithing_template", Decal: false},
	{Index: 13, ID: "minecraft:tide", AssetID: "minecraft:tide", TemplateItemID: "minecraft:tide_armor_trim_smithing_template", Decal: false},
	{Index: 14, ID: "minecraft:vex", AssetID: "minecraft:vex", TemplateItemID: "minecraft:vex_armor_trim_smithing_template", Decal: false},
	{Index: 15, ID: "minecraft:ward", AssetID: "minecraft:ward", TemplateItemID: "minecraft:ward_armor_trim_smithing_template", Decal: false},
	{Index: 16, ID: "minecraft:wayfinder", AssetID: "minecraft:wayfinder", TemplateItemID: "minecraft:wayfinder_armor_trim_smithing_template", Decal: false},
	{Index: 17, ID: "minecraft:wild", AssetID: "minecraft:wild", TemplateItemID: "minecraft:wild_armor_trim_smithing_template", Decal: false},
}

// Vanilla 26.1.2 `minecraft:trim_material` registry (indices 0..10 in alphabetical order).
var vanillaTrimMaterials = []TrimMaterialEntry{
	{Index: 0, ID: "minecraft:amethyst", AssetName: "amethyst", IngredientItemID: "minecraft:amethyst_shard"},
	{Index: 1, ID: "minecraft:copper", AssetName: "copper", IngredientItemID: "minecraft:copper_ingot"},
	{Index: 2, ID: "minecraft:diamond", AssetName: "diamond", IngredientItemID: "minecraft:diamond"},
	{Index: 3, ID: "minecraft:emerald", AssetName: "emerald", IngredientItemID: "minecraft:emerald"},
	{Index: 4, ID: "minecraft:gold", AssetName: "gold", IngredientItemID: "minecraft:gold_ingot"},
	{Index: 5, ID: "minecraft:iron", AssetName: "iron", IngredientItemID: "minecraft:iron_ingot"},
	{Index: 6, ID: "minecraft:lapis", AssetName: "lapis", IngredientItemID: "minecraft:lapis_lazuli"},
	{Index: 7, ID: "minecraft:netherite", AssetName: "netherite", IngredientItemID: "minecraft:netherite_ingot"},
	{Index: 8, ID: "minecraft:quartz", AssetName: "quartz", IngredientItemID: "minecraft:quartz"},
	{Index: 9, ID: "minecraft:redstone", AssetName: "redstone", IngredientItemID: "minecraft:redstone"},
	{Index: 10, ID: "minecraft:resin", AssetName: "resin", IngredientItemID: "minecraft:resin_brick"},
}

// AllTrimPatterns returns a copy of all 18 vanilla 26.1.2 trim pattern registry entries.
func AllTrimPatterns() []TrimPatternEntry {
	out := make([]TrimPatternEntry, len(vanillaTrimPatterns))
	copy(out, vanillaTrimPatterns)
	return out
}

// AllTrimMaterials returns a copy of all 11 vanilla 26.1.2 trim material registry entries.
func AllTrimMaterials() []TrimMaterialEntry {
	out := make([]TrimMaterialEntry, len(vanillaTrimMaterials))
	copy(out, vanillaTrimMaterials)
	return out
}

// LookupTrimPattern finds a TrimPatternEntry by resource ID (e.g. "minecraft:silence" or "silence").
func LookupTrimPattern(id string) (TrimPatternEntry, bool) {
	canon := CanonicalResourceName(id)
	for _, p := range vanillaTrimPatterns {
		if p.ID == canon {
			return p, true
		}
	}
	return TrimPatternEntry{}, false
}

// LookupTrimPatternByIndex finds a TrimPatternEntry by its registry index (0..17).
func LookupTrimPatternByIndex(idx int32) (TrimPatternEntry, bool) {
	if idx < 0 || int(idx) >= len(vanillaTrimPatterns) {
		return TrimPatternEntry{}, false
	}
	return vanillaTrimPatterns[idx], true
}

// LookupTrimPatternByTemplateItem finds a TrimPatternEntry by its smithing template item ID.
func LookupTrimPatternByTemplateItem(itemID string) (TrimPatternEntry, bool) {
	canon := CanonicalResourceName(itemID)
	for _, p := range vanillaTrimPatterns {
		if p.TemplateItemID == canon {
			return p, true
		}
	}
	return TrimPatternEntry{}, false
}

// LookupTrimMaterial finds a TrimMaterialEntry by resource ID (e.g. "minecraft:amethyst" or "amethyst").
func LookupTrimMaterial(id string) (TrimMaterialEntry, bool) {
	canon := CanonicalResourceName(id)
	for _, m := range vanillaTrimMaterials {
		if m.ID == canon {
			return m, true
		}
	}
	return TrimMaterialEntry{}, false
}

// LookupTrimMaterialByIndex finds a TrimMaterialEntry by its registry index (0..10).
func LookupTrimMaterialByIndex(idx int32) (TrimMaterialEntry, bool) {
	if idx < 0 || int(idx) >= len(vanillaTrimMaterials) {
		return TrimMaterialEntry{}, false
	}
	return vanillaTrimMaterials[idx], true
}

// LookupTrimMaterialByIngredientItem finds a TrimMaterialEntry by its addition ingredient item ID
// (e.g. "minecraft:amethyst_shard" -> "minecraft:amethyst").
func LookupTrimMaterialByIngredientItem(itemID string) (TrimMaterialEntry, bool) {
	canon := CanonicalResourceName(itemID)
	for _, m := range vanillaTrimMaterials {
		if m.IngredientItemID == canon {
			return m, true
		}
	}
	return TrimMaterialEntry{}, false
}

// ArmorTrim represents the `minecraft:trim` data component (DataComponentTrim = 62).
type ArmorTrim struct {
	Material string // canonical `minecraft:trim_material` ID, e.g. "minecraft:amethyst"
	Pattern  string // canonical `minecraft:trim_pattern` ID, e.g. "minecraft:silence"
}

// IsValid reports whether both Material and Pattern resolve to valid 26.1.2 registry entries.
func (t ArmorTrim) IsValid() bool {
	if t.Material == "" || t.Pattern == "" {
		return false
	}
	_, okMat := LookupTrimMaterial(t.Material)
	_, okPat := LookupTrimPattern(t.Pattern)
	return okMat && okPat
}

// Equal reports whether t and other represent the exact same material and pattern.
func (t ArmorTrim) Equal(other ArmorTrim) bool {
	if !t.IsValid() || !other.IsValid() {
		return !t.IsValid() && !other.IsValid()
	}
	return CanonicalResourceName(t.Material) == CanonicalResourceName(other.Material) &&
		CanonicalResourceName(t.Pattern) == CanonicalResourceName(other.Pattern)
}

// EncodeArmorTrimComponent writes an ArmorTrim using the 26.1.2 network stream codec:
//   - Holder<TrimMaterial>: VarInt(materialIndex + 1)
//   - Holder<TrimPattern>:  VarInt(patternIndex + 1)
func EncodeArmorTrimComponent(w *protocol.Writer, trim ArmorTrim) error {
	mat, okMat := LookupTrimMaterial(trim.Material)
	if !okMat {
		return fmt.Errorf("smithing: unknown trim material %q", trim.Material)
	}
	pat, okPat := LookupTrimPattern(trim.Pattern)
	if !okPat {
		return fmt.Errorf("smithing: unknown trim pattern %q", trim.Pattern)
	}
	w.VarInt(mat.Index + 1)
	w.VarInt(pat.Index + 1)
	return nil
}

// EncodeArmorTrimPayload encodes an ArmorTrim into a byte slice using the 26.1.2 network stream codec.
func EncodeArmorTrimPayload(trim ArmorTrim) ([]byte, error) {
	w := protocol.NewWriter(8)
	if err := EncodeArmorTrimComponent(w, trim); err != nil {
		return nil, err
	}
	return w.Bytes(), nil
}

// DecodeArmorTrimComponent decodes an ArmorTrim from a protocol.Reader using the 26.1.2 network stream codec.
func DecodeArmorTrimComponent(r *protocol.Reader) (ArmorTrim, error) {
	matHolderID, err := r.VarInt()
	if err != nil {
		return ArmorTrim{}, err
	}
	if matHolderID <= 0 {
		return ArmorTrim{}, fmt.Errorf("smithing: inline trim_material holder not supported (got %d)", matHolderID)
	}
	mat, okMat := LookupTrimMaterialByIndex(matHolderID - 1)
	if !okMat {
		return ArmorTrim{}, fmt.Errorf("smithing: trim_material index %d out of range", matHolderID-1)
	}

	patHolderID, err := r.VarInt()
	if err != nil {
		return ArmorTrim{}, err
	}
	if patHolderID <= 0 {
		return ArmorTrim{}, fmt.Errorf("smithing: inline trim_pattern holder not supported (got %d)", patHolderID)
	}
	pat, okPat := LookupTrimPatternByIndex(patHolderID - 1)
	if !okPat {
		return ArmorTrim{}, fmt.Errorf("smithing: trim_pattern index %d out of range", patHolderID-1)
	}

	return ArmorTrim{
		Material: mat.ID,
		Pattern:  pat.ID,
	}, nil
}

// DecodeArmorTrimPayload decodes an ArmorTrim from raw bytes.
func DecodeArmorTrimPayload(raw []byte) (ArmorTrim, error) {
	return DecodeArmorTrimComponent(protocol.NewReader(raw))
}

func readNBTString(c *nbt.Compound, key string) (string, bool) {
	if c == nil {
		return "", false
	}
	t, ok := c.Get(key)
	if !ok {
		return "", false
	}
	if v, ok := t.(nbt.String); ok {
		return string(v), true
	}
	return "", false
}

// ArmorTrimToNBT serializes an ArmorTrim to its vanilla NBT compound representation
// (`{material: "minecraft:...", pattern: "minecraft:..."}`).
func ArmorTrimToNBT(trim ArmorTrim) *nbt.Compound {
	if !trim.IsValid() {
		return nil
	}
	c := nbt.NewCompound()
	c.Set("material", nbt.String(CanonicalResourceName(trim.Material)))
	c.Set("pattern", nbt.String(CanonicalResourceName(trim.Pattern)))
	return c
}

// ArmorTrimFromNBT parses an ArmorTrim from a vanilla `minecraft:trim` NBT compound.
func ArmorTrimFromNBT(c *nbt.Compound) (ArmorTrim, bool) {
	if c == nil {
		return ArmorTrim{}, false
	}
	mat, okMat := readNBTString(c, "material")
	pat, okPat := readNBTString(c, "pattern")
	if !okMat || !okPat {
		return ArmorTrim{}, false
	}
	trim := ArmorTrim{
		Material: CanonicalResourceName(mat),
		Pattern:  CanonicalResourceName(pat),
	}
	if !trim.IsValid() {
		return ArmorTrim{}, false
	}
	return trim, true
}

// SmithingTransformRecipe represents one `minecraft:smithing_transform` recipe (e.g. netherite upgrade).
type SmithingTransformRecipe struct {
	Name     string
	Template Ingredient
	Base     Ingredient
	Addition Ingredient
	Result   world.ItemStack
}

// SmithingTrimRecipe represents one `minecraft:smithing_trim` recipe (armor trim application).
type SmithingTrimRecipe struct {
	Name     string
	Template Ingredient
	Base     Ingredient
	Addition Ingredient
	Pattern  string // canonical `minecraft:trim_pattern` ID
}

// SmithingMatch holds the pure recipe-layer result of matching a Smithing Table
// input triple (without server-specific ItemMeta).
type SmithingMatch struct {
	RecipeName string
	IsTrim     bool
	Result     world.ItemStack
	ResultTrim ArmorTrim
}

// SmithingBook holds all `minecraft:smithing_transform` and `minecraft:smithing_trim`
// recipes loaded from the embedded vanilla 26.1.2 datapack (`recipe_data.zip`).
type SmithingBook struct {
	transforms []*SmithingTransformRecipe
	trims      []*SmithingTrimRecipe
	byName     map[string]any
}

var (
	defaultSmithingOnce sync.Once
	defaultSmithingBook *SmithingBook
)

// DefaultSmithingBook returns the singleton SmithingBook loaded from the
// embedded vanilla 26.1.2 datapack archive.
func DefaultSmithingBook() *SmithingBook {
	defaultSmithingOnce.Do(func() {
		pack := MustDefaultRecipePack("smithing recipes")
		book, err := pack.BuildSmithingBook()
		if err != nil {
			panic(fmt.Sprintf("server: loading embedded smithing recipes: %v", err))
		}
		defaultSmithingBook = book
	})
	return defaultSmithingBook
}

type rawSmithingTransformFile struct {
	Type     string          `json:"type"`
	Template json.RawMessage `json:"template"`
	Base     json.RawMessage `json:"base"`
	Addition json.RawMessage `json:"addition"`
	Result   rawRecipeResult `json:"result"`
}

type rawSmithingTrimFile struct {
	Type     string          `json:"type"`
	Template json.RawMessage `json:"template"`
	Base     json.RawMessage `json:"base"`
	Addition json.RawMessage `json:"addition"`
	Pattern  string          `json:"pattern"`
}

// LoadSmithingBookFromZip parses all `minecraft:smithing_transform` and
// `minecraft:smithing_trim` recipes from a zip archive structured like the
// vanilla 26.1.2 datapack.
func LoadSmithingBookFromZip(zipBytes []byte) (*SmithingBook, error) {
	pack, err := LoadRecipePack(zipBytes)
	if err != nil {
		return nil, err
	}
	return pack.BuildSmithingBook()
}

// BuildSmithingBook builds a SmithingBook from the pre-parsed RecipePack.
func (p *RecipePack) BuildSmithingBook() (*SmithingBook, error) {
	book := &SmithingBook{
		transforms: make([]*SmithingTransformRecipe, 0, 16),
		trims:      make([]*SmithingTrimRecipe, 0, 20),
		byName:     make(map[string]any, 36),
	}

	for _, rf := range p.recipes {
		if rf.headerErr != nil {
			return nil, fmt.Errorf("smithing recipe %s: %w", rf.name, rf.headerErr)
		}
		switch rf.rtype {
		case "minecraft:smithing_transform":
			rec, ok, err := parseSmithingTransformRecipe(rf.name, rf.data, p.tags)
			if err != nil {
				return nil, fmt.Errorf("smithing_transform %s: %w", rf.name, err)
			}
			if ok {
				book.transforms = append(book.transforms, rec)
				book.byName[rec.Name] = rec
			}
		case "minecraft:smithing_trim":
			rec, ok, err := parseSmithingTrimRecipe(rf.name, rf.data, p.tags)
			if err != nil {
				return nil, fmt.Errorf("smithing_trim %s: %w", rf.name, err)
			}
			if ok {
				book.trims = append(book.trims, rec)
				book.byName[rec.Name] = rec
			}
		}
	}

	return book, nil
}

func parseSmithingTransformRecipe(name string, data []byte, tags map[string][]string) (*SmithingTransformRecipe, bool, error) {
	var raw rawSmithingTransformFile
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, false, err
	}
	if raw.Result.ID == "" {
		return nil, false, nil
	}
	tpl, err := parseIngredientSpec(raw.Template, tags)
	if err != nil || tpl.IsEmpty() {
		return nil, false, err
	}
	base, err := parseIngredientSpec(raw.Base, tags)
	if err != nil || base.IsEmpty() {
		return nil, false, err
	}
	add, err := parseIngredientSpec(raw.Addition, tags)
	if err != nil || add.IsEmpty() {
		return nil, false, err
	}
	count := raw.Result.Count
	if count <= 0 {
		count = 1
	}
	resStack := world.NewNamedItemStack(raw.Result.ID, count)
	if resStack.IsEmpty() {
		return nil, false, nil
	}
	return &SmithingTransformRecipe{
		Name:     CanonicalResourceName(name),
		Template: tpl,
		Base:     base,
		Addition: add,
		Result:   resStack,
	}, true, nil
}

func parseSmithingTrimRecipe(name string, data []byte, tags map[string][]string) (*SmithingTrimRecipe, bool, error) {
	var raw rawSmithingTrimFile
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, false, err
	}
	if raw.Pattern == "" {
		return nil, false, nil
	}
	tpl, err := parseIngredientSpec(raw.Template, tags)
	if err != nil || tpl.IsEmpty() {
		return nil, false, err
	}
	base, err := parseIngredientSpec(raw.Base, tags)
	if err != nil || base.IsEmpty() {
		return nil, false, err
	}
	add, err := parseIngredientSpec(raw.Addition, tags)
	if err != nil || add.IsEmpty() {
		return nil, false, err
	}
	return &SmithingTrimRecipe{
		Name:     CanonicalResourceName(name),
		Template: tpl,
		Base:     base,
		Addition: add,
		Pattern:  CanonicalResourceName(raw.Pattern),
	}, true, nil
}

// TransformCount returns the number of loaded `minecraft:smithing_transform` recipes.
func (b *SmithingBook) TransformCount() int {
	if b == nil {
		return 0
	}
	return len(b.transforms)
}

// TrimCount returns the number of loaded `minecraft:smithing_trim` recipes.
func (b *SmithingBook) TrimCount() int {
	if b == nil {
		return 0
	}
	return len(b.trims)
}

// TotalCount returns the total number of loaded smithing recipes (`smithing_transform` + `smithing_trim`).
func (b *SmithingBook) TotalCount() int {
	if b == nil {
		return 0
	}
	return len(b.transforms) + len(b.trims)
}

// TransformRecipes returns a copy of all loaded `minecraft:smithing_transform` recipes.
func (b *SmithingBook) TransformRecipes() []*SmithingTransformRecipe {
	if b == nil {
		return nil
	}
	out := make([]*SmithingTransformRecipe, len(b.transforms))
	copy(out, b.transforms)
	return out
}

// TrimRecipes returns a copy of all loaded `minecraft:smithing_trim` recipes.
func (b *SmithingBook) TrimRecipes() []*SmithingTrimRecipe {
	if b == nil {
		return nil
	}
	out := make([]*SmithingTrimRecipe, len(b.trims))
	copy(out, b.trims)
	return out
}

// RecipeNames returns the sorted list of all loaded smithing recipe identifiers.
func (b *SmithingBook) RecipeNames() []string {
	if b == nil {
		return nil
	}
	names := make([]string, 0, len(b.byName))
	for n := range b.byName {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// IsTemplateItem reports whether stack is accepted in slot 0 (template) by any smithing recipe.
func (b *SmithingBook) IsTemplateItem(stack world.ItemStack) bool {
	if b == nil || stack.IsEmpty() {
		return false
	}
	for _, r := range b.transforms {
		if r.Template.Matches(stack) {
			return true
		}
	}
	for _, r := range b.trims {
		if r.Template.Matches(stack) {
			return true
		}
	}
	return false
}

// IsBaseItem reports whether stack is accepted in slot 1 (base) by any smithing recipe.
func (b *SmithingBook) IsBaseItem(stack world.ItemStack) bool {
	if b == nil || stack.IsEmpty() {
		return false
	}
	for _, r := range b.transforms {
		if r.Base.Matches(stack) {
			return true
		}
	}
	for _, r := range b.trims {
		if r.Base.Matches(stack) {
			return true
		}
	}
	return false
}

// IsAdditionItem reports whether stack is accepted in slot 2 (addition) by any smithing recipe.
func (b *SmithingBook) IsAdditionItem(stack world.ItemStack) bool {
	if b == nil || stack.IsEmpty() {
		return false
	}
	for _, r := range b.transforms {
		if r.Addition.Matches(stack) {
			return true
		}
	}
	for _, r := range b.trims {
		if r.Addition.Matches(stack) {
			return true
		}
	}
	return false
}

// Match matches (template, base, addition) against loaded `smithing_transform`
// and `smithing_trim` recipes, returning the output stack and resulting ArmorTrim.
func (b *SmithingBook) Match(template, base, addition world.ItemStack, baseTrim ArmorTrim) (SmithingMatch, bool) {
	if b == nil || template.IsEmpty() || base.IsEmpty() || addition.IsEmpty() {
		return SmithingMatch{}, false
	}

	// 1. Check `minecraft:smithing_transform` recipes (e.g. netherite upgrade).
	for _, rec := range b.transforms {
		if rec.Template.Matches(template) && rec.Base.Matches(base) && rec.Addition.Matches(addition) {
			outStack := world.NewItemStack(rec.Result.ResolvedItemID(), rec.Result.Count)
			return SmithingMatch{
				RecipeName: rec.Name,
				IsTrim:     false,
				Result:     outStack,
				ResultTrim: baseTrim,
			}, true
		}
	}

	// 2. Check `minecraft:smithing_trim` recipes (armor trims).
	for _, rec := range b.trims {
		if rec.Template.Matches(template) && rec.Base.Matches(base) && rec.Addition.Matches(addition) {
			mat, okMat := LookupTrimMaterialByIngredientItem(addition.ResolvedID())
			if !okMat {
				return SmithingMatch{}, false
			}
			pat, okPat := LookupTrimPattern(rec.Pattern)
			if !okPat {
				return SmithingMatch{}, false
			}
			newTrim := ArmorTrim{
				Material: mat.ID,
				Pattern:  pat.ID,
			}
			// Vanilla SmithingTrimRecipe.assemble returns ItemStack.EMPTY if the base
			// item already has the identical ArmorTrim.
			if baseTrim.Equal(newTrim) {
				return SmithingMatch{}, false
			}
			return SmithingMatch{
				RecipeName: rec.Name,
				IsTrim:     true,
				Result:     world.NewItemStack(base.ResolvedItemID(), 1),
				ResultTrim: newTrim,
			}, true
		}
	}

	return SmithingMatch{}, false
}
