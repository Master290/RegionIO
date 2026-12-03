package world

import (
	"bytes"
	"sort"
	"strings"
	"sync"
	"testing"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
)

// makeLitChunk ensures a generated chunk has lightReady=true so encode
// benchmarks measure steady-state chunk encoding (matching live Cache sends)
// rather than standalone lighting recomputation.
func makeLitChunk(tb testing.TB, c *Chunk) *Chunk {
	tb.Helper()
	if !c.lightReady {
		chunks := map[[2]int32]*Chunk{{c.X, c.Z}: c}
		v := newLightVolume(int(c.X), int(c.Z), 1, 1, chunks)
		v.calculate()
		c.installLight(v)
	}
	return c
}

// buildEncodeStressChunk constructs a synthetic chunk exercising every palette
// tier (block single-value, bpe=4/5/6/7/8, direct 257+ states; biome single,
// bpe=1/2/3, direct 9+ biomes), cave_air/void_air, fluids, leaves, flowers,
// and block entities.
func buildEncodeStressChunk(tb testing.TB) *Chunk {
	tb.Helper()
	c := NewChunk(7, -11, BiomePlains)

	dandelion, ok := nameToStateID("minecraft:dandelion", nil)
	if !ok {
		tb.Fatal("missing minecraft:dandelion")
	}
	waterloggedStairs, ok := nameToStateID("minecraft:oak_stairs", map[string]string{"waterlogged": "true"})
	if !ok {
		tb.Fatal("missing waterlogged oak_stairs")
	}

	// Section 0 (Y=-64..-49): single-value all bedrock, single biome.
	for ly := 0; ly < 16; ly++ {
		for lz := 0; lz < 16; lz++ {
			for lx := 0; lx < 16; lx++ {
				c.setBlockRaw(lx, MinY+ly, lz, StateBedrock)
			}
		}
	}
	for by := 0; by < 4; by++ {
		for bz := 0; bz < 4; bz++ {
			for bx := 0; bx < 4; bx++ {
				c.SetBiome(bx*4, MinY+by*4, bz*4, BiomePlains)
			}
		}
	}

	// Sections 1..6 exercise indirect block palettes across bpe=4,5,6,7,8 and direct (>256).
	// Also exercise biome palettes across 2, 4, 8, and 12 distinct biomes.
	blockDistinctCounts := []int{2, 16, 17, 33, 65, 129, 256, 300}
	biomeDistinctCounts := []int{1, 2, 3, 4, 5, 8, 9, 15}
	for idx, distinct := range blockDistinctCounts {
		si := 1 + idx
		baseY := MinY + si*16
		for i := 0; i < sectionVol; i++ {
			ly := (i >> 8) & 15
			lz := (i >> 4) & 15
			lx := i & 15
			c.setBlockRaw(lx, baseY+ly, lz, uint16(i%distinct))
		}
		bDistinct := biomeDistinctCounts[idx]
		for bi := 0; bi < biomeCellsPerSection; bi++ {
			by := (bi >> 4) & 3
			bz := (bi >> 2) & 3
			bx := bi & 3
			c.SetBiome(bx*4, baseY+by*4, bz*4, uint16(bi%bDistinct))
		}
	}

	// Section 10 (Y=96..111): mixed air/cave_air/void_air, leaves, flowers, waterlogged stairs.
	baseY := MinY + 10*16
	for lz := 0; lz < 16; lz++ {
		for lx := 0; lx < 16; lx++ {
			c.setBlockRaw(lx, baseY, lz, StateStone)
			c.setBlockRaw(lx, baseY+1, lz, StateCaveAir)
			c.setBlockRaw(lx, baseY+2, lz, StateVoidAir)
		}
	}
	c.setBlockRaw(1, baseY+3, 1, dandelion)
	c.setBlockRaw(2, baseY+5, 2, StateOakLeaf)
	c.setBlockRaw(3, baseY+4, 3, StateWater)
	c.setBlockRaw(4, baseY+6, 4, waterloggedStairs)
	c.setBlockRaw(4, baseY+7, 4, StateOakLeaf)
	c.setBlockRaw(4, baseY+8, 4, dandelion)

	// Section 15 (Y=176..191): allocated all-air section (tests empty non-nil section).
	_ = c.section(15)

	// Section 23 (Y=304..319): single block at very top of world (Y=319).
	c.setBlockRaw(15, 319, 15, StateGrass)

	// Add a raw block entity to verify block entity framing.
	c.rawBlockEntities = append(c.rawBlockEntities, nbt.NewCompound().
		Set("id", nbt.String("minecraft:chest")).
		Set("x", nbt.Int(7*16+1)).
		Set("y", nbt.Int(baseY)).
		Set("z", nbt.Int(-11*16+1)))

	return makeLitChunk(tb, c)
}

