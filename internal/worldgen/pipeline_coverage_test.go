package worldgen

import (
	"math"
	"strings"
	"sync"
	"testing"
)

// --- 1. Aquifer tests (aquifer.go) ---

func TestAquiferComputeSubstanceAndDeterminism(t *testing.T) {
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadOverworldFinalDensity: %v", err)
	}

	// Verify FluidStatus.At and OverworldFluidPicker boundary semantics.
	defaultPicker := OverworldFluidPicker(63)
	if st := defaultPicker(0, -55, 0); st.Type != blockLava || st.At(-55) != blockLava || st.At(-54) != blockAir {
		t.Fatalf("unexpected lava FluidStatus below -54: %+v", st)
	}
	if st := defaultPicker(0, 0, 0); st.Type != blockWater || st.At(62) != blockWater || st.At(63) != blockAir {
		t.Fatalf("unexpected water FluidStatus at y=0: %+v", st)
	}
	customPicker := OverworldFluidPicker(40)
	if st := customPicker(0, 10, 0); st.Level != 40 || st.Type != blockWater || st.At(39) != blockWater || st.At(40) != blockAir {
		t.Fatalf("unexpected custom FluidStatus: %+v", st)
	}

	aq := NewAquifer(od, 0, 0, defaultPicker)
	defer ReleaseAquifer(aq)

	// Positive density always stays solid rock (ok=false).
	if block, ok := aq.ComputeSubstance(8, 20, 8, 0.5); ok || block != 0 {
		t.Fatalf("positive density returned (%d, %v), want (0, false)", block, ok)
	}
	// Above skipSamplingAboveY returns global fluid directly (air above sea level).
	if block, ok := aq.ComputeSubstance(8, aq.skipSamplingAboveY+5, 8, -1.0); !ok || block != blockAir {
		t.Fatalf("above skipSamplingAboveY returned (%d, %v), want (air, true)", block, ok)
	}
	// Below global lava threshold (-54) returns lava.
	if block, ok := aq.ComputeSubstance(8, -58, 8, -1.0); !ok || block != blockLava {
		t.Fatalf("below -54 returned (%d, %v), want (lava, true)", block, ok)
	}

	// Scan several chunks to exercise air (dry cave), water (ocean/flooded cave),
	// lava, and stone aquifer barriers (ok=false with density <= 0).
	var seenAir, seenWater, seenLava, seenBarrier bool
	for _, coord := range [][2]int{{0, 0}, {1, 0}, {16, -40}, {-40, 20}} {
		cAq := NewAquifer(od, coord[0], coord[1], defaultPicker)
		baseX, baseZ := coord[0]*16, coord[1]*16
		for y := -56; y <= 65; y += 3 {
			for dz := 0; dz < 16; dz += 4 {
				for dx := 0; dx < 16; dx += 4 {
					st, ok := cAq.ComputeSubstance(baseX+dx, y, baseZ+dz, 0.0)
					if !ok {
						seenBarrier = true
					} else {
						switch st {
						case blockAir:
							seenAir = true
						case blockWater:
							seenWater = true
						case blockLava:
							seenLava = true
						}
					}
				}
			}
		}
		ReleaseAquifer(cAq)
	}
	if !seenAir || !seenWater || !seenLava || !seenBarrier {
		t.Fatalf("expected to observe all aquifer regimes: air=%v water=%v lava=%v barrier=%v",
			seenAir, seenWater, seenLava, seenBarrier)
	}

	// Parallel determinism: concurrent ComputeSubstance calls on one Aquifer and
	// concurrent NewAquifer/ReleaseAquifer calls on the shared OverworldDensity.
	type cellResult struct {
		state uint16
		ok    bool
	}
	sampleChunk := func(a *Aquifer) []cellResult {
		out := make([]cellResult, 0, 16*16*10)
		for y := -56; y <= 64; y += 12 {
			for z := 0; z < 16; z += 2 {
				for x := 0; x < 16; x += 2 {
					st, ok := a.ComputeSubstance(x, y, z, -0.05)
					out = append(out, cellResult{st, ok})
				}
			}
		}
		return out
	}
	want := sampleChunk(aq)

	const workers = 4
	results := make([][]cellResult, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func(id int) {
			defer wg.Done()
			if id%2 == 0 {
				results[id] = sampleChunk(aq)
			} else {
				localAq := NewAquifer(od, 0, 0, defaultPicker)
				defer ReleaseAquifer(localAq)
				results[id] = sampleChunk(localAq)
			}
		}(w)
	}
	wg.Wait()
	for w := 0; w < workers; w++ {
		if len(results[w]) != len(want) {
			t.Fatalf("worker %d result len = %d, want %d", w, len(results[w]), len(want))
		}
		for i := range want {
			if results[w][i] != want[i] {
				t.Fatalf("worker %d mismatch at %d: got %+v, want %+v", w, i, results[w][i], want[i])
			}
		}
	}
}

