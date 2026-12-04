package world

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"sort"
	"sync"
	"testing"

	"regionio/internal/worldgen"
)

func hashChunkFullState(c *Chunk) string {
	h := sha256.New()
	var buf [8]byte
	binary.LittleEndian.PutUint32(buf[0:4], uint32(c.X))
	binary.LittleEndian.PutUint32(buf[4:8], uint32(c.Z))
	h.Write(buf[:8])

	minY := c.minY()
	maxY := minY + c.worldHeight()
	for y := minY; y < maxY; y++ {
		for z := 0; z < 16; z++ {
			for x := 0; x < 16; x++ {
				binary.LittleEndian.PutUint16(buf[0:2], c.GetBlock(x, y, z))
				h.Write(buf[0:2])
			}
		}
	}
	for y := minY; y < maxY; y += 4 {
		for z := 0; z < 16; z += 4 {
			for x := 0; x < 16; x += 4 {
				binary.LittleEndian.PutUint16(buf[0:2], c.GetBiome(x, y, z))
				h.Write(buf[0:2])
			}
		}
	}
	bes := append([]StructureBlockEntity(nil), c.StructureBlockEntities()...)
	sort.Slice(bes, func(i, j int) bool {
		if bes[i].X != bes[j].X {
			return bes[i].X < bes[j].X
		}
		if bes[i].Y != bes[j].Y {
			return bes[i].Y < bes[j].Y
		}
		if bes[i].Z != bes[j].Z {
			return bes[i].Z < bes[j].Z
		}
		return bes[i].ID < bes[j].ID
	})
	binary.LittleEndian.PutUint32(buf[0:4], uint32(len(bes)))
	h.Write(buf[0:4])
	for _, be := range bes {
		binary.LittleEndian.PutUint32(buf[0:4], uint32(be.X))
		h.Write(buf[0:4])
		binary.LittleEndian.PutUint32(buf[0:4], uint32(be.Y))
		h.Write(buf[0:4])
		binary.LittleEndian.PutUint32(buf[0:4], uint32(be.Z))
		h.Write(buf[0:4])
		h.Write([]byte(be.ID))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func buildOverworldBaseWindowForBench(seed int64, cx, cz int32, radius int32) ([]*Chunk, map[[2]int32]*worldgenTopY) {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	span := int(2*radius + 1)
	chunks := make([]*Chunk, 0, span*span)
	topYs := make(map[[2]int32]*worldgenTopY, span*span)
	for dx := -radius; dx <= radius; dx++ {
		for dz := -radius; dz <= radius; dz++ {
			ch := generateVanillaWithoutDecoration(od, fluidPicker, veins, carver, seed, cx+dx, cz+dz)
			chunks = append(chunks, ch)
			topYs[[2]int32{cx + dx, cz + dz}] = freezeWorldgenTopY(ch)
		}
	}
	return chunks, topYs
}

func cloneOverworldWindow(src []*Chunk) []*Chunk {
	out := make([]*Chunk, len(src))
	for i, c := range src {
		out[i] = terrainClone(c)
	}
	return out
}

// BenchmarkOverworldDecorPlaceVanillaOres isolates placeVanillaOres on pre-built
// Overworld base terrain chunks.
func BenchmarkOverworldDecorPlaceVanillaOres(b *testing.B) {
	const seed int64 = 12345
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	type baseItem struct {
		cx, cz int32
		chunk  *Chunk
		biomes [16][16]string
	}
	coords := [][2]int32{{0, 0}, {1, 0}, {2, 0}, {3, 0}}
	items := make([]baseItem, len(coords))
	for i, co := range coords {
		ch := generateVanillaWithoutDecoration(od, fluidPicker, veins, carver, seed, co[0], co[1])
		var bm [16][16]string
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				bm[lx][lz] = biomeNameByID(ch.GetBiome(lx, SeaLevel, lz))
			}
		}
		items[i] = baseItem{cx: co[0], cz: co[1], chunk: ch, biomes: bm}
	}

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		it := &items[i%len(items)]
		c := terrainClone(it.chunk)
		placeVanillaOres(c, seed, it.cx, it.cz, &it.biomes)
	}
}

