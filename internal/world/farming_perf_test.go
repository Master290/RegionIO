package world

import (
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// buildRealisticOverworldBenchCache constructs a deterministic grid of
// (2*radius+1)^2 chunks populated with realistic Overworld block distributions
// (bedrock, deepslate, stone, ores, dirt, grass_block, water, oak logs/leaves,
// farmland, mixed crops, snow, ice, copper, sand, gravel, and air) with
// materialized lighting ready, mirroring a live 20-TPS server.
func buildRealisticOverworldBenchCache(b *testing.B, radius int32) *Cache {
	b.Helper()

	deepslate, _ := nameToStateID("minecraft:deepslate", nil)
	granite, _ := nameToStateID("minecraft:granite", nil)
	ironOre, _ := nameToStateID("minecraft:iron_ore", nil)
	coalOre, _ := nameToStateID("minecraft:coal_ore", nil)
	oakLeafNear, _ := nameToStateID("minecraft:oak_leaves", map[string]string{"distance": "2", "persistent": "false", "waterlogged": "false"})
	oakLeafFar, _ := nameToStateID("minecraft:oak_leaves", map[string]string{"distance": "7", "persistent": "false", "waterlogged": "false"})
	wetFarmland, _ := nameToStateID("minecraft:farmland", map[string]string{"moisture": "7"})
	dryFarmland, _ := nameToStateID("minecraft:farmland", map[string]string{"moisture": "0"})
	wheat0, _ := nameToStateID("minecraft:wheat", map[string]string{"age": "0"})
	carrots2, _ := nameToStateID("minecraft:carrots", map[string]string{"age": "2"})
	potatoes3, _ := nameToStateID("minecraft:potatoes", map[string]string{"age": "3"})
	beetroots1, _ := nameToStateID("minecraft:beetroots", map[string]string{"age": "1"})
	sugarCane0, _ := nameToStateID("minecraft:sugar_cane", map[string]string{"age": "0"})
	snowLayer1, _ := nameToStateID("minecraft:snow", map[string]string{"layers": "1"})
	copperBlock, _ := nameToStateID("minecraft:copper_block", nil)
	shortGrass, _ := nameToStateID("minecraft:short_grass", nil)

	gen := func(cx, cz int32) *Chunk {
		ch := NewChunk(cx, cz, BiomePlains)
		// Outer halo beyond active radius stays plain stone/air so border
		// neighbor queries do not cause unbounded chunk generation across b.N.
		if cx < -radius || cx > radius || cz < -radius || cz > radius {
			for lx := 0; lx < 16; lx++ {
				for lz := 0; lz < 16; lz++ {
					ch.setBlockRaw(lx, MinY, lz, StateBedrock)
					for y := MinY + 1; y < 64; y++ {
						ch.setBlockRaw(lx, y, lz, StateStone)
					}
				}
			}
			return ch
		}
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				ch.setBlockRaw(lx, MinY, lz, StateBedrock)
				for y := MinY + 1; y < 0; y++ {
					st := deepslate
					if (lx+lz+y)&15 == 0 {
						st = ironOre
					}
					ch.setBlockRaw(lx, y, lz, st)
				}
				for y := 0; y < 60; y++ {
					st := StateStone
					switch (lx*3 + lz*5 + y) & 15 {
					case 0:
						st = granite
					case 1:
						st = coalOre
					case 2:
						st = StateGravel
					}
					ch.setBlockRaw(lx, y, lz, st)
				}
				for y := 60; y < 63; y++ {
					ch.setBlockRaw(lx, y, lz, StateDirt)
				}
				// Surface variety: grass, water pond, farmland + crops, trees, snow, copper.
				switch {
				case lx == 7 && lz == 7:
					ch.setBlockRaw(lx, 63, lz, StateWater)
				case lx >= 4 && lx <= 10 && lz >= 4 && lz <= 10:
					if (lx+lz)&3 == 0 {
						ch.setBlockRaw(lx, 63, lz, dryFarmland)
					} else {
						ch.setBlockRaw(lx, 63, lz, wetFarmland)
					}
					switch (lx + lz) & 3 {
					case 0:
						ch.setBlockRaw(lx, 64, lz, wheat0)
					case 1:
						ch.setBlockRaw(lx, 64, lz, carrots2)
					case 2:
						ch.setBlockRaw(lx, 64, lz, potatoes3)
					default:
						ch.setBlockRaw(lx, 64, lz, beetroots1)
					}
				case lx == 8 && lz == 7:
					ch.setBlockRaw(lx, 63, lz, StateSand)
					ch.setBlockRaw(lx, 64, lz, sugarCane0)
				case lx <= 2 && lz <= 2:
					ch.setBlockRaw(lx, 63, lz, StateGrass)
					ch.setBlockRaw(lx, 64, lz, snowLayer1)
				case lx == 15 && lz == 15:
					ch.setBlockRaw(lx, 63, lz, copperBlock)
				default:
					ch.setBlockRaw(lx, 63, lz, StateGrass)
					if (lx+lz)&3 == 0 {
						ch.setBlockRaw(lx, 64, lz, shortGrass)
					}
				}
			}
		}
		// Add a small oak canopy in the corner (leaves distance=2 and a couple distance=7).
		for ty := 64; ty <= 68; ty++ {
			ch.setBlockRaw(13, ty, 13, StateOakLog)
		}
		for ly := 66; ly <= 69; ly++ {
			for dx := -2; dx <= 2; dx++ {
				for dz := -2; dz <= 2; dz++ {
					lx, lz := 13+dx, 13+dz
					if lx < 0 || lx >= 16 || lz < 0 || lz >= 16 {
						continue
					}
					if lx == 13 && lz == 13 && ly <= 68 {
						continue
					}
					leaf := oakLeafNear
					if dx == -2 && dz == -2 {
						leaf = oakLeafFar
					}
					ch.setBlockRaw(lx, ly, lz, leaf)
				}
			}
		}
		return ch
	}

	c := NewCache(256, gen)
	// Preload active (2*radius+1)^2 chunks plus a 1-chunk halo so lighting and
	// neighbor reads stay within the fixed loaded set across all iterations.
	for cx := -radius - 1; cx <= radius+1; cx++ {
		for cz := -radius - 1; cz <= radius+1; cz++ {
			_ = c.chunkAt(cx, cz)
		}
	}
	for cx := -radius; cx <= radius; cx++ {
		for cz := -radius; cz <= radius; cz++ {
			ch := c.chunkAt(cx, cz)
			_ = c.ensureLight(ch)
		}
	}
	c.SetRandomTickSpeed(DefaultRandomTickSpeed)
	c.SetRandomTickSeed(0x5DEECE66D)
	return c
}

