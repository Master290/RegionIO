package main

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"regionio/internal/world"
)

func buildZipEntries(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", name, err)
		}
		if _, err := io.WriteString(w, content); err != nil {
			t.Fatalf("write zip entry %q: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func writeBundlerServerJar(t *testing.T, path string, innerFiles map[string]string) {
	t.Helper()
	inner := buildZipEntries(t, innerFiles)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("META-INF/versions/26.1.2/server-26.1.2.jar")
	if err != nil {
		t.Fatalf("create nested server jar: %v", err)
	}
	if _, err := w.Write(inner); err != nil {
		t.Fatalf("write nested server jar: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close bundler jar: %v", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write bundler jar %s: %v", path, err)
	}
}

func writeDirectServerJar(t *testing.T, path string, files map[string]string) {
	t.Helper()
	if err := os.WriteFile(path, buildZipEntries(t, files), 0o644); err != nil {
		t.Fatalf("write direct jar %s: %v", path, err)
	}
}

func TestParseChunks(t *testing.T) {
	t.Run("valid with whitespace and deduplication", func(t *testing.T) {
		got, err := parseChunks("0,0; 1,0 ; 0, 1; -1,-1; 1,0")
		if err != nil {
			t.Fatalf("parseChunks: %v", err)
		}
		want := []chunkPos{{0, 0}, {1, 0}, {0, 1}, {-1, -1}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("parseChunks = %v, want %v", got, want)
		}
	})

	t.Run("invalid inputs", func(t *testing.T) {
		for _, raw := range []string{
			"",
			"0",
			"0,0,0",
			"0,0;",
			"abc,0",
			"0,xyz",
			"999999999999,0",
		} {
			if got, err := parseChunks(raw); err == nil {
				t.Errorf("parseChunks(%q) = %v, want error", raw, got)
			}
		}
	})
}

func TestInstallFeaturelessAndNoFeaturesDatapacks(t *testing.T) {
	innerFiles := map[string]string{
		"data/minecraft/worldgen/biome/plains.json": `{
			"carvers": ["minecraft:cave"],
			"features": [["minecraft:ore_dirt"], ["minecraft:trees_plains"]],
			"temperature": 0.8
		}`,
		"data/minecraft/worldgen/biome/ocean.json": `{
			"carvers": ["minecraft:canyon"],
			"features": [["minecraft:kelp_cold"]],
			"temperature": 0.5
		}`,
		"data/minecraft/worldgen/structure_set/villages.json": `{
			"placement": {"type": "minecraft:random_spread", "spacing": 34},
			"structures": [{"structure": "minecraft:village_plains", "weight": 1}]
		}`,
	}

	for _, layout := range []string{"bundler", "direct"} {
		t.Run(layout+"_featureless", func(t *testing.T) {
			dir := t.TempDir()
			jar := filepath.Join(dir, "server.jar")
			if layout == "bundler" {
				writeBundlerServerJar(t, jar, innerFiles)
			} else {
				writeDirectServerJar(t, jar, innerFiles)
			}
			packsDir := filepath.Join(dir, "datapacks")
			if err := installFeaturelessDatapack(jar, packsDir); err != nil {
				t.Fatalf("installFeaturelessDatapack: %v", err)
			}

			root := filepath.Join(packsDir, "regionio_featureless")
			if _, err := os.Stat(filepath.Join(root, "pack.mcmeta")); err != nil {
				t.Fatalf("missing pack.mcmeta: %v", err)
			}

			// Every biome must have features=[] while preserving carvers & other fields.
			for _, biome := range []string{"plains.json", "ocean.json"} {
				raw, err := os.ReadFile(filepath.Join(root, "data", "minecraft", "worldgen", "biome", biome))
				if err != nil {
					t.Fatalf("read biome %s: %v", biome, err)
				}
				var doc map[string]any
				if err := json.Unmarshal(raw, &doc); err != nil {
					t.Fatalf("unmarshal biome %s: %v", biome, err)
				}
				feats, ok := doc["features"].([]any)
				if !ok || len(feats) != 0 {
					t.Errorf("biome %s features = %#v, want empty slice", biome, doc["features"])
				}
				carvers, ok := doc["carvers"].([]any)
				if !ok || len(carvers) == 0 {
					t.Errorf("biome %s carvers = %#v, want preserved non-empty slice", biome, doc["carvers"])
				}
			}

			// Every structure set must have structures=[] while preserving placement.
			raw, err := os.ReadFile(filepath.Join(root, "data", "minecraft", "worldgen", "structure_set", "villages.json"))
			if err != nil {
				t.Fatalf("read structure_set: %v", err)
			}
			var setDoc map[string]any
			if err := json.Unmarshal(raw, &setDoc); err != nil {
				t.Fatalf("unmarshal structure_set: %v", err)
			}
			structs, ok := setDoc["structures"].([]any)
			if !ok || len(structs) != 0 {
				t.Errorf("structure_set structures = %#v, want empty slice", setDoc["structures"])
			}
			if _, ok := setDoc["placement"].(map[string]any); !ok {
				t.Errorf("structure_set placement missing: %#v", setDoc)
			}
		})

		t.Run(layout+"_no_features", func(t *testing.T) {
			dir := t.TempDir()
			jar := filepath.Join(dir, "server.jar")
			if layout == "bundler" {
				writeBundlerServerJar(t, jar, innerFiles)
			} else {
				writeDirectServerJar(t, jar, innerFiles)
			}
			packsDir := filepath.Join(dir, "datapacks")
			if err := installNoFeaturesDatapack(jar, packsDir); err != nil {
				t.Fatalf("installNoFeaturesDatapack: %v", err)
			}

			root := filepath.Join(packsDir, "regionio_featureless")
			// Biomes stripped.
			raw, err := os.ReadFile(filepath.Join(root, "data", "minecraft", "worldgen", "biome", "plains.json"))
			if err != nil {
				t.Fatalf("read biome: %v", err)
			}
			var doc map[string]any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatalf("unmarshal biome: %v", err)
			}
			if feats, ok := doc["features"].([]any); !ok || len(feats) != 0 {
				t.Errorf("biome features = %#v, want empty slice", doc["features"])
			}
			// Structure sets must NOT be overridden.
			setPath := filepath.Join(root, "data", "minecraft", "worldgen", "structure_set", "villages.json")
			if _, err := os.Stat(setPath); !os.IsNotExist(err) {
				t.Errorf("structure_set override %s should not exist for -no-features", setPath)
			}
		})
	}

	t.Run("no biomes in jar returns error", func(t *testing.T) {
		dir := t.TempDir()
		jar := filepath.Join(dir, "empty.jar")
		writeDirectServerJar(t, jar, map[string]string{"version.json": `{}`})
		if err := installFeaturelessDatapack(jar, filepath.Join(dir, "packs")); err == nil {
			t.Fatal("expected error for jar without biomes, got nil")
		}
	})
}

func TestInstallDisablePlacedDatapack(t *testing.T) {
	innerFiles := map[string]string{
		"data/minecraft/worldgen/placed_feature/lush_caves_clay.json": `{
			"feature": "minecraft:lush_caves_clay",
			"placement": [
				{"type": "minecraft:count", "count": 62},
				{"type": "minecraft:in_square"}
			]
		}`,
		"data/minecraft/worldgen/placed_feature/no_placement.json": `{
			"feature": "minecraft:noop"
		}`,
	}

	for _, tc := range []struct {
		name       string
		layout     string
		placedFlag string
		wantFile   string
		wantLen    int
	}{
		{"bundler_prefixed", "bundler", "minecraft:lush_caves_clay", "lush_caves_clay.json", 3},
		{"direct_unprefixed", "direct", "lush_caves_clay", "lush_caves_clay.json", 3},
		{"missing_placement_array", "bundler", "no_placement", "no_placement.json", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			jar := filepath.Join(dir, "server.jar")
			if tc.layout == "bundler" {
				writeBundlerServerJar(t, jar, innerFiles)
			} else {
				writeDirectServerJar(t, jar, innerFiles)
			}
			packsDir := filepath.Join(dir, "datapacks")
			if err := installDisablePlacedDatapack(jar, packsDir, tc.placedFlag); err != nil {
				t.Fatalf("installDisablePlacedDatapack: %v", err)
			}

			root := filepath.Join(packsDir, "regionio_disable_placed")
			mcmeta, err := os.ReadFile(filepath.Join(root, "pack.mcmeta"))
			if err != nil {
				t.Fatalf("read pack.mcmeta: %v", err)
			}
			if !strings.Contains(string(mcmeta), strings.TrimPrefix(tc.placedFlag, "minecraft:")) {
				t.Errorf("pack.mcmeta = %s, expected feature name", string(mcmeta))
			}

			raw, err := os.ReadFile(filepath.Join(root, "data", "minecraft", "worldgen", "placed_feature", tc.wantFile))
			if err != nil {
				t.Fatalf("read overridden placed_feature: %v", err)
			}
			var doc map[string]any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatalf("unmarshal placed_feature: %v", err)
			}
			placement, ok := doc["placement"].([]any)
			if !ok || len(placement) != tc.wantLen {
				t.Fatalf("placement = %#v, want len %d", doc["placement"], tc.wantLen)
			}
			first, ok := placement[0].(map[string]any)
			if !ok || first["type"] != "minecraft:count" || first["count"] != float64(0) {
				t.Fatalf("placement[0] = %#v, want {type:minecraft:count count:0}", placement[0])
			}
		})
	}

	t.Run("missing placed feature errors", func(t *testing.T) {
		dir := t.TempDir()
		jar := filepath.Join(dir, "server.jar")
		writeBundlerServerJar(t, jar, innerFiles)
		if err := installDisablePlacedDatapack(jar, filepath.Join(dir, "packs"), "minecraft:does_not_exist"); err == nil {
			t.Fatal("expected error for missing placed feature, got nil")
		}
	})
}

