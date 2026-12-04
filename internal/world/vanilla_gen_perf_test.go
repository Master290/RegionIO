package world

import (
	"math"
	"math/rand"
	"sync"
	"testing"

	"regionio/internal/worldgen"
)

// BenchmarkVanillaBaseTerrain measures Overworld base terrain generation
// (density grid, column fill, aquifers, ore veins, surface rules, carvers,
// section population, and 3D biome fill) across diverse ocean/land chunks
// with one-time registries and stronghold rings warmed up.
func BenchmarkVanillaBaseTerrain(b *testing.B) {
	const seed int64 = 12345
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	// Warm one-time caches (biome table, stronghold rings, block properties).
	_ = generateVanillaWithoutDecoration(od, fluidPicker, veins, carver, seed, 0, 0)
	_ = generateVanillaWithoutDecoration(od, fluidPicker, veins, carver, seed, 16, -40)

	coords := [][2]int32{
		{0, 0},
		{1, 0},
		{-1, -1},
		{16, -40},
		{16, -31},
		{-40, 20},
		{-40, 21},
		{2, 2},
	}

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c := coords[i%len(coords)]
		_ = generateVanillaWithoutDecoration(od, fluidPicker, veins, carver, seed, c[0], c[1])
	}
}

// BenchmarkVanillaFullChunk measures full single-chunk vanilla generation
// (base terrain + legacy per-chunk decoration) across diverse ocean/land chunks.
func BenchmarkVanillaFullChunk(b *testing.B) {
	const seed int64 = 12345
	gen := NewVanillaGenerator(seed)
	// Warm one-time caches.
	_ = gen(0, 0)
	_ = gen(16, -40)

	coords := [][2]int32{
		{0, 0},
		{1, 0},
		{-1, -1},
		{16, -40},
		{16, -31},
		{-40, 20},
		{-40, 21},
		{2, 2},
	}

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		c := coords[i%len(coords)]
		_ = gen(c[0], c[1])
	}
}

// BenchmarkBiomeZoomChunk measures the full chunk biome-zoom lookup pattern
// used by the surface pass and carvers: constructing zoomedBiomes for a chunk
// and querying BiomeAt across all 16x16 columns over 16 vertical layers
// (4096 block lookups per chunk).
func BenchmarkBiomeZoomChunk(b *testing.B) {
	const seed int64 = 12345
	od, _, _, _ := vanillaGeneratorInputs(seed)
	loadBiomeTable()
	// Warm once.
	warm := newZoomedBiomes(od, seed, 16, -40)
	_ = warm.BiomeAt(16*16, 64, -40*16)
	releaseZoomedBiomes(warm)

	coords := [][2]int32{
		{16, -40},
		{16, -31},
		{-40, 20},
		{-40, 21},
	}

	b.ResetTimer()
	b.ReportAllocs()
	var sink string
	for i := 0; i < b.N; i++ {
		c := coords[i%len(coords)]
		z := newZoomedBiomes(od, seed, c[0], c[1])
		baseX, baseZ := int(c[0])*16, int(c[1])*16
		for lx := 0; lx < 16; lx++ {
			wx := baseX + lx
			for lz := 0; lz < 16; lz++ {
				wz := baseZ + lz
				for dy := 0; dy < 16; dy++ {
					sink = z.BiomeAt(wx, 56+dy, wz)
				}
			}
		}
		releaseZoomedBiomes(z)
	}
	if sink == "" {
		b.Fatal("empty biome")
	}
}

// BenchmarkBiomeZoomQuart isolates the pure 3D Voronoi zoomQuart coordinate
// resolution over a 16x16x16 section (4096 block positions).
func BenchmarkBiomeZoomQuart(b *testing.B) {
	zoomSeed := obfuscateBiomeSeed(12345)
	b.ResetTimer()
	b.ReportAllocs()
	var acc int
	for i := 0; i < b.N; i++ {
		baseX := (i & 15) * 16
		baseZ := ((i >> 4) & 15) * 16
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				for y := 48; y < 64; y++ {
					qx, qy, qz := zoomQuart(zoomSeed, baseX+lx, y, baseZ+lz)
					acc += qx + qy + qz
				}
			}
		}
	}
	if acc == 0 {
		b.Log(acc)
	}
}

func refBiomeFiddle(l int64) float64 {
	d := float64((l>>24)&1023) / 1024.0
	return (d - 0.5) * 0.9
}

