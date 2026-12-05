package server

import (
	"archive/zip"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"regionio/internal/world"
)

func writeDatapackFile(t *testing.T, root, relPath, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%s): %v", full, err)
	}
}

func writeDatapackZip(t *testing.T, zipPath string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(zipPath), 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", zipPath, err)
	}
	f, err := os.Create(zipPath)
	if err != nil {
		t.Fatalf("Create(%s): %v", zipPath, err)
	}
	zw := zip.NewWriter(f)
	for rel, content := range files {
		w, err := zw.Create(rel)
		if err != nil {
			t.Fatalf("zip.Create(%s): %v", rel, err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("zip.Write(%s): %v", rel, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip.Close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("file.Close: %v", err)
	}
}

func TestDatapacksDirectoryAndZipDiscoveryParsingAndTags(t *testing.T) {
	worldDir := t.TempDir()
	dpDir := filepath.Join(worldDir, "datapacks")

	// 1. Directory datapack ("file/alpha") with modern 26.1.2 layout + legacy fallback + continuation + macros + cycle tag.
	alphaDir := filepath.Join(dpDir, "alpha")
	writeDatapackFile(t, alphaDir, "pack.mcmeta", `{
		"pack": {
			"pack_format": 94,
			"min_format": 88,
			"max_format": [94, 1],
			"description": {"text": "Alpha ", "extra": [{"text": "Pack"}]}
		}
	}`)
	writeDatapackFile(t, alphaDir, "data/demo/function/init.mcfunction",
		"\xEF\xBB\xBF# startup comment\n\n/scoreboard objectives add dp_ticks dummy\nexecute \\\n  as @a \\\n  run say booted\n$scoreboard players add $(target) dp_ticks $(amount)\n")
	writeDatapackFile(t, alphaDir, "data/demo/function/step.mcfunction", "scoreboard players add counter dp_ticks 1\n")
	writeDatapackFile(t, alphaDir, "data/demo/functions/legacy_only.mcfunction", "say from legacy dir\n")
	writeDatapackFile(t, alphaDir, "data/demo/functions/overlap.mcfunction", "say legacy version\n")
	writeDatapackFile(t, alphaDir, "data/demo/function/overlap.mcfunction", "say canonical version\n")

	// Function tags: load, tick, and mutually recursive cycle_a <-> cycle_b.
	writeDatapackFile(t, alphaDir, "data/minecraft/tags/function/load.json", `{
		"replace": false,
		"values": ["demo:init"]
	}`)
	writeDatapackFile(t, alphaDir, "data/minecraft/tags/function/tick.json", `{
		"values": ["demo:step"]
	}`)
	writeDatapackFile(t, alphaDir, "data/demo/tags/function/cycle_a.json", `{
		"values": ["demo:init", "#demo:cycle_b"]
	}`)
	writeDatapackFile(t, alphaDir, "data/demo/tags/function/cycle_b.json", `{
		"values": [{"id": "demo:step", "required": false}, "#demo:cycle_a"]
	}`)

	// Block, item, entity_type tags (including nested tag ref).
	writeDatapackFile(t, alphaDir, "data/demo/tags/block/precious_base.json", `{
		"values": ["minecraft:diamond_block", "minecraft:emerald_block"]
	}`)
	writeDatapackFile(t, alphaDir, "data/demo/tags/block/precious.json", `{
		"values": ["#demo:precious_base", "minecraft:gold_block"]
	}`)
	writeDatapackFile(t, alphaDir, "data/demo/tags/item/shiny.json", `{
		"values": ["minecraft:diamond", "minecraft:amethyst_shard"]
	}`)
	writeDatapackFile(t, alphaDir, "data/demo/tags/entity_type/bosses.json", `{
		"values": ["minecraft:warden", "minecraft:wither"]
	}`)

	// Custom recipe, loot table, predicate.
	writeDatapackFile(t, alphaDir, "data/demo/recipe/emerald_to_diamond.json", `{
		"type": "minecraft:smelting",
		"category": "misc",
		"group": "gems",
		"ingredient": "minecraft:emerald",
		"result": {"id": "minecraft:diamond", "count": 2},
		"experience": 1.5,
		"cookingtime": 100
	}`)
	writeDatapackFile(t, alphaDir, "data/demo/loot_table/chests/bonus.json", `{
		"type": "minecraft:chest",
		"pools": [{"rolls": 1, "entries": [{"type": "minecraft:item", "name": "minecraft:diamond"}]}]
	}`)
	writeDatapackFile(t, alphaDir, "data/demo/predicate/is_rainy.json", `{
		"condition": "minecraft:weather_check",
		"raining": true
	}`)

	// 2. Zip archive datapack ("file/beta.zip") that loads AFTER alpha (higher priority):
	//    - appends to #minecraft:load (replace: false)
	//    - replaces #demo:replaceable_tag (replace: true)
	//    - overrides demo:override_me
	writeDatapackFile(t, alphaDir, "data/demo/function/override_me.mcfunction", "say from alpha\n")
	writeDatapackFile(t, alphaDir, "data/demo/tags/block/replaceable_tag.json", `{"values": ["minecraft:dirt"]}`)

	writeDatapackZip(t, filepath.Join(dpDir, "beta.zip"), map[string]string{
		"pack.mcmeta": `{"pack": {"pack_format": 94, "description": "Beta Zip Pack"}}`,
		"data/demo/function/override_me.mcfunction":   "say from beta zip\n",
		"data/demo/function/beta_load.mcfunction":     "say beta loaded\n",
		"data/minecraft/tags/function/load.json":      `{"replace": false, "values": ["demo:beta_load"]}`,
		"data/demo/tags/block/replaceable_tag.json":   `{"replace": true, "values": ["minecraft:obsidian"]}`,
		"data/demo/recipe/zip_craft.json":             `{"type": "minecraft:crafting_shapeless", "result": {"id": "minecraft:gold_ingot", "count": 4}}`,
		"data/demo/loot_table/entities/zip_boss.json": `{"type": "minecraft:entity", "pools": []}`,
		"data/demo/predicate/zip_pred.json":           `{"condition": "minecraft:weather_check", "thundering": true}`,
	})

	// 3. Corrupt zip & invalid pack.mcmeta should be reported cleanly as non-fatal errors.
	if err := os.WriteFile(filepath.Join(dpDir, "broken.zip"), []byte("not-a-zip"), 0o644); err != nil {
		t.Fatalf("write broken.zip: %v", err)
	}

	cfg := DefaultConfig()
	cfg.WorldDir = worldDir
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}
	defer srv.Close()

	// Verify auto-load discovered both alpha and beta.zip with vanilla first.
	enabled, available := srv.ListDatapacks()
	wantEnabled := []string{"vanilla", "file/alpha", "file/beta.zip"}
	if !reflect.DeepEqual(enabled, wantEnabled) {
		t.Fatalf("ListDatapacks enabled = %v, want %v", enabled, wantEnabled)
	}
	if len(available) != 0 {
		t.Fatalf("ListDatapacks available = %v, want empty", available)
	}

	// Verify pack.mcmeta metadata parsing.
	metaAlpha, ok := srv.DatapackInfo("file/alpha")
	if !ok || metaAlpha.PackFormat != 94 || metaAlpha.MinFormat != 88 || metaAlpha.MaxFormat != 94 || metaAlpha.Description != "Alpha Pack" || metaAlpha.IsZip {
		t.Fatalf("DatapackInfo(file/alpha) = (%+v, %v)", metaAlpha, ok)
	}
	metaBeta, ok := srv.DatapackInfo("beta.zip")
	if !ok || !metaBeta.IsZip || metaBeta.Description != "Beta Zip Pack" {
		t.Fatalf("DatapackInfo(beta.zip) = (%+v, %v)", metaBeta, ok)
	}

	// Verify .mcfunction parsing (comments, blank lines, \ continuation, $ macro, leading /).
	initLines, ok := srv.DatapackFunctionLines("demo:init")
	wantInit := []string{
		"scoreboard objectives add dp_ticks dummy",
		"execute as @a run say booted",
		"$scoreboard players add $(target) dp_ticks $(amount)",
	}
	if !ok || !reflect.DeepEqual(initLines, wantInit) {
		t.Fatalf("DatapackFunctionLines(demo:init) = (%#v, %v), want %#v", initLines, ok, wantInit)
	}

	// Verify legacy functions/ works and canonical function/ overrides functions/.
	if leg, ok := srv.DatapackFunctionLines("demo:legacy_only"); !ok || !reflect.DeepEqual(leg, []string{"say from legacy dir"}) {
		t.Fatalf("demo:legacy_only = (%v, %v)", leg, ok)
	}
	if ov, ok := srv.DatapackFunctionLines("demo:overlap"); !ok || !reflect.DeepEqual(ov, []string{"say canonical version"}) {
		t.Fatalf("demo:overlap = (%v, %v)", ov, ok)
	}
	// Higher priority beta.zip overrides alpha.
	if ov, ok := srv.DatapackFunctionLines("demo:override_me"); !ok || !reflect.DeepEqual(ov, []string{"say from beta zip"}) {
		t.Fatalf("demo:override_me = (%v, %v), want beta zip override", ov, ok)
	}

	// Verify function tag merging, ordering, and cycle protection.
	loadMembers := srv.DatapackFunctionTagMembers("#minecraft:load")
	if !reflect.DeepEqual(loadMembers, []string{"demo:init", "demo:beta_load"}) {
		t.Fatalf("#minecraft:load = %v, want [demo:init demo:beta_load]", loadMembers)
	}
	cycleMembers := srv.DatapackFunctionTagMembers("demo:cycle_a")
	if !reflect.DeepEqual(cycleMembers, []string{"demo:init", "demo:step"}) {
		t.Fatalf("#demo:cycle_a = %v, want [demo:init demo:step]", cycleMembers)
	}

	// Verify custom block/item/entity_type tags + replace: true override.
	if !srv.IsInDatapackTag("block", "#demo:precious", "minecraft:diamond_block") ||
		!srv.IsInDatapackTag("block", "demo:precious", "gold_block") ||
		srv.IsInDatapackTag("block", "demo:precious", "minecraft:dirt") {
		t.Fatalf("unexpected block tag membership for demo:precious")
	}
	if !srv.IsInDatapackTag("block", "demo:replaceable_tag", "minecraft:obsidian") ||
		srv.IsInDatapackTag("block", "demo:replaceable_tag", "minecraft:dirt") {
		t.Fatalf("expected replace:true in beta.zip to replace dirt with obsidian")
	}
	if !srv.IsInDatapackTag("item", "demo:shiny", "minecraft:amethyst_shard") {
		t.Fatalf("expected minecraft:amethyst_shard in item tag demo:shiny")
	}
	if !srv.IsInDatapackTag("entity_type", "demo:bosses", "warden") {
		t.Fatalf("expected minecraft:warden in entity_type tag demo:bosses")
	}

	// Verify custom recipes, loot tables, predicates.
	rec, ok := srv.DatapackRecipe("demo:emerald_to_diamond")
	if !ok || rec.Type != "minecraft:smelting" || rec.ResultID != "minecraft:diamond" || rec.ResultCount != 2 || rec.CookingTime != 100 || rec.Experience != 1.5 {
		t.Fatalf("DatapackRecipe = (%+v, %v)", rec, ok)
	}
	if recList := srv.ListDatapackRecipes(); !reflect.DeepEqual(recList, []string{"demo:emerald_to_diamond", "demo:zip_craft"}) {
		t.Fatalf("ListDatapackRecipes = %v", recList)
	}
	ltRaw, ok := srv.DatapackLootTable("demo:chests/bonus")
	if !ok || !json.Valid(ltRaw) || !strings.Contains(string(ltRaw), "minecraft:diamond") {
		t.Fatalf("DatapackLootTable = (%q, %v)", string(ltRaw), ok)
	}
	if _, ok := srv.DatapackLootTable("demo:entities/zip_boss"); !ok {
		t.Fatalf("expected zip loot table demo:entities/zip_boss")
	}
	predRaw, ok := srv.DatapackPredicate("demo:is_rainy")
	if !ok || !json.Valid(predRaw) || !strings.Contains(string(predRaw), "weather_check") {
		t.Fatalf("DatapackPredicate = (%q, %v)", string(predRaw), ok)
	}
	if _, ok := srv.DatapackPredicate("demo:zip_pred"); !ok {
		t.Fatalf("expected zip predicate demo:zip_pred")
	}

	// Verify executor callbacks for #minecraft:load and #minecraft:tick.
	var (
		mu       sync.Mutex
		executed []string
	)
	srv.SetDatapackFunctionExecutor(func(fnID string) {
		mu.Lock()
		executed = append(executed, fnID)
		mu.Unlock()
	})
	res := srv.ReloadDatapacks()
	if res.LoadExecuted != 2 || res.Functions < 5 || res.Recipes != 2 || res.LootTables != 2 || res.Predicates != 2 {
		t.Fatalf("unexpected ReloadDatapacks result: %+v", res)
	}
	if len(res.Errors) == 0 {
		t.Fatalf("expected non-fatal error for broken.zip, got none")
	}
	if ticked := srv.TickDatapackFunctions(); ticked != 1 {
		t.Fatalf("TickDatapackFunctions = %d, want 1", ticked)
	}
	mu.Lock()
	gotExec := append([]string(nil), executed...)
	mu.Unlock()
	if !reflect.DeepEqual(gotExec, []string{"demo:init", "demo:beta_load", "demo:step"}) {
		t.Fatalf("executed functions = %v, want [demo:init demo:beta_load demo:step]", gotExec)
	}
}

func TestDatapacksEnableDisablePriorityAndLevelDatPersistence(t *testing.T) {
	worldDir := t.TempDir()
	dpDir := filepath.Join(worldDir, "datapacks")

	writeDatapackFile(t, filepath.Join(dpDir, "pack_a"), "pack.mcmeta", `{"pack":{"pack_format":94,"description":"A"}}`)
	writeDatapackFile(t, filepath.Join(dpDir, "pack_a"), "data/prio/function/who.mcfunction", "say A\n")
	writeDatapackFile(t, filepath.Join(dpDir, "pack_a"), "data/minecraft/tags/function/tick.json", `{"values":["prio:who"]}`)

	writeDatapackZip(t, filepath.Join(dpDir, "pack_b.zip"), map[string]string{
		"pack.mcmeta":                       `{"pack":{"pack_format":94,"description":"B"}}`,
		"data/prio/function/who.mcfunction": "say B\n",
	})

	cfg := DefaultConfig()
	cfg.WorldDir = worldDir
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	// Reject disabling vanilla.
	if ok, msg := srv.DisableDatapack("vanilla"); ok || !strings.Contains(msg, "cannot be disabled") {
		t.Fatalf("DisableDatapack(vanilla) = (%v, %q)", ok, msg)
	}

	// Initially: vanilla, file/pack_a, file/pack_b.zip -> B wins.
	if lines, ok := srv.DatapackFunctionLines("prio:who"); !ok || !reflect.DeepEqual(lines, []string{"say B"}) {
		t.Fatalf("initial prio:who = (%v, %v), want [say B]", lines, ok)
	}

	// Disable pack_b.zip -> A wins, and pack_b.zip moves to available.
	if ok, msg := srv.DisableDatapack("file/pack_b.zip"); !ok {
		t.Fatalf("DisableDatapack(file/pack_b.zip) failed: %s", msg)
	}
	en, av := srv.ListDatapacks()
	if !reflect.DeepEqual(en, []string{"vanilla", "file/pack_a"}) || !reflect.DeepEqual(av, []string{"file/pack_b.zip"}) {
		t.Fatalf("after disable: enabled=%v available=%v", en, av)
	}
	if lines, ok := srv.DatapackFunctionLines("prio:who"); !ok || !reflect.DeepEqual(lines, []string{"say A"}) {
		t.Fatalf("after disable prio:who = (%v, %v), want [say A]", lines, ok)
	}

	// Save level.dat and reload in a fresh Server: pack_b.zip MUST stay disabled!
	if err := srv.SaveLevelDat(); err != nil {
		t.Fatalf("SaveLevelDat: %v", err)
	}
	srv.Close()

	srv2, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache(srv2): %v", err)
	}
	defer srv2.Close()

	en2, av2 := srv2.ListDatapacks()
	if !reflect.DeepEqual(en2, []string{"vanilla", "file/pack_a"}) || !reflect.DeepEqual(av2, []string{"file/pack_b.zip"}) {
		t.Fatalf("after level.dat restart: enabled=%v available=%v", en2, av2)
	}

	// Re-enable pack_b.zip with priority "before file/pack_a" -> pack_a stays higher priority so A still wins!
	if ok, msg := srv2.EnableDatapackWithPriority("file/pack_b.zip", "before", "file/pack_a"); !ok {
		t.Fatalf("EnableDatapackWithPriority(before) failed: %s", msg)
	}
	en3, av3 := srv2.ListDatapacks()
	if !reflect.DeepEqual(en3, []string{"vanilla", "file/pack_b.zip", "file/pack_a"}) || len(av3) != 0 {
		t.Fatalf("after enable before: enabled=%v available=%v", en3, av3)
	}
	if lines, ok := srv2.DatapackFunctionLines("prio:who"); !ok || !reflect.DeepEqual(lines, []string{"say A"}) {
		t.Fatalf("after enable before prio:who = (%v, %v), want [say A]", lines, ok)
	}

	// Disable pack_a -> tick function disappears -> O(1) idle fast-skip returns 0.
	if ok, msg := srv2.DisableDatapack("file/pack_a"); !ok {
		t.Fatalf("DisableDatapack(file/pack_a) failed: %s", msg)
	}
	if ticked := srv2.TickDatapackFunctions(); ticked != 0 {
		t.Fatalf("expected 0 ticked functions after disabling pack_a, got %d", ticked)
	}
}