// referenceEncodeChunk is an independent, unoptimized baseline encoder mirroring
// the pre-optimization Chunk.encode() implementation byte-for-byte.
func referenceEncodeChunk(c *Chunk) []byte {
	w := protocol.NewWriter(8192)
	w.Int32(c.X).Int32(c.Z)

	// Heightmaps via column-by-column scan.
	surface, motion, motionNoLeaves := referenceHeightmaps(c)
	w.VarInt(3)
	for _, hm := range [...]struct {
		id     int32
		values [256]uint16
	}{
		{hmWorldSurface, surface},
		{hmMotionBlocking, motion},
		{hmMotionBlockingNoLeaves, motionNoLeaves},
	} {
		const bpe = 9
		const perLong = 64 / bpe
		packed := make([]uint64, (256+perLong-1)/perLong)
		for i, v := range hm.values {
			packed[i/perLong] |= uint64(v&0x1FF) << uint((i%perLong)*bpe)
		}
		w.VarInt(hm.id)
		w.VarInt(int32(len(packed)))
		for _, v := range packed {
			w.Int64(int64(v))
		}
	}

	// Sections via map-based buildPalette.
	sec := protocol.NewWriter(4096)
	startSec, endSec := c.sectionBounds()
	for i := startSec; i < endSec; i++ {
		s := c.sections[i]
		if s == nil {
			sec.Uint16(0)
			sec.Uint16(0)
			sec.Byte(0)
			sec.VarInt(int32(StateAir))
		} else {
			var nonEmpty, fluid uint16
			for _, v := range s {
				if isAirState(v) {
					continue
				}
				nonEmpty++
				if stateFlags(v)&flagFluid != 0 {
					fluid++
				}
			}
			sec.Uint16(nonEmpty)
			sec.Uint16(fluid)
			refWriteBlockPalette(sec, s)
		}
		if b := c.biomes[i]; b != nil {
			refWriteBiomePalette(sec, b)
		} else {
			sec.Byte(0)
			sec.VarInt(int32(c.biome))
		}
	}
	w.VarInt(int32(sec.Len()))
	w.Raw(sec.Bytes())

	c.writeBlockEntities(w)
	c.writeLight(w)
	return w.Bytes()
}

func referenceHeightmaps(c *Chunk) (surface, motion, motionNoLeaves [256]uint16) {
	minY := c.minY()
	startSec, endSec := c.sectionBounds()
	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			i := lz*16 + lx
			var haveSurface, haveMotion, haveNoLeaves bool
			for si := endSec - 1; si >= startSec; si-- {
				s := c.sections[si]
				if s == nil {
					continue
				}
				for ly := 15; ly >= 0; ly-- {
					y := MinY + si*16 + ly
					state := s[blockIndex(lx, y, lz)]
					if isAirState(state) {
						continue
					}
					h := uint16(y + 1 - minY)
					if !haveSurface {
						surface[i], haveSurface = h, true
					}
					if !haveMotion && blocksMotionOrFluid(state) {
						motion[i], haveMotion = h, true
					}
					if !haveNoLeaves && blocksMotionNoLeaves(state) {
						motionNoLeaves[i], haveNoLeaves = h, true
					}
					if haveSurface && haveMotion && haveNoLeaves {
						break
					}
				}
				if haveSurface && haveMotion && haveNoLeaves {
					break
				}
			}
		}
	}
	return surface, motion, motionNoLeaves
}

