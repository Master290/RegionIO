package world

import (
	"sync"
	"testing"
)

func makePerfOverworldCache(b testing.TB, fillTerrain bool) *Cache {
	b.Helper()
	cache := NewCache(-1, func(cx, cz int32) *Chunk {
		ch := NewChunk(cx, cz, BiomePlains)
		if fillTerrain {
			for y := MinY; y <= 64; y++ {
				state := StateStone
				if y == 64 {
					state = StateGrass
				} else if y >= 61 {
					state = StateDirt
				}
				for z := 0; z < 16; z++ {
					for x := 0; x < 16; x++ {
						ch.setBlockRaw(x, y, z, state)
					}
				}
			}
			// Add a small underground cave pocket.
			for y := 20; y <= 24; y++ {
				for z := 4; z <= 11; z++ {
					for x := 4; x <= 11; x++ {
						ch.setBlockRaw(x, y, z, StateAir)
					}
				}
			}
		}
		return ch
	})
	for cz := int32(-1); cz <= 1; cz++ {
		for cx := int32(-1); cx <= 1; cx++ {
			ch := cache.chunkAt(cx, cz)
			if err := cache.ensureLight(ch); err != nil {
				b.Fatalf("ensureLight(%d,%d): %v", cx, cz, err)
			}
		}
	}
	return cache
}

func makePerfNetherCache(b testing.TB) *Cache {
	b.Helper()
	netherrack, ok := nameToStateID("minecraft:netherrack", nil)
	if !ok {
		b.Fatal("missing minecraft:netherrack")
	}
	cache := NewCache(-1, func(cx, cz int32) *Chunk {
		ch := NewChunk(cx, cz, BiomeNetherWastes)
		ch.customBounds = true
		ch.dimMinY = 0
		ch.dimHeight = 256
		ch.noSkylight = true
		for y := 0; y < 32; y++ {
			for z := 0; z < 16; z++ {
				for x := 0; x < 16; x++ {
					ch.setBlockRaw(x, y, z, netherrack)
				}
			}
		}
		for y := 120; y < 128; y++ {
			for z := 0; z < 16; z++ {
				for x := 0; x < 16; x++ {
					ch.setBlockRaw(x, y, z, netherrack)
				}
			}
		}
		return ch
	})
	cache.SetDimensionType(NetherDimensionType)
	for cz := int32(-1); cz <= 1; cz++ {
		for cx := int32(-1); cx <= 1; cx++ {
			ch := cache.chunkAt(cx, cz)
			if err := cache.ensureLight(ch); err != nil {
				b.Fatalf("nether ensureLight(%d,%d): %v", cx, cz, err)
			}
		}
	}
	return cache
}