func TestPrepareServerAndWaitFor(t *testing.T) {
	dir := t.TempDir()
	if err := prepareServer(dir, 987654321, 25599); err != nil {
		t.Fatalf("prepareServer: %v", err)
	}
	eula, err := os.ReadFile(filepath.Join(dir, "eula.txt"))
	if err != nil || string(eula) != "eula=true\n" {
		t.Fatalf("eula.txt = %q, err=%v", string(eula), err)
	}
	props, err := os.ReadFile(filepath.Join(dir, "server.properties"))
	if err != nil {
		t.Fatalf("read server.properties: %v", err)
	}
	for _, want := range []string{"level-seed=987654321", "server-port=25599", "online-mode=false"} {
		if !strings.Contains(string(props), want) {
			t.Errorf("server.properties missing %q:\n%s", want, string(props))
		}
	}

	t.Run("waitFor matches line", func(t *testing.T) {
		ch := make(chan string, 2)
		ch <- "Starting server"
		ch <- "Done (1.234s)! For help, type \"help\""
		if err := waitFor(ch, "Done (", time.Second); err != nil {
			t.Fatalf("waitFor: %v", err)
		}
	})

	t.Run("waitFor closed channel", func(t *testing.T) {
		ch := make(chan string)
		close(ch)
		if err := waitFor(ch, "Done (", time.Second); err == nil {
			t.Fatal("expected error when channel closes before match")
		}
	})

	t.Run("waitFor timeout", func(t *testing.T) {
		ch := make(chan string)
		if err := waitFor(ch, "Done (", 15*time.Millisecond); err == nil {
			t.Fatal("expected timeout error")
		}
	})
}

