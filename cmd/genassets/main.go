// Command genassets extracts RegionIO's embedded vanilla asset archives and
// worldgen data tree from Mojang's server.jar (either the outer bundler jar or
// the unpacked inner server jar) in a deterministic, zero-dependency way.
//
// Targets:
//   - structures:    internal/worldgen/structure_data.zip
//   - recipes:       internal/server/recipe_data.zip (plus optional -items)
//   - worldgen-data: internal/worldgen/data/
package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	defaultServerPath       = "server.jar"
	defaultStructuresOutput = "internal/worldgen/structure_data.zip"
	defaultRecipesOutput    = "internal/server/recipe_data.zip"
	defaultWorldgenDataDir  = "internal/worldgen/data"
)

// structureLootPrefixes lists the vanilla loot_table subtrees embedded in
// structure_data.zip. Non-structural loot tables (blocks, entities, gameplay,
// etc.) are intentionally excluded.
var structureLootPrefixes = []string{
	"data/minecraft/loot_table/archaeology/",
	"data/minecraft/loot_table/chests/",
	"data/minecraft/loot_table/dispensers/",
	"data/minecraft/loot_table/equipment/",
	"data/minecraft/loot_table/pots/",
	"data/minecraft/loot_table/spawners/",
}

// noiseSettingsFiles maps the three dimension noise_settings JSON files from
// vanilla's jar to their filenames at the root of internal/worldgen/data/.
var noiseSettingsFiles = map[string]string{
	"data/minecraft/worldgen/noise_settings/overworld.json": "overworld.json",
	"data/minecraft/worldgen/noise_settings/nether.json":    "nether.json",
	"data/minecraft/worldgen/noise_settings/end.json":       "end.json",
}

// skippedDensityFunctionPrefixes lists vanilla preset density_function trees
// that are not referenced by the standard overworld, nether, or end noise
// settings.
var skippedDensityFunctionPrefixes = []string{
	"data/minecraft/worldgen/density_function/overworld_large_biomes/",
	"data/minecraft/worldgen/density_function/overworld_amplified/",
}

type options struct {
	serverJar       string
	structuresOut   string
	recipesOut      string
	worldgenDataDir string
	itemsPath       string
	only            string
}

type targetSet struct {
	structures   bool
	recipes      bool
	worldgenData bool
	explicit     bool
}

type summary struct {
	structuresCount   int
	recipesCount      int
	itemsCount        int
	worldgenDataCount int
}

type zipEntry struct {
	name string
	data []byte
}

func main() {
	opts := options{}
	flag.StringVar(&opts.serverJar, "server", defaultServerPath, "path to Mojang server.jar (bundler or inner server jar)")
	flag.StringVar(&opts.structuresOut, "structures", defaultStructuresOutput, "output path for structure_data.zip (empty to skip)")
	flag.StringVar(&opts.recipesOut, "recipes", defaultRecipesOutput, "output path for recipe_data.zip (empty to skip)")
	flag.StringVar(&opts.worldgenDataDir, "worldgen-data", defaultWorldgenDataDir, "output directory for worldgen data files (empty to skip)")
	flag.StringVar(&opts.itemsPath, "items", "", "optional path to items.json or generated/reports/registries.json to bundle into recipe_data.zip")
	flag.StringVar(&opts.only, "only", "all", "comma-separated targets to generate: structures, recipes, worldgen-data, or all")
	flag.Parse()

	res, err := run(opts)
	if err != nil {
		fatal(err)
	}
	if res.structuresCount > 0 {
		fmt.Printf("wrote %s (%d entries)\n", opts.structuresOut, res.structuresCount)
	}
	if res.recipesCount > 0 {
		if res.itemsCount > 0 {
			fmt.Printf("wrote %s (%d entries, including %d items)\n", opts.recipesOut, res.recipesCount, res.itemsCount)
		} else {
			fmt.Printf("wrote %s (%d entries)\n", opts.recipesOut, res.recipesCount)
		}
	}
	if res.worldgenDataCount > 0 {
		fmt.Printf("wrote %s (%d files)\n", opts.worldgenDataDir, res.worldgenDataCount)
	}
}