func BenchmarkRandomTickOverworldChunks(b *testing.B) {
	// 9x9 = 81 loaded chunks around a player at default randomTickSpeed=3.
	c := buildRealisticOverworldBenchCache(b, 4)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = c.RandomTickLoadedChunks()
	}
}

func BenchmarkRandomTickCropField(b *testing.B) {
	c := NewCache(256, GenerateFlat)
	wetFarmland, _ := nameToStateID("minecraft:farmland", map[string]string{"moisture": "7"})
	soulSand, _ := nameToStateID("minecraft:soul_sand", nil)
	wheat0, _ := nameToStateID("minecraft:wheat", map[string]string{"age": "0"})
	carrots0, _ := nameToStateID("minecraft:carrots", map[string]string{"age": "0"})
	potatoes0, _ := nameToStateID("minecraft:potatoes", map[string]string{"age": "0"})
	beetroots0, _ := nameToStateID("minecraft:beetroots", map[string]string{"age": "0"})
	melonStem0, _ := nameToStateID("minecraft:melon_stem", map[string]string{"age": "0"})
	wart0, _ := nameToStateID("minecraft:nether_wart", map[string]string{"age": "0"})
	berry0, _ := nameToStateID("minecraft:sweet_berry_bush", map[string]string{"age": "0"})
	cane0, _ := nameToStateID("minecraft:sugar_cane", map[string]string{"age": "0"})

	y := FlatSurfaceY + 1
	crops := [8]uint16{wheat0, carrots0, potatoes0, beetroots0, melonStem0, wart0, berry0, cane0}
	var initial [16][16]uint16
	for x := 0; x < 16; x++ {
		for z := 0; z < 16; z++ {
			idx := (x + z) & 7
			st := crops[idx]
			initial[x][z] = st
			switch idx {
			case 5:
				c.SetBlock(x, FlatSurfaceY, z, soulSand)
			case 6, 7:
				c.SetBlock(x, FlatSurfaceY, z, StateGrass)
			default:
				c.SetBlock(x, FlatSurfaceY, z, wetFarmland)
			}
			c.SetBlock(x, y, z, st)
		}
	}
	// Preload neighbor chunks and materialize lighting.
	for cx := int32(-1); cx <= 1; cx++ {
		for cz := int32(-1); cz <= 1; cz++ {
			ch := c.chunkAt(cx, cz)
			_ = c.ensureLight(ch)
		}
	}
	centerChunk := c.chunkAt(0, 0)
	secIdx := (y - MinY) >> 4
	rng := rand.New(rand.NewSource(12345))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i&63 == 0 && i > 0 {
			// Reset crop states directly without invalidating chunk lighting.
			centerChunk.mu.Lock()
			sec := centerChunk.sections[secIdx]
			for x := 0; x < 16; x++ {
				for z := 0; z < 16; z++ {
					sec[blockIndex(x, y, z)] = initial[x][z]
				}
			}
			centerChunk.mu.Unlock()
		}
		for x := 0; x < 16; x++ {
			for z := 0; z < 16; z++ {
				_ = c.RandomTickBlockWithRNG(x, y, z, rng)
			}
		}
	}
}