func makeTestChunk(cx, cz int32) *world.Chunk {
	c := world.NewChunk(cx, cz, world.BiomePlains)
	for x := 0; x < 16; x++ {
		for z := 0; z < 16; z++ {
			c.SetBlock(x, world.MinY, z, world.StateBedrock)
			c.SetBlock(x, 0, z, world.StateStone)
			c.SetBlock(x, 62, z, world.StateDirt)
			c.SetBlock(x, 63, z, world.StateGrass)
		}
	}
	// Distinct marker blocks and biomes so chunk coordinates and ordering are verified.
	c.SetBlock(3, 64, 5, world.StateOakLog)
	c.SetBlock(3, 65, 5, world.StateOakLeaf)
	if cx < 0 {
		c.SetBlock(1, 64, 1, world.StateSand)
		c.SetBiome(4, 64, 4, 1)
		c.SetBiome(8, 64, 8, 2)
	}
	return c
}

func TestWriteFixtureAndBaseFixtureRoundTrip(t *testing.T) {
	dir := t.TempDir()
	worldDir := filepath.Join(dir, "world")
	store, err := world.NewStore(worldDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	positions := []chunkPos{{0, 0}, {-1, 2}}
	saved := make(map[chunkPos]*world.Chunk, len(positions))
	wantHeightmaps := make(map[chunkPos][3][256]int16, len(positions))
	for _, pos := range positions {
		ch := makeTestChunk(pos.x, pos.z)
		if err := store.SaveChunk(ch); err != nil {
			t.Fatalf("SaveChunk(%d,%d): %v", pos.x, pos.z, err)
		}
		saved[pos] = ch
		hm, err := store.LoadVanillaHeightmaps(pos.x, pos.z)
		if err != nil {
			t.Fatalf("LoadVanillaHeightmaps(%d,%d): %v", pos.x, pos.z, err)
		}
		wantHeightmaps[pos] = hm
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close store: %v", err)
	}

	const seed int64 = 12345

	t.Run("RIOPAR02 full fixture", func(t *testing.T) {
		outPath := filepath.Join(dir, "fixtures", "full.bin")
		if err := writeFixture(worldDir, outPath, seed, positions); err != nil {
			t.Fatalf("writeFixture: %v", err)
		}
		f, err := os.Open(outPath)
		if err != nil {
			t.Fatalf("open fixture: %v", err)
		}
		defer f.Close()

		var header [24]byte
		if _, err := io.ReadFull(f, header[:]); err != nil {
			t.Fatalf("read header: %v", err)
		}
		if got := string(header[:8]); got != fixtureMagic {
			t.Fatalf("magic = %q, want %q", got, fixtureMagic)
		}
		if got := int64(binary.BigEndian.Uint64(header[8:16])); got != seed {
			t.Fatalf("seed = %d, want %d", got, seed)
		}
		if got := int(binary.BigEndian.Uint32(header[16:20])); got != len(positions) {
			t.Fatalf("chunk count = %d, want %d", got, len(positions))
		}
		if got := binary.BigEndian.Uint32(header[20:24]); got != 4790 {
			t.Fatalf("data version = %d, want 4790", got)
		}

		for _, pos := range positions {
			var coords [8]byte
			if _, err := io.ReadFull(f, coords[:]); err != nil {
				t.Fatalf("read coords: %v", err)
			}
			cx := int32(binary.BigEndian.Uint32(coords[:4]))
			cz := int32(binary.BigEndian.Uint32(coords[4:]))
			if cx != pos.x || cz != pos.z {
				t.Fatalf("coords = (%d,%d), want (%d,%d)", cx, cz, pos.x, pos.z)
			}

			wantChunk := saved[pos]
			var val [2]byte
			for y := world.MinY; y < world.MinY+world.WorldHeight; y++ {
				for z := 0; z < 16; z++ {
					for x := 0; x < 16; x++ {
						if _, err := io.ReadFull(f, val[:]); err != nil {
							t.Fatalf("read block (%d,%d,%d): %v", x, y, z, err)
						}
						got := binary.BigEndian.Uint16(val[:])
						want := wantChunk.GetBlock(x, y, z)
						if got != want {
							t.Fatalf("chunk (%d,%d) block (%d,%d,%d) = %d, want %d", cx, cz, x, y, z, got, want)
						}
					}
				}
			}
			for y := world.MinY; y < world.MinY+world.WorldHeight; y += 4 {
				for z := 0; z < 16; z += 4 {
					for x := 0; x < 16; x += 4 {
						if _, err := io.ReadFull(f, val[:]); err != nil {
							t.Fatalf("read biome (%d,%d,%d): %v", x, y, z, err)
						}
						got := binary.BigEndian.Uint16(val[:])
						want := wantChunk.GetBiome(x, y, z)
						if got != want {
							t.Fatalf("chunk (%d,%d) biome (%d,%d,%d) = %d, want %d", cx, cz, x, y, z, got, want)
						}
					}
				}
			}
			wantHM := wantHeightmaps[pos]
			for kind := 0; kind < 3; kind++ {
				for i := 0; i < 256; i++ {
					if _, err := io.ReadFull(f, val[:]); err != nil {
						t.Fatalf("read heightmap[%d][%d]: %v", kind, i, err)
					}
					got := int16(binary.BigEndian.Uint16(val[:]))
					if got != wantHM[kind][i] {
						t.Fatalf("chunk (%d,%d) heightmap[%d][%d] = %d, want %d", cx, cz, kind, i, got, wantHM[kind][i])
					}
				}
			}
		}

		// Verify exact EOF (no trailing garbage).
		var extra [1]byte
		if n, err := f.Read(extra[:]); n != 0 || err != io.EOF {
			t.Fatalf("expected EOF after fixture payload, got n=%d err=%v", n, err)
		}
	})

	t.Run("RIOBASE1 blocks-only fixture", func(t *testing.T) {
		outPath := filepath.Join(dir, "fixtures", "base.bin")
		if err := writeBaseFixture(worldDir, outPath, seed, positions); err != nil {
			t.Fatalf("writeBaseFixture: %v", err)
		}
		f, err := os.Open(outPath)
		if err != nil {
			t.Fatalf("open base fixture: %v", err)
		}
		defer f.Close()

		var header [16]byte
		if _, err := io.ReadFull(f, header[:]); err != nil {
			t.Fatalf("read base header: %v", err)
		}
		if got := string(header[:8]); got != baseFixtureMagic {
			t.Fatalf("magic = %q, want %q", got, baseFixtureMagic)
		}
		if got := int64(binary.BigEndian.Uint64(header[8:16])); got != seed {
			t.Fatalf("seed = %d, want %d", got, seed)
		}

		for _, pos := range positions {
			var coords [8]byte
			if _, err := io.ReadFull(f, coords[:]); err != nil {
				t.Fatalf("read coords: %v", err)
			}
			cx := int32(binary.BigEndian.Uint32(coords[:4]))
			cz := int32(binary.BigEndian.Uint32(coords[4:]))
			if cx != pos.x || cz != pos.z {
				t.Fatalf("coords = (%d,%d), want (%d,%d)", cx, cz, pos.x, pos.z)
			}
			wantChunk := saved[pos]
			var val [2]byte
			for y := world.MinY; y < world.MinY+world.WorldHeight; y++ {
				for z := 0; z < 16; z++ {
					for x := 0; x < 16; x++ {
						if _, err := io.ReadFull(f, val[:]); err != nil {
							t.Fatalf("read block: %v", err)
						}
						got := binary.BigEndian.Uint16(val[:])
						want := wantChunk.GetBlock(x, y, z)
						if got != want {
							t.Fatalf("chunk (%d,%d) block (%d,%d,%d) = %d, want %d", cx, cz, x, y, z, got, want)
						}
					}
				}
			}
		}

		var extra [1]byte
		if n, err := f.Read(extra[:]); n != 0 || err != io.EOF {
			t.Fatalf("expected EOF after base fixture payload, got n=%d err=%v", n, err)
		}
	})

	t.Run("missing chunk cleans up temp file", func(t *testing.T) {
		outPath := filepath.Join(dir, "fixtures", "missing.bin")
		if err := writeFixture(worldDir, outPath, seed, []chunkPos{{99, 99}}); err == nil {
			t.Fatal("expected error for missing chunk, got nil")
		}
		for _, p := range []string{outPath, outPath + ".tmp"} {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("unexpected file %s left behind on error", p)
			}
		}
	})
}