func run(opts options) (summary, error) {
	if strings.TrimSpace(opts.serverJar) == "" {
		return summary{}, errors.New("-server path must not be empty")
	}

	targets, err := parseOnlyTargets(opts.only)
	if err != nil {
		return summary{}, err
	}

	runStructures, err := resolveTarget("structures", "-structures", targets.structures, targets.explicit, opts.structuresOut)
	if err != nil {
		return summary{}, err
	}
	runRecipes, err := resolveTarget("recipes", "-recipes", targets.recipes, targets.explicit, opts.recipesOut)
	if err != nil {
		return summary{}, err
	}
	runWorldgen, err := resolveTarget("worldgen-data", "-worldgen-data", targets.worldgenData, targets.explicit, opts.worldgenDataDir)
	if err != nil {
		return summary{}, err
	}
	if !runStructures && !runRecipes && !runWorldgen {
		return summary{}, errors.New("no output targets enabled")
	}

	inner, closer, err := openServerJar(opts.serverJar)
	if err != nil {
		return summary{}, err
	}
	defer closer.Close()

	var res summary
	if runStructures {
		n, err := extractStructures(inner, opts.structuresOut)
		if err != nil {
			return summary{}, fmt.Errorf("extract structures: %w", err)
		}
		res.structuresCount = n
	}
	if runRecipes {
		n, itemsCount, err := extractRecipes(inner, opts.recipesOut, opts.itemsPath)
		if err != nil {
			return summary{}, fmt.Errorf("extract recipes: %w", err)
		}
		res.recipesCount = n
		res.itemsCount = itemsCount
	}
	if runWorldgen {
		n, err := extractWorldgenData(inner, opts.worldgenDataDir)
		if err != nil {
			return summary{}, fmt.Errorf("extract worldgen-data: %w", err)
		}
		res.worldgenDataCount = n
	}
	return res, nil
}

func resolveTarget(name, flagName string, selected, explicit bool, outPath string) (bool, error) {
	if !selected {
		return false, nil
	}
	if strings.TrimSpace(outPath) == "" {
		if explicit {
			return false, fmt.Errorf("target %q requested via -only but %s is empty", name, flagName)
		}
		return false, nil
	}
	return true, nil
}

func parseOnlyTargets(raw string) (targetSet, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "all") {
		return targetSet{
			structures:   true,
			recipes:      true,
			worldgenData: true,
			explicit:     false,
		}, nil
	}

	var ts targetSet
	ts.explicit = true
	for _, part := range strings.Split(trimmed, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		switch name {
		case "all":
			ts.structures = true
			ts.recipes = true
			ts.worldgenData = true
			ts.explicit = false
		case "structures":
			ts.structures = true
		case "recipes":
			ts.recipes = true
		case "worldgen-data":
			ts.worldgenData = true
		default:
			return targetSet{}, fmt.Errorf("unknown -only target %q (valid: structures, recipes, worldgen-data, all)", name)
		}
	}
	return ts, nil
}

// openServerJar opens either a Mojang bundler server.jar (unwrapping
// META-INF/versions/*/server-*.jar or META-INF/versions/*/*.jar) or a direct
// inner server jar containing data/minecraft/ entries.
func openServerJar(serverJar string) (*zip.Reader, io.Closer, error) {
	outer, err := zip.OpenReader(serverJar)
	if err != nil {
		return nil, nil, err
	}

	var bundled *zip.File
	hasDatapack := false
	for _, f := range outer.File {
		if strings.HasPrefix(f.Name, "META-INF/versions/") && strings.HasSuffix(f.Name, ".jar") {
			if bundled == nil || strings.HasPrefix(path.Base(f.Name), "server-") {
				bundled = f
				if strings.HasPrefix(path.Base(f.Name), "server-") {
					break
				}
			}
		}
		if strings.HasPrefix(f.Name, "data/minecraft/") {
			hasDatapack = true
		}
	}

	if bundled != nil {
		innerBytes, err := readZipFile(bundled)
		_ = outer.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("read inner server jar %s: %w", bundled.Name, err)
		}
		inner, err := zip.NewReader(bytes.NewReader(innerBytes), int64(len(innerBytes)))
		if err != nil {
			return nil, nil, fmt.Errorf("open inner server jar %s: %w", bundled.Name, err)
		}
		return inner, io.NopCloser(nil), nil
	}

	if hasDatapack {
		return &outer.Reader, outer, nil
	}

	_ = outer.Close()
	return nil, nil, fmt.Errorf("%s contains neither a bundled inner server jar (META-INF/versions/*.jar) nor data/minecraft/ entries", serverJar)
}

