package world

import (
	"math"

	"regionio/internal/worldgen"
)

func netherChunkHasBiome(biomeName *[16][16]string, target string) bool {
	if biomeName == nil {
		return false
	}
	for lx := 0; lx < 16; lx += 4 {
		for lz := 0; lz < 16; lz += 4 {
			if biomeName[lx][lz] == target {
				return true
			}
		}
	}
	return false
}

func isValidNetherSpringRock(st uint16) bool {
	return st == StateNetherrack || st == StateSoulSand || st == StateGravel || st == StateMagmaBlock || st == StateBlackstone
}

// PlaceNetherSpring implements SpringFeature.place for Nether lava springs:
//   - closed == false (spring_open / spring_delta): requires 4 rock neighbors and 1 air neighbor among {W,E,N,S,D}
//   - closed == true (spring_closed / spring_closed_double): requires 5 rock neighbors and 0 air neighbors among {W,E,N,S,D}
func PlaceNetherSpring(c *Chunk, x, y, z int, closed bool) bool {
	return placeNetherSpringRegion(singleChunkNetherRegion(c), x, y, z, closed)
}

func placeNetherSpringRegion(reg *netherRegion, x, y, z int, closed bool) bool {
	if !isValidNetherSpringRock(reg.getBlock(x, y+1, z)) {
		return false
	}
	self := reg.getBlock(x, y, z)
	if !isNetherAir(self) && !isValidNetherSpringRock(self) {
		return false
	}
	rock, holes := 0, 0
	for _, off := range [5][3]int{{-1, 0, 0}, {1, 0, 0}, {0, 0, -1}, {0, 0, 1}, {0, -1, 0}} {
		st := reg.getBlock(x+off[0], y+off[1], z+off[2])
		if isValidNetherSpringRock(st) {
			rock++
		} else if isNetherAir(st) {
			holes++
		}
	}
	wantRock, wantHoles := 4, 1
	if closed {
		wantRock, wantHoles = 5, 0
	}
	if rock != wantRock || holes != wantHoles {
		return false
	}
	reg.setBlock(x, y, z, StateLava)
	return true
}

// PlaceNetherMushroomPatch implements RandomPatchFeature (tries=64, xzSpread=7, ySpread=3)
// for brown_mushroom_nether and red_mushroom_nether.
func PlaceNetherMushroomPatch(c *Chunk, x, y, z int, r worldgen.RandomSource, mushroomState uint16) bool {
	return placeNetherMushroomPatchRegion(singleChunkNetherRegion(c), x, y, z, r, mushroomState)
}

func placeNetherMushroomPatchRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, mushroomState uint16) bool {
	placed := false
	for i := 0; i < 64; i++ {
		px := x + int(r.NextIntN(8)) - int(r.NextIntN(8))
		py := y + int(r.NextIntN(4)) - int(r.NextIntN(4))
		pz := z + int(r.NextIntN(8)) - int(r.NextIntN(8))
		if !isNetherAir(reg.getBlock(px, py, pz)) {
			continue
		}
		below := reg.getBlock(px, py-1, pz)
		if below == StateNetherrack || below == StateSoulSoil || below == StateCrimsonNylium || below == StateWarpedNylium || below == StateBasalt || below == StateBlackstone {
			reg.setBlock(px, py, pz, mushroomState)
			placed = true
		}
	}
	return placed
}

func isNetherLayerEmpty(st uint16) bool {
	return isNetherAir(st) || st == StateWater || st == StateLava
}

// findNetherOnGroundY ports CountOnEveryLayerPlacement.findOnGroundYPosition.
func findNetherOnGroundY(reg *netherRegion, x, z, targetLayer int) (int, bool) {
	above := StateAir
	currentLayer := 0
	for y := netherHeight; y >= netherMinY+1; y-- {
		below := reg.getBlock(x, y-1, z)
		if !isNetherLayerEmpty(below) && isNetherLayerEmpty(above) && below != StateBedrock {
			if currentLayer == targetLayer {
				return y, true
			}
			currentLayer++
		}
		above = below
	}
	return 0, false
}

