package worldgen

import (
	"math"
	"slices"
	"sync"
	"testing"
)

func TestEndIslandDFConcurrentParity(t *testing.T) {
	ref := NewEndIslandDF(12345)
	coords := make([][2]int, 0, 256)
	for x := -64; x <= 64; x += 4 {
		for z := -64; z <= 64; z += 16 {
			coords = append(coords, [2]int{x, z})
		}
	}
	for x := 1000; x <= 1128; x += 8 {
		for z := -32; z <= 32; z += 8 {
			coords = append(coords, [2]int{x, z})
		}
	}
	coords = append(coords, [2]int{1_000_000, 0}, [2]int{1_000_000, 1_000_000})

	want := make([]float64, len(coords))
	for i, c := range coords {
		want[i] = ref.Compute(FunctionContext{X: float64(c[0]), Y: 64, Z: float64(c[1])})
	}

	// Run 16 goroutines concurrently against a fresh EndIslandDF to exercise
	// both cold misses and hot-spot contention under -race.
	df := NewEndIslandDF(12345)
	var wg sync.WaitGroup
	errs := make(chan string, 16)
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for round := 0; round < 4; round++ {
				for idx := range coords {
					i := (idx + id*17 + round*31) % len(coords)
					got := df.Compute(FunctionContext{X: float64(coords[i][0]), Y: float64(round * 16), Z: float64(coords[i][1])})
					if math.IsNaN(want[i]) {
						if !math.IsNaN(got) {
							errs <- "expected NaN, got finite"
							return
						}
						continue
					}
					if math.Float64bits(got) != math.Float64bits(want[i]) {
						errs <- "EndIslandDF concurrent mismatch"
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
}

func TestCache2DBitExactAndConcurrentParity(t *testing.T) {
	// Verify isPure2D rejects Y-dependent and Interpolated nodes.
	if isPure2D(YClampedGradient{FromY: -64, ToY: 320, FromV: 1, ToV: -1}) {
		t.Fatal("isPure2D returned true for YClampedGradient")
	}
	if isPure2D(&Interpolated{Inner: Constant(1), Index: 0}) {
		t.Fatal("isPure2D returned true for Interpolated")
	}
	if isPure2D(FindTopSurface{Density: Constant(1), UpperBound: Constant(64), LowerBound: -64, CellHeight: 8}) {
		t.Fatal("isPure2D returned true for FindTopSurface")
	}

	// Verify cache2D matches unwrapped evaluation bit-for-bit across negative,
	// positive, quart-aligned, fractional, and signed-zero coordinates.
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	inner, ok := od.Continentalness.(*cache2D)
	if !ok {
		t.Fatalf("expected od.Continentalness to be *cache2D, got %T", od.Continentalness)
	}

	testPoints := [][3]float64{
		{0, -64, 0},
		{math.Copysign(0, -1), 0, 0},
		{-17, 64, 35},
		{17, -40, -35},
		{64, 128, 64},
		{128, 200, -128},
		{12.5, 64, -7.25},
		{-1024, 0, 2048},
	}
	wantBits := make([]uint64, len(testPoints))
	for i, p := range testPoints {
		unwrapped := inner.inner.Compute(FunctionContext{X: p[0], Y: p[1], Z: p[2]})
		cached := od.Continentalness.Compute(FunctionContext{X: p[0], Y: p[1], Z: p[2]})
		if math.Float64bits(unwrapped) != math.Float64bits(cached) {
			t.Fatalf("cache2D mismatch at %v: got 0x%016x, want 0x%016x", p, math.Float64bits(cached), math.Float64bits(unwrapped))
		}
		wantBits[i] = math.Float64bits(unwrapped)
	}

	// Concurrent stress test under -race across all cached 2D routers,
	// including 128-goroutine contention mirroring ConcentricRings.RingPositions.
	var wg sync.WaitGroup
	for g := 0; g < 128; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for r := 0; r < 8; r++ {
				for i, p := range testPoints {
					ctx := FunctionContext{X: p[0], Y: float64(-64 + ((id+r)&7)*32), Z: p[2]}
					got := od.Continentalness.Compute(ctx)
					if math.Float64bits(got) != wantBits[i] {
						t.Errorf("concurrent cache2D mismatch at %v: got 0x%016x, want 0x%016x", p, math.Float64bits(got), wantBits[i])
						return
					}
					_ = od.Erosion.Compute(ctx)
					_ = od.Weirdness.Compute(ctx)
					_ = od.Depth.Compute(ctx)
				}
				// Also exercise colliding/evicting slots across 128 goroutines.
				qx := float64(((id*13 + r*7) - 512) * 4)
				qz := float64(((id*17 - r*11) - 512) * 4)
				_ = od.Continentalness.Compute(FunctionContext{X: qx, Y: 0, Z: qz})
			}
		}(g)
	}
	wg.Wait()
}

func BenchmarkCache2DParallelHit(b *testing.B) {
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		b.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	// Warm a 16x16 block region so every parallel lookup hits the lock-free cache.
	for x := 0; x < 16; x++ {
		for z := 0; z < 16; z++ {
			_ = od.Continentalness.Compute(FunctionContext{X: float64(x), Y: 0, Z: float64(z)})
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			x := float64(i & 15)
			z := float64((i >> 4) & 15)
			_ = od.Continentalness.Compute(FunctionContext{X: x, Y: 64, Z: z})
			i++
		}
	})
}