func TestAquiferDeepDarkIsNeverFlooded(t *testing.T) {
	rs := NewRandomState(999)
	synthOD := &OverworldDensity{
		MinY:                    -64,
		Height:                  384,
		SeaLevel:                63,
		Erosion:                 Constant(-0.5), // < deepDarkErosionMax (-0.225)
		Depth:                   Constant(1.2),  // > deepDarkDepthMin (0.9)
		Barrier:                 Constant(0.0),
		FluidLevelFloodedness:   Constant(1.0), // would be fully flooded if not deep dark
		FluidLevelSpread:        Constant(0.0),
		Lava:                    Constant(0.0),
		PreliminarySurfaceLevel: Constant(80.0),
		AquiferRandom:           rs.AquiferRandom(),
		prelim:                  newLevelCache(),
	}
	aq := NewAquifer(synthOD, 0, 0, OverworldFluidPicker(63))
	defer ReleaseAquifer(aq)

	if !aq.isDeepDarkRegion(8, -20, 8) {
		t.Fatal("expected synthetic erosion=-0.5, depth=1.2 to satisfy isDeepDarkRegion")
	}
	// Deep dark aquifers must stay dry (WayBelowMinY -> blockAir) between -50 and 0.
	for y := -48; y <= 0; y += 8 {
		st, ok := aq.ComputeSubstance(8, y, 8, -0.5)
		if !ok || st != blockAir {
			t.Fatalf("deep dark at y=%d returned (%d, %v), want (air, true)", y, st, ok)
		}
	}

	// Contrast: outside deep dark (depth=0.2) with floodedness=1.0 floods to sea level (water).
	synthOD.Depth = Constant(0.2)
	floodedAq := NewAquifer(synthOD, 0, 0, OverworldFluidPicker(63))
	defer ReleaseAquifer(floodedAq)
	if st, ok := floodedAq.ComputeSubstance(8, -20, 8, -0.5); !ok || st != blockWater {
		t.Fatalf("flooded cave at y=-20 returned (%d, %v), want (water, true)", st, ok)
	}
}

// --- 2. OreVeinifier tests (orevein.go) ---

func TestOreVeinifierCopperIronAndOutsideRange(t *testing.T) {
	// Disabled or incomplete router yields nil.
	if v := NewOreVeinifier(&OverworldDensity{OreVeinsEnabled: false}); v != nil {
		t.Fatalf("expected nil OreVeinifier when disabled, got %+v", v)
	}
	if v := NewOreVeinifier(&OverworldDensity{OreVeinsEnabled: true}); v != nil {
		t.Fatalf("expected nil OreVeinifier with missing DFs, got %+v", v)
	}

	// Test both Xoroshiro positional fast path and Legacy positional fallback path.
	factories := []struct {
		name string
		rng  PositionalRandomFactory
	}{
		{"xoroshiro", NewRandomState(12345).OreRandom()},
		{"legacy", NewLegacyRandomState(12345).OreRandom()},
	}

	for _, f := range factories {
		t.Run(f.name, func(t *testing.T) {
			// Copper vein: positive toggle (> 0.4), negative ridged, positive gap.
			copperVein := &OreVeinifier{
				toggle: Constant(0.8),
				ridged: Constant(-0.5),
				gap:    Constant(0.5),
				random: f.rng,
			}
			var copperOre, copperRaw, copperFiller int
			for y := 10; y <= 40; y++ {
				for z := 0; z < 16; z++ {
					for x := 0; x < 16; x++ {
						st, ok := copperVein.Calculate(FunctionContext{X: float64(x), Y: float64(y), Z: float64(z)}, x, y, z)
						if !ok {
							continue
						}
						switch st {
						case veinCopper.ore:
							copperOre++
						case veinCopper.rawOreBlock:
							copperRaw++
						case veinCopper.filler:
							copperFiller++
						default:
							t.Fatalf("unexpected copper vein block %d", st)
						}
					}
				}
			}
			if copperOre == 0 || copperRaw == 0 || copperFiller == 0 {
				t.Fatalf("expected all copper vein block kinds: ore=%d raw=%d filler=%d", copperOre, copperRaw, copperFiller)
			}
			// Outside copper Y range [0..50] must always no-op.
			for _, y := range []int{-60, -20, -1, 51, 64, 120} {
				for x := 0; x < 16; x++ {
					if st, ok := copperVein.Calculate(FunctionContext{X: float64(x), Y: float64(y)}, x, y, 0); ok || st != 0 {
						t.Fatalf("copper vein outside Y range at y=%d produced (%d, %v)", y, st, ok)
					}
				}
			}

			// Iron vein: negative toggle (< -0.4), negative ridged, positive gap.
			ironVein := &OreVeinifier{
				toggle: Constant(-0.8),
				ridged: Constant(-0.5),
				gap:    Constant(0.5),
				random: f.rng,
			}
			var ironOre, ironRaw, ironFiller int
			for y := -50; y <= -18; y++ {
				for z := 0; z < 16; z++ {
					for x := 0; x < 16; x++ {
						st, ok := ironVein.Calculate(FunctionContext{X: float64(x), Y: float64(y), Z: float64(z)}, x, y, z)
						if !ok {
							continue
						}
						switch st {
						case veinIron.ore:
							ironOre++
						case veinIron.rawOreBlock:
							ironRaw++
						case veinIron.filler:
							ironFiller++
						default:
							t.Fatalf("unexpected iron vein block %d", st)
						}
					}
				}
			}
			if ironOre == 0 || ironRaw == 0 || ironFiller == 0 {
				t.Fatalf("expected all iron vein block kinds: ore=%d raw=%d filler=%d", ironOre, ironRaw, ironFiller)
			}
			// Outside iron Y range [-60..-8] must always no-op.
			for _, y := range []int{-64, -61, -7, 0, 25, 64} {
				for x := 0; x < 16; x++ {
					if st, ok := ironVein.Calculate(FunctionContext{X: float64(x), Y: float64(y)}, x, y, 0); ok || st != 0 {
						t.Fatalf("iron vein outside Y range at y=%d produced (%d, %v)", y, st, ok)
					}
				}
			}

			// Ridged >= 0 suppresses all vein blocks.
			noRidge := &OreVeinifier{toggle: Constant(0.8), ridged: Constant(0.0), gap: Constant(0.5), random: f.rng}
			for x := 0; x < 32; x++ {
				if _, ok := noRidge.Calculate(FunctionContext{}, x, 25, 0); ok {
					t.Fatalf("ridged >= 0 should not place vein block at x=%d", x)
				}
			}

			// Low gap noise (<= -0.3) skips ore and raw blocks, leaving only filler.
			lowGap := &OreVeinifier{toggle: Constant(0.8), ridged: Constant(-0.5), gap: Constant(-0.5), random: f.rng}
			sawFiller := false
			for x := 0; x < 64; x++ {
				if st, ok := lowGap.Calculate(FunctionContext{}, x, 25, 0); ok {
					if st != veinCopper.filler {
						t.Fatalf("low gap noise placed non-filler block %d", st)
					}
					sawFiller = true
				}
			}
			if !sawFiller {
				t.Fatal("low gap noise placed zero filler blocks")
			}
		})
	}

	// Integration with real OverworldDensity router.
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	realVein := NewOreVeinifier(od)
	if realVein == nil {
		t.Fatal("NewOreVeinifier(od) returned nil for overworld")
	}
	ctx := FunctionContext{X: 16, Y: -30, Z: 16}
	st1, ok1 := realVein.Calculate(ctx, 16, -30, 16)
	st2, ok2 := realVein.Calculate(ctx, 16, -30, 16)
	if st1 != st2 || ok1 != ok2 {
		t.Fatalf("real OreVeinifier non-deterministic: (%d,%v) vs (%d,%v)", st1, ok1, st2, ok2)
	}
}

