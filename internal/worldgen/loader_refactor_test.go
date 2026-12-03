package worldgen

import (
	"archive/zip"
	"bytes"
	"io"
	"math"
	"sync"
	"testing"
)

// TestWorldgenBlockIDsPinned pins every named block-state ID in blockids.go,
// orevein.go, and surfaceBlockID against the exact Minecraft 26.1.2 state IDs.
func TestWorldgenBlockIDsPinned(t *testing.T) {
	named := []struct {
		name string
		got  uint16
		want uint16
	}{
		{"blockAir", blockAir, 0},
		{"blockStone", blockStone, 1},
		{"blockGranite", blockGranite, 2},
		{"blockGrass", blockGrass, 9},
		{"blockGrassSnowy", blockGrassSnowy, 8},
		{"blockDirt", blockDirt, 10},
		{"blockPodzol", blockPodzol, 13},
		{"blockPodzolSnowy", blockPodzolSnowy, 12},
		{"blockWater", blockWater, 86},
		{"blockLava", blockLava, 102},
		{"blockSnowBlock", blockSnowBlock, 6928},
		{"blockMycelium", blockMycelium, 8919},
		{"blockMyceliumSnowy", blockMyceliumSnowy, 8918},
		{"blockPackedIce", blockPackedIce, 12914},
		{"blockCaveAir", blockCaveAir, 15293},
		{"blockTuff", blockTuff, 23452},
		{"blockCopperOre", blockCopperOre, 25313},
		{"blockRawCopperBlock", blockRawCopperBlock, 29578},
		{"blockDeepslateIronOre", blockDeepslateIronOre, 132},
		{"blockRawIronBlock", blockRawIronBlock, 29577},
	}
	for _, tc := range named {
		if tc.got != tc.want {
			t.Errorf("%s = %d, want exact 26.1.2 ID %d", tc.name, tc.got, tc.want)
		}
	}

	if veinCopper != (veinType{ore: 25313, rawOreBlock: 29578, filler: 2, minY: 0, maxY: 50}) {
		t.Errorf("veinCopper = %+v, want exact 26.1.2 IDs", veinCopper)
	}
	if veinIron != (veinType{ore: 132, rawOreBlock: 29577, filler: 23452, minY: -60, maxY: -8}) {
		t.Errorf("veinIron = %+v, want exact 26.1.2 IDs", veinIron)
	}

	surfaceCases := []struct {
		name  string
		props map[string]string
		want  uint16
	}{
		{"minecraft:air", nil, 0},
		{"minecraft:stone", nil, 1},
		{"minecraft:granite", nil, 2},
		{"minecraft:diorite", nil, 4},
		{"minecraft:andesite", nil, 6},
		{"minecraft:grass_block", nil, 9},
		{"minecraft:grass_block", map[string]string{"snowy": "false"}, 9},
		{"minecraft:grass_block", map[string]string{"snowy": "true"}, 8},
		{"minecraft:dirt", nil, 10},
		{"minecraft:coarse_dirt", nil, 11},
		{"minecraft:podzol", nil, 13},
		{"minecraft:podzol", map[string]string{"snowy": "false"}, 13},
		{"minecraft:podzol", map[string]string{"snowy": "true"}, 12},
		{"minecraft:bedrock", nil, 85},
		{"minecraft:water", map[string]string{"level": "0"}, 86},
		{"minecraft:lava", map[string]string{"level": "0"}, 102},
		{"minecraft:sand", nil, 118},
		{"minecraft:red_sand", nil, 123},
		{"minecraft:gravel", nil, 124},
		{"minecraft:sandstone", nil, 578},
		{"minecraft:snow", map[string]string{"layers": "1"}, 6919},
		{"minecraft:ice", nil, 6927},
		{"minecraft:snow_block", nil, 6928},
		{"minecraft:mycelium", nil, 8919},
		{"minecraft:mycelium", map[string]string{"snowy": "false"}, 8919},
		{"minecraft:mycelium", map[string]string{"snowy": "true"}, 8918},
		{"minecraft:white_terracotta", nil, 11444},
		{"minecraft:orange_terracotta", nil, 11445},
		{"minecraft:yellow_terracotta", nil, 11448},
		{"minecraft:light_gray_terracotta", nil, 11452},
		{"minecraft:brown_terracotta", nil, 11456},
		{"minecraft:red_terracotta", nil, 11458},
		{"minecraft:terracotta", nil, 12912},
		{"minecraft:packed_ice", nil, 12914},
		{"minecraft:red_sandstone", nil, 13247},
		{"minecraft:smooth_stone", nil, 13480},
		{"minecraft:tuff", nil, 23452},
		{"minecraft:calcite", nil, 24687},
		{"minecraft:powder_snow", nil, 24689},
		{"minecraft:dripstone_block", nil, 27755},
		{"minecraft:moss_block", nil, 27862},
		{"minecraft:mud", nil, 27922},
		{"minecraft:deepslate", map[string]string{"axis": "y"}, 27924},
	}
	for _, tc := range surfaceCases {
		got, ok := surfaceBlockID(tc.name, tc.props)
		if !ok || got != tc.want {
			t.Errorf("surfaceBlockID(%q, %v) = (%d, %v), want (%d, true)", tc.name, tc.props, got, ok, tc.want)
		}
	}
	if _, ok := surfaceBlockID("minecraft:nonexistent_block", nil); ok {
		t.Error("surfaceBlockID unexpectedly resolved unknown block")
	}
}

