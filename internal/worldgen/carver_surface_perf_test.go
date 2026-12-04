package worldgen

import (
	"sync"
	"testing"
)

type perfCarveTarget struct {
	minY, height int
	blocks       []uint16
	base         []uint16
	dirty        []int
	replaceable  [32768]bool
	topMat       uint16
}

func newPerfCarveTarget(minY, height int, fillFn func(y int) uint16, replaceables []string, topMat uint16) *perfCarveTarget {
	n := 16 * 16 * height
	t := &perfCarveTarget{
		minY:   minY,
		height: height,
		blocks: make([]uint16, n),
		base:   make([]uint16, n),
		dirty:  make([]int, 0, 8192),
		topMat: topMat,
	}
	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			colOff := (lx*16 + lz) * height
			for yi := 0; yi < height; yi++ {
				v := fillFn(minY + yi)
				t.blocks[colOff+yi] = v
				t.base[colOff+yi] = v
			}
		}
	}
	for _, name := range replaceables {
		if id, ok := defaultBlockIDs[name]; ok && int(id) < len(t.replaceable) {
			t.replaceable[id] = true
		}
	}
	t.replaceable[blockGrassSnowy] = t.replaceable[blockGrass]
	t.replaceable[blockMyceliumSnowy] = t.replaceable[blockMycelium]
	return t
}

func (t *perfCarveTarget) reset() {
	for _, idx := range t.dirty {
		t.blocks[idx] = t.base[idx]
	}
	t.dirty = t.dirty[:0]
}

func (t *perfCarveTarget) Block(lx, y, lz int) uint16 {
	yi := y - t.minY
	if yi < 0 || yi >= t.height || lx < 0 || lx > 15 || lz < 0 || lz > 15 {
		return blockAir
	}
	return t.blocks[(lx*16+lz)*t.height+yi]
}

func (t *perfCarveTarget) SetBlock(lx, y, lz int, state uint16) {
	yi := y - t.minY
	if yi < 0 || yi >= t.height || lx < 0 || lx > 15 || lz < 0 || lz > 15 {
		return
	}
	idx := (lx*16+lz)*t.height + yi
	if t.blocks[idx] == t.base[idx] && state != t.base[idx] {
		t.dirty = append(t.dirty, idx)
	}
	t.blocks[idx] = state
}

func (t *perfCarveTarget) Replaceable(state uint16) bool {
	if int(state) >= len(t.replaceable) {
		return false
	}
	return t.replaceable[state]
}

func (t *perfCarveTarget) TopMaterial(_, _, _ int, underFluid bool) (uint16, bool) {
	if underFluid {
		return blockDirt, true
	}
	return t.topMat, true
}

func BenchmarkCarverOverworld(b *testing.B) {
	const seed int64 = 12345
	od, err := LoadOverworldFinalDensity(seed)
	if err != nil {
		b.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	carver, err := NewCarver(od, seed)
	if err != nil {
		b.Fatalf("NewCarver: %v", err)
	}
	picker := OverworldFluidPicker(od.SeaLevel)
	coords := [][2]int{
		{0, 0}, {1, 0}, {-1, -1}, {16, -40},
		{16, -31}, {-40, 20}, {-40, 21}, {2, 2},
	}
	aquifers := make([]*Aquifer, len(coords))
	for i, c := range coords {
		aquifers[i] = NewAquifer(od, c[0], c[1], picker)
	}
	defer func() {
		for _, aq := range aquifers {
			ReleaseAquifer(aq)
		}
	}()

	target := newPerfCarveTarget(od.MinY, od.Height, func(y int) uint16 {
		switch {
		case y < 61:
			return blockStone
		case y < 64:
			return blockDirt
		case y == 64:
			return blockGrass
		default:
			return blockAir
		}
	}, carver.ReplaceableBlocks(), blockGrass)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		idx := i % len(coords)
		c := coords[idx]
		carver.CarveChunk(target, aquifers[idx], c[0], c[1])
		target.reset()
	}
}

