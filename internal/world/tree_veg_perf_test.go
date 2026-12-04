package world

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"sync"
	"testing"

	"regionio/internal/worldgen"
)

func buildFlatTreeBenchChunks(biomeName string, floorY int, topState, subState uint16) ([]*Chunk, map[[2]int32]*worldgenTopY) {
	bID := biomeID(biomeName)
	chunks := make([]*Chunk, 0, 9)
	topYs := make(map[[2]int32]*worldgenTopY, 9)
	for cx := int32(-1); cx <= 1; cx++ {
		for cz := int32(-1); cz <= 1; cz++ {
			c := NewChunk(cx, cz, bID)
			for z := 0; z < 16; z++ {
				for x := 0; x < 16; x++ {
					for y := floorY - 4; y < floorY; y++ {
						c.setBlockRaw(x, y, z, subState)
					}
					c.setBlockRaw(x, floorY, z, topState)
				}
			}
			chunks = append(chunks, c)
			topYs[[2]int32{cx, cz}] = freezeWorldgenTopY(c)
		}
	}
	return chunks, topYs
}

func buildCavePatchBenchChunks(biomeName string, floorY, ceilY int) ([]*Chunk, map[[2]int32]*worldgenTopY) {
	bID := biomeID(biomeName)
	chunks := make([]*Chunk, 0, 9)
	topYs := make(map[[2]int32]*worldgenTopY, 9)
	for cx := int32(-1); cx <= 1; cx++ {
		for cz := int32(-1); cz <= 1; cz++ {
			c := NewChunk(cx, cz, bID)
			for z := 0; z < 16; z++ {
				for x := 0; x < 16; x++ {
					for y := floorY - 5; y <= floorY; y++ {
						c.setBlockRaw(x, y, z, StateStone)
					}
					for y := ceilY; y <= ceilY+5; y++ {
						c.setBlockRaw(x, y, z, StateStone)
					}
				}
			}
			chunks = append(chunks, c)
			topYs[[2]int32{cx, cz}] = freezeWorldgenTopY(c)
		}
	}
	return chunks, topYs
}