// selectStructureEntry reports whether jarPath belongs in structure_data.zip
// and returns its destination path inside the archive.
func selectStructureEntry(jarPath string) (string, bool) {
	switch {
	case strings.HasPrefix(jarPath, "data/minecraft/structure/") && strings.HasSuffix(jarPath, ".nbt"):
		return jarPath, true
	case strings.HasPrefix(jarPath, "data/minecraft/worldgen/template_pool/") && strings.HasSuffix(jarPath, ".json"):
		return jarPath, true
	case strings.HasPrefix(jarPath, "data/minecraft/worldgen/processor_list/") && strings.HasSuffix(jarPath, ".json"):
		return jarPath, true
	case strings.HasPrefix(jarPath, "data/minecraft/trial_spawner/") && strings.HasSuffix(jarPath, ".json"):
		return jarPath, true
	case strings.HasSuffix(jarPath, ".json"):
		for _, prefix := range structureLootPrefixes {
			if strings.HasPrefix(jarPath, prefix) {
				return jarPath, true
			}
		}
	}
	return "", false
}

// selectRecipeEntry reports whether jarPath belongs in recipe_data.zip and
// returns its destination path inside the archive.
func selectRecipeEntry(jarPath string) (string, bool) {
	switch {
	case jarPath == "data/minecraft/items.json":
		return jarPath, true
	case strings.HasPrefix(jarPath, "data/minecraft/recipe/") && strings.HasSuffix(jarPath, ".json"):
		return jarPath, true
	case strings.HasPrefix(jarPath, "data/minecraft/tags/item/") && strings.HasSuffix(jarPath, ".json"):
		return jarPath, true
	}
	return "", false
}

// mapWorldgenDataEntry maps a vanilla datapack path inside server.jar to its
// relative path under internal/worldgen/data/.
func mapWorldgenDataEntry(jarPath string) (string, bool) {
	if !strings.HasSuffix(jarPath, ".json") {
		return "", false
	}
	if dst, ok := noiseSettingsFiles[jarPath]; ok {
		return dst, true
	}

	const (
		noisePrefix        = "data/minecraft/worldgen/noise/"
		densityPrefix      = "data/minecraft/worldgen/density_function/"
		structurePrefix    = "data/minecraft/worldgen/structure/"
		structureSetPrefix = "data/minecraft/worldgen/structure_set/"
		carverPrefix       = "data/minecraft/worldgen/configured_carver/"
		biomeTagPrefix     = "data/minecraft/tags/worldgen/biome/"
	)

	switch {
	case strings.HasPrefix(jarPath, noisePrefix):
		return "noise/" + strings.TrimPrefix(jarPath, noisePrefix), true
	case strings.HasPrefix(jarPath, densityPrefix):
		for _, skip := range skippedDensityFunctionPrefixes {
			if strings.HasPrefix(jarPath, skip) {
				return "", false
			}
		}
		return "density_function/" + strings.TrimPrefix(jarPath, densityPrefix), true
	case strings.HasPrefix(jarPath, structurePrefix):
		return "structure_json/" + strings.TrimPrefix(jarPath, structurePrefix), true
	case strings.HasPrefix(jarPath, structureSetPrefix):
		return "structure_set/" + strings.TrimPrefix(jarPath, structureSetPrefix), true
	case strings.HasPrefix(jarPath, carverPrefix):
		return "carver/" + strings.TrimPrefix(jarPath, carverPrefix), true
	case strings.HasPrefix(jarPath, biomeTagPrefix):
		rel := strings.TrimPrefix(jarPath, biomeTagPrefix)
		rel = strings.TrimPrefix(rel, "has_structure/")
		return "biome_tag/" + rel, true
	}
	return "", false
}

func extractStructures(inner *zip.Reader, output string) (int, error) {
	entries := make([]zipEntry, 0, 1600)
	seen := make(map[string]struct{}, 1600)
	for _, f := range inner.File {
		if f.FileInfo().IsDir() {
			continue
		}
		dst, ok := selectStructureEntry(f.Name)
		if !ok {
			continue
		}
		if err := validateRelativePath(dst); err != nil {
			return 0, fmt.Errorf("unsafe structure path %q: %w", dst, err)
		}
		if _, dup := seen[dst]; dup {
			return 0, fmt.Errorf("duplicate structure entry %q", dst)
		}
		data, err := readZipFile(f)
		if err != nil {
			return 0, fmt.Errorf("read %s: %w", f.Name, err)
		}
		seen[dst] = struct{}{}
		entries = append(entries, zipEntry{name: dst, data: data})
	}
	if len(entries) == 0 {
		return 0, errors.New("no structure assets found in server jar")
	}
	if err := writeDeterministicZip(output, entries); err != nil {
		return 0, err
	}
	return len(entries), nil
}