func BenchmarkCarverNether(b *testing.B) {
	const seed int64 = 12345
	od, err := LoadNetherFinalDensity(seed)
	if err != nil {
		b.Fatalf("LoadNetherFinalDensity: %v", err)
	}
	carver, err := NewNetherCarver(od, seed)
	if err != nil {
		b.Fatalf("NewNetherCarver: %v", err)
	}
	coords := [][2]int{
		{0, 0}, {1, 0}, {-1, -1}, {5, -7},
		{10, 10}, {-8, 12}, {16, -16}, {3, 9},
	}
	netherrack := mustDefaultBlockID("minecraft:netherrack")
	target := newPerfCarveTarget(od.MinY, od.Height, func(y int) uint16 {
		if y >= 0 && y < 128 {
			return netherrack
		}
		return blockAir
	}, carver.ReplaceableBlocks(), netherrack)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c := coords[i%len(coords)]
		carver.CarveChunk(target, nil, c[0], c[1])
		target.reset()
	}
}

type perfBiomeGetter struct {
	biomes [16][16]string
}

func (g *perfBiomeGetter) BiomeAt(x, _, z int) string {
	return g.biomes[x&15][z&15]
}

func BenchmarkSurfaceRuleChunk(b *testing.B) {
	const seed int64 = 12345
	od, err := LoadOverworldFinalDensity(seed)
	if err != nil {
		b.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	rules, err := od.SurfaceRule()
	if err != nil {
		b.Fatalf("SurfaceRule: %v", err)
	}

	biomeList := []string{
		"minecraft:plains",
		"minecraft:desert",
		"minecraft:badlands",
		"minecraft:eroded_badlands",
		"minecraft:frozen_ocean",
		"minecraft:snowy_slopes",
		"minecraft:stony_peaks",
		"minecraft:forest",
	}
	var bg perfBiomeGetter
	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			bg.biomes[lx][lz] = biomeList[(lx/4+(lz/4)*2)%len(biomeList)]
		}
	}

	ctx := rules.NewContext()
	ctx.BiomeGetter = &bg
	ctx.SeaLevel = 63
	ctx.MinY = -64

	var sink uint16
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		baseX := (i & 7) * 16
		baseZ := ((i >> 3) & 7) * 16
		for lx := 0; lx < 16; lx++ {
			wx := baseX + lx
			for lz := 0; lz < 16; lz++ {
				wz := baseZ + lz
				rules.BeginColumn(ctx, wx, wz)
				ctx.SurfaceDepth = 3
				ctx.SurfaceSecondary = 0.25
				ctx.MinSurfaceLevel = 56
				ctx.Steep = (lx+lz)&7 == 0
				ctx.WaterHeight = NoWaterAbove
				if bg.biomes[lx][lz] == "minecraft:frozen_ocean" {
					ctx.WaterHeight = 63
				}
				// Evaluate top surface band (y=68..52), cave roof/floor (y=24..14),
				// deep underground stone (y=12..-64 including deepslate & bedrock).
				for y := 68; y >= -64; y-- {
					ctx.Y = y
					switch {
					case y >= 25:
						ctx.StoneDepthAbove = 69 - y
						ctx.StoneDepthBelow = y - 24
					case y >= 15:
						continue // cave air gap
					default:
						ctx.StoneDepthAbove = 15 - y
						ctx.StoneDepthBelow = y + 65
					}
					if s, ok := rules.Apply(ctx); ok {
						sink ^= s
					}
				}
			}
		}
	}
	if sink == 0xFFFF {
		b.Log(sink)
	}
}

