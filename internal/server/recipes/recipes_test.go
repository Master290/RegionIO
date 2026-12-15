package recipes

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"testing"

	"regionio/internal/protocol"
	"regionio/internal/world"
)

func init() {
	// Load ../recipe_data.zip so internal/server/recipes tests run standalone
	// without importing internal/server or duplicating the 594 KB archive.
	data, err := os.ReadFile(filepath.Join("..", "recipe_data.zip"))
	if err != nil {
		panic("recipes_test: failed to read ../recipe_data.zip: " + err.Error())
	}
	SetDefaultRecipeData(data)
}

func TestDefaultBooksAndSharedPack(t *testing.T) {
	p1, err := DefaultRecipePack()
	if err != nil {
		t.Fatalf("DefaultRecipePack: %v", err)
	}
	p2, err := DefaultRecipePack()
	if err != nil || p1 != p2 {
		t.Fatalf("DefaultRecipePack must return singleton pack (err=%v)", err)
	}

	craft := DefaultRecipeBook()
	if got := craft.Count(); got != 1030 {
		t.Fatalf("DefaultRecipeBook().Count() = %d, want 1030", got)
	}
	if !craft.HasMatchIndex() {
		t.Fatal("DefaultRecipeBook must build matchIndex")
	}

	smelt := DefaultSmeltingBook()
	if got := smelt.Count(); got != 116 {
		t.Fatalf("DefaultSmeltingBook().Count() = %d, want 116", got)
	}
	if !smelt.IsIndexed() {
		t.Fatal("DefaultSmeltingBook must build O(1) indexes")
	}

	sc := DefaultStonecutterBook()
	if got := sc.Count(); got != 275 {
		t.Fatalf("DefaultStonecutterBook().Count() = %d, want 275", got)
	}

	sm := DefaultSmithingBook()
	if got := sm.TotalCount(); got != 30 {
		t.Fatalf("DefaultSmithingBook().TotalCount() = %d, want 30", got)
	}
}

func TestCraftingShapedShapelessAndMirror(t *testing.T) {
	// 1. Shapeless: oak_log -> 4 oak_planks in 2x2 grid
	logGrid := []world.ItemStack{
		world.NewNamedItemStack("minecraft:oak_log", 1), {},
		{}, {},
	}
	res, rec, ok := MatchCraftingGrid(logGrid, 2, 2)
	if !ok || rec == nil || res.ResolvedID() != "minecraft:oak_planks" || res.Count != 4 {
		t.Fatalf("oak_log craft = (%+v, %v, %v), want 4x oak_planks", res, rec, ok)
	}

	// 2. Shaped (mirrored): iron_axe placed in both left and right orientations
	iron := world.NewNamedItemStack("minecraft:iron_ingot", 1)
	stick := world.NewNamedItemStack("minecraft:stick", 1)
	leftAxe := []world.ItemStack{
		iron, iron, {},
		iron, stick, {},
		{}, stick, {},
	}
	rightAxe := []world.ItemStack{
		{}, iron, iron,
		{}, stick, iron,
		{}, stick, {},
	}
	resL, recL, okL := MatchCraftingGrid(leftAxe, 3, 3)
	resR, recR, okR := MatchCraftingGrid(rightAxe, 3, 3)
	if !okL || !okR || resL.ResolvedID() != "minecraft:iron_axe" || resR.ResolvedID() != "minecraft:iron_axe" || recL != recR {
		t.Fatalf("mirrored iron_axe mismatch: L=(%v,%v,%v) R=(%v,%v,%v)", resL, recL, okL, resR, recR, okR)
	}

	// 3. Empty grid returns no match
	if _, _, ok := MatchCraftingGrid(make([]world.ItemStack, 9), 3, 3); ok {
		t.Fatal("empty grid must not match any recipe")
	}
}