// --- 3. Carver geometry tests (carver.go) ---

type mockCarveTarget struct {
	t           *testing.T
	minY        int
	height      int
	blocks      []uint16
	replaceable map[uint16]bool
	topMatCalls int
	setCalls    int
}

func newMockCarveTarget(t *testing.T, minY, height int, fillState uint16, replaceable map[uint16]bool) *mockCarveTarget {
	m := &mockCarveTarget{
		t:           t,
		minY:        minY,
		height:      height,
		blocks:      make([]uint16, 16*height*16),
		replaceable: replaceable,
	}
	for i := range m.blocks {
		m.blocks[i] = fillState
	}
	return m
}

func (m *mockCarveTarget) idx(lx, y, lz int) int {
	if lx < 0 || lx >= 16 || lz < 0 || lz >= 16 || y < m.minY || y >= m.minY+m.height {
		m.t.Fatalf("carver out-of-bounds access (%d, %d, %d) for Y=[%d, %d)", lx, y, lz, m.minY, m.minY+m.height)
	}
	return ((y-m.minY)*16+lz)*16 + lx
}

func (m *mockCarveTarget) Block(lx, y, lz int) uint16 {
	return m.blocks[m.idx(lx, y, lz)]
}

func (m *mockCarveTarget) SetBlock(lx, y, lz int, state uint16) {
	m.blocks[m.idx(lx, y, lz)] = state
	m.setCalls++
}

func (m *mockCarveTarget) Replaceable(state uint16) bool {
	return m.replaceable[state]
}

func (m *mockCarveTarget) TopMaterial(lx, y, lz int, underFluid bool) (uint16, bool) {
	m.topMatCalls++
	if underFluid {
		return blockDirt, false
	}
	return blockGrass, true
}

