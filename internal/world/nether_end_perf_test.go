package world

import (
	"math"
	"sync"
	"testing"

	"regionio/internal/worldgen"
)

func netherPerfCoords(od *worldgen.OverworldDensity) [][2]int32 {
	table := worldgen.NetherBiomeTable()
	wantBiomes := []string{
		"minecraft:nether_wastes",
		"minecraft:soul_sand_valley",
		"minecraft:crimson_forest",
		"minecraft:warped_forest",
		"minecraft:basalt_deltas",
	}
	coords := make([][2]int32, 0, 8)
	for _, wantB := range wantBiomes {
		found := false
		for r := int32(0); r <= 128 && !found; r += 2 {
			for dx := -r; dx <= r && !found; dx += 2 {
				for dz := -r; dz <= r && !found; dz += 2 {
					if dx != -r && dx != r && dz != -r && dz != r {
						continue
					}
					pt := worldgen.SampleColumn(od, od.SeaLevel, int(dx)*16+8, int(dz)*16+8)
					if table.FindBiome(pt) == wantB {
						coords = append(coords, [2]int32{dx, dz})
						found = true
					}
				}
			}
		}
	}
	// Add origin and negative quadrant chunks for coverage.
	coords = append(coords, [2]int32{0, 0}, [2]int32{-1, -1}, [2]int32{5, -7})
	return coords
}

func endPerfCoords(od *worldgen.OverworldDensity) [][2]int32 {
	coords := [][2]int32{
		{0, 0},  // central island
		{2, 0},  // obsidian spike ring
		{6, 0},  // obsidian spawn platform
		{30, 0}, // void ring
	}
	wantBiomes := []string{
		"minecraft:end_highlands",
		"minecraft:end_midlands",
		"minecraft:small_end_islands",
		"minecraft:end_barrens",
	}
	for _, wantB := range wantBiomes {
		found := false
		for cx := int32(65); cx < 140 && !found; cx++ {
			for cz := int32(0); cz < 80 && !found; cz++ {
				if worldgen.EndBiomeAt(od.Erosion, int(cx)*4, 0, int(cz)*4) == wantB {
					coords = append(coords, [2]int32{cx, cz})
					found = true
				}
			}
		}
	}
	return coords
}

// BenchmarkNetherBaseTerrain measures Nether base terrain generation
// (beardifier, density corner grid, column fill, surface rules, Nether carver,
// section population, and 3D biome fill) across all 5 Nether biomes.
func BenchmarkNetherBaseTerrain(b *testing.B) {
	const seed int64 = 12345
	od, carver, sets := netherGeneratorInputs(seed)
	coords := netherPerfCoords(od)
	// Warm one-time caches (blocks, structure sets, jigsaw/fossil templates).
	_ = generateNetherBaseTerrainWithSets(od, carver, sets, seed, coords[0][0], coords[0][1])

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c := coords[i%len(coords)]
		_ = generateNetherBaseTerrainWithSets(od, carver, sets, seed, c[0], c[1])
	}
}

// BenchmarkNetherFullChunk measures full single-chunk Nether generation
// (warm terrain cache clone + 7x7 scheduled Nether decoration and structures)
// across all 5 Nether biomes.
func BenchmarkNetherFullChunk(b *testing.B) {
	const seed int64 = 12345
	od, _, _ := netherGeneratorInputs(seed)
	coords := netherPerfCoords(od)
	gen := NewNetherGenerator(seed)
	// Warm one-time caches and base terrain window for steady-state measurement.
	for _, c := range coords {
		_ = gen(c[0], c[1])
	}

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c := coords[i%len(coords)]
		_ = gen(c[0], c[1])
	}
}

// BenchmarkEndBaseTerrain measures End base terrain generation
// (density corner grid, column fill, section population, and 3D biome fill)
// across central island, void ring, and all 4 outer End biomes.
func BenchmarkEndBaseTerrain(b *testing.B) {
	const seed int64 = 12345
	od, _ := endGeneratorInputs(seed)
	coords := endPerfCoords(od)
	// Warm one-time caches.
	_ = generateEndBaseTerrain(od, seed, coords[0][0], coords[0][1])

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c := coords[i%len(coords)]
		_ = generateEndBaseTerrain(od, seed, c[0], c[1])
	}
}

