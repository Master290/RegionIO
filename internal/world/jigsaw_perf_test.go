package world

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"sort"
	"sync"
	"testing"

	"regionio/internal/worldgen"
)

type jigsawGoldenCase struct {
	name           string
	step           int
	seed           int64
	chunkX         int32
	chunkZ         int32
	radius         int32
	surfaceY       int
	waterFill      bool
	wantPieces     int
	wantStartHash  string
	wantRegionHash string
	wantBeardHash  string
}

var jigsawGoldenCases = []jigsawGoldenCase{
	{
		name: "minecraft:village_plains", step: 4, seed: 12345, chunkX: 0, chunkZ: 0, radius: 4, surfaceY: 64,
		wantPieces:     115,
		wantStartHash:  "c84495b396570a5daa07c12ab211ce178c5bef43e8e08f65597e444c33dd99cd",
		wantRegionHash: "5d8bc8e61e29cea4e26827d53ec1c5e958bceaace7f414ee831f09a1a26feaee",
		wantBeardHash:  "093503c2a055c8bdde1c969d0ad101a7a0f744b96f7ac03c0407a2915c4312e6",
	},
	{
		name: "minecraft:village_desert", step: 4, seed: 23456, chunkX: 2, chunkZ: -1, radius: 4, surfaceY: 66,
		wantPieces:     98,
		wantStartHash:  "7cf3f427a8b85928753552b6020e34ed74317a4de261c26e29e599192756301f",
		wantRegionHash: "f02f572f82e89c5e6ce26b71b4dbd6c73cf1a2f36c35619b540e31671cf2104a",
		wantBeardHash:  "7522857d2ec39ce67434675082c2eff7d81c5e6f7f93d9d821ba2363b1e8579f",
	},
	{
		name: "minecraft:village_savanna", step: 4, seed: 34567, chunkX: -2, chunkZ: 3, radius: 4, surfaceY: 68,
		wantPieces:     51,
		wantStartHash:  "a92f1f894c2221fa9b50a6db24434a58f419b5aa5b2aa0ff95a679925872a2d1",
		wantRegionHash: "4a1ca5287d3da7d75fda6e5a9262de2c08a33f3f059227e13a502c2e84144a05",
		wantBeardHash:  "da879869ea2a704b8523e66f851c9c6ba22ae45274fbb8bc386958c758b8a805",
	},
	{
		name: "minecraft:village_snowy", step: 4, seed: 45678, chunkX: 1, chunkZ: 2, radius: 4, surfaceY: 65,
		wantPieces:     127,
		wantStartHash:  "7fc6c960b460426b1d202826f2dd8743ea67ee2087af2a2fcedd6233bfb6dfb2",
		wantRegionHash: "91d59133a753fed94596dcb8060a8cc8ae4f0097f1f2728f056589832002c7e6",
		wantBeardHash:  "e961f5a98edc7a4d05fcdf260e1cdeb85ab4fd2f7abb8a03951bc327623737ef",
	},
	{
		name: "minecraft:village_taiga", step: 4, seed: 56789, chunkX: -3, chunkZ: -2, radius: 4, surfaceY: 67,
		wantPieces:     130,
		wantStartHash:  "db891d8e76f4648f3aca88357369078ad23fc4508e9b26fd14e9c61843f4a73b",
		wantRegionHash: "120bf23e622823e45054a25137b5e8a00e2eb93244ffde2554263a517a72ac8f",
		wantBeardHash:  "7d51783cff8256688c5b3284454f44f0e1439ca9e5195c47e8179ff46a4adaa0",
	},
	{
		name: "minecraft:pillager_outpost", step: 4, seed: 12345, chunkX: 0, chunkZ: 0, radius: 3, surfaceY: 64,
		wantPieces:     11,
		wantStartHash:  "250b109d58b6948d8e9decd3c366e8c0a3c4351c5fb93f7f64718cd5dd4c1e23",
		wantRegionHash: "bf339e1e1b4fe0f66e5694b0d1b156945e57bd27998ee3e31be4b522c58ac730",
		wantBeardHash:  "af458724876f613839d20e9636a7770152bd9b3458a7f3b52c9419eeda34917f",
	},
	{
		name: "minecraft:bastion_remnant", step: 4, seed: 12345, chunkX: 0, chunkZ: 0, radius: 4, surfaceY: 48,
		wantPieces:     176,
		wantStartHash:  "cebf7be72f07ea92877037ba90d5539986c29d0b80ba141b1ceed026a2d4d249",
		wantRegionHash: "bd5b9f5830e5292fce0d810c11d8fcfbe2d6a6b056bb847d89230be3519d9c6d",
		wantBeardHash:  "623a90e09d446f90291962cb414b7cfd3de817c6d9b8ac166e51ac38e287bcd3",
	},
	{
		name: "minecraft:ancient_city", step: 7, seed: 12345, chunkX: 0, chunkZ: 0, radius: 5, surfaceY: 64,
		wantPieces:     96,
		wantStartHash:  "d68ee9795f069d3f6b84d64f70e0b527ed952fa5f3bc4e5e2d23adccbffb9393",
		wantRegionHash: "8284431c2a6eb756366a409c30a85be35a0177405551dc0de374910b73997eec",
		wantBeardHash:  "41dabcfddfd4c5c084e63321d990b8286f713de5f65f15ec555b098aa1bbfe72",
	},
	{
		name: "minecraft:trail_ruins", step: 3, seed: 12345, chunkX: 0, chunkZ: 0, radius: 3, surfaceY: 64, waterFill: true,
		wantPieces:     18,
		wantStartHash:  "9a4376c787a065818922439f328bfc08e213ec0af340147bd17efc44f297ff59",
		wantRegionHash: "38f2081601790290fc0221bcf1e296e4f5fada815b50bc039fd5802e8bbfe172",
		wantBeardHash:  "a4d48828b1c4c1e115f69d0e12759f8fd2e00da6c9291691442b53c9f14ae40e",
	},
	{
		name: "minecraft:trial_chambers", step: 3, seed: 12345, chunkX: 0, chunkZ: 0, radius: 4, surfaceY: 64, waterFill: true,
		wantPieces:     287,
		wantStartHash:  "321ab40ae17d7a45af53ac8aba927009148e4c003531c1da6ef735bfdd15c50d",
		wantRegionHash: "c24003109462ea1fea62f5556353bddd0eac56f7f400d62df693cc1056fb13cc",
		wantBeardHash:  "ce08a7f6ea44428b369add01b73d32a162403e2aadf865c99cf45f13bc82d6ac",
	},
}