func BenchmarkRandomTickSpreadingTurf(b *testing.B) {
	c := NewCache(256, GenerateFlat)
	snow1, _ := nameToStateID("minecraft:snow", map[string]string{"layers": "1"})
	for x := 0; x < 16; x++ {
		for z := 0; z < 16; z++ {
			if (x+z)&1 == 0 {
				c.SetBlock(x, FlatSurfaceY, z, StateDirt)
			} else if (x^z)&3 == 0 {
				c.SetBlock(x, FlatSurfaceY, z, StateMycelium)
			} else {
				c.SetBlock(x, FlatSurfaceY, z, StateGrass)
			}
			if x == 0 && z&1 == 0 {
				c.SetBlock(x, FlatSurfaceY+1, z, snow1)
			}
		}
	}
	for cx := int32(-1); cx <= 1; cx++ {
		for cz := int32(-1); cz <= 1; cz++ {
			ch := c.chunkAt(cx, cz)
			_ = c.ensureLight(ch)
		}
	}
	centerChunk := c.chunkAt(0, 0)
	secIdx := (FlatSurfaceY - MinY) >> 4
	rng := rand.New(rand.NewSource(54321))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if i&31 == 0 && i > 0 {
			centerChunk.mu.Lock()
			sec := centerChunk.sections[secIdx]
			for x := 0; x < 16; x++ {
				for z := 0; z < 16; z++ {
					if (x+z)&1 == 0 {
						sec[blockIndex(x, FlatSurfaceY, z)] = StateDirt
					}
				}
			}
			centerChunk.mu.Unlock()
		}
		for x := 0; x < 16; x++ {
			for z := 0; z < 16; z++ {
				if (x+z)&1 != 0 {
					_ = c.RandomTickBlockWithRNG(x, FlatSurfaceY, z, rng)
				}
			}
		}
	}
}

func BenchmarkRandomTickFarmlandHydration(b *testing.B) {
	c := NewCache(256, GenerateFlat)
	wetFarmland, _ := nameToStateID("minecraft:farmland", map[string]string{"moisture": "7"})
	dryFarmland, _ := nameToStateID("minecraft:farmland", map[string]string{"moisture": "0"})
	wheat0, _ := nameToStateID("minecraft:wheat", map[string]string{"age": "0"})

	// Hydrated farm around (8, FlatSurfaceY, 8) water source; dry farm at (40, FlatSurfaceY, 8).
	c.SetBlock(8, FlatSurfaceY, 8, StateWater)
	for dx := -4; dx <= 4; dx++ {
		for dz := -4; dz <= 4; dz++ {
			if dx == 0 && dz == 0 {
				continue
			}
			c.SetBlock(8+dx, FlatSurfaceY, 8+dz, dryFarmland)
			c.SetBlock(8+dx, FlatSurfaceY+1, 8+dz, wheat0)
		}
	}
	for dx := -4; dx <= 4; dx++ {
		for dz := -4; dz <= 4; dz++ {
			c.SetBlock(40+dx, FlatSurfaceY, 8+dz, wetFarmland)
			c.SetBlock(40+dx, FlatSurfaceY+1, 8+dz, wheat0)
		}
	}
	for cx := int32(-1); cx <= 4; cx++ {
		for cz := int32(-1); cz <= 1; cz++ {
			ch := c.chunkAt(cx, cz)
			_ = c.ensureLight(ch)
		}
	}
	rng := rand.New(rand.NewSource(9999))

	b.Run("IsFarmlandHydrated_Dry", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = c.IsFarmlandHydrated(40, FlatSurfaceY, 8)
		}
	})
	b.Run("IsFarmlandHydrated_Wet", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = c.IsFarmlandHydrated(4, FlatSurfaceY, 4)
		}
	})
	b.Run("RandomTickFarmland_Mixed", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = c.RandomTickBlockWithRNG(4, FlatSurfaceY, 4, rng)
			_ = c.RandomTickBlockWithRNG(40, FlatSurfaceY, 8, rng)
		}
	})
}

func BenchmarkIsRandomTickableBlock(b *testing.B) {
	deepslate, _ := nameToStateID("minecraft:deepslate", nil)
	granite, _ := nameToStateID("minecraft:granite", nil)
	ironOre, _ := nameToStateID("minecraft:iron_ore", nil)
	oakLeafNear, _ := nameToStateID("minecraft:oak_leaves", map[string]string{"distance": "2", "persistent": "false", "waterlogged": "false"})
	oakLeafFar, _ := nameToStateID("minecraft:oak_leaves", map[string]string{"distance": "7", "persistent": "false", "waterlogged": "false"})
	wheat0, _ := nameToStateID("minecraft:wheat", map[string]string{"age": "0"})
	farmland7, _ := nameToStateID("minecraft:farmland", map[string]string{"moisture": "7"})
	copper, _ := nameToStateID("minecraft:copper_block", nil)
	waxedCopper, _ := nameToStateID("minecraft:waxed_copper_block", nil)
	shortGrass, _ := nameToStateID("minecraft:short_grass", nil)
	oakSapling, _ := nameToStateID("minecraft:oak_sapling", map[string]string{"stage": "0"})

	states := [16]uint16{
		StateAir, StateStone, deepslate, granite,
		ironOre, StateDirt, StateWater, StateGrass,
		oakLeafNear, oakLeafFar, wheat0, farmland7,
		copper, waxedCopper, shortGrass, oakSapling,
	}
	var sink int
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, st := range states {
			if IsRandomTickableBlock(st) {
				sink++
			}
		}
	}
	_ = sink
}

