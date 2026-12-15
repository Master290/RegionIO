package biome

import (
	"sync"
	"testing"

	"regionio/internal/registry"
	"regionio/internal/worldgen"
)

// TestBiomeAtDeterministic checks BiomeAt is stable for fixed seed/coords and
// resolves to a registry-known biome (not a fallback placeholder).
func TestBiomeAtDeterministic(t *testing.T) {
	od, err := worldgen.LoadOverworldFinalDensity(12345)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	id1 := BiomeAt(od, 100, 200)
	id2 := BiomeAt(od, 100, 200)
	if id1 != id2 {
		t.Fatalf("BiomeAt not deterministic: %d vs %d", id1, id2)
	}
	// The returned ID must be a valid registry biome, not the plains fallback by
	// accident — resolve it back and confirm plains only when genuinely plains.
	if int(id1) != registry.Index("minecraft:worldgen/biome", biomeName(od, 100, 200)) {
		t.Errorf("BiomeAt id %d does not round-trip through registry", id1)
	}
}

// biomeName is a test helper exposing the resolved biome name at (wx, wz).
func biomeName(od *worldgen.OverworldDensity, wx, wz int) string {
	point := worldgen.SampleColumn(od, SeaLevel, wx, wz)
	return loadBiomeTable().FindBiome(point)
}

// TestBiomeAtVaryingAcrossWorld confirms different regions of the world map to
// different biomes — the whole point of multi-noise. If every sampled chunk
// resolved to the same biome, climate sampling or the finder would be broken.
func TestBiomeAtVaryingAcrossWorld(t *testing.T) {
	od, err := worldgen.LoadOverworldFinalDensity(12345)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	seen := make(map[uint16]bool)
	for cx := int32(0); cx < 16; cx++ {
		for cz := int32(0); cz < 16; cz++ {
			seen[BiomeAt(od, int(cx)*16+8, int(cz)*16+8)] = true
		}
	}
	if len(seen) < 2 {
		t.Fatalf("expected >=2 biomes across 16x16 chunks, got %d (%v)", len(seen), seen)
	}
	t.Logf("found %d distinct biomes across 16x16 chunks", len(seen))
}

// TestBiomeConcurrentInitAndZoom exercises lazy singleton loading, column
// solving, and pooled ZoomedBiomes across goroutines under -race.
func TestBiomeConcurrentInitAndZoom(t *testing.T) {
	od, err := worldgen.LoadOverworldFinalDensity(12345)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		g := g
		wg.Add(1)
		go func() {
			defer wg.Done()
			tbl := LoadBiomeTable()
			if tbl == nil {
				t.Errorf("nil biome table")
				return
			}
			idx := LoadColumnBiomeIndex()
			if idx == nil {
				t.Errorf("nil column biome index")
				return
			}
			zb := NewZoomedBiomes(od, 12345+int64(g), int32(g), int32(-g))
			defer ReleaseZoomedBiomes(zb)
			wx := g*16 + 8
			wz := -g*16 + 8
			name := zb.BiomeAt(wx, SeaLevel, wz)
			if name == "" {
				t.Errorf("empty zoomed biome at (%d,%d)", wx, wz)
			}
			if int(BiomeID(name)) != registry.Index("minecraft:worldgen/biome", name) {
				t.Errorf("zoomed biome %q does not round-trip through registry", name)
			}
		}()
	}
	wg.Wait()
}
