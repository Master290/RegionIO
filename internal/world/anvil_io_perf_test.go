package world

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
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
	"regionio/internal/registry"
)

// anvil_io_perf_test.go covers the Anvil chunk I/O, zlib/gzip codec, and
// playerdata persistence hot paths: benchmarks (so a regression is a number,
// not an opinion) and the equivalence tests that pin the optimized encoders to
// the byte layout they replaced.

var (
	anvilPerfOnce      sync.Once
	anvilPerfFlat      *Chunk
	anvilPerfOverworld *Chunk
)

// anvilPerfChunks returns a lit flat chunk and a lit realistic Overworld chunk
// (the seed-12345 land fixture chunk the encode benchmarks use). They are built
// once; benchmarks only read them.
func anvilPerfChunks(tb testing.TB) (flat, overworld *Chunk) {
	tb.Helper()
	anvilPerfOnce.Do(func() {
		anvilPerfFlat = makeLitChunk(tb, GenerateFlat(0, 0))
		anvilPerfOverworld = makeLitChunk(tb, NewVanillaGenerator(12345)(16, -31))
	})
	return anvilPerfFlat, anvilPerfOverworld
}

// anvilPerfNBT returns the marshaled named-NBT bytes of a chunk, the exact
// payload RegionFile.WriteChunk compresses.
func anvilPerfNBT(c *Chunk) []byte {
	return nbt.MarshalNamed("", chunkToNBT(c))
}

func BenchmarkZlibDeflate(b *testing.B) {
	flat, overworld := anvilPerfChunks(b)
	cases := []struct {
		name string
		src  []byte
	}{
		{"Small1KiB", anvilPerfNBT(flat)[:1024]},
		{"FlatChunk", anvilPerfNBT(flat)},
		{"OverworldChunk", anvilPerfNBT(overworld)},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.src)))
			for i := 0; i < b.N; i++ {
				out, err := zlibDeflate(tc.src)
				if err != nil || len(out) == 0 {
					b.Fatalf("zlibDeflate: %v", err)
				}
			}
		})
	}
}

func BenchmarkZlibInflate(b *testing.B) {
	flat, overworld := anvilPerfChunks(b)
	cases := []struct {
		name string
		src  []byte
	}{
		{"Small1KiB", anvilPerfNBT(flat)[:1024]},
		{"FlatChunk", anvilPerfNBT(flat)},
		{"OverworldChunk", anvilPerfNBT(overworld)},
	}
	for _, tc := range cases {
		packed, err := zlibDeflate(tc.src)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(tc.src)))
			for i := 0; i < b.N; i++ {
				out, err := zlibInflate(packed)
				if err != nil || len(out) != len(tc.src) {
					b.Fatalf("zlibInflate: len=%d err=%v", len(out), err)
				}
			}
		})
	}
}

// BenchmarkAnvilChunkToNBT measures chunk -> NBT tree -> named NBT bytes, i.e.
// everything SaveChunk does before compression and disk I/O.
func BenchmarkAnvilChunkToNBT(b *testing.B) {
	flat, overworld := anvilPerfChunks(b)
	for _, tc := range []struct {
		name  string
		chunk *Chunk
	}{{"Flat", flat}, {"Overworld", overworld}} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var sink int
			for i := 0; i < b.N; i++ {
				sink += len(nbt.MarshalNamed("", chunkToNBT(tc.chunk)))
			}
			if sink == 0 {
				b.Fatal("empty NBT")
			}
		})
	}
}