func hashChunkWindow(chunks []*Chunk) string {
	h := sha256.New()
	for _, c := range chunks {
		h.Write([]byte(hashChunkFullState(c)))
		hm := c.ParityHeightmaps()
		var buf [2]byte
		for m := 0; m < 3; m++ {
			for i := 0; i < 256; i++ {
				binary.LittleEndian.PutUint16(buf[:], uint16(hm[m][i]))
				h.Write(buf[:])
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func benchTreeConfig(b *testing.B, cfgName, biomeName string, topState, subState uint16) {
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		b.Fatal(err)
	}
	cfg, err := set.Tree(cfgName)
	if err != nil {
		b.Fatal(err)
	}
	baseChunks, topYs := buildFlatTreeBenchChunks(biomeName, 63, topState, subState)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		reg, err := newDecorationRegionWithTopY(cloneOverworldWindow(baseChunks), topYs)
		if err != nil {
			b.Fatal(err)
		}
		if err := reg.setSource(0, 0); err != nil {
			b.Fatal(err)
		}
		rng := worldgen.NewXoroshiro(int64(1000 + i))
		if err := reg.placeTree(set, rng, worldgen.FeaturePosition{X: 8, Y: 64, Z: 8}, cfg); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkTreePlaceOak(b *testing.B) {
	benchTreeConfig(b, "minecraft:oak_bees_005", "minecraft:forest", StateGrass, StateDirt)
}

func BenchmarkTreePlaceFancyOak(b *testing.B) {
	benchTreeConfig(b, "minecraft:fancy_oak_bees_005", "minecraft:forest", StateGrass, StateDirt)
}

func BenchmarkTreePlaceDarkOak(b *testing.B) {
	benchTreeConfig(b, "minecraft:dark_oak_leaf_litter", "minecraft:dark_forest", StateGrass, StateDirt)
}

func BenchmarkTreePlaceMegaPine(b *testing.B) {
	benchTreeConfig(b, "minecraft:mega_pine", "minecraft:old_growth_pine_taiga", StateGrass, StateDirt)
}

func BenchmarkTreePlaceMegaJungle(b *testing.B) {
	benchTreeConfig(b, "minecraft:mega_jungle_tree", "minecraft:jungle", StateGrass, StateDirt)
}

func BenchmarkTreePlaceCherry(b *testing.B) {
	benchTreeConfig(b, "minecraft:cherry_bees_005", "minecraft:cherry_grove", StateGrass, StateDirt)
}

func BenchmarkTreePlaceMangrove(b *testing.B) {
	mud, ok := nameToStateID("minecraft:mud", nil)
	if !ok {
		b.Fatal("missing mud")
	}
	benchTreeConfig(b, "minecraft:mangrove", "minecraft:mangrove_swamp", mud, mud)
}

func BenchmarkTreePlacePaleOak(b *testing.B) {
	benchTreeConfig(b, "minecraft:pale_oak_creaking", "minecraft:pale_garden", StateGrass, StateDirt)
}

func BenchmarkTreePlaceFallen(b *testing.B) {
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		b.Fatal(err)
	}
	cfg, err := set.FallenTree("minecraft:fallen_oak_tree")
	if err != nil {
		b.Fatal(err)
	}
	baseChunks, topYs := buildFlatTreeBenchChunks("minecraft:forest", 63, StateGrass, StateDirt)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		reg, err := newDecorationRegionWithTopY(cloneOverworldWindow(baseChunks), topYs)
		if err != nil {
			b.Fatal(err)
		}
		if err := reg.setSource(0, 0); err != nil {
			b.Fatal(err)
		}
		rng := worldgen.NewXoroshiro(int64(2000 + i))
		if err := reg.placeFallenTree(set, rng, worldgen.FeaturePosition{X: 8, Y: 64, Z: 8}, cfg); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkVegetationPatchMoss(b *testing.B) {
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		b.Fatal(err)
	}
	cfg, err := set.VegetationPatch("minecraft:moss_patch")
	if err != nil {
		b.Fatal(err)
	}
	baseChunks, topYs := buildCavePatchBenchChunks("minecraft:lush_caves", 10, 26)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		reg, err := newDecorationRegionWithTopY(cloneOverworldWindow(baseChunks), topYs)
		if err != nil {
			b.Fatal(err)
		}
		_ = reg.setSource(0, 0)
		rng := worldgen.NewXoroshiro(int64(3000 + i))
		reg.placeVegetationPatch(rng, worldgen.FeaturePosition{X: 8, Y: 11, Z: 8}, cfg, set, false)
	}
}

func BenchmarkVegetationPatchLushClay(b *testing.B) {
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		b.Fatal(err)
	}
	cfg, err := set.VegetationPatch("minecraft:clay_pool_with_dripleaves")
	if err != nil {
		b.Fatal(err)
	}
	baseChunks, topYs := buildCavePatchBenchChunks("minecraft:lush_caves", 10, 26)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		reg, err := newDecorationRegionWithTopY(cloneOverworldWindow(baseChunks), topYs)
		if err != nil {
			b.Fatal(err)
		}
		_ = reg.setSource(0, 0)
		rng := worldgen.NewXoroshiro(int64(4000 + i))
		reg.placeVegetationPatch(rng, worldgen.FeaturePosition{X: 8, Y: 11, Z: 8}, cfg, set, true)
	}
}

func BenchmarkVegetationClearGlowLichen(b *testing.B) {
	const seed int64 = 12345
	baseChunks, topYs := buildOverworldBaseWindowForBench(seed, 0, 0, 1)
	reg, err := newDecorationRegionWithTopY(cloneOverworldWindow(baseChunks), topYs)
	if err != nil {
		b.Fatal(err)
	}
	_ = reg.setSource(0, 0)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		reg.clearPreStageGlowLichen()
	}
}