// assertCenterChunkLightExactReference solves a fresh 3x3 reference volume from
// scratch using unoptimized full calculation + relaxation semantics and asserts
// every single sky and block light nibble matches chunk (0, 0) byte-for-byte.
func assertCenterChunkLightExactReference(t *testing.T, cache *Cache, label string) {
	t.Helper()
	inputs := make(map[[2]int32]*Chunk, 9)
	for dz := int32(-1); dz <= 1; dz++ {
		for dx := int32(-1); dx <= 1; dx++ {
			ch := cache.chunkAt(dx, dz)
			snap, _ := ch.snapshot()
			inputs[[2]int32{dx, dz}] = snap
		}
	}
	// Reference: brute-force solve using exact skySources (matching relaxBlockChange)
	// and full BFS from scratch over the 3x3 neighborhood.
	refVol := newLightVolume(-1, -1, 3, 3, inputs)
	clear(refVol.sky)
	clear(refVol.block)
	refVol.skyDirtyStart, refVol.skyDirtyEnd = 0, 0
	refVol.blockDirtyStart, refVol.blockDirtyEnd = 0, 0
	if !refVol.noSky {
		refVol.ensureRelaxScratch()
		refVol.resetSkyStopCache()
		var q []int
		strideY := refVol.depth * refVol.width
		for z := 0; z < refVol.depth; z++ {
			for x := 0; x < refVol.width; x++ {
				stopY := refVol.colSkyStopY(x, z)
				for y := refVol.maxY - 1; y >= stopY; y-- {
					idx := (y-MinY)*strideY + z*refVol.width + x
					refVol.sky[idx] = 15
					q = append(q, idx)
				}
			}
		}
		refVol.markSkyDirty((refVol.minY-MinY)*strideY, (refVol.maxY-MinY)*strideY)
		refVol.propagateIncreases(refVol.sky, q)
	}
	refVol.calculateBlock()

	center := inputs[[2]int32{0, 0}]
	refChunk := &Chunk{
		X:            center.X,
		Z:            center.Z,
		customBounds: center.customBounds,
		dimMinY:      center.dimMinY,
		dimHeight:    center.dimHeight,
		noSkylight:   center.noSkylight,
	}
	refChunk.installLight(refVol)

	if !center.lightReady {
		t.Fatalf("%s: center chunk lightReady=false", label)
	}
	if !lightLayersEqual(center.skyLight, refChunk.skyLight) {
		for y := center.minY(); y < center.maxY(); y++ {
			for z := 0; z < 16; z++ {
				for x := 0; x < 16; x++ {
					got := center.getLight(false, x, y, z)
					want := refChunk.getLight(false, x, y, z)
					if got != want {
						t.Fatalf("%s: skyLight mismatch at (%d,%d,%d): got %d, want %d", label, x, y, z, got, want)
					}
				}
			}
		}
		t.Fatalf("%s: skyLight section nil/non-nil shape mismatch", label)
	}
	if !lightLayersEqual(center.blockLight, refChunk.blockLight) {
		for y := center.minY(); y < center.maxY(); y++ {
			for z := 0; z < 16; z++ {
				for x := 0; x < 16; x++ {
					got := center.getLight(true, x, y, z)
					want := refChunk.getLight(true, x, y, z)
					if got != want {
						t.Fatalf("%s: blockLight mismatch at (%d,%d,%d): got %d, want %d", label, x, y, z, got, want)
					}
				}
			}
		}
		t.Fatalf("%s: blockLight section nil/non-nil shape mismatch", label)
	}
}

func mustLightTestStateID(t *testing.T, name string, props map[string]string) uint16 {
	t.Helper()
	id, ok := nameToStateID(name, props)
	if !ok {
		t.Fatalf("missing block state %s %v", name, props)
	}
	return id
}

