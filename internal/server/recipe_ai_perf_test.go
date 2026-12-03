package server

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"regionio/internal/world"
)

// ---- deterministic fingerprints of every parsed recipe book -----------------

func ingredientKey(ing Ingredient) string {
	keys := make([]string, 0, len(ing.Allowed))
	for k, ok := range ing.Allowed {
		if ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	return "{" + strings.Join(keys, ",") + "}"
}

func stackKey(st world.ItemStack) string {
	return fmt.Sprintf("%s#%d@%d", st.ResolvedID(), st.ResolvedItemID(), st.Count)
}

func hashLines(lines []string) string {
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func tagsFingerprint(tags map[string][]string) string {
	names := make([]string, 0, len(tags))
	for n := range tags {
		names = append(names, n)
	}
	sort.Strings(names)
	lines := make([]string, 0, len(names))
	for _, n := range names {
		lines = append(lines, n+"="+strings.Join(tags[n], ","))
	}
	return hashLines(lines)
}

func craftingBookFingerprint(b *RecipeBook) (int, string) {
	lines := []string{"tags:" + tagsFingerprint(b.tags)}
	for _, r := range b.recipes {
		var sb strings.Builder
		fmt.Fprintf(&sb, "%s|%s|%s|%s|%dx%d|%s|", r.Name, r.Type, r.Category, r.Group, r.Width, r.Height, stackKey(r.Result))
		for _, ing := range r.Pattern {
			sb.WriteString(ingredientKey(ing))
		}
		sb.WriteString("|")
		for _, ing := range r.Ingredients {
			sb.WriteString(ingredientKey(ing))
		}
		lines = append(lines, sb.String())
	}
	names := make([]string, 0, len(b.byName))
	for n, r := range b.byName {
		names = append(names, n+"->"+r.Name)
	}
	sort.Strings(names)
	lines = append(lines, names...)
	return len(b.recipes), hashLines(lines)
}

func smeltingBookFingerprint(b *SmeltingBook) (int, string) {
	var lines []string
	for _, r := range b.recipes {
		lines = append(lines, fmt.Sprintf("%s|%s|%s|%s|%s|%s|%v|%d",
			r.Name, r.Type, r.Category, r.Group, ingredientKey(r.Ingredient), stackKey(r.Result), r.Experience, r.CookingTime))
	}
	types := make([]string, 0, len(b.byType))
	for t := range b.byType {
		types = append(types, t)
	}
	sort.Strings(types)
	for _, t := range types {
		var names []string
		for _, r := range b.byType[t] {
			names = append(names, r.Name)
		}
		lines = append(lines, "type:"+t+"="+strings.Join(names, ","))
	}
	fuels := make([]string, 0, len(b.fuels))
	for id, ticks := range b.fuels {
		fuels = append(fuels, fmt.Sprintf("%s=%d", id, ticks))
	}
	sort.Strings(fuels)
	lines = append(lines, fuels...)
	return len(b.recipes), hashLines(lines)
}

func stonecutterBookFingerprint(b *StonecutterBook) (int, string) {
	var lines []string
	for _, r := range b.recipes {
		lines = append(lines, fmt.Sprintf("%s|%s|%s|%s", r.Name, r.Group, ingredientKey(r.Ingredient), stackKey(r.Result)))
	}
	return len(b.recipes), hashLines(lines)
}

func smithingBookFingerprint(b *SmithingBook) (int, string) {
	var lines []string
	for _, r := range b.transforms {
		lines = append(lines, fmt.Sprintf("T|%s|%s|%s|%s|%s", r.Name, ingredientKey(r.Template), ingredientKey(r.Base), ingredientKey(r.Addition), stackKey(r.Result)))
	}
	for _, r := range b.trims {
		lines = append(lines, fmt.Sprintf("R|%s|%s|%s|%s|%s", r.Name, ingredientKey(r.Template), ingredientKey(r.Base), ingredientKey(r.Addition), r.Pattern))
	}
	names := make([]string, 0, len(b.byName))
	for n := range b.byName {
		names = append(names, n)
	}
	sort.Strings(names)
	lines = append(lines, names...)
	return len(b.transforms) + len(b.trims), hashLines(lines)
}

func itemTableFingerprint() string {
	lines := make([]string, 0, 2200)
	for id := int32(0); id < 2200; id++ {
		lines = append(lines, fmt.Sprintf("%d=%s", id, world.ItemIDToName(id)))
	}
	return hashLines(lines)
}

// ---- benchmarks ------------------------------------------------------------

func benchStack(id string) world.ItemStack { return world.NewNamedItemStack(id, 1) }

func BenchmarkRecipePackLoadFourPass(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := LoadRecipeBookFromZip(embeddedRecipeData); err != nil {
			b.Fatal(err)
		}
		if _, err := LoadSmeltingBookFromZip(embeddedRecipeData); err != nil {
			b.Fatal(err)
		}
		if _, err := LoadStonecutterBookFromZip(embeddedRecipeData); err != nil {
			b.Fatal(err)
		}
		if _, err := LoadSmithingBookFromZip(embeddedRecipeData); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCraftMatchShaped(b *testing.B) {
	DefaultRecipeBook()
	plank := benchStack("minecraft:oak_planks")
	stick := benchStack("minecraft:stick")
	iron := benchStack("minecraft:iron_ingot")
	grid := []world.ItemStack{
		iron, iron, iron,
		{}, stick, {},
		{}, stick, {},
	}
	small := []world.ItemStack{plank, plank, plank, plank}
	if _, _, ok := MatchCraftingGrid(grid, 3, 3); !ok {
		b.Fatal("iron pickaxe grid must match")
	}
	if _, _, ok := MatchCraftingGrid(small, 2, 2); !ok {
		b.Fatal("crafting table grid must match")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		MatchCraftingGrid(grid, 3, 3)
		MatchCraftingGrid(small, 2, 2)
	}
}

func BenchmarkCraftMatchShapeless(b *testing.B) {
	DefaultRecipeBook()
	grid := []world.ItemStack{
		benchStack("minecraft:iron_ingot"), benchStack("minecraft:flint"), {},
		{}, {}, {},
		{}, {}, {},
	}
	if _, _, ok := MatchCraftingGrid(grid, 3, 3); !ok {
		b.Fatal("flint and steel grid must match")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		MatchCraftingGrid(grid, 3, 3)
	}
}

func BenchmarkCraftMatchMiss(b *testing.B) {
	DefaultRecipeBook()
	dirt := benchStack("minecraft:dirt")
	grid := []world.ItemStack{
		dirt, {}, dirt,
		{}, dirt, {},
		dirt, {}, dirt,
	}
	if _, _, ok := MatchCraftingGrid(grid, 3, 3); ok {
		b.Fatal("dirt X grid must not match")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		MatchCraftingGrid(grid, 3, 3)
	}
}

func perfFlatCache() *world.Cache {
	return world.NewCache(-1, world.GenerateFlat)
}

func BenchmarkFindPathShort(b *testing.B) {
	chunks := perfFlatCache()
	feetY := world.FlatSurfaceY + 1
	if len(FindPath(chunks, 8, feetY, 9, 8, feetY, 13, MaxPathSearchNodes)) == 0 {
		b.Fatal("expected a path")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		FindPath(chunks, 8, feetY, 9, 8, feetY, 13, MaxPathSearchNodes)
	}
}

func BenchmarkFindPathObstacle(b *testing.B) {
	chunks := perfFlatCache()
	feetY := world.FlatSurfaceY + 1
	for x := 2; x <= 14; x++ {
		chunks.SetBlock(x, feetY, 11, world.StateStone)
		chunks.SetBlock(x, feetY+1, 11, world.StateStone)
	}
	if len(FindPath(chunks, 8, feetY, 9, 8, feetY, 13, MaxPathSearchNodes)) == 0 {
		b.Fatal("expected a path around the wall")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		FindPath(chunks, 8, feetY, 9, 8, feetY, 13, MaxPathSearchNodes)
	}
}

func BenchmarkFindPathUnreachable(b *testing.B) {
	chunks := perfFlatCache()
	feetY := world.FlatSurfaceY + 1
	// Fully enclose the goal column with a 2-high ring.
	for x := 6; x <= 10; x++ {
		for z := 11; z <= 15; z++ {
			if x == 8 && z == 13 {
				continue
			}
			if x > 6 && x < 10 && z > 11 && z < 15 {
				continue
			}
			chunks.SetBlock(x, feetY, z, world.StateStone)
			chunks.SetBlock(x, feetY+1, z, world.StateStone)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		FindPath(chunks, 0, feetY, 0, 8, feetY, 13, MaxPathSearchNodes)
	}
}

func BenchmarkRecipePackLoadShared(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		pack, err := loadRecipePack(embeddedRecipeData)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := pack.buildRecipeBook(); err != nil {
			b.Fatal(err)
		}
		if _, err := pack.buildSmeltingBook(); err != nil {
			b.Fatal(err)
		}
		if _, err := pack.buildStonecutterBook(); err != nil {
			b.Fatal(err)
		}
		if _, err := pack.buildSmithingBook(); err != nil {
			b.Fatal(err)
		}
	}
}

// ---- recipe loading equivalence --------------------------------------------

// Fingerprints captured from the pre-optimization per-book loaders (four
// independent passes over recipe_data.zip).
const (
	goldenCraftingCount     = 1030
	goldenCraftingPrint     = "d3e004cf1ada3e2e"
	goldenSmeltingCount     = 116
	goldenSmeltingPrint     = "0722117ff2e20262"
	goldenStonecutterCount  = 275
	goldenStonecutterPrint  = "21f5ef7681c9500f"
	goldenSmithingCount     = 30
	goldenSmithingPrint     = "2a30270b4c5ec96d"
	goldenItemTableFinprint = "4e5c66835dbdd957"
)

func checkFingerprint(t *testing.T, name string, n int, fp string, wantN int, wantFP string) {
	t.Helper()
	if n != wantN || fp != wantFP {
		t.Errorf("%s book = %d recipes / %s, want %d / %s", name, n, fp, wantN, wantFP)
	}
}

func TestRecipePackDefaultBooksMatchGoldenFingerprints(t *testing.T) {
	n, fp := craftingBookFingerprint(DefaultRecipeBook())
	checkFingerprint(t, "crafting", n, fp, goldenCraftingCount, goldenCraftingPrint)
	n, fp = smeltingBookFingerprint(DefaultSmeltingBook())
	checkFingerprint(t, "smelting", n, fp, goldenSmeltingCount, goldenSmeltingPrint)
	n, fp = stonecutterBookFingerprint(DefaultStonecutterBook())
	checkFingerprint(t, "stonecutter", n, fp, goldenStonecutterCount, goldenStonecutterPrint)
	n, fp = smithingBookFingerprint(DefaultSmithingBook())
	checkFingerprint(t, "smithing", n, fp, goldenSmithingCount, goldenSmithingPrint)
	if got := itemTableFingerprint(); got != goldenItemTableFinprint {
		t.Errorf("item table fingerprint = %s, want %s", got, goldenItemTableFinprint)
	}
}

func TestRecipePackStandaloneLoadersMatchSharedPack(t *testing.T) {
	crafting, err := LoadRecipeBookFromZip(embeddedRecipeData)
	if err != nil {
		t.Fatal(err)
	}
	smelting, err := LoadSmeltingBookFromZip(embeddedRecipeData)
	if err != nil {
		t.Fatal(err)
	}
	stonecutter, err := LoadStonecutterBookFromZip(embeddedRecipeData)
	if err != nil {
		t.Fatal(err)
	}
	smithing, err := LoadSmithingBookFromZip(embeddedRecipeData)
	if err != nil {
		t.Fatal(err)
	}
	n, fp := craftingBookFingerprint(crafting)
	checkFingerprint(t, "crafting", n, fp, goldenCraftingCount, goldenCraftingPrint)
	n, fp = smeltingBookFingerprint(smelting)
	checkFingerprint(t, "smelting", n, fp, goldenSmeltingCount, goldenSmeltingPrint)
	n, fp = stonecutterBookFingerprint(stonecutter)
	checkFingerprint(t, "stonecutter", n, fp, goldenStonecutterCount, goldenStonecutterPrint)
	n, fp = smithingBookFingerprint(smithing)
	checkFingerprint(t, "smithing", n, fp, goldenSmithingCount, goldenSmithingPrint)

	// Books built from one shared pack share its resolved tag table and all
	// agree with the defaults.
	pack, err := defaultRecipePack()
	if err != nil {
		t.Fatal(err)
	}
	again, err := defaultRecipePack()
	if err != nil || again != pack {
		t.Fatalf("defaultRecipePack must return the same pack on every call (err=%v)", err)
	}
	book, err := pack.buildRecipeBook()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(book.tags, DefaultRecipeBook().tags) {
		t.Error("shared pack tags differ from default crafting book tags")
	}
	for _, tag := range []string{"minecraft:planks", "#minecraft:logs", "minecraft:wool"} {
		if got, want := book.TagItems(tag), DefaultRecipeBook().TagItems(tag); !reflect.DeepEqual(got, want) || len(got) == 0 {
			t.Errorf("TagItems(%q) mismatch or empty: %v vs %v", tag, got, want)
		}
	}
}

func buildTestZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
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
	return buf.Bytes()
}

func TestRecipePackErrorPaths(t *testing.T) {
	loaders := map[string]func([]byte) error{
		"crafting":    func(b []byte) error { _, err := LoadRecipeBookFromZip(b); return err },
		"smelting":    func(b []byte) error { _, err := LoadSmeltingBookFromZip(b); return err },
		"stonecutter": func(b []byte) error { _, err := LoadStonecutterBookFromZip(b); return err },
		"smithing":    func(b []byte) error { _, err := LoadSmithingBookFromZip(b); return err },
	}
	cases := map[string]struct {
		files  map[string]string
		errSub string
	}{
		"not a zip":      {nil, ""},
		"bad items":      {map[string]string{"data/minecraft/items.json": "{"}, "parsing items.json"},
		"bad tag":        {map[string]string{"data/minecraft/tags/item/x.json": "["}, "parsing item tag"},
		"bad recipe hdr": {map[string]string{"data/minecraft/recipe/x.json": "{"}, "minecraft:x"},
	}
	for caseName, tc := range cases {
		var data []byte
		if tc.files == nil {
			data = []byte("definitely not a zip archive")
		} else {
			data = buildTestZip(t, tc.files)
		}
		for loaderName, load := range loaders {
			err := load(data)
			if err == nil {
				t.Errorf("%s/%s: expected error", caseName, loaderName)
				continue
			}
			if !strings.Contains(err.Error(), tc.errSub) {
				t.Errorf("%s/%s: error %q lacks %q", caseName, loaderName, err, tc.errSub)
			}
		}
	}

	// An empty datapack loads cleanly into empty books and unhandled recipe
	// types are skipped without being retained.
	empty := buildTestZip(t, map[string]string{
		"data/minecraft/recipe/special.json": `{"type":"minecraft:crafting_special_firework_star"}`,
		"data/minecraft/recipe/notes.txt":    "ignored",
	})
	pack, err := loadRecipePack(empty)
	if err != nil {
		t.Fatal(err)
	}
	if len(pack.recipes) != 0 {
		t.Errorf("unhandled recipe types must be dropped, kept %d", len(pack.recipes))
	}
	for name, load := range loaders {
		if err := load(empty); err != nil {
			t.Errorf("%s: empty datapack must load, got %v", name, err)
		}
	}
}

// ---- crafting match equivalence --------------------------------------------

// matchGridReference is the pre-index linear scan over every recipe.
func matchGridReference(b *RecipeBook, grid []world.ItemStack, width, height int) (world.ItemStack, *CraftingRecipe, bool) {
	if b == nil || width <= 0 || height <= 0 || len(grid) < width*height {
		return world.ItemStack{}, nil, false
	}
	minR, maxR := height, -1
	minC, maxC := width, -1
	var nonEmpty []world.ItemStack
	for r := 0; r < height; r++ {
		for c := 0; c < width; c++ {
			st := grid[r*width+c]
			if st.IsEmpty() {
				continue
			}
			nonEmpty = append(nonEmpty, st)
			minR, maxR = min(minR, r), max(maxR, r)
			minC, maxC = min(minC, c), max(maxC, c)
		}
	}
	if len(nonEmpty) == 0 {
		return world.ItemStack{}, nil, false
	}
	boxW := maxC - minC + 1
	boxH := maxR - minR + 1
	for _, rec := range b.recipes {
		if rec.Type == "minecraft:crafting_shaped" {
			if rec.Width != boxW || rec.Height != boxH {
				continue
			}
			if matchShapedBox(rec, grid, width, minR, minC, false) ||
				(boxW > 1 && matchShapedBox(rec, grid, width, minR, minC, true)) {
				return rec.Result, rec, true
			}
		} else if rec.Type == "minecraft:crafting_shapeless" {
			if len(rec.Ingredients) != len(nonEmpty) {
				continue
			}
			var used [9]bool
			var dfs func(idx int) bool
			dfs = func(idx int) bool {
				if idx == len(rec.Ingredients) {
					return true
				}
				for i := range nonEmpty {
					if used[i] || !rec.Ingredients[idx].Matches(nonEmpty[i]) {
						continue
					}
					used[i] = true
					if dfs(idx + 1) {
						return true
					}
					used[i] = false
				}
				return false
			}
			if dfs(0) {
				return rec.Result, rec, true
			}
		}
	}
	return world.ItemStack{}, nil, false
}

func sortedAllowed(ing Ingredient) []string {
	keys := make([]string, 0, len(ing.Allowed))
	for k := range ing.Allowed {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func pickStack(rng *rand.Rand, ing Ingredient) world.ItemStack {
	keys := sortedAllowed(ing)
	if len(keys) == 0 {
		return world.ItemStack{}
	}
	k := keys[0]
	if rng.Intn(3) == 0 {
		k = keys[rng.Intn(len(keys))]
	}
	return world.NewNamedItemStack(k, 1)
}

func TestCraftMatchIndexMatchesLinearScan(t *testing.T) {
	book := DefaultRecipeBook()
	if book.matchIndex == nil {
		t.Fatal("default recipe book must carry a match index")
	}
	rng := rand.New(rand.NewSource(2612))
	noise := []world.ItemStack{
		world.NewNamedItemStack("minecraft:oak_planks", 1), world.NewNamedItemStack("minecraft:birch_planks", 1),
		world.NewNamedItemStack("minecraft:stick", 1), world.NewNamedItemStack("minecraft:cobblestone", 1),
		world.NewNamedItemStack("minecraft:iron_ingot", 1), world.NewNamedItemStack("minecraft:string", 1),
		world.NewNamedItemStack("minecraft:white_wool", 1), world.NewNamedItemStack("minecraft:dirt", 1),
		world.NewNamedItemStack("minecraft:gold_ingot", 1), world.NewNamedItemStack("minecraft:redstone", 1),
	}
	sizes := [][2]int{{3, 3}, {2, 2}, {3, 2}, {1, 3}, {4, 4}}
	hits, total := 0, 0

	check := func(grid []world.ItemStack, w, h int) {
		t.Helper()
		total++
		gotRes, gotRec, gotOK := book.MatchGrid(grid, w, h)
		wantRes, wantRec, wantOK := matchGridReference(book, grid, w, h)
		if gotOK != wantOK || gotRec != wantRec || gotRes != wantRes {
			t.Fatalf("MatchGrid %dx%d %v = (%v,%v,%v), linear scan = (%v,%v,%v)", w, h, grid, gotRes, recName(gotRec), gotOK, wantRes, recName(wantRec), wantOK)
		}
		if gotOK {
			hits++
		}
	}

	for _, rec := range book.recipes {
		for _, sz := range sizes {
			gw, gh := sz[0], sz[1]
			for variant := 0; variant < 4; variant++ {
				grid := make([]world.ItemStack, gw*gh)
				switch rec.Type {
				case "minecraft:crafting_shaped":
					if rec.Width > gw || rec.Height > gh {
						continue
					}
					oc, or := rng.Intn(gw-rec.Width+1), rng.Intn(gh-rec.Height+1)
					mirror := variant%2 == 1
					for r := 0; r < rec.Height; r++ {
						for c := 0; c < rec.Width; c++ {
							pc := c
							if mirror {
								pc = rec.Width - 1 - c
							}
							grid[(or+r)*gw+oc+c] = pickStack(rng, rec.Pattern[r*rec.Width+pc])
						}
					}
				default:
					if len(rec.Ingredients) > gw*gh {
						continue
					}
					for i, pos := range rng.Perm(gw * gh)[:len(rec.Ingredients)] {
						grid[pos] = pickStack(rng, rec.Ingredients[i])
					}
				}
				check(grid, gw, gh)
				// Mutations: swap, clear or add a stack.
				mut := append([]world.ItemStack(nil), grid...)
				switch variant {
				case 0:
					mut[rng.Intn(len(mut))] = noise[rng.Intn(len(noise))]
				case 1:
					mut[rng.Intn(len(mut))] = world.ItemStack{}
				case 2:
					mut[rng.Intn(len(mut))] = world.NewNamedItemStack("minecraft:dirt", 1)
				}
				check(mut, gw, gh)
			}
		}
	}
	for i := 0; i < 20000; i++ {
		sz := sizes[rng.Intn(len(sizes))]
		grid := make([]world.ItemStack, sz[0]*sz[1])
		for j := range grid {
			if rng.Intn(3) != 0 {
				grid[j] = noise[rng.Intn(len(noise))]
			}
		}
		check(grid, sz[0], sz[1])
	}
	// Degenerate inputs.
	check(nil, 3, 3)
	check(make([]world.ItemStack, 9), 3, 3)
	check(make([]world.ItemStack, 4), 3, 3)
	if hits < 3000 {
		t.Fatalf("equivalence sweep only produced %d hits out of %d grids; recipe grids are not being matched", hits, total)
	}
	t.Logf("%d grids compared, %d matched", total, hits)
}

func recName(r *CraftingRecipe) string {
	if r == nil {
		return "<nil>"
	}
	return r.Name
}

func TestCraftMatchKnownRecipes(t *testing.T) {
	plank := world.NewNamedItemStack("minecraft:oak_planks", 1)
	stick := world.NewNamedItemStack("minecraft:stick", 1)
	iron := world.NewNamedItemStack("minecraft:iron_ingot", 1)
	flint := world.NewNamedItemStack("minecraft:flint", 1)
	cases := []struct {
		name string
		grid []world.ItemStack
		w, h int
		want string
	}{
		{"crafting table 2x2", []world.ItemStack{plank, plank, plank, plank}, 2, 2, "minecraft:crafting_table"},
		{"iron pickaxe 3x3", []world.ItemStack{iron, iron, iron, {}, stick, {}, {}, stick, {}}, 3, 3, "minecraft:iron_pickaxe"},
		{"iron pickaxe shifted down is impossible", []world.ItemStack{{}, {}, {}, iron, iron, iron, {}, stick, {}}, 3, 3, ""},
		{"flint and steel shapeless", []world.ItemStack{{}, flint, {}, {}, {}, {}, iron, {}, {}}, 3, 3, "minecraft:flint_and_steel"},
		{"empty", make([]world.ItemStack, 9), 3, 3, ""},
	}
	for _, tc := range cases {
		_, rec, ok := MatchCraftingGrid(tc.grid, tc.w, tc.h)
		got := ""
		if ok {
			got = rec.Name
		}
		if got != tc.want {
			t.Errorf("%s: matched %q, want %q", tc.name, got, tc.want)
		}
	}
}

// ---- FindPath equivalence --------------------------------------------------

// findPathReference is the original linear-open-set A* with a per-call map,
// kept verbatim so FindPath can be compared against it.
func findPathReference(chunks *world.Cache, startX, startY, startZ, goalX, goalY, goalZ, maxNodes int) []PathNode {
	if startX == goalX && startZ == goalZ {
		return nil
	}
	if maxNodes <= 0 {
		maxNodes = MaxPathSearchNodes
	}
	nodes := make([]astarNode, 0, maxNodes)
	indexByPos := make(map[[3]int]int, maxNodes)
	startH := pathHeuristic(startX, startY, startZ, goalX, goalY, goalZ)
	nodes = append(nodes, astarNode{x: startX, y: startY, z: startZ, g: 0, h: startH, f: startH, parent: -1})
	indexByPos[[3]int{startX, startY, startZ}] = 0
	bestIdx := 0
	bestH := startH
	expanded := 0
	for expanded < maxNodes {
		currIdx := -1
		currF := 1.7976931348623157e308
		for i := range nodes {
			if !nodes[i].closed && nodes[i].f < currF {
				currF = nodes[i].f
				currIdx = i
			}
		}
		if currIdx < 0 {
			break
		}
		curr := nodes[currIdx]
		nodes[currIdx].closed = true
		expanded++
		if curr.h < bestH-1e-4 {
			bestH = curr.h
			bestIdx = currIdx
		}
		if curr.x == goalX && curr.z == goalZ {
			bestIdx = currIdx
			break
		}
		for _, dir := range neighborDirs {
			nx := curr.x + dir[0]
			nz := curr.z + dir[2]
			ny, ok := canStepBetween(chunks, curr.x, curr.y, curr.z, nx, nz)
			if !ok {
				continue
			}
			stepCost := 1.0
			if dir[0] != 0 && dir[2] != 0 {
				stepCost = 1.4142135623730951
			}
			if ny != curr.y {
				stepCost += 0.5
			}
			tentativeG := curr.g + stepCost
			key := [3]int{nx, ny, nz}
			if existingIdx, exists := indexByPos[key]; exists {
				if !nodes[existingIdx].closed && tentativeG < nodes[existingIdx].g {
					nodes[existingIdx].g = tentativeG
					nodes[existingIdx].f = tentativeG + nodes[existingIdx].h
					nodes[existingIdx].parent = currIdx
				}
				continue
			}
			if len(nodes) >= maxNodes*2 {
				continue
			}
			h := pathHeuristic(nx, ny, nz, goalX, goalY, goalZ)
			newIdx := len(nodes)
			nodes = append(nodes, astarNode{x: nx, y: ny, z: nz, g: tentativeG, h: h, f: tentativeG + h, parent: currIdx})
			indexByPos[key] = newIdx
		}
	}
	if bestIdx == 0 {
		return nil
	}
	var rev []PathNode
	for idx := bestIdx; idx > 0; idx = nodes[idx].parent {
		n := nodes[idx]
		rev = append(rev, PathNode{X: n.x, Y: n.y, Z: n.z})
		if len(rev) >= MaxPathWaypoints {
			break
		}
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	return rev
}

// scatterTerrain mutates a flat world inside [0,size)^2 with pillars of
// varying height, pits, water and lava so searches exercise walls, step-ups,
// step-downs and hazards.
func scatterTerrain(chunks *world.Cache, rng *rand.Rand, size int, density float64) {
	for x := 0; x < size; x++ {
		for z := 0; z < size; z++ {
			if rng.Float64() >= density {
				continue
			}
			switch rng.Intn(6) {
			case 0, 1, 2:
				for h := 1; h <= 1+rng.Intn(3); h++ {
					chunks.SetBlock(x, world.FlatSurfaceY+h, z, world.StateStone)
				}
			case 3:
				for d := 0; d <= rng.Intn(4); d++ {
					chunks.SetBlock(x, world.FlatSurfaceY-d, z, world.StateAir)
				}
			case 4:
				chunks.SetBlock(x, world.FlatSurfaceY, z, world.StateWater)
			case 5:
				chunks.SetBlock(x, world.FlatSurfaceY, z, world.StateLava)
			}
		}
	}
}

func TestFindPathMatchesReferenceImplementation(t *testing.T) {
	worlds, queries := 40, 12
	if testing.Short() {
		worlds, queries = 16, 10
	}
	maxNodesChoices := []int{0, 1, 2, 8, 32, 128, 300}
	rng := rand.New(rand.NewSource(775))
	nonNil, total := 0, 0
	for wi := 0; wi < worlds; wi++ {
		chunks := perfFlatCache()
		scatterTerrain(chunks, rng, 24, 0.1+0.5*rng.Float64())
		for qi := 0; qi < queries; qi++ {
			sx, sz := rng.Intn(24), rng.Intn(24)
			gx, gz := rng.Intn(28)-2, rng.Intn(28)-2
			sy := world.FlatSurfaceY + 1 + rng.Intn(3) - 1
			gy := world.FlatSurfaceY + 1 + rng.Intn(5) - 2
			maxNodes := maxNodesChoices[rng.Intn(len(maxNodesChoices))]
			want := findPathReference(chunks, sx, sy, sz, gx, gy, gz, maxNodes)
			got := FindPath(chunks, sx, sy, sz, gx, gy, gz, maxNodes)
			total++
			if got != nil {
				nonNil++
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("world %d query %d: FindPath(%d,%d,%d -> %d,%d,%d max=%d)\n got  %v\n want %v",
					wi, qi, sx, sy, sz, gx, gy, gz, maxNodes, got, want)
			}
			// A second call reuses pooled scratch and must be identical.
			if again := FindPath(chunks, sx, sy, sz, gx, gy, gz, maxNodes); !reflect.DeepEqual(again, want) {
				t.Fatalf("world %d query %d: second FindPath call differs (pooled scratch not clean)", wi, qi)
			}
		}
	}
	if nonNil < total/3 {
		t.Fatalf("only %d of %d queries produced a path; sweep is not exercising the search", nonNil, total)
	}

	// Without a chunk cache the world is treated as open ground.
	for _, mn := range maxNodesChoices {
		want := findPathReference(nil, 0, 70, 0, 9, 70, -7, mn)
		got := FindPath(nil, 0, 70, 0, 9, 70, -7, mn)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("nil cache max=%d: got %v want %v", mn, got, want)
		}
	}
	if got := FindPath(perfFlatCache(), 5, world.FlatSurfaceY+1, 5, 5, world.FlatSurfaceY+1, 5, 0); got != nil {
		t.Fatalf("same-column FindPath = %v, want nil", got)
	}
}

func TestFindPathLargeMaxNodesDoesNotPoisonPool(t *testing.T) {
	chunks := perfFlatCache()
	rng := rand.New(rand.NewSource(1))
	scatterTerrain(chunks, rng, 24, 0.3)
	fy := world.FlatSurfaceY + 1
	for _, mn := range []int{5000, MaxPathSearchNodes, 3, 6000, MaxPathSearchNodes} {
		want := findPathReference(chunks, 1, fy, 1, 22, fy, 22, mn)
		got := FindPath(chunks, 1, fy, 1, 22, fy, 22, mn)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("maxNodes=%d: got %v want %v", mn, got, want)
		}
	}
}

func TestFindPathHeapOrdersTiesByIndex(t *testing.T) {
	s := &pathScratch{}
	in := []openEntry{{2, 5}, {1, 9}, {1, 3}, {3, 0}, {1, 7}, {2, 1}, {0.5, 8}}
	for _, e := range in {
		s.pushOpen(e)
	}
	var got []openEntry
	for len(s.open) > 0 {
		got = append(got, s.popOpen())
	}
	want := []openEntry{{0.5, 8}, {1, 3}, {1, 7}, {1, 9}, {2, 1}, {2, 5}, {3, 0}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("heap pop order = %v, want %v", got, want)
	}
}

func TestBlockMemoMatchesCacheAndSurvivesOverflow(t *testing.T) {
	chunks := perfFlatCache()
	rng := rand.New(rand.NewSource(3))
	scatterTerrain(chunks, rng, 24, 0.5)
	var m blockMemo
	m.reset()
	// Far more distinct positions than the memo will store, repeated twice.
	for pass := 0; pass < 2; pass++ {
		for i := 0; i < blockMemoSlots*3; i++ {
			x, y, z := i%40-8, world.FlatSurfaceY-2+i%7, (i/40)%40-8
			if got, want := m.get(chunks, x, y, z), chunks.GetBlock(x, y, z); got != want {
				t.Fatalf("memo(%d,%d,%d) = %d, cache = %d", x, y, z, got, want)
			}
		}
	}
	if m.count > blockMemoSlots/2 {
		t.Fatalf("memo stored %d entries, limit %d", m.count, blockMemoSlots/2)
	}
	// Coordinates outside int32 bypass the memo but still read through.
	big := 1 << 40
	if got, want := m.get(chunks, big, world.FlatSurfaceY, 0), chunks.GetBlock(big, world.FlatSurfaceY, 0); got != want {
		t.Fatalf("wide-coordinate memo read = %d, want %d", got, want)
	}
	// reset invalidates old entries.
	chunks.SetBlock(1, world.FlatSurfaceY+5, 1, world.StateStone)
	m.reset()
	if got := m.get(chunks, 1, world.FlatSurfaceY+5, 1); got != world.StateStone {
		t.Fatalf("after reset memo returned stale state %d", got)
	}
}

// ---- concurrency -----------------------------------------------------------

func TestRecipeAIConcurrentSafety(t *testing.T) {
	chunks := perfFlatCache()
	rng := rand.New(rand.NewSource(99))
	scatterTerrain(chunks, rng, 24, 0.3)
	fy := world.FlatSurfaceY + 1
	type query struct{ sx, sz, gx, gz, maxNodes int }
	queries := []query{{1, 1, 20, 20, 128}, {2, 20, 20, 2, 64}, {5, 5, 5, 12, 0}, {0, 0, 23, 23, 256}}
	want := make([][]PathNode, len(queries))
	for i, q := range queries {
		want[i] = findPathReference(chunks, q.sx, fy, q.sz, q.gx, fy, q.gz, q.maxNodes)
	}

	plank := world.NewNamedItemStack("minecraft:oak_planks", 1)
	stick := world.NewNamedItemStack("minecraft:stick", 1)
	iron := world.NewNamedItemStack("minecraft:iron_ingot", 1)
	craftGrid := []world.ItemStack{iron, iron, iron, {}, stick, {}, {}, stick, {}}
	tableGrid := []world.ItemStack{plank, plank, plank, plank}
	_, wantPick, _ := matchGridReference(DefaultRecipeBook(), craftGrid, 3, 3)
	_, wantTable, _ := matchGridReference(DefaultRecipeBook(), tableGrid, 2, 2)
	ironOre := world.NewNamedItemStack("minecraft:iron_ore", 1)
	wantSmelt, _ := MatchSmeltingRecipe("minecraft:furnace", ironOre)
	wantCuts := len(AvailableStonecutterRecipes(world.NewNamedItemStack("minecraft:stone", 1)))

	workers, iters := 8, 60
	if testing.Short() {
		iters = 25
	}
	var wg sync.WaitGroup
	errs := make(chan string, workers*iters)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				switch (w + i) % 5 {
				case 0:
					if DefaultRecipeBook().Count() != goldenCraftingCount || DefaultSmeltingBook().Count() != goldenSmeltingCount ||
						DefaultStonecutterBook().Count() != goldenStonecutterCount || DefaultSmithingBook() == nil {
						errs <- "book counts changed under concurrency"
					}
				case 1:
					if _, rec, ok := MatchCraftingGrid(craftGrid, 3, 3); !ok || rec != wantPick {
						errs <- "iron pickaxe match changed"
					}
					if _, rec, ok := MatchCraftingGrid(tableGrid, 2, 2); !ok || rec != wantTable {
						errs <- "crafting table match changed"
					}
				case 2:
					if rec, ok := MatchSmeltingRecipe("minecraft:furnace", ironOre); !ok || rec != wantSmelt {
						errs <- "smelting match changed"
					}
					if len(AvailableStonecutterRecipes(world.NewNamedItemStack("minecraft:stone", 1))) != wantCuts {
						errs <- "stonecutter recipe count changed"
					}
				case 3:
					q := queries[(w+i)%len(queries)]
					idx := (w + i) % len(queries)
					if got := FindPath(chunks, q.sx, fy, q.sz, q.gx, fy, q.gz, q.maxNodes); !reflect.DeepEqual(got, want[idx]) {
						errs <- "FindPath result changed under concurrency"
					}
				case 4:
					// Independent standalone loads race on items.json registration only.
					if i%15 == 0 {
						b, err := LoadRecipeBookFromZip(embeddedRecipeData)
						if err != nil || b.Count() != goldenCraftingCount {
							errs <- "standalone load failed"
						}
					}
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
}
