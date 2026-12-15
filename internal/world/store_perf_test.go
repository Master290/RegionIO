package world

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"regionio/internal/nbt"
)

// store_perf_test.go benchmarks and verifies the Anvil chunk load/save NBT
// codec (Store.LoadChunk / Store.SaveChunk / nbtToChunkVersioned / chunkToNBT /
// readBlockStates / readBiomes / paletteStateID / unpackIndices) and
// RegionFile I/O (ReadChunk / WriteChunk).

var (
	storePerfRichOnce sync.Once
	storePerfRich     *Chunk
)

// storePerfRichChunk returns a realistic lit Overworld chunk populated with
// block entities, structures, scheduled block/fluid ticks, and persisted
// falling blocks so benchmarks and round-trip tests exercise every Anvil field.
func storePerfRichChunk(tb testing.TB) *Chunk {
	tb.Helper()
	storePerfRichOnce.Do(func() {
		_, ow := anvilPerfChunks(tb)
		c, _ := ow.snapshot()
		c.X = 7
		c.Z = -11
		c.AddStructureBlockEntity(StructureBlockEntity{
			ID:            "minecraft:chest",
			X:             7*16 + 3,
			Y:             65,
			Z:             -11*16 + 4,
			LootTable:     "minecraft:chests/simple_dungeon",
			LootTableSeed: 987654321,
		})
		c.AddStructureBlockEntity(StructureBlockEntity{
			ID: "minecraft:beehive",
			X:  7*16 + 8,
			Y:  72,
			Z:  -11*16 + 9,
			Bees: []BeehiveOccupant{
				{EntityID: "minecraft:bee", TicksInHive: 120, MinTicksInHive: 600},
			},
		})
		c.AddStructureStart(StructureStartRecord{
			StructureID: "minecraft:village_plains",
			ChunkX:      7,
			ChunkZ:      -11,
			References:  2,
			FullBox:     [6]int{112, 60, -176, 127, 80, -161},
			Pieces: []StructurePieceRecord{
				{
					ID:          "minecraft:jigsaw",
					Box:         [6]int{112, 60, -176, 127, 80, -161},
					Orientation: 1,
					GenDepth:    0,
				},
			},
		})
		c.AddStructureReference("minecraft:village_plains", 7, -11)
		c.persistedTicks = []ScheduledBlockTickEntry{
			{X: 7*16 + 1, Y: 64, Z: -11*16 + 2, Kind: UpdateRedstone, Delay: 4, Priority: -1, BlockID: "minecraft:repeater"},
			{X: 7*16 + 2, Y: 63, Z: -11*16 + 2, Kind: UpdateFluid, Delay: 5, Priority: 0, BlockID: "minecraft:water"},
		}
		sandID, _ := nameToStateID("minecraft:sand", nil)
		c.persistedFallingBlocks = []FallingBlockEntitySnapshot{
			{
				UUID:                  [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16},
				X:                     float64(7*16) + 5.5,
				Y:                     75.25,
				Z:                     float64(-11*16) + 6.5,
				PrevX:                 float64(7*16) + 5.5,
				PrevY:                 75.5,
				PrevZ:                 float64(-11*16) + 6.5,
				VelY:                  -0.12,
				StartPos:              BlockPos{X: 7*16 + 5, Y: 76, Z: -11*16 + 6},
				BlockState:            sandID,
				Time:                  3,
				FallDistance:          0.75,
				DropItem:              true,
				FallDamagePerDistance: 2.0,
				FallDamageMax:         40,
			},
		}
		storePerfRich = c
	})
	return storePerfRich
}

// ---------------------------------------------------------------------------
// Benchmarks
// ---------------------------------------------------------------------------