func BenchmarkCropGrowthSpeed(b *testing.B) {
	c := NewCache(256, GenerateFlat)
	wetFarmland, _ := nameToStateID("minecraft:farmland", map[string]string{"moisture": "7"})
	wheat0, _ := nameToStateID("minecraft:wheat", map[string]string{"age": "0"})
	for dx := -1; dx <= 1; dx++ {
		for dz := -1; dz <= 1; dz++ {
			c.SetBlock(8+dx, FlatSurfaceY, 8+dz, wetFarmland)
		}
	}
	c.SetBlock(8, FlatSurfaceY+1, 8, wheat0)
	c.SetBlock(7, FlatSurfaceY+1, 8, wheat0)
	c.SetBlock(9, FlatSurfaceY+1, 8, wheat0)

	var sink float64
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sink += c.CropGrowthSpeed(8, FlatSurfaceY+1, 8, "minecraft:wheat")
	}
	_ = sink
}

func BenchmarkRawBrightnessAt(b *testing.B) {
	c := NewCache(256, GenerateFlat)
	chLit := c.chunkAt(0, 0)
	_ = c.ensureLight(chLit)

	cUnlit := NewCache(256, GenerateFlat)
	_ = cUnlit.chunkAt(0, 0)
	// Place a roof over (8, FlatSurfaceY+5, 8) so the fallback scan runs in UnlitCovered.
	cUnlit.SetBlock(8, FlatSurfaceY+5, 8, StateStone)

	b.Run("LightReady", func(b *testing.B) {
		b.ReportAllocs()
		var sink int
		for i := 0; i < b.N; i++ {
			sink += c.RawBrightnessAt(8, FlatSurfaceY+1, 8)
		}
		_ = sink
	})
	b.Run("UnlitSkyOpen", func(b *testing.B) {
		b.ReportAllocs()
		var sink int
		for i := 0; i < b.N; i++ {
			sink += cUnlit.RawBrightnessAt(4, FlatSurfaceY+1, 4)
		}
		_ = sink
	})
	b.Run("UnlitCovered", func(b *testing.B) {
		b.ReportAllocs()
		var sink int
		for i := 0; i < b.N; i++ {
			sink += cUnlit.RawBrightnessAt(8, FlatSurfaceY+1, 8)
		}
		_ = sink
	})
}

// ---------------------------------------------------------------------------
// Exhaustive Table Parity, Chunk-Border Parity & Concurrent -race Tests
// ---------------------------------------------------------------------------