func BenchmarkVegetationJavaHashSetOrder(b *testing.B) {
	makeGrid := func(r int) [][3]int {
		pts := make([][3]int, 0, (2*r+1)*(2*r+1))
		for dx := -r; dx <= r; dx++ {
			for dz := -r; dz <= r; dz++ {
				pts = append(pts, [3]int{8 + dx, 64, 8 + dz})
			}
		}
		return pts
	}
	small := makeGrid(2)  // 25
	medium := makeGrid(5) // 121
	large := makeGrid(10) // 441
	b.Run("Small25", func(b *testing.B) {
		b.ReportAllocs()
		var sink int
		for i := 0; i < b.N; i++ {
			out := javaHashSetOrder(small)
			sink += len(out)
		}
		if sink == -1 {
			b.Log(sink)
		}
	})
	b.Run("Medium121", func(b *testing.B) {
		b.ReportAllocs()
		var sink int
		for i := 0; i < b.N; i++ {
			out := javaHashSetOrder(medium)
			sink += len(out)
		}
		if sink == -1 {
			b.Log(sink)
		}
	})
	b.Run("Large441", func(b *testing.B) {
		b.ReportAllocs()
		var sink int
		for i := 0; i < b.N; i++ {
			out := javaHashSetOrder(large)
			sink += len(out)
		}
		if sink == -1 {
			b.Log(sink)
		}
	})
}

func BenchmarkVegetationStage9Full(b *testing.B) {
	const seed int64 = 12345
	baseChunks, topYs := buildOverworldBaseWindowForBench(seed, 0, 0, 1)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		reg, err := newDecorationRegionWithTopY(cloneOverworldWindow(baseChunks), topYs)
		if err != nil {
			b.Fatal(err)
		}
		if err := reg.setSource(0, 0); err != nil {
			b.Fatal(err)
		}
		if err := reg.placeScheduledVegetationPatches(seed); err != nil {
			b.Fatal(err)
		}
	}
}