func refBuildPalette(s []uint16) ([]uint16, map[uint16]int) {
	indexOf := make(map[uint16]int)
	var palette []uint16
	for _, v := range s {
		if _, ok := indexOf[v]; !ok {
			indexOf[v] = len(palette)
			palette = append(palette, v)
		}
	}
	return palette, indexOf
}

func refWritePacked(w *protocol.Writer, bpe, count int, value func(i int) uint32) {
	perLong := 64 / bpe
	numLongs := (count + perLong - 1) / perLong
	mask := uint64(1)<<uint(bpe) - 1
	for l := 0; l < numLongs; l++ {
		var packed uint64
		for j := 0; j < perLong; j++ {
			idx := l*perLong + j
			if idx >= count {
				break
			}
			packed |= (uint64(value(idx)) & mask) << uint(j*bpe)
		}
		w.Int64(int64(packed))
	}
}

func refWriteBlockPalette(w *protocol.Writer, s *[sectionVol]uint16) {
	palette, indexOf := refBuildPalette(s[:])
	if len(palette) == 1 {
		w.Byte(0)
		w.VarInt(int32(palette[0]))
		return
	}
	bpe := bitsFor(len(palette))
	if bpe < 4 {
		bpe = 4
	}
	if bpe > 8 {
		bpe = bitsFor(totalBlockStates)
		w.Byte(byte(bpe))
		refWritePacked(w, bpe, sectionVol, func(i int) uint32 { return uint32(s[i]) })
		return
	}
	w.Byte(byte(bpe))
	w.VarInt(int32(len(palette)))
	for _, st := range palette {
		w.VarInt(int32(st))
	}
	refWritePacked(w, bpe, sectionVol, func(i int) uint32 { return uint32(indexOf[s[i]]) })
}

func refWriteBiomePalette(w *protocol.Writer, s *[biomeCellsPerSection]uint16) {
	palette, indexOf := refBuildPalette(s[:])
	if len(palette) == 1 {
		w.Byte(0)
		w.VarInt(int32(palette[0]))
		return
	}
	bpe := bitsFor(len(palette))
	if bpe < 1 {
		bpe = 1
	}
	if bpe > maxBiomeLinearBits {
		bpe = bitsFor(totalBiomes)
		w.Byte(byte(bpe))
		refWritePacked(w, bpe, biomeCellsPerSection, func(i int) uint32 { return uint32(s[i]) })
		return
	}
	w.Byte(byte(bpe))
	w.VarInt(int32(len(palette)))
	for _, st := range palette {
		w.VarInt(int32(st))
	}
	refWritePacked(w, bpe, biomeCellsPerSection, func(i int) uint32 { return uint32(indexOf[s[i]]) })
}

