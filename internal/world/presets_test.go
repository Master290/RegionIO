package world

import (
	"testing"

	"regionio/internal/registry"
)

func TestPresetNormalization(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", PresetNormal},
		{"default", PresetNormal},
		{"NORMAL", PresetNormal},
		{"minecraft:normal", PresetNormal},
		{"minecraft:default", PresetNormal},
		{"flat", PresetFlat},
		{"superflat", PresetFlat},
		{"minecraft:flat", PresetFlat},
		{"large_biomes", PresetLargeBiomes},
		{"largeBiomes", PresetLargeBiomes},
		{"minecraft:large_biomes", PresetLargeBiomes},
		{"amplified", PresetAmplified},
		{"minecraft:amplified", PresetAmplified},
		{"single_biome_surface", PresetSingleBiomeSurface},
		{"single_biome", PresetSingleBiomeSurface},
		{"minecraft:single_biome_surface", PresetSingleBiomeSurface},
		{"debug", PresetDebugAllStates},
		{"debug_all_block_states", PresetDebugAllStates},
		{"minecraft:debug_all_block_states", PresetDebugAllStates},
		{"unknown:custom", PresetNormal},
	}
	for _, tc := range cases {
		if got := NormalizeWorldPreset(tc.in); got != tc.want {
			t.Errorf("NormalizeWorldPreset(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestPresetNormalMatchesVanillaGenerator(t *testing.T) {
	const seed int64 = 12345
	wantGen := NewVanillaRegionGenerator(seed)
	gotGen := NewOverworldGeneratorForPreset(seed, "minecraft:normal", "")

	wantChunk := wantGen(0, 0)
	gotChunk := gotGen(0, 0)

	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			for y := MinY; y < MinY+WorldHeight; y++ {
				if g, w := gotChunk.GetBlock(lx, y, lz), wantChunk.GetBlock(lx, y, lz); g != w {
					t.Fatalf("normal preset mismatch at (%d,%d,%d): got %d (%s), want %d (%s)",
						lx, y, lz, g, BlockName(g), w, BlockName(w))
				}
			}
		}
	}
}