func BenchmarkSurfaceRuleNetherChunk(b *testing.B) {
	const seed int64 = 12345
	od, err := LoadNetherFinalDensity(seed)
	if err != nil {
		b.Fatalf("LoadNetherFinalDensity: %v", err)
	}
	rules, err := od.SurfaceRule()
	if err != nil {
		b.Fatalf("SurfaceRule: %v", err)
	}
	biomeList := []string{
		"minecraft:nether_wastes",
		"minecraft:soul_sand_valley",
		"minecraft:crimson_forest",
		"minecraft:warped_forest",
		"minecraft:basalt_deltas",
	}
	var bg perfBiomeGetter
	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			bg.biomes[lx][lz] = biomeList[(lx+lz)%len(biomeList)]
		}
	}
	ctx := rules.NewContext()
	ctx.BiomeGetter = &bg
	ctx.SeaLevel = 32
	ctx.MinY = 0
	ctx.MinSurfaceLevel = 0

	var sink uint16
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		baseX := (i & 7) * 16
		baseZ := ((i >> 3) & 7) * 16
		for lx := 0; lx < 16; lx++ {
			wx := baseX + lx
			for lz := 0; lz < 16; lz++ {
				wz := baseZ + lz
				rules.BeginColumn(ctx, wx, wz)
				ctx.SurfaceDepth = 3
				ctx.WaterHeight = NoWaterAbove
				for y := 127; y >= 0; y-- {
					ctx.Y = y
					if y >= 90 {
						ctx.StoneDepthAbove = 128 - y
						ctx.StoneDepthBelow = y - 89
					} else if y <= 36 {
						ctx.StoneDepthAbove = 37 - y
						ctx.StoneDepthBelow = y + 1
					} else {
						continue
					}
					if s, ok := rules.Apply(ctx); ok {
						sink ^= s
					}
				}
			}
		}
	}
	if sink == 0xFFFF {
		b.Log(sink)
	}
}

func BenchmarkAquiferChunk(b *testing.B) {
	const seed int64 = 12345
	od, err := LoadOverworldFinalDensity(seed)
	if err != nil {
		b.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	picker := OverworldFluidPicker(od.SeaLevel)
	coords := [][2]int{
		{0, 0}, {1, 0}, {-1, -1}, {16, -40},
		{16, -31}, {-40, 20}, {-40, 21}, {2, 2},
	}
	// Warm prelim cache.
	for _, c := range coords {
		aq := NewAquifer(od, c[0], c[1], picker)
		ReleaseAquifer(aq)
	}

	var sink uint16
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c := coords[i%len(coords)]
		aq := NewAquifer(od, c[0], c[1], picker)
		baseX, baseZ := c[0]*16, c[1]*16
		for lx := 0; lx < 16; lx++ {
			wx := baseX + lx
			for lz := 0; lz < 16; lz++ {
				wz := baseZ + lz
				for y := -56; y <= 72; y += 2 {
					if s, ok := aq.ComputeSubstance(wx, y, wz, -0.15); ok {
						sink ^= s
					}
				}
			}
		}
		ReleaseAquifer(aq)
	}
	if sink == 0xFFFF {
		b.Log(sink)
	}
}