func TestCarversOverworldCaveCanyonAndNether(t *testing.T) {
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	carver, err := NewCarver(od, 12345)
	if err != nil {
		t.Fatalf("NewCarver: %v", err)
	}
	if len(carver.ReplaceableBlocks()) < 20 {
		t.Fatalf("expected >= 20 overworld carver replaceables, got %d", len(carver.ReplaceableBlocks()))
	}

	const (
		stateStone   uint16 = 1
		stateBedrock uint16 = 85
	)
	overworldRepl := map[uint16]bool{
		stateStone: true,
		blockDirt:  true,
		blockGrass: true,
	}

	// Build a deterministic chunk with bedrock floor, stone body, dirt+grass top,
	// and verify all 3 carver configs (cave, cave_extra_underground, canyon) carve
	// blocks deterministically while respecting bedrock and top-margin bounds.
	buildOverworldTarget := func() *mockCarveTarget {
		mt := newMockCarveTarget(t, od.MinY, od.Height, stateStone, overworldRepl)
		for z := 0; z < 16; z++ {
			for x := 0; x < 16; x++ {
				mt.blocks[mt.idx(x, od.MinY, z)] = stateBedrock
				mt.blocks[mt.idx(x, 63, z)] = blockDirt
				mt.blocks[mt.idx(x, 64, z)] = blockGrass
				for y := 65; y < od.MinY+od.Height; y++ {
					mt.blocks[mt.idx(x, y, z)] = blockAir
				}
			}
		}
		return mt
	}

	// Test each individual carver kind (cave, cave_extra_underground, canyon) to
	// guarantee all three carve geometry.
	for _, cfg := range carver.configs {
		single := &Carver{
			configs: []*carverConfig{cfg},
			seed:    12345,
			minY:    od.MinY,
			height:  od.Height,
		}
		totalCarved := 0
		for cx := 0; cx < 6; cx++ {
			mt := buildOverworldTarget()
			single.CarveChunk(mt, nil, cx, 0)
			totalCarved += mt.setCalls
			// Verify bedrock at minY was never overwritten.
			for z := 0; z < 16; z++ {
				for x := 0; x < 16; x++ {
					if got := mt.Block(x, od.MinY, z); got != stateBedrock {
						t.Fatalf("carver %s overwrote bedrock at (%d,%d,%d) with %d", cfg.name, x, od.MinY, z, got)
					}
				}
			}
		}
		if totalCarved == 0 {
			t.Fatalf("carver %s carved 0 blocks across 6 chunks", cfg.name)
		}
	}

	// Full combined carver with real Aquifer: verify determinism across repeated runs
	// (which also validates carveStatePool mask clearing) and lava floor / TopMaterial.
	aq := NewAquifer(od, 0, 0, OverworldFluidPicker(od.SeaLevel))
	defer ReleaseAquifer(aq)

	run1 := buildOverworldTarget()
	carver.CarveChunk(run1, aq, 0, 0)
	run2 := buildOverworldTarget()
	carver.CarveChunk(run2, aq, 0, 0)

	if run1.setCalls == 0 {
		t.Fatal("combined overworld carver carved 0 blocks in chunk (0,0)")
	}
	if run1.setCalls != run2.setCalls {
		t.Fatalf("overworld carver non-deterministic setCalls: %d vs %d", run1.setCalls, run2.setCalls)
	}
	for i := range run1.blocks {
		if run1.blocks[i] != run2.blocks[i] {
			t.Fatalf("overworld carver block mismatch at flat index %d: %d vs %d", i, run1.blocks[i], run2.blocks[i])
		}
	}

	// Nether cave carver.
	netherOD, err := LoadNetherFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadNetherFinalDensity: %v", err)
	}
	netherCarver, err := NewNetherCarver(netherOD, 12345)
	if err != nil {
		t.Fatalf("NewNetherCarver: %v", err)
	}
	hasNetherrack := false
	for _, name := range netherCarver.ReplaceableBlocks() {
		if name == "minecraft:netherrack" {
			hasNetherrack = true
			break
		}
	}
	if !hasNetherrack {
		t.Fatalf("nether carver replaceables missing minecraft:netherrack: %v", netherCarver.ReplaceableBlocks())
	}

	const stateNetherrack uint16 = 500
	netherRepl := map[uint16]bool{stateNetherrack: true}
	buildNetherTarget := func() *mockCarveTarget {
		mt := newMockCarveTarget(t, netherOD.MinY, netherOD.Height, stateNetherrack, netherRepl)
		for z := 0; z < 16; z++ {
			for x := 0; x < 16; x++ {
				mt.blocks[mt.idx(x, netherOD.MinY, z)] = stateBedrock
				mt.blocks[mt.idx(x, netherOD.MinY+netherOD.Height-1, z)] = stateBedrock
			}
		}
		return mt
	}

	var sawCaveAir, sawNetherLava bool
	for cx := 0; cx < 4; cx++ {
		n1 := buildNetherTarget()
		netherCarver.CarveChunk(n1, nil, cx, 0)
		n2 := buildNetherTarget()
		netherCarver.CarveChunk(n2, nil, cx, 0)
		if n1.setCalls != n2.setCalls {
			t.Fatalf("nether carver non-deterministic at cx=%d: %d vs %d", cx, n1.setCalls, n2.setCalls)
		}
		for y := netherOD.MinY; y < netherOD.MinY+netherOD.Height; y++ {
			for z := 0; z < 16; z++ {
				for x := 0; x < 16; x++ {
					b1 := n1.Block(x, y, z)
					if b1 != n2.Block(x, y, z) {
						t.Fatalf("nether carver mismatch at (%d,%d,%d)", x, y, z)
					}
					if y == netherOD.MinY || y == netherOD.MinY+netherOD.Height-1 {
						if b1 != stateBedrock {
							t.Fatalf("nether carver overwrote bedrock at y=%d", y)
						}
						continue
					}
					if b1 == blockCaveAir {
						if y <= netherOD.MinY+31 {
							t.Fatalf("nether carver placed cave_air at y=%d (expected lava <= %d)", y, netherOD.MinY+31)
						}
						sawCaveAir = true
					} else if b1 == blockLava {
						if y > netherOD.MinY+31 {
							t.Fatalf("nether carver placed lava above lava level at y=%d", y)
						}
						sawNetherLava = true
					}
				}
			}
		}
	}
	if !sawCaveAir || !sawNetherLava {
		t.Fatalf("expected nether carver to produce both cave_air (%v) and lava (%v)", sawCaveAir, sawNetherLava)
	}
}

// --- 4. Jigsaw data & StructureTemplate tests (jigsaw_data.go, structure_template.go) ---