func TestPresetFlatDefaultJSONAndClassicString(t *testing.T) {
	mustState := func(name string) uint16 {
		id, ok := DefaultBlockStateID(name)
		if !ok {
			t.Fatalf("missing default block state for %s", name)
		}
		return id
	}

	// 1. Default classic plains superflat (empty generator-settings).
	defGen := NewOverworldGeneratorForPreset(0, "minecraft:flat", "")
	ch := defGen(3, -2)
	if ch.GetBlock(0, MinY, 0) != StateBedrock {
		t.Fatalf("default flat Y=%d = %s, want bedrock", MinY, BlockName(ch.GetBlock(0, MinY, 0)))
	}
	if ch.GetBlock(0, MinY+1, 0) != StateDirt || ch.GetBlock(0, MinY+2, 0) != StateDirt {
		t.Fatalf("default flat dirt layers wrong: %s, %s",
			BlockName(ch.GetBlock(0, MinY+1, 0)), BlockName(ch.GetBlock(0, MinY+2, 0)))
	}
	if ch.GetBlock(0, MinY+3, 0) != StateGrass {
		t.Fatalf("default flat Y=%d = %s, want grass_block", MinY+3, BlockName(ch.GetBlock(0, MinY+3, 0)))
	}
	if ch.GetBlock(0, MinY+4, 0) != StateAir {
		t.Fatalf("default flat Y=%d = %s, want air", MinY+4, BlockName(ch.GetBlock(0, MinY+4, 0)))
	}
	if ch.GetBiome(0, MinY, 0) != BiomePlains {
		t.Fatalf("default flat biome = %d, want plains (%d)", ch.GetBiome(0, MinY, 0), BiomePlains)
	}

	// 2. Vanilla JSON generator-settings.
	jsonSettings := `{"biome":"minecraft:desert","layers":[{"block":"minecraft:bedrock","height":1},{"block":"minecraft:sandstone","height":3},{"block":"minecraft:sand","height":2}]}`
	jsonGen := NewOverworldGeneratorForPreset(0, "minecraft:flat", jsonSettings)
	jch := jsonGen(0, 0)
	sandstone := mustState("minecraft:sandstone")
	sand := mustState("minecraft:sand")
	desertID := uint16(registry.Index("minecraft:worldgen/biome", "minecraft:desert"))

	if jch.GetBlock(5, MinY, 7) != StateBedrock {
		t.Fatalf("json flat Y=%d = %s, want bedrock", MinY, BlockName(jch.GetBlock(5, MinY, 7)))
	}
	for dy := 1; dy <= 3; dy++ {
		if got := jch.GetBlock(5, MinY+dy, 7); got != sandstone {
			t.Fatalf("json flat Y=%d = %s, want sandstone", MinY+dy, BlockName(got))
		}
	}
	for dy := 4; dy <= 5; dy++ {
		if got := jch.GetBlock(5, MinY+dy, 7); got != sand {
			t.Fatalf("json flat Y=%d = %s, want sand", MinY+dy, BlockName(got))
		}
	}
	if got := jch.GetBlock(5, MinY+6, 7); got != StateAir {
		t.Fatalf("json flat Y=%d = %s, want air", MinY+6, BlockName(got))
	}
	if got := jch.GetBiome(5, MinY, 7); got != desertID {
		t.Fatalf("json flat biome = %d, want desert (%d)", got, desertID)
	}

	// 3. Classic preset string format (both plain and version-prefixed).
	classicGen := NewOverworldGeneratorForPreset(0, "flat", "minecraft:bedrock,2*minecraft:stone,3*minecraft:dirt,minecraft:grass_block;minecraft:taiga")
	cch := classicGen(-1, 4)
	taigaID := uint16(registry.Index("minecraft:worldgen/biome", "minecraft:taiga"))
	if cch.GetBlock(15, MinY, 15) != StateBedrock {
		t.Fatalf("classic flat Y=%d = %s, want bedrock", MinY, BlockName(cch.GetBlock(15, MinY, 15)))
	}
	if cch.GetBlock(15, MinY+1, 15) != StateStone || cch.GetBlock(15, MinY+2, 15) != StateStone {
		t.Fatalf("classic flat stone layers wrong")
	}
	if cch.GetBlock(15, MinY+3, 15) != StateDirt || cch.GetBlock(15, MinY+5, 15) != StateDirt {
		t.Fatalf("classic flat dirt layers wrong")
	}
	if cch.GetBlock(15, MinY+6, 15) != StateGrass || cch.GetBlock(15, MinY+7, 15) != StateAir {
		t.Fatalf("classic flat top grass/air wrong")
	}
	if cch.GetBiome(8, MinY, 8) != taigaID {
		t.Fatalf("classic flat biome = %d, want taiga (%d)", cch.GetBiome(8, MinY, 8), taigaID)
	}

	// 4. Version-prefixed classic preset string.
	verGen := NewOverworldGeneratorForPreset(0, "minecraft:flat", "3;minecraft:bedrock,4*minecraft:deepslate;minecraft:plains;village")
	vch := verGen(0, 0)
	deepslate := mustState("minecraft:deepslate")
	if vch.GetBlock(0, MinY+4, 0) != deepslate || vch.GetBlock(0, MinY+5, 0) != StateAir {
		t.Fatalf("version-prefixed classic flat wrong: y+4=%s y+5=%s",
			BlockName(vch.GetBlock(0, MinY+4, 0)), BlockName(vch.GetBlock(0, MinY+5, 0)))
	}

	// 5. Explicit empty JSON layers -> void superflat.
	voidGen := NewOverworldGeneratorForPreset(0, "minecraft:flat", `{"biome":"minecraft:the_void","layers":[]}`)
	voidChunk := voidGen(0, 0)
	if voidChunk.GetBlock(0, MinY, 0) != StateAir {
		t.Fatalf("void flat expected air at Y=%d, got %s", MinY, BlockName(voidChunk.GetBlock(0, MinY, 0)))
	}
}

func TestPresetLargeBiomesFourXScaling(t *testing.T) {
	const seed int64 = 424242
	normalGen := NewVanillaGenerator(seed)
	largeGen := NewOverworldGeneratorForPreset(seed, "minecraft:large_biomes", "")

	// In large_biomes, climate/biome sampling divides horizontal coords by 4.
	// Therefore the biome cell at block (4*wx, wy, 4*wz) in large_biomes must
	// match the biome cell at (wx, wy, wz) in normal Overworld.
	normChunk := normalGen(0, 0)
	matches := 0
	total := 0
	for bx := 0; bx < 4; bx++ {
		for bz := 0; bz < 4; bz++ {
			wx := bx * 4
			wz := bz * 4
			wantBiome := normChunk.GetBiome(wx, SeaLevel, wz)

			// Block (4*wx, 4*wz) lies in chunk (bx, bz) at local (0, 0).
			lch := largeGen(int32(bx), int32(bz))
			gotBiome := lch.GetBiome(0, SeaLevel, 0)
			total++
			if gotBiome == wantBiome {
				matches++
			}
		}
	}
	if matches != total {
		t.Fatalf("large_biomes 4x coordinate scaling matches = %d/%d, want exact 100%% match", matches, total)
	}
}