func BenchmarkAquiferNew(b *testing.B) {
	const seed int64 = 12345
	od, err := LoadOverworldFinalDensity(seed)
	if err != nil {
		b.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	picker := OverworldFluidPicker(od.SeaLevel)
	coords := [][2]int{
		{0, 0}, {1, 0}, {-1, -1}, {16, -40},
		{16, -31}, {-40, 20}, {-40, 21}, {2, 2},
	}
	for _, c := range coords {
		aq := NewAquifer(od, c[0], c[1], picker)
		ReleaseAquifer(aq)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c := coords[i%len(coords)]
		aq := NewAquifer(od, c[0], c[1], picker)
		ReleaseAquifer(aq)
	}
}

func BenchmarkAquiferComputeSubstance(b *testing.B) {
	const seed int64 = 12345
	od, err := LoadOverworldFinalDensity(seed)
	if err != nil {
		b.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	picker := OverworldFluidPicker(od.SeaLevel)
	coords := [][2]int{
		{0, 0}, {1, 0}, {-1, -1}, {16, -40},
		{16, -31}, {-40, 20}, {-40, 21}, {2, 2},
	}
	aquifers := make([]*Aquifer, len(coords))
	for i, c := range coords {
		aquifers[i] = NewAquifer(od, c[0], c[1], picker)
	}
	defer func() {
		for _, aq := range aquifers {
			ReleaseAquifer(aq)
		}
	}()

	var sink uint16
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		idx := i % len(coords)
		c := coords[idx]
		aq := aquifers[idx]
		baseX, baseZ := c[0]*16, c[1]*16
		for lx := 0; lx < 16; lx++ {
			wx := baseX + lx
			for lz := 0; lz < 16; lz++ {
				wz := baseZ + lz
				for y := -56; y <= 72; y += 2 {
					if s, ok := aq.ComputeSubstance(wx, y, wz, -0.15); ok {
						sink ^= s
					}
				}
			}
		}
	}
	if sink == 0xFFFF {
		b.Log(sink)
	}
}

func TestCarverSurfaceAquiferConcurrentDeterminism(t *testing.T) {
	const seed int64 = 12345
	od, err := LoadOverworldFinalDensity(seed)
	if err != nil {
		t.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	carver, err := NewCarver(od, seed)
	if err != nil {
		t.Fatalf("NewCarver: %v", err)
	}
	rules, err := od.SurfaceRule()
	if err != nil {
		t.Fatalf("SurfaceRule: %v", err)
	}
	picker := OverworldFluidPicker(od.SeaLevel)

	makeTarget := func() *perfCarveTarget {
		return newPerfCarveTarget(od.MinY, od.Height, func(y int) uint16 {
			switch {
			case y < 61:
				return blockStone
			case y < 64:
				return blockDirt
			case y == 64:
				return blockGrass
			default:
				return blockAir
			}
		}, carver.ReplaceableBlocks(), blockGrass)
	}

	coords := [][2]int{{0, 0}, {16, -40}, {-40, 20}}
	refCarve := make([][]uint16, len(coords))
	refAq := make([][]uint16, len(coords))
	refSurf := make([][]uint16, len(coords))

	evalSurface := func(cx, cz int) []uint16 {
		ctx := rules.AcquireContext()
		defer ReleaseSurfaceContext(ctx)
		ctx.SeaLevel = 63
		ctx.MinY = -64
		biomes := []string{
			"minecraft:plains", "minecraft:desert", "minecraft:badlands",
			"minecraft:frozen_ocean", "minecraft:snowy_slopes", "minecraft:stony_peaks",
		}
		out := make([]uint16, 0, 16*16*32)
		for lx := 0; lx < 16; lx += 2 {
			for lz := 0; lz < 16; lz += 2 {
				wx, wz := cx*16+lx, cz*16+lz
				rules.BeginColumn(ctx, wx, wz)
				ctx.BiomeName = biomes[(lx+lz)%len(biomes)]
				ctx.SurfaceDepth = 3
				ctx.SurfaceSecondary = 0.25
				ctx.MinSurfaceLevel = 56
				ctx.Steep = (lx+lz)&3 == 0
				ctx.WaterHeight = NoWaterAbove
				if ctx.BiomeName == "minecraft:frozen_ocean" {
					ctx.WaterHeight = 63
				}
				for y := 66; y >= -64; y -= 4 {
					ctx.Y = y
					ctx.StoneDepthAbove = 67 - y
					ctx.StoneDepthBelow = y + 65
					s, ok := rules.Apply(ctx)
					if ok {
						out = append(out, s)
					} else {
						out = append(out, 0xFFFF)
					}
				}
			}
		}
		return out
	}

	evalAq := func(cx, cz int) (*Aquifer, []uint16) {
		aq := NewAquifer(od, cx, cz, picker)
		out := make([]uint16, 0, 16*16*16)
		for lx := 0; lx < 16; lx += 2 {
			for lz := 0; lz < 16; lz += 2 {
				for y := -56; y <= 72; y += 8 {
					s, ok := aq.ComputeSubstance(cx*16+lx, y, cz*16+lz, -0.15)
					if ok {
						out = append(out, s)
					} else {
						out = append(out, 0xFFFF)
					}
				}
			}
		}
		return aq, out
	}

	for i, c := range coords {
		aq, aqOut := evalAq(c[0], c[1])
		refAq[i] = aqOut
		tgt := makeTarget()
		carver.CarveChunk(tgt, aq, c[0], c[1])
		refCarve[i] = append([]uint16(nil), tgt.blocks...)
		ReleaseAquifer(aq)
		refSurf[i] = evalSurface(c[0], c[1])
	}

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i, c := range coords {
				aq, aqOut := evalAq(c[0], c[1])
				for j := range aqOut {
					if aqOut[j] != refAq[i][j] {
						t.Errorf("aquifer mismatch at chunk %v idx %d: got %d want %d", c, j, aqOut[j], refAq[i][j])
						ReleaseAquifer(aq)
						return
					}
				}
				tgt := makeTarget()
				carver.CarveChunk(tgt, aq, c[0], c[1])
				ReleaseAquifer(aq)
				for j := range tgt.blocks {
					if tgt.blocks[j] != refCarve[i][j] {
						t.Errorf("carver mismatch at chunk %v idx %d: got %d want %d", c, j, tgt.blocks[j], refCarve[i][j])
						return
					}
				}
				surfOut := evalSurface(c[0], c[1])
				for j := range surfOut {
					if surfOut[j] != refSurf[i][j] {
						t.Errorf("surface mismatch at chunk %v idx %d: got %d want %d", c, j, surfOut[j], refSurf[i][j])
						return
					}
				}
			}
		}()
	}
	wg.Wait()
}