// TestDimensionLoadersConsistency verifies that the deduplicated dimension
// loader preserves exact settings, surface samplers, surface rule sets, and
// deterministic density evaluation for Overworld, Nether, and End.
func TestDimensionLoadersConsistency(t *testing.T) {
	ow1, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	ow2, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadOverworldFinalDensity(2): %v", err)
	}
	if ow1.MinY != -64 || ow1.Height != 384 || ow1.SeaLevel != 63 || !ow1.AquifersEnabled || !ow1.OreVeinsEnabled {
		t.Fatalf("unexpected overworld bounds/flags: minY=%d height=%d sea=%d aq=%v ore=%v",
			ow1.MinY, ow1.Height, ow1.SeaLevel, ow1.AquifersEnabled, ow1.OreVeinsEnabled)
	}
	if len(ow1.SpawnTarget) == 0 {
		t.Fatal("overworld SpawnTarget is empty")
	}
	if ow1.Surface == nil || ow1.Surface.surfaceNoise == nil || ow1.Surface.secondaryNoise == nil ||
		ow1.Surface.badlandsPillar == nil || ow1.Surface.badlandsPillarRoof == nil || ow1.Surface.badlandsSurface == nil ||
		ow1.Surface.icebergPillar == nil || ow1.Surface.icebergPillarRoof == nil || ow1.Surface.icebergSurface == nil {
		t.Fatal("overworld SurfaceSampler missing required noises")
	}
	if sr, err := ow1.SurfaceRule(); err != nil || sr == nil {
		t.Fatalf("overworld SurfaceRule() = (%v, %v), want non-nil, nil", sr, err)
	}

	nether1, err := LoadNetherFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadNetherFinalDensity: %v", err)
	}
	nether2, err := LoadNetherFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadNetherFinalDensity(2): %v", err)
	}
	if nether1.MinY != 0 || nether1.Height != 128 || nether1.SeaLevel != 32 || nether1.AquifersEnabled || nether1.OreVeinsEnabled {
		t.Fatalf("unexpected nether bounds/flags: minY=%d height=%d sea=%d aq=%v ore=%v",
			nether1.MinY, nether1.Height, nether1.SeaLevel, nether1.AquifersEnabled, nether1.OreVeinsEnabled)
	}
	if len(nether1.SpawnTarget) != 0 {
		t.Fatalf("nether SpawnTarget len = %d, want 0", len(nether1.SpawnTarget))
	}
	if nether1.Surface == nil || nether1.Surface.surfaceNoise == nil || nether1.Surface.secondaryNoise == nil {
		t.Fatal("nether SurfaceSampler missing basic noises")
	}
	if nether1.Surface.badlandsPillar != nil || nether1.Surface.icebergPillar != nil {
		t.Fatal("nether SurfaceSampler unexpectedly loaded overworld-only noises")
	}
	if sr, err := nether1.SurfaceRule(); err != nil || sr == nil {
		t.Fatalf("nether SurfaceRule() = (%v, %v), want non-nil, nil", sr, err)
	}

	end1, err := LoadEndFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadEndFinalDensity: %v", err)
	}
	end2, err := LoadEndFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadEndFinalDensity(2): %v", err)
	}
	if end1.MinY != 0 || end1.Height != 128 || end1.SeaLevel != 0 || end1.AquifersEnabled || end1.OreVeinsEnabled {
		t.Fatalf("unexpected end bounds/flags: minY=%d height=%d sea=%d aq=%v ore=%v",
			end1.MinY, end1.Height, end1.SeaLevel, end1.AquifersEnabled, end1.OreVeinsEnabled)
	}
	if end1.Surface != nil {
		t.Fatal("end SurfaceSampler should be nil")
	}
	if sr, err := end1.SurfaceRule(); err != nil || sr == nil {
		t.Fatalf("end SurfaceRule() = (%v, %v), want non-nil, nil", sr, err)
	}

	// Verify bit-exact deterministic density evaluation across repeated loads.
	sampleCoords := [][3]float64{{0, 64, 0}, {128, 40, -96}, {-256, 80, 312}}
	checkPair := func(label string, a, b *OverworldDensity) {
		t.Helper()
		if len(a.Interpolated) != len(b.Interpolated) {
			t.Fatalf("%s: Interpolated count mismatch %d vs %d", label, len(a.Interpolated), len(b.Interpolated))
		}
		interpA := make([]float64, len(a.Interpolated))
		interpB := make([]float64, len(b.Interpolated))
		for _, pt := range sampleCoords {
			ctx := FunctionContext{X: pt[0], Y: pt[1], Z: pt[2]}
			for i, n := range a.Interpolated {
				interpA[i] = n.Inner.Compute(ctx)
			}
			for i, n := range b.Interpolated {
				interpB[i] = n.Inner.Compute(ctx)
			}
			va := a.Final.Compute(ctx.WithInterp(interpA))
			vb := b.Final.Compute(ctx.WithInterp(interpB))
			if math.Float64bits(va) != math.Float64bits(vb) {
				t.Fatalf("%s Final mismatch at %v: %v vs %v", label, pt, va, vb)
			}
		}
	}
	checkPair("overworld", ow1, ow2)
	checkPair("nether", nether1, nether2)
	checkPair("end", end1, end2)
}