func extractRecipes(inner *zip.Reader, output, itemsPath string) (int, int, error) {
	entries := make([]zipEntry, 0, 1800)
	seen := make(map[string]struct{}, 1800)

	var overrideItems []byte
	var itemsCount int
	if strings.TrimSpace(itemsPath) != "" {
		raw, err := os.ReadFile(itemsPath)
		if err != nil {
			return 0, 0, fmt.Errorf("read -items %s: %w", itemsPath, err)
		}
		items, err := parseItemsSource(raw)
		if err != nil {
			return 0, 0, fmt.Errorf("parse -items %s: %w", itemsPath, err)
		}
		formatted, err := formatItemsJSON(items)
		if err != nil {
			return 0, 0, fmt.Errorf("format items.json: %w", err)
		}
		overrideItems = formatted
		itemsCount = len(items)
	}

	recipeOrTagCount := 0
	for _, f := range inner.File {
		if f.FileInfo().IsDir() {
			continue
		}
		dst, ok := selectRecipeEntry(f.Name)
		if !ok {
			continue
		}
		if err := validateRelativePath(dst); err != nil {
			return 0, 0, fmt.Errorf("unsafe recipe path %q: %w", dst, err)
		}
		if dst == "data/minecraft/items.json" && len(overrideItems) > 0 {
			continue
		}
		if _, dup := seen[dst]; dup {
			return 0, 0, fmt.Errorf("duplicate recipe entry %q", dst)
		}
		data, err := readZipFile(f)
		if err != nil {
			return 0, 0, fmt.Errorf("read %s: %w", f.Name, err)
		}
		if dst == "data/minecraft/items.json" {
			items, err := parseItemsSource(data)
			if err != nil {
				return 0, 0, fmt.Errorf("parse embedded %s: %w", f.Name, err)
			}
			data, err = formatItemsJSON(items)
			if err != nil {
				return 0, 0, fmt.Errorf("format embedded items.json: %w", err)
			}
			itemsCount = len(items)
		} else {
			recipeOrTagCount++
		}
		seen[dst] = struct{}{}
		entries = append(entries, zipEntry{name: dst, data: data})
	}

	if recipeOrTagCount == 0 {
		return 0, 0, errors.New("no recipe or item tag assets found in server jar")
	}
	if len(overrideItems) > 0 {
		const dst = "data/minecraft/items.json"
		seen[dst] = struct{}{}
		entries = append(entries, zipEntry{name: dst, data: overrideItems})
	}

	if err := writeDeterministicZip(output, entries); err != nil {
		return 0, 0, err
	}
	return len(entries), itemsCount, nil
}