func refIsRandomTickableBlock(state uint16) bool {
	if state == StateAir || state == StateStone || state == StateBedrock ||
		state == StateDirt || state == StateSand || state == StateGravel ||
		state == StateWater {
		return false
	}
	if state == StateGrass || state == StateMycelium {
		return true
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	name := info.Name
	switch name {
	case "minecraft:wheat", "minecraft:carrots", "minecraft:potatoes", "minecraft:beetroots",
		"minecraft:torchflower_crop",
		"minecraft:melon_stem", "minecraft:pumpkin_stem",
		"minecraft:nether_wart", "minecraft:cocoa", "minecraft:sweet_berry_bush",
		"minecraft:farmland",
		"minecraft:sugar_cane", "minecraft:cactus",
		"minecraft:bamboo_sapling", "minecraft:bamboo",
		"minecraft:kelp",
		"minecraft:brown_mushroom", "minecraft:red_mushroom",
		"minecraft:open_eyeblossom", "minecraft:closed_eyeblossom",
		"minecraft:potted_open_eyeblossom", "minecraft:potted_closed_eyeblossom",
		"minecraft:grass_block", "minecraft:mycelium",
		"minecraft:crimson_nylium", "minecraft:warped_nylium",
		"minecraft:vine", "minecraft:cave_vines", "minecraft:weeping_vines", "minecraft:twisting_vines",
		"minecraft:azalea", "minecraft:flowering_azalea",
		"minecraft:mangrove_propagule",
		"minecraft:budding_amethyst",
		"minecraft:turtle_egg",
		"minecraft:snow", "minecraft:ice", "minecraft:frosted_ice",
		"minecraft:lava":
		return true
	case "minecraft:pitcher_crop":
		age, err := strconv.Atoi(info.Properties["age"])
		return err == nil && age < 4 && info.Properties["half"] == "lower"
	case "minecraft:chorus_flower":
		age, ok := ChorusFlowerAge(state)
		return ok && age < ChorusFlowerMaxAge
	case "minecraft:pointed_dripstone":
		return true
	}
	if strings.HasSuffix(name, "_sapling") {
		return true
	}
	if strings.HasSuffix(name, "_leaves") {
		return info.Properties["persistent"] == "false" && info.Properties["distance"] == "7"
	}
	if fam, stage, waxed, ok := ClassifyCopperBlock(state); ok {
		if waxed || stage >= CopperStageOxidized {
			return false
		}
		if fam.Kind == "copper_door" && info.Properties["half"] == "upper" {
			return false
		}
		if fam.Kind == "copper_chest" && info.Properties["type"] == "right" {
			return false
		}
		return true
	}
	return false
}

func refCanBoneMeal(state uint16) bool {
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:wheat", "minecraft:carrots", "minecraft:potatoes",
		"minecraft:melon_stem", "minecraft:pumpkin_stem":
		age, err := strconv.Atoi(info.Properties["age"])
		return err == nil && age < 7
	case "minecraft:beetroots", "minecraft:sweet_berry_bush":
		age, err := strconv.Atoi(info.Properties["age"])
		return err == nil && age < 3
	case "minecraft:torchflower_crop":
		age, err := strconv.Atoi(info.Properties["age"])
		return err == nil && age <= 1
	case "minecraft:pitcher_crop":
		age, err := strconv.Atoi(info.Properties["age"])
		return err == nil && age < 4
	case "minecraft:cocoa":
		age, err := strconv.Atoi(info.Properties["age"])
		return err == nil && age < 2
	case "minecraft:mangrove_propagule":
		if info.Properties["hanging"] == "true" {
			age, err := strconv.Atoi(info.Properties["age"])
			return err == nil && age < 4
		}
		return true
	case "minecraft:grass_block",
		"minecraft:moss_block", "minecraft:pale_moss_block",
		"minecraft:crimson_nylium", "minecraft:warped_nylium", "minecraft:netherrack",
		"minecraft:rooted_dirt",
		"minecraft:crimson_fungus", "minecraft:warped_fungus",
		"minecraft:glow_lichen", "minecraft:pale_hanging_moss",
		"minecraft:weeping_vines", "minecraft:weeping_vines_plant",
		"minecraft:twisting_vines", "minecraft:twisting_vines_plant",
		"minecraft:azalea", "minecraft:flowering_azalea",
		"minecraft:mangrove_leaves",
		"minecraft:bamboo_sapling", "minecraft:bamboo",
		"minecraft:kelp", "minecraft:kelp_plant",
		"minecraft:brown_mushroom", "minecraft:red_mushroom",
		"minecraft:short_grass", "minecraft:fern",
		"minecraft:short_dry_grass", "minecraft:tall_dry_grass", "minecraft:bush",
		"minecraft:seagrass",
		"minecraft:pink_petals", "minecraft:wildflowers",
		"minecraft:sunflower", "minecraft:lilac", "minecraft:rose_bush", "minecraft:peony",
		"minecraft:small_dripleaf", "minecraft:big_dripleaf", "minecraft:big_dripleaf_stem":
		return true
	case "minecraft:sea_pickle":
		return info.Properties["waterlogged"] == "true"
	case "minecraft:cave_vines", "minecraft:cave_vines_plant":
		return !CaveVinesHasBerries(state)
	}
	return strings.HasSuffix(info.Name, "_sapling")
}

func refIsMaintainsFarmland(state uint16) bool {
	if IsFenceGateBlock(state) {
		return true
	}
	info, ok := stateByID(state)
	if !ok {
		return false
	}
	switch info.Name {
	case "minecraft:pumpkin_stem", "minecraft:attached_pumpkin_stem",
		"minecraft:melon_stem", "minecraft:attached_melon_stem",
		"minecraft:beetroots", "minecraft:carrots", "minecraft:potatoes",
		"minecraft:torchflower_crop", "minecraft:torchflower",
		"minecraft:pitcher_crop", "minecraft:wheat",
		"minecraft:moving_piston":
		return true
	}
	return false
}

func refTurfSurvivesUnder(above uint16) bool {
	if isAirState(above) {
		return true
	}
	if aInfo, ok := stateByID(above); ok && aInfo.Name == "minecraft:snow" && aInfo.Properties["layers"] == "1" {
		return true
	}
	if hasWaterFluid(above) || isLavaBlock(above) {
		return false
	}
	if lightOpacity(above) >= 15 || isFullOpaqueTurfCover(above) {
		return false
	}
	return true
}