func TestSmeltingFuelsExperienceAndUnindexedFallback(t *testing.T) {
	rawIron := world.NewNamedItemStack("minecraft:raw_iron", 1)
	recFurnace, ok := MatchSmeltingRecipe("minecraft:furnace", rawIron)
	if !ok || recFurnace.Result.ResolvedID() != "minecraft:iron_ingot" || recFurnace.CookingTime != DefaultSmeltingCookTime {
		t.Fatalf("furnace raw_iron = (%+v, %v)", recFurnace, ok)
	}
	recBlast, ok := MatchSmeltingRecipe("minecraft:blast_furnace", rawIron)
	if !ok || recBlast.Result.ResolvedID() != "minecraft:iron_ingot" || recBlast.CookingTime != DefaultBlastingCookTime {
		t.Fatalf("blast_furnace raw_iron = (%+v, %v)", recBlast, ok)
	}

	coal := world.NewNamedItemStack("minecraft:coal", 1)
	if got := FuelBurnDuration(coal); got != 1600 {
		t.Fatalf("coal burn duration = %d, want 1600", got)
	}
	if got := FurnaceFuelBurnDuration("minecraft:blast_furnace", coal); got != 800 {
		t.Fatalf("blast_furnace coal burn duration = %d, want 800", got)
	}
	// Non-flammable nether wood must be excluded from fuels.
	if got := FuelBurnDuration(world.NewNamedItemStack("minecraft:crimson_planks", 1)); got != 0 {
		t.Fatalf("crimson_planks must not be fuel, got %d", got)
	}
	if !CanPlaceInFurnaceFuelSlot(world.NewNamedItemStack("minecraft:bucket", 1)) {
		t.Fatal("empty bucket must be allowed in furnace fuel slot")
	}

	// Vanilla fractional XP rounding check.
	if xp := CalculateFurnaceRecipeExperience(1, 0.7, 0.69); xp != 1 {
		t.Fatalf("XP(1, 0.7, 0.69) = %d, want 1", xp)
	}
	if xp := CalculateFurnaceRecipeExperience(1, 0.7, 0.71); xp != 0 {
		t.Fatalf("XP(1, 0.7, 0.71) = %d, want 0", xp)
	}

	// Custom unindexed book fallback.
	customRec := &SmeltingRecipe{
		Name:        "minecraft:custom_smelt",
		Type:        "minecraft:smelting",
		Ingredient:  Ingredient{Allowed: map[string]bool{"minecraft:raw_iron": true}},
		Result:      world.NewNamedItemStack("minecraft:iron_ingot", 1),
		CookingTime: 200,
	}
	unindexed := NewSmeltingBook([]*SmeltingRecipe{customRec}, map[string]int16{"minecraft:coal": 1600}, false)
	if unindexed.IsIndexed() {
		t.Fatal("expected unindexed book")
	}
	if got, ok := unindexed.Match("minecraft:smelting", rawIron); !ok || got != customRec {
		t.Fatalf("unindexed Match = (%v, %v), want customRec", got, ok)
	}
	if got := unindexed.FuelBurnDuration(coal); got != 1600 {
		t.Fatalf("unindexed FuelBurnDuration = %d, want 1600", got)
	}
}

func TestStonecutterAndSmithing(t *testing.T) {
	stone := world.NewNamedItemStack("minecraft:stone", 1)
	cuts := AvailableStonecutterRecipes(stone)
	if len(cuts) == 0 {
		t.Fatal("expected stonecutter recipes for minecraft:stone")
	}
	out, rec, idx, ok := EvaluateStonecutterResult(stone, 0)
	if !ok || idx != 0 || rec != cuts[0] || out != cuts[0].Result {
		t.Fatalf("EvaluateStonecutterResult(stone, 0) = (%+v, %v, %d, %v)", out, rec, idx, ok)
	}
	if _, _, _, ok := EvaluateStonecutterResult(stone, -1); ok {
		t.Fatal("negative selectedIndex must fail")
	}
	if _, _, _, ok := EvaluateStonecutterResult(stone, len(cuts)); ok {
		t.Fatal("out-of-range selectedIndex must fail")
	}

	// Trim registries + protocol & NBT round-trip.
	if len(AllTrimPatterns()) != 18 || len(AllTrimMaterials()) != 11 {
		t.Fatalf("unexpected trim counts: patterns=%d materials=%d", len(AllTrimPatterns()), len(AllTrimMaterials()))
	}
	trim := ArmorTrim{Material: "minecraft:amethyst", Pattern: "minecraft:silence"}
	if !trim.IsValid() {
		t.Fatal("expected valid ArmorTrim")
	}
	raw, err := EncodeArmorTrimPayload(trim)
	if err != nil {
		t.Fatalf("EncodeArmorTrimPayload: %v", err)
	}
	decoded, err := DecodeArmorTrimPayload(raw)
	if err != nil || !decoded.Equal(trim) {
		t.Fatalf("DecodeArmorTrimPayload = (%+v, %v), want %+v", decoded, err, trim)
	}
	nbtComp := ArmorTrimToNBT(trim)
	fromNBT, ok := ArmorTrimFromNBT(nbtComp)
	if !ok || !fromNBT.Equal(trim) {
		t.Fatalf("ArmorTrimFromNBT = (%+v, %v), want %+v", fromNBT, ok, trim)
	}

	// Smithing transform: diamond_chestplate -> netherite_chestplate (preserves existing trim).
	sm := DefaultSmithingBook()
	m, ok := sm.Match(
		world.NewNamedItemStack("minecraft:netherite_upgrade_smithing_template", 1),
		world.NewNamedItemStack("minecraft:diamond_chestplate", 1),
		world.NewNamedItemStack("minecraft:netherite_ingot", 1),
		trim,
	)
	if !ok || m.IsTrim || m.Result.ResolvedID() != "minecraft:netherite_chestplate" || !m.ResultTrim.Equal(trim) {
		t.Fatalf("smithing transform = (%+v, %v)", m, ok)
	}

	// Smithing trim: applying same trim again is rejected (vanilla parity).
	tpl := world.NewNamedItemStack("minecraft:silence_armor_trim_smithing_template", 1)
	armor := world.NewNamedItemStack("minecraft:diamond_chestplate", 1)
	mat := world.NewNamedItemStack("minecraft:amethyst_shard", 1)
	mTrim, ok := sm.Match(tpl, armor, mat, ArmorTrim{})
	if !ok || !mTrim.IsTrim || !mTrim.ResultTrim.Equal(trim) {
		t.Fatalf("smithing trim = (%+v, %v)", mTrim, ok)
	}
	if _, dupOK := sm.Match(tpl, armor, mat, trim); dupOK {
		t.Fatal("re-applying identical ArmorTrim must return false")
	}
}

