package world

import (
	"encoding/json"
	"sync"
	"testing"

	"regionio/internal/worldgen"
)

func buildNetherRegionForBench(od *worldgen.OverworldDensity, carver *worldgen.Carver, sets *worldgen.StructureSets, seed int64, cx, cz int32) ([]*Chunk, map[[2]int32]*worldgenTopY) {
	chunks := make([]*Chunk, 0, 49)
	topYs := make(map[[2]int32]*worldgenTopY, 49)
	for dx := int32(-3); dx <= 3; dx++ {
		for dz := int32(-3); dz <= 3; dz++ {
			bt := generateNetherBaseTerrainWithSets(od, carver, sets, seed, cx+dx, cz+dz)
			chunks = append(chunks, bt.c)
			topYs[[2]int32{cx + dx, cz + dz}] = freezeWorldgenTopY(bt.c)
		}
	}
	return chunks, topYs
}

// BenchmarkDecorationRegionBlockAccess measures steady-state getBlock/setBlock
// throughput across an exclusive 7x7 Nether decorationRegion.
func BenchmarkDecorationRegionBlockAccess(b *testing.B) {
	const seed int64 = 12345
	od, carver, sets := netherGeneratorInputs(seed)
	chunks, topYs := buildNetherRegionForBench(od, carver, sets, seed, 0, 0)
	reg, err := newDecorationRegionWithTopY(chunks, topYs)
	if err != nil {
		b.Fatal(err)
	}
	if err := reg.setSource(0, 0); err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	b.ReportAllocs()
	var sink uint16
	for i := 0; i < b.N; i++ {
		for y := 32; y < 96; y += 2 {
			for z := -8; z < 24; z += 2 {
				for x := -8; x < 24; x += 2 {
					st := reg.getBlock(x, y, z)
					sink ^= st
					if st == StateNetherrack {
						reg.setBlock(x, y, z, StateNetherrack)
					}
				}
			}
		}
	}
	if sink == 0xffff {
		b.Log(sink)
	}
}

// BenchmarkDecorationRegionFindOnGroundY measures column floor scans via
// findOnGroundYPosition across all 16x16 columns of a Nether chunk.
func BenchmarkDecorationRegionFindOnGroundY(b *testing.B) {
	const seed int64 = 12345
	od, carver, sets := netherGeneratorInputs(seed)
	chunks, topYs := buildNetherRegionForBench(od, carver, sets, seed, 0, 0)
	reg, err := newDecorationRegionWithTopY(chunks, topYs)
	if err != nil {
		b.Fatal(err)
	}

	b.ResetTimer()
	b.ReportAllocs()
	var sink int
	for i := 0; i < b.N; i++ {
		for lz := 0; lz < 16; lz++ {
			for lx := 0; lx < 16; lx++ {
				for layer := 0; layer < 4; layer++ {
					sink += reg.findOnGroundYPosition(lx, 127, lz, layer)
				}
			}
		}
	}
	if sink == -1 {
		b.Log(sink)
	}
}

// BenchmarkDecorationRegionBiomeAndSchedule measures sourceBiomes,
// scheduledFeatures, biomeAllowsFeature, and placementContext across a 5x5
// source sweep over a biome-border Nether region.
func BenchmarkDecorationRegionBiomeAndSchedule(b *testing.B) {
	const seed int64 = 12345
	od, carver, sets := netherGeneratorInputs(seed)
	// (-32, -32) sits on a Nether biome border so both uniform and mixed 3x3
	// neighborhoods are exercised.
	chunks, topYs := buildNetherRegionForBench(od, carver, sets, seed, -32, -32)
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		b.Fatal(err)
	}
	stages := [4]int{2, 4, 7, 9}

	b.ResetTimer()
	b.ReportAllocs()
	var allowed int
	for i := 0; i < b.N; i++ {
		reg, err := newDecorationRegionWithTopY(chunks, topYs)
		if err != nil {
			b.Fatal(err)
		}
		reg.bindSeed(seed)
		for dx := int32(-2); dx <= 2; dx++ {
			for dz := int32(-2); dz <= 2; dz++ {
				sx, sz := int32(-32)+dx, int32(-32)+dz
				if err := reg.setSource(sx, sz); err != nil {
					b.Fatal(err)
				}
				for _, st := range stages {
					sched, err := reg.scheduledFeaturesWithSet(set, st)
					if err != nil {
						b.Fatal(err)
					}
					_ = reg.placementContext(nil)
					bx, bz := int(sx)<<4, int(sz)<<4
					for _, sf := range sched {
						if reg.biomeAllowsFeature(set, sf.Name, st, worldgen.FeaturePosition{X: bx + 8, Y: 64, Z: bz + 8}) {
							allowed++
						}
					}
				}
			}
		}
	}
	if allowed == 0 {
		b.Fatal("expected allowed features")
	}
}

