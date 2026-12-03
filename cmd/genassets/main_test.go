package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

type zipItem struct {
	name    string
	content string
	isDir   bool
	modTime time.Time
}

func buildZipBytes(t *testing.T, items []zipItem) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, item := range items {
		h := &zip.FileHeader{
			Name:   item.name,
			Method: zip.Deflate,
		}
		if !item.modTime.IsZero() {
			h.SetModTime(item.modTime)
		}
		if item.isDir {
			h.SetMode(os.ModeDir | 0o755)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatalf("create zip header %q: %v", item.name, err)
		}
		if !item.isDir {
			if _, err := io.WriteString(w, item.content); err != nil {
				t.Fatalf("write zip entry %q: %v", item.name, err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func writeBundlerJar(t *testing.T, path, innerName string, innerBytes []byte) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if innerName != "" {
		w, err := zw.Create(innerName)
		if err != nil {
			t.Fatalf("create bundler entry %q: %v", innerName, err)
		}
		if _, err := w.Write(innerBytes); err != nil {
			t.Fatalf("write bundler entry %q: %v", innerName, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close bundler zip: %v", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write bundler jar %s: %v", path, err)
	}
}

func syntheticVanillaItems(t1, t2 time.Time) []zipItem {
	return []zipItem{
		// Directories & noise entries that must be skipped.
		{name: "data/minecraft/structure/", isDir: true, modTime: t1},
		{name: "data/minecraft/structure/README.txt", content: "ignored", modTime: t1},
		{name: "data/minecraft/loot_table/blocks/stone.json", content: `{"type":"minecraft:block"}`, modTime: t1},
		{name: "data/minecraft/loot_table/entities/cow.json", content: `{"type":"minecraft:entity"}`, modTime: t2},
		{name: "data/minecraft/worldgen/noise_settings/amplified.json", content: `{"sea_level":63}`, modTime: t1},
		{name: "data/minecraft/worldgen/density_function/overworld_large_biomes/depth.json", content: `{}`, modTime: t1},
		{name: "data/minecraft/worldgen/density_function/overworld_amplified/depth.json", content: `{}`, modTime: t2},
		{name: "version.json", content: `{"id":"26.1.2"}`, modTime: t1},

		// Structures (intentionally unsorted).
		{name: "data/minecraft/worldgen/template_pool/village/plains/houses.json", content: `{"fallback":"minecraft:empty","elements":[]}`, modTime: t2},
		{name: "data/minecraft/structure/village/plains/houses/house_1.nbt", content: "NBT-RAW-BYTES", modTime: t1},
		{name: "data/minecraft/worldgen/processor_list/mossify_10_percent.json", content: `{"processors":[]}`, modTime: t2},
		{name: "data/minecraft/trial_spawner/trial_chamber/breeze/normal.json", content: `{"simultaneous_mobs":1}`, modTime: t1},
		{name: "data/minecraft/loot_table/archaeology/desert_pyramid.json", content: `{"pools":[]}`, modTime: t1},
		{name: "data/minecraft/loot_table/chests/ancient_city.json", content: `{"pools":[]}`, modTime: t2},
		{name: "data/minecraft/loot_table/dispensers/trial_chambers/water.json", content: `{"pools":[]}`, modTime: t1},
		{name: "data/minecraft/loot_table/equipment/trial_chamber.json", content: `{"pools":[]}`, modTime: t2},
		{name: "data/minecraft/loot_table/pots/trial_chambers/corridor.json", content: `{"pools":[]}`, modTime: t1},
		{name: "data/minecraft/loot_table/spawners/trial_chamber/key.json", content: `{"pools":[]}`, modTime: t2},

		// Recipes & item tags.
		{name: "data/minecraft/tags/item/planks.json", content: `{"values":["minecraft:oak_planks"]}`, modTime: t2},
		{name: "data/minecraft/recipe/stick.json", content: `{"type":"minecraft:crafting_shaped"}`, modTime: t1},
		{name: "data/minecraft/recipe/acacia_boat.json", content: `{"type":"minecraft:crafting_shaped"}`, modTime: t2},

		// Worldgen data.
		{name: "data/minecraft/worldgen/noise_settings/overworld.json", content: `{"sea_level":63}`, modTime: t1},
		{name: "data/minecraft/worldgen/noise_settings/nether.json", content: `{"sea_level":32}`, modTime: t2},
		{name: "data/minecraft/worldgen/noise_settings/end.json", content: `{"sea_level":0}`, modTime: t1},
		{name: "data/minecraft/worldgen/noise/temperature.json", content: `{"firstOctave":-10,"amplitudes":[1.5]}`, modTime: t1},
		{name: "data/minecraft/worldgen/noise/nether/temperature.json", content: `{"firstOctave":-7,"amplitudes":[1.0]}`, modTime: t2},
		{name: "data/minecraft/worldgen/density_function/zero.json", content: `0.0`, modTime: t1},
		{name: "data/minecraft/worldgen/density_function/overworld/caves/entrances.json", content: `{"type":"minecraft:constant"}`, modTime: t2},
		{name: "data/minecraft/worldgen/structure/village_plains.json", content: `{"type":"minecraft:jigsaw","biomes":"#minecraft:has_structure/village_plains"}`, modTime: t1},
		{name: "data/minecraft/worldgen/structure_set/villages.json", content: `{"structures":[]}`, modTime: t2},
		{name: "data/minecraft/worldgen/configured_carver/cave.json", content: `{"type":"minecraft:cave"}`, modTime: t1},
		{name: "data/minecraft/tags/worldgen/biome/is_ocean.json", content: `{"values":["minecraft:ocean"]}`, modTime: t2},
		{name: "data/minecraft/tags/worldgen/biome/has_structure/village_plains.json", content: `{"values":["minecraft:plains"]}`, modTime: t1},

		// Block tags for carver replaceables flattening (nested + object + optional + cycle).
		{name: "data/minecraft/tags/block/base_stone_overworld.json", content: `{"values":["minecraft:stone","minecraft:deepslate","#minecraft:overworld_carver_replaceables"]}`, modTime: t1},
		{name: "data/minecraft/tags/block/terracotta.json", content: `{"values":["minecraft:terracotta","minecraft:red_terracotta"]}`, modTime: t2},
		{name: "data/minecraft/tags/block/overworld_carver_replaceables.json", content: `{"values":["#minecraft:base_stone_overworld",{"id":"#minecraft:terracotta","required":true},{"id":"#minecraft:optional_missing","required":false},"minecraft:dirt"]}`, modTime: t1},
		{name: "data/minecraft/tags/block/nether_carver_replaceables.json", content: `{"values":["minecraft:netherrack","minecraft:basalt"]}`, modTime: t2},
		// Unrelated corrupt block tag must not break worldgen-data extraction.
		{name: "data/minecraft/tags/block/unrelated_broken.json", content: `{not json`, modTime: t1},
	}
}

func TestSelectionAndMappingRules(t *testing.T) {
	structureCases := []struct {
		in   string
		want bool
	}{
		{"data/minecraft/structure/village/plains/houses/house_1.nbt", true},
		{"data/minecraft/structure/village/plains/houses/house_1.json", false},
		{"data/minecraft/worldgen/template_pool/village/plains/houses.json", true},
		{"data/minecraft/worldgen/processor_list/street_plains.json", true},
		{"data/minecraft/trial_spawner/trial_chamber/breeze/normal.json", true},
		{"data/minecraft/loot_table/archaeology/desert_pyramid.json", true},
		{"data/minecraft/loot_table/chests/ancient_city.json", true},
		{"data/minecraft/loot_table/dispensers/trial_chambers/water.json", true},
		{"data/minecraft/loot_table/equipment/trial_chamber.json", true},
		{"data/minecraft/loot_table/pots/trial_chambers/corridor.json", true},
		{"data/minecraft/loot_table/spawners/trial_chamber/key.json", true},
		{"data/minecraft/loot_table/blocks/stone.json", false},
		{"data/minecraft/loot_table/entities/cow.json", false},
		{"data/minecraft/recipe/stick.json", false},
	}
	for _, tc := range structureCases {
		gotPath, gotOK := selectStructureEntry(tc.in)
		if gotOK != tc.want || (tc.want && gotPath != tc.in) {
			t.Errorf("selectStructureEntry(%q) = (%q, %v), want (%q, %v)", tc.in, gotPath, gotOK, tc.in, tc.want)
		}
	}

	recipeCases := []struct {
		in   string
		want bool
	}{
		{"data/minecraft/recipe/stick.json", true},
		{"data/minecraft/tags/item/planks.json", true},
		{"data/minecraft/items.json", true},
		{"data/minecraft/tags/block/planks.json", false},
		{"data/minecraft/recipe/readme.txt", false},
	}
	for _, tc := range recipeCases {
		gotPath, gotOK := selectRecipeEntry(tc.in)
		if gotOK != tc.want || (tc.want && gotPath != tc.in) {
			t.Errorf("selectRecipeEntry(%q) = (%q, %v), want (%q, %v)", tc.in, gotPath, gotOK, tc.in, tc.want)
		}
	}

	worldgenCases := []struct {
		in      string
		wantOut string
		wantOK  bool
	}{
		{"data/minecraft/worldgen/noise_settings/overworld.json", "overworld.json", true},
		{"data/minecraft/worldgen/noise_settings/nether.json", "nether.json", true},
		{"data/minecraft/worldgen/noise_settings/end.json", "end.json", true},
		{"data/minecraft/worldgen/noise_settings/amplified.json", "", false},
		{"data/minecraft/worldgen/noise/temperature.json", "noise/temperature.json", true},
		{"data/minecraft/worldgen/noise/nether/temperature.json", "noise/nether/temperature.json", true},
		{"data/minecraft/worldgen/density_function/zero.json", "density_function/zero.json", true},
		{"data/minecraft/worldgen/density_function/overworld/caves/entrances.json", "density_function/overworld/caves/entrances.json", true},
		{"data/minecraft/worldgen/density_function/overworld_large_biomes/depth.json", "", false},
		{"data/minecraft/worldgen/density_function/overworld_amplified/depth.json", "", false},
		{"data/minecraft/worldgen/structure/village_plains.json", "structure_json/village_plains.json", true},
		{"data/minecraft/worldgen/structure_set/villages.json", "structure_set/villages.json", true},
		{"data/minecraft/worldgen/configured_carver/cave.json", "carver/cave.json", true},
		{"data/minecraft/tags/worldgen/biome/is_ocean.json", "biome_tag/is_ocean.json", true},
		{"data/minecraft/tags/worldgen/biome/has_structure/ancient_city.json", "biome_tag/ancient_city.json", true},
		{"data/minecraft/worldgen/biome/plains.json", "", false},
	}
	for _, tc := range worldgenCases {
		gotOut, gotOK := mapWorldgenDataEntry(tc.in)
		if gotOut != tc.wantOut || gotOK != tc.wantOK {
			t.Errorf("mapWorldgenDataEntry(%q) = (%q, %v), want (%q, %v)", tc.in, gotOut, gotOK, tc.wantOut, tc.wantOK)
		}
	}
}

func TestExtractAllTargetsDeterministicBundlerAndDirectJar(t *testing.T) {
	dir := t.TempDir()
	t1 := time.Date(2025, 3, 14, 15, 9, 26, 0, time.UTC)
	t2 := time.Date(2026, 7, 4, 12, 0, 0, 0, time.UTC)

	itemsA := syntheticVanillaItems(t1, t2)
	itemsB := make([]zipItem, len(itemsA))
	for i := range itemsA {
		it := itemsA[len(itemsA)-1-i]
		it.modTime = t2.Add(time.Duration(i) * time.Hour)
		itemsB[i] = it
	}

	bundlerA := filepath.Join(dir, "bundler-a.jar")
	bundlerB := filepath.Join(dir, "bundler-b.jar")
	directC := filepath.Join(dir, "server-26.1.2.jar")

	writeBundlerJar(t, bundlerA, "META-INF/versions/26.1.2/server-26.1.2.jar", buildZipBytes(t, itemsA))
	writeBundlerJar(t, bundlerB, "META-INF/versions/26.1.2/server-26.1.2.jar", buildZipBytes(t, itemsB))
	if err := os.WriteFile(directC, buildZipBytes(t, itemsA), 0o644); err != nil {
		t.Fatalf("write direct jar: %v", err)
	}

	// Write both items.json and registries.json representing the exact same item map.
	itemsFile := filepath.Join(dir, "items.json")
	if err := os.WriteFile(itemsFile, []byte(`{"minecraft:stone": 1, "minecraft:air": 0, "minecraft:stick": 2}`), 0o644); err != nil {
		t.Fatal(err)
	}
	registriesFile := filepath.Join(dir, "registries.json")
	registriesJSON := `{
		"minecraft:block": {"entries": {"minecraft:air": {"protocol_id": 0}}},
		"minecraft:item": {
			"default": "minecraft:air",
			"protocol_id": 8,
			"entries": {
				"minecraft:stick": {"protocol_id": 2},
				"minecraft:air": {"protocol_id": 0},
				"minecraft:stone": {"protocol_id": 1}
			}
		}
	}`
	if err := os.WriteFile(registriesFile, []byte(registriesJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	runCase := func(tag, jarPath, itemsPath string) (structBytes, recipeBytes []byte, wgDir string, res summary) {
		t.Helper()
		sub := filepath.Join(dir, tag)
		structOut := filepath.Join(sub, "structure_data.zip")
		recipeOut := filepath.Join(sub, "recipe_data.zip")
		wgDir = filepath.Join(sub, "data")

		var err error
		res, err = run(options{
			serverJar:       jarPath,
			structuresOut:   structOut,
			recipesOut:      recipeOut,
			worldgenDataDir: wgDir,
			itemsPath:       itemsPath,
			only:            "all",
		})
		if err != nil {
			t.Fatalf("run(%s): %v", tag, err)
		}
		structBytes, err = os.ReadFile(structOut)
		if err != nil {
			t.Fatalf("read %s: %v", structOut, err)
		}
		recipeBytes, err = os.ReadFile(recipeOut)
		if err != nil {
			t.Fatalf("read %s: %v", recipeOut, err)
		}
		for _, tmp := range []string{structOut + ".tmp", recipeOut + ".tmp"} {
			if _, err := os.Stat(tmp); !os.IsNotExist(err) {
				t.Errorf("leftover temp file %s", tmp)
			}
		}
		return structBytes, recipeBytes, wgDir, res
	}

	structA, recipeA, wgDirA, resA := runCase("bundler-a-items", bundlerA, itemsFile)
	structB, recipeB, wgDirB, resB := runCase("bundler-b-registries", bundlerB, registriesFile)
	structC, recipeC, wgDirC, resC := runCase("direct-c-items", directC, itemsFile)

	// Verify byte-identical zip archives across bundler (sorted/reversed), direct jar, and items vs registries.
	if !bytes.Equal(structA, structB) || !bytes.Equal(structA, structC) {
		t.Fatalf("structure_data.zip bytes differ across deterministic runs (%d, %d, %d)", len(structA), len(structB), len(structC))
	}
	if !bytes.Equal(recipeA, recipeB) || !bytes.Equal(recipeA, recipeC) {
		t.Fatalf("recipe_data.zip bytes differ across deterministic runs (%d, %d, %d)", len(recipeA), len(recipeB), len(recipeC))
	}
	if resA != resB || resA != resC {
		t.Fatalf("summaries differ: A=%+v B=%+v C=%+v", resA, resB, resC)
	}
	if resA.structuresCount != 10 || resA.recipesCount != 4 || resA.itemsCount != 3 || resA.worldgenDataCount != 14 {
		t.Fatalf("unexpected counts: %+v", resA)
	}

	// Verify structure_data.zip entries, order, and zero UTC timestamps.
	wantStructEntries := []string{
		"data/minecraft/loot_table/archaeology/desert_pyramid.json",
		"data/minecraft/loot_table/chests/ancient_city.json",
		"data/minecraft/loot_table/dispensers/trial_chambers/water.json",
		"data/minecraft/loot_table/equipment/trial_chamber.json",
		"data/minecraft/loot_table/pots/trial_chambers/corridor.json",
		"data/minecraft/loot_table/spawners/trial_chamber/key.json",
		"data/minecraft/structure/village/plains/houses/house_1.nbt",
		"data/minecraft/trial_spawner/trial_chamber/breeze/normal.json",
		"data/minecraft/worldgen/processor_list/mossify_10_percent.json",
		"data/minecraft/worldgen/template_pool/village/plains/houses.json",
	}
	assertZipDeterministic(t, structA, wantStructEntries)

	// Verify recipe_data.zip entries, order, zero UTC timestamps, and formatted items.json.
	wantRecipeEntries := []string{
		"data/minecraft/items.json",
		"data/minecraft/recipe/acacia_boat.json",
		"data/minecraft/recipe/stick.json",
		"data/minecraft/tags/item/planks.json",
	}
	recipeFiles := assertZipDeterministic(t, recipeA, wantRecipeEntries)
	wantItemsJSON := "{\n  \"minecraft:air\": 0,\n  \"minecraft:stone\": 1,\n  \"minecraft:stick\": 2\n}\n"
	if string(recipeFiles["data/minecraft/items.json"]) != wantItemsJSON {
		t.Errorf("items.json mismatch:\ngot:\n%s\nwant:\n%s", string(recipeFiles["data/minecraft/items.json"]), wantItemsJSON)
	}

	// Verify worldgen-data tree is identical across all three runs and has exact expected files.
	treeA := readDirTree(t, wgDirA)
	treeB := readDirTree(t, wgDirB)
	treeC := readDirTree(t, wgDirC)
	if !reflect.DeepEqual(treeA, treeB) || !reflect.DeepEqual(treeA, treeC) {
		t.Fatalf("worldgen-data directory trees differ across runs")
	}

	wantWGPaths := []string{
		"biome_tag/is_ocean.json",
		"biome_tag/village_plains.json",
		"carver/cave.json",
		"carver/nether_replaceable.json",
		"carver/replaceable.json",
		"density_function/overworld/caves/entrances.json",
		"density_function/zero.json",
		"end.json",
		"nether.json",
		"noise/nether/temperature.json",
		"noise/temperature.json",
		"overworld.json",
		"structure_json/village_plains.json",
		"structure_set/villages.json",
	}
	var gotWGPaths []string
	for k := range treeA {
		gotWGPaths = append(gotWGPaths, k)
	}
	sort.Strings(gotWGPaths)
	if !reflect.DeepEqual(gotWGPaths, wantWGPaths) {
		t.Fatalf("worldgen-data paths = %v, want %v", gotWGPaths, wantWGPaths)
	}

	// Verify flattened carver replaceables resolved nested tags & ignored cycles/optional missing tags.
	var overworldRep struct {
		Values []string `json:"values"`
	}
	if err := json.Unmarshal(treeA["carver/replaceable.json"], &overworldRep); err != nil {
		t.Fatalf("decode carver/replaceable.json: %v", err)
	}
	wantRep := []string{
		"minecraft:deepslate",
		"minecraft:dirt",
		"minecraft:red_terracotta",
		"minecraft:stone",
		"minecraft:terracotta",
	}
	if !reflect.DeepEqual(overworldRep.Values, wantRep) {
		t.Errorf("carver/replaceable.json values = %v, want %v", overworldRep.Values, wantRep)
	}

	var netherRep struct {
		Values []string `json:"values"`
	}
	if err := json.Unmarshal(treeA["carver/nether_replaceable.json"], &netherRep); err != nil {
		t.Fatalf("decode carver/nether_replaceable.json: %v", err)
	}
	wantNetherRep := []string{"minecraft:basalt", "minecraft:netherrack"}
	if !reflect.DeepEqual(netherRep.Values, wantNetherRep) {
		t.Errorf("carver/nether_replaceable.json values = %v, want %v", netherRep.Values, wantNetherRep)
	}
}

func TestOnlyFlagAndSkipEmptyPaths(t *testing.T) {
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "server.jar")
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	writeBundlerJar(t, jarPath, "META-INF/versions/26.1.2/server-26.1.2.jar", buildZipBytes(t, syntheticVanillaItems(now, now)))

	t.Run("only structures", func(t *testing.T) {
		sub := filepath.Join(dir, "only-struct")
		sOut := filepath.Join(sub, "s.zip")
		rOut := filepath.Join(sub, "r.zip")
		wOut := filepath.Join(sub, "data")
		res, err := run(options{
			serverJar:       jarPath,
			structuresOut:   sOut,
			recipesOut:      rOut,
			worldgenDataDir: wOut,
			only:            "structures",
		})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if res.structuresCount == 0 || res.recipesCount != 0 || res.worldgenDataCount != 0 {
			t.Fatalf("unexpected summary: %+v", res)
		}
		if _, err := os.Stat(sOut); err != nil {
			t.Errorf("expected %s to exist: %v", sOut, err)
		}
		if _, err := os.Stat(rOut); !os.IsNotExist(err) {
			t.Errorf("expected %s not to exist", rOut)
		}
		if _, err := os.Stat(wOut); !os.IsNotExist(err) {
			t.Errorf("expected %s not to exist", wOut)
		}
	})

	t.Run("only recipes and worldgen-data", func(t *testing.T) {
		sub := filepath.Join(dir, "only-rec-wg")
		sOut := filepath.Join(sub, "s.zip")
		rOut := filepath.Join(sub, "r.zip")
		wOut := filepath.Join(sub, "data")
		res, err := run(options{
			serverJar:       jarPath,
			structuresOut:   sOut,
			recipesOut:      rOut,
			worldgenDataDir: wOut,
			only:            "recipes, worldgen-data",
		})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if res.structuresCount != 0 || res.recipesCount != 3 || res.itemsCount != 0 || res.worldgenDataCount == 0 {
			t.Fatalf("unexpected summary: %+v", res)
		}
		if _, err := os.Stat(sOut); !os.IsNotExist(err) {
			t.Errorf("expected %s not to exist", sOut)
		}
	})

	t.Run("skip via empty output paths", func(t *testing.T) {
		sub := filepath.Join(dir, "skip-empty")
		rOut := filepath.Join(sub, "r.zip")
		res, err := run(options{
			serverJar:       jarPath,
			structuresOut:   "",
			recipesOut:      rOut,
			worldgenDataDir: "",
			only:            "all",
		})
		if err != nil {
			t.Fatalf("run: %v", err)
		}
		if res.structuresCount != 0 || res.recipesCount != 3 || res.worldgenDataCount != 0 {
			t.Fatalf("unexpected summary: %+v", res)
		}
	})
}

// TestCheckedInAssetsCoveredByMappingRules verifies that every single entry in
// RegionIO's real checked-in structure_data.zip, recipe_data.zip, and
// internal/worldgen/data/ tree is recognized by genassets's mapping rules, and
// that items.json round-trips identically through parseItemsSource and
// formatItemsJSON.
func TestCheckedInAssetsCoveredByMappingRules(t *testing.T) {
	root := repoRoot(t)

	t.Run("structure_data.zip", func(t *testing.T) {
		zipPath := filepath.Join(root, "internal", "worldgen", "structure_data.zip")
		zr, err := zip.OpenReader(zipPath)
		if err != nil {
			t.Fatalf("open %s: %v", zipPath, err)
		}
		defer zr.Close()

		counts := map[string]int{}
		total := 0
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			total++
			dst, ok := selectStructureEntry(f.Name)
			if !ok {
				t.Errorf("checked-in structure_data.zip entry %q is not matched by selectStructureEntry", f.Name)
				continue
			}
			if dst != f.Name {
				t.Errorf("selectStructureEntry(%q) mapped to %q, want identity", f.Name, dst)
			}
			switch {
			case strings.HasPrefix(f.Name, "data/minecraft/structure/"):
				counts["structure"]++
			case strings.HasPrefix(f.Name, "data/minecraft/worldgen/template_pool/"):
				counts["template_pool"]++
			case strings.HasPrefix(f.Name, "data/minecraft/worldgen/processor_list/"):
				counts["processor_list"]++
			case strings.HasPrefix(f.Name, "data/minecraft/trial_spawner/"):
				counts["trial_spawner"]++
			case strings.HasPrefix(f.Name, "data/minecraft/loot_table/"):
				counts["loot_table"]++
			}
		}
		if total < 1000 {
			t.Fatalf("expected >1000 entries in structure_data.zip, got %d", total)
		}
		for _, cat := range []string{"structure", "template_pool", "processor_list", "trial_spawner", "loot_table"} {
			if counts[cat] == 0 {
				t.Errorf("category %q had 0 entries in checked-in structure_data.zip", cat)
			}
		}
	})

	t.Run("recipe_data.zip", func(t *testing.T) {
		zipPath := filepath.Join(root, "internal", "server", "recipe_data.zip")
		zr, err := zip.OpenReader(zipPath)
		if err != nil {
			t.Fatalf("open %s: %v", zipPath, err)
		}
		defer zr.Close()

		var recipeCount, tagCount int
		sawItems := false
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			dst, ok := selectRecipeEntry(f.Name)
			if !ok {
				t.Errorf("checked-in recipe_data.zip entry %q is not matched by selectRecipeEntry", f.Name)
				continue
			}
			if dst != f.Name {
				t.Errorf("selectRecipeEntry(%q) mapped to %q, want identity", f.Name, dst)
			}
			switch {
			case f.Name == "data/minecraft/items.json":
				sawItems = true
				raw, err := readZipFile(f)
				if err != nil {
					t.Fatalf("read items.json: %v", err)
				}
				parsed, err := parseItemsSource(raw)
				if err != nil {
					t.Fatalf("parseItemsSource(checked-in items.json): %v", err)
				}
				reformatted, err := formatItemsJSON(parsed)
				if err != nil {
					t.Fatalf("formatItemsJSON: %v", err)
				}
				if !bytes.Equal(raw, reformatted) {
					t.Errorf("formatItemsJSON did not byte-match checked-in data/minecraft/items.json (%d vs %d bytes)", len(reformatted), len(raw))
				}
			case strings.HasPrefix(f.Name, "data/minecraft/recipe/"):
				recipeCount++
			case strings.HasPrefix(f.Name, "data/minecraft/tags/item/"):
				tagCount++
			}
		}
		if !sawItems {
			t.Error("checked-in recipe_data.zip missing data/minecraft/items.json")
		}
		if recipeCount < 1000 || tagCount < 100 {
			t.Fatalf("unexpected checked-in recipe_data.zip counts: recipes=%d, tags=%d", recipeCount, tagCount)
		}
	})

	t.Run("internal/worldgen/data", func(t *testing.T) {
		dataDir := filepath.Join(root, "internal", "worldgen", "data")
		total := 0
		err := filepath.WalkDir(dataDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(dataDir, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			total++

			// Synthesized flattened carver replaceable tags.
			if rel == "carver/replaceable.json" || rel == "carver/nether_replaceable.json" {
				return nil
			}

			// Reconstruct candidate vanilla jar path and verify mapWorldgenDataEntry maps it back to rel.
			var candidateJarPath string
			switch {
			case rel == "overworld.json" || rel == "nether.json" || rel == "end.json":
				candidateJarPath = "data/minecraft/worldgen/noise_settings/" + rel
			case strings.HasPrefix(rel, "noise/"):
				candidateJarPath = "data/minecraft/worldgen/" + rel
			case strings.HasPrefix(rel, "density_function/"):
				candidateJarPath = "data/minecraft/worldgen/" + rel
			case strings.HasPrefix(rel, "structure_json/"):
				candidateJarPath = "data/minecraft/worldgen/structure/" + strings.TrimPrefix(rel, "structure_json/")
			case strings.HasPrefix(rel, "structure_set/"):
				candidateJarPath = "data/minecraft/worldgen/" + rel
			case strings.HasPrefix(rel, "carver/"):
				candidateJarPath = "data/minecraft/worldgen/configured_carver/" + strings.TrimPrefix(rel, "carver/")
			case strings.HasPrefix(rel, "biome_tag/"):
				candidateJarPath = "data/minecraft/tags/worldgen/biome/" + strings.TrimPrefix(rel, "biome_tag/")
			default:
				t.Errorf("unrecognized file in checked-in internal/worldgen/data: %q", rel)
				return nil
			}

			got, ok := mapWorldgenDataEntry(candidateJarPath)
			if !ok || got != rel {
				t.Errorf("mapWorldgenDataEntry(%q) = (%q, %v), want (%q, true)", candidateJarPath, got, ok, rel)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dataDir, err)
		}
		if total < 200 {
			t.Fatalf("expected >200 files in internal/worldgen/data, got %d", total)
		}
	})
}

func TestErrorHandling(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	validJar := filepath.Join(dir, "valid.jar")
	writeBundlerJar(t, validJar, "META-INF/versions/26.1.2/server-26.1.2.jar", buildZipBytes(t, syntheticVanillaItems(now, now)))

	t.Run("missing server jar", func(t *testing.T) {
		out := filepath.Join(dir, "missing_s.zip")
		_, err := run(options{
			serverJar:     filepath.Join(dir, "nope.jar"),
			structuresOut: out,
			only:          "structures",
		})
		if err == nil {
			t.Fatal("expected error for missing server jar")
		}
		if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
			t.Fatalf("output %s should not exist on error", out)
		}
	})

	t.Run("corrupt outer zip", func(t *testing.T) {
		badJar := filepath.Join(dir, "corrupt.jar")
		if err := os.WriteFile(badJar, []byte("not a zip"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := run(options{
			serverJar:     badJar,
			structuresOut: filepath.Join(dir, "corrupt_s.zip"),
			only:          "structures",
		})
		if err == nil {
			t.Fatal("expected error for corrupt zip")
		}
	})

	t.Run("bundler jar with neither inner jar nor datapack", func(t *testing.T) {
		emptyJar := filepath.Join(dir, "empty.jar")
		writeBundlerJar(t, emptyJar, "META-INF/MANIFEST.MF", []byte("Manifest-Version: 1.0\n"))
		_, err := run(options{
			serverJar:     emptyJar,
			structuresOut: filepath.Join(dir, "empty_s.zip"),
			only:          "structures",
		})
		if err == nil {
			t.Fatal("expected error for jar lacking inner server jar and datapack")
		}
	})

	t.Run("corrupt inner jar", func(t *testing.T) {
		badInner := filepath.Join(dir, "bad_inner.jar")
		writeBundlerJar(t, badInner, "META-INF/versions/26.1.2/server-26.1.2.jar", []byte("corrupt inner"))
		_, err := run(options{
			serverJar:     badInner,
			structuresOut: filepath.Join(dir, "bad_inner_s.zip"),
			only:          "structures",
		})
		if err == nil {
			t.Fatal("expected error for corrupt inner server jar")
		}
	})

	t.Run("empty matching entries per target", func(t *testing.T) {
		minimalJar := filepath.Join(dir, "minimal.jar")
		inner := buildZipBytes(t, []zipItem{
			{name: "data/minecraft/worldgen/biome/plains.json", content: `{}`},
		})
		writeBundlerJar(t, minimalJar, "META-INF/versions/26.1.2/server-26.1.2.jar", inner)

		if _, err := run(options{serverJar: minimalJar, structuresOut: filepath.Join(dir, "no_s.zip"), only: "structures"}); err == nil {
			t.Error("expected error when jar has no structure entries")
		}
		if _, err := run(options{serverJar: minimalJar, recipesOut: filepath.Join(dir, "no_r.zip"), only: "recipes"}); err == nil {
			t.Error("expected error when jar has no recipe entries")
		}
		if _, err := run(options{serverJar: minimalJar, worldgenDataDir: filepath.Join(dir, "no_wg"), only: "worldgen-data"}); err == nil {
			t.Error("expected error when jar has no worldgen-data entries")
		}
	})

	t.Run("bad output paths", func(t *testing.T) {
		existingDir := filepath.Join(dir, "already_a_dir")
		if err := os.MkdirAll(existingDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := run(options{serverJar: validJar, structuresOut: existingDir, only: "structures"}); err == nil {
			t.Error("expected error when -structures points to an existing directory")
		}
		if _, err := os.Stat(existingDir + ".tmp"); !os.IsNotExist(err) {
			t.Error("leftover .tmp file after directory output error")
		}

		existingFile := filepath.Join(dir, "already_a_file")
		if err := os.WriteFile(existingFile, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := run(options{serverJar: validJar, worldgenDataDir: existingFile, only: "worldgen-data"}); err == nil {
			t.Error("expected error when -worldgen-data points to an existing file")
		}
	})

	t.Run("invalid flags and -only combinations", func(t *testing.T) {
		if _, err := run(options{serverJar: "", structuresOut: filepath.Join(dir, "x.zip"), only: "structures"}); err == nil {
			t.Error("expected error for empty -server")
		}
		if _, err := run(options{serverJar: validJar, structuresOut: filepath.Join(dir, "x.zip"), only: "bogus"}); err == nil {
			t.Error("expected error for unknown -only target")
		}
		if _, err := run(options{serverJar: validJar, structuresOut: "", only: "structures"}); err == nil {
			t.Error("expected error when -only requests target with empty output path")
		}
		if _, err := run(options{serverJar: validJar, only: "all"}); err == nil {
			t.Error("expected error when all output paths are empty")
		}
	})

	t.Run("invalid -items inputs", func(t *testing.T) {
		if _, err := run(options{
			serverJar:  validJar,
			recipesOut: filepath.Join(dir, "bad_items_missing.zip"),
			itemsPath:  filepath.Join(dir, "does-not-exist.json"),
			only:       "recipes",
		}); err == nil {
			t.Error("expected error for missing -items file")
		}

		badFiles := map[string]string{
			"corrupt.json":            `{not json`,
			"empty.json":              `{}`,
			"negative.json":           `{"minecraft:air": -1}`,
			"missing_item_reg.json":   `{"minecraft:block": {"entries": {"minecraft:air": {"protocol_id": 0}}}}`,
			"empty_item_entries.json": `{"minecraft:item": {"entries": {}}}`,
		}
		for name, body := range badFiles {
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(dir, "out_"+name+".zip")
			if _, err := run(options{
				serverJar:  validJar,
				recipesOut: out,
				itemsPath:  p,
				only:       "recipes",
			}); err == nil {
				t.Errorf("expected error for invalid -items %s", name)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("output %s should not exist on -items error", out)
			}
		}
	})

	t.Run("duplicate mapped worldgen-data path", func(t *testing.T) {
		dupJar := filepath.Join(dir, "dup.jar")
		inner := buildZipBytes(t, []zipItem{
			{name: "data/minecraft/tags/worldgen/biome/foo.json", content: `{"values":[]}`},
			{name: "data/minecraft/tags/worldgen/biome/has_structure/foo.json", content: `{"values":[]}`},
		})
		writeBundlerJar(t, dupJar, "META-INF/versions/26.1.2/server-26.1.2.jar", inner)
		if _, err := run(options{serverJar: dupJar, worldgenDataDir: filepath.Join(dir, "dup_wg"), only: "worldgen-data"}); err == nil {
			t.Error("expected error for duplicate biome_tag output path")
		}
	})

	t.Run("missing required nested block tag", func(t *testing.T) {
		missingTagJar := filepath.Join(dir, "missing_tag.jar")
		inner := buildZipBytes(t, []zipItem{
			{name: "data/minecraft/worldgen/noise_settings/overworld.json", content: `{}`},
			{name: "data/minecraft/tags/block/overworld_carver_replaceables.json", content: `{"values":["#minecraft:does_not_exist"]}`},
		})
		writeBundlerJar(t, missingTagJar, "META-INF/versions/26.1.2/server-26.1.2.jar", inner)
		if _, err := run(options{serverJar: missingTagJar, worldgenDataDir: filepath.Join(dir, "missing_tag_wg"), only: "worldgen-data"}); err == nil {
			t.Error("expected error when required nested block tag is missing")
		}
	})

	t.Run("path traversal entry rejected", func(t *testing.T) {
		escapeJar := filepath.Join(dir, "escape.jar")
		inner := buildZipBytes(t, []zipItem{
			{name: "data/minecraft/worldgen/noise/../../escape.json", content: `{}`},
		})
		writeBundlerJar(t, escapeJar, "META-INF/versions/26.1.2/server-26.1.2.jar", inner)
		if _, err := run(options{serverJar: escapeJar, worldgenDataDir: filepath.Join(dir, "escape_wg"), only: "worldgen-data"}); err == nil {
			t.Error("expected error for path traversal entry")
		}
	})
}

func TestEmbeddedItemsPreservedAndOverridden(t *testing.T) {
	dir := t.TempDir()
	jarPath := filepath.Join(dir, "jar_with_items.jar")
	inner := buildZipBytes(t, []zipItem{
		{name: "data/minecraft/recipe/stick.json", content: `{}`},
		{name: "data/minecraft/items.json", content: `{"minecraft:stone": 1, "minecraft:air": 0}`},
	})
	if err := os.WriteFile(jarPath, inner, 0o644); err != nil {
		t.Fatal(err)
	}

	out1 := filepath.Join(dir, "r1.zip")
	res1, err := run(options{serverJar: jarPath, recipesOut: out1, only: "recipes"})
	if err != nil {
		t.Fatalf("run without -items: %v", err)
	}
	if res1.recipesCount != 2 || res1.itemsCount != 2 {
		t.Fatalf("unexpected counts: %+v", res1)
	}
	b1, err := os.ReadFile(out1)
	if err != nil {
		t.Fatal(err)
	}
	files1 := assertZipDeterministic(t, b1, []string{"data/minecraft/items.json", "data/minecraft/recipe/stick.json"})
	if string(files1["data/minecraft/items.json"]) != "{\n  \"minecraft:air\": 0,\n  \"minecraft:stone\": 1\n}\n" {
		t.Errorf("unexpected normalized embedded items.json: %q", string(files1["data/minecraft/items.json"]))
	}

	overridePath := filepath.Join(dir, "override_items.json")
	if err := os.WriteFile(overridePath, []byte(`{"minecraft:air": 0, "minecraft:diamond": 99}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out2 := filepath.Join(dir, "r2.zip")
	res2, err := run(options{serverJar: jarPath, recipesOut: out2, itemsPath: overridePath, only: "recipes"})
	if err != nil {
		t.Fatalf("run with -items override: %v", err)
	}
	if res2.recipesCount != 2 || res2.itemsCount != 2 {
		t.Fatalf("unexpected override counts: %+v", res2)
	}
	b2, err := os.ReadFile(out2)
	if err != nil {
		t.Fatal(err)
	}
	files2 := assertZipDeterministic(t, b2, []string{"data/minecraft/items.json", "data/minecraft/recipe/stick.json"})
	if string(files2["data/minecraft/items.json"]) != "{\n  \"minecraft:air\": 0,\n  \"minecraft:diamond\": 99\n}\n" {
		t.Errorf("unexpected overridden items.json: %q", string(files2["data/minecraft/items.json"]))
	}
}

func assertZipDeterministic(t *testing.T, zipBytes []byte, wantNames []string) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("open output zip: %v", err)
	}
	gotNames := make([]string, 0, len(zr.File))
	contents := make(map[string][]byte, len(zr.File))
	wantEpoch := time.Unix(0, 0).UTC()
	for _, f := range zr.File {
		gotNames = append(gotNames, f.Name)
		if !f.Modified.UTC().Equal(wantEpoch) {
			t.Errorf("entry %q Modified = %v, want %v", f.Name, f.Modified.UTC(), wantEpoch)
		}
		if f.ModifiedTime != 0 {
			t.Errorf("entry %q DOS ModifiedTime = %d, want 0", f.Name, f.ModifiedTime)
		}
		raw, err := readZipFile(f)
		if err != nil {
			t.Fatalf("read entry %q: %v", f.Name, err)
		}
		contents[f.Name] = raw
	}
	if !reflect.DeepEqual(gotNames, wantNames) {
		t.Fatalf("zip entries = %v, want %v", gotNames, wantNames)
	}
	return contents
}

func readDirTree(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	out := make(map[string][]byte)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = data
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return out
}

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above working directory")
		}
		dir = parent
	}
}