// BenchmarkAnvilNBTToChunk measures named NBT bytes -> tree -> Chunk, i.e.
// everything LoadChunk does after the region read and inflate.
func BenchmarkAnvilNBTToChunk(b *testing.B) {
	flat, overworld := anvilPerfChunks(b)
	for _, tc := range []struct {
		name  string
		chunk *Chunk
	}{{"Flat", flat}, {"Overworld", overworld}} {
		raw := anvilPerfNBT(tc.chunk)
		rx, rz, lx, lz := regionIndex(tc.chunk.X, tc.chunk.Z)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_, tag, err := nbt.UnmarshalNamed(raw)
				if err != nil {
					b.Fatal(err)
				}
				if _, err := nbtToChunk(tag.(*nbt.Compound), rx, rz, lx, lz); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkStoreSaveChunk is the full Store.SaveChunk path including zlib and
// the two fsyncs RegionFile.WriteChunk does for crash safety.
func BenchmarkStoreSaveChunk(b *testing.B) {
	flat, overworld := anvilPerfChunks(b)
	for _, tc := range []struct {
		name  string
		chunk *Chunk
	}{{"Flat", flat}, {"Overworld", overworld}} {
		b.Run(tc.name, func(b *testing.B) {
			store, err := NewStore(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			defer store.Close()
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := store.SaveChunk(tc.chunk); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkStoreLoadChunk is the full Store.LoadChunk path: region read,
// inflate, NBT decode, and chunk reconstruction.
func BenchmarkStoreLoadChunk(b *testing.B) {
	flat, overworld := anvilPerfChunks(b)
	for _, tc := range []struct {
		name  string
		chunk *Chunk
	}{{"Flat", flat}, {"Overworld", overworld}} {
		b.Run(tc.name, func(b *testing.B) {
			store, err := NewStore(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			defer store.Close()
			if err := store.SaveChunk(tc.chunk); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := store.LoadChunk(tc.chunk.X, tc.chunk.Z); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// anvilPerfPlayer builds a representative survival player: a full-ish
// inventory, ender chest, spawn, and abilities.
func anvilPerfPlayer() PlayerData {
	d := DefaultPlayerData(142.75, 68.5, -310.25)
	d.GameMode = 0
	d.Health = 17.5
	items := []string{
		"minecraft:stone", "minecraft:dirt", "minecraft:oak_planks", "minecraft:cobblestone",
		"minecraft:iron_ingot", "minecraft:diamond", "minecraft:torch", "minecraft:bread",
	}
	for slot := 0; slot < PlayerInventorySlots-1; slot++ {
		d.Inventory[slot] = NewNamedItemStack(items[slot%len(items)], int32(1+slot%64))
	}
	for slot := 0; slot < PlayerEnderChestSlots; slot += 2 {
		d.EnderItems[slot] = NewNamedItemStack(items[slot%len(items)], 16)
	}
	return d
}

func BenchmarkPlayerDataMarshal(b *testing.B) {
	d := anvilPerfPlayer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		out, err := MarshalPlayerDataNBT(d)
		if err != nil || len(out) == 0 {
			b.Fatalf("MarshalPlayerDataNBT: %v", err)
		}
	}
}

func BenchmarkPlayerDataUnmarshal(b *testing.B) {
	raw, err := MarshalPlayerDataNBT(anvilPerfPlayer())
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := UnmarshalPlayerDataNBT(raw); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkPlayerDataSave(b *testing.B) {
	store, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()
	d := anvilPerfPlayer()
	uuid := [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := store.SavePlayerData(uuid, d); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkPlayerDataLoad(b *testing.B) {
	store, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()
	uuid := [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	if err := store.SavePlayerData(uuid, anvilPerfPlayer()); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok, err := store.LoadPlayerData(uuid); err != nil || !ok {
			b.Fatalf("LoadPlayerData ok=%v err=%v", ok, err)
		}
	}
}

// ---------------------------------------------------------------------------
// Legacy reference implementations
//
// These are the encoders and decoders this file's optimizations replaced,
// copied verbatim (modulo names). The equivalence tests below compare every
// optimized path against them, byte for byte, so "same on-disk format" is a
// test rather than a claim.
// ---------------------------------------------------------------------------

func legacyBiomeNameByID(id uint16) string {
	for _, reg := range registry.Synced() {
		if reg.Name != "minecraft:worldgen/biome" {
			continue
		}
		if int(id) < len(reg.Entries) {
			return reg.Entries[id]
		}
		break
	}
	return "minecraft:plains"
}

func legacyPackIndices(ids []uint16, indexOf map[uint16]int, bits int) nbt.LongArray {
	if bits < 1 {
		return nil
	}
	perLong := 64 / bits
	numLongs := (len(ids) + perLong - 1) / perLong
	longs := make(nbt.LongArray, numLongs)
	for i, id := range ids {
		idx := int64(indexOf[id])
		longIdx := i / perLong
		bitOff := (i % perLong) * bits
		longs[longIdx] |= idx << uint(bitOff)
	}
	return longs
}

func legacyUnpackIndices(dst []uint16, ids []uint16, data nbt.LongArray, bits int) error {
	if bits < 1 {
		return errors.New("invalid zero-bit packed data")
	}
	perLong := 64 / bits
	mask := int64(1)<<uint(bits) - 1
	for i := range dst {
		longIdx := i / perLong
		bitOff := (i % perLong) * bits
		idx := int((data[longIdx] >> uint(bitOff)) & mask)
		if idx < 0 || idx >= len(ids) {
			return fmt.Errorf("palette index %d out of range %d", idx, len(ids))
		}
		dst[i] = ids[idx]
	}
	return nil
}

func legacySectionToNBT(c *Chunk, si int) *nbt.Compound {
	yIdx := int32(si + minYSection)
	sec := nbt.NewCompound().Set("Y", nbt.Byte(int8(yIdx)))

	var palette []uint16
	indexOf := map[uint16]int{}
	blockStates := nbt.NewCompound()
	if c.sections[si] != nil {
		s := c.sections[si]
		for _, id := range s {
			if _, ok := indexOf[id]; !ok {
				indexOf[id] = len(palette)
				palette = append(palette, id)
			}
		}
		palList := nbt.List{ElemID: nbt.TagCompound}
		for _, id := range palette {
			palList.Elems = append(palList.Elems, blockPaletteEntry(id))
		}
		blockStates.Set("palette", palList)
		if bits := blockStorageBits(len(palette)); bits > 0 {
			blockStates.Set("data", legacyPackIndices(s[:], indexOf, bits))
		}
	} else {
		blockStates.Set("palette", nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  []nbt.Tag{blockPaletteEntry(StateAir)},
		})
	}
	sec.Set("block_states", blockStates)

	biomes := nbt.NewCompound()
	biomePalette := []uint16{c.biome}
	biomeIndexOf := map[uint16]int{c.biome: 0}
	if c.biomes[si] != nil {
		biomePalette = biomePalette[:0]
		biomeIndexOf = map[uint16]int{}
		for _, id := range c.biomes[si] {
			if _, ok := biomeIndexOf[id]; !ok {
				biomeIndexOf[id] = len(biomePalette)
				biomePalette = append(biomePalette, id)
			}
		}
	}
	biomePalList := nbt.List{ElemID: nbt.TagString}
	for _, id := range biomePalette {
		biomePalList.Elems = append(biomePalList.Elems, nbt.String(legacyBiomeNameByID(id)))
	}
	biomes.Set("palette", biomePalList)
	if bits := biomeStorageBits(len(biomePalette)); c.biomes[si] != nil && bits > 0 {
		biomes.Set("data", legacyPackIndices(c.biomes[si][:], biomeIndexOf, bits))
	}
	sec.Set("biomes", biomes)
	if c.lightReady {
		if sky := c.skyLight[si]; sky != nil {
			sec.Set("SkyLight", nbt.ByteArray(append([]byte(nil), sky[:]...)))
		}
		if block := c.blockLight[si]; block != nil {
			sec.Set("BlockLight", nbt.ByteArray(append([]byte(nil), block[:]...)))
		}
	}
	return sec
}

func legacyBuildHeightmaps(c *Chunk) *nbt.Compound {
	surface, motion, motionNoLeaves := c.heightmaps()
	packToNBT := func(h [256]uint16) nbt.LongArray {
		packed := packHeightmap(h)
		longs := make(nbt.LongArray, len(packed))
		for i, v := range packed {
			longs[i] = int64(v)
		}
		return longs
	}
	return nbt.NewCompound().
		Set("WORLD_SURFACE", packToNBT(surface)).
		Set("MOTION_BLOCKING", packToNBT(motion)).
		Set("MOTION_BLOCKING_NO_LEAVES", packToNBT(motionNoLeaves))
}

// legacyChunkNBT is chunkToNBT as it was: the optimized root with its sections
// and heightmaps swapped for the legacy encoders' output.
func legacyChunkNBT(c *Chunk) *nbt.Compound {
	root := chunkToNBT(c)
	startSec, endSec := c.sectionBounds()
	sections := nbt.List{ElemID: nbt.TagCompound}
	for si := startSec; si < endSec; si++ {
		sections.Elems = append(sections.Elems, legacySectionToNBT(c, si))
	}
	root.Set("sections", sections)
	root.Set("Heightmaps", legacyBuildHeightmaps(c))
	return root
}

func legacyZlib(t testing.TB, src []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zlib.NewWriter(&buf)
	if _, err := w.Write(src); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func legacyGzip(t testing.TB, src []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(src); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// ---------------------------------------------------------------------------
// Chunk corpus
// ---------------------------------------------------------------------------

// denseChunk packs the largest palettes a section can hold: 4096 distinct block
// states in one section and 64 distinct biomes in another, plus a partially lit
// column so light handling is covered.
func denseChunk(tb testing.TB) *Chunk {
	tb.Helper()
	c := NewChunk(-3, 9, BiomePlains)
	const si = 6
	s := c.section(si)
	for i := range s {
		s[i] = uint16(i + 1)
	}
	for i := 0; i < biomeCellsPerSection; i++ {
		c.SetBiome((i&3)*4, MinY+9*16+((i>>4)&3)*4, ((i>>2)&3)*4, uint16(i))
	}
	return makeLitChunk(tb, c)
}

func anvilTestChunks(tb testing.TB) map[string]*Chunk {
	tb.Helper()
	flat, overworld := anvilPerfChunks(tb)
	return map[string]*Chunk{
		"flat":      flat,
		"overworld": overworld,
		"stress":    buildEncodeStressChunk(tb),
		"dense":     denseChunk(tb),
		"nether":    makeLitChunk(tb, NewNetherGenerator(12345)(0, 0)),
		"end":       makeLitChunk(tb, NewEndGenerator(12345)(0, 0)),
		"empty":     NewChunk(0, 0, BiomePlains),
	}
}

func sortedChunkNames(m map[string]*Chunk) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// ---------------------------------------------------------------------------
// Chunk NBT equivalence
// ---------------------------------------------------------------------------

func TestChunkNBTMatchesLegacyEncoding(t *testing.T) {
	chunks := anvilTestChunks(t)
	for _, name := range sortedChunkNames(chunks) {
		c := chunks[name]
		t.Run(name, func(t *testing.T) {
			startSec, endSec := c.sectionBounds()
			for si := startSec; si < endSec; si++ {
				want := nbt.MarshalNamed("", legacySectionToNBT(c, si))
				if got := nbt.MarshalNamed("", sectionToNBT(c, si)); !bytes.Equal(got, want) {
					t.Fatalf("section %d NBT differs from the legacy encoder", si)
				}
			}
			if got, want := nbt.MarshalNamed("", buildHeightmaps(c)), nbt.MarshalNamed("", legacyBuildHeightmaps(c)); !bytes.Equal(got, want) {
				t.Fatal("heightmaps NBT differs from the legacy encoder")
			}
			// The aliased encoder used by the save path must marshal identically.
			if got, want := nbt.MarshalNamed("", chunkToNBTAliased(c)), nbt.MarshalNamed("", chunkToNBT(c)); !bytes.Equal(got, want) {
				t.Fatal("chunkToNBTAliased differs from chunkToNBT")
			}
		})
	}
}

// TestChunkToNBTOwnsLightArrays checks the non-aliased encoder really copies:
// mutating the chunk afterwards must not leak into an already-built tree.
func TestChunkToNBTOwnsLightArrays(t *testing.T) {
	c := makeLitChunk(t, GenerateFlat(0, 0))
	si := -1
	for i := range c.skyLight {
		if c.skyLight[i] != nil {
			si = i
			break
		}
	}
	if si < 0 {
		t.Fatal("test chunk has no sky light")
	}
	root := chunkToNBT(c)
	before := nbt.MarshalNamed("", root)
	c.skyLight[si][0] ^= 0xFF
	if after := nbt.MarshalNamed("", root); !bytes.Equal(before, after) {
		t.Fatal("chunkToNBT aliased the chunk's light array")
	}
	c.skyLight[si][0] ^= 0xFF
}

// TestChunkToNBTIsDeterministicAcrossPooledEncoders re-encodes chunks with very
// different palettes back to back, so a stale entry in a pooled palette table
// would change the second result.
func TestChunkToNBTIsDeterministicAcrossPooledEncoders(t *testing.T) {
	chunks := anvilTestChunks(t)
	names := sortedChunkNames(chunks)
	first := map[string][]byte{}
	for round := 0; round < 3; round++ {
		for _, name := range names {
			raw := nbt.MarshalNamed("", chunkToNBT(chunks[name]))
			if round == 0 {
				first[name] = raw
			} else if !bytes.Equal(raw, first[name]) {
				t.Fatalf("round %d: chunk %q encoded differently", round, name)
			}
		}
	}
}

func TestHeightmapLongsMatchPackHeightmap(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for iter := 0; iter < 200; iter++ {
		var h [256]uint16
		for i := range h {
			h[i] = uint16(rng.IntN(0x200))
		}
		want := packHeightmap(h)
		got := packHeightmapLongs(&h)
		if len(got) != len(want) {
			t.Fatalf("len = %d, want %d", len(got), len(want))
		}
		for i := range want {
			if uint64(got[i]) != want[i] {
				t.Fatalf("long %d = %#x, want %#x", i, got[i], want[i])
			}
		}
	}
}

func TestPackMappedMatchesLegacyPackIndices(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for bits := 1; bits <= 13; bits++ {
		for _, n := range []int{biomeCellsPerSection, sectionVol} {
			palette := 1 << bits
			if palette > n {
				palette = n
			}
			ids := make([]uint16, n)
			mapped := make([]uint16, n)
			indexOf := make(map[uint16]int, palette)
			for i := 0; i < palette; i++ {
				indexOf[uint16(i*3+1)] = i
			}
			for i := range ids {
				idx := rng.IntN(palette)
				mapped[i] = uint16(idx)
				ids[i] = uint16(idx*3 + 1)
			}
			want := legacyPackIndices(ids, indexOf, bits)
			got := packMapped(mapped, bits)
			if !slices.Equal(got, want) {
				t.Fatalf("bits=%d n=%d: packed data differs", bits, n)
			}
		}
	}
	if packMapped([]uint16{0, 0}, 0) != nil {
		t.Fatal("zero-width packing must produce no data array")
	}
}

func TestUnpackIndicesMatchesLegacy(t *testing.T) {
	rng := rand.New(rand.NewPCG(5, 6))
	for bits := 1; bits <= 13; bits++ {
		for _, n := range []int{biomeCellsPerSection, sectionVol} {
			for _, paletteLen := range []int{1, 2, 1 << min(bits, 12), (1 << min(bits, 12)) - 1} {
				if paletteLen < 1 {
					continue
				}
				ids := make([]uint16, paletteLen)
				for i := range ids {
					ids[i] = uint16(rng.IntN(65536))
				}
				perLong := 64 / bits
				data := make(nbt.LongArray, (n+perLong-1)/perLong)
				for i := range data {
					data[i] = int64(rng.Uint64())
				}
				if rng.IntN(2) == 0 {
					// Half the time keep every index in range so the success path
					// is compared, not just the error path.
					for i := 0; i < n; i++ {
						idx := int64(rng.IntN(paletteLen))
						li, off := i/perLong, uint((i%perLong)*bits)
						mask := (int64(1)<<uint(bits) - 1) << off
						data[li] = data[li]&^mask | idx<<off
					}
				}
				want := make([]uint16, n)
				got := make([]uint16, n)
				wantErr := legacyUnpackIndices(want, ids, data, bits)
				gotErr := unpackIndices(got, ids, data, bits)
				if (wantErr == nil) != (gotErr == nil) {
					t.Fatalf("bits=%d n=%d palette=%d: err = %v, legacy err = %v", bits, n, paletteLen, gotErr, wantErr)
				}
				if wantErr == nil && !slices.Equal(got, want) {
					t.Fatalf("bits=%d n=%d palette=%d: decoded indices differ", bits, n, paletteLen)
				}
				if wantErr != nil && gotErr.Error() != wantErr.Error() {
					t.Fatalf("bits=%d: error %q, legacy %q", bits, gotErr, wantErr)
				}
			}
		}
	}
	if err := unpackIndices(make([]uint16, 4), []uint16{1}, nbt.LongArray{0}, 0); err == nil {
		t.Fatal("zero-width unpack succeeded")
	}
	// Short data must be an error, never a panic or a silently partial fill.
	if err := unpackIndices(make([]uint16, 64), []uint16{1, 2}, nbt.LongArray{0}, 4); err == nil {
		t.Fatal("unpack of short data succeeded")
	}
}

func TestBiomeNameByIDMatchesRegistryScan(t *testing.T) {
	for id := 0; id < totalBiomes+8; id++ {
		if got, want := biomeNameByID(uint16(id)), legacyBiomeNameByID(uint16(id)); got != want {
			t.Fatalf("biomeNameByID(%d) = %q, want %q", id, got, want)
		}
	}
	if got, want := biomeNameByID(65535), legacyBiomeNameByID(65535); got != want {
		t.Fatalf("biomeNameByID(65535) = %q, want %q", got, want)
	}
}

// TestPaletteStateIDMatchesNameToStateID pins the in-place property reader to
// nameToStateID(name, readProps(entry)) for every block state, plus the shapes
// a hand-edited or foreign world can contain.
func TestPaletteStateIDMatchesNameToStateID(t *testing.T) {
	stateByIDOnce.Do(buildStateTable)
	check := func(name string, entry *nbt.Compound) {
		t.Helper()
		gotID, gotOK := paletteStateID(name, entry)
		wantID, wantOK := nameToStateID(name, readProps(entry))
		if gotID != wantID || gotOK != wantOK {
			t.Fatalf("paletteStateID(%q, %v) = (%d, %v), want (%d, %v)", name, nbt.MarshalNamed("", entry), gotID, gotOK, wantID, wantOK)
		}
	}
	rng := rand.New(rand.NewPCG(7, 8))
	for id := 0; id < totalBlockStates; id++ {
		st, ok := stateByID(uint16(id))
		if !ok {
			continue
		}
		entry := blockPaletteEntry(uint16(id))
		check(st.Name, entry)

		// Perturbations: drop one property, bogus value, bogus key, non-string value.
		if len(st.Properties) == 0 || id%7 != 0 {
			continue
		}
		keys := entry.Keys()
		_ = keys
		props, _ := entry.Get("Properties")
		pc := props.(*nbt.Compound)
		pkeys := pc.Keys()
		victim := pkeys[rng.IntN(len(pkeys))]

		dropped := nbt.NewCompound().Set("Name", nbt.String(st.Name))
		bogus := nbt.NewCompound().Set("Name", nbt.String(st.Name))
		typed := nbt.NewCompound().Set("Name", nbt.String(st.Name))
		dp, bp, tp := nbt.NewCompound(), nbt.NewCompound(), nbt.NewCompound()
		for _, k := range pkeys {
			v, _ := pc.Get(k)
			if k != victim {
				dp.Set(k, v)
				bp.Set(k, v)
				tp.Set(k, v)
				continue
			}
			bp.Set(k, nbt.String("definitely-not-a-value"))
			tp.Set(k, nbt.Int(3))
		}
		bp.Set("not_a_property", nbt.String("x"))
		check(st.Name, dropped.Set("Properties", dp))
		check(st.Name, bogus.Set("Properties", bp))
		check(st.Name, typed.Set("Properties", tp))
	}
	check("minecraft:oak_stairs", nbt.NewCompound().Set("Name", nbt.String("minecraft:oak_stairs")).Set("Properties", nbt.String("nope")))
	check("minecraft:oak_stairs", nbt.NewCompound().Set("Name", nbt.String("minecraft:oak_stairs")).Set("Properties", nbt.NewCompound()))
	check("minecraft:oak_stairs", nbt.NewCompound().Set("Name", nbt.String("minecraft:oak_stairs")).Set("Properties", nbt.NewCompound().Set("facing", nbt.Int(1))))
	check("minecraft:stone", nbt.NewCompound().Set("Name", nbt.String("minecraft:stone")).Set("Properties", nbt.NewCompound().Set("facing", nbt.String("north"))))
	check("minecraft:not_a_block", nbt.NewCompound().Set("Name", nbt.String("minecraft:not_a_block")).Set("Properties", nbt.NewCompound().Set("a", nbt.String("b"))))
	check("minecraft:redstone_wire", nbt.NewCompound().Set("Name", nbt.String("minecraft:redstone_wire")).Set("Properties", nbt.NewCompound().Set("power", nbt.String("15")).Set("north", nbt.String("up"))))
}

// ---------------------------------------------------------------------------
// Store / region round trips and on-disk bytes
// ---------------------------------------------------------------------------

func assertChunksEqual(t *testing.T, got, want *Chunk) {
	t.Helper()
	if got.X != want.X || got.Z != want.Z {
		t.Fatalf("coords (%d,%d), want (%d,%d)", got.X, got.Z, want.X, want.Z)
	}
	if got.lightReady != want.lightReady {
		t.Fatalf("lightReady = %v, want %v", got.lightReady, want.lightReady)
	}
	var air [sectionVol]uint16
	cellsOf := func(c *Chunk, si int) [biomeCellsPerSection]uint16 {
		if c.biomes[si] != nil {
			return *c.biomes[si]
		}
		var uniform [biomeCellsPerSection]uint16
		for i := range uniform {
			uniform[i] = c.biome
		}
		return uniform
	}
	// Only the sections inside the chunk's own bounds are stored; a nether or
	// end chunk covers fewer than the Overworld's SectionCount.
	startSec, endSec := want.sectionBounds()
	for si := startSec; si < endSec; si++ {
		w := want.sections[si]
		if w == nil {
			w = &air // a stored air section decodes as an all-air section
		}
		g := got.sections[si]
		if g == nil {
			g = &air
		}
		if *g != *w {
			t.Fatalf("section %d blocks differ after round trip", si)
		}
		if g, w := cellsOf(got, si), cellsOf(want, si); g != w {
			t.Fatalf("section %d biome cells differ after round trip", si)
		}
		if want.lightReady {
			if (got.skyLight[si] == nil) != (want.skyLight[si] == nil) || (got.skyLight[si] != nil && *got.skyLight[si] != *want.skyLight[si]) {
				t.Fatalf("section %d sky light differs", si)
			}
			if (got.blockLight[si] == nil) != (want.blockLight[si] == nil) || (got.blockLight[si] != nil && *got.blockLight[si] != *want.blockLight[si]) {
				t.Fatalf("section %d block light differs", si)
			}
		}
	}
}

func TestStoreRoundTripCorpus(t *testing.T) {
	chunks := anvilTestChunks(t)
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, name := range sortedChunkNames(chunks) {
		c := chunks[name]
		t.Run(name, func(t *testing.T) {
			if err := store.SaveChunk(c); err != nil {
				t.Fatalf("SaveChunk: %v", err)
			}
			got, err := store.LoadChunk(c.X, c.Z)
			if err != nil {
				t.Fatalf("LoadChunk: %v", err)
			}
			assertChunksEqual(t, got, c)
		})
	}
}

// TestStoreWritesLegacyRegionBytes saves chunks through Store.SaveChunk and
// compares the sectors on disk with a record built independently from the
// legacy encoders and a freshly allocated zlib writer: same NBT, same zlib
// stream, same length prefix, same zero padding.
func TestStoreWritesLegacyRegionBytes(t *testing.T) {
	chunks := anvilTestChunks(t)
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, name := range sortedChunkNames(chunks) {
		c := chunks[name]
		t.Run(name, func(t *testing.T) {
			if err := store.SaveChunk(c); err != nil {
				t.Fatal(err)
			}
			rx, rz, lx, lz := regionIndex(c.X, c.Z)
			rf := store.regions[[2]int{rx, rz}]
			loc := rf.Location(lx, lz)
			file, err := os.ReadFile(filepath.Join(dir, "region", fmt.Sprintf("r.%d.%d.mca", rx, rz)))
			if err != nil {
				t.Fatal(err)
			}
			start, count := int(loc>>8)*sectorSize, int(loc&0xFF)*sectorSize
			got := file[start : start+count]

			snap, _ := c.snapshot()
			compressed := legacyZlib(t, nbt.MarshalNamed("", legacyChunkNBT(snap)))
			want := make([]byte, count)
			binary.BigEndian.PutUint32(want, uint32(1+len(compressed)))
			want[4] = compressionZlib
			copy(want[5:], compressed)
			if !bytes.Equal(got, want) {
				t.Fatalf("on-disk record differs from the legacy encoding (got %d bytes, want %d)", len(got), len(want))
			}
		})
	}
}

// TestRegionFileCorruptRecordDoesNotPoisonReads corrupts one stored record and
// checks that its error is reported while neighbouring chunks keep reading
// back exactly, repeatedly, so a reader or buffer left in a bad state by the
// failure would show up on the next read.
func TestRegionFileCorruptRecordDoesNotPoisonReads(t *testing.T) {
	dir := t.TempDir()
	rf, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rf.Close()
	good := incompressiblePayload(11, 6000)
	bad := incompressiblePayload(12, 6000)
	if err := rf.WriteChunk(0, 0, good); err != nil {
		t.Fatal(err)
	}
	if err := rf.WriteChunk(1, 0, bad); err != nil {
		t.Fatal(err)
	}
	loc := rf.Location(1, 0)
	// Flip bytes in the middle of the zlib stream (past length + type + header).
	corruptAt := int64(loc>>8)*sectorSize + 4 + 1 + 2 + 200
	rawFile, err := os.OpenFile(rf.Path(), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawFile.WriteAt([]byte{0xDE, 0xAD, 0xBE, 0xEF}, corruptAt); err != nil {
		rawFile.Close()
		t.Fatal(err)
	}
	if err := rawFile.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if _, err := rf.ReadChunk(1, 0); err == nil {
			t.Fatal("ReadChunk accepted a corrupt zlib record")
		}
		got, err := rf.ReadChunk(0, 0)
		if err != nil || !bytes.Equal(got, good) {
			t.Fatalf("good chunk after corrupt read: err=%v equal=%v", err, bytes.Equal(got, good))
		}
	}
}

func TestRegionFileConcurrentReadWrite(t *testing.T) {
	rf, err := OpenRegion(t.TempDir(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rf.Close()
	const workers, rounds = 6, 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := 0; r < rounds; r++ {
				payload := incompressiblePayload(uint64(w*1000+r+1), 300+(w*r*397)%9000)
				if err := rf.WriteChunk(w, 0, payload); err != nil {
					errs <- err
					return
				}
				got, err := rf.ReadChunk(w, 0)
				if err != nil {
					errs <- err
					return
				}
				if !bytes.Equal(got, payload) {
					errs <- fmt.Errorf("worker %d round %d: payload mismatch", w, r)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestRegionFileSpillsOversizedChunkToMCC(t *testing.T) {
	dir := t.TempDir()
	rf, err := OpenRegion(dir, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rf.Close()
	// ~1.2 MiB of incompressible data needs more than 255 sectors and spills
	// atomically into external c.0.0.mcc per the vanilla Anvil specification.
	big := incompressiblePayload(99, 1200*1024)
	if err := rf.WriteChunk(0, 0, big); err != nil {
		t.Fatalf("WriteChunk oversized (>255 sectors): %v", err)
	}
	mccPath := ExternalChunkPath(dir, 0, 0)
	if _, err := os.Stat(mccPath); err != nil {
		t.Fatalf("expected external chunk file %s: %v", mccPath, err)
	}
	got, err := rf.ReadChunk(0, 0)
	if err != nil {
		t.Fatalf("ReadChunk oversized: %v", err)
	}
	if !bytes.Equal(got, big) {
		t.Fatalf("ReadChunk oversized payload mismatch: got %d bytes, want %d", len(got), len(big))
	}
	// Overwriting back to a small inline chunk must clean up the stale .mcc file.
	if err := rf.WriteChunk(0, 0, []byte("ok")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mccPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale external chunk %s remained after inline overwrite: %v", mccPath, err)
	}
	gotSmall, err := rf.ReadChunk(0, 0)
	if err != nil || !bytes.Equal(gotSmall, []byte("ok")) {
		t.Fatalf("ReadChunk after shrink = %q, err=%v", gotSmall, err)
	}
}

// ---------------------------------------------------------------------------
// zlib pooling
// ---------------------------------------------------------------------------

func zlibTestPayloads(t testing.TB) map[string][]byte {
	t.Helper()
	flat, overworld := anvilPerfChunks(t)
	return map[string][]byte{
		"empty":          {},
		"tiny":           []byte("x"),
		"text":           bytes.Repeat([]byte("hello regionio "), 100),
		"incompressible": incompressiblePayload(21, 70000),
		"flatChunk":      anvilPerfNBT(flat),
		"overworldChunk": anvilPerfNBT(overworld),
	}
}

func TestZlibPoolOutputIsByteIdenticalToFreshCodec(t *testing.T) {
	for name, src := range zlibTestPayloads(t) {
		// Several rounds so pooled (reset) writers are exercised, not just fresh ones.
		for round := 0; round < 4; round++ {
			got, err := zlibDeflate(src)
			if err != nil {
				t.Fatalf("%s: zlibDeflate: %v", name, err)
			}
			if want := legacyZlib(t, src); !bytes.Equal(got, want) {
				t.Fatalf("%s round %d: pooled zlib stream differs from a fresh writer's", name, round)
			}
			back, err := zlibInflate(got)
			if err != nil {
				t.Fatalf("%s: zlibInflate: %v", name, err)
			}
			if !bytes.Equal(back, src) {
				t.Fatalf("%s round %d: round trip mismatch", name, round)
			}
		}
	}
}

// TestZlibResultsAreCallerOwned proves the pooled scratch never leaks out:
// holding one result while the codecs run again must not change it.
func TestZlibResultsAreCallerOwned(t *testing.T) {
	a := incompressiblePayload(31, 5000)
	b := incompressiblePayload(32, 5000)
	packedA, err := zlibDeflate(a)
	if err != nil {
		t.Fatal(err)
	}
	snapshotA := bytes.Clone(packedA)
	inflatedA, err := zlibInflate(packedA)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		packedB, err := zlibDeflate(b)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := zlibInflate(packedB); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(packedA, snapshotA) {
		t.Fatal("a held zlibDeflate result was overwritten by later calls")
	}
	if !bytes.Equal(inflatedA, a) {
		t.Fatal("a held zlibInflate result was overwritten by later calls")
	}
}

func corruptZlibStreams(t testing.TB) map[string][]byte {
	t.Helper()
	valid := legacyZlib(t, incompressiblePayload(41, 20000))
	flipped := bytes.Clone(valid)
	flipped[len(flipped)/2] ^= 0xFF
	badSum := bytes.Clone(valid)
	badSum[len(badSum)-1] ^= 0xFF
	badHeader := bytes.Clone(valid)
	badHeader[0], badHeader[1] = 0x00, 0x00
	return map[string][]byte{
		"empty":      {},
		"garbage":    []byte("this is definitely not a zlib stream"),
		"badHeader":  badHeader,
		"truncated":  valid[:len(valid)/2],
		"headerOnly": valid[:2],
		"flipped":    flipped,
		"badSum":     badSum,
	}
}

func TestZlibInflateErrorsDoNotPoisonPool(t *testing.T) {
	good := incompressiblePayload(42, 9000)
	goodPacked := legacyZlib(t, good)
	for name, corrupt := range corruptZlibStreams(t) {
		for round := 0; round < 6; round++ {
			if out, err := zlibInflate(corrupt); err == nil {
				t.Fatalf("%s: zlibInflate accepted a corrupt stream (%d bytes out)", name, len(out))
			}
			got, err := zlibInflate(goodPacked)
			if err != nil || !bytes.Equal(got, good) {
				t.Fatalf("%s round %d: valid stream after a corrupt one: err=%v equal=%v", name, round, err, bytes.Equal(got, good))
			}
		}
	}
}

func TestZlibLargePayloadsAreNotPinnedByPool(t *testing.T) {
	big := incompressiblePayload(51, 3*maxPooledCodecBufCap)
	packed, err := zlibDeflate(big)
	if err != nil {
		t.Fatal(err)
	}
	back, err := zlibInflate(packed)
	if err != nil || !bytes.Equal(back, big) {
		t.Fatalf("large round trip: err=%v", err)
	}
	// sync.Pool gives no way to enumerate, so drain what Get returns and check
	// that nothing retained exceeds the cap.
	var held []*bytes.Buffer
	for i := 0; i < 16; i++ {
		buf := acquireCodecBuf()
		if buf.Cap() > maxPooledCodecBufCap {
			t.Fatalf("pooled buffer capacity %d exceeds cap %d", buf.Cap(), maxPooledCodecBufCap)
		}
		held = append(held, buf)
	}
	for _, buf := range held {
		releaseCodecBuf(buf)
	}
	huge := bytes.NewBuffer(make([]byte, 0, 4*maxPooledCodecBufCap))
	releaseCodecBuf(huge)
	for i := 0; i < 16; i++ {
		if buf := acquireCodecBuf(); buf == huge {
			t.Fatal("an oversized buffer was returned to the pool")
		}
	}
}

func TestZlibConcurrentStress(t *testing.T) {
	payloads := zlibTestPayloads(t)
	names := make([]string, 0, len(payloads))
	packed := map[string][]byte{}
	for name, src := range payloads {
		names = append(names, name)
		packed[name] = legacyZlib(t, src)
	}
	slices.Sort(names)
	corrupt := corruptZlibStreams(t)
	corruptNames := make([]string, 0, len(corrupt))
	for name := range corrupt {
		corruptNames = append(corruptNames, name)
	}
	slices.Sort(corruptNames)

	const workers, iterations = 8, 60
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				name := names[(w+i)%len(names)]
				got, err := zlibDeflate(payloads[name])
				if err != nil {
					errs <- err
					return
				}
				if !bytes.Equal(got, packed[name]) {
					errs <- fmt.Errorf("%s: concurrent deflate differs from reference", name)
					return
				}
				back, err := zlibInflate(packed[name])
				if err != nil || !bytes.Equal(back, payloads[name]) {
					errs <- fmt.Errorf("%s: concurrent inflate mismatch (err=%v)", name, err)
					return
				}
				if i%3 == 0 {
					cn := corruptNames[(w+i)%len(corruptNames)]
					if _, err := zlibInflate(corrupt[cn]); err == nil {
						errs <- fmt.Errorf("corrupt stream %q was accepted", cn)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// ---------------------------------------------------------------------------
// gzip / playerdata pooling
// ---------------------------------------------------------------------------

func TestPlayerDataGzipIsByteIdenticalToFreshCodec(t *testing.T) {
	d := anvilPerfPlayer()
	want := legacyGzip(t, nbt.MarshalNamed("", PlayerDataToCompound(d)))
	for round := 0; round < 4; round++ {
		got, err := MarshalPlayerDataNBT(d)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("round %d: pooled gzip stream differs from a fresh writer's", round)
		}
	}
}

func TestPlayerDataRoundTripAndOwnership(t *testing.T) {
	d := anvilPerfPlayer()
	first, err := MarshalPlayerDataNBT(d)
	if err != nil {
		t.Fatal(err)
	}
	held := bytes.Clone(first)
	got, err := UnmarshalPlayerDataNBT(first)
	if err != nil {
		t.Fatal(err)
	}
	if got.Pos != d.Pos || got.Health != d.Health || got.Inventory[0].Count != d.Inventory[0].Count ||
		got.Inventory[0].ResolvedID() != d.Inventory[0].ResolvedID() || got.EnderItems[0].Count != d.EnderItems[0].Count {
		t.Fatalf("playerdata round trip mismatch: %+v", got)
	}
	// Later marshal/unmarshal calls must not touch a result already returned.
	other := DefaultPlayerData(1, 2, 3)
	for i := 0; i < 8; i++ {
		raw, err := MarshalPlayerDataNBT(other)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := UnmarshalPlayerDataNBT(raw); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(first, held) {
		t.Fatal("a held MarshalPlayerDataNBT result was overwritten by later calls")
	}
	if got.Pos != d.Pos || got.Inventory[1].ResolvedID() != d.Inventory[1].ResolvedID() {
		t.Fatal("decoded playerdata changed after later calls (it aliased pooled scratch)")
	}
}

func TestPlayerDataGunzipErrorsDoNotPoisonPool(t *testing.T) {
	good, err := MarshalPlayerDataNBT(anvilPerfPlayer())
	if err != nil {
		t.Fatal(err)
	}
	flipped := bytes.Clone(good)
	flipped[len(flipped)/2] ^= 0xFF
	badCRC := bytes.Clone(good)
	badCRC[len(badCRC)-5] ^= 0xFF
	corrupt := map[string][]byte{
		"magicOnly":  {0x1f, 0x8b},
		"badHeader":  {0x1f, 0x8b, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF},
		"truncated":  good[:len(good)/2],
		"flipped":    flipped,
		"badCRC":     badCRC,
		"notNBTGzip": legacyGzip(t, []byte("gzip but not NBT")),
	}
	names := make([]string, 0, len(corrupt))
	for name := range corrupt {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		for round := 0; round < 5; round++ {
			if _, err := UnmarshalPlayerDataNBT(corrupt[name]); err == nil {
				t.Fatalf("%s: UnmarshalPlayerDataNBT accepted corrupt input", name)
			}
			if _, err := UnmarshalPlayerDataNBT(good); err != nil {
				t.Fatalf("%s round %d: valid playerdata after a corrupt one: %v", name, round, err)
			}
		}
	}
	if _, err := UnmarshalPlayerDataNBT(nil); err == nil {
		t.Fatal("empty playerdata accepted")
	}
}

func TestPlayerDataConcurrentStress(t *testing.T) {
	d := anvilPerfPlayer()
	good, err := MarshalPlayerDataNBT(d)
	if err != nil {
		t.Fatal(err)
	}
	truncated := good[:len(good)/2]
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 80; i++ {
				raw, err := MarshalPlayerDataNBT(d)
				if err != nil || !bytes.Equal(raw, good) {
					errs <- fmt.Errorf("marshal mismatch (err=%v)", err)
					return
				}
				got, err := UnmarshalPlayerDataNBT(raw)
				if err != nil || got.Pos != d.Pos || got.Inventory[3].Count != d.Inventory[3].Count {
					errs <- fmt.Errorf("unmarshal mismatch (err=%v)", err)
					return
				}
				if i%4 == 0 {
					if _, err := UnmarshalPlayerDataNBT(truncated); err == nil {
						errs <- errors.New("truncated gzip accepted")
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestStorePlayerDataSaveLoadIsStable(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	uuid := [16]byte{9, 8, 7, 6, 5, 4, 3, 2, 1}
	d := anvilPerfPlayer()
	for i := 0; i < 3; i++ {
		if err := store.SavePlayerData(uuid, d); err != nil {
			t.Fatal(err)
		}
		onDisk, err := os.ReadFile(store.PlayerDataPath(uuid))
		if err != nil {
			t.Fatal(err)
		}
		if want := legacyGzip(t, nbt.MarshalNamed("", PlayerDataToCompound(d))); !bytes.Equal(onDisk, want) {
			t.Fatalf("save %d: playerdata file differs from the legacy gzip encoding", i)
		}
		got, ok, err := store.LoadPlayerData(uuid)
		if err != nil || !ok || got.Pos != d.Pos {
			t.Fatalf("load %d: ok=%v err=%v", i, ok, err)
		}
	}
}