func TestDatapacksIdleFastSkipAndCleanup(t *testing.T) {
	beforeActive := datapackReg.activeTickServers.Load()

	worldDir := t.TempDir()
	cfg := DefaultConfig()
	cfg.WorldDir = worldDir
	srv, err := NewWithCache(cfg, world.NewCache(-1, world.GenerateFlat))
	if err != nil {
		t.Fatalf("NewWithCache: %v", err)
	}

	// Idle server with no datapacks: O(1) fast skip.
	if ticked := srv.TickDatapackFunctions(); ticked != 0 {
		t.Fatalf("idle TickDatapackFunctions = %d, want 0", ticked)
	}

	// Add a ticking datapack and reload -> activeTickServers increments.
	packDir := filepath.Join(worldDir, "datapacks", "ticker")
	writeDatapackFile(t, packDir, "pack.mcmeta", `{"pack":{"pack_format":94,"description":"Ticker"}}`)
	writeDatapackFile(t, packDir, "data/t/function/tick.mcfunction", "say tick\n")
	writeDatapackFile(t, packDir, "data/minecraft/tags/function/tick.json", `{"values":["t:tick"]}`)
	srv.ReloadDatapacks()

	if got := datapackReg.activeTickServers.Load(); got != beforeActive+1 {
		t.Fatalf("activeTickServers = %d, want %d", got, beforeActive+1)
	}

	// Close server -> cleanupDatapacks decrements activeTickServers and removes map entry.
	srv.Close()
	if got := datapackReg.activeTickServers.Load(); got != beforeActive {
		t.Fatalf("activeTickServers after Close = %d, want %d", got, beforeActive)
	}
}