func TestFarmingTablesExhaustiveParity(t *testing.T) {
	ensureFarmingTables()

	// Verify minecraft:dirt has only a single state ID (StateDirt).
	dirtStates := 0
	for id := 0; id < totalBlockStates; id++ {
		st := uint16(id)
		info, ok := stateByID(st)
		if !ok {
			continue
		}
		if info.Name == "minecraft:dirt" {
			dirtStates++
			if st != StateDirt {
				t.Fatalf("unexpected minecraft:dirt state ID %d != StateDirt (%d)", st, StateDirt)
			}
		}

		if got, want := IsRandomTickableBlock(st), refIsRandomTickableBlock(st); got != want {
			t.Fatalf("state %d (%s %v): IsRandomTickableBlock=%v, want %v", st, info.Name, info.Properties, got, want)
		}
		if got, want := CanBoneMeal(st), refCanBoneMeal(st); got != want {
			t.Fatalf("state %d (%s %v): CanBoneMeal=%v, want %v", st, info.Name, info.Properties, got, want)
		}
		if got, want := IsMaintainsFarmlandBlock(st), refIsMaintainsFarmland(st); got != want {
			t.Fatalf("state %d (%s %v): IsMaintainsFarmlandBlock=%v, want %v", st, info.Name, info.Properties, got, want)
		}
		if got, want := (farmingFlags[st]&ffHasWaterFluid != 0), hasWaterFluid(st); got != want {
			t.Fatalf("state %d (%s %v): ffHasWaterFluid=%v, want %v", st, info.Name, info.Properties, got, want)
		}
		if got, want := (farmingFlags[st]&ffIsLava != 0), isLavaBlock(st); got != want {
			t.Fatalf("state %d (%s %v): ffIsLava=%v, want %v", st, info.Name, info.Properties, got, want)
		}
		if got, want := (farmingFlags[st]&ffSnowBlockOrLayer != 0), isSnowBlockOrLayer(st); got != want {
			t.Fatalf("state %d (%s %v): ffSnowBlockOrLayer=%v, want %v", st, info.Name, info.Properties, got, want)
		}
		if got, want := (farmingFlags[st]&ffTurfBlocksSurvive == 0), refTurfSurvivesUnder(st); got != want {
			t.Fatalf("state %d (%s %v): turfSurvives=%v, want %v", st, info.Name, info.Properties, got, want)
		}
		if strings.HasSuffix(info.Name, "_leaves") {
			if !isLeafBlock(st) {
				t.Fatalf("state %d (%s): isLeafBlock=false", st, info.Name)
			}
			for d := uint8(1); d <= 7; d++ {
				got := leafStateWithDistance(st, d)
				want, ok := withStateProperty(st, "distance", strconv.Itoa(int(d)))
				if !ok || got != want {
					t.Fatalf("state %d (%s %v) dist=%d: leafStateWithDistance=%d, want %d", st, info.Name, info.Properties, d, got, want)
				}
			}
		} else if isLeafBlock(st) {
			t.Fatalf("state %d (%s): unexpected isLeafBlock=true", st, info.Name)
		}
		if info.Name == "minecraft:wheat" || info.Name == "minecraft:carrots" || info.Name == "minecraft:potatoes" {
			age, _ := strconv.Atoi(info.Properties["age"])
			if int(farmingVal[st]) != age {
				t.Fatalf("state %d (%s): farmingVal=%d, want %d", st, info.Name, farmingVal[st], age)
			}
			if age < 7 {
				wantNext, _ := withStateProperty(st, "age", strconv.Itoa(age+1))
				if farmingNextState[st] != wantNext {
					t.Fatalf("state %d (%s age=%d): farmingNextState=%d, want %d", st, info.Name, age, farmingNextState[st], wantNext)
				}
			}
		}
	}
	if dirtStates != 1 {
		t.Fatalf("expected exactly 1 minecraft:dirt state, got %d", dirtStates)
	}
}