// BenchmarkNBTToChunk measures nbtToChunk (compound tree -> Chunk) as well as
// full raw named-NBT bytes -> Chunk decoding across Flat, Overworld, Rich, and
// Dense chunks.
func BenchmarkNBTToChunk(b *testing.B) {
	flat, overworld := anvilPerfChunks(b)
	rich := storePerfRichChunk(b)
	dense := denseChunk(b)

	cases := []struct {
		name  string
		chunk *Chunk
	}{
		{"Flat", flat},
		{"Overworld", overworld},
		{"Rich", rich},
		{"Dense", dense},
	}

	for _, tc := range cases {
		raw := anvilPerfNBT(tc.chunk)
		rx, rz, lx, lz := regionIndex(tc.chunk.X, tc.chunk.Z)
		_, tag, err := nbt.UnmarshalNamed(raw)
		if err != nil {
			b.Fatal(err)
		}
		root := tag.(*nbt.Compound)

		b.Run("Tree/"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := nbtToChunk(root, rx, rz, lx, lz); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkChunkToNBT measures chunkToNBT (Chunk -> *nbt.Compound) and
// nbt.MarshalNamed("", chunkToNBTAliased(c)) across representative chunks.
func BenchmarkChunkToNBT(b *testing.B) {
	flat, overworld := anvilPerfChunks(b)
	rich := storePerfRichChunk(b)
	dense := denseChunk(b)

	cases := []struct {
		name  string
		chunk *Chunk
	}{
		{"Flat", flat},
		{"Overworld", overworld},
		{"Rich", rich},
		{"Dense", dense},
	}

	for _, tc := range cases {
		b.Run("Tree/"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var sink int
			for i := 0; i < b.N; i++ {
				root := chunkToNBT(tc.chunk)
				sink += root.Len()
			}
			if sink == 0 {
				b.Fatal("empty root")
			}
		})
		b.Run("Marshal/"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var sink int
			for i := 0; i < b.N; i++ {
				raw := nbt.MarshalNamed("", chunkToNBTAliased(tc.chunk))
				sink += len(raw)
			}
			if sink == 0 {
				b.Fatal("empty NBT")
			}
		})
	}
}

// BenchmarkRegionFileReadWrite measures RegionFile.ReadChunk and WriteChunk
// across Flat, Overworld, and Dense chunk payloads.
func BenchmarkRegionFileReadWrite(b *testing.B) {
	flat, overworld := anvilPerfChunks(b)
	dense := denseChunk(b)

	cases := []struct {
		name string
		raw  []byte
	}{
		{"Flat", anvilPerfNBT(flat)},
		{"Overworld", anvilPerfNBT(overworld)},
		{"Dense", anvilPerfNBT(dense)},
	}

	for _, tc := range cases {
		b.Run("Read/"+tc.name, func(b *testing.B) {
			rf, err := OpenRegion(b.TempDir(), 0, 0)
			if err != nil {
				b.Fatal(err)
			}
			defer rf.Close()
			if err := rf.WriteChunk(3, 4, tc.raw); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.raw)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				got, err := rf.ReadChunk(3, 4)
				if err != nil || len(got) != len(tc.raw) {
					b.Fatalf("ReadChunk: len=%d err=%v", len(got), err)
				}
			}
		})
		b.Run("Write/"+tc.name, func(b *testing.B) {
			rf, err := OpenRegion(b.TempDir(), 0, 0)
			if err != nil {
				b.Fatal(err)
			}
			defer rf.Close()
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.raw)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := rf.WriteChunk(3, 4, tc.raw); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkPaletteStateID measures block-state palette resolution from NBT
// compounds for a realistic mix of simple and multi-property blocks.
func BenchmarkPaletteStateID(b *testing.B) {
	_, ow := anvilPerfChunks(b)
	seen := make(map[uint16]struct{})
	type entry struct {
		name string
		comp *nbt.Compound
	}
	var entries []entry
	for si := 0; si < SectionCount; si++ {
		s := ow.sections[si]
		if s == nil {
			continue
		}
		for _, id := range s {
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			st, ok := stateByID(id)
			if !ok {
				continue
			}
			entries = append(entries, entry{name: st.Name, comp: blockPaletteEntry(id)})
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	var sink uint64
	for i := 0; i < b.N; i++ {
		for _, e := range entries {
			id, ok := paletteStateID(e.name, e.comp)
			if !ok {
				b.Fatalf("unresolved %s", e.name)
			}
			sink += uint64(id)
		}
	}
	if sink == 0 {
		b.Fatal("unexpected zero sink")
	}
}

// BenchmarkUnpackBlockIndices measures unpackIndices across the common block
// storage bit widths (4, 5, 6, 8, 9, 12 bits).
func BenchmarkUnpackBlockIndices(b *testing.B) {
	rng := rand.New(rand.NewPCG(101, 202))
	for _, bits := range []int{4, 5, 6, 8, 9, 12} {
		palLen := min(1<<bits, 256)
		ids := make([]uint16, palLen)
		for i := range ids {
			ids[i] = uint16(i + 1)
		}
		mapped := make([]uint16, sectionVol)
		for i := range mapped {
			mapped[i] = uint16(rng.IntN(palLen))
		}
		data := packMapped(mapped, bits)
		var dst [sectionVol]uint16
		b.Run(fmt.Sprintf("bits=%d", bits), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if err := unpackIndices(dst[:], ids, data, bits); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkStoreLoadChunkRich measures full Store.LoadChunk on a rich chunk
// with block entities, structures, scheduled ticks, and falling blocks, as well
// as parallel Store.LoadChunk reads on Overworld.
func BenchmarkStoreLoadChunkRich(b *testing.B) {
	rich := storePerfRichChunk(b)
	store, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()
	if err := store.SaveChunk(rich); err != nil {
		b.Fatal(err)
	}
	b.Run("Serial", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := store.LoadChunk(rich.X, rich.Z); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if _, err := store.LoadChunk(rich.X, rich.Z); err != nil {
					b.Error(err)
					return
				}
			}
		})
	})
}

// BenchmarkDirectChunkCodec measures the direct binary NBT chunk encoder
// (appendChunkNBT) and streaming binary NBT chunk decoder (decodeChunkNBTBytes)
// independently of zlib and disk I/O.
func BenchmarkDirectChunkCodec(b *testing.B) {
	flat, overworld := anvilPerfChunks(b)
	rich := storePerfRichChunk(b)
	dense := denseChunk(b)

	cases := []struct {
		name  string
		chunk *Chunk
	}{
		{"Flat", flat},
		{"Overworld", overworld},
		{"Rich", rich},
		{"Dense", dense},
	}

	for _, tc := range cases {
		raw := anvilPerfNBT(tc.chunk)
		rx, rz, lx, lz := regionIndex(tc.chunk.X, tc.chunk.Z)
		b.Run("Encode/"+tc.name, func(b *testing.B) {
			buf := make([]byte, 0, len(raw)+4096)
			b.ReportAllocs()
			b.SetBytes(int64(len(raw)))
			b.ResetTimer()
			var sink int
			for i := 0; i < b.N; i++ {
				buf = appendChunkNBT(buf[:0], tc.chunk)
				sink += len(buf)
			}
			if sink == 0 {
				b.Fatal("empty NBT")
			}
		})
		b.Run("Decode/"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(raw)))
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := decodeChunkNBTBytes(raw, rx, rz, lx, lz, true); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Round-trip bit-exactness, corrupted-input, and concurrent -race tests
// ---------------------------------------------------------------------------

func TestStorePerfRichChunkRoundTripBitExact(t *testing.T) {
	rich := storePerfRichChunk(t)
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.SaveChunk(rich); err != nil {
		t.Fatalf("SaveChunk: %v", err)
	}

	// Verify on-disk NBT bytes match legacy encoding bit-for-bit.
	rx, rz, lx, lz := regionIndex(rich.X, rich.Z)
	rf := store.regions[[2]int{rx, rz}]
	gotRaw, err := rf.ReadChunk(lx, lz)
	if err != nil {
		t.Fatalf("ReadChunk: %v", err)
	}
	snap, _ := rich.snapshot()
	wantRaw := nbt.MarshalNamed("", legacyChunkNBT(snap))
	if !bytes.Equal(gotRaw, wantRaw) {
		t.Fatalf("saved chunk NBT differs from legacy encoding: got %d bytes, want %d bytes", len(gotRaw), len(wantRaw))
	}

	loaded, err := store.LoadChunk(rich.X, rich.Z)
	if err != nil {
		t.Fatalf("LoadChunk: %v", err)
	}
	assertChunksEqual(t, loaded, rich)

	// Verify metadata survived: block entities, structures, ticks, falling blocks.
	if len(loaded.blockEntities) != len(rich.blockEntities) {
		t.Fatalf("blockEntities len = %d, want %d", len(loaded.blockEntities), len(rich.blockEntities))
	}
	if len(loaded.structureStarts) != len(rich.structureStarts) {
		t.Fatalf("structureStarts len = %d, want %d", len(loaded.structureStarts), len(rich.structureStarts))
	}
	if len(loaded.structureRefs["minecraft:village_plains"]) != len(rich.structureRefs["minecraft:village_plains"]) {
		t.Fatalf("structureRefs mismatch: got %v, want %v", loaded.structureRefs, rich.structureRefs)
	}
	if len(loaded.persistedTicks) != len(rich.persistedTicks) {
		t.Fatalf("persistedTicks len = %d, want %d", len(loaded.persistedTicks), len(rich.persistedTicks))
	}
	if len(loaded.persistedFallingBlocks) != len(rich.persistedFallingBlocks) {
		t.Fatalf("persistedFallingBlocks len = %d, want %d", len(loaded.persistedFallingBlocks), len(rich.persistedFallingBlocks))
	}
	if loaded.persistedFallingBlocks[0].UUID != rich.persistedFallingBlocks[0].UUID ||
		loaded.persistedFallingBlocks[0].BlockState != rich.persistedFallingBlocks[0].BlockState {
		t.Fatalf("falling block mismatch: got %+v, want %+v", loaded.persistedFallingBlocks[0], rich.persistedFallingBlocks[0])
	}

	// Re-save the loaded chunk and verify second round-trip produces identical chunks.
	if err := store.SaveChunk(loaded); err != nil {
		t.Fatalf("second SaveChunk: %v", err)
	}
	reloaded, err := store.LoadChunk(rich.X, rich.Z)
	if err != nil {
		t.Fatalf("second LoadChunk: %v", err)
	}
	assertChunksEqual(t, reloaded, rich)
}

func TestStorePerfCorruptedInputs(t *testing.T) {
	_, ow := anvilPerfChunks(t)
	validRaw := anvilPerfNBT(ow)
	rx, rz, lx, lz := regionIndex(ow.X, ow.Z)

	writeAndLoad := func(t *testing.T, raw []byte) (*Chunk, error) {
		t.Helper()
		dir := t.TempDir()
		rf, err := OpenRegion(filepath.Join(dir, "region"), rx, rz)
		if err != nil {
			t.Fatal(err)
		}
		if err := rf.WriteChunk(lx, lz, raw); err != nil {
			rf.Close()
			t.Fatal(err)
		}
		rf.Close()
		store, err := NewStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		return store.LoadChunk(ow.X, ow.Z)
	}

	t.Run("empty_payload", func(t *testing.T) {
		if _, err := writeAndLoad(t, nil); err == nil {
			t.Fatal("accepted empty NBT payload")
		}
	})
	t.Run("truncated_nbt", func(t *testing.T) {
		for _, cut := range []int{1, 3, 10, len(validRaw) / 4, len(validRaw) / 2, len(validRaw) - 1} {
			if _, err := writeAndLoad(t, validRaw[:cut]); err == nil {
				t.Fatalf("accepted truncated NBT at offset %d", cut)
			}
		}
	})
	t.Run("non_compound_root", func(t *testing.T) {
		raw := nbt.MarshalNamed("", nbt.Int(42))
		if _, err := writeAndLoad(t, raw); err == nil {
			t.Fatal("accepted non-compound NBT root")
		}
	})
	t.Run("wrong_generator_version", func(t *testing.T) {
		root := chunkToNBT(ow)
		root.Set(generatorVersionTag, nbt.Int(generatorVersion-1))
		if _, err := writeAndLoad(t, nbt.MarshalNamed("", root)); !errors.Is(err, ErrChunkNotFound) {
			t.Fatalf("err = %v, want ErrChunkNotFound", err)
		}
	})
	t.Run("coord_mismatch", func(t *testing.T) {
		root := chunkToNBT(ow)
		root.Set("xPos", nbt.Int(ow.X+1))
		if _, err := writeAndLoad(t, nbt.MarshalNamed("", root)); err == nil {
			t.Fatal("accepted coordinate mismatch")
		}
	})
	t.Run("duplicate_section_Y", func(t *testing.T) {
		root := chunkToNBT(NewChunk(ow.X, ow.Z, BiomePlains))
		secTag, _ := root.Get("sections")
		secList := secTag.(nbt.List)
		secList.Elems[1].(*nbt.Compound).Set("Y", nbt.Byte(minYSection))
		if _, err := writeAndLoad(t, nbt.MarshalNamed("", root)); err == nil {
			t.Fatal("accepted duplicate section Y")
		}
	})
	t.Run("out_of_range_palette_index", func(t *testing.T) {
		c := NewChunk(ow.X, ow.Z, BiomePlains)
		c.SetBlock(0, 0, 0, StateStone)
		c.SetBlock(1, 0, 0, StateDirt)
		root := chunkToNBT(c)
		secTag, _ := root.Get("sections")
		secList := secTag.(nbt.List)
		si := (0 - MinY) >> 4
		bsTag, _ := secList.Elems[si].(*nbt.Compound).Get("block_states")
		bs := bsTag.(*nbt.Compound)
		dataTag, _ := bs.Get("data")
		data := slices.Clone(dataTag.(nbt.LongArray))
		data[0] |= 0xF // index 15, palette only has 2 entries
		bs.Set("data", data)
		if _, err := writeAndLoad(t, nbt.MarshalNamed("", root)); err == nil {
			t.Fatal("accepted out-of-range block palette index")
		}
	})
	t.Run("bad_light_length_clears_lightReady", func(t *testing.T) {
		root := chunkToNBT(ow)
		secTag, _ := root.Get("sections")
		secList := secTag.(nbt.List)
		secList.Elems[0].(*nbt.Compound).Set("SkyLight", nbt.ByteArray{1, 2, 3})
		loaded, err := writeAndLoad(t, nbt.MarshalNamed("", root))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if loaded.lightReady {
			t.Fatal("expected lightReady=false when SkyLight length != 2048")
		}
	})
	t.Run("invalid_region_compression_and_length", func(t *testing.T) {
		dir := t.TempDir()
		rf, err := OpenRegion(dir, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer rf.Close()
		if err := rf.WriteChunk(0, 0, []byte("hello")); err != nil {
			t.Fatal(err)
		}
		loc := rf.Location(0, 0)
		off := int64(loc>>8) * sectorSize
		rawFile, err := os.OpenFile(rf.Path(), os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer rawFile.Close()
		// Corrupt compression byte to 99.
		if _, err := rawFile.WriteAt([]byte{99}, off+4); err != nil {
			t.Fatal(err)
		}
		if _, err := rf.ReadChunk(0, 0); err == nil {
			t.Fatal("accepted unsupported compression type")
		}
		// Corrupt length to exceed sector allocation.
		var badLen [4]byte
		binary.BigEndian.PutUint32(badLen[:], sectorSize*10)
		if _, err := rawFile.WriteAt(badLen[:], off); err != nil {
			t.Fatal(err)
		}
		if _, err := rf.ReadChunk(0, 0); err == nil {
			t.Fatal("accepted out-of-range record length")
		}
	})
}

func TestStorePerfConcurrentSaveLoadRace(t *testing.T) {
	chunks := anvilTestChunks(t)
	rich := storePerfRichChunk(t)
	all := make([]*Chunk, 0, len(chunks)+1)
	for _, name := range sortedChunkNames(chunks) {
		c, _ := chunks[name].snapshot()
		all = append(all, c)
	}
	rc, _ := rich.snapshot()
	all = append(all, rc)
	// Assign unique coordinates in the same region so all goroutines hammer one RegionFile.
	for i, c := range all {
		c.X = int32(i)
		c.Z = 0
	}

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	for _, c := range all {
		if err := store.SaveChunk(c); err != nil {
			t.Fatalf("seed SaveChunk(%d,0): %v", c.X, err)
		}
	}

	const readers, writers, iters = 6, 2, 16
	var wg sync.WaitGroup
	errs := make(chan error, readers+writers)
	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				want := all[(id+i)%len(all)]
				got, err := store.LoadChunk(want.X, want.Z)
				if err != nil {
					errs <- fmt.Errorf("reader %d iter %d LoadChunk(%d,%d): %w", id, i, want.X, want.Z, err)
					return
				}
				if got.X != want.X || got.Z != want.Z || got.lightReady != want.lightReady {
					errs <- fmt.Errorf("reader %d iter %d metadata mismatch", id, i)
					return
				}
				if got.GetBlock(0, 0, 0) != want.GetBlock(0, 0, 0) {
					errs <- fmt.Errorf("reader %d iter %d block mismatch", id, i)
					return
				}
			}
		}(r)
	}
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters/2; i++ {
				c := all[(id+i)%len(all)]
				if err := store.SaveChunk(c); err != nil {
					errs <- fmt.Errorf("writer %d iter %d SaveChunk(%d,%d): %w", id, i, c.X, c.Z, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestStorePerfAppendChunkNBTBitExactCorpus(t *testing.T) {
	chunks := anvilTestChunks(t)
	chunks["rich"] = storePerfRichChunk(t)
	for _, name := range sortedChunkNames(chunks) {
		c := chunks[name]
		t.Run(name, func(t *testing.T) {
			got := appendChunkNBT(nil, c)
			want := nbt.MarshalNamed("", chunkToNBT(c))
			if !bytes.Equal(got, want) {
				t.Fatalf("appendChunkNBT(%s) differs from nbt.MarshalNamed(chunkToNBT): got %d bytes, want %d bytes", name, len(got), len(want))
			}
			rx, rz, lx, lz := regionIndex(c.X, c.Z)
			decoded, err := decodeChunkNBTBytes(got, rx, rz, lx, lz, true)
			if err != nil {
				t.Fatalf("decodeChunkNBTBytes(%s): %v", name, err)
			}
			assertChunksEqual(t, decoded, c)
		})
	}
}

func TestStorePerfStreamingDecoderEdgeOrdersAndVanillaSections(t *testing.T) {
	// Build a chunk with reversed compound key orders (data before palette,
	// Properties before Name, block_states/biomes/SkyLight before Y, sections
	// before xPos/zPos/isLightOn), plus vanilla out-of-bounds light-only
	// sections at Y=-5 and Y=20, plus a non-plains uniform biome with a missing
	// section to verify default BiomePlains fill.
	c := NewChunk(2, -3, 5) // non-plains biome
	stairsID, ok := nameToStateID("minecraft:oak_stairs", map[string]string{
		"facing": "west", "half": "top", "shape": "outer_left", "waterlogged": "true",
	})
	if !ok {
		t.Fatal("failed to resolve oak_stairs")
	}
	c.SetBlock(0, 0, 0, stairsID)
	c.SetBlock(1, 0, 0, StateStone)
	c.SetBlock(2, 0, 0, StateDirt)

	// Manually construct a reversed-order section compound for Y=0 (si=4).
	bsRef := sectionToNBT(c, 4)
	bsTag, _ := bsRef.Get("block_states")
	bsOrig := bsTag.(*nbt.Compound)
	dataTag, _ := bsOrig.Get("data")
	palTag, _ := bsOrig.Get("palette")
	palOrig := palTag.(nbt.List)

	// Reverse Properties before Name on every palette entry.
	revPal := make([]nbt.Tag, len(palOrig.Elems))
	for i, e := range palOrig.Elems {
		ec := e.(*nbt.Compound)
		rc := nbt.NewCompound()
		if p, hasP := ec.Get("Properties"); hasP {
			rc.Set("Properties", p)
		}
		n, _ := ec.Get("Name")
		rc.Set("Name", n)
		revPal[i] = rc
	}
	revBS := nbt.NewCompound().
		Set("data", dataTag).
		Set("palette", nbt.List{ElemID: nbt.TagCompound, Elems: revPal})

	revBiomes := nbt.NewCompound().
		Set("palette", nbt.List{ElemID: nbt.TagString, Elems: []nbt.Tag{nbt.String(biomeNameByID(5))}})

	var skyArr [2048]byte
	for i := range skyArr {
		skyArr[i] = 0xFF
	}
	revSec := nbt.NewCompound().
		Set("SkyLight", nbt.ByteArray(skyArr[:])).
		Set("biomes", revBiomes).
		Set("block_states", revBS).
		Set("Y", nbt.Byte(0))

	// Vanilla light-only out-of-bounds sections (no block_states or biomes).
	oobLow := nbt.NewCompound().Set("Y", nbt.Byte(-5)).Set("SkyLight", nbt.ByteArray(skyArr[:]))
	oobHigh := nbt.NewCompound().Set("Y", nbt.Byte(20)).Set("SkyLight", nbt.ByteArray(skyArr[:]))

	root := nbt.NewCompound().
		Set("sections", nbt.List{ElemID: nbt.TagCompound, Elems: []nbt.Tag{oobLow, revSec, oobHigh}}).
		Set("isLightOn", nbt.Byte(1)).
		Set("zPos", nbt.Int(c.Z)).
		Set("xPos", nbt.Int(c.X)).
		Set(generatorVersionTag, nbt.Int(generatorVersion)).
		Set("DataVersion", nbt.Int(dataVersion26))

	raw := nbt.MarshalNamed("", root)
	rx, rz, lx, lz := regionIndex(c.X, c.Z)

	gotStream, err := decodeChunkNBTBytes(raw, rx, rz, lx, lz, true)
	if err != nil {
		t.Fatalf("decodeChunkNBTBytes: %v", err)
	}
	_, treeTag, err := nbt.UnmarshalNamed(raw)
	if err != nil {
		t.Fatalf("UnmarshalNamed: %v", err)
	}
	gotTree, err := nbtToChunkVersioned(treeTag.(*nbt.Compound), rx, rz, lx, lz, true)
	if err != nil {
		t.Fatalf("nbtToChunkVersioned: %v", err)
	}
	assertChunksEqual(t, gotStream, gotTree)
	if gotStream.GetBlock(0, 0, 0) != stairsID {
		t.Fatalf("stairs block = %d, want %d", gotStream.GetBlock(0, 0, 0), stairsID)
	}
	if gotStream.GetBiome(0, 0, 0) != 5 {
		t.Fatalf("section Y=0 biome = %d, want 5", gotStream.GetBiome(0, 0, 0))
	}
	// Absent section Y=16 must still fall back to BiomePlains just like nbtToChunkVersioned.
	if gotStream.GetBiome(0, 16, 0) != BiomePlains {
		t.Fatalf("absent section biome = %d, want BiomePlains (%d)", gotStream.GetBiome(0, 16, 0), BiomePlains)
	}
}

func TestStorePerfUnpackIndicesBytesMatchesLegacy(t *testing.T) {
	rng := rand.New(rand.NewPCG(77, 88))
	for bits := 1; bits <= 13; bits++ {
		for _, n := range []int{biomeCellsPerSection, sectionVol} {
			for _, palLen := range []int{2, min(1<<bits, 16), min(1<<bits, 64), min(1<<bits, 300)} {
				if palLen < 1 || palLen > (1<<bits) {
					continue
				}
				ids := make([]uint16, palLen)
				for i := range ids {
					ids[i] = uint16(rng.IntN(totalBlockStates))
				}
				perLong := 64 / bits
				numLongs := (n + perLong - 1) / perLong
				data := make(nbt.LongArray, numLongs)
				for i := range data {
					data[i] = int64(rng.Uint64())
				}
				if rng.IntN(2) == 0 {
					for i := 0; i < n; i++ {
						idx := int64(rng.IntN(palLen))
						li, off := i/perLong, uint((i%perLong)*bits)
						mask := (int64(1)<<uint(bits) - 1) << off
						data[li] = data[li]&^mask | idx<<off
					}
				}
				raw := make([]byte, numLongs*8)
				for i, v := range data {
					binary.BigEndian.PutUint64(raw[i*8:], uint64(v))
				}
				want := make([]uint16, n)
				got := make([]uint16, n)
				wantErr := legacyUnpackIndices(want, ids, data, bits)
				gotErr := unpackIndicesBytes(got, ids, raw, bits)
				if (wantErr == nil) != (gotErr == nil) {
					t.Fatalf("bits=%d n=%d pal=%d: err=%v, wantErr=%v", bits, n, palLen, gotErr, wantErr)
				}
				if wantErr == nil && !slices.Equal(got, want) {
					t.Fatalf("bits=%d n=%d pal=%d: unpacked mismatch", bits, n, palLen)
				}
				if wantErr != nil && gotErr.Error() != wantErr.Error() {
					t.Fatalf("bits=%d: err=%q, want %q", bits, gotErr, wantErr)
				}
			}
		}
	}
}