func TestBrewingMixes(t *testing.T) {
	bottle := world.NewNamedItemStack("minecraft:potion", 1)
	out, pot, ok := BrewPotion(bottle, PotionWater, world.NewNamedItemStack("minecraft:nether_wart", 1))
	if !ok || out.ResolvedID() != "minecraft:potion" || pot != PotionAwkward {
		t.Fatalf("water + nether_wart = (%+v, %q, %v)", out, pot, ok)
	}
	out, pot, ok = BrewPotion(out, pot, world.NewNamedItemStack("minecraft:blaze_powder", 1))
	if !ok || pot != PotionStrength {
		t.Fatalf("awkward + blaze_powder = (%+v, %q, %v)", out, pot, ok)
	}
	out, pot, ok = BrewPotion(out, pot, world.NewNamedItemStack("minecraft:gunpowder", 1))
	if !ok || out.ResolvedID() != "minecraft:splash_potion" || pot != PotionStrength {
		t.Fatalf("strength + gunpowder = (%+v, %q, %v)", out, pot, ok)
	}
	out, pot, ok = BrewPotion(out, pot, world.NewNamedItemStack("minecraft:dragon_breath", 1))
	if !ok || out.ResolvedID() != "minecraft:lingering_potion" || pot != PotionStrength {
		t.Fatalf("splash + dragon_breath = (%+v, %q, %v)", out, pot, ok)
	}
	if !IsBrewingFuel(world.NewNamedItemStack("minecraft:blaze_powder", 1)) {
		t.Fatal("blaze_powder must be brewing fuel")
	}
	if !CanPlaceInBrewingBottleSlot(world.NewNamedItemStack("minecraft:glass_bottle", 1)) {
		t.Fatal("glass_bottle must be allowed in bottle slot")
	}
}

func TestRecipeBookCodecsAndPlacement(t *testing.T) {
	settings := RecipeBookSettings{
		Crafting:     RecipeBookTypeSettings{Open: true, Filtering: false},
		Furnace:      RecipeBookTypeSettings{Open: false, Filtering: true},
		BlastFurnace: RecipeBookTypeSettings{Open: true, Filtering: true},
		Smoker:       RecipeBookTypeSettings{Open: false, Filtering: false},
	}
	raw := EncodeRecipeBookSettingsPacket(settings)
	gotSettings, err := DecodeRecipeBookSettingsPacket(protocol.NewReader(raw))
	if err != nil || gotSettings != settings {
		t.Fatalf("settings round-trip = (%+v, %v), want %+v", gotSettings, err, settings)
	}

	removeIDs := []int32{1, 42, 500}
	gotRemove, err := DecodeRecipeBookRemovePacket(protocol.NewReader(EncodeRecipeBookRemovePacket(removeIDs)))
	if err != nil || !reflect.DeepEqual(gotRemove, removeIDs) {
		t.Fatalf("remove round-trip = (%v, %v), want %v", gotRemove, err, removeIDs)
	}

	dispID, ok := DisplayIDForRecipe("minecraft:crafting_table")
	if !ok {
		t.Fatal("missing DisplayIDForRecipe(minecraft:crafting_table)")
	}
	rec, ok := RecipeByDisplayID(dispID)
	if !ok || rec.Name != "minecraft:crafting_table" {
		t.Fatalf("RecipeByDisplayID(%d) = (%v, %v)", dispID, rec, ok)
	}
	addPkt := EncodeRecipeBookAddPacket([]RecipeBookAddEntry{
		{DisplayID: dispID, Recipe: rec, Notification: true, Highlight: true},
	}, true)
	if len(addPkt) == 0 {
		t.Fatal("EncodeRecipeBookAddPacket returned empty slice")
	}
	if len(EncodePlaceGhostRecipePacket(1, rec)) == 0 {
		t.Fatal("EncodePlaceGhostRecipePacket returned empty slice")
	}
	if len(EncodeUpdateRecipesPacket()) == 0 {
		t.Fatal("EncodeUpdateRecipesPacket returned empty slice")
	}

	// Serverbound packet decoders round-trip.
	w := protocol.NewWriter(16)
	w.VarInt(3)
	w.VarInt(dispID)
	w.Bool(true)
	cid, rid, useMax, err := DecodePlaceRecipePacket(protocol.NewReader(w.Bytes()))
	if err != nil || cid != 3 || rid != dispID || !useMax {
		t.Fatalf("DecodePlaceRecipePacket = (%d, %d, %v, %v)", cid, rid, useMax, err)
	}

	// PlaceOneCraftFromStorage + StackAdditionalCraftFromStorage.
	storage := []world.ItemStack{
		world.NewNamedItemStack("minecraft:oak_planks", 8),
	}
	grid := make([]world.ItemStack, 4)
	if !PlaceOneCraftFromStorage(storage, rec.Pattern, grid) {
		t.Fatal("PlaceOneCraftFromStorage failed for 8 oak_planks -> crafting_table")
	}
	if storage[0].Count != 4 {
		t.Fatalf("remaining planks = %d, want 4", storage[0].Count)
	}
	if !StackAdditionalCraftFromStorage(storage, grid, 64) {
		t.Fatal("StackAdditionalCraftFromStorage failed for second craft")
	}
	if !storage[0].IsEmpty() {
		t.Fatalf("expected empty storage after 2 crafts, got %+v", storage[0])
	}
	for i, cell := range grid {
		if cell.Count != 2 {
			t.Fatalf("grid[%d].Count = %d, want 2", i, cell.Count)
		}
	}
}