func TestCropGrowthSpeedAndHydrationChunkBorderParity(t *testing.T) {
	c := NewCache(256, GenerateFlat)
	wetFarmland, _ := nameToStateID("minecraft:farmland", map[string]string{"moisture": "7"})
	dryFarmland, _ := nameToStateID("minecraft:farmland", map[string]string{"moisture": "0"})
	wheat0, _ := nameToStateID("minecraft:wheat", map[string]string{"age": "0"})

	// Place a 5x5 crop + farmland patch straddling chunk borders (x=15..19, z=15..19).
	for x := 14; x <= 18; x++ {
		for z := 14; z <= 18; z++ {
			if (x+z)&1 == 0 {
				c.SetBlock(x, FlatSurfaceY, z, wetFarmland)
			} else {
				c.SetBlock(x, FlatSurfaceY, z, dryFarmland)
			}
			if x == 16 || z == 16 {
				c.SetBlock(x, FlatSurfaceY+1, z, wheat0)
			}
		}
	}
	// Put water across the chunk border at (19, FlatSurfaceY, 16).
	c.SetBlock(19, FlatSurfaceY, 16, StateWater)

	refCropSpeed := func(x, y, z int, cropName string) float64 {
		speed := float32(1.0)
		for dx := -1; dx <= 1; dx++ {
			for dz := -1; dz <= 1; dz++ {
				soil := c.GetBlock(x+dx, y-1, z+dz)
				pts := float32(0.0)
				if sInfo, ok := stateByID(soil); ok && sInfo.Name == "minecraft:farmland" {
					pts = 1.0
					m, _ := strconv.Atoi(sInfo.Properties["moisture"])
					if m > 0 {
						pts = 3.0
					}
				}
				if dx != 0 || dz != 0 {
					pts /= 4.0
				}
				speed += pts
			}
		}
		north := isBlockNamed(c.GetBlock(x, y, z-1), cropName)
		south := isBlockNamed(c.GetBlock(x, y, z+1), cropName)
		west := isBlockNamed(c.GetBlock(x-1, y, z), cropName)
		east := isBlockNamed(c.GetBlock(x+1, y, z), cropName)
		diag := isBlockNamed(c.GetBlock(x-1, y, z-1), cropName) ||
			isBlockNamed(c.GetBlock(x+1, y, z-1), cropName) ||
			isBlockNamed(c.GetBlock(x-1, y, z+1), cropName) ||
			isBlockNamed(c.GetBlock(x+1, y, z+1), cropName)
		if ((west || east) && (north || south)) || diag {
			speed /= 2.0
		}
		return float64(speed)
	}

	refHydrated := func(x, y, z int) bool {
		for dy := 0; dy <= 1; dy++ {
			for dx := -4; dx <= 4; dx++ {
				for dz := -4; dz <= 4; dz++ {
					if hasWaterFluid(c.GetBlock(x+dx, y+dy, z+dz)) {
						return true
					}
				}
			}
		}
		return false
	}

	for x := 14; x <= 18; x++ {
		for z := 14; z <= 18; z++ {
			gotSp := c.CropGrowthSpeed(x, FlatSurfaceY+1, z, "minecraft:wheat")
			wantSp := refCropSpeed(x, FlatSurfaceY+1, z, "minecraft:wheat")
			if gotSp != wantSp {
				t.Fatalf("CropGrowthSpeed(%d,%d) = %v, want %v", x, z, gotSp, wantSp)
			}
			gotH := c.IsFarmlandHydrated(x, FlatSurfaceY, z)
			wantH := refHydrated(x, FlatSurfaceY, z)
			if gotH != wantH {
				t.Fatalf("IsFarmlandHydrated(%d,%d) = %v, want %v", x, z, gotH, wantH)
			}
		}
	}

	// Verify unlit RawBrightnessAt fallback with sky roof + nearby glowstone matches exact distance decay.
	glowstone, _ := nameToStateID("minecraft:glowstone", nil)
	cUnlit := NewCache(256, GenerateFlat)
	cUnlit.SetBlock(15, FlatSurfaceY+5, 15, StateStone)
	cUnlit.SetBlock(17, FlatSurfaceY+1, 15, glowstone) // distance 2 across chunk border!
	ch0 := cUnlit.chunkAt(0, 0)
	ch0.mu.Lock()
	ch0.lightReady = false
	ch0.mu.Unlock()
	if got := cUnlit.RawBrightnessAt(15, FlatSurfaceY+1, 15); got != 13 {
		t.Fatalf("unlit covered RawBrightnessAt with glowstone at dist 2 = %d, want 13", got)
	}
	if got := cUnlit.RawBrightnessAt(14, FlatSurfaceY+1, 14); got != 15 {
		t.Fatalf("unlit sky-open RawBrightnessAt = %d, want 15", got)
	}
}