func TestEncodeByteExactAgainstReference(t *testing.T) {
	overworldGen := NewVanillaGenerator(12345)
	netherGen := NewNetherGenerator(12345)
	endGen := NewEndGenerator(12345)

	cases := []struct {
		name  string
		chunk *Chunk
	}{
		{"empty_overworld", makeLitChunk(t, NewChunk(0, 0, BiomePlains))},
		{"flat_lit", makeLitChunk(t, GenerateFlat(2, -3))},
		{"flat_unlit", GenerateFlat(2, -3)},
		{"overworld_ocean", makeLitChunk(t, overworldGen(0, 0))},
		{"overworld_land", makeLitChunk(t, overworldGen(16, -31))},
		{"nether", makeLitChunk(t, netherGen(0, 0))},
		{"end_island", makeLitChunk(t, endGen(0, 0))},
		{"end_void", makeLitChunk(t, endGen(20, 20))},
		{"stress_all_palettes", buildEncodeStressChunk(t)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := referenceEncodeChunk(tc.chunk)
			got := tc.chunk.encode()
			if !bytes.Equal(got, want) {
				minLen := len(got)
				if len(want) < minLen {
					minLen = len(want)
				}
				diffAt := -1
				for i := 0; i < minLen; i++ {
					if got[i] != want[i] {
						diffAt = i
						break
					}
				}
				t.Fatalf("encoded bytes differ (got len=%d, want len=%d, first diff at %d)", len(got), len(want), diffAt)
			}

			// Verify heightmaps and ParityHeightmaps also match exactly.
			ws, mb, nl := tc.chunk.heightmaps()
			rws, rmb, rnl := referenceHeightmaps(tc.chunk)
			if ws != rws || mb != rmb || nl != rnl {
				t.Fatalf("heightmaps differ from reference")
			}
			ph := tc.chunk.ParityHeightmaps()
			minY := tc.chunk.minY()
			for i := 0; i < 256; i++ {
				if int(ph[0][i]) != int(rws[i])+minY-1 ||
					int(ph[1][i]) != int(rmb[i])+minY-1 ||
					int(ph[2][i]) != int(rnl[i])+minY-1 {
					t.Fatalf("ParityHeightmaps[%d] mismatch: got (%d,%d,%d), want (%d,%d,%d)",
						i, ph[0][i], ph[1][i], ph[2][i],
						int(rws[i])+minY-1, int(rmb[i])+minY-1, int(rnl[i])+minY-1)
				}
			}
		})
	}
}