func BenchmarkCache2DParallelMixed(b *testing.B) {
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		b.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			// Stride across quart-aligned coords wider than 64x64 to mix hits and evictions.
			x := float64(((i * 3) & 255) * 4)
			z := float64(((i * 5) & 255) * 4)
			_ = od.Continentalness.Compute(FunctionContext{X: x, Y: 0, Z: z})
			i++
		}
	})
}

func TestLoaderUnprefixedNodeTypes(t *testing.T) {
	l := &Loader{rs: NewRandomState(12345), dfCache: make(map[string]DensityFunction)}
	cases := []struct {
		name string
		node map[string]any
		want float64
	}{
		{
			name: "add",
			node: map[string]any{"type": "add", "argument1": 2.0, "argument2": 3.0},
			want: 5.0,
		},
		{
			name: "mul",
			node: map[string]any{"type": "mul", "argument1": 2.0, "argument2": 3.0},
			want: 6.0,
		},
		{
			name: "min",
			node: map[string]any{"type": "min", "argument1": 2.0, "argument2": 3.0},
			want: 2.0,
		},
		{
			name: "max",
			node: map[string]any{"type": "max", "argument1": 2.0, "argument2": 3.0},
			want: 3.0,
		},
		{
			name: "abs",
			node: map[string]any{"type": "abs", "argument": -4.5},
			want: 4.5,
		},
	}
	for _, tc := range cases {
		df, err := l.parseNode(tc.node)
		if err != nil {
			t.Fatalf("parseNode(%s): %v", tc.name, err)
		}
		if got := df.Compute(FunctionContext{}); got != tc.want {
			t.Fatalf("%s = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Verify shift_a and shift_b parse cleanly without "minecraft:" prefix.
	for _, typ := range []string{"shift_a", "shift_b"} {
		df, err := l.parseNode(map[string]any{"type": typ, "argument": "minecraft:offset"})
		if err != nil {
			t.Fatalf("parseNode(%s): %v", typ, err)
		}
		if v := df.Compute(FunctionContext{X: 16, Z: -32}); math.IsNaN(v) {
			t.Fatalf("%s returned NaN", typ)
		}
	}
}

func TestAquiferBoundedConcurrencyParity(t *testing.T) {
	od, err := LoadOverworldFinalDensity(12345)
	if err != nil {
		t.Fatalf("LoadOverworldFinalDensity: %v", err)
	}
	picker := OverworldFluidPicker(od.SeaLevel)
	xp, isXoro := od.AquiferRandom.(*xoroshiroPositional)

	for _, chunk := range [][2]int{{0, 0}, {16, -40}, {-134, 158}} {
		aq := NewAquifer(od, chunk[0], chunk[1], picker)
		// Recompute sequentially into a fresh copy and assert bit-exact equality.
		seq := &Aquifer{
			od:                 aq.od,
			global:             aq.global,
			firstNoiseX:        aq.firstNoiseX,
			firstNoiseZ:        aq.firstNoiseZ,
			minGridX:           aq.minGridX,
			minGridY:           aq.minGridY,
			minGridZ:           aq.minGridZ,
			gridSizeX:          aq.gridSizeX,
			gridSizeY:          aq.gridSizeY,
			gridSizeZ:          aq.gridSizeZ,
			locations:          make([]aquiferPos, len(aq.locations)),
			status:             make([]FluidStatus, len(aq.status)),
			skipSamplingAboveY: aq.skipSamplingAboveY,
		}
		maxGridY := aq.minGridY + aq.gridSizeY - 1
		topUsedGridY := min(aquiferGridY(aq.skipSamplingAboveY+1)+1, maxGridY)
		seq.fillGridStride(xp, isXoro, topUsedGridY, 0, 1)

		if !slices.Equal(aq.locations, seq.locations) {
			t.Fatalf("chunk %v: aquifer locations differ between bounded parallel and sequential", chunk)
		}
		if !slices.Equal(aq.status, seq.status) {
			t.Fatalf("chunk %v: aquifer status differs between bounded parallel and sequential", chunk)
		}
		ReleaseAquifer(aq)
	}

	// Concurrent NewAquifer/ReleaseAquifer calls under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 4; i++ {
				aq := NewAquifer(od, id+i, -id, picker)
				_, _ = aq.ComputeSubstance((id+i)*16+4, 30, -id*16+4, -1.0)
				ReleaseAquifer(aq)
			}
		}(g)
	}
	wg.Wait()
}