// TestStructureZipOnDemandIndexAndConcurrency verifies that the indexed
// structure_data.zip reader matches full archive decompression byte-for-byte,
// returns independent byte slices, and is race-free under heavy concurrency.
func TestStructureZipOnDemandIndexAndConcurrency(t *testing.T) {
	idx, err := ensureStructureZipIndex()
	if err != nil {
		t.Fatalf("ensureStructureZipIndex: %v", err)
	}
	if len(idx.files) != 1532 {
		t.Fatalf("structure_data.zip entry count = %d, want 1532", len(idx.files))
	}

	if b, ok := readStructureZipEntry("data/minecraft/structure/does_not_exist.nbt"); ok || b != nil {
		t.Fatalf("missing entry returned (%d bytes, %v), want (nil, false)", len(b), ok)
	}

	sampleTemplates := []string{
		"ruined_portal/portal_1",
		"minecraft:village/plains/houses/plains_small_house_1",
		"bastion/mobs/melee_piglin",
		"trial_chambers/reward/vault",
		"ancient_city/city_center/city_center_1",
	}

	// Build ground-truth reference bytes via independent zip.NewReader.
	zr, err := zip.NewReader(bytes.NewReader(structureDataZip), int64(len(structureDataZip)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	ref := make(map[string][]byte, len(sampleTemplates))
	for _, f := range zr.File {
		for _, name := range sampleTemplates {
			clean := name
			if len(clean) > 10 && clean[:10] == "minecraft:" {
				clean = clean[10:]
			}
			if f.Name == "data/minecraft/structure/"+clean+".nbt" {
				rc, err := f.Open()
				if err != nil {
					t.Fatalf("open %s: %v", f.Name, err)
				}
				b, err := io.ReadAll(rc)
				rc.Close()
				if err != nil {
					t.Fatalf("read %s: %v", f.Name, err)
				}
				ref[name] = b
			}
		}
	}
	if len(ref) != len(sampleTemplates) {
		t.Fatalf("reference matched %d/%d templates", len(ref), len(sampleTemplates))
	}

	// Verify returned slice mutation cannot corrupt subsequent reads.
	first, ok := EmbeddedStructureTemplateZip(sampleTemplates[0])
	if !ok || !bytes.Equal(first, ref[sampleTemplates[0]]) {
		t.Fatalf("EmbeddedStructureTemplateZip(%q) mismatch", sampleTemplates[0])
	}
	first[0] ^= 0xff
	second, ok := EmbeddedStructureTemplateZip(sampleTemplates[0])
	if !ok || !bytes.Equal(second, ref[sampleTemplates[0]]) {
		t.Fatalf("mutating returned slice corrupted subsequent read")
	}

	// Concurrent stress test across templates and both registries under -race.
	var wg sync.WaitGroup
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for r := 0; r < 4; r++ {
				name := sampleTemplates[(id+r)%len(sampleTemplates)]
				got, ok := EmbeddedStructureTemplateZip(name)
				if !ok || !bytes.Equal(got, ref[name]) {
					t.Errorf("concurrent EmbeddedStructureTemplateZip(%q) mismatch", name)
					return
				}
			}
			jreg, err := LoadJigsawDataRegistry()
			if err != nil || jreg == nil || len(jreg.Pools) < 150 || len(jreg.ProcessorLists) < 30 {
				t.Errorf("concurrent LoadJigsawDataRegistry failed: err=%v", err)
				return
			}
			lreg, err := LoadLootAndSpawnerRegistry()
			if err != nil || lreg == nil || len(lreg.LootTables) < 60 || len(lreg.TrialSpawners) < 20 {
				t.Errorf("concurrent LoadLootAndSpawnerRegistry failed: err=%v", err)
				return
			}
		}(g)
	}
	wg.Wait()
}