func TestEncodeConcurrentSafety(t *testing.T) {
	chunks := []*Chunk{
		makeLitChunk(t, GenerateFlat(0, 0)),
		makeLitChunk(t, NewVanillaGenerator(12345)(0, 0)),
		makeLitChunk(t, NewNetherGenerator(12345)(0, 0)),
		buildEncodeStressChunk(t),
	}
	want := make([][]byte, len(chunks))
	for i, c := range chunks {
		want[i] = referenceEncodeChunk(c)
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iter := 0; iter < 16; iter++ {
				idx := (worker + iter) % len(chunks)
				got := chunks[idx].encode()
				if !bytes.Equal(got, want[idx]) {
					t.Errorf("concurrent encode mismatch for chunk %d (len got=%d want=%d)", idx, len(got), len(want[idx]))
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestStateNamesExactEquivalence(t *testing.T) {
	stateByIDOnce.Do(buildStateTable)

	// Reference linear nameToStateID matching the pre-optimization algorithm.
	refNameToStateID := func(name string, props map[string]string) (uint16, bool) {
		defaultID, ok := defaultByName[name]
		if !ok {
			return StateAir, false
		}
		if len(props) == 0 {
			return defaultID, true
		}
		base := stateByIDTable[defaultID].Properties
		if len(base) == 0 {
			return defaultID, true
		}
		for _, id := range idsByName[name] {
			if propsMatchOverlay(stateByIDTable[id].Properties, base, props) {
				return id, true
			}
		}
		return defaultID, true
	}

	// Reference blockPaletteEntry sorting keys dynamically.
	refBlockPaletteEntry := func(id uint16) []byte {
		s, ok := stateByID(id)
		if !ok {
			s = stateName{Name: "minecraft:air"}
		}
		c := nbt.NewCompound().Set("Name", nbt.String(s.Name))
		if len(s.Properties) > 0 {
			keys := make([]string, 0, len(s.Properties))
			for k := range s.Properties {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			props := nbt.NewCompound()
			for _, k := range keys {
				props.Set(k, nbt.String(s.Properties[k]))
			}
			c.Set("Properties", props)
		}
		return nbt.Marshal(nbt.NewCompound().Set("e", c))
	}

	// Reference supportsEntitySpawn.
	refSupportsEntitySpawn := func(id uint16) bool {
		if id == StateAir || id == StateWater || id == StateLava {
			return false
		}
		if lightOpacity(id) > 0 {
			return true
		}
		state, ok := stateByID(id)
		if !ok {
			return false
		}
		name := state.Name
		for _, suffix := range []string{
			"_sapling", "_flower", "_tulip", "_mushroom", "_torch",
			"_rail", "_button", "_pressure_plate", "_carpet", "_banner",
			"_sign", "_hanging_sign", "_roots", "_fungus", "_vines", "_vines_plant",
		} {
			if strings.HasSuffix(name, suffix) {
				return false
			}
		}
		switch name {
		case "minecraft:short_grass", "minecraft:tall_grass", "minecraft:fern",
			"minecraft:large_fern", "minecraft:dead_bush", "minecraft:dandelion",
			"minecraft:poppy", "minecraft:allium", "minecraft:azure_bluet",
			"minecraft:oxeye_daisy", "minecraft:cornflower",
			"minecraft:lily_of_the_valley", "minecraft:sunflower",
			"minecraft:fire", "minecraft:soul_fire", "minecraft:nether_sprouts", "minecraft:lava":
			return false
		}
		return true
	}

	// Exhaustively check all 29,873 states for nameToStateID roundtrip,
	// supportsEntitySpawn, and blockPaletteEntry spot-checks across every block.
	checkedBlocks := make(map[string]bool, len(defaultByName))
	for id := 0; id < totalBlockStates; id++ {
		uid := uint16(id)
		st := stateByIDTable[uid]
		if st.Name == "" {
			continue
		}
		got, ok := nameToStateID(st.Name, st.Properties)
		if !ok || got != uid {
			t.Fatalf("nameToStateID(%q, %v) = (%d, %v), want (%d, true)", st.Name, st.Properties, got, ok, uid)
		}
		if gotSpawn, wantSpawn := supportsEntitySpawn(uid), refSupportsEntitySpawn(uid); gotSpawn != wantSpawn {
			t.Fatalf("supportsEntitySpawn(%d %q) = %v, want %v", uid, st.Name, gotSpawn, wantSpawn)
		}
		if !checkedBlocks[st.Name] {
			checkedBlocks[st.Name] = true
			gotNBT := nbt.Marshal(nbt.NewCompound().Set("e", blockPaletteEntry(uid)))
			wantNBT := refBlockPaletteEntry(uid)
			if !bytes.Equal(gotNBT, wantNBT) {
				t.Fatalf("blockPaletteEntry(%d %q) NBT bytes differ", uid, st.Name)
			}
		}
	}

	// Edge cases: partial overrides, unknown keys, illegal values, mixed valid+illegal, unknown block.
	edgeCases := []struct {
		name  string
		props map[string]string
	}{
		{"minecraft:stone", map[string]string{"ignored": "yes"}},
		{"minecraft:oak_stairs", map[string]string{"facing": "east", "waterlogged": "true"}},
		{"minecraft:oak_stairs", map[string]string{"facing": "east", "unknown_prop": "foo"}},
		{"minecraft:oak_stairs", map[string]string{"facing": "east", "half": "invalid"}},
		{"minecraft:redstone_wire", map[string]string{"power": "15", "north": "side", "south": "up"}},
		{"minecraft:redstone_wire", map[string]string{"power": "99", "north": "side"}},
		{"minecraft:note_block", map[string]string{"note": "24", "instrument": "harp", "powered": "true"}},
		{"minecraft:cave_vines", map[string]string{"age": "25", "berries": "true"}},
		{"minecraft:not_a_block", map[string]string{"a": "b"}},
	}
	for _, tc := range edgeCases {
		gotID, gotOK := nameToStateID(tc.name, tc.props)
		wantID, wantOK := refNameToStateID(tc.name, tc.props)
		if gotID != wantID || gotOK != wantOK {
			t.Errorf("nameToStateID(%q, %v) = (%d, %v), want (%d, %v)", tc.name, tc.props, gotID, gotOK, wantID, wantOK)
		}
	}
	if got, want := supportsEntitySpawn(totalBlockStates), refSupportsEntitySpawn(totalBlockStates); got != want {
		t.Errorf("supportsEntitySpawn(out of bounds) = %v, want %v", got, want)
	}
}

func BenchmarkChunkEncode(b *testing.B) {
	flat := makeLitChunk(b, GenerateFlat(0, 0))
	overworld := makeLitChunk(b, NewVanillaGenerator(12345)(16, -31))
	nether := makeLitChunk(b, NewNetherGenerator(12345)(0, 0))
	end := makeLitChunk(b, NewEndGenerator(12345)(0, 0))
	stress := buildEncodeStressChunk(b)

	cases := []struct {
		name  string
		chunk *Chunk
	}{
		{"Flat", flat},
		{"Overworld", overworld},
		{"Nether", nether},
		{"End", end},
		{"StressAllPalettes", stress},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var sink int
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				sink += len(tc.chunk.encode())
			}
			if sink == 0 {
				b.Fatal("empty encode output")
			}
		})
	}
}

func BenchmarkChunkHeightmaps(b *testing.B) {
	flat := GenerateFlat(0, 0)
	overworld := NewVanillaGenerator(12345)(16, -31)
	nether := NewNetherGenerator(12345)(0, 0)
	end := NewEndGenerator(12345)(0, 0)

	cases := []struct {
		name  string
		chunk *Chunk
	}{
		{"Flat", flat},
		{"Overworld", overworld},
		{"Nether", nether},
		{"End", end},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var sink uint16
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				s, m, nl := tc.chunk.heightmaps()
				sink += s[0] + m[0] + nl[0]
			}
			_ = sink
		})
	}
}