func TestLightOptimizationExactParity_Overworld(t *testing.T) {
	cache := makePerfOverworldCache(t, true)
	assertCenterChunkLightExactReference(t, cache, "initial")

	cobble := mustLightTestStateID(t, "minecraft:cobblestone", nil)
	glowstone := mustLightTestStateID(t, "minecraft:glowstone", nil)
	torch := mustLightTestStateID(t, "minecraft:torch", nil)
	glass := mustLightTestStateID(t, "minecraft:glass", nil)
	tintedGlass := mustLightTestStateID(t, "minecraft:tinted_glass", nil)
	leaves := mustLightTestStateID(t, "minecraft:oak_leaves", map[string]string{"distance": "1", "persistent": "true", "waterlogged": "false"})
	topSlab := mustLightTestStateID(t, "minecraft:oak_slab", map[string]string{"type": "top", "waterlogged": "false"})
	bottomSlab := mustLightTestStateID(t, "minecraft:oak_slab", map[string]string{"type": "bottom", "waterlogged": "false"})
	wheat0 := mustLightTestStateID(t, "minecraft:wheat", map[string]string{"age": "0"})
	wheat7 := mustLightTestStateID(t, "minecraft:wheat", map[string]string{"age": "7"})
	wire0 := mustLightTestStateID(t, "minecraft:redstone_wire", map[string]string{"east": "none", "north": "none", "power": "0", "south": "none", "west": "none"})
	wire15 := mustLightTestStateID(t, "minecraft:redstone_wire", map[string]string{"east": "none", "north": "none", "power": "15", "south": "none", "west": "none"})

	// 1. Invariant edits at interior, border, and corner positions must report 0 changed chunks.
	invariantEdits := []struct {
		label   string
		x, y, z int
		state   uint16
	}{
		{"interior stone->cobble", 8, 60, 8, cobble},
		{"border x=15 stone->cobble", 15, 60, 8, cobble},
		{"border x=0 stone->cobble", 0, 60, 8, cobble},
		{"corner (0,0) stone->cobble", 0, 60, 0, cobble},
		{"corner (15,15) stone->cobble", 15, 60, 15, cobble},
		{"wheat age 0 in open air", 5, 65, 5, wheat0},
		{"wheat age 0->7 invariant", 5, 65, 5, wheat7},
		{"redstone wire 0->15", 6, 65, 5, wire0},
		{"redstone wire power 15", 6, 65, 5, wire15},
		{"glass in open air", 7, 65, 5, glass},
		{"glass in dark cave", 7, 22, 7, glass},
	}
	for _, tc := range invariantEdits {
		ok, changed := cache.SetBlockWithLight(tc.x, tc.y, tc.z, tc.state)
		if !ok {
			t.Fatalf("%s: SetBlockWithLight failed", tc.label)
		}
		if len(changed) != 0 {
			t.Fatalf("%s: expected 0 light-changed chunks, got %v", tc.label, changed)
		}
		assertCenterChunkLightExactReference(t, cache, tc.label)
	}

	// 2. Light-changing edits: underground block light, daylight block+sky light,
	// roof sky light, shape-aware slabs, partial-opacity leaves, and cross-border edits.
	edits := []struct {
		label   string
		x, y, z int
		state   uint16
	}{
		{"cave glowstone place", 8, 22, 8, glowstone},
		{"cave glowstone adjacent torch", 9, 22, 8, torch},
		{"cave glowstone remove", 8, 22, 8, StateAir},
		{"cave torch remove", 9, 22, 8, StateAir},
		{"border x=15 cave carve", 15, 22, 8, StateAir},
		{"border x=15 glowstone place", 15, 22, 8, glowstone},
		{"border x=15 glowstone remove", 15, 22, 8, StateAir},
		{"daylight glowstone at y=72", 8, 72, 8, glowstone},
		{"daylight glowstone remove", 8, 72, 8, StateAir},
		{"tinted glass roof", 8, 70, 8, tintedGlass},
		{"leaves under sky", 9, 70, 8, leaves},
		{"top slab under sky", 10, 70, 8, topSlab},
		{"bottom slab under top slab", 10, 69, 8, bottomSlab},
		{"remove top slab", 10, 70, 8, StateAir},
		{"remove bottom slab", 10, 69, 8, StateAir},
		{"remove tinted glass", 8, 70, 8, StateAir},
		{"remove leaves", 9, 70, 8, StateAir},
		{"border x=0 sky roof place", 0, 70, 0, StateStone},
		{"border x=0 sky roof remove", 0, 70, 0, StateAir},
		{"high sky block at y=319", 4, 319, 4, StateStone},
		{"high sky block remove", 4, 319, 4, StateAir},
	}
	for _, tc := range edits {
		if ok, _ := cache.SetBlockWithLight(tc.x, tc.y, tc.z, tc.state); !ok {
			t.Fatalf("%s: SetBlockWithLight failed", tc.label)
		}
		assertCenterChunkLightExactReference(t, cache, tc.label)
	}
}