func TestRandomTickConcurrentRace(t *testing.T) {
	c := NewCache(256, GenerateFlat)
	wetFarmland, _ := nameToStateID("minecraft:farmland", map[string]string{"moisture": "7"})
	dryFarmland, _ := nameToStateID("minecraft:farmland", map[string]string{"moisture": "0"})
	wheat0, _ := nameToStateID("minecraft:wheat", map[string]string{"age": "0"})
	oakLeaf7, _ := nameToStateID("minecraft:oak_leaves", map[string]string{"distance": "7", "persistent": "false", "waterlogged": "false"})

	for cx := int32(-1); cx <= 1; cx++ {
		for cz := int32(-1); cz <= 1; cz++ {
			bx, bz := int(cx)*16, int(cz)*16
			c.SetBlock(bx+4, FlatSurfaceY, bz+4, StateWater)
			c.SetBlock(bx+5, FlatSurfaceY, bz+5, wetFarmland)
			c.SetBlock(bx+5, FlatSurfaceY+1, bz+5, wheat0)
			c.SetBlock(bx+10, FlatSurfaceY, bz+10, dryFarmland)
			c.SetBlock(bx+8, FlatSurfaceY+3, bz+8, oakLeaf7)
		}
	}

	c.SetRandomTickSpeed(16)
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		gid := g
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(1000 + gid)))
			for i := 0; i < 40; i++ {
				switch gid {
				case 0:
					_ = c.RandomTickLoadedChunks()
				case 1:
					_ = c.RandomTickChunk(0, 0, 16)
					_ = c.IsFarmlandHydrated(5, FlatSurfaceY, 5)
					_ = c.CropGrowthSpeed(5, FlatSurfaceY+1, 5, "minecraft:wheat")
				case 2:
					c.SetBlock(5, FlatSurfaceY+1, 5, wheat0)
					c.SetBlock(8, FlatSurfaceY+3, 8, oakLeaf7)
					c.SetDayTimeIsNight(i&1 == 0)
					if i%10 == 0 {
						c.SetRandomTickSeed(int64(42 + i))
					}
				case 3:
					_ = c.RandomTickBlockWithRNG(5, FlatSurfaceY+1, 5, rng)
					_, _ = c.ApplyBoneMeal(5, FlatSurfaceY+1, 5, rng)
					_ = c.RawBrightnessAt(5, FlatSurfaceY+1, 5)
				}
			}
		}()
	}
	wg.Wait()
}

func TestLeafDistanceChunkBorderParity(t *testing.T) {
	c := NewCache(256, GenerateFlat)
	leafDist1, _ := nameToStateID("minecraft:oak_leaves", map[string]string{"distance": "1", "persistent": "false", "waterlogged": "false"})
	leafDist7Water, _ := nameToStateID("minecraft:oak_leaves", map[string]string{"distance": "7", "persistent": "false", "waterlogged": "true"})

	// Build a chain of leaves straddling chunk border x=15..19 connected to a log at x=15.
	y := FlatSurfaceY + 4
	c.SetBlock(15, y, 8, StateOakLog)
	for x := 16; x <= 20; x++ {
		c.SetBlock(x, y, 8, leafDist1)
	}
	var res BlockUpdateResult
	c.updateLeafDistancesAround(15, y, 8, &res)

	for x := 16; x <= 20; x++ {
		wantDist := x - 15
		st := c.GetBlock(x, y, 8)
		info, ok := stateByID(st)
		if !ok || info.Name != "minecraft:oak_leaves" || info.Properties["distance"] != strconv.Itoa(wantDist) {
			t.Fatalf("leaf at x=%d = %s[distance=%s], want distance=%d", x, info.Name, info.Properties["distance"], wantDist)
		}
	}

	// Remove the log and verify all leaves relax to distance=7.
	c.SetBlock(15, y, 8, StateAir)
	res = BlockUpdateResult{}
	c.updateLeafDistancesAround(15, y, 8, &res)
	for x := 16; x <= 20; x++ {
		st := c.GetBlock(x, y, 8)
		info, _ := stateByID(st)
		if info.Properties["distance"] != "7" {
			t.Fatalf("after breaking log, leaf at x=%d distance=%s, want 7", x, info.Properties["distance"])
		}
	}

	// Waterlogged distance-7 leaf decays into StateWater on random tick.
	c.SetBlock(22, y, 8, leafDist7Water)
	c.RandomTickBlockWithRNG(22, y, 8, rand.New(rand.NewSource(7)))
	if got := c.GetBlock(22, y, 8); got != StateWater {
		t.Fatalf("waterlogged decaying leaf became %d, want StateWater (%d)", got, StateWater)
	}
}

func TestTickableSectionMaskInvalidation(t *testing.T) {
	gen := func(cx, cz int32) *Chunk {
		ch := NewChunk(cx, cz, BiomePlains)
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				ch.setBlockRaw(lx, MinY, lz, StateStone)
			}
		}
		return ch
	}
	c := NewCache(256, gen)
	ch := c.chunkAt(0, 0)
	ensureFarmingTables()
	fs := c.farmingState()

	// All-stone chunk must have tickableSectionMask == 0.
	if mask := fs.tickableSectionMask(ch); mask != 0 {
		t.Fatalf("all-stone chunk tickableSectionMask = 0x%x, want 0", mask)
	}

	// Placing a random-tickable block in section 4 (y=0) via Cache.SetBlock
	// increments ch.revision and invalidates the cached mask.
	c.SetBlock(4, 0, 4, StateGrass)
	wantBit := uint32(1) << uint((0-MinY)>>4)
	if mask := fs.tickableSectionMask(ch); mask != wantBit {
		t.Fatalf("after placing grass at y=0, tickableSectionMask = 0x%x, want 0x%x", mask, wantBit)
	}

	// Removing it returns mask to 0.
	c.SetBlock(4, 0, 4, StateStone)
	if mask := fs.tickableSectionMask(ch); mask != 0 {
		t.Fatalf("after replacing grass with stone, tickableSectionMask = 0x%x, want 0", mask)
	}
}