// BenchmarkEndFullChunk measures full single-chunk End generation
// (base terrain + End structures + spikes, gateways, islands, chorus, platform)
// across central island, void ring, and all 4 outer End biomes.
func BenchmarkEndFullChunk(b *testing.B) {
	const seed int64 = 12345
	od, _ := endGeneratorInputs(seed)
	coords := endPerfCoords(od)
	gen := NewEndGenerator(seed)
	// Warm one-time caches.
	for _, c := range coords {
		_ = gen(c[0], c[1])
	}

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c := coords[i%len(coords)]
		_ = gen(c[0], c[1])
	}
}

// TestNetherAndEndGoldenBitExact verifies 100.000% bit-exact output (blocks,
// 3D biomes, heightmaps, structure block entities, and structure entities)
// against golden hashes recorded from the unoptimized baseline implementation
// across all 5 Nether biomes, a Nether bastion chunk, a Nether biome-border
// chunk, and all 5 End biomes (including spikes, spawn platform, void ring,
// outer islands, chorus plants, and gateway target search).
func TestNetherAndEndGoldenBitExact(t *testing.T) {
	const seed int64 = 12345

	t.Run("NetherGolden", func(t *testing.T) {
		nOD, nCarver, nSets := netherGeneratorInputs(seed)
		nGen := NewNetherGenerator(seed)
		cases := []struct {
			cx, cz   int32
			baseHash uint64
			fullHash uint64
			wantBE   int
			wantEnt  int
		}{
			{0, 0, 0x522f82dcad51016f, 0x865de03c31f37ffe, 0, 0},
			{-22, 8, 0x54b81c6d188aac54, 0xb9ae72083d79b97a, 1, 14},
			{-4, 2, 0x2c7107715846e4fd, 0xb7edb68de3553e92, 0, 0},
			{4, -6, 0x61e6acb44e97781d, 0xe21aeae2350cefec, 0, 0},
			{-16, 16, 0x76033995a3278f0e, 0xc836b0dad21710d4, 0, 0},
			{-1, -1, 0xc65208f1e16e9bbd, 0x898bb79ebd13e214, 0, 0},
			{5, -7, 0x03b117d93f11ffef, 0xd7adda61060a3662, 0, 0},
			{-32, -32, 0x8232b65ce9cd75bb, 0x0c72cd659be0d1d5, 0, 0},
		}
		for _, tc := range cases {
			bt := generateNetherBaseTerrainWithSets(nOD, nCarver, nSets, seed, tc.cx, tc.cz)
			if got := computeChunkExactHash64(bt.c); got != tc.baseHash {
				t.Fatalf("Nether base (%d,%d) hash = 0x%016x, want 0x%016x", tc.cx, tc.cz, got, tc.baseHash)
			}
			full := nGen(tc.cx, tc.cz)
			if got := computeChunkExactHash64(full); got != tc.fullHash {
				t.Fatalf("Nether full (%d,%d) hash = 0x%016x, want 0x%016x", tc.cx, tc.cz, got, tc.fullHash)
			}
			if gotBE := len(full.StructureBlockEntities()); gotBE != tc.wantBE {
				t.Fatalf("Nether full (%d,%d) block entities = %d, want %d", tc.cx, tc.cz, gotBE, tc.wantBE)
			}
			if gotEnt := len(full.StructureEntities()); gotEnt != tc.wantEnt {
				t.Fatalf("Nether full (%d,%d) entities = %d, want %d", tc.cx, tc.cz, gotEnt, tc.wantEnt)
			}
		}
	})

	t.Run("EndGolden", func(t *testing.T) {
		eOD, _ := endGeneratorInputs(seed)
		eGen := NewEndGenerator(seed)
		cases := []struct {
			cx, cz   int32
			baseHash uint64
			fullHash uint64
			wantBE   int
			wantEnt  int
		}{
			{0, 0, 0x254e853d69aec5a7, 0x254e853d69aec5a7, 0, 0},
			{2, 0, 0xb4d1fec002bdad29, 0x0c05ba159ba03f23, 0, 1},
			{6, 0, 0xda442e40e519cce3, 0x3d71585c1a20af89, 0, 0},
			{30, 0, 0x90fbe49d8f14a673, 0x90fbe49d8f14a673, 0, 0},
			{65, 10, 0xcc38e5ce2c4f3418, 0xce6cb93da335332f, 0, 0},
			{65, 8, 0xa15a92acd330719d, 0xa15a92acd330719d, 0, 0},
			{65, 0, 0x99c2b230499e7404, 0x99c2b230499e7404, 0, 0},
			{65, 7, 0x556eb0e82fa9cc77, 0x3e4d46334fe3a285, 0, 0},
		}
		for _, tc := range cases {
			bt := generateEndBaseTerrain(eOD, seed, tc.cx, tc.cz)
			if got := computeChunkExactHash64(bt.c); got != tc.baseHash {
				t.Fatalf("End base (%d,%d) hash = 0x%016x, want 0x%016x", tc.cx, tc.cz, got, tc.baseHash)
			}
			full := eGen(tc.cx, tc.cz)
			if got := computeChunkExactHash64(full); got != tc.fullHash {
				t.Fatalf("End full (%d,%d) hash = 0x%016x, want 0x%016x", tc.cx, tc.cz, got, tc.fullHash)
			}
			if gotBE := len(full.StructureBlockEntities()); gotBE != tc.wantBE {
				t.Fatalf("End full (%d,%d) block entities = %d, want %d", tc.cx, tc.cz, gotBE, tc.wantBE)
			}
			if gotEnt := len(full.StructureEntities()); gotEnt != tc.wantEnt {
				t.Fatalf("End full (%d,%d) entities = %d, want %d", tc.cx, tc.cz, gotEnt, tc.wantEnt)
			}
		}

		heightCases := []struct {
			wx, wz int
			wantY  int
		}{
			{0, 0, 64},
			{10, -15, 65},
			{500, 0, -1},
			{1120, 160, 50},
			{1127, 167, 40},
		}
		for _, hc := range heightCases {
			if got := EndFirstOccupiedHeight(eOD, hc.wx, hc.wz); got != hc.wantY {
				t.Fatalf("EndFirstOccupiedHeight(%d,%d) = %d, want %d", hc.wx, hc.wz, got, hc.wantY)
			}
		}
		pos := EndRingGatewayPos(0)
		ex, ret, ok := EndGatewayExitTarget(eOD, pos[0], pos[2])
		if !ok || ex != [3]int{1292, 33, 8} || ret != [3]int{1292, 42, 8} {
			t.Fatalf("EndGatewayExitTarget(slot0) = (%v, %v, %v), want ([1292 33 8], [1292 42 8], true)", ex, ret, ok)
		}
	})
}