func TestLightOptimizationExactParity_NetherAndEndInterleavedPoolReuse(t *testing.T) {
	overworld := makePerfOverworldCache(t, true)
	nether := makePerfNetherCache(t)

	glowstone := mustLightTestStateID(t, "minecraft:glowstone", nil)
	basalt := mustLightTestStateID(t, "minecraft:basalt", nil)

	// Interleave Overworld (-64..320, sky) and Nether (0..256, noSky) operations
	// to verify pooled lightVolume dirty-range clearing never leaks stale data.
	if ok, changed := nether.SetBlockWithLight(8, 10, 8, basalt); !ok || len(changed) != 0 {
		t.Fatalf("nether invariant edit: ok=%v changed=%v", ok, changed)
	}
	assertCenterChunkLightExactReference(t, nether, "nether invariant")

	if ok, _ := overworld.SetBlockWithLight(8, 75, 8, glowstone); !ok {
		t.Fatal("overworld daylight glowstone failed")
	}
	assertCenterChunkLightExactReference(t, overworld, "overworld daylight glowstone")

	if ok, changed := nether.SetBlockWithLight(15, 64, 8, glowstone); !ok || !containsChunkPos(changed, 0, 0) || !containsChunkPos(changed, 1, 0) {
		t.Fatalf("nether border glowstone: ok=%v changed=%v", ok, changed)
	}
	assertCenterChunkLightExactReference(t, nether, "nether border glowstone")

	// Verify Nether has no skyLight sections and no out-of-bounds blockLight sections.
	netherCenter := nether.chunkAt(0, 0)
	netherCenter.mu.RLock()
	startSec, endSec := netherCenter.sectionBounds()
	for si := 0; si < SectionCount; si++ {
		if netherCenter.skyLight[si] != nil {
			netherCenter.mu.RUnlock()
			t.Fatalf("nether chunk has non-nil skyLight at section %d", si)
		}
		if (si < startSec || si >= endSec) && netherCenter.blockLight[si] != nil {
			netherCenter.mu.RUnlock()
			t.Fatalf("nether chunk has out-of-bounds blockLight at section %d", si)
		}
	}
	netherCenter.mu.RUnlock()

	if ok, _ := nether.SetBlockWithLight(15, 64, 8, StateAir); !ok {
		t.Fatal("nether border glowstone remove failed")
	}
	assertCenterChunkLightExactReference(t, nether, "nether border glowstone remove")

	if ok, _ := overworld.SetBlockWithLight(8, 75, 8, StateAir); !ok {
		t.Fatal("overworld daylight glowstone remove failed")
	}
	assertCenterChunkLightExactReference(t, overworld, "overworld daylight glowstone remove")
}

func TestLightOptimizationExactParity_SmallCacheAndPartialNeighborhood(t *testing.T) {
	// maxChunks = 4 exercises the detached neighbor path (< 9).
	cache := NewCache(4, func(cx, cz int32) *Chunk {
		ch := NewChunk(cx, cz, BiomePlains)
		for z := 0; z < 16; z++ {
			for x := 0; x < 16; x++ {
				ch.setBlockRaw(x, 60, z, StateStone)
			}
		}
		return ch
	})
	center := cache.chunkAt(0, 0)
	if err := cache.ensureLight(center); err != nil {
		t.Fatalf("ensureLight: %v", err)
	}
	glowstone := mustLightTestStateID(t, "minecraft:glowstone", nil)
	cobble := mustLightTestStateID(t, "minecraft:cobblestone", nil)

	// Interior invariant edit with only center chunk cached.
	if ok, changed := cache.SetBlockWithLight(8, 60, 8, cobble); !ok || len(changed) != 0 {
		t.Fatalf("small cache interior invariant: ok=%v changed=%v", ok, changed)
	}
	// Border glowstone edit with unloaded neighbor chunks.
	if ok, changed := cache.SetBlockWithLight(15, 62, 8, glowstone); !ok || !containsChunkPos(changed, 0, 0) {
		t.Fatalf("small cache border glowstone: ok=%v changed=%v", ok, changed)
	}
	assertLight(t, center, 15, 62, 8, 15)
	assertLight(t, center, 14, 62, 8, 14)

	if ok, changed := cache.SetBlockWithLight(15, 62, 8, StateAir); !ok || !containsChunkPos(changed, 0, 0) {
		t.Fatalf("small cache border glowstone remove: ok=%v changed=%v", ok, changed)
	}
	assertLight(t, center, 15, 62, 8, 0)
	assertLight(t, center, 14, 62, 8, 0)
}