// BenchmarkOverworldDecorWalkOreBlocks isolates ore sphere construction and
// block walking across representative Overworld ore vein sizes.
func BenchmarkOverworldDecorWalkOreBlocks(b *testing.B) {
	sizes := []int{4, 9, 12, 17, 33, 64}
	b.ResetTimer()
	b.ReportAllocs()
	var sink int
	for i := 0; i < b.N; i++ {
		rng := worldgen.NewXoroshiro(int64(12345 + i))
		var sphereBuf [64]oreSphere
		for _, sz := range sizes {
			setup := drawOreVeinSetup(rng, 8, 32, 8, sz)
			spheres := buildOreSpheresInto(rng, setup, sphereBuf[:0])
			walkOreBlocks(spheres, func(x, y, z int) {
				sink += x ^ y ^ z
			})
		}
	}
	if sink == -1 {
		b.Log(sink)
	}
}

// BenchmarkOverworldDecorBlockTagLookup isolates getCachedBlockTag /
// flattenBlockTagContains hot-path lookups across Overworld decoration tags.
func BenchmarkOverworldDecorBlockTagLookup(b *testing.B) {
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		b.Fatal(err)
	}
	tags := []string{
		"minecraft:replaceable",
		"minecraft:fire",
		"minecraft:base_stone_overworld",
		"minecraft:dripstone_replaceable_blocks",
		"minecraft:supports_vegetation",
		"minecraft:supports_small_dripleaf",
		"minecraft:cannot_support_snow_layer",
		"minecraft:support_override_snow_layer",
	}
	blocks := []string{
		"minecraft:stone",
		"minecraft:deepslate",
		"minecraft:air",
		"minecraft:water",
		"minecraft:dirt",
		"minecraft:grass_block",
		"minecraft:clay",
		"minecraft:moss_block",
	}
	// Warm up
	for _, tag := range tags {
		_ = flattenBlockTagContains(set, tag, "minecraft:stone")
	}

	b.ResetTimer()
	b.ReportAllocs()
	var hits int
	for i := 0; i < b.N; i++ {
		for _, tag := range tags {
			for _, blk := range blocks {
				if flattenBlockTagContains(set, tag, blk) {
					hits++
				}
			}
		}
	}
	if hits == -1 {
		b.Log(hits)
	}
}

// BenchmarkOverworldDecorUndergroundSculk isolates stage-7 underground
// decoration on a real deep_dark chunk (-40, 20) in seed 12345.
func BenchmarkOverworldDecorUndergroundSculk(b *testing.B) {
	const seed int64 = 12345
	baseChunks, topYs := buildOverworldBaseWindowForBench(seed, -40, 20, 1)

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		reg, err := newDecorationRegionWithTopY(cloneOverworldWindow(baseChunks), topYs)
		if err != nil {
			b.Fatal(err)
		}
		if err := reg.setSource(-40, 20); err != nil {
			b.Fatal(err)
		}
		if err := reg.placeScheduledUndergroundDecoration(seed); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkOverworldDecorSculkPatch isolates placeSculkPatch directly in a
// deepslate cavern.
func BenchmarkOverworldDecorSculkPatch(b *testing.B) {
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		b.Fatal(err)
	}
	deepslate, ok := nameToStateID("minecraft:deepslate", map[string]string{"axis": "y"})
	if !ok {
		b.Fatal("missing deepslate")
	}
	cfg, err := set.SculkPatch("minecraft:sculk_patch_deep_dark")
	if err != nil {
		b.Fatal(err)
	}
	base := NewChunk(0, 0, biomeID("minecraft:deep_dark"))
	for y := 0; y <= 16; y++ {
		for z := 0; z < 16; z++ {
			for x := 0; x < 16; x++ {
				if y <= 8 {
					base.SetBlock(x, y, z, deepslate)
				}
			}
		}
	}
	topYs := map[[2]int32]*worldgenTopY{{0, 0}: freezeWorldgenTopY(base)}

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c := terrainClone(base)
		reg, err := newDecorationRegionWithTopY([]*Chunk{c}, topYs)
		if err != nil {
			b.Fatal(err)
		}
		_ = reg.setSource(0, 0)
		rng := worldgen.NewXoroshiro(int64(12345 + i))
		reg.placeSculkPatch(set, rng, worldgen.FeaturePosition{X: 8, Y: 9, Z: 8}, cfg)
	}
}