// BenchmarkStructureZipEagerAll measures the legacy eager full-archive unzip
// (inflating all 1,532 entries into map[string][]byte on cold start).
func BenchmarkStructureZipEagerAll(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		zr, err := zip.NewReader(bytes.NewReader(structureDataZip), int64(len(structureDataZip)))
		if err != nil {
			b.Fatal(err)
		}
		m := make(map[string][]byte, len(zr.File))
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				b.Fatal(err)
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				b.Fatal(err)
			}
			m[f.Name] = data
		}
		if len(m["data/minecraft/structure/ruined_portal/portal_1.nbt"]) == 0 {
			b.Fatal("missing portal_1")
		}
	}
}

// BenchmarkStructureZipIndexedCold measures the new indexed cold start
// (building the *zip.Reader + map[string]*zip.File index and inflating one
// requested template on demand).
func BenchmarkStructureZipIndexedCold(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		idx, err := newStructureZipIndex(structureDataZip)
		if err != nil {
			b.Fatal(err)
		}
		f := idx.files["data/minecraft/structure/ruined_portal/portal_1.nbt"]
		if f == nil {
			b.Fatal("missing portal_1")
		}
		data, err := readZipFileBytes(f)
		if err != nil || len(data) == 0 {
			b.Fatalf("readZipFileBytes: len=%d err=%v", len(data), err)
		}
	}
}

// BenchmarkStructureZipReadEntry measures steady-state on-demand decompression
// of a single structure template through readStructureZipEntry.
func BenchmarkStructureZipReadEntry(b *testing.B) {
	// Warm the sync.Once index before timing.
	if _, ok := EmbeddedStructureTemplateZip("ruined_portal/portal_1"); !ok {
		b.Fatal("missing portal_1")
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			raw, ok := EmbeddedStructureTemplateZip("ruined_portal/portal_1")
			if !ok || len(raw) == 0 {
				b.Fatal("missing portal_1")
			}
		}
	})
}