func TestDeduplicatedAssetsLoadFromArchives(t *testing.T) {
	tmpl := GetTemplate("plains_small_house_1")
	if tmpl == nil {
		t.Fatal("GetTemplate(\"plains_small_house_1\") returned nil")
	}
	if len(tmpl.Blocks) == 0 || tmpl.Size[0] <= 0 || tmpl.Size[1] <= 0 || tmpl.Size[2] <= 0 {
		t.Fatalf("unexpected template shape: size=%v blocks=%d", tmpl.Size, len(tmpl.Blocks))
	}

	for _, name := range []string{
		"ruined_portal/portal_1",
		"ruined_portal/giant_portal_1",
		"underwater_ruin/big_brick_1",
		"underwater_ruin/warm_8",
		"village/plains/houses/plains_small_house_1",
		"village/plains/streets/straight_01",
		"village/plains/town_centers/plains_meeting_point_1",
	} {
		raw, err := EmbeddedStructureTemplate(name)
		if err != nil || len(raw) == 0 {
			t.Fatalf("EmbeddedStructureTemplate(%q) = len %d, err %v", name, len(raw), err)
		}
	}

	wantTag := []string{
		"minecraft:bedrock",
		"minecraft:spawner",
		"minecraft:chest",
		"minecraft:end_portal_frame",
		"minecraft:reinforced_deepslate",
		"minecraft:trial_spawner",
		"minecraft:vault",
	}
	gotTag, err := FeaturesCannotReplace()
	if err != nil {
		t.Fatalf("FeaturesCannotReplace: %v", err)
	}
	if !slices.Equal(gotTag, wantTag) {
		t.Fatalf("FeaturesCannotReplace() = %v, want %v", gotTag, wantTag)
	}
	// Ensure caller mutation cannot corrupt the cached FeatureSet slice.
	gotTag[0] = "mutated"
	gotAgain, err := FeaturesCannotReplace()
	if err != nil || !slices.Equal(gotAgain, wantTag) {
		t.Fatalf("FeaturesCannotReplace mutated shared slice: got %v, err %v", gotAgain, err)
	}
}