// BenchmarkOverworldDecorDripstone isolates placeDripstoneCluster and
// placePointedDripstone in a stone cavern.
func BenchmarkOverworldDecorDripstone(b *testing.B) {
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		b.Fatal(err)
	}
	clusterCfg, err := set.DripstoneCluster("minecraft:dripstone_cluster")
	if err != nil {
		b.Fatal(err)
	}
	pointedSelCfg, err := set.SimpleRandomSelector("minecraft:pointed_dripstone")
	if err != nil {
		b.Fatal(err)
	}
	base := NewChunk(0, 0, biomeID("minecraft:dripstone_caves"))
	for z := 0; z < 16; z++ {
		for x := 0; x < 16; x++ {
			for y := 0; y <= 7; y++ {
				base.SetBlock(x, y, z, StateStone)
			}
			for y := 15; y <= 24; y++ {
				base.SetBlock(x, y, z, StateStone)
			}
		}
	}
	topYs := map[[2]int32]*worldgenTopY{{0, 0}: freezeWorldgenTopY(base)}

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c := terrainClone(base)
		reg, err := newDecorationRegionWithTopY([]*Chunk{c}, topYs)
		if err != nil {
			b.Fatal(err)
		}
		_ = reg.setSource(0, 0)
		rng := worldgen.NewXoroshiro(int64(77 + i))
		reg.placeDripstoneCluster(set, rng, worldgen.FeaturePosition{X: 8, Y: 11, Z: 8}, clusterCfg)
		for dx := 2; dx < 14; dx += 3 {
			reg.placeSimpleRandomSelector(rng, worldgen.FeaturePosition{X: dx, Y: 14, Z: 8}, pointedSelCfg, set)
			reg.placeSimpleRandomSelector(rng, worldgen.FeaturePosition{X: dx, Y: 8, Z: 8}, pointedSelCfg, set)
		}
	}
}

// BenchmarkOverworldDecorCaveFeatures isolates placeBlockColumn (cave_vines),
// simpleBlockCanSurvive, and waterlogStateAt.
func BenchmarkOverworldDecorCaveFeatures(b *testing.B) {
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		b.Fatal(err)
	}
	caveVineCfg, err := set.BlockColumn("minecraft:cave_vine")
	if err != nil {
		b.Fatal(err)
	}
	clay, _ := nameToStateID("minecraft:clay", nil)
	moss, _ := nameToStateID("minecraft:moss_block", nil)
	base := NewChunk(0, 0, biomeID("minecraft:lush_caves"))
	for z := 0; z < 16; z++ {
		for x := 0; x < 16; x++ {
			base.SetBlock(x, 0, z, clay)
			base.SetBlock(x, 1, z, StateWater)
			base.SetBlock(x, 20, z, moss)
		}
	}
	topYs := map[[2]int32]*worldgenTopY{{0, 0}: freezeWorldgenTopY(base)}
	plantNames := []string{
		"minecraft:small_dripleaf",
		"minecraft:spore_blossom",
		"minecraft:brown_mushroom",
		"minecraft:azalea",
		"minecraft:dead_bush",
		"minecraft:lily_pad",
		"minecraft:short_grass",
	}

	b.ResetTimer()
	b.ReportAllocs()
	var survive int
	for i := 0; i < b.N; i++ {
		c := terrainClone(base)
		reg, err := newDecorationRegionWithTopY([]*Chunk{c}, topYs)
		if err != nil {
			b.Fatal(err)
		}
		_ = reg.setSource(0, 0)
		rng := worldgen.NewXoroshiro(int64(999 + i))
		for lx := 1; lx < 15; lx += 2 {
			for lz := 1; lz < 15; lz += 2 {
				reg.placeBlockColumn(rng, worldgen.FeaturePosition{X: lx, Y: 19, Z: lz}, caveVineCfg, set)
				pos := worldgen.FeaturePosition{X: lx, Y: 1, Z: lz}
				for _, pn := range plantNames {
					if reg.simpleBlockCanSurvive(pos, pn, set) {
						survive++
					}
				}
			}
		}
	}
	if survive == -1 {
		b.Log(survive)
	}
}