// TestNetherZoomedBiomesBitExact verifies that the lock-free precomputed
// netherZoomedBiomes (including uniform and quad-uniform fast paths) matches
// the uncached Voronoi zoom formula and NetherBiomeTable.FindBiome bit-for-bit
// across uniform chunks, biome-border chunks, and out-of-window queries.
func TestNetherZoomedBiomesBitExact(t *testing.T) {
	const seed int64 = 12345
	od, _, _ := netherGeneratorInputs(seed)
	zoomSeed := obfuscateBiomeSeed(seed)
	table := worldgen.NetherBiomeTable()

	coords := [][2]int32{
		{0, 0},
		{-22, 8},
		{-4, 2},
		{4, -6},
		{-16, 16},
		{-32, -32}, // biome-border chunk
	}
	ySamples := []int{0, 1, 2, 4, 31, 32, 64, 122, 126, 127}

	for _, c := range coords {
		z := newNetherZoomedBiomes(od, seed, c[0], c[1])
		baseX, baseZ := int(c[0])*16, int(c[1])*16
		for _, y := range ySamples {
			for lx := -2; lx < 18; lx += 3 {
				for lz := -2; lz < 18; lz += 3 {
					wx, wz := baseX+lx, baseZ+lz
					rqx, _, rqz := refZoomQuart(zoomSeed, wx, y, wz)
					want := table.FindBiome(worldgen.SampleColumn(od, od.SeaLevel, rqx*4, rqz*4))
					got := z.BiomeAt(wx, y, wz)
					if got != want {
						t.Fatalf("netherZoomedBiomes(%d,%d).BiomeAt(%d,%d,%d) = %q, want %q",
							c[0], c[1], wx, y, wz, got, want)
					}
				}
			}
		}
		releaseNetherZoomedBiomes(z)
	}
}