func computeTreeVegScenarioHashes(t *testing.T) map[string]string {
	t.Helper()
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		t.Fatal(err)
	}
	mud, ok := nameToStateID("minecraft:mud", nil)
	if !ok {
		t.Fatal("missing mud")
	}
	out := make(map[string]string)

	type treeCase struct {
		name     string
		cfg      string
		biome    string
		top, sub uint16
		seeds    []int64
	}
	treeCases := []treeCase{
		{"tree_oak", "minecraft:oak_bees_005", "minecraft:forest", StateGrass, StateDirt, []int64{101, 102, 103}},
		{"tree_fancy_oak", "minecraft:fancy_oak_bees_005", "minecraft:forest", StateGrass, StateDirt, []int64{201, 202, 203}},
		{"tree_dark_oak", "minecraft:dark_oak_leaf_litter", "minecraft:dark_forest", StateGrass, StateDirt, []int64{301, 302}},
		{"tree_mega_pine", "minecraft:mega_pine", "minecraft:old_growth_pine_taiga", StateGrass, StateDirt, []int64{401, 402}},
		{"tree_mega_jungle", "minecraft:mega_jungle_tree", "minecraft:jungle", StateGrass, StateDirt, []int64{501, 502}},
		{"tree_cherry", "minecraft:cherry_bees_005", "minecraft:cherry_grove", StateGrass, StateDirt, []int64{601, 602}},
		{"tree_mangrove", "minecraft:mangrove", "minecraft:mangrove_swamp", mud, mud, []int64{701, 702}},
		{"tree_pale_oak", "minecraft:pale_oak_creaking", "minecraft:pale_garden", StateGrass, StateDirt, []int64{801, 802}},
		{"tree_acacia", "minecraft:acacia", "minecraft:savanna", StateGrass, StateDirt, []int64{901, 902}},
		{"tree_spruce", "minecraft:spruce", "minecraft:taiga", StateGrass, StateDirt, []int64{1001, 1002}},
	}
	for _, tc := range treeCases {
		cfg, err := set.Tree(tc.cfg)
		if err != nil {
			t.Fatalf("Tree(%s): %v", tc.cfg, err)
		}
		h := sha256.New()
		for _, s := range tc.seeds {
			chunks, topYs := buildFlatTreeBenchChunks(tc.biome, 63, tc.top, tc.sub)
			reg, err := newDecorationRegionWithTopY(chunks, topYs)
			if err != nil {
				t.Fatal(err)
			}
			_ = reg.setSource(0, 0)
			rng := worldgen.NewXoroshiro(s)
			if err := reg.placeTree(set, rng, worldgen.FeaturePosition{X: 8, Y: 64, Z: 8}, cfg); err != nil {
				t.Fatalf("placeTree(%s, seed=%d): %v", tc.cfg, s, err)
			}
			h.Write([]byte(hashChunkWindow(chunks)))
		}
		out[tc.name] = hex.EncodeToString(h.Sum(nil))
	}

	// Fallen tree
	{
		cfg, err := set.FallenTree("minecraft:fallen_oak_tree")
		if err != nil {
			t.Fatal(err)
		}
		h := sha256.New()
		for _, s := range []int64{1101, 1102, 1103} {
			chunks, topYs := buildFlatTreeBenchChunks("minecraft:forest", 63, StateGrass, StateDirt)
			reg, err := newDecorationRegionWithTopY(chunks, topYs)
			if err != nil {
				t.Fatal(err)
			}
			_ = reg.setSource(0, 0)
			rng := worldgen.NewXoroshiro(s)
			if err := reg.placeFallenTree(set, rng, worldgen.FeaturePosition{X: 8, Y: 64, Z: 8}, cfg); err != nil {
				t.Fatal(err)
			}
			h.Write([]byte(hashChunkWindow(chunks)))
		}
		out["fallen_oak"] = hex.EncodeToString(h.Sum(nil))
	}

	// Huge mushrooms
	for _, kind := range []string{"minecraft:huge_red_mushroom", "minecraft:huge_brown_mushroom"} {
		cfg, err := set.HugeMushroom(kind)
		if err != nil {
			t.Fatal(err)
		}
		chunks, topYs := buildFlatTreeBenchChunks("minecraft:dark_forest", 63, StateGrass, StateDirt)
		reg, err := newDecorationRegionWithTopY(chunks, topYs)
		if err != nil {
			t.Fatal(err)
		}
		_ = reg.setSource(0, 0)
		rng := worldgen.NewXoroshiro(1201)
		if err := reg.placeHugeMushroom(set, rng, worldgen.FeaturePosition{X: 8, Y: 64, Z: 8}, kind, cfg); err != nil {
			t.Fatal(err)
		}
		out[kind] = hashChunkWindow(chunks)
	}

	// Vegetation patches (plain moss + waterlogged clay pool)
	for _, pc := range []struct {
		key         string
		cfg         string
		waterlogged bool
	}{
		{"patch_moss", "minecraft:moss_patch", false},
		{"patch_clay_pool", "minecraft:clay_pool_with_dripleaves", true},
		{"patch_pale_moss", "minecraft:pale_moss_patch", false},
	} {
		cfg, err := set.VegetationPatch(pc.cfg)
		if err != nil {
			t.Fatal(err)
		}
		chunks, topYs := buildCavePatchBenchChunks("minecraft:lush_caves", 10, 26)
		reg, err := newDecorationRegionWithTopY(chunks, topYs)
		if err != nil {
			t.Fatal(err)
		}
		_ = reg.setSource(0, 0)
		rng := worldgen.NewXoroshiro(1301)
		reg.placeVegetationPatch(rng, worldgen.FeaturePosition{X: 8, Y: 11, Z: 8}, cfg, set, pc.waterlogged)
		out[pc.key] = hashChunkWindow(chunks)
	}

	// Full region chunks across diverse tree/vegetation biomes
	regGen := NewVanillaRegionGenerator(12345)
	for _, coord := range [][2]int32{{0, 0}, {1, 0}, {2, 0}, {-1, -2}, {4, 4}} {
		c := regGen(coord[0], coord[1])
		key := "region_" + hex.EncodeToString([]byte{byte(coord[0]), byte(coord[1])})
		out[key] = hashChunkFullState(c)
	}
	return out
}