// BenchmarkOverworldDecorFreezeTopLayer isolates stage-10 freeze_top_layer on
// both warm (plains) and cold (snowy_plains) chunks.
func BenchmarkOverworldDecorFreezeTopLayer(b *testing.B) {
	const seed int64 = 12345
	warmBase := NewChunk(0, 0, biomeID("minecraft:plains"))
	coldBase := NewChunk(0, 0, biomeID("minecraft:snowy_plains"))
	for z := 0; z < 16; z++ {
		for x := 0; x < 16; x++ {
			for y := 58; y <= 63; y++ {
				if x < 8 {
					warmBase.SetBlock(x, y, z, StateWater)
					coldBase.SetBlock(x, y, z, StateWater)
				} else {
					st := StateDirt
					if y == 63 {
						st = StateGrass
					}
					warmBase.SetBlock(x, y, z, st)
					coldBase.SetBlock(x, y, z, st)
				}
			}
		}
	}
	warmTop := map[[2]int32]*worldgenTopY{{0, 0}: freezeWorldgenTopY(warmBase)}
	coldTop := map[[2]int32]*worldgenTopY{{0, 0}: freezeWorldgenTopY(coldBase)}

	b.Run("Warm", func(b *testing.B) {
		b.ResetTimer()
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			reg, err := newDecorationRegionWithTopY([]*Chunk{terrainClone(warmBase)}, warmTop)
			if err != nil {
				b.Fatal(err)
			}
			_ = reg.setSource(0, 0)
			if err := reg.placeScheduledFreezeTopLayer(seed); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Cold", func(b *testing.B) {
		b.ResetTimer()
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			reg, err := newDecorationRegionWithTopY([]*Chunk{terrainClone(coldBase)}, coldTop)
			if err != nil {
				b.Fatal(err)
			}
			_ = reg.setSource(0, 0)
			if err := reg.placeScheduledFreezeTopLayer(seed); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// TestOverworldDecorGoldenHashes verifies 100.000% bit-exactness of Overworld
// single-chunk, region, underground, sculk, dripstone, cave, and freeze_top_layer
// outputs against pre-optimization golden SHA-256 hashes.
func TestOverworldDecorGoldenHashes(t *testing.T) {
	const seed int64 = 12345

	// 1. Single-chunk NewVanillaGenerator (exercises placeVanillaOres)
	vanillaGen := NewVanillaGenerator(seed)
	vanillaWant := map[[2]int32]string{
		{0, 0}:  "e21de94d658ad2176776821085568d6b93c13092874e5abfa8067d5ef5765ac3",
		{1, 0}:  "b043e34191f4284c84c27f6f4c228911b1311cf94abcacd3a2695fc64b26ceaf",
		{-5, 7}: "1c6d9428826eff6510ed52fbfc88d79da66cc862e1e22ea33a2e9b3eb4c9b250",
	}
	for coord, want := range vanillaWant {
		got := hashChunkFullState(vanillaGen(coord[0], coord[1]))
		if got != want {
			t.Fatalf("vanilla (%d,%d) hash = %s, want %s", coord[0], coord[1], got, want)
		}
	}

	// 2. Full region NewVanillaRegionGenerator across diverse biomes
	regGen12345 := NewVanillaRegionGenerator(seed)
	regionWant12345 := map[[2]int32]string{
		{0, 0}:    "1edf9364e6f51c86d68e08e5558e2c7eeea577345fad736cfad44951d38be0e1",
		{1, 0}:    "d71fc1bdb03a00ba2a59eb70ee9d3021160d80e57cfb96f6e78dfbd6427e2678",
		{-40, 20}: "fbb50a69dd6c05e5a304f9e6c41d9983e1a09761d0b8bf762c2948d0e7cb891e", // deep_dark
		{16, -40}: "060548e6f9b811d743131ee6f1f6c7633e36a91cde08764975df5976cdb2302e",
	}
	for coord, want := range regionWant12345 {
		got := hashChunkFullState(regGen12345(coord[0], coord[1]))
		if got != want {
			t.Fatalf("region12345 (%d,%d) hash = %s, want %s", coord[0], coord[1], got, want)
		}
	}

	if !testing.Short() {
		regGen42 := NewVanillaRegionGenerator(42024202)
		regionWant42 := map[[2]int32]string{
			{-160, -152}: "c3ac54ca4b06bcc4e06c6a15bc2d2e5dd14722f69f0f7dc66a05c825432ab09a", // dripstone_caves
			{-130, -160}: "6bc69cfd6aa59e0c884dda11a2b45d828e8e452ce3240e37924d85f4d7239665", // deep_dark
		}
		for coord, want := range regionWant42 {
			got := hashChunkFullState(regGen42(coord[0], coord[1]))
			if got != want {
				t.Fatalf("region42024202 (%d,%d) hash = %s, want %s", coord[0], coord[1], got, want)
			}
		}
	}

	// 3. Direct unit golden hashes for sculk, dripstone, cave_vine, freeze_top_layer
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		t.Fatal(err)
	}
	deepslate, _ := nameToStateID("minecraft:deepslate", map[string]string{"axis": "y"})
	sculkCfg, _ := set.SculkPatch("minecraft:sculk_patch_deep_dark")
	sculkChunk := NewChunk(0, 0, biomeID("minecraft:deep_dark"))
	for y := 0; y <= 8; y++ {
		for z := 0; z < 16; z++ {
			for x := 0; x < 16; x++ {
				sculkChunk.SetBlock(x, y, z, deepslate)
			}
		}
	}
	regSculk, _ := newDecorationRegionWithTopY([]*Chunk{sculkChunk}, map[[2]int32]*worldgenTopY{{0, 0}: freezeWorldgenTopY(sculkChunk)})
	_ = regSculk.setSource(0, 0)
	regSculk.placeSculkPatch(set, worldgen.NewXoroshiro(12345), worldgen.FeaturePosition{X: 8, Y: 9, Z: 8}, sculkCfg)
	if got, want := hashChunkFullState(sculkChunk), "2cef823f2b57c40cab38eb88e610790dc98d5926ff373ec82587175661ebc929"; got != want {
		t.Fatalf("unit_sculk hash = %s, want %s", got, want)
	}

	clusterCfg, _ := set.DripstoneCluster("minecraft:dripstone_cluster")
	pointedSelCfg, err := set.SimpleRandomSelector("minecraft:pointed_dripstone")
	if err != nil {
		t.Fatal(err)
	}
	dripChunk := NewChunk(0, 0, biomeID("minecraft:dripstone_caves"))
	for z := 0; z < 16; z++ {
		for x := 0; x < 16; x++ {
			for y := 0; y <= 7; y++ {
				dripChunk.SetBlock(x, y, z, StateStone)
			}
			for y := 15; y <= 24; y++ {
				dripChunk.SetBlock(x, y, z, StateStone)
			}
		}
	}
	regDrip, _ := newDecorationRegionWithTopY([]*Chunk{dripChunk}, map[[2]int32]*worldgenTopY{{0, 0}: freezeWorldgenTopY(dripChunk)})
	_ = regDrip.setSource(0, 0)
	rngDrip := worldgen.NewXoroshiro(77)
	regDrip.placeDripstoneCluster(set, rngDrip, worldgen.FeaturePosition{X: 8, Y: 11, Z: 8}, clusterCfg)
	for dx := 2; dx < 14; dx += 3 {
		regDrip.placeSimpleRandomSelector(rngDrip, worldgen.FeaturePosition{X: dx, Y: 14, Z: 8}, pointedSelCfg, set)
		regDrip.placeSimpleRandomSelector(rngDrip, worldgen.FeaturePosition{X: dx, Y: 8, Z: 8}, pointedSelCfg, set)
	}
	if got, want := hashChunkFullState(dripChunk), "1b6c6e04eb79f90930439edd863113488125a91d9b7af1033dc76319a7060faf"; got != want {
		t.Fatalf("unit_dripstone_sel hash = %s, want %s", got, want)
	}

	caveVineCfg, _ := set.BlockColumn("minecraft:cave_vine")
	moss, _ := nameToStateID("minecraft:moss_block", nil)
	vineChunk := NewChunk(0, 0, biomeID("minecraft:lush_caves"))
	for z := 0; z < 16; z++ {
		for x := 0; x < 16; x++ {
			vineChunk.SetBlock(x, 20, z, moss)
		}
	}
	regVine, _ := newDecorationRegionWithTopY([]*Chunk{vineChunk}, map[[2]int32]*worldgenTopY{{0, 0}: freezeWorldgenTopY(vineChunk)})
	_ = regVine.setSource(0, 0)
	rngVine := worldgen.NewXoroshiro(999)
	for lx := 1; lx < 15; lx += 2 {
		for lz := 1; lz < 15; lz += 2 {
			regVine.placeBlockColumn(rngVine, worldgen.FeaturePosition{X: lx, Y: 19, Z: lz}, caveVineCfg, set)
		}
	}
	if got, want := hashChunkFullState(vineChunk), "6af4da3becccb9e4ae752f2c7fef57b2fda8607fa9da3f0ce5c97bacbc07efb3"; got != want {
		t.Fatalf("unit_cave_vines hash = %s, want %s", got, want)
	}

	coldChunk := NewChunk(0, 0, biomeID("minecraft:snowy_plains"))
	for z := 0; z < 16; z++ {
		for x := 0; x < 16; x++ {
			for y := 58; y <= 63; y++ {
				if x < 8 {
					coldChunk.SetBlock(x, y, z, StateWater)
				} else if y == 63 {
					coldChunk.SetBlock(x, y, z, StateGrass)
				} else {
					coldChunk.SetBlock(x, y, z, StateDirt)
				}
			}
		}
	}
	regCold, _ := newDecorationRegionWithTopY([]*Chunk{coldChunk}, map[[2]int32]*worldgenTopY{{0, 0}: freezeWorldgenTopY(coldChunk)})
	_ = regCold.setSource(0, 0)
	if err := regCold.placeScheduledFreezeTopLayer(seed); err != nil {
		t.Fatal(err)
	}
	if got, want := hashChunkFullState(coldChunk), "0cc70d9c09d20706170be34d617d27836a19879d66aa4e29933466838bf587f3"; got != want {
		t.Fatalf("unit_freeze_cold hash = %s, want %s", got, want)
	}
}

// TestOverworldDecorConcurrentDeterminism verifies under -race that concurrent
// Overworld chunk and region generation produces bit-identical results with
// zero cache or scratch corruption.
func TestOverworldDecorConcurrentDeterminism(t *testing.T) {
	const seed int64 = 12345
	vanillaGen := NewVanillaGenerator(seed)
	regGen := NewVanillaRegionGenerator(seed)
	coords := [][2]int32{
		{0, 0},
		{1, 0},
		{-40, 20}, // deep_dark
	}
	refVanilla := make([]*Chunk, len(coords))
	refRegion := make([]*Chunk, len(coords))
	for i, co := range coords {
		refVanilla[i] = vanillaGen(co[0], co[1])
		refRegion[i] = regGen(co[0], co[1])
	}

	const workers = 4
	type item struct {
		label string
		got   *Chunk
		want  *Chunk
	}
	ch := make(chan item, workers*len(coords)*2)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i, co := range coords {
				ch <- item{"vanilla", vanillaGen(co[0], co[1]), refVanilla[i]}
				ch <- item{"region", regGen(co[0], co[1]), refRegion[i]}
			}
		}()
	}
	wg.Wait()
	close(ch)
	for it := range ch {
		assertChunksIdentical(t, it.label, it.got, it.want)
		if got, want := len(it.got.StructureBlockEntities()), len(it.want.StructureBlockEntities()); got != want {
			t.Fatalf("%s (%d,%d): block entities = %d, want %d", it.label, it.got.X, it.got.Z, got, want)
		}
	}
}