func netherCountOnEveryLayer(reg *netherRegion, baseX, baseZ, count int, r worldgen.RandomSource, biomeName *[16][16]string, wantBiome string, fn func(ox, oy, oz int)) {
	for targetLayer := 0; ; targetLayer++ {
		foundAny := false
		for i := 0; i < count; i++ {
			ox := baseX + int(r.NextIntN(16))
			oz := baseZ + int(r.NextIntN(16))
			oy, ok := findNetherOnGroundY(reg, ox, oz, targetLayer)
			if !ok {
				continue
			}
			foundAny = true
			if wantBiome == "" || (biomeName != nil && biomeName[ox&15][oz&15] == wantBiome) {
				fn(ox, oy, oz)
			}
		}
		if !foundAny {
			break
		}
	}
}

func decorateNether(c *Chunk, od *worldgen.OverworldDensity, sets *worldgen.StructureSets, cx, cz int32, seed int64, biomeName *[16][16]string) {
	PlaceNetherStructuresInChunk(c, od, sets, seed, cx, cz)
	decorateNetherRegionSource(singleChunkNetherRegion(c), cx, cz, seed, biomeName)
}

func decorateNetherRegionSource(reg *netherRegion, cx, cz int32, seed int64, biomeName *[16][16]string) {
	if biomeName == nil {
		return
	}
	baseX, baseZ := int(cx)*16, int(cz)*16
	nb := loadNetherBlocks()
	r, decSeed := worldgen.DecorationRandom(seed, int(cx), int(cz))

	hasBasaltDeltas := netherChunkHasBiome(biomeName, "minecraft:basalt_deltas")
	hasSoulSandValley := netherChunkHasBiome(biomeName, "minecraft:soul_sand_valley")
	hasCrimsonForest := netherChunkHasBiome(biomeName, "minecraft:crimson_forest")
	hasWarpedForest := netherChunkHasBiome(biomeName, "minecraft:warped_forest")

	// 1. Biome-specific terrain features (stage 2 basalt_pillar; stage 4 delta & basalt columns; stage 7 blobs).
	if hasBasaltDeltas {
		// delta: stage 4 index 0, count_on_every_layer = 40
		r.SetFeatureSeed(decSeed, 0, 4)
		netherCountOnEveryLayer(reg, baseX, baseZ, 40, r, biomeName, "minecraft:basalt_deltas", func(ox, oy, oz int) {
			placeDeltaFeatureRegion(reg, ox, oy, oz, r, StateLava, StateMagmaBlock, 3, 7, 0, 2)
		})
		// small_basalt_columns: stage 4 index 1, count_on_every_layer = 4, reach = 1, height = 1..4
		r.SetFeatureSeed(decSeed, 1, 4)
		netherCountOnEveryLayer(reg, baseX, baseZ, 4, r, biomeName, "minecraft:basalt_deltas", func(ox, oy, oz int) {
			placeBasaltColumnsRegion(reg, ox, oy, oz, r, 1, 1, 1, 4)
		})
		// large_basalt_columns: stage 4 index 2, count_on_every_layer = 2, reach = 2..3, height = 5..10
		r.SetFeatureSeed(decSeed, 2, 4)
		netherCountOnEveryLayer(reg, baseX, baseZ, 2, r, biomeName, "minecraft:basalt_deltas", func(ox, oy, oz int) {
			placeBasaltColumnsRegion(reg, ox, oy, oz, r, 2, 3, 5, 10)
		})
		// basalt_blobs: stage 7 index 0, count = 75, y = 0..127
		r.SetFeatureSeed(decSeed, 0, 7)
		for i := 0; i < 75; i++ {
			ox := baseX + int(r.NextIntN(16))
			oy := int(r.NextIntN(128))
			oz := baseZ + int(r.NextIntN(16))
			if biomeName[ox&15][oz&15] == "minecraft:basalt_deltas" {
				placeReplaceBlobsRegion(reg, ox, oy, oz, r, StateNetherrack, StateBasalt, 3, 7)
			}
		}
		// blackstone_blobs: stage 7 index 1, count = 25, y = 0..127
		r.SetFeatureSeed(decSeed, 1, 7)
		for i := 0; i < 25; i++ {
			ox := baseX + int(r.NextIntN(16))
			oy := int(r.NextIntN(128))
			oz := baseZ + int(r.NextIntN(16))
			if biomeName[ox&15][oz&15] == "minecraft:basalt_deltas" {
				placeReplaceBlobsRegion(reg, ox, oy, oz, r, StateNetherrack, StateBlackstone, 3, 7)
			}
		}
	}
	if hasSoulSandValley {
		// basalt_pillar: stage 2 index 0, count = 10, y = 0..127
		r.SetFeatureSeed(decSeed, 0, 2)
		for i := 0; i < 10; i++ {
			ox := baseX + int(r.NextIntN(16))
			oy := int(r.NextIntN(128))
			oz := baseZ + int(r.NextIntN(16))
			if biomeName[ox&15][oz&15] == "minecraft:soul_sand_valley" {
				placeBasaltPillarRegion(reg, ox, oy, oz, r)
			}
		}
		// patch_crimson_roots: stage 7 index 5, y = 0..127, 96 tries with xz_spread=7, y_spread=3.
		r.SetFeatureSeed(decSeed, 5, 7)
		{
			ox := baseX + int(r.NextIntN(16))
			oy := int(r.NextIntN(128))
			oz := baseZ + int(r.NextIntN(16))
			if biomeName[ox&15][oz&15] == "minecraft:soul_sand_valley" {
				placeNetherCrimsonRootsPatchRegion(reg, ox, oy, oz, r, nb.crimsonRoots)
			}
		}
		// ore_soul_sand: stage 7 index 8, count = 12, y = 0..31, size = 12
		r.SetFeatureSeed(decSeed, 8, 7)
		placeNetherOreVeinForBiomeRegion(reg, r, baseX, baseZ, StateSoulSand, 12, 0, 31, 12, biomeName, "minecraft:soul_sand_valley", false)
	}

	// 2. Stage 7 ceiling glowstone clusters (glowstone_extra + glowstone).
	r.SetFeatureSeed(decSeed, 3, 7)
	extraGlow := int(r.NextIntN(int32(r.NextIntN(10) + 1)))
	for i := 0; i < extraGlow; i++ {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(120)) + 4
		oz := baseZ + int(r.NextIntN(16))
		placeGlowstoneBlobRegion(reg, ox, oy, oz, r)
	}
	r.SetFeatureSeed(decSeed, 4, 7)
	for i := 0; i < 10; i++ {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(128))
		oz := baseZ + int(r.NextIntN(16))
		placeGlowstoneBlobRegion(reg, ox, oy, oz, r)
	}

	// 3. Stage 7 Nether ores (ellipsoid OreFeature for quartz, gold, magma, gravel, blackstone;
	// ScatteredOreFeature for ancient debris; 2x gold/quartz in basalt_deltas).
	r.SetFeatureSeed(decSeed, 12, 7)
	placeNetherOreVeinRegion(reg, r, baseX, baseZ, nb.quartzOre, 16, 10, 117, 14, biomeName, false)
	r.SetFeatureSeed(decSeed, 11, 7)
	placeNetherOreVeinRegion(reg, r, baseX, baseZ, nb.goldOre, 10, 10, 117, 10, biomeName, false)
	if hasBasaltDeltas {
		// ore_quartz_deltas (32) and ore_gold_deltas (20) add +16 quartz and +10 gold veins in basalt_deltas.
		r.SetFeatureSeed(decSeed, 13, 7)
		placeNetherOreVeinRegion(reg, r, baseX, baseZ, nb.quartzOre, 16, 10, 117, 14, biomeName, true)
		r.SetFeatureSeed(decSeed, 14, 7)
		placeNetherOreVeinRegion(reg, r, baseX, baseZ, nb.goldOre, 10, 10, 117, 10, biomeName, true)
	}
	r.SetFeatureSeed(decSeed, 7, 7)
	placeNetherOreVeinRegion(reg, r, baseX, baseZ, StateMagmaBlock, 4, 27, 36, 33, biomeName, false)
	r.SetFeatureSeed(decSeed, 9, 7)
	placeNetherOreVeinForBiomeRegion(reg, r, baseX, baseZ, StateGravel, 2, 5, 41, 33, biomeName, "minecraft:basalt_deltas", true)
	r.SetFeatureSeed(decSeed, 10, 7)
	placeNetherOreVeinForBiomeRegion(reg, r, baseX, baseZ, StateBlackstone, 2, 5, 31, 33, biomeName, "minecraft:basalt_deltas", true)
	// Ancient debris: 1 large scattered vein (size 3) in trapezoid [8..24] and 1 small scattered vein (size 2) in uniform [8..119].
	r.SetFeatureSeed(decSeed, 15, 7)
	placeNetherScatteredOreRegion(reg, r, baseX, baseZ, nb.ancientDebris, 1, 8, 24, 3, true)
	r.SetFeatureSeed(decSeed, 16, 7)
	placeNetherScatteredOreRegion(reg, r, baseX, baseZ, nb.ancientDebris, 1, 8, 119, 2, false)

	// 4. Stage 9 Crimson & Warped forest fungi, vegetation, and vines (with per-position biome checks).
	if hasCrimsonForest {
		r.SetFeatureSeed(decSeed, 3, 9)
		for i := 0; i < 10; i++ {
			ox := baseX + int(r.NextIntN(16))
			oy := int(r.NextIntN(128))
			oz := baseZ + int(r.NextIntN(16))
			if biomeName[ox&15][oz&15] == "minecraft:crimson_forest" {
				placeWeepingVinesRegion(reg, ox, oy, oz, r)
			}
		}
		r.SetFeatureSeed(decSeed, 4, 9)
		netherCountOnEveryLayer(reg, baseX, baseZ, 8, r, biomeName, "minecraft:crimson_forest", func(ox, oy, oz int) {
			placeHugeFungusRegion(reg, ox, oy, oz, r, true)
		})
		r.SetFeatureSeed(decSeed, 5, 9)
		netherCountOnEveryLayer(reg, baseX, baseZ, 6, r, biomeName, "minecraft:crimson_forest", func(ox, oy, oz int) {
			placeNetherForestVegetationRegion(reg, ox, oy, oz, r, true, 8, 4)
		})
	}
	if hasWarpedForest {
		r.SetFeatureSeed(decSeed, 6, 9)
		netherCountOnEveryLayer(reg, baseX, baseZ, 8, r, biomeName, "minecraft:warped_forest", func(ox, oy, oz int) {
			placeHugeFungusRegion(reg, ox, oy, oz, r, false)
		})
		r.SetFeatureSeed(decSeed, 7, 9)
		netherCountOnEveryLayer(reg, baseX, baseZ, 5, r, biomeName, "minecraft:warped_forest", func(ox, oy, oz int) {
			placeNetherForestVegetationRegion(reg, ox, oy, oz, r, false, 8, 4)
		})
		r.SetFeatureSeed(decSeed, 8, 9)
		netherCountOnEveryLayer(reg, baseX, baseZ, 4, r, biomeName, "minecraft:warped_forest", func(ox, oy, oz int) {
			placeNetherSproutsRegion(reg, ox, oy, oz, r, 8, 4)
		})
		r.SetFeatureSeed(decSeed, 9, 9)
		for i := 0; i < 10; i++ {
			ox := baseX + int(r.NextIntN(16))
			oy := int(r.NextIntN(128))
			oz := baseZ + int(r.NextIntN(16))
			if biomeName[ox&15][oz&15] == "minecraft:warped_forest" {
				placeTwistingVinesRegion(reg, ox, oy, oz, r, 8, 4, 8)
			}
		}
	}

	// 5. Nether lava springs (spring_open, spring_closed, spring_lava) and Nether mushrooms.
	openSpringCount, closedSpringCount := 8, 16
	if hasBasaltDeltas {
		openSpringCount, closedSpringCount = 16, 32
	}
	r.SetFeatureSeed(decSeed, 2, 7)
	for i := 0; i < openSpringCount; i++ {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(120)) + 4
		oz := baseZ + int(r.NextIntN(16))
		placeNetherSpringRegion(reg, ox, oy, oz, false)
	}
	r.SetFeatureSeed(decSeed, 6, 7)
	for i := 0; i < closedSpringCount; i++ {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(108)) + 10
		oz := baseZ + int(r.NextIntN(16))
		placeNetherSpringRegion(reg, ox, oy, oz, true)
	}
	// Step 9 spring_lava (count = 20, very_biased_to_bottom in [0..119], inner = 8).
	r.SetFeatureSeed(decSeed, 0, 9)
	for i := 0; i < 20; i++ {
		ox := baseX + int(r.NextIntN(16))
		inner := int(r.NextIntN(112)) + 8
		mid := int(r.NextIntN(int32(inner))) + 8
		oy := int(r.NextIntN(int32(mid)))
		oz := baseZ + int(r.NextIntN(16))
		if biomeName[ox&15][oz&15] != "minecraft:basalt_deltas" {
			placeNetherSpringRegion(reg, ox, oy, oz, false)
		}
	}
	r.SetFeatureSeed(decSeed, 1, 9)
	if r.NextIntN(2) == 0 {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(128))
		oz := baseZ + int(r.NextIntN(16))
		placeNetherMushroomPatchRegion(reg, ox, oy, oz, r, nb.brownMushroom)
	}
	r.SetFeatureSeed(decSeed, 2, 9)
	if r.NextIntN(2) == 0 {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(128))
		oz := baseZ + int(r.NextIntN(16))
		placeNetherMushroomPatchRegion(reg, ox, oy, oz, r, nb.redMushroom)
	}

	// 6. Stage 7 fire and soul fire patches (placed_feature/patch_fire.json & patch_soul_fire.json:
	// count = 0..5, y = 4..123, 96 tries with trapezoid xz_spread=7, y_spread=3).
	r.SetFeatureSeed(decSeed, 17, 7)
	firePatchCount := int(r.NextIntN(6))
	for i := 0; i < firePatchCount; i++ {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(120)) + 4
		oz := baseZ + int(r.NextIntN(16))
		placeNetherFirePatchRegion(reg, ox, oy, oz, r, nb.fire, nb.soulFire, biomeName[ox&15][oz&15] != "minecraft:crimson_forest")
	}
}

func placeNetherCrimsonRootsPatchRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, rootsState uint16) bool {
	placed := false
	for i := 0; i < 96; i++ {
		px := x + int(r.NextIntN(8)) - int(r.NextIntN(8))
		py := y + int(r.NextIntN(4)) - int(r.NextIntN(4))
		pz := z + int(r.NextIntN(8)) - int(r.NextIntN(8))
		if py <= netherMinY || py >= netherHeight || !isNetherAir(reg.getBlock(px, py, pz)) {
			continue
		}
		below := reg.getBlock(px, py-1, pz)
		if below == StateSoulSoil || below == StateSoulSand || below == StateNetherrack || below == StateCrimsonNylium || below == StateWarpedNylium {
			reg.setBlock(px, py, pz, rootsState)
			placed = true
		}
	}
	return placed
}

func placeNetherFirePatchRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, fireState, soulFireState uint16, allowSoulFire bool) bool {
	placed := false
	for i := 0; i < 96; i++ {
		px := x + int(r.NextIntN(8)) - int(r.NextIntN(8))
		py := y + int(r.NextIntN(4)) - int(r.NextIntN(4))
		pz := z + int(r.NextIntN(8)) - int(r.NextIntN(8))
		if py <= netherMinY || py >= netherHeight || !isNetherAir(reg.getBlock(px, py, pz)) {
			continue
		}
		below := reg.getBlock(px, py-1, pz)
		if below == StateNetherrack || below == StateMagmaBlock {
			reg.setBlock(px, py, pz, fireState)
			placed = true
		} else if allowSoulFire && (below == StateSoulSoil || below == StateSoulSand) {
			reg.setBlock(px, py, pz, soulFireState)
			placed = true
		}
	}
	return placed
}