func TestTreeVegGoldenHashes(t *testing.T) {
	want := map[string]string{
		"tree_oak":                      "04b6ebd5f8ddd5703a7e9ffaeeb469bf01a8c3e268af14b8857a7c467300b5bb",
		"tree_fancy_oak":                "6fb176059c0a82c642a2ce08d7e6df39fc41f807e6c3e98c8862ba3de30833e4",
		"tree_dark_oak":                 "18ae86ef4a47e351f4abba611bc91bde0b488fea5a5c806ed2570d900ed85a0e",
		"tree_mega_pine":                "2e613f31cedb5e6952b09ff292f0e1eabb6462f52ac0d16836a95542f7f678af",
		"tree_mega_jungle":              "1866dc982e3097e22bf741935ef8ceea336d41409386629bd28c31887fffb512",
		"tree_cherry":                   "ff4a0bea53a8c11af199f3dd211a740da590e8b88a301f45b1b6df594a377019",
		"tree_mangrove":                 "465270848fd2001f6bd4c6f2fd46e82de8d6d7c4270927ab6fcaef01d45c631c",
		"tree_pale_oak":                 "2377189286f502c11ab7f570843787c9f4aa3787b371988fe1ea8a35d3068dc9",
		"tree_acacia":                   "543a7547bb0816e62f81bec6dfc06da701cbe4d6ee19dbb9d97f05989a2462fc",
		"tree_spruce":                   "22b1d1170c8ac4798467e40ead45d7c8e175dd2216ddba17a4a44045651290d2",
		"fallen_oak":                    "f90015476d970c75f519d12f08715e4d9cb2362a830b208a4dd4b7ba340b9471",
		"minecraft:huge_red_mushroom":   "5468e59796722dbdc96988b502e2c4f8bce9be5ef290ae94f57f499487d20ef9",
		"minecraft:huge_brown_mushroom": "5b3e026d93e3601b9f3dad53d8a7b505f2937d53a7276e3b15602544a1449de1",
		"patch_moss":                    "14ce628218980216940545b4411b1f1d0fe6d6689e8f1a9137b1b41ba69bb106",
		"patch_clay_pool":               "c71943c4fdc31bc83ca0d2cdfad5404612001064efe96895440d2fb6f90ad3da",
		"patch_pale_moss":               "d0c2d41ae0f446aa876481865235430e0b908352c54dc01e385a1fdc125b8a1f",
		"region_0000":                   "1edf9364e6f51c86d68e08e5558e2c7eeea577345fad736cfad44951d38be0e1",
		"region_0100":                   "d71fc1bdb03a00ba2a59eb70ee9d3021160d80e57cfb96f6e78dfbd6427e2678",
		"region_0200":                   "c636e1fbc886107f8b13fccc7b4197222d2420a4d4d4f30249ff98db80cbe7f8",
		"region_fffe":                   "4701f606dd15d4d8227934338958d039ee336d7fa2a5d3c56e4f34fa52f559d4",
		"region_0404":                   "cc7a80e44625459aff508e2e4a2a10a9f1f03dea4be97f0d68a4d3e80071a518",
	}
	got := computeTreeVegScenarioHashes(t)
	for k, wantHash := range want {
		if got[k] != wantHash {
			t.Errorf("scenario %s: got hash %s, want %s", k, got[k], wantHash)
		}
	}
}

func TestTreeVegConcurrentDeterminism(t *testing.T) {
	const workers = 4
	baseline := computeTreeVegScenarioHashes(t)
	var wg sync.WaitGroup
	errs := make(chan string, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := computeTreeVegScenarioHashes(t)
			for k, want := range baseline {
				if got[k] != want {
					errs <- k + ": got " + got[k] + " want " + want
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatalf("concurrent determinism mismatch: %s", msg)
	}
}