func TestLoadRecipePackEmptyAndErrorPaths(t *testing.T) {
	if _, err := LoadRecipePack([]byte("not a zip")); err == nil {
		t.Fatal("expected error for invalid zip")
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	files := map[string]string{
		"data/minecraft/recipe/special.json": `{"type":"minecraft:crafting_special_firework_star"}`,
	}
	names := make([]string, 0, len(files))
	for k := range files {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, n := range names {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(files[n])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	pack, err := LoadRecipePack(buf.Bytes())
	if err != nil {
		t.Fatalf("LoadRecipePack empty: %v", err)
	}
	if pack.RecipeCount() != 0 {
		t.Fatalf("unhandled recipe should be dropped, got %d", pack.RecipeCount())
	}
}

func TestRecipesConcurrentRace(t *testing.T) {
	plank := world.NewNamedItemStack("minecraft:oak_planks", 1)
	tableGrid := []world.ItemStack{plank, plank, plank, plank}
	rawIron := world.NewNamedItemStack("minecraft:raw_iron", 1)
	stone := world.NewNamedItemStack("minecraft:stone", 1)
	tpl := world.NewNamedItemStack("minecraft:netherite_upgrade_smithing_template", 1)
	base := world.NewNamedItemStack("minecraft:diamond_chestplate", 1)
	add := world.NewNamedItemStack("minecraft:netherite_ingot", 1)
	bottle := world.NewNamedItemStack("minecraft:potion", 1)
	wart := world.NewNamedItemStack("minecraft:nether_wart", 1)
	zipData := DefaultRecipeData()

	var wg sync.WaitGroup
	errs := make(chan string, 64)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				if _, rec, ok := MatchCraftingGrid(tableGrid, 2, 2); !ok || rec.Name != "minecraft:crafting_table" {
					errs <- "crafting_table match failed under concurrency"
					return
				}
				if rec, ok := MatchSmeltingRecipe("minecraft:furnace", rawIron); !ok || rec.Result.ResolvedID() != "minecraft:iron_ingot" {
					errs <- "smelting match failed under concurrency"
					return
				}
				if len(AvailableStonecutterRecipes(stone)) == 0 {
					errs <- "stonecutter lookup failed under concurrency"
					return
				}
				if m, ok := DefaultSmithingBook().Match(tpl, base, add, ArmorTrim{}); !ok || m.Result.ResolvedID() != "minecraft:netherite_chestplate" {
					errs <- "smithing match failed under concurrency"
					return
				}
				if _, pot, ok := BrewPotion(bottle, PotionWater, wart); !ok || pot != PotionAwkward {
					errs <- "brewing mix failed under concurrency"
					return
				}
				if _, ok := DefaultRecipeDisplayIndex().DisplayIDForRecipe("minecraft:crafting_table"); !ok {
					errs <- "display index failed under concurrency"
					return
				}
				if i == 0 && id%2 == 0 {
					b, err := LoadRecipeBookFromZip(zipData)
					if err != nil || b.Count() != 1030 {
						errs <- "standalone zip load failed under concurrency"
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
}