func placeNetherOreVeinRegion(reg *netherRegion, r worldgen.RandomSource, baseX, baseZ int, oreState uint16, count, minY, maxY, size int, biomeName *[16][16]string, onlyDeltas bool) {
	want := ""
	if onlyDeltas {
		want = "minecraft:basalt_deltas"
	}
	placeNetherOreVeinForBiomeRegion(reg, r, baseX, baseZ, oreState, count, minY, maxY, size, biomeName, want, false)
}

func placeNetherOreVeinForBiomeRegion(reg *netherRegion, r worldgen.RandomSource, baseX, baseZ int, oreState uint16, count, minY, maxY, size int, biomeName *[16][16]string, filterBiome string, exclude bool) {
	var sphereBuf [64]oreSphere
	for i := 0; i < count; i++ {
		ox := baseX + int(r.NextIntN(16))
		oy := sampleUniformInt(r, minY, maxY)
		oz := baseZ + int(r.NextIntN(16))
		if filterBiome != "" {
			match := biomeName != nil && biomeName[ox&15][oz&15] == filterBiome
			if (!exclude && !match) || (exclude && match) {
				continue
			}
		}
		setup := drawOreVeinSetup(r, ox, oy, oz, size)
		spheres := buildOreSpheresInto(r, setup, sphereBuf[:0])
		walkOreBlocks(spheres, func(px, py, pz int) {
			if py < netherMinY || py >= netherHeight {
				return
			}
			cur := reg.getBlock(px, py, pz)
			if cur == StateNetherrack {
				reg.setBlock(px, py, pz, oreState)
			}
		})
	}
}