// parseItemsSource parses either a flat items.json map ({"minecraft:air": 0})
// or a Mojang generated/reports/registries.json file containing a
// "minecraft:item" section with protocol_id entries.
func parseItemsSource(raw []byte) (map[string]int32, error) {
	var flat map[string]int32
	if err := json.Unmarshal(raw, &flat); err == nil {
		if len(flat) == 0 {
			return nil, errors.New("items.json contains no item entries")
		}
		for name, id := range flat {
			if name == "" {
				return nil, errors.New("items.json contains empty item name")
			}
			if id < 0 {
				return nil, fmt.Errorf("item %q has negative protocol ID %d", name, id)
			}
		}
		return flat, nil
	}

	var registries map[string]json.RawMessage
	if err := json.Unmarshal(raw, &registries); err != nil {
		return nil, fmt.Errorf("not valid items.json or registries.json: %w", err)
	}
	itemRaw, ok := registries["minecraft:item"]
	if !ok {
		return nil, errors.New("registries.json missing \"minecraft:item\" registry")
	}
	var section struct {
		Entries map[string]struct {
			ProtocolID *int32 `json:"protocol_id"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(itemRaw, &section); err != nil {
		return nil, fmt.Errorf("decode minecraft:item registry: %w", err)
	}
	if len(section.Entries) == 0 {
		return nil, errors.New("minecraft:item registry contains no entries")
	}
	out := make(map[string]int32, len(section.Entries))
	for name, entry := range section.Entries {
		if name == "" {
			return nil, errors.New("minecraft:item registry contains empty item name")
		}
		if entry.ProtocolID == nil || *entry.ProtocolID < 0 {
			return nil, fmt.Errorf("item %q missing or negative protocol_id", name)
		}
		out[name] = *entry.ProtocolID
	}
	return out, nil
}

// formatItemsJSON serializes an item-to-protocol-ID map deterministically,
// ordered by protocol ID ascending (tie-broken by item name), matching the
// existing data/minecraft/items.json schema inside recipe_data.zip.
func formatItemsJSON(items map[string]int32) ([]byte, error) {
	type pair struct {
		name string
		id   int32
	}
	list := make([]pair, 0, len(items))
	for name, id := range items {
		list = append(list, pair{name: name, id: id})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].id != list[j].id {
			return list[i].id < list[j].id
		}
		return list[i].name < list[j].name
	})

	var buf bytes.Buffer
	buf.WriteString("{\n")
	for i, item := range list {
		keyBytes, err := json.Marshal(item.name)
		if err != nil {
			return nil, err
		}
		buf.WriteString("  ")
		buf.Write(keyBytes)
		fmt.Fprintf(&buf, ": %d", item.id)
		if i+1 < len(list) {
			buf.WriteByte(',')
		}
		buf.WriteByte('\n')
	}
	buf.WriteString("}\n")
	return buf.Bytes(), nil
}

type rawTagEntry struct {
	id       string
	required bool
}

func extractWorldgenData(inner *zip.Reader, outDir string) (int, error) {
	if info, err := os.Stat(outDir); err == nil && !info.IsDir() {
		return 0, fmt.Errorf("output path %s exists and is not a directory", outDir)
	}

	files := make(map[string][]byte, 256)
	rawBlockTags := make(map[string][]byte, 256)
	const blockTagPrefix = "data/minecraft/tags/block/"

	for _, f := range inner.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if strings.HasPrefix(f.Name, blockTagPrefix) && strings.HasSuffix(f.Name, ".json") {
			data, err := readZipFile(f)
			if err != nil {
				return 0, fmt.Errorf("read %s: %w", f.Name, err)
			}
			tagName := "minecraft:" + strings.TrimSuffix(strings.TrimPrefix(f.Name, blockTagPrefix), ".json")
			rawBlockTags[tagName] = data
			continue
		}

		dst, ok := mapWorldgenDataEntry(f.Name)
		if !ok {
			continue
		}
		if err := validateRelativePath(dst); err != nil {
			return 0, fmt.Errorf("unsafe output path %q from %q: %w", dst, f.Name, err)
		}
		if _, dup := files[dst]; dup {
			return 0, fmt.Errorf("duplicate worldgen-data output path %q", dst)
		}
		data, err := readZipFile(f)
		if err != nil {
			return 0, fmt.Errorf("read %s: %w", f.Name, err)
		}
		files[dst] = data
	}

	// Synthesize transitively flattened carver replaceables when present in
	// the jar's block tags (matching internal/worldgen/carver.go).
	carverReplaceables := []struct {
		tagName string
		dst     string
		comment string
	}{
		{
			tagName: "minecraft:overworld_carver_replaceables",
			dst:     "carver/replaceable.json",
			comment: "Flattened #minecraft:overworld_carver_replaceables generated by cmd/genassets.",
		},
		{
			tagName: "minecraft:nether_carver_replaceables",
			dst:     "carver/nether_replaceable.json",
			comment: "Flattened #minecraft:nether_carver_replaceables generated by cmd/genassets.",
		},
	}
	parsedBlockTags := make(map[string][]rawTagEntry, 16)
	for _, spec := range carverReplaceables {
		if _, ok := rawBlockTags[spec.tagName]; !ok {
			continue
		}
		flat, err := flattenBlockTag(spec.tagName, rawBlockTags, parsedBlockTags)
		if err != nil {
			return 0, fmt.Errorf("flatten %s: %w", spec.tagName, err)
		}
		doc := struct {
			Comment string   `json:"_comment"`
			Values  []string `json:"values"`
		}{
			Comment: spec.comment,
			Values:  flat,
		}
		encoded, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return 0, fmt.Errorf("encode %s: %w", spec.dst, err)
		}
		encoded = append(encoded, '\n')
		files[spec.dst] = encoded
	}

	if len(files) == 0 {
		return 0, errors.New("no worldgen-data assets found in server jar")
	}

	paths := make([]string, 0, len(files))
	for rel := range files {
		paths = append(paths, rel)
	}
	sort.Strings(paths)

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return 0, err
	}
	for _, rel := range paths {
		fullPath := filepath.Join(outDir, filepath.FromSlash(rel))
		if err := writeFileAtomic(fullPath, files[rel]); err != nil {
			return 0, err
		}
	}
	return len(paths), nil
}

func parseTagFile(raw []byte) ([]rawTagEntry, error) {
	var doc struct {
		Values []json.RawMessage `json:"values"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	entries := make([]rawTagEntry, 0, len(doc.Values))
	for _, elem := range doc.Values {
		var s string
		if err := json.Unmarshal(elem, &s); err == nil {
			entries = append(entries, rawTagEntry{id: s, required: true})
			continue
		}
		var obj struct {
			ID       string `json:"id"`
			Required *bool  `json:"required"`
		}
		if err := json.Unmarshal(elem, &obj); err != nil {
			return nil, fmt.Errorf("invalid tag value %s: %w", string(elem), err)
		}
		req := true
		if obj.Required != nil {
			req = *obj.Required
		}
		entries = append(entries, rawTagEntry{id: obj.ID, required: req})
	}
	return entries, nil
}

func flattenBlockTag(root string, rawAll map[string][]byte, parsed map[string][]rawTagEntry) ([]string, error) {
	seenBlocks := make(map[string]struct{}, 64)
	visiting := make(map[string]bool)

	getTag := func(tag string) ([]rawTagEntry, bool, error) {
		if entries, ok := parsed[tag]; ok {
			return entries, true, nil
		}
		raw, ok := rawAll[tag]
		if !ok {
			return nil, false, nil
		}
		entries, err := parseTagFile(raw)
		if err != nil {
			return nil, true, fmt.Errorf("parse block tag %q: %w", tag, err)
		}
		parsed[tag] = entries
		return entries, true, nil
	}

	var visit func(tag string) error
	visit = func(tag string) error {
		tag = canonicalResource(tag)
		if visiting[tag] {
			return nil
		}
		entries, ok, err := getTag(tag)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("missing referenced block tag %q", tag)
		}
		visiting[tag] = true
		defer delete(visiting, tag)

		for _, entry := range entries {
			if strings.HasPrefix(entry.id, "#") {
				ref := canonicalResource(entry.id[1:])
				if _, exists := rawAll[ref]; !exists {
					if !entry.required {
						continue
					}
					return fmt.Errorf("tag %q references missing block tag %q", tag, ref)
				}
				if err := visit(ref); err != nil {
					return err
				}
				continue
			}
			seenBlocks[canonicalResource(entry.id)] = struct{}{}
		}
		return nil
	}

	if err := visit(root); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(seenBlocks))
	for blk := range seenBlocks {
		out = append(out, blk)
	}
	sort.Strings(out)
	return out, nil
}