// TestNetherAndEndFastPathsBitExact verifies that:
//  1. squeeze64 matches od.Final.Compute bit-for-bit across subnormals, edges, and normal values.
//  2. Nether surface rule interior/biome skipping matches an unskipped full-column
//     rules.Apply pass block-for-block across all 5 biomes and a border chunk.
//  3. End vertical density-bound pruning in generateEndBaseTerrain and
//     EndFirstOccupiedHeight matches an unpruned 33-level reference evaluation.
func TestNetherAndEndFastPathsBitExact(t *testing.T) {
	const seed int64 = 12345
	nOD, _, _ := netherGeneratorInputs(seed)
	eOD, _ := endGeneratorInputs(seed)

	// 1. squeeze64 IEEE-754 bit-exactness against both Nether and End od.Final.
	testVals := []float64{
		-10.0, -2.0, -1.5625, -1.0, -0.5, -1e-10, -math.SmallestNonzeroFloat64,
		-0.0, 0.0, math.SmallestNonzeroFloat64, 1e-300, 1e-10, 0.5, 1.0, 1.5625, 2.0, 10.0,
	}
	var buf [1]float64
	for _, od := range []*worldgen.OverworldDensity{nOD, eOD} {
		for _, v := range testVals {
			buf[0] = v
			ctx := worldgen.FunctionContext{X: 7, Y: 42, Z: -19}.WithInterp(buf[:])
			want := od.Final.Compute(ctx)
			got := squeeze64(v)
			if math.Float64bits(got) != math.Float64bits(want) {
				t.Fatalf("squeeze64(%g) = %g (0x%x), want %g (0x%x)",
					v, got, math.Float64bits(got), want, math.Float64bits(want))
			}
		}
	}

	// 2. Nether surface rule skip vs unskipped reference across all 5 biomes + border.
	rules, err := nOD.SurfaceRule()
	if err != nil || rules == nil {
		t.Fatalf("nOD.SurfaceRule(): %v", err)
	}
	netherCoords := [][2]int32{{0, 0}, {-22, 8}, {-4, 2}, {4, -6}, {-16, 16}, {-32, -32}}
	for _, cc := range netherCoords {
		baseX, baseZ := int(cc[0])*16, int(cc[1])*16
		zoomed := newNetherZoomedBiomes(nOD, seed, cc[0], cc[1])
		// Build a fresh column grid via generateNetherBaseTerrainWithSets's corner+fill stages.
		var grid netherCornerGrid
		for ix := 0; ix <= netherCellsXZ; ix++ {
			for iz := 0; iz <= netherCellsXZ; iz++ {
				for iy := 0; iy <= netherCellsY; iy++ {
					ctx := worldgen.FunctionContext{
						X: float64(baseX + ix*netherCellWidth),
						Y: float64(netherMinY + iy*netherCellHeight),
						Z: float64(baseZ + iz*netherCellWidth),
					}
					grid[ix][iz][iy] = nOD.Interpolated[0].Inner.Compute(ctx)
				}
			}
		}
		grids := []netherCornerGrid{grid}
		var interp [1]float64
		sctxOpt := rules.AcquireContext()
		sctxRef := rules.AcquireContext()
		sctxOpt.BiomeGetter = zoomed
		sctxRef.BiomeGetter = zoomed
		for lx := 0; lx < 16; lx += 3 {
			for lz := 0; lz < 16; lz += 3 {
				wx, wz := baseX+lx, baseZ+lz
				var colOpt, colRef [netherHeight]uint16
				topY := fillNetherColumn(nOD, grids, interp[:], nil, true, &colOpt, wx, wz, lx, lz)
				colRef = colOpt
				bName := zoomed.names[(lx>>2)+1][(lz>>2)+1]
				applyNetherSurfaceRule(nOD, rules, sctxOpt, zoomed, &colOpt, wx, wz, topY, bName)

				// Unskipped reference surface rule walk over every block in colRef.
				if topY >= netherMinY {
					rules.BeginColumn(sctxRef, wx, wz)
					sctxRef.SeaLevel = nOD.SeaLevel
					sctxRef.BiomeName = bName
					sctxRef.MinY = netherMinY
					sctxRef.SurfaceSecondary = nOD.Surface.SurfaceSecondary(wx, wz)
					sctxRef.SurfaceDepth = nOD.Surface.SurfaceDepth(wx, wz)
					sctxRef.MinSurfaceLevel = netherMinY
					sctxRef.Steep = false
					stoneDepthAbove := 0
					waterHeight := worldgen.NoWaterAbove
					nextCeilingStoneY := math.MaxInt
					for y := topY; y >= netherMinY; y-- {
						old := colRef[y]
						if old == StateAir {
							stoneDepthAbove = 0
							waterHeight = worldgen.NoWaterAbove
							continue
						}
						if isFluidState(old) {
							if waterHeight == worldgen.NoWaterAbove {
								waterHeight = y + 1
							}
							continue
						}
						if nextCeilingStoneY >= y {
							nextCeilingStoneY = worldgen.WayBelowMinY
							for vy := y - 1; vy >= netherMinY-1; vy-- {
								if vy >= netherMinY && isStoneState(colRef[vy]) {
									continue
								}
								nextCeilingStoneY = vy + 1
								break
							}
						}
						stoneDepthAbove++
						sctxRef.Y = y
						sctxRef.StoneDepthAbove = stoneDepthAbove
						sctxRef.StoneDepthBelow = y - nextCeilingStoneY + 1
						sctxRef.WaterHeight = waterHeight
						if old != StateNetherrack {
							continue
						}
						if state, ok := rules.Apply(sctxRef); ok {
							colRef[y] = state
						}
					}
				}
				if colOpt != colRef {
					for y := 0; y < netherHeight; y++ {
						if colOpt[y] != colRef[y] {
							t.Fatalf("Nether surface mismatch at (%d,%d,%d) biome=%s: got %d (%s), want %d (%s)",
								wx, y, wz, bName, colOpt[y], BlockName(colOpt[y]), colRef[y], BlockName(colRef[y]))
						}
					}
				}
			}
		}
		worldgen.ReleaseSurfaceContext(sctxOpt)
		worldgen.ReleaseSurfaceContext(sctxRef)
		releaseNetherZoomedBiomes(zoomed)
	}

	// 3. End unpruned full-33-level reference vs optimized EndBaseTerrain & EndFirstOccupiedHeight.
	eb := loadEndBlocks()
	endCheckCoords := [][2]int32{{0, 0}, {30, 0}, {65, 10}, {65, 8}, {65, 0}, {65, 7}}
	for _, cc := range endCheckCoords {
		gotChunk := generateEndBaseTerrain(eOD, seed, cc[0], cc[1]).c
		baseX, baseZ := int(cc[0])*16, int(cc[1])*16
		var refGrid endCornerGrid
		for ix := 0; ix <= endCellsXZ; ix++ {
			for iz := 0; iz <= endCellsXZ; iz++ {
				for iy := 0; iy <= endCellsY; iy++ {
					refGrid[ix][iz][iy] = eOD.Interpolated[0].Inner.Compute(worldgen.FunctionContext{
						X: float64(baseX + ix*endCellWidth),
						Y: float64(endMinY + iy*endCellHeight),
						Z: float64(baseZ + iz*endCellWidth),
					})
				}
			}
		}
		refChunk := NewDimensionChunk(cc[0], cc[1], gotChunk.biome, EndDimensionType)
		refGrids := []endCornerGrid{refGrid}
		var interp [1]float64
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				fillEndChunkColumn(refChunk, eOD, refGrids, interp[:], baseX+lx, baseZ+lz, lx, lz, eb.endStone)
			}
		}
		assertChunksIdentical(t, "EndBaseRef", gotChunk, refChunk)

		// Also verify EndFirstOccupiedHeight against refChunk for sampled columns.
		for lx := 0; lx < 16; lx += 5 {
			for lz := 0; lz < 16; lz += 5 {
				wantTop := endMinY - 1
				for y := endHeight - 1; y >= endMinY; y-- {
					if refChunk.GetBlock(lx, y, lz) != StateAir {
						wantTop = y
						break
					}
				}
				if gotTop := EndFirstOccupiedHeight(eOD, baseX+lx, baseZ+lz); gotTop != wantTop {
					t.Fatalf("EndFirstOccupiedHeight(%d,%d) = %d, want %d", baseX+lx, baseZ+lz, gotTop, wantTop)
				}
			}
		}
	}
}