func placeNetherScatteredOreRegion(reg *netherRegion, r worldgen.RandomSource, baseX, baseZ int, oreState uint16, count, minY, maxY, size int, trapezoid bool) {
	for i := 0; i < count; i++ {
		ox := baseX + int(r.NextIntN(16))
		var oy int
		if trapezoid && maxY > minY {
			span := maxY - minY
			half := span / 2
			rem := span - half
			oy = sampleUniformInt(r, 0, rem) + sampleUniformInt(r, 0, half) + minY
		} else {
			oy = sampleUniformInt(r, minY, maxY)
		}
		oz := baseZ + int(r.NextIntN(16))
		n := int(r.NextIntN(int32(size + 1)))
		for j := 0; j < n; j++ {
			dist := min(j, 7)
			dx := int(math.Round(float64((r.NextFloat() - r.NextFloat()) * float32(dist))))
			dy := int(math.Round(float64((r.NextFloat() - r.NextFloat()) * float32(dist))))
			dz := int(math.Round(float64((r.NextFloat() - r.NextFloat()) * float32(dist))))
			px, py, pz := ox+dx, oy+dy, oz+dz
			cur := reg.getBlock(px, py, pz)
			if cur != StateNetherrack && cur != StateBasalt && cur != StateBlackstone {
				continue
			}
			if isNetherAir(reg.getBlock(px+1, py, pz)) ||
				isNetherAir(reg.getBlock(px-1, py, pz)) ||
				isNetherAir(reg.getBlock(px, py+1, pz)) ||
				isNetherAir(reg.getBlock(px, py-1, pz)) ||
				isNetherAir(reg.getBlock(px, py, pz+1)) ||
				isNetherAir(reg.getBlock(px, py, pz-1)) {
				continue
			}
			reg.setBlock(px, py, pz, oreState)
		}
	}
}