func TestJigsawRegistryBeardAndTemplateTransforms(t *testing.T) {
	reg, err := LoadJigsawDataRegistry()
	if err != nil {
		t.Fatalf("LoadJigsawDataRegistry: %v", err)
	}
	if len(reg.Pools) < 100 {
		t.Fatalf("expected >= 100 template pools, got %d", len(reg.Pools))
	}
	if len(reg.ProcessorLists) < 20 {
		t.Fatalf("expected >= 20 processor lists, got %d", len(reg.ProcessorLists))
	}

	// Pool lookups with and without minecraft: prefix + empty/missing edge cases.
	if reg.GetPool("") != nil || reg.GetPool("minecraft:nonexistent_pool_xyz") != nil {
		t.Fatal("expected nil for empty or missing template pool")
	}
	p1 := reg.GetPool("ancient_city/city_center")
	p2 := reg.GetPool("minecraft:ancient_city/city_center")
	if p1 == nil || p1 != p2 {
		t.Fatalf("GetPool prefix normalization failed: %v vs %v", p1, p2)
	}
	wantExpanded := 0
	for _, we := range p1.Elements {
		wantExpanded += we.Weight
	}
	if len(p1.Expanded) != wantExpanded || wantExpanded == 0 {
		t.Fatalf("pool Expanded len = %d, want sum of weights %d", len(p1.Expanded), wantExpanded)
	}

	// Processor resolution: named reference, empty, and inline override.
	if procs := reg.ResolveProcessors(PoolElementDef{ProcessorsRef: "minecraft:empty"}); procs != nil {
		t.Fatalf("expected nil for minecraft:empty processors, got %v", procs)
	}
	namedProcs := reg.ResolveProcessors(PoolElementDef{ProcessorsRef: "trail_ruins_houses_archaeology"})
	if len(namedProcs) == 0 {
		t.Fatal("expected non-empty processor list for trail_ruins_houses_archaeology")
	}
	inlineProcs := []ProcessorDef{{ProcessorType: "minecraft:nop"}}
	gotInline := reg.ResolveProcessors(PoolElementDef{
		ProcessorsRef:    "trail_ruins_houses_archaeology",
		InlineProcessors: inlineProcs,
	})
	if len(gotInline) != 1 || gotInline[0].ProcessorType != "minecraft:nop" {
		t.Fatalf("InlineProcessors should take precedence over ProcessorsRef, got %+v", gotInline)
	}

	// MthFastInvSqrt, BeardContribution, and BuryContribution invariants.
	for _, x := range []float64{0.25, 1.0, 2.0, 4.0, 16.0, 100.0} {
		got := MthFastInvSqrt(x)
		want := 1.0 / math.Sqrt(x)
		if math.Abs(got-want)/want > 0.01 {
			t.Fatalf("MthFastInvSqrt(%v) = %v, want ~%v", x, got, want)
		}
	}
	if got := BeardContribution(12, 0, 0, 0); got != 0.0 {
		t.Fatalf("BeardContribution outside kernel (+12) = %v, want 0", got)
	}
	if got := BeardContribution(-13, 0, 0, 0); got != 0.0 {
		t.Fatalf("BeardContribution outside kernel (-13) = %v, want 0", got)
	}
	belowGround := BeardContribution(0, -1, 0, -2)
	aboveGround := BeardContribution(0, 1, 0, 2)
	if belowGround <= 0 {
		t.Fatalf("BeardContribution below ground = %v, want > 0", belowGround)
	}
	if aboveGround >= 0 {
		t.Fatalf("BeardContribution above ground = %v, want < 0", aboveGround)
	}
	// Horizontal radial symmetry in dx/dz.
	if a, b := BeardContribution(3, 0, -2, -1), BeardContribution(-3, 0, 2, -1); math.Abs(a-b) > 1e-12 {
		t.Fatalf("BeardContribution not symmetric in (dx,dz): %v vs %v", a, b)
	}

	if got := BuryContribution(0, 0, 0); got != 1.0 {
		t.Fatalf("BuryContribution(0,0,0) = %v, want 1.0", got)
	}
	if got := BuryContribution(3, 0, 0); math.Abs(got-0.5) > 1e-12 {
		t.Fatalf("BuryContribution(3,0,0) = %v, want 0.5", got)
	}
	if got := BuryContribution(6, 0, 0); got != 0.0 {
		t.Fatalf("BuryContribution(6,0,0) = %v, want 0.0", got)
	}
	if got := BuryContribution(10, 10, 10); got != 0.0 {
		t.Fatalf("BuryContribution(10,10,10) = %v, want 0.0", got)
	}

	// Template full parsing (including JigsawBlockTag) and algebraic rotation/mirror group laws.
	raw, err := EmbeddedStructureTemplate("village/plains/town_centers/plains_fountain_01")
	if err != nil {
		t.Fatalf("EmbeddedStructureTemplate: %v", err)
	}
	palettes, _, size, err := LoadResolvedTemplateFullBytes(raw, func(name string, props map[string]string) (uint16, bool) {
		return 1, true
	})
	if err != nil {
		t.Fatalf("LoadResolvedTemplateFullBytes: %v", err)
	}
	if len(palettes) == 0 || len(palettes[0]) == 0 || size[0] <= 0 || size[1] <= 0 || size[2] <= 0 {
		t.Fatalf("unexpected fountain template palettes=%d size=%v", len(palettes), size)
	}
	jigsawCount := 0
	for _, b := range palettes[0] {
		if b.Jigsaw != nil {
			jigsawCount++
			if b.Jigsaw.Orientation == "" || b.Jigsaw.Pool == "" || (b.Jigsaw.Joint != "rollable" && b.Jigsaw.Joint != "aligned") {
				t.Fatalf("invalid jigsaw block tag: %+v", b.Jigsaw)
			}
		}
	}
	if jigsawCount == 0 {
		t.Fatal("expected plains_fountain_01 template to contain jigsaw blocks")
	}

	// Group laws for TransformBlockPos and TransformEntityPos.
	pivot := [3]int{3, 0, 5}
	blockPt := [3]int{2, 7, 9}
	// 4x clockwise_90 == identity.
	p := blockPt
	for i := 0; i < 4; i++ {
		p = TransformBlockPos(p, "none", 1, pivot)
	}
	if p != blockPt {
		t.Fatalf("4x clockwise_90 block pos = %v, want %v", p, blockPt)
	}
	// 2x clockwise_180 == identity.
	p = TransformBlockPos(TransformBlockPos(blockPt, "none", 2, pivot), "none", 2, pivot)
	if p != blockPt {
		t.Fatalf("2x clockwise_180 block pos = %v, want %v", p, blockPt)
	}
	// clockwise_90 + counterclockwise_90 == identity.
	p = TransformBlockPos(TransformBlockPos(blockPt, "none", 1, pivot), "none", 3, pivot)
	if p != blockPt {
		t.Fatalf("cw90+ccw90 block pos = %v, want %v", p, blockPt)
	}
	// Double mirror == identity.
	for _, m := range []string{"left_right", "front_back"} {
		if got := TransformBlockPos(TransformBlockPos(blockPt, m, 0, pivot), m, 0, pivot); got != blockPt {
			t.Fatalf("double mirror %s block pos = %v, want %v", m, got, blockPt)
		}
	}

	// Same group laws for TransformEntityPos.
	entPt := [3]float64{2.25, 7.5, 9.75}
	ep := entPt
	for i := 0; i < 4; i++ {
		ep = TransformEntityPos(ep, "none", 1, pivot)
	}
	for i := 0; i < 3; i++ {
		if math.Abs(ep[i]-entPt[i]) > 1e-9 {
			t.Fatalf("4x clockwise_90 entity pos = %v, want %v", ep, entPt)
		}
	}
	ep = TransformEntityPos(TransformEntityPos(entPt, "none", 1, pivot), "none", 3, pivot)
	for i := 0; i < 3; i++ {
		if math.Abs(ep[i]-entPt[i]) > 1e-9 {
			t.Fatalf("cw90+ccw90 entity pos = %v, want %v", ep, entPt)
		}
	}
	for _, m := range []string{"left_right", "front_back"} {
		ep = TransformEntityPos(TransformEntityPos(entPt, m, 0, pivot), m, 0, pivot)
		for i := 0; i < 3; i++ {
			if math.Abs(ep[i]-entPt[i]) > 1e-9 {
				t.Fatalf("double mirror %s entity pos = %v, want %v", m, ep, entPt)
			}
		}
	}
}