func canonicalResource(name string) string {
	if strings.Contains(name, ":") {
		return name
	}
	return "minecraft:" + name
}

func validateRelativePath(rel string) error {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
		return fmt.Errorf("invalid relative path %q", rel)
	}
	cleaned := path.Clean(rel)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return fmt.Errorf("path escapes root: %q", rel)
	}
	return nil
}

// writeDeterministicZip writes entries sorted lexicographically with zero UTC
// timestamps and Deflate compression, using an atomic .tmp rename with cleanup
// on error.
func writeDeterministicZip(output string, entries []zipEntry) error {
	if info, err := os.Stat(output); err == nil && info.IsDir() {
		return fmt.Errorf("output path %s is a directory", output)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].name < entries[j].name })

	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		return err
	}
	tmp := output + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		_ = f.Close()
		if !ok {
			_ = os.Remove(tmp)
		}
	}()

	zw := zip.NewWriter(f)
	epoch := time.Unix(0, 0).UTC()
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		header.SetModTime(epoch)
		w, err := zw.CreateHeader(header)
		if err != nil {
			return err
		}
		if _, err := w.Write(entry.data); err != nil {
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, output); err != nil {
		return err
	}
	ok = true
	return nil
}

func writeFileAtomic(dst string, data []byte) error {
	if info, err := os.Stat(dst); err == nil && info.IsDir() {
		return fmt.Errorf("output file %s is a directory", dst)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		_ = f.Close()
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	ok = true
	return nil
}

func readZipFile(file *zip.File) ([]byte, error) {
	r, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "genassets:", err)
	os.Exit(1)
}