// TestNetherAndEndConcurrentDeterminism verifies under -race that multiple
// goroutines concurrently generating the same Nether and End chunks (both base
// terrain and full chunks) produce byte-identical sections, 3D biomes, and
// heightmaps with zero cross-goroutine pool/cache corruption.
func TestNetherAndEndConcurrentDeterminism(t *testing.T) {
	const seed int64 = 12345
	nOD, nCarver, nSets := netherGeneratorInputs(seed)
	nGen := NewNetherGenerator(seed)
	eOD, _ := endGeneratorInputs(seed)
	eGen := NewEndGenerator(seed)

	nCoords := [][2]int32{
		{0, 0},
		{-22, 8},
		{-16, 16},
		{-32, -32},
	}
	eCoords := [][2]int32{
		{0, 0},
		{2, 0},
		{30, 0},
		{65, 10},
		{65, 7},
	}

	refNetherBase := make([]*Chunk, len(nCoords))
	refNetherFull := make([]*Chunk, len(nCoords))
	for i, c := range nCoords {
		refNetherBase[i] = generateNetherBaseTerrainWithSets(nOD, nCarver, nSets, seed, c[0], c[1]).c
		refNetherFull[i] = nGen(c[0], c[1])
	}
	refEndBase := make([]*Chunk, len(eCoords))
	refEndFull := make([]*Chunk, len(eCoords))
	for i, c := range eCoords {
		refEndBase[i] = generateEndBaseTerrain(eOD, seed, c[0], c[1]).c
		refEndFull[i] = eGen(c[0], c[1])
	}

	const workers = 4
	type result struct {
		label string
		got   *Chunk
		want  *Chunk
	}
	results := make(chan result, workers*(len(nCoords)+len(eCoords))*2)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i, c := range nCoords {
				results <- result{
					"nether-base",
					generateNetherBaseTerrainWithSets(nOD, nCarver, nSets, seed, c[0], c[1]).c,
					refNetherBase[i],
				}
				results <- result{
					"nether-full",
					nGen(c[0], c[1]),
					refNetherFull[i],
				}
			}
			for i, c := range eCoords {
				results <- result{
					"end-base",
					generateEndBaseTerrain(eOD, seed, c[0], c[1]).c,
					refEndBase[i],
				}
				results <- result{
					"end-full",
					eGen(c[0], c[1]),
					refEndFull[i],
				}
			}
		}()
	}
	wg.Wait()
	close(results)

	for item := range results {
		assertChunksIdentical(t, item.label, item.got, item.want)
	}
}