type countingBiomeGetter struct {
	name  string
	calls int
}

func (g *countingBiomeGetter) BiomeAt(_, _, _ int) string {
	g.calls++
	return g.name
}

func TestSurfaceRuleVMMatchesTreeBitExact(t *testing.T) {
	const seed int64 = 12345
	owOD, err := LoadOverworldFinalDensity(seed)
	if err != nil {
		t.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	owRules, err := owOD.SurfaceRule()
	if err != nil {
		t.Fatalf("Overworld SurfaceRule: %v", err)
	}
	if !owRules.hasUndergroundFast {
		t.Fatal("expected Overworld SurfaceRuleSet to activate hasUndergroundFast")
	}

	// Verify BiomeGetter is never called when y < MinSurfaceLevel.
	cbg := &countingBiomeGetter{name: "minecraft:plains"}
	lazyCtx := owRules.NewContext()
	lazyCtx.BiomeGetter = cbg
	lazyCtx.SeaLevel = 63
	lazyCtx.MinY = -64
	lazyCtx.MinSurfaceLevel = 60
	lazyCtx.SurfaceDepth = 3
	lazyCtx.WaterHeight = NoWaterAbove
	owRules.BeginColumn(lazyCtx, 10, 20)
	for y := -64; y < 60; y++ {
		lazyCtx.Y = y
		lazyCtx.StoneDepthAbove = 61 - y
		lazyCtx.StoneDepthBelow = y + 65
		_, _ = owRules.Apply(lazyCtx)
	}
	if cbg.calls != 0 {
		t.Fatalf("BiomeGetter called %d times below MinSurfaceLevel, want 0", cbg.calls)
	}

	owBiomes := []string{
		"minecraft:plains", "minecraft:desert", "minecraft:badlands",
		"minecraft:eroded_badlands", "minecraft:wooded_badlands",
		"minecraft:swamp", "minecraft:mangrove_swamp",
		"minecraft:frozen_ocean", "minecraft:deep_frozen_ocean",
		"minecraft:warm_ocean", "minecraft:lukewarm_ocean",
		"minecraft:frozen_peaks", "minecraft:jagged_peaks",
		"minecraft:stony_peaks", "minecraft:snowy_slopes",
		"minecraft:grove", "minecraft:stony_shore",
		"minecraft:beach", "minecraft:snowy_beach",
		"minecraft:windswept_gravelly_hills", "minecraft:windswept_hills",
		"minecraft:old_growth_pine_taiga", "minecraft:mushroom_fields",
		"minecraft:ice_spikes", "minecraft:forest",
	}

	vmCtx := owRules.NewContext()
	treeCtx := owRules.NewContext()
	fillEagerNoises := func(rs *SurfaceRuleSet, ctx *SurfaceContext, x, z int) {
		ctx.X, ctx.Z = x, z
		for i, n := range rs.noises {
			ctx.noiseValues[i] = n.GetValue(float64(x), 0, float64(z))
		}
	}

	for bi, biome := range owBiomes {
		wx := bi*13 - 100
		wz := bi*17 - 80
		owRules.BeginColumn(vmCtx, wx, wz)
		fillEagerNoises(owRules, treeCtx, wx, wz)
		for _, steep := range []bool{false, true} {
			for _, sd := range []int{-1, 0, 3} {
				for _, wh := range []int{NoWaterAbove, 63} {
					vmCtx.SeaLevel, treeCtx.SeaLevel = 63, 63
					vmCtx.MinY, treeCtx.MinY = -64, -64
					vmCtx.BiomeName, treeCtx.BiomeName = biome, biome
					vmCtx.Steep, treeCtx.Steep = steep, steep
					vmCtx.SurfaceDepth, treeCtx.SurfaceDepth = sd, sd
					vmCtx.SurfaceSecondary, treeCtx.SurfaceSecondary = 0.4, 0.4
					vmCtx.MinSurfaceLevel, treeCtx.MinSurfaceLevel = 54, 54
					vmCtx.WaterHeight, treeCtx.WaterHeight = wh, wh
					for _, y := range []int{-64, -63, -61, -59, -58, -10, 0, 1, 4, 7, 8, 53, 54, 58, 60, 62, 63, 64, 70, 90, 120, 180} {
						for _, sda := range []int{1, 2, 5, 10} {
							for _, sdb := range []int{1, 3} {
								vmCtx.Y, treeCtx.Y = y, y
								vmCtx.StoneDepthAbove, treeCtx.StoneDepthAbove = sda, sda
								vmCtx.StoneDepthBelow, treeCtx.StoneDepthBelow = sdb, sdb
								gotS, gotOK := owRules.Apply(vmCtx)
								wantS, wantOK := owRules.root.Apply(treeCtx)
								if gotS != wantS || gotOK != wantOK {
									t.Fatalf("overworld mismatch biome=%s pos=(%d,%d,%d) steep=%v sd=%d wh=%d sda=%d sdb=%d: got (%d,%v) want (%d,%v)",
										biome, wx, y, wz, steep, sd, wh, sda, sdb, gotS, gotOK, wantS, wantOK)
								}
							}
						}
					}
				}
			}
		}
	}

	// Verify Nether rule tree too.
	netherOD, err := LoadNetherFinalDensity(seed)
	if err != nil {
		t.Fatalf("LoadNetherFinalDensity: %v", err)
	}
	netherRules, err := netherOD.SurfaceRule()
	if err != nil {
		t.Fatalf("Nether SurfaceRule: %v", err)
	}
	netherBiomes := []string{
		"minecraft:nether_wastes",
		"minecraft:soul_sand_valley",
		"minecraft:crimson_forest",
		"minecraft:warped_forest",
		"minecraft:basalt_deltas",
	}
	vmCtxN := netherRules.NewContext()
	treeCtxN := netherRules.NewContext()
	for bi, biome := range netherBiomes {
		wx := bi*19 - 40
		wz := bi*23 + 15
		netherRules.BeginColumn(vmCtxN, wx, wz)
		fillEagerNoises(netherRules, treeCtxN, wx, wz)
		for _, sd := range []int{0, 3} {
			vmCtxN.SeaLevel, treeCtxN.SeaLevel = 32, 32
			vmCtxN.MinY, treeCtxN.MinY = 0, 0
			vmCtxN.BiomeName, treeCtxN.BiomeName = biome, biome
			vmCtxN.SurfaceDepth, treeCtxN.SurfaceDepth = sd, sd
			vmCtxN.MinSurfaceLevel, treeCtxN.MinSurfaceLevel = 0, 0
			vmCtxN.WaterHeight, treeCtxN.WaterHeight = NoWaterAbove, NoWaterAbove
			for y := 0; y < 128; y++ {
				for _, sda := range []int{1, 2, 5} {
					for _, sdb := range []int{1, 4} {
						vmCtxN.Y, treeCtxN.Y = y, y
						vmCtxN.StoneDepthAbove, treeCtxN.StoneDepthAbove = sda, sda
						vmCtxN.StoneDepthBelow, treeCtxN.StoneDepthBelow = sdb, sdb
						gotS, gotOK := netherRules.Apply(vmCtxN)
						wantS, wantOK := netherRules.root.Apply(treeCtxN)
						if gotS != wantS || gotOK != wantOK {
							t.Fatalf("nether mismatch biome=%s pos=(%d,%d,%d) sd=%d sda=%d sdb=%d: got (%d,%v) want (%d,%v)",
								biome, wx, y, wz, sd, sda, sdb, gotS, gotOK, wantS, wantOK)
						}
					}
				}
			}
		}
	}
}

func TestAquiferFastPathsBitExact(t *testing.T) {
	const seed int64 = 12345
	od, err := LoadOverworldFinalDensity(seed)
	if err != nil {
		t.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	picker := OverworldFluidPicker(od.SeaLevel)

	// Wrap picker in a fresh closure so isDefaultOverworld is false, and force
	// the generic branch on a cloned Aquifer to verify exact parity against the
	// unrolled 3x3 + defaultOverworld fast path.
	wrappedPicker := func(x, y, z int) FluidStatus { return picker(x, y, z) }

	for _, c := range [][2]int{{0, 0}, {16, -40}, {-134, 158}} {
		fastAq := NewAquifer(od, c[0], c[1], picker)
		if !fastAq.isDefaultOverworld {
			t.Fatal("expected fastAq.isDefaultOverworld to be true")
		}
		refAq := NewAquifer(od, c[0], c[1], wrappedPicker)
		if refAq.isDefaultOverworld {
			t.Fatal("expected refAq.isDefaultOverworld to be false")
		}
		if len(fastAq.locations) != len(refAq.locations) {
			t.Fatalf("chunk %v: len(locations) mismatch", c)
		}
		for i := range fastAq.locations {
			if fastAq.locations[i] != refAq.locations[i] {
				t.Fatalf("chunk %v: location[%d] mismatch: %+v vs %+v", c, i, fastAq.locations[i], refAq.locations[i])
			}
			if fastAq.status[i] != refAq.status[i] {
				t.Fatalf("chunk %v: status[%d] mismatch: %+v vs %+v", c, i, fastAq.status[i], refAq.status[i])
			}
		}

		// Also verify ComputeSubstance against a non-3x3 reference copy with
		// exact same grid cells (padded in X to force the generic loop).
		baseX, baseZ := c[0]*16, c[1]*16
		for lx := 0; lx < 16; lx += 3 {
			for lz := 0; lz < 16; lz += 3 {
				wx, wz := baseX+lx, baseZ+lz
				for y := -60; y <= 96; y += 3 {
					for _, dens := range []float64{-0.5, -0.05, 0.0, 0.01} {
						gotS, gotOK := fastAq.ComputeSubstance(wx, y, wz, dens)
						wantS, wantOK := refAq.ComputeSubstance(wx, y, wz, dens)
						if gotS != wantS || gotOK != wantOK {
							t.Fatalf("chunk %v pos=(%d,%d,%d) dens=%v: got (%d,%v) want (%d,%v)",
								c, wx, y, wz, dens, gotS, gotOK, wantS, wantOK)
						}
					}
				}
			}
		}
		ReleaseAquifer(fastAq)
		ReleaseAquifer(refAq)
	}

	// Explicit exact-tie test: place all 12 cells equidistant from (8, 12, 8)
	// and verify the 3x3 packed-key fast path picks the exact same later cells
	// as the generic (dx=0..1, dy=-1..1, dz=0..1) loop.
	makeTieAq := func(padX int) *Aquifer {
		aq := &Aquifer{
			od:                 od,
			global:             wrappedPicker,
			minGridX:           -1,
			minGridY:           -1,
			minGridZ:           -1,
			gridSizeX:          3 + padX,
			gridSizeY:          6,
			gridSizeZ:          3,
			skipSamplingAboveY: 100,
		}
		n := aq.gridSizeX * aq.gridSizeY * aq.gridSizeZ
		aq.locations = make([]aquiferPos, n)
		aq.status = make([]FluidStatus, n)
		for gy := -1; gy < 5; gy++ {
			for gz := -1; gz < 2; gz++ {
				for gx := -1; gx < 2; gx++ {
					i := aq.index(gx, gy, gz)
					aq.locations[i] = aquiferPos{x: 8, y: 12, z: 8}
					aq.status[i] = FluidStatus{Level: 10 + i, Type: blockWater}
				}
			}
		}
		return aq
	}
	fastTie := makeTieAq(0)
	genTie := makeTieAq(1)
	for _, y := range []int{10, 12, 15, 20, 30} {
		gs, gok := fastTie.ComputeSubstance(8, y, 8, -0.5)
		ws, wok := genTie.ComputeSubstance(8, y, 8, -0.5)
		if gs != ws || gok != wok {
			t.Fatalf("tie test y=%d: got (%d,%v) want (%d,%v)", y, gs, gok, ws, wok)
		}
	}
}