func TestPresetAmplifiedHigherReliefWithinBounds(t *testing.T) {
	const seed int64 = 987654321
	normalGen := NewVanillaGenerator(seed)
	ampGen := NewOverworldGeneratorForPreset(seed, "minecraft:amplified", "")

	chunkHighestSolid := func(ch *Chunk) int {
		top := MinY
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				for y := MinY + WorldHeight - 1; y >= MinY; y-- {
					s := ch.GetBlock(lx, y, lz)
					if s != StateAir && s != StateWater {
						if y > top {
							top = y
						}
						break
					}
				}
			}
		}
		return top
	}

	normPeak := MinY
	ampPeak := MinY
	var normSum, ampSum int
	coords := [][2]int32{
		{0, 0}, {4, 0}, {8, 4}, {-6, 5}, {12, -8}, {-10, -10},
	}
	for _, cc := range coords {
		nch := normalGen(cc[0], cc[1])
		ach := ampGen(cc[0], cc[1])

		// Verify strict MinY..MaxY bounds: bedrock at MinY, air at MaxY-1 (319).
		if ach.GetBlock(0, MinY, 0) != StateBedrock {
			t.Fatalf("amplified chunk %v missing bedrock at MinY=%d (got %s)",
				cc, MinY, BlockName(ach.GetBlock(0, MinY, 0)))
		}
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				if top := ach.GetBlock(lx, MinY+WorldHeight-1, lz); top != StateAir {
					t.Fatalf("amplified chunk %v clipped world ceiling at (%d,%d,%d): %s",
						cc, lx, MinY+WorldHeight-1, lz, BlockName(top))
				}
			}
		}

		nh := chunkHighestSolid(nch)
		ah := chunkHighestSolid(ach)
		normSum += nh
		ampSum += ah
		if nh > normPeak {
			normPeak = nh
		}
		if ah > ampPeak {
			ampPeak = ah
		}
	}

	if ampPeak <= normPeak+20 {
		t.Fatalf("amplified peak (%d) was not substantially higher than normal peak (%d)", ampPeak, normPeak)
	}
	if ampSum <= normSum {
		t.Fatalf("amplified average height sum (%d) <= normal (%d)", ampSum, normSum)
	}
}

func TestPresetSingleBiomeSurfaceForcesEveryCell(t *testing.T) {
	const seed int64 = 12345

	// 1. Explicit desert biome via JSON generator-settings.
	desertID := uint16(registry.Index("minecraft:worldgen/biome", "minecraft:desert"))
	gen := NewOverworldGeneratorForPreset(seed, "minecraft:single_biome_surface", `{"biome":"minecraft:desert"}`)
	ch := gen(0, 0)
	for si := 0; si < SectionCount; si++ {
		baseY := MinY + si*16
		for by := 0; by < 4; by++ {
			for bx := 0; bx < 4; bx++ {
				for bz := 0; bz < 4; bz++ {
					got := ch.GetBiome(bx*4, baseY+by*4, bz*4)
					if got != desertID {
						t.Fatalf("single_biome_surface cell (%d,%d,%d) biome = %d, want desert (%d)",
							bx*4, baseY+by*4, bz*4, got, desertID)
					}
				}
			}
		}
	}

	// Verify real Overworld terrain was generated (bedrock at bottom, air at top).
	if ch.GetBlock(0, MinY, 0) != StateBedrock {
		t.Fatalf("single_biome_surface missing bedrock at MinY")
	}
	if ch.GetBlock(0, MinY+WorldHeight-1, 0) != StateAir {
		t.Fatalf("single_biome_surface expected air at top")
	}

	// 2. Plain string biome name without namespace.
	if got := ParseSingleBiomeGeneratorSettings("badlands"); got != "minecraft:badlands" {
		t.Fatalf("ParseSingleBiomeGeneratorSettings(badlands) = %q, want minecraft:badlands", got)
	}
	// 3. Default empty settings -> minecraft:plains.
	if got := ParseSingleBiomeGeneratorSettings(""); got != "minecraft:plains" {
		t.Fatalf("ParseSingleBiomeGeneratorSettings(\"\") = %q, want minecraft:plains", got)
	}
}