func extractNetherChunkBiomes(c *Chunk, od *worldgen.OverworldDensity) *[16][16]string {
	var grid [16][16]string
	if c == nil {
		return &grid
	}
	baseX, baseZ := int(c.X)*16, int(c.Z)*16
	netherBiomes := worldgen.NetherBiomeTable()
	for bx := 0; bx < biomeCellsXZ; bx++ {
		lx0 := bx * biomeCellSize
		for bz := 0; bz < biomeCellsXZ; bz++ {
			lz0 := bz * biomeCellSize
			name := biomeNameByID(c.GetBiome(lx0, NetherLavaSeaLevel, lz0))
			if name == "" && od != nil {
				s2D := worldgen.SampleColumn2D(od, od.SeaLevel, baseX+lx0, baseZ+lz0)
				name = netherBiomes.FindBiome(
					worldgen.NewTargetPoint(s2D.Temperature, s2D.Humidity,
						s2D.Continentalness, s2D.Erosion, s2D.Weirdness, 0))
			}
			if name == "" {
				name = "minecraft:nether_wastes"
			}
			for dx := 0; dx < biomeCellSize; dx++ {
				for dz := 0; dz < biomeCellSize; dz++ {
					grid[lx0+dx][lz0+dz] = name
				}
			}
		}
	}
	return &grid
}