// --- 5. StructureSets, RandomSpread, ConcentricRings, ExclusionZone (structures.go) ---

func TestStructureSetsPlacementReducersRingsAndExclusion(t *testing.T) {
	sets, err := LoadStructureSets()
	if err != nil {
		t.Fatalf("LoadStructureSets: %v", err)
	}
	for _, required := range []string{
		"minecraft:villages",
		"minecraft:strongholds",
		"minecraft:pillager_outposts",
		"minecraft:mineshafts",
		"minecraft:ruined_portals",
		"minecraft:ancient_cities",
		"minecraft:nether_complexes",
		"minecraft:end_cities",
	} {
		if sets.Sets[required] == nil {
			t.Fatalf("missing required structure set %s", required)
		}
		if len(sets.StructuresInSet(required)) == 0 {
			t.Fatalf("structure set %s expanded to 0 structures", required)
		}
	}
	if len(sets.SetOrder()) != len(sets.Sets) {
		t.Fatalf("SetOrder len %d != Sets len %d", len(sets.SetOrder()), len(sets.Sets))
	}

	// Verify BiomesFor resolves tags to minecraft:-prefixed biome names.
	for _, def := range sets.StructuresInSet("minecraft:villages") {
		biomes := sets.BiomesFor(def)
		if len(biomes) == 0 {
			t.Fatalf("BiomesFor(%s) returned empty", def.Name)
		}
		for _, b := range biomes {
			if !strings.HasPrefix(b, "minecraft:") {
				t.Fatalf("BiomesFor(%s) returned unprefixed biome %q", def.Name, b)
			}
		}
	}

	// Verify RandomSpread bounds for both linear and triangular spreads (including negative coords).
	for _, spreadType := range []string{"linear", "triangular"} {
		rs := &RandomSpread{
			Salt:       10387312,
			Spacing:    34,
			Separation: 8,
			SpreadType: spreadType,
			Frequency:  1.0,
			FreqMethod: "default",
		}
		for _, rCoord := range [][2]int32{{-3, -2}, {-1, 0}, {0, 0}, {2, 5}} {
			rx, rz := rCoord[0], rCoord[1]
			p1 := rs.PotentialChunk(12345, rx*34, rz*34)
			p2 := rs.PotentialChunk(12345, rx*34+17, rz*34+33)
			if p1 != p2 {
				t.Fatalf("RandomSpread(%s) not region-invariant: %v vs %v", spreadType, p1, p2)
			}
			minX, maxX := rx*34, rx*34+int32(34-8)-1
			minZ, maxZ := rz*34, rz*34+int32(34-8)-1
			if p1[0] < minX || p1[0] > maxX || p1[1] < minZ || p1[1] > maxZ {
				t.Fatalf("RandomSpread(%s) chunk %v outside [%d..%d]x[%d..%d]", spreadType, p1, minX, maxX, minZ, maxZ)
			}
		}
	}

	// Verify all four frequency reducers + full frequency + unknown reducer.
	for _, method := range []string{"default", "legacy_type_1", "legacy_type_2", "legacy_type_3"} {
		rs := &RandomSpread{
			Salt:       165745296,
			Spacing:    16,
			Separation: 4,
			SpreadType: "linear",
			Frequency:  0.2,
			FreqMethod: method,
		}
		allowed := 0
		total := 0
		for cx := int32(-10); cx < 10; cx++ {
			for cz := int32(-10); cz < 10; cz++ {
				a := rs.frequencyAllows(12345, cx*16, cz*16)
				b := rs.frequencyAllows(12345, cx*16, cz*16)
				if a != b {
					t.Fatalf("frequencyAllows(%s) non-deterministic at (%d,%d)", method, cx, cz)
				}
				if a {
					allowed++
				}
				total++
			}
		}
		if allowed == 0 || allowed == total {
			t.Fatalf("frequencyAllows(%s) at freq=0.2 passed %d/%d chunks; expected partial pass rate", method, allowed, total)
		}
	}
	fullFreq := &RandomSpread{Frequency: 1.0, FreqMethod: "unknown"}
	if !fullFreq.frequencyAllows(12345, 0, 0) {
		t.Fatal("frequency >= 1.0 must always allow")
	}
	unknownFreq := &RandomSpread{Frequency: 0.5, FreqMethod: "unsupported"}
	if unknownFreq.frequencyAllows(12345, 0, 0) {
		t.Fatal("unknown frequency reducer must return false")
	}

	// ConcentricRings strongholds: 128 positions, deterministic, biome snapping under -race.
	rawRings := sets.StrongholdRingPositions(12345, nil)
	if len(rawRings) != 128 {
		t.Fatalf("StrongholdRingPositions len = %d, want 128", len(rawRings))
	}
	rawRings2 := sets.StrongholdRingPositions(12345, nil)
	for i := range rawRings {
		if rawRings[i] != rawRings2[i] {
			t.Fatalf("StrongholdRingPositions non-deterministic at %d: %v vs %v", i, rawRings[i], rawRings2[i])
		}
	}
	strongholdSet := sets.Sets["minecraft:strongholds"]
	if !strongholdSet.IsStartChunk(12345, rawRings[0][0], rawRings[0][1]) {
		t.Fatalf("expected strongholds.IsStartChunk true at first ring anchor %v", rawRings[0])
	}
	// First ring radius (distance=32): 4*32 +/- 1.25*32 = [88..168] chunks from origin.
	dist0 := math.Hypot(float64(rawRings[0][0]), float64(rawRings[0][1]))
	if dist0 < 80 || dist0 > 180 {
		t.Fatalf("first stronghold distance = %.1f chunks, want within [80, 180]", dist0)
	}

	// Biome-snapped rings with concurrent-safe biome lookup.
	mockBiomeAtQuart := func(qx, qy, qz int) string {
		if (qx+qz)&1 == 0 {
			return "minecraft:plains"
		}
		return "minecraft:ocean"
	}
	snapped1 := sets.StrongholdRingPositions(12345, mockBiomeAtQuart)
	snapped2 := sets.StrongholdRingPositions(12345, mockBiomeAtQuart)
	if len(snapped1) != 128 {
		t.Fatalf("snapped StrongholdRingPositions len = %d, want 128", len(snapped1))
	}
	for i := range snapped1 {
		if snapped1[i] != snapped2[i] {
			t.Fatalf("snapped StrongholdRingPositions non-deterministic at %d", i)
		}
		// Snapping searches within radius 28 quarts = 7 chunks.
		dx := snapped1[i][0] - rawRings[i][0]
		dz := snapped1[i][1] - rawRings[i][1]
		if dx < -8 || dx > 8 || dz < -8 || dz > 8 {
			t.Fatalf("snapped stronghold %d moved too far: raw=%v snapped=%v", i, rawRings[i], snapped1[i])
		}
	}
	if !sets.IsStartChunkWithBiomes("strongholds", 12345, snapped1[0][0], snapped1[0][1], mockBiomeAtQuart) {
		t.Fatalf("IsStartChunkWithBiomes failed for snapped stronghold %v", snapped1[0])
	}

	// ExclusionZone: pillager_outposts excludes chunks within 10 chunks of any village start.
	outposts := sets.Sets["minecraft:pillager_outposts"]
	villages := sets.Sets["minecraft:villages"]
	if outposts.Placement.ExclusionZone == nil || outposts.Placement.ExclusionZone.other != villages {
		t.Fatalf("expected pillager_outposts exclusion zone referencing villages, got %+v", outposts.Placement.ExclusionZone)
	}
	// Find a real village start chunk and verify ExclusionZone forbids placement on/near it.
	villageStart := villages.Placement.RandomSpread.PotentialChunk(12345, 0, 0)
	if !villages.IsStartChunk(12345, villageStart[0], villageStart[1]) {
		t.Fatalf("expected village start at %v", villageStart)
	}
	ez := outposts.Placement.ExclusionZone
	if !ez.isPlacementForbidden(12345, villageStart[0], villageStart[1]) {
		t.Fatalf("ExclusionZone should forbid exact village start %v", villageStart)
	}
	if !ez.isPlacementForbidden(12345, villageStart[0]+int32(ez.ChunkCount), villageStart[1]-int32(ez.ChunkCount)) {
		t.Fatalf("ExclusionZone should forbid corner at distance %d from village start %v", ez.ChunkCount, villageStart)
	}
	if outposts.IsStartChunk(12345, villageStart[0], villageStart[1]) {
		t.Fatalf("pillager_outposts.IsStartChunk must be false at village start %v", villageStart)
	}

	// SampleStartHeight: constant vs uniform.
	constDef := &StructureDef{StartHeight: []byte(`{"absolute": 32}`)}
	if got := constDef.SampleStartHeight(NewLegacy(1)); got != 32 {
		t.Fatalf("constant SampleStartHeight = %d, want 32", got)
	}
	unifDef := &StructureDef{StartHeight: []byte(`{"type":"minecraft:uniform","min_inclusive":{"absolute":-16},"max_inclusive":{"absolute":16}}`)}
	rng := NewLegacy(42)
	for i := 0; i < 32; i++ {
		y := unifDef.SampleStartHeight(rng)
		if y < -16 || y > 16 {
			t.Fatalf("uniform SampleStartHeight = %d, out of [-16, 16]", y)
		}
	}
}