func BenchmarkStateNames(b *testing.B) {
	stateByIDOnce.Do(buildStateTable)
	stairsProps := map[string]string{"facing": "east", "half": "top", "waterlogged": "true"}
	wireProps := map[string]string{"north": "side", "south": "up", "east": "none", "west": "side", "power": "15"}
	stairsID, _ := nameToStateID("minecraft:oak_stairs", stairsProps)

	b.Run("NameToStateID_Default", func(b *testing.B) {
		b.ReportAllocs()
		var sink uint16
		for i := 0; i < b.N; i++ {
			id, _ := nameToStateID("minecraft:oak_stairs", nil)
			sink += id
		}
		_ = sink
	})
	b.Run("NameToStateID_OakStairs", func(b *testing.B) {
		b.ReportAllocs()
		var sink uint16
		for i := 0; i < b.N; i++ {
			id, _ := nameToStateID("minecraft:oak_stairs", stairsProps)
			sink += id
		}
		_ = sink
	})
	b.Run("NameToStateID_RedstoneWire", func(b *testing.B) {
		b.ReportAllocs()
		var sink uint16
		for i := 0; i < b.N; i++ {
			id, _ := nameToStateID("minecraft:redstone_wire", wireProps)
			sink += id
		}
		_ = sink
	})
	b.Run("BlockPaletteEntry_OakStairs", func(b *testing.B) {
		b.ReportAllocs()
		var sink int
		for i := 0; i < b.N; i++ {
			sink += blockPaletteEntry(stairsID).Len()
		}
		_ = sink
	})
	b.Run("SupportsEntitySpawn_Flower", func(b *testing.B) {
		dandelion, _ := nameToStateID("minecraft:dandelion", nil)
		b.ReportAllocs()
		var sink bool
		for i := 0; i < b.N; i++ {
			sink = supportsEntitySpawn(dandelion)
		}
		_ = sink
	})
}