func TestPresetDebugAllBlockStates(t *testing.T) {
	gen := NewOverworldGeneratorForPreset(0, "minecraft:debug_all_block_states", "")
	barrierID, ok := DefaultBlockStateID("minecraft:barrier")
	if !ok {
		t.Fatal("missing minecraft:barrier default state")
	}

	totalStates := DebugAllBlockStatesCount()
	if totalStates < 20000 {
		t.Fatalf("DebugAllBlockStatesCount() = %d, expected >= 20000 registered MC 26.1.2 states", totalStates)
	}

	// Negative chunk: still has barrier floor at Y=60, and air at Y=70.
	negChunk := gen(-1, -1)
	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			if got := negChunk.GetBlock(lx, DebugBarrierY, lz); got != barrierID {
				t.Fatalf("debug neg chunk barrier at (%d,%d,%d) = %s, want barrier",
					lx, DebugBarrierY, lz, BlockName(got))
			}
			if got := negChunk.GetBlock(lx, DebugBlockStatesY, lz); got != StateAir {
				t.Fatalf("debug neg chunk Y=%d at (%d,%d) = %s, want air",
					DebugBlockStatesY, lx, lz, BlockName(got))
			}
		}
	}

	// Origin chunk (0, 0): barrier floor at Y=60, 2x2-spaced odd positive grid at Y=70.
	ch0 := gen(0, 0)
	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			if got := ch0.GetBlock(lx, DebugBarrierY, lz); got != barrierID {
				t.Fatalf("debug chunk (0,0) barrier at (%d,%d,%d) = %s, want barrier",
					lx, DebugBarrierY, lz, BlockName(got))
			}
			gotY70 := ch0.GetBlock(lx, DebugBlockStatesY, lz)
			if lx == 0 || lz == 0 || lx%2 == 0 || lz%2 == 0 {
				if gotY70 != StateAir {
					t.Fatalf("debug chunk (0,0) even/zero coord (%d,%d) = %s, want air",
						lx, lz, BlockName(gotY70))
				}
			} else {
				want, has := DebugBlockStateAt(lx, lz)
				if !has {
					t.Fatalf("expected DebugBlockStateAt(%d,%d) to be present", lx, lz)
				}
				if gotY70 != want {
					t.Fatalf("debug chunk (0,0) at (%d,%d) = %d, want %d", lx, lz, gotY70, want)
				}
			}
		}
	}

	// Verify EVERY registered block state appears exactly ONCE in the deterministic grid.
	seen := make([]bool, totalBlockStates)
	placed := 0
	for gz := 0; gz < debugGridHeight; gz++ {
		wz := gz*2 + 1
		for gx := 0; gx < debugGridWidth; gx++ {
			wx := gx*2 + 1
			st, ok := DebugBlockStateAt(wx, wz)
			if !ok {
				continue
			}
			if seen[st] {
				t.Fatalf("duplicate block state %d (%s) at (%d,%d)", st, BlockName(st), wx, wz)
			}
			seen[st] = true
			placed++
		}
	}
	if placed != totalStates {
		t.Fatalf("placed %d unique block states, want %d", placed, totalStates)
	}
}

func TestCacheOnChunkEvictOutsideLock(t *testing.T) {
	c := NewCacheWithLimit(-1, GenerateFlat, nil, 3)
	defer c.Close()

	var evicted [][2]int32
	c.SetOnChunkEvict(func(cx, cz int32, chunk *Chunk) {
		if chunk == nil || chunk.X != cx || chunk.Z != cz {
			t.Errorf("evicted chunk mismatch: got %v for (%d,%d)", chunk, cx, cz)
		}
		// Must be invoked outside c.mu: calling IsChunkLoaded acquires c.mu.RLock
		// and would deadlock if c.mu.Lock were still held!
		if c.IsChunkLoaded(cx, cz) {
			t.Errorf("evicted chunk (%d,%d) still reported loaded inside callback", cx, cz)
		}
		evicted = append(evicted, [2]int32{cx, cz})
	})

	if !c.HasOnChunkEvict() {
		t.Fatal("expected HasOnChunkEvict() to be true")
	}

	// Load 6 chunks into a maxChunks=3 cache -> (0,0), (1,0), (2,0) must evict in LRU order.
	for cx := int32(0); cx < 6; cx++ {
		_ = c.GetBlock(int(cx)*16, MinY, 0)
	}
	if len(evicted) != 3 {
		t.Fatalf("evicted %d chunks (%v), want 3", len(evicted), evicted)
	}
	want := [][2]int32{{0, 0}, {1, 0}, {2, 0}}
	for i, w := range want {
		if evicted[i] != w {
			t.Fatalf("evicted[%d] = %v, want %v", i, evicted[i], w)
		}
	}

	// Clearing callback with nil disables notifications cleanly.
	c.SetOnChunkEvict(nil)
	if c.HasOnChunkEvict() {
		t.Fatal("expected HasOnChunkEvict() to be false after SetOnChunkEvict(nil)")
	}
	_ = c.GetBlock(10*16, MinY, 0)
	if len(evicted) != 3 {
		t.Fatalf("expected no callbacks after SetOnChunkEvict(nil), got %d", len(evicted))
	}
}