func hashJigsawStart(st *JigsawStart) string {
	h := sha256.New()
	var buf [8]byte
	writeInt := func(v int) {
		binary.LittleEndian.PutUint64(buf[:], uint64(v))
		h.Write(buf[:])
	}
	writeStr := func(s string) {
		writeInt(len(s))
		h.Write([]byte(s))
	}
	if st == nil {
		return "nil"
	}
	writeStr(st.StructureName)
	writeStr(st.Step)
	writeStr(st.TerrainAdaptation)
	writeInt(int(st.ChunkX))
	writeInt(int(st.ChunkZ))
	writeInt(st.StubPos[0])
	writeInt(st.StubPos[1])
	writeInt(st.StubPos[2])
	writeInt(st.Box.minX)
	writeInt(st.Box.minY)
	writeInt(st.Box.minZ)
	writeInt(st.Box.maxX)
	writeInt(st.Box.maxY)
	writeInt(st.Box.maxZ)
	writeInt(len(st.Pieces))
	for _, p := range st.Pieces {
		writeStr(p.Element.ElementType)
		writeStr(p.Element.Location)
		writeStr(p.Element.Projection)
		writeStr(p.Element.ProcessorsRef)
		writeStr(p.Element.Feature)
		writeInt(p.Pos[0])
		writeInt(p.Pos[1])
		writeInt(p.Pos[2])
		writeInt(p.GroundLevelDelta)
		writeInt(p.Rotation)
		writeInt(p.Box.minX)
		writeInt(p.Box.minY)
		writeInt(p.Box.minZ)
		writeInt(p.Box.maxX)
		writeInt(p.Box.maxY)
		writeInt(p.Box.maxZ)
		writeStr(p.LiquidSettings)
		writeInt(len(p.Junctions))
		for _, j := range p.Junctions {
			writeInt(j.SourceX)
			writeInt(j.SourceGroundY)
			writeInt(j.SourceZ)
			writeInt(j.DeltaY)
			writeStr(j.DestProj)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func hashPlacedJigsawRegion(region *decorationRegion, minCX, maxCX, minCZ, maxCZ int32) string {
	h := sha256.New()
	var buf [8]byte
	writeInt := func(v int) {
		binary.LittleEndian.PutUint64(buf[:], uint64(v))
		h.Write(buf[:])
	}
	writeInt64 := func(v int64) {
		binary.LittleEndian.PutUint64(buf[:], uint64(v))
		h.Write(buf[:])
	}
	writeStr := func(s string) {
		writeInt(len(s))
		h.Write([]byte(s))
	}

	var layerBuf [512]byte
	for cx := minCX; cx <= maxCX; cx++ {
		for cz := minCZ; cz <= maxCZ; cz++ {
			ch := region.chunks[[2]int32{cx, cz}]
			if ch == nil {
				continue
			}
			writeInt(int(cx))
			writeInt(int(cz))
			ch.mu.RLock()
			for y := MinY; y < MinY+WorldHeight; y++ {
				off := 0
				for z := 0; z < 16; z++ {
					for x := 0; x < 16; x++ {
						id := ch.getBlock(x, y, z)
						binary.LittleEndian.PutUint16(layerBuf[off:], id)
						off += 2
					}
				}
				h.Write(layerBuf[:])
			}
			ch.mu.RUnlock()
			bes := ch.StructureBlockEntities()
			sort.Slice(bes, func(i, j int) bool {
				if bes[i].X != bes[j].X {
					return bes[i].X < bes[j].X
				}
				if bes[i].Y != bes[j].Y {
					return bes[i].Y < bes[j].Y
				}
				return bes[i].Z < bes[j].Z
			})
			writeInt(len(bes))
			for _, be := range bes {
				writeStr(be.ID)
				writeInt(be.X)
				writeInt(be.Y)
				writeInt(be.Z)
				writeStr(be.LootTable)
				writeInt64(be.LootTableSeed)
				writeStr(be.SpawnerEntityID)
				writeStr(be.NormalConfig)
				writeStr(be.OminousConfig)
				writeStr(be.KeyItem)
				writeInt(len(be.Sherds))
				for _, sh := range be.Sherds {
					writeStr(sh)
				}
				writeInt(len(be.Items))
				for _, it := range be.Items {
					writeStr(it.ItemID)
					writeInt(it.Count)
					writeInt(it.Slot)
				}
			}
			ents := ch.StructureEntities()
			sort.Slice(ents, func(i, j int) bool {
				if ents[i].BlockX != ents[j].BlockX {
					return ents[i].BlockX < ents[j].BlockX
				}
				if ents[i].BlockY != ents[j].BlockY {
					return ents[i].BlockY < ents[j].BlockY
				}
				if ents[i].BlockZ != ents[j].BlockZ {
					return ents[i].BlockZ < ents[j].BlockZ
				}
				return ents[i].ID < ents[j].ID
			})
			writeInt(len(ents))
			for _, ent := range ents {
				writeStr(ent.ID)
				writeInt64(int64(math.Float64bits(ent.X)))
				writeInt64(int64(math.Float64bits(ent.Y)))
				writeInt64(int64(math.Float64bits(ent.Z)))
				writeInt(ent.BlockX)
				writeInt(ent.BlockY)
				writeInt(ent.BlockZ)
				writeInt(ent.Rotation)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func makeJigsawTestRegion(centerX, centerZ, radius int32, surfaceY int, waterFill bool) (*decorationRegion, error) {
	var chunks []*Chunk
	for cx := centerX - radius; cx <= centerX+radius; cx++ {
		for cz := centerZ - radius; cz <= centerZ+radius; cz++ {
			ch := NewChunk(cx, cz, StateAir)
			for x := 0; x < 16; x++ {
				for z := 0; z < 16; z++ {
					for y := MinY; y < surfaceY; y++ {
						if waterFill && y >= surfaceY-6 && y < surfaceY-2 && (x+z)%3 == 0 {
							setChunkBlockExclusive(ch, x, y, z, StateWater)
						} else {
							setChunkBlockExclusive(ch, x, y, z, StateStone)
						}
					}
					if surfaceY-1 >= MinY {
						setChunkBlockExclusive(ch, x, surfaceY-1, z, StateGrass)
					}
				}
			}
			chunks = append(chunks, ch)
		}
	}
	return newDecorationRegion(chunks)
}

func hashBeardifierSample(start *JigsawStart) string {
	h := sha256.New()
	var buf [8]byte
	// Sample a deterministic grid across the start's bounding box.
	minX, maxX := start.Box.minX-4, start.Box.maxX+4
	minY, maxY := start.Box.minY-4, start.Box.maxY+4
	minZ, maxZ := start.Box.minZ-4, start.Box.maxZ+4
	stepX := max(1, (maxX-minX)/8)
	stepY := max(1, (maxY-minY)/8)
	stepZ := max(1, (maxZ-minZ)/8)
	starts := []*JigsawStart{start}
	for x := minX; x <= maxX; x += stepX {
		for y := minY; y <= maxY; y += stepY {
			for z := minZ; z <= maxZ; z += stepZ {
				cx := int32(x >> 4)
				cz := int32(z >> 4)
				v := BeardifierForJigsawStarts(starts, cx, cz, x, y, z)
				binary.LittleEndian.PutUint64(buf[:], math.Float64bits(v))
				h.Write(buf[:])
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func runGoldenCase(t testing.TB, sets *worldgen.StructureSets, tc jigsawGoldenCase) (startHash, regionHash, beardHash string, pieceCount int) {
	t.Helper()
	def := sets.Structures[tc.name]
	if def == nil {
		t.Fatalf("missing structure definition %s", tc.name)
	}
	flatSurface := func(x, z int, oceanFloor bool) int {
		// Slight deterministic height variation so terrain_matching exercises height deltas too.
		return tc.surfaceY + ((x + z) & 3)
	}
	start, err := BuildJigsawStart(nil, nil, def, tc.seed, tc.chunkX, tc.chunkZ, flatSurface)
	if err != nil {
		t.Fatalf("BuildJigsawStart(%s): %v", tc.name, err)
	}
	if start == nil || len(start.Pieces) == 0 {
		t.Fatalf("BuildJigsawStart(%s) returned empty start", tc.name)
	}
	startHash = hashJigsawStart(start)
	beardHash = hashBeardifierSample(start)

	region, err := makeJigsawTestRegion(tc.chunkX, tc.chunkZ, tc.radius, tc.surfaceY, tc.waterFill)
	if err != nil {
		t.Fatalf("makeJigsawTestRegion(%s): %v", tc.name, err)
	}
	starts := []*JigsawStart{start}
	for cx := tc.chunkX - tc.radius; cx <= tc.chunkX+tc.radius; cx++ {
		for cz := tc.chunkZ - tc.radius; cz <= tc.chunkZ+tc.radius; cz++ {
			PlaceJigsawStartsForChunk(region, starts, tc.name, tc.step, tc.seed, cx, cz)
		}
	}
	regionHash = hashPlacedJigsawRegion(region, tc.chunkX-tc.radius, tc.chunkX+tc.radius, tc.chunkZ-tc.radius, tc.chunkZ+tc.radius)
	return startHash, regionHash, beardHash, len(start.Pieces)
}

func TestJigsawBitExactGoldenHashes(t *testing.T) {
	sets, err := worldgen.LoadStructureSets()
	if err != nil {
		t.Fatalf("LoadStructureSets: %v", err)
	}
	for _, tc := range jigsawGoldenCases {
		sh, rh, bh, n := runGoldenCase(t, sets, tc)
		if n != tc.wantPieces {
			t.Errorf("%s pieces=%d, want %d", tc.name, n, tc.wantPieces)
		}
		if sh != tc.wantStartHash {
			t.Errorf("%s start hash=%s, want %s", tc.name, sh, tc.wantStartHash)
		}
		if rh != tc.wantRegionHash {
			t.Errorf("%s region hash=%s, want %s", tc.name, rh, tc.wantRegionHash)
		}
		if bh != tc.wantBeardHash {
			t.Errorf("%s beard hash=%s, want %s", tc.name, bh, tc.wantBeardHash)
		}
	}
}

func TestJigsawConcurrentDeterminism(t *testing.T) {
	sets, err := worldgen.LoadStructureSets()
	if err != nil {
		t.Fatalf("LoadStructureSets: %v", err)
	}
	subset := []jigsawGoldenCase{
		jigsawGoldenCases[0], // village_plains
		jigsawGoldenCases[6], // bastion_remnant
		jigsawGoldenCases[7], // ancient_city
		jigsawGoldenCases[8], // trail_ruins
		jigsawGoldenCases[9], // trial_chambers
	}
	type hashes struct {
		start, region, beard string
	}
	want := make([]hashes, len(subset))
	for i, tc := range subset {
		sh, rh, bh, _ := runGoldenCase(t, sets, tc)
		want[i] = hashes{start: sh, region: rh, beard: bh}
	}

	const workers = 4
	var wg sync.WaitGroup
	errs := make(chan string, workers*len(subset))
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i, tc := range subset {
				sh, rh, bh, _ := runGoldenCase(t, sets, tc)
				if sh != want[i].start {
					errs <- fmt.Sprintf("worker %d %s start hash mismatch: got %s want %s", workerID, tc.name, sh, want[i].start)
				}
				if rh != want[i].region {
					errs <- fmt.Sprintf("worker %d %s region hash mismatch: got %s want %s", workerID, tc.name, rh, want[i].region)
				}
				if bh != want[i].beard {
					errs <- fmt.Sprintf("worker %d %s beard hash mismatch: got %s want %s", workerID, tc.name, bh, want[i].beard)
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Error(msg)
	}
}

func benchmarkJigsawBuild(b *testing.B, structureName string, seed int64, surfaceY int) {
	sets, err := worldgen.LoadStructureSets()
	if err != nil {
		b.Fatalf("LoadStructureSets: %v", err)
	}
	def := sets.Structures[structureName]
	if def == nil {
		b.Fatalf("missing structure %s", structureName)
	}
	flatSurface := func(x, z int, oceanFloor bool) int {
		return surfaceY + ((x + z) & 3)
	}
	// Warm up registry & templates once.
	st, err := BuildJigsawStart(nil, nil, def, seed, 0, 0, flatSurface)
	if err != nil || st == nil {
		b.Fatalf("warmup BuildJigsawStart(%s): st=%v err=%v", structureName, st, err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := BuildJigsawStart(nil, nil, def, seed+int64(i&7), int32(i&3), int32((i>>2)&3), flatSurface)
		if err != nil || got == nil {
			b.Fatalf("BuildJigsawStart(%s) failed: got=%v err=%v", structureName, got, err)
		}
	}
}

func benchmarkJigsawPlace(b *testing.B, structureName string, step int, seed int64, radius int32, surfaceY int, waterFill bool) {
	sets, err := worldgen.LoadStructureSets()
	if err != nil {
		b.Fatalf("LoadStructureSets: %v", err)
	}
	def := sets.Structures[structureName]
	if def == nil {
		b.Fatalf("missing structure %s", structureName)
	}
	flatSurface := func(x, z int, oceanFloor bool) int {
		return surfaceY + ((x + z) & 3)
	}
	start, err := BuildJigsawStart(nil, nil, def, seed, 0, 0, flatSurface)
	if err != nil || start == nil {
		b.Fatalf("BuildJigsawStart(%s): st=%v err=%v", structureName, start, err)
	}
	region, err := makeJigsawTestRegion(0, 0, radius, surfaceY, waterFill)
	if err != nil {
		b.Fatalf("makeJigsawTestRegion: %v", err)
	}
	starts := []*JigsawStart{start}
	// Warm up templates & tables.
	for cx := -radius; cx <= radius; cx++ {
		for cz := -radius; cz <= radius; cz++ {
			PlaceJigsawStartsForChunk(region, starts, structureName, step, seed, cx, cz)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for cx := -radius; cx <= radius; cx++ {
			for cz := -radius; cz <= radius; cz++ {
				PlaceJigsawStartsForChunk(region, starts, structureName, step, seed, cx, cz)
			}
		}
	}
}

func BenchmarkJigsawBuildVillagePlains(b *testing.B) {
	benchmarkJigsawBuild(b, "minecraft:village_plains", 12345, 64)
}

func BenchmarkJigsawBuildBastionRemnant(b *testing.B) {
	benchmarkJigsawBuild(b, "minecraft:bastion_remnant", 12345, 48)
}

func BenchmarkJigsawBuildAncientCity(b *testing.B) {
	benchmarkJigsawBuild(b, "minecraft:ancient_city", 12345, 64)
}

func BenchmarkJigsawBuildTrialChambers(b *testing.B) {
	benchmarkJigsawBuild(b, "minecraft:trial_chambers", 12345, 64)
}

func BenchmarkJigsawBuildTrailRuins(b *testing.B) {
	benchmarkJigsawBuild(b, "minecraft:trail_ruins", 12345, 64)
}

func BenchmarkJigsawPlaceVillagePlains(b *testing.B) {
	benchmarkJigsawPlace(b, "minecraft:village_plains", 4, 12345, 3, 64, false)
}

func BenchmarkJigsawPlaceBastionRemnant(b *testing.B) {
	benchmarkJigsawPlace(b, "minecraft:bastion_remnant", 4, 12345, 3, 48, false)
}

func BenchmarkJigsawPlaceAncientCity(b *testing.B) {
	benchmarkJigsawPlace(b, "minecraft:ancient_city", 7, 12345, 4, 64, false)
}

func BenchmarkJigsawPlaceTrialChambers(b *testing.B) {
	benchmarkJigsawPlace(b, "minecraft:trial_chambers", 3, 12345, 3, 64, true)
}

func BenchmarkJigsawPlaceTrailRuins(b *testing.B) {
	benchmarkJigsawPlace(b, "minecraft:trail_ruins", 3, 12345, 3, 64, true)
}

func BenchmarkJigsawTemplateLoad(b *testing.B) {
	stateByIDOnce.Do(buildStateTable)
	names := []string{
		"village/plains/houses/plains_small_house_1",
		"bastion/units/stages/stage_0_0",
		"ancient_city/city_center/city_center_1",
		"trial_chambers/chamber/chamber_1",
		"trail_ruins/tower/tower_1",
	}
	raws := make([][]byte, 0, len(names))
	for _, n := range names {
		raw, err := worldgen.EmbeddedStructureTemplate(n)
		if err != nil {
			b.Fatalf("EmbeddedStructureTemplate(%s): %v", n, err)
		}
		raws = append(raws, raw)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, raw := range raws {
			_, _, _, err := worldgen.LoadResolvedTemplateFullBytes(raw, nameToStateID)
			if err != nil {
				b.Fatalf("LoadResolvedTemplateFullBytes: %v", err)
			}
		}
	}
}

func BenchmarkJigsawRotateTemplateState(b *testing.B) {
	stateByIDOnce.Do(buildStateTable)
	// Collect a realistic mix of rotatable and non-rotatable states.
	states := make([]uint16, 0, 512)
	for id := uint16(0); int(id) < totalBlockStates && len(states) < 512; id += 17 {
		if _, ok := stateByID(id); ok {
			states = append(states, id)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	var sink uint16
	for i := 0; i < b.N; i++ {
		rot := i & 3
		for _, st := range states {
			sink ^= rotateTemplateState(st, rot)
		}
	}
	if sink == 0xFFFF {
		b.Log(sink)
	}
}

func BenchmarkJigsawBeardifierCompute(b *testing.B) {
	sets, err := worldgen.LoadStructureSets()
	if err != nil {
		b.Fatalf("LoadStructureSets: %v", err)
	}
	def := sets.Structures["minecraft:ancient_city"]
	start, err := BuildJigsawStart(nil, nil, def, 12345, 0, 0, func(x, z int, oceanFloor bool) int { return 64 })
	if err != nil || start == nil {
		b.Fatalf("BuildJigsawStart: %v", err)
	}
	var rigids []beardifierRigid
	var junctions []JigsawJunction
	for _, p := range start.Pieces {
		if p.Element.Projection == "rigid" {
			rigids = append(rigids, beardifierRigid{
				box:              p.Box,
				groundLevelDelta: p.GroundLevelDelta,
				adaptation:       start.TerrainAdaptation,
			})
		}
		junctions = append(junctions, p.Junctions...)
	}
	cb := &chunkBeardifier{
		affectedBox: msBox{
			minX: start.Box.minX - 24,
			minY: start.Box.minY - 24,
			minZ: start.Box.minZ - 24,
			maxX: start.Box.maxX + 24,
			maxY: start.Box.maxY + 24,
			maxZ: start.Box.maxZ + 24,
		},
		rigids:    rigids,
		junctions: junctions,
	}
	b.ReportAllocs()
	b.ResetTimer()
	var sink float64
	for i := 0; i < b.N; i++ {
		for x := 0; x < 16; x += 2 {
			for z := 0; z < 16; z += 2 {
				for y := start.Box.minY; y <= start.Box.minY+32; y += 2 {
					sink += cb.compute(x, y, z)
				}
			}
		}
	}
	if sink == 1e300 {
		b.Log(sink)
	}
}