func refZoomQuart(zoomSeed int64, x, y, z int) (qx, qy, qz int) {
	i, j, k := x-2, y-2, z-2
	l, m, n := i>>2, j>>2, k>>2
	d := float64(i&3) / 4.0
	e := float64(j&3) / 4.0
	f := float64(k&3) / 4.0
	best := 0
	g := math.Inf(1)
	for p := 0; p < 8; p++ {
		bx, by, bz := p&4 == 0, p&2 == 0, p&1 == 0
		q, r, s := l, m, n
		h, t, u := d, e, f
		if !bx {
			q, h = l+1, d-1
		}
		if !by {
			r, t = m+1, e-1
		}
		if !bz {
			s, u = n+1, f-1
		}
		mv := lcgNext(zoomSeed, int64(q))
		mv = lcgNext(mv, int64(r))
		mv = lcgNext(mv, int64(s))
		mv = lcgNext(mv, int64(q))
		mv = lcgNext(mv, int64(r))
		mv = lcgNext(mv, int64(s))
		fd := refBiomeFiddle(mv)
		mv = lcgNext(mv, zoomSeed)
		fe := refBiomeFiddle(mv)
		mv = lcgNext(mv, zoomSeed)
		ff := refBiomeFiddle(mv)
		v := sq(u+ff) + sq(t+fe) + sq(h+fd)
		if g > v {
			best, g = p, v
		}
	}
	qx, qy, qz = l, m, n
	if best&4 != 0 {
		qx++
	}
	if best&2 != 0 {
		qy++
	}
	if best&1 != 0 {
		qz++
	}
	return qx, qy, qz
}

// TestVanillaGenColumnBiomeIndexBitExact verifies that the 5D depth-grouped
// column biome index matches ParameterTable.FindBiome identically across random
// and boundary climate coordinates and all depth regimes (surface, cave,
// underground twin, deep_dark, and exact tie midpoints).
func TestVanillaGenColumnBiomeIndexBitExact(t *testing.T) {
	refTable := loadBiomeTable()
	colIdx := loadColumnBiomeIndex()
	rng := rand.New(rand.NewSource(42))

	depths := []float64{
		-1.5, -0.5, -0.0001, 0.0, 0.1, 0.1999, 0.2, 0.5,
		0.55, 0.8999, 0.9, 0.95, 1.0, 1.05, 1.1, 1.25, 1.5,
	}

	const numCols = 250
	for i := 0; i < numCols; i++ {
		s2D := worldgen.Sample2D{
			Temperature:     rng.Float64()*3.0 - 1.5,
			Humidity:        rng.Float64()*3.0 - 1.5,
			Continentalness: rng.Float64()*3.0 - 1.5,
			Erosion:         rng.Float64()*3.0 - 1.5,
			Weirdness:       rng.Float64()*3.0 - 1.5,
		}
		sol := colIdx.solve(s2D)
		for _, depth := range depths {
			pt := worldgen.NewTargetPoint(
				s2D.Temperature, s2D.Humidity, s2D.Continentalness,
				s2D.Erosion, s2D.Weirdness, depth,
			)
			wantName := refTable.FindBiome(pt)
			wantID := biomeID(wantName)
			gotName, gotID := sol.atQuantizedDepth(pt.Depth)
			if gotName != wantName || gotID != wantID {
				t.Fatalf("col %d depth %.4f (%+v): got (%q, %d), want (%q, %d)",
					i, depth, pt, gotName, gotID, wantName, wantID)
			}
		}
	}
}