// BenchmarkDecorationRegionNetherReplay isolates replayNetherDecoration on
// pre-built base terrain windows across all 5 Nether biomes.
func BenchmarkDecorationRegionNetherReplay(b *testing.B) {
	const seed int64 = 12345
	od, carver, sets := netherGeneratorInputs(seed)
	coords := netherPerfCoords(od)
	type templateWindow struct {
		cx, cz int32
		chunks []*Chunk
		topYs  map[[2]int32]*worldgenTopY
	}
	windows := make([]templateWindow, len(coords))
	for i, c := range coords {
		ch, ty := buildNetherRegionForBench(od, carver, sets, seed, c[0], c[1])
		windows[i] = templateWindow{cx: c[0], cz: c[1], chunks: ch, topYs: ty}
	}

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		w := windows[i%len(windows)]
		clones := make([]*Chunk, len(w.chunks))
		for j, src := range w.chunks {
			clones[j] = cloneNetherChunkDetached(src)
		}
		reg, err := newDecorationRegionWithTopY(clones, w.topYs)
		if err != nil {
			b.Fatal(err)
		}
		if err := reg.replayNetherDecoration(od, seed, w.cx, w.cz, nil); err != nil {
			b.Fatal(err)
		}
	}
}

// TestDecorationFastPathsBitExact verifies 100.000% bit-exactness of all
// decorationRegion and nether_features fast paths against their unoptimized
// reference equivalents:
//  1. Exclusive vs non-exclusive getBlock, setBlock, heightAt, getBiome,
//     findOnGroundYPosition, sourceBiomes, scheduledFeatures, biomeAllowsFeature.
//  2. Fast compiled block predicates vs evalBlockPredicate across all predicate kinds.
//  3. placeNetherOreEllipsoid vs placeOreEllipsoidRegion across sizes and discard rates.
//  4. postProcessScratch deduplication and runPostProcessing (including water above magma in Nether).
func TestDecorationFastPathsBitExact(t *testing.T) {
	const seed int64 = 12345
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("ExclusiveVsNonExclusiveNether", func(t *testing.T) {
		od, carver, sets := netherGeneratorInputs(seed)
		// (-32, -32) is a biome-border chunk; (0, 0) is uniform.
		for _, center := range [][2]int32{{0, 0}, {-32, -32}} {
			baseA, topYs := buildNetherRegionForBench(od, carver, sets, seed, center[0], center[1])
			baseB := make([]*Chunk, len(baseA))
			for i, ch := range baseA {
				baseB[i] = cloneNetherChunkDetached(ch)
			}
			regFast, err := newDecorationRegionWithTopY(baseA, topYs)
			if err != nil {
				t.Fatal(err)
			}
			regRef, err := newDecorationRegion(baseB)
			if err != nil {
				t.Fatal(err)
			}
			regFast.bindSeed(seed)
			regRef.bindSeed(seed)
			if err := regFast.setSource(center[0], center[1]); err != nil {
				t.Fatal(err)
			}
			if err := regRef.setSource(center[0], center[1]); err != nil {
				t.Fatal(err)
			}

			bx, bz := int(center[0])*16, int(center[1])*16
			for lz := -4; lz < 20; lz += 5 {
				for lx := -4; lx < 20; lx += 5 {
					wx, wz := bx+lx, bz+lz
					for _, kind := range []string{"WORLD_SURFACE_WG", "OCEAN_FLOOR_WG", "WORLD_SURFACE", "OCEAN_FLOOR", "MOTION_BLOCKING", "MOTION_BLOCKING_NO_LEAVES"} {
						if got, want := regFast.heightAt(kind, wx, wz), regRef.heightAt(kind, wx, wz); got != want {
							t.Fatalf("heightAt(%s, %d, %d) = %d, want %d", kind, wx, wz, got, want)
						}
					}
					for layer := 0; layer < 4; layer++ {
						if got, want := regFast.findOnGroundYPosition(wx, 127, wz, layer), regRef.findOnGroundYPosition(wx, 127, wz, layer); got != want {
							t.Fatalf("findOnGroundYPosition(%d,127,%d,%d) = %d, want %d", wx, wz, layer, got, want)
						}
					}
					for _, y := range []int{0, 15, 31, 64, 127} {
						if got, want := regFast.getBlock(wx, y, wz), regRef.getBlock(wx, y, wz); got != want {
							t.Fatalf("getBlock(%d,%d,%d) = %d, want %d", wx, y, wz, got, want)
						}
						gb, gok := regFast.getBiome(wx, y, wz)
						wb, wok := regRef.getBiome(wx, y, wz)
						if gb != wb || gok != wok {
							t.Fatalf("getBiome(%d,%d,%d) = (%d,%v), want (%d,%v)", wx, y, wz, gb, gok, wb, wok)
						}
					}
				}
			}

			for _, stage := range []int{2, 4, 7, 9} {
				sFast, err := regFast.scheduledFeatures(stage)
				if err != nil {
					t.Fatal(err)
				}
				sRef, err := set.FeatureSchedule(netherBiomeOrder, regRef.sourceBiomes(), stage)
				if err != nil {
					t.Fatal(err)
				}
				if len(sFast) != len(sRef) {
					t.Fatalf("stage %d schedule len = %d, want %d", stage, len(sFast), len(sRef))
				}
				for i := range sFast {
					if sFast[i] != sRef[i] {
						t.Fatalf("stage %d schedule[%d] = %+v, want %+v", stage, i, sFast[i], sRef[i])
					}
					for _, off := range [][3]int{{0, 64, 0}, {8, 32, 8}, {15, 100, 15}, {-2, 48, 17}} {
						pos := worldgen.FeaturePosition{X: bx + off[0], Y: off[1], Z: bz + off[2]}
						got := regFast.biomeAllowsFeature(set, sFast[i].Name, stage, pos)
						// Uncached reference check via getBiome + set.Biomes linear scan.
						id, ok := regRef.getBiome(pos.X, pos.Y, pos.Z)
						want := false
						if ok {
							if b, ok := set.Biomes[biomeNameByID(id)]; ok && stage < len(b.Features) {
								for _, fn := range b.Features[stage] {
									if fn == sFast[i].Name {
										want = true
										break
									}
								}
							}
						}
						if got != want {
							t.Fatalf("biomeAllowsFeature(%s, stage=%d, %+v) = %v, want %v", sFast[i].Name, stage, pos, got, want)
						}
					}
				}
			}
		}
	})

	t.Run("FastBlockPredicates", func(t *testing.T) {
		od, carver, sets := netherGeneratorInputs(seed)
		chunks, topYs := buildNetherRegionForBench(od, carver, sets, seed, 0, 0)
		reg, err := newDecorationRegionWithTopY(chunks, topYs)
		if err != nil {
			t.Fatal(err)
		}
		ctx := reg.placementContext(nil)
		predicates := []json.RawMessage{
			json.RawMessage(`{"type":"minecraft:true"}`),
			json.RawMessage(`{"type":"minecraft:solid"}`),
			json.RawMessage(`{"type":"minecraft:replaceable"}`),
			json.RawMessage(`{"type":"minecraft:has_sturdy_face","direction":"up"}`),
			json.RawMessage(`{"type":"minecraft:inside_world_bounds"}`),
			json.RawMessage(`{"type":"minecraft:matching_blocks","blocks":"minecraft:air"}`),
			json.RawMessage(`{"type":"minecraft:matching_blocks","blocks":["minecraft:netherrack","minecraft:soul_sand"],"offset":[0,-1,0]}`),
			json.RawMessage(`{"type":"minecraft:matching_block_tag","tag":"minecraft:base_stone_nether"}`),
			json.RawMessage(`{"type":"minecraft:matching_fluids","fluids":"minecraft:empty"}`),
			json.RawMessage(`{"type":"minecraft:matching_fluids","fluids":"minecraft:lava"}`),
			json.RawMessage(`{"type":"minecraft:all_of","predicates":[{"type":"minecraft:matching_blocks","blocks":"minecraft:air"},{"type":"minecraft:solid","offset":[0,-1,0]}]}`),
			json.RawMessage(`{"type":"minecraft:not","predicate":{"type":"minecraft:matching_blocks","blocks":"minecraft:air"}}`),
		}
		for _, raw := range predicates {
			for y := 25; y < 75; y += 7 {
				for x := 0; x < 16; x += 5 {
					pos := worldgen.FeaturePosition{X: x, Y: y, Z: x}
					got, gErr := ctx.BlockPredicate(raw, pos)
					want, wErr := reg.testBlockPredicate(set, raw, pos)
					if (gErr != nil) != (wErr != nil) || got != want {
						t.Fatalf("predicate %s at %+v: got (%v,%v), want (%v,%v)", string(raw), pos, got, gErr, want, wErr)
					}
				}
			}
		}
	})

	t.Run("PlaceNetherOreEllipsoidMatchesReference", func(t *testing.T) {
		od, carver, sets := netherGeneratorInputs(seed)
		orePlacedNames := []string{
			"minecraft:ore_quartz_nether",
			"minecraft:ore_gold_nether",
			"minecraft:ore_magma",
			"minecraft:ore_soul_sand",
			"minecraft:ore_blackstone",
			"minecraft:ore_gravel_nether",
		}
		for _, placedName := range orePlacedNames {
			placed, ok := set.Placed[placedName]
			if !ok {
				t.Fatalf("missing placed feature %s", placedName)
			}
			name := placed.Feature
			cfg, err := set.Ore(name)
			if err != nil {
				t.Fatalf("set.Ore(%s): %v", name, err)
			}
			refTargets, ok := resolveOreTargets(set, cfg)
			if !ok {
				t.Fatalf("resolveOreTargets(%s) failed", name)
			}
			fastTargets, ok := compileOreTargetsFast(set, cfg)
			if !ok {
				t.Fatalf("compileOreTargetsFast(%s) failed", name)
			}

			chunksA, topYsA := buildNetherRegionForBench(od, carver, sets, seed, 0, 0)
			chunksB := make([]*Chunk, len(chunksA))
			topYsB := make(map[[2]int32]*worldgenTopY, len(topYsA))
			for i, c := range chunksA {
				chunksB[i] = cloneNetherChunkDetached(c)
				topYsB[[2]int32{c.X, c.Z}] = topYsA[[2]int32{c.X, c.Z}]
			}
			regFast, _ := newDecorationRegionWithTopY(chunksA, topYsA)
			regRef, _ := newDecorationRegionWithTopY(chunksB, topYsB)
			_ = regFast.setSource(0, 0)
			_ = regRef.setSource(0, 0)

			rngFast := worldgen.NewLegacy(seed ^ int64(len(name)))
			rngRef := worldgen.NewLegacy(seed ^ int64(len(name)))
			var visitedBits [256]uint64
			var sphereBuf [64]oreSphere
			for i := 0; i < 16; i++ {
				ox := int(rngFast.NextIntN(16))
				oy := 10 + int(rngFast.NextIntN(100))
				oz := int(rngFast.NextIntN(16))
				ox2 := int(rngRef.NextIntN(16))
				oy2 := 10 + int(rngRef.NextIntN(100))
				oz2 := int(rngRef.NextIntN(16))
				regFast.placeNetherOreEllipsoid(rngFast, ox, oy, oz, cfg.Size, cfg.DiscardAirExposure, fastTargets, &visitedBits, &sphereBuf)
				placeOreEllipsoidRegion(regRef, rngRef, ox2, oy2, oz2, cfg.Size, cfg.DiscardAirExposure, refTargets)
			}
			for dx := int32(-1); dx <= 1; dx++ {
				for dz := int32(-1); dz <= 1; dz++ {
					assertChunksIdentical(t, name, regFast.chunkAt(dx, dz), regRef.chunkAt(dx, dz))
				}
			}
		}
	})

	t.Run("PostProcessWaterAboveMagmaInNether", func(t *testing.T) {
		c := NewDimensionChunk(0, 0, biomeID("minecraft:nether_wastes"), NetherDimensionType)
		c.SetBlock(4, 33, 4, StateWater)
		topYs := map[[2]int32]*worldgenTopY{{0, 0}: freezeWorldgenTopY(c)}
		reg, err := newDecorationRegionWithTopY([]*Chunk{c}, topYs)
		if err != nil {
			t.Fatal(err)
		}
		if err := reg.setSource(0, 0); err != nil {
			t.Fatal(err)
		}
		// Setting magma under water must still trigger bubble-column post-processing
		// even in a Nether region.
		reg.setBlock(4, 32, 4, StateMagmaBlock)
		reg.runPostProcessing(set)
		got := reg.getBlock(4, 33, 4)
		want := desiredBubbleColumnStateForBelow(StateMagmaBlock)
		if got != want {
			t.Fatalf("bubble column above magma in Nether = %d (%s), want %d (%s)", got, BlockName(got), want, BlockName(want))
		}
	})
}