func TestLightOptimizationConcurrentRace(t *testing.T) {
	cache := makePerfOverworldCache(t, true)
	glowstone := mustLightTestStateID(t, "minecraft:glowstone", nil)
	cobble := mustLightTestStateID(t, "minecraft:cobblestone", nil)

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < 40; i++ {
			if i%2 == 0 {
				cache.SetBlockWithLight(8, 60, 8, cobble)
			} else {
				cache.SetBlockWithLight(8, 60, 8, StateStone)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			if i%2 == 0 {
				cache.SetBlockWithLight(8, 22, 8, glowstone)
			} else {
				cache.SetBlockWithLight(8, 22, 8, StateAir)
			}
		}
	}()
	go func() {
		defer wg.Done()
		ch := cache.chunkAt(0, 0)
		for i := 0; i < 40; i++ {
			_, _, _ = ch.LightAt(8, 22, 8)
			_ = ch.EncodeLightUpdate()
		}
	}()
	wg.Wait()
}

func BenchmarkSetBlockWithLight_InvariantEdit_Interior(b *testing.B) {
	cache := makePerfOverworldCache(b, true)
	cobble, ok := nameToStateID("minecraft:cobblestone", nil)
	if !ok {
		b.Fatal("missing minecraft:cobblestone")
	}
	states := [2]uint16{cobble, StateStone}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ok, _ := cache.SetBlockWithLight(8, 60, 8, states[i&1])
		if !ok {
			b.Fatal("SetBlockWithLight failed")
		}
	}
}

func BenchmarkSetBlockWithLight_InvariantEdit_Border(b *testing.B) {
	cache := makePerfOverworldCache(b, true)
	cobble, ok := nameToStateID("minecraft:cobblestone", nil)
	if !ok {
		b.Fatal("missing minecraft:cobblestone")
	}
	states := [2]uint16{cobble, StateStone}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ok, _ := cache.SetBlockWithLight(15, 60, 8, states[i&1])
		if !ok {
			b.Fatal("SetBlockWithLight failed")
		}
	}
}

func BenchmarkSetBlockWithLight_GlowstonePlaceRemove(b *testing.B) {
	cache := makePerfOverworldCache(b, true)
	glowstone, ok := nameToStateID("minecraft:glowstone", nil)
	if !ok {
		b.Fatal("missing minecraft:glowstone")
	}
	states := [2]uint16{glowstone, StateAir}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ok, _ := cache.SetBlockWithLight(8, 22, 8, states[i&1])
		if !ok {
			b.Fatal("SetBlockWithLight failed")
		}
	}
}

func BenchmarkSetBlockWithLight_SkyRoofToggle(b *testing.B) {
	cache := makePerfOverworldCache(b, true)
	// Put a stone roof over an air gap at y=70.
	for z := 4; z <= 11; z++ {
		for x := 4; x <= 11; x++ {
			cache.SetBlockWithLight(x, 70, z, StateStone)
		}
	}
	states := [2]uint16{StateAir, StateStone}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ok, _ := cache.SetBlockWithLight(8, 70, 8, states[i&1])
		if !ok {
			b.Fatal("SetBlockWithLight failed")
		}
	}
}

func BenchmarkSetBlockWithLight_NetherGlowstone(b *testing.B) {
	cache := makePerfNetherCache(b)
	glowstone, ok := nameToStateID("minecraft:glowstone", nil)
	if !ok {
		b.Fatal("missing minecraft:glowstone")
	}
	states := [2]uint16{glowstone, StateAir}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ok, _ := cache.SetBlockWithLight(8, 64, 8, states[i&1])
		if !ok {
			b.Fatal("SetBlockWithLight failed")
		}
	}
}

func BenchmarkEnsureLight_Overworld3x3(b *testing.B) {
	cache := makePerfOverworldCache(b, true)
	center := cache.chunkAt(0, 0)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		center.mu.Lock()
		center.lightValidated = false
		center.mu.Unlock()
		if err := cache.ensureLight(center); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEnsureLight_Nether3x3(b *testing.B) {
	cache := makePerfNetherCache(b)
	center := cache.chunkAt(0, 0)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		center.mu.Lock()
		center.lightValidated = false
		center.mu.Unlock()
		if err := cache.ensureLight(center); err != nil {
			b.Fatal(err)
		}
	}
}