// TestVanillaGenZoomBitExact verifies that both zoomQuart and the cached
// zoomedBiomes.BiomeAt match the uncached vanilla Voronoi zoom formula and
// ParameterTable.FindBiome bit-for-bit across interior, border, and world
// vertical-bound coordinates.
func TestVanillaGenZoomBitExact(t *testing.T) {
	const seed int64 = 12345
	zoomSeed := obfuscateBiomeSeed(seed)
	od, _, _, _ := vanillaGeneratorInputs(seed)
	refTable := loadBiomeTable()

	for _, c := range [][2]int32{{0, 0}, {16, -40}, {-40, 20}} {
		z := newZoomedBiomes(od, seed, c[0], c[1])
		baseX, baseZ := int(c[0])*16, int(c[1])*16
		ySamples := []int{MinY, MinY + 1, MinY + 2, -16, 0, 62, 63, 64, 128, 318, 319, 320}
		for _, y := range ySamples {
			for lx := 0; lx < 16; lx += 3 {
				for lz := 0; lz < 16; lz += 3 {
					wx, wz := baseX+lx, baseZ+lz
					rqx, rqy, rqz := refZoomQuart(zoomSeed, wx, y, wz)
					gqx, gqy, gqz := zoomQuart(zoomSeed, wx, y, wz)
					if gqx != rqx || gqy != rqy || gqz != rqz {
						t.Fatalf("zoomQuart(%d,%d,%d) = (%d,%d,%d), want (%d,%d,%d)",
							wx, y, wz, gqx, gqy, gqz, rqx, rqy, rqz)
					}
					clampedQY := min(max(rqy, biomeMinQuartY), biomeMinQuartY+biomeQuartsY-1)
					s2D := worldgen.SampleColumn2D(od, SeaLevel, rqx*4, rqz*4)
					want := refTable.FindBiome(worldgen.SampleCell(od, s2D, rqx*4, clampedQY*4, rqz*4))
					got := z.BiomeAt(wx, y, wz)
					if got != want {
						t.Fatalf("zoomedBiomes.BiomeAt(%d,%d,%d) = %q, want %q", wx, y, wz, got, want)
					}
				}
			}
		}
		releaseZoomedBiomes(z)
	}
}

func assertChunksIdentical(t *testing.T, label string, a, b *Chunk) {
	t.Helper()
	if a.X != b.X || a.Z != b.Z {
		t.Fatalf("%s: coords (%d,%d) != (%d,%d)", label, a.X, a.Z, b.X, b.Z)
	}
	if a.biome != b.biome {
		t.Fatalf("%s: fallback biome %d != %d", label, a.biome, b.biome)
	}
	for si := 0; si < SectionCount; si++ {
		sa, sb := a.sections[si], b.sections[si]
		if (sa == nil) != (sb == nil) {
			nonNil := sa
			if nonNil == nil {
				nonNil = sb
			}
			for i, s := range nonNil {
				if s != StateAir {
					t.Fatalf("%s: section %d nil mismatch with non-air state %d at %d", label, si, s, i)
				}
			}
		} else if sa != nil && *sa != *sb {
			for i := 0; i < sectionVol; i++ {
				if sa[i] != sb[i] {
					t.Fatalf("%s: section %d block mismatch at idx %d: got %d, want %d", label, si, i, sa[i], sb[i])
				}
			}
		}

		ba, bb := a.biomes[si], b.biomes[si]
		for bi := 0; bi < biomeCellsPerSection; bi++ {
			va, vb := a.biome, b.biome
			if ba != nil {
				va = ba[bi]
			}
			if bb != nil {
				vb = bb[bi]
			}
			if va != vb {
				t.Fatalf("%s: section %d biome mismatch at cell %d: got %d, want %d", label, si, bi, va, vb)
			}
		}
	}

	ha := a.ParityHeightmaps()
	hb := b.ParityHeightmaps()
	if ha != hb {
		t.Fatalf("%s: heightmap mismatch", label)
	}
}

// TestVanillaGenConcurrentDeterminism verifies under -race that multiple
// goroutines concurrently generating the same Overworld chunks (both base
// terrain and full chunks) produce byte-identical sections, 3D biomes, and
// heightmaps with zero cross-goroutine pool/cache corruption.
func TestVanillaGenConcurrentDeterminism(t *testing.T) {
	const seed int64 = 12345
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	fullGen := vanillaGeneratorFromInputs(seed, od, fluidPicker, veins, carver)

	coords := [][2]int32{
		{0, 0},
		{16, -40},
		{-40, 20},
	}

	// Sequential golden reference for each coordinate.
	refBase := make([]*Chunk, len(coords))
	refFull := make([]*Chunk, len(coords))
	for i, c := range coords {
		refBase[i] = generateVanillaWithoutDecoration(od, fluidPicker, veins, carver, seed, c[0], c[1])
		refFull[i] = fullGen(c[0], c[1])
	}

	const workers = 4
	var wg sync.WaitGroup
	type result struct {
		label string
		got   *Chunk
		want  *Chunk
	}
	results := make(chan result, workers*len(coords)*2)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i, c := range coords {
				gotBase := generateVanillaWithoutDecoration(od, fluidPicker, veins, carver, seed, c[0], c[1])
				results <- result{"base", gotBase, refBase[i]}

				gotFull := fullGen(c[0], c[1])
				results <- result{"full", gotFull, refFull[i]}
			}
		}()
	}
	wg.Wait()
	close(results)

	for item := range results {
		assertChunksIdentical(t, item.label, item.got, item.want)
	}
}