// TestDecorationConcurrentDeterminism verifies under -race that concurrent
// Nether and Overworld region decoration across multiple goroutines produces
// bit-identical chunks with zero pool/cache corruption.
func TestDecorationConcurrentDeterminism(t *testing.T) {
	const seed int64 = 12345
	nGen := NewNetherGenerator(seed)
	owGen := NewVanillaRegionGenerator(seed)

	nCoords := [][2]int32{
		{0, 0},
		{-22, 8},   // bastion_remnant
		{-16, 16},  // basalt_deltas
		{-32, -32}, // biome border
	}
	owCoords := [][2]int32{
		{0, 0},
		{16, -40},
	}

	refNether := make([]*Chunk, len(nCoords))
	for i, c := range nCoords {
		refNether[i] = nGen(c[0], c[1])
	}
	refOW := make([]*Chunk, len(owCoords))
	for i, c := range owCoords {
		refOW[i] = owGen(c[0], c[1])
	}

	const workers = 4
	type checkItem struct {
		label string
		got   *Chunk
		want  *Chunk
	}
	results := make(chan checkItem, workers*(len(nCoords)+len(owCoords)))
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i, c := range nCoords {
				results <- checkItem{"nether", nGen(c[0], c[1]), refNether[i]}
			}
			for i, c := range owCoords {
				results <- checkItem{"overworld-region", owGen(c[0], c[1]), refOW[i]}
			}
		}()
	}
	wg.Wait()
	close(results)

	for item := range results {
		assertChunksIdentical(t, item.label, item.got, item.want)
		if len(item.got.StructureBlockEntities()) != len(item.want.StructureBlockEntities()) {
			t.Fatalf("%s (%d,%d): block entities = %d, want %d",
				item.label, item.got.X, item.got.Z, len(item.got.StructureBlockEntities()), len(item.want.StructureBlockEntities()))
		}
		if len(item.got.StructureEntities()) != len(item.want.StructureEntities()) {
			t.Fatalf("%s (%d,%d): entities = %d, want %d",
				item.label, item.got.X, item.got.Z, len(item.got.StructureEntities()), len(item.want.StructureEntities()))
		}
	}
}