// --- 6. Nether & End density loaders + concurrent -race safety (loader.go) ---

func TestNetherAndEndFinalDensityEvaluationAndRaceSafety(t *testing.T) {
	netherOD, err := LoadNetherFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadNetherFinalDensity: %v", err)
	}
	if netherOD.MinY != 0 || netherOD.Height != 128 || netherOD.Final == nil {
		t.Fatalf("unexpected nether bounds/final: minY=%d height=%d final=%v", netherOD.MinY, netherOD.Height, netherOD.Final != nil)
	}
	if netherOD.Temperature == nil || netherOD.Humidity == nil || netherOD.Surface == nil {
		t.Fatal("expected nether climate router and surface sampler to be populated")
	}
	if rule, err := netherOD.SurfaceRule(); err != nil || rule == nil {
		t.Fatalf("nether SurfaceRule() = (%v, %v), want non-nil rule and nil error", rule != nil, err)
	}

	endOD, err := LoadEndFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadEndFinalDensity: %v", err)
	}
	if endOD.MinY != 0 || endOD.Height != 128 || endOD.Final == nil || endOD.Erosion == nil {
		t.Fatalf("unexpected end bounds/router: minY=%d height=%d final=%v erosion=%v",
			endOD.MinY, endOD.Height, endOD.Final != nil, endOD.Erosion != nil)
	}
	if rule, err := endOD.SurfaceRule(); err != nil || rule == nil {
		t.Fatalf("end SurfaceRule() = (%v, %v), want non-nil rule and nil error", rule != nil, err)
	}

	// Nether sanity: must contain both solid rock (>0) and open air cavity (<0).
	netherCoords := [][3]int{
		{0, 4, 0}, {0, 64, 0}, {0, 124, 0},
		{128, 32, -96}, {-256, 72, 144}, {48, 96, 48},
		{-32, 16, -32}, {80, 50, -40},
	}
	netherWant := make([]float64, len(netherCoords))
	var netherPos, netherNeg bool
	for i, c := range netherCoords {
		v := netherOD.Final.Compute(FunctionContext{X: float64(c[0]), Y: float64(c[1]), Z: float64(c[2])})
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("nether Final.Compute(%v) = %v", c, v)
		}
		netherWant[i] = v
		if v > 0 {
			netherPos = true
		} else if v < 0 {
			netherNeg = true
		}
	}
	if !netherPos || !netherNeg {
		t.Fatalf("expected nether samples to include both solid (>0: %v) and air (<0: %v)", netherPos, netherNeg)
	}

	// End sanity: main island at (0, 56, 0) is solid (>0); void ring at (400, 56, 0) is empty (<0).
	endCoords := [][3]int{
		{0, 56, 0}, {16, 56, -16}, {400, 56, 0}, {-400, 56, 0},
		{1500, 60, 1500}, {-1800, 60, 1200}, {0, 10, 0}, {0, 110, 0},
	}
	endWant := make([]float64, len(endCoords))
	for i, c := range endCoords {
		v := endOD.Final.Compute(FunctionContext{X: float64(c[0]), Y: float64(c[1]), Z: float64(c[2])})
		if math.IsNaN(v) || math.IsInf(v, 0) {
			t.Fatalf("end Final.Compute(%v) = %v", c, v)
		}
		endWant[i] = v
	}
	if endWant[0] <= 0 {
		t.Fatalf("expected End main island (0,56,0) solid (>0), got %v", endWant[0])
	}
	if endWant[2] >= 0 {
		t.Fatalf("expected End void ring (400,56,0) empty (<0), got %v", endWant[2])
	}

	// Concurrent -race safety and bit-exact determinism across 8 goroutines.
	const workers = 8
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func(id int) {
			defer wg.Done()
			for iter := 0; iter < 4; iter++ {
				for i, c := range netherCoords {
					ctx := FunctionContext{X: float64(c[0]), Y: float64(c[1]), Z: float64(c[2])}
					got := netherOD.Final.Compute(ctx)
					if got != netherWant[i] {
						t.Errorf("worker %d nether Final(%v) = %v, want %v", id, c, got, netherWant[i])
					}
					_ = netherOD.Temperature.Compute(ctx)
					_ = netherOD.Humidity.Compute(ctx)
				}
				for i, c := range endCoords {
					ctx := FunctionContext{X: float64(c[0]), Y: float64(c[1]), Z: float64(c[2])}
					got := endOD.Final.Compute(ctx)
					if got != endWant[i] {
						t.Errorf("worker %d end Final(%v) = %v, want %v", id, c, got, endWant[i])
					}
					_ = endOD.Erosion.Compute(ctx)
				}
			}
		}(w)
	}
	wg.Wait()
}
