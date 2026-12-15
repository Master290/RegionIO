package world

import (
	"math"
	"math/rand"
	"runtime"
	"sync"
	"sync/atomic"

	"regionio/internal/worldgen"
)

// Noise cell dimensions for the overworld (size_horizontal=1 → 4 wide,
// size_vertical=2 → 8 tall). Only the Interpolated terrain noise is sampled on
// the cell-corner grid and trilinearly interpolated (as vanilla's NoiseChunk
// does); the rest of final_density — squeeze/min and the caves — is evaluated
// per block with those interpolated values substituted in.
const (
	cellWidth  = 4
	cellHeight = 8
	cellsXZ    = 16 / cellWidth           // 4
	cellsY     = WorldHeight / cellHeight // 48
)

// cornerGrid is indexed as [ix][iz][iy] so vertical column fills walk
// contiguous 49-element Y strips and corner sampling keeps each (wx, wz)
// column hot in cache2D across all 49 vertical corners.
type cornerGrid [cellsXZ + 1][cellsXZ + 1][cellsY + 1]float64

// Exact IEEE-754 cell interpolation fractions (power-of-two denominators).
var (
	cellFX = [cellWidth]float64{0.0, 0.25, 0.5, 0.75}
	cellFY = [cellHeight]float64{0.0, 0.125, 0.25, 0.375, 0.5, 0.625, 0.75, 0.875}
)

// ParseWorldSeed ports WorldOptions.parseSeed(String) from vanilla 26.1.2:
// trims ASCII control/whitespace (<= ' '), returns (0, false) if empty,
// parses a signed 64-bit decimal integer (Long.parseLong), or falls back to
// int64(String.hashCode()) over UTF-16 code units.
func ParseWorldSeed(raw string) (int64, bool) {
	return worldgen.ParseWorldSeed(raw)
}

// NewVanillaGenerator returns a generator backed by the real overworld
// final_density tree for the given seed, plus a simplified cosmetic pass
// (beaches and trees) layered on the bit-accurate terrain.
func NewVanillaGenerator(seed int64) Generator {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	return vanillaGeneratorFromInputs(seed, od, fluidPicker, veins, carver)
}

// NewVanillaBaseBatchGenerator returns the diagnostic terrain-stage batch
// generator. It builds the target and its 3x3 source neighborhood without
// decoration so region replay tests can inspect the mutable base terrain.
// Production uses NewVanillaBatchGenerator, which publishes complete
// decorated chunks and does not expose this undecorated intermediate.
func NewVanillaBaseBatchGenerator(seed int64) BatchGenerator {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	return func(targetX, targetZ int32) (map[[2]int32]*Chunk, error) {
		batch := make(map[[2]int32]*Chunk, 9)
		for cx := targetX - 1; cx <= targetX+1; cx++ {
			for cz := targetZ - 1; cz <= targetZ+1; cz++ {
				batch[[2]int32{cx, cz}] = generateVanillaWithoutDecoration(od, fluidPicker, veins, carver, seed, cx, cz)
			}
		}
		return batch, nil
	}
}

// NewVanillaBatchGenerator returns the production-safe batch generator. It
// publishes a complete decorated 3x3 neighborhood for every miss, while each
// chunk is generated with the same canonical path as NewVanillaGenerator.
// Keeping decoration per chunk here is deliberate: the datapack region replay
// path is still diagnostic-only until its parity exceeds the legacy path.
// This lets the cache use atomic batch publication without exposing
// undecorated neighbors or changing generated block output.
func NewVanillaBatchGenerator(seed int64) BatchGenerator {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	return vanillaBatchGeneratorFromInputs(seed, od, fluidPicker, veins, carver)
}

// NewVanillaGenerators constructs the canonical single-chunk and production
// batch generators while sharing the immutable density, aquifer, vein, and
// carver inputs. Server startup uses this form to avoid loading the datapack
// graph twice and retaining duplicate worldgen state.
func NewVanillaGenerators(seed int64) (Generator, BatchGenerator) {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	return vanillaGeneratorFromInputs(seed, od, fluidPicker, veins, carver),
		vanillaBatchGeneratorFromInputs(seed, od, fluidPicker, veins, carver)
}

func vanillaGeneratorFromInputs(seed int64, od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver) Generator {
	return func(cx, cz int32) *Chunk {
		return generateVanilla(od, fluidPicker, veins, carver, seed, cx, cz)
	}
}

func vanillaBatchGeneratorFromInputs(seed int64, od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver) BatchGenerator {
	return func(targetX, targetZ int32) (map[[2]int32]*Chunk, error) {
		batch := make(map[[2]int32]*Chunk, 9)
		for cx := targetX - 1; cx <= targetX+1; cx++ {
			for cz := targetZ - 1; cz <= targetZ+1; cz++ {
				batch[[2]int32{cx, cz}] = generateVanilla(od, fluidPicker, veins, carver, seed, cx, cz)
			}
		}
		return batch, nil
	}
}

func vanillaGeneratorInputs(seed int64) (*worldgen.OverworldDensity, worldgen.FluidPicker, *worldgen.OreVeinifier, *worldgen.Carver) {
	od, err := worldgen.LoadOverworldFinalDensity(seed)
	if err != nil {
		panic("world: loading overworld density: " + err.Error())
	}
	fluidPicker := worldgen.OverworldFluidPicker(od.SeaLevel)
	veins := worldgen.NewOreVeinifier(od)
	carver, err := worldgen.NewCarver(od, seed)
	if err != nil {
		panic("world: loading carvers: " + err.Error())
	}
	initCarverReplaceable(carver.ReplaceableBlocks())
	return od, fluidPicker, veins, carver
}

func generateVanilla(od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver, seed int64, cx, cz int32) *Chunk {
	return generateVanillaDecorated(od, fluidPicker, veins, carver, seed, cx, cz, true)
}

func generateVanillaWithoutDecoration(od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver, seed int64, cx, cz int32) *Chunk {
	return generateVanillaDecorated(od, fluidPicker, veins, carver, seed, cx, cz, false)
}

func generateVanillaDecorated(od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver, seed int64, cx, cz int32, withDecoration bool) *Chunk {
	scratch := acquireVanillaScratch(len(od.Interpolated))
	defer releaseVanillaScratch(scratch)
	data := generateBaseTerrainWithScratch(od, fluidPicker, veins, carver, seed, cx, cz, withDecoration, scratch)
	c := data.c
	if withDecoration {
		decorate(c, od, cx, cz, seed, data.surfTop, data.biomeName)
	}
	return c
}

// baseTerrain is everything the noise/surface/carve stages produce, kept
// together so structure placement can read pre-carve heights exactly the way
// vanilla's STRUCTURE_STARTS stage does.
type baseTerrain struct {
	c            *Chunk
	columns      *[16][16][WorldHeight]uint16
	worldSurface *[16][16]int // topmost non-air Y before carving
	surfTop      *[16][16]int
	biomeName    *[16][16]string
}

// vanillaGenScratch holds all transient per-chunk buffers so normal chunk
// generation allocates zero scratch buffers on the heap.
type vanillaGenScratch struct {
	columns       [16][16][WorldHeight]uint16
	grids         []cornerGrid
	interp        [16][16]float64
	interpExtra   [16][]float64
	surfTop       [16][16]int
	worldSurface  [16][16]int
	heightChanged [16][16]bool
	surfaceBiome  [16][16]string
	biomeName     [16][16]string
	carveView     carveView
}

func (s *vanillaGenScratch) workerInterp(workerID, n int) []float64 {
	if n <= len(s.interp[workerID]) {
		return s.interp[workerID][:n]
	}
	if cap(s.interpExtra[workerID]) < n {
		s.interpExtra[workerID] = make([]float64, n)
	}
	return s.interpExtra[workerID][:n]
}

var vanillaGenScratchPool = sync.Pool{
	New: func() any {
		return &vanillaGenScratch{}
	},
}

func acquireVanillaScratch(nGrids int) *vanillaGenScratch {
	s := vanillaGenScratchPool.Get().(*vanillaGenScratch)
	if cap(s.grids) < nGrids {
		s.grids = make([]cornerGrid, nGrids)
	} else {
		s.grids = s.grids[:nGrids]
	}
	return s
}

func releaseVanillaScratch(s *vanillaGenScratch) {
	if s == nil {
		return
	}
	s.carveView = carveView{}
	vanillaGenScratchPool.Put(s)
}

func genParallelWorkers(tasks int) int {
	w := runtime.GOMAXPROCS(0)
	if w < 1 {
		return 1
	}
	if w > tasks {
		return tasks
	}
	return w
}

func generateBaseTerrain(od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver, seed int64, cx, cz int32) baseTerrain {
	scratch := acquireVanillaScratch(len(od.Interpolated))
	defer releaseVanillaScratch(scratch)
	// Direct callers (e.g. preCarveTerrainFor with carver == nil) retain
	// baseTerrain beyond this call, so allocate owned output buffers.
	return generateBaseTerrainOwned(od, fluidPicker, veins, carver, seed, cx, cz, scratch)
}

func generateBaseTerrainOwned(od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver, seed int64, cx, cz int32, scratch *vanillaGenScratch) baseTerrain {
	data := generateBaseTerrainWithScratch(od, fluidPicker, veins, carver, seed, cx, cz, false, scratch)
	ws := new([16][16]int)
	*ws = *data.worldSurface
	st := new([16][16]int)
	*st = *data.surfTop
	data.worldSurface = ws
	data.surfTop = st
	return data
}

func generateBaseTerrainWithScratch(od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver, seed int64, cx, cz int32, needDecorationData bool, scratch *vanillaGenScratch) baseTerrain {
	c := NewChunk(cx, cz, BiomePlains) // per-cell biomes override below
	baseX, baseZ := int(cx)*16, int(cz)*16

	grids := scratch.grids
	nInterp := len(od.Interpolated)

	// Sample the 5×5×49 cell-corner grid. Walking (ix, iz) outer and iy inner
	// keeps each (wx, wz) column hot in cache2D across all 49 vertical corners
	// and writes sequentially into cornerGrid[ix][iz][iy].
	const cornerCols = (cellsXZ + 1) * (cellsXZ + 1) // 25
	cornerWorkers := genParallelWorkers(cornerCols)
	if cornerWorkers == 1 {
		for ix := 0; ix <= cellsXZ; ix++ {
			wx := float64(baseX + ix*cellWidth)
			for iz := 0; iz <= cellsXZ; iz++ {
				wz := float64(baseZ + iz*cellWidth)
				for iy := 0; iy <= cellsY; iy++ {
					ctx := worldgen.FunctionContext{X: wx, Y: float64(MinY + iy*cellHeight), Z: wz}
					for n, node := range od.Interpolated {
						grids[n][ix][iz][iy] = node.Inner.Compute(ctx)
					}
				}
			}
		}
	} else {
		var nextCol atomic.Int32
		runCornerWorker := func() {
			for {
				col := int(nextCol.Add(1) - 1)
				if col >= cornerCols {
					return
				}
				ix := col / (cellsXZ + 1)
				iz := col % (cellsXZ + 1)
				wx := float64(baseX + ix*cellWidth)
				wz := float64(baseZ + iz*cellWidth)
				for iy := 0; iy <= cellsY; iy++ {
					ctx := worldgen.FunctionContext{X: wx, Y: float64(MinY + iy*cellHeight), Z: wz}
					for n, node := range od.Interpolated {
						grids[n][ix][iz][iy] = node.Inner.Compute(ctx)
					}
				}
			}
		}
		var wg sync.WaitGroup
		wg.Add(cornerWorkers - 1)
		for w := 1; w < cornerWorkers; w++ {
			go func() {
				defer wg.Done()
				runCornerWorker()
			}()
		}
		runCornerWorker()
		wg.Wait()
	}

	// The surface rule set is compiled against the world seed at load time. If
	// it failed to parse, the surface pass falls back to biome-blind heuristics
	// rather than leaving the terrain bare.
	surfaceRule, ruleErr := od.SurfaceRule()

	// The aquifer decides fluid per position while the column is laid down. Its
	// cell grid spans the chunk plus a margin, so it is built once per chunk and
	// shared, read-only, by the parallel column fill.
	var aq *worldgen.Aquifer
	if od.AquifersEnabled {
		aq = worldgen.NewAquifer(od, int(cx), int(cz), fluidPicker)
		defer worldgen.ReleaseAquifer(aq)
	}

	var columns *[16][16][WorldHeight]uint16
	if carver != nil {
		columns = &scratch.columns
	} else {
		columns = new([16][16][WorldHeight]uint16)
	}
	surfTop := &scratch.surfTop
	worldSurface := &scratch.worldSurface

	// Terrain and fluids first, for the whole chunk. The surface pass has to
	// wait for all of it: the "steep" condition reads the heights of the
	// column's neighbours, which vanilla takes from the heightmap that doFill
	// finishes before buildSurface starts.
	beard := buildChunkBeardifier(od, seed, cx, cz)
	colWorkers := genParallelWorkers(16)
	if colWorkers == 1 {
		interp := scratch.workerInterp(0, nInterp)
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				surfTop[lx][lz], worldSurface[lx][lz] =
					fillVanillaColumn(od, aq, fluidPicker, veins, beard, grids, interp, &columns[lx][lz], baseX+lx, baseZ+lz, lx, lz)
			}
		}
	} else {
		var nextLX atomic.Int32
		runColWorker := func(workerID int) {
			interp := scratch.workerInterp(workerID, nInterp)
			for {
				lx := int(nextLX.Add(1) - 1)
				if lx >= 16 {
					return
				}
				for lz := 0; lz < 16; lz++ {
					surfTop[lx][lz], worldSurface[lx][lz] =
						fillVanillaColumn(od, aq, fluidPicker, veins, beard, grids, interp, &columns[lx][lz], baseX+lx, baseZ+lz, lx, lz)
				}
			}
		}
		var wg sync.WaitGroup
		wg.Add(colWorkers - 1)
		for w := 1; w < colWorkers; w++ {
			go func(workerID int) {
				defer wg.Done()
				runColWorker(workerID)
			}(w)
		}
		runColWorker(0)
		wg.Wait()
	}

	// Surface rules test BiomeManager.getBiome per block, not the column biome
	// above; see biome_zoom.go.
	zoomed := newZoomedBiomes(od, seed, cx, cz)
	defer releaseZoomedBiomes(zoomed)

	// Pre-scan surface biomes to detect columns whose surface extension mutates
	// worldSurface in-place (eroded_badlands spires, frozen_ocean icebergs).
	// Cache the resolved top biome per column so applySurfaceRuleColumnFast does
	// not perform a second BiomeAt lookup for the same (wx, topY, wz).
	surfaceBiomes := &scratch.surfaceBiome
	needsSequentialSurface := false
	if ruleErr == nil {
		for lx := 0; lx < 16 && !needsSequentialSurface; lx++ {
			wx := baseX + lx
			for lz := 0; lz < 16; lz++ {
				topY := worldSurface[lx][lz] + 1
				if topY < MinY {
					topY = MinY
				}
				b := zoomed.BiomeAt(wx, topY, baseZ+lz)
				surfaceBiomes[lx][lz] = b
				if b == "minecraft:eroded_badlands" || b == "minecraft:frozen_ocean" || b == "minecraft:deep_frozen_ocean" {
					needsSequentialSurface = true
					break
				}
			}
		}
	}

	if needsSequentialSurface {
		sctx := surfaceRule.AcquireContext()
		sctx.BiomeGetter = zoomed
		defer worldgen.ReleaseSurfaceContext(sctx)
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				top := worldSurface[lx][lz] - MinY
				if applySurfaceRuleColumnFast(od, surfaceRule, sctx, &columns[lx][lz],
					baseX+lx, baseZ+lz, lx, lz, worldSurface, "", top, "", true) {
					surfTop[lx][lz], worldSurface[lx][lz] = refreshColumnSurfaceHeight(&columns[lx][lz])
				}
			}
		}
	} else {
		heightChanged := &scratch.heightChanged
		surfWorkers := genParallelWorkers(16)
		if surfWorkers == 1 {
			var sctx *worldgen.SurfaceContext
			if ruleErr == nil {
				sctx = surfaceRule.AcquireContext()
				sctx.BiomeGetter = zoomed
				defer worldgen.ReleaseSurfaceContext(sctx)
			}
			for lx := 0; lx < 16; lx++ {
				for lz := 0; lz < 16; lz++ {
					if ruleErr == nil {
						top := worldSurface[lx][lz] - MinY
						heightChanged[lx][lz] = applySurfaceRuleColumnFast(od, surfaceRule, sctx, &columns[lx][lz],
							baseX+lx, baseZ+lz, lx, lz, worldSurface, "", top, surfaceBiomes[lx][lz], false)
						continue
					}
					heightChanged[lx][lz] = false
					fillLegacySurface(&columns[lx][lz], surfTop[lx][lz], newColumnRand(baseX+lx, baseZ+lz, int(seed)))
				}
			}
		} else {
			var nextLX atomic.Int32
			runSurfWorker := func() {
				var sctx *worldgen.SurfaceContext
				if ruleErr == nil {
					sctx = surfaceRule.AcquireContext()
					sctx.BiomeGetter = zoomed
					defer worldgen.ReleaseSurfaceContext(sctx)
				}
				for {
					lx := int(nextLX.Add(1) - 1)
					if lx >= 16 {
						return
					}
					for lz := 0; lz < 16; lz++ {
						if ruleErr == nil {
							top := worldSurface[lx][lz] - MinY
							heightChanged[lx][lz] = applySurfaceRuleColumnFast(od, surfaceRule, sctx, &columns[lx][lz],
								baseX+lx, baseZ+lz, lx, lz, worldSurface, "", top, surfaceBiomes[lx][lz], false)
							continue
						}
						heightChanged[lx][lz] = false
						fillLegacySurface(&columns[lx][lz], surfTop[lx][lz], newColumnRand(baseX+lx, baseZ+lz, int(seed)))
					}
				}
			}
			var wg sync.WaitGroup
			wg.Add(surfWorkers - 1)
			for w := 1; w < surfWorkers; w++ {
				go func() {
					defer wg.Done()
					runSurfWorker()
				}()
			}
			runSurfWorker()
			wg.Wait()
		}
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				if heightChanged[lx][lz] {
					surfTop[lx][lz], worldSurface[lx][lz] = refreshColumnSurfaceHeight(&columns[lx][lz])
				}
			}
		}
	}

	// Carving sits between the surface pass and decoration, as it does in
	// vanilla: it needs the surfaced blocks to retexture a cave mouth, and
	// decoration needs the carved heights so nothing is planted over a hole.
	if carver != nil && ruleErr == nil {
		// applyCarvers hands the same BiomeManager::getBiome to topMaterial.
		carveCtx := surfaceRule.AcquireContext()
		carveCtx.BiomeGetter = zoomed
		scratch.carveView = carveView{
			cols: columns, od: od, rules: surfaceRule,
			sctx: carveCtx, biomes: &scratch.biomeName,
			worldSurface: worldSurface, baseX: baseX, baseZ: baseZ,
		}
		carver.CarveChunk(&scratch.carveView, aq, int(cx), int(cz))
		worldgen.ReleaseSurfaceContext(carveCtx)
		// The heights decoration plants against are the post-carve ones.
		// Only needed when legacy per-chunk decoration will consume surfTop.
		if needDecorationData {
			for lx := 0; lx < 16; lx++ {
				for lz := 0; lz < 16; lz++ {
					surfTop[lx][lz], _ = classifyColumn(&columns[lx][lz])
				}
			}
		}
	}

	// Populate the unshared chunk sections directly in section-major order.
	// Skipping sections above the highest non-air block avoids touching the
	// upper all-air sections and eliminates per-block section bounds/nil checks.
	maxTopY := MinY - 1
	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			if y := worldSurface[lx][lz]; y > maxTopY {
				maxTopY = y
			}
		}
	}
	if maxTopY >= MinY {
		maxSec := (maxTopY - MinY) >> 4
		if maxSec >= SectionCount {
			maxSec = SectionCount - 1
		}
		for si := 0; si <= maxSec; si++ {
			yBase := si << 4
			var sec *[sectionVol]uint16
			for lz := 0; lz < 16; lz++ {
				zOff := lz << 4
				for lx := 0; lx < 16; lx++ {
					seg := columns[lx][lz][yBase : yBase+16 : yBase+16]
					if sec != nil {
						for ly, s := range seg {
							if s != StateAir {
								sec[(ly<<8)|zOff|lx] = s
							}
						}
					} else {
						for ly, s := range seg {
							if s != StateAir {
								sec = new([sectionVol]uint16)
								c.sections[si] = sec
								sec[(ly<<8)|zOff|lx] = s
								for ly2 := ly + 1; ly2 < 16; ly2++ {
									if s2 := seg[ly2]; s2 != StateAir {
										sec[(ly2<<8)|zOff|lx] = s2
									}
								}
								break
							}
						}
					}
				}
			}
		}
	}

	// Fill per-cell 4x4x4 biomes directly on the unshared chunk, reusing the
	// 5D column solutions already cached by zoomedBiomes during the surface pass.
	fillBiomes3DFromZoomed(c, od, zoomed, baseX, baseZ)

	// Per-block 2D surface biome names are only consumed by legacy per-chunk
	// decoration (placeVanillaOres + PlaceStructures). Skip computing all 256
	// columns when generating undecorated base terrain.
	var retBiomes *[16][16]string
	if needDecorationData {
		colIdx := loadColumnBiomeIndex()
		biomeNames := &scratch.biomeName
		bWorkers := genParallelWorkers(16)
		if bWorkers == 1 {
			for lx := 0; lx < 16; lx++ {
				wx := baseX + lx
				for lz := 0; lz < 16; lz++ {
					s2D := worldgen.SampleColumn2D(od, SeaLevel, wx, baseZ+lz)
					sol := colIdx.Solve(s2D)
					biomeNames[lx][lz], _ = sol.AtQuantizedDepth(0)
				}
			}
		} else {
			var nextLX atomic.Int32
			runBiomeWorker := func() {
				for {
					lx := int(nextLX.Add(1) - 1)
					if lx >= 16 {
						return
					}
					wx := baseX + lx
					for lz := 0; lz < 16; lz++ {
						s2D := worldgen.SampleColumn2D(od, SeaLevel, wx, baseZ+lz)
						sol := colIdx.Solve(s2D)
						biomeNames[lx][lz], _ = sol.AtQuantizedDepth(0)
					}
				}
			}
			var wg sync.WaitGroup
			wg.Add(bWorkers - 1)
			for w := 1; w < bWorkers; w++ {
				go func() {
					defer wg.Done()
					runBiomeWorker()
				}()
			}
			runBiomeWorker()
			wg.Wait()
		}
		retBiomes = biomeNames
	}

	var retCols *[16][16][WorldHeight]uint16
	if carver == nil {
		retCols = columns
	}
	return baseTerrain{
		c: c, columns: retCols,
		worldSurface: worldSurface, surfTop: surfTop,
		biomeName: retBiomes,
	}
}

// fillBiomes3DFromZoomed assigns a per-cell 4×4×4 biome to every section of an
// unshared newly-constructed chunk. It reuses the 5D column biome solutions
// already cached by zoomedBiomes during the surface pass, evaluates only the 3D
// depth axis per cell, and writes directly to c.biomes[si] without mutex or
// atomic revision overhead.
func fillBiomes3DFromZoomed(c *Chunk, od *worldgen.OverworldDensity, zoomed *zoomedBiomes, baseX, baseZ int) {
	var sols [biomeCellsXZ][biomeCellsXZ]*columnBiomeSolution
	qBaseX := zoomed.QX0() + 1 // cx*4
	qBaseZ := zoomed.QZ0() + 1 // cz*4
	for bx := 0; bx < biomeCellsXZ; bx++ {
		for bz := 0; bz < biomeCellsXZ; bz++ {
			sols[bx][bz] = zoomed.ColumnSolution(bx+1, bz+1, qBaseX+bx, qBaseZ+bz)
		}
	}

	defaultBiome := c.biome
	for si := 0; si < SectionCount; si++ {
		var cells [biomeCellsPerSection]uint16
		allDefault := true
		secBaseY := MinY + si*16
		for by := 0; by < biomeCellsXZ; by++ {
			wy := secBaseY + by*biomeCellSize
			yOff := by << (biomeCellsXZBits * 2)
			for bz := 0; bz < biomeCellsXZ; bz++ {
				wz := baseZ + bz*biomeCellSize
				yzOff := yOff | (bz << biomeCellsXZBits)
				for bx := 0; bx < biomeCellsXZ; bx++ {
					b := sols[bx][bz].BiomeIDAtDepth(od, baseX+bx*biomeCellSize, wy, wz)
					cells[yzOff|bx] = b
					if b != defaultBiome {
						allDefault = false
					}
				}
			}
		}
		if !allDefault {
			buf := new([biomeCellsPerSection]uint16)
			*buf = cells
			c.biomes[si] = buf
		}
	}
}

// fillVanillaColumn lays the blocks for one column and returns the top solid
// index and the topmost non-air Y.
//
// The order matches vanilla: the density pass decides stone-or-not, the aquifer
// turns every non-stone position into air, water or lava (and can also seal a
// position back to stone where the barrier noise says the rock holds), and only
// then does the surface rule tree walk the finished column. Doing it the other
// way round is what forced the old unconditional "flood everything under sea
// level" pass, which left every cave below y=63 underwater.
type interpCell struct {
	c00, d0, c01, d1 float64
	c10, c11         float64
}

func fillVanillaColumn(od *worldgen.OverworldDensity, aq *worldgen.Aquifer, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, beard *chunkBeardifier, grids []cornerGrid, interp []float64, out *[WorldHeight]uint16, wx, wz, lx, lz int) (top, worldSurface int) {
	cx0 := lx >> 2
	cx1 := cx0 + 1
	cz0 := lz >> 2
	cz1 := cz0 + 1
	fx := cellFX[lx&3]
	fz := cellFX[lz&3]

	nGrids := len(grids)
	var cellsBuf [16]interpCell
	var cells []interpCell
	if nGrids <= len(cellsBuf) {
		cells = cellsBuf[:nGrids]
	} else {
		cells = make([]interpCell, nGrids)
	}

	// Pre-seed the bottom X-interpolated edges for cy0 = 0; each cell carries
	// its top edges (c10, c11) into the next cell's bottom edges (c00, c01)
	// and hoists (c10-c00, c11-c01) out of the 8-step vertical loop, performing
	// bit-identical IEEE-754 operations to trilerp.
	for n := 0; n < nGrids; n++ {
		g := &grids[n]
		cells[n].c00 = lerpf(fx, g[cx0][cz0][0], g[cx1][cz0][0])
		cells[n].c01 = lerpf(fx, g[cx0][cz1][0], g[cx1][cz1][0])
	}

	interp = interp[:nGrids]
	ctx := worldgen.FunctionContext{X: float64(wx), Z: float64(wz)}.WithInterp(interp)
	top, worldSurface = -1, MinY-1

	for cy0 := 0; cy0 < cellsY; cy0++ {
		cy1 := cy0 + 1
		for n := range cells {
			g := &grids[n]
			c := &cells[n]
			c10 := lerpf(fx, g[cx0][cz0][cy1], g[cx1][cz0][cy1])
			c11 := lerpf(fx, g[cx0][cz1][cy1], g[cx1][cz1][cy1])
			c.c10 = c10
			c.c11 = c11
			c.d0 = c10 - c.c00
			c.d1 = c11 - c.c01
		}
		baseI := cy0 * cellHeight
		for ly := 0; ly < cellHeight; ly++ {
			fy := cellFY[ly]
			for n := range cells {
				c := &cells[n]
				v0 := c.c00 + fy*c.d0
				v1 := c.c01 + fy*c.d1
				interp[n] = v0 + fz*(v1-v0)
			}
			i := baseI + ly
			y := MinY + i
			ctx.Y = float64(y)
			density := od.Final.Compute(ctx)
			if beard != nil {
				density += beard.compute(wx, y, wz)
			}
			var state uint16
			var solid bool
			if aq != nil {
				if s, ok := aq.ComputeSubstance(wx, y, wz, density); ok {
					state = s
				} else {
					state = veinOrDefault(veins, ctx, wx, y, wz)
					solid = true
				}
			} else if density > 0 {
				state = veinOrDefault(veins, ctx, wx, y, wz)
				solid = true
			} else {
				state = fluidPicker(wx, y, wz).At(y)
			}
			out[i] = state
			if solid {
				top = i
			}
			if state != StateAir {
				worldSurface = y
			}
		}
		for n := range cells {
			c := &cells[n]
			c.c00 = c.c10
			c.c01 = c.c11
		}
	}

	return top, worldSurface
}

// classifyColumn returns the top solid index and whether that surface is
// plantable grassy land. It is recomputed after carving, because a column whose
// top block a ravine removed is no longer the column decoration was told about.
func classifyColumn(col *[WorldHeight]uint16) (top int, grass bool) {
	top = -1
	for i := WorldHeight - 1; i >= 0; i-- {
		if isStoneState(col[i]) {
			top = i
			break
		}
	}
	if top < 0 {
		return top, false
	}
	topY := MinY + top
	// Beach: a narrow band straddling the waterline. Dry columns well above sea
	// level stay grass; deep water floors become gravel, not sand.
	const beachBand = 3
	beach := topY >= SeaLevel-beachBand && topY <= SeaLevel+1
	deepWater := topY < SeaLevel-beachBand
	return top, !beach && !deepWater && topY >= SeaLevel
}

// steepAt is SurfaceRules.SteepMaterialCondition: true where the column's
// neighbours inside the chunk differ in height by four blocks or more. The
// neighbour indices are clamped to the chunk, as vanilla's are — the condition
// deliberately does not look at the chunk next door.
func steepAt(worldSurface *[16][16]int, lx, lz int) bool {
	north := max(lz-1, 0)
	south := min(lz+1, 15)
	if worldSurface[lx][south] >= worldSurface[lx][north]+4 {
		return true
	}
	west := max(lx-1, 0)
	east := min(lx+1, 15)
	return worldSurface[west][lz] >= worldSurface[east][lz]+4
}

// substance resolves one position to the block the terrain pass leaves behind,
// mirroring vanilla's MaterialRuleList: the aquifer answers first and, where it
// says the position is solid rock, the ore veinifier gets a turn before the
// default block is used. The second result says whether the position ended up
// solid, so the caller can track the top solid block without re-testing.
func substance(aq *worldgen.Aquifer, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, ctx worldgen.FunctionContext, x, y, z int, density float64) (state uint16, solid bool) {
	if aq == nil {
		// aquifers_enabled=false: Aquifer.createDisabled, the global fluid rule
		// with no cells and no barriers.
		if density > 0 {
			return veinOrDefault(veins, ctx, x, y, z), true
		}
		return fluidPicker(x, y, z).At(y), false
	}
	if s, ok := aq.ComputeSubstance(x, y, z, density); ok {
		return s, false
	}
	return veinOrDefault(veins, ctx, x, y, z), true
}

// veinOrDefault is the tail of the rule list: an ore vein if one reaches here,
// otherwise the settings' default block.
func veinOrDefault(veins *worldgen.OreVeinifier, ctx worldgen.FunctionContext, x, y, z int) uint16 {
	if veins != nil {
		if s, ok := veins.Calculate(ctx, x, y, z); ok {
			return s
		}
	}
	return StateStone
}

// applySurfaceRule walks the finished column from the top down, applying the
// rule tree to every default-block position, and mirrors SurfaceSystem's
// bookkeeping as it goes:
//
//   - air resets both the stone depth and the water height;
//   - a fluid records the height of the first (topmost) block of its run;
//   - stone carries a depth counted down from the top of its run, and a depth
//     counted up from the bottom, found by looking ahead to the next non-stone
//     block below.
//
// The rule only replaces the default block, so anything the aquifer placed —
// water in an ocean, lava in a deep pocket — survives untouched.
//
// One *rand.Rand is created per column (not per block) — bandlands/gradient
// consume from it sequentially, which is correct because vanilla seeds those
// per-column too. This avoids ~98k rand.New allocations per chunk.
func refreshColumnSurfaceHeight(col *[WorldHeight]uint16) (topSolid, worldSurf int) {
	topSolid, worldSurf = -1, MinY-1
	for i := WorldHeight - 1; i >= 0; i-- {
		s := col[i]
		if worldSurf == MinY-1 && s != StateAir {
			worldSurf = MinY + i
		}
		if topSolid == -1 && isStoneState(s) {
			topSolid = i
		}
		if worldSurf != MinY-1 && topSolid != -1 {
			break
		}
	}
	return topSolid, worldSurf
}

func applySurfaceRule(od *worldgen.OverworldDensity, rules *worldgen.SurfaceRuleSet, sctx *worldgen.SurfaceContext, out *[WorldHeight]uint16, wx, wz, lx, lz int, worldSurface *[16][16]int, biomeName string) bool {
	return applySurfaceRuleColumn(od, rules, sctx, out, wx, wz, lx, lz, worldSurface, biomeName, false)
}

func applySurfaceRuleColumn(od *worldgen.OverworldDensity, rules *worldgen.SurfaceRuleSet, sctx *worldgen.SurfaceContext, out *[WorldHeight]uint16, wx, wz, lx, lz int, worldSurface *[16][16]int, biomeName string, liveWorldSurface bool) bool {
	top := -1
	for i := WorldHeight - 1; i >= 0; i-- {
		if out[i] != StateAir {
			top = i
			break
		}
	}
	return applySurfaceRuleColumnFast(od, rules, sctx, out, wx, wz, lx, lz, worldSurface, biomeName, top, "", liveWorldSurface)
}

func applySurfaceRuleColumnFast(od *worldgen.OverworldDensity, rules *worldgen.SurfaceRuleSet, sctx *worldgen.SurfaceContext, out *[WorldHeight]uint16, wx, wz, lx, lz int, worldSurface *[16][16]int, biomeName string, top int, knownSurfaceBiome string, liveWorldSurface bool) bool {
	if top < 0 {
		return false
	}
	minY := MinY
	topY := minY + top + 1
	surfaceBiome := knownSurfaceBiome
	if surfaceBiome == "" {
		surfaceBiome = biomeName
		if sctx.BiomeGetter != nil {
			surfaceBiome = sctx.BiomeGetter.BiomeAt(wx, topY, wz)
		} else if sctx.BiomeFunc != nil {
			surfaceBiome = sctx.BiomeFunc(wx, topY, wz)
		}
	}
	changedHeight := false
	if surfaceBiome == "minecraft:eroded_badlands" && od.Surface != nil {
		if newTop, changed := od.Surface.ErodedBadlandsExtension(out[:], wx, wz, topY, minY); changed {
			top = newTop
			topY = minY + top + 1
			changedHeight = true
			if liveWorldSurface {
				worldSurface[lx][lz] = minY + top
			}
		}
	}
	// Column-constant surface quantities, refreshed once per column exactly as
	// SurfaceRules.Context.updateXZ does. The context itself is reused across
	// columns to avoid ~98k allocations per chunk; the fields that vary per
	// block are set inside the loop below.
	rules.BeginColumn(sctx, wx, wz)
	surfaceDepth := od.Surface.SurfaceDepth(wx, wz)
	sctx.SeaLevel = SeaLevel
	sctx.BiomeName = biomeName
	sctx.MinY = MinY
	sctx.SurfaceSecondary = od.Surface.SurfaceSecondary(wx, wz)
	sctx.SurfaceDepth = surfaceDepth
	sctx.MinSurfaceLevel = od.MinSurfaceLevelAt(wx, wz, surfaceDepth)
	sctx.Steep = steepAt(worldSurface, lx, lz)
	stoneDepthAbove := 0
	waterHeight := worldgen.NoWaterAbove
	nextCeilingStoneY := math.MaxInt
	for i := top; i >= 0; i-- {
		y := minY + i
		old := out[i]
		if old == StateAir {
			stoneDepthAbove = 0
			waterHeight = worldgen.NoWaterAbove
			continue
		}
		if isFluidState(old) {
			if waterHeight == worldgen.NoWaterAbove {
				waterHeight = y + 1
			}
			continue
		}
		if nextCeilingStoneY >= y {
			// Look ahead to the first non-stone block below; the scan runs one
			// past the world floor, which reads as air, so it always terminates.
			nextCeilingStoneY = worldgen.WayBelowMinY
			for j := i - 1; j >= -1; j-- {
				if j >= 0 && isStoneState(out[j]) {
					continue
				}
				nextCeilingStoneY = minY + j + 1
				break
			}
		}
		stoneDepthAbove++
		if old != StateStone {
			continue
		}
		sctx.Y = y
		sctx.StoneDepthAbove = stoneDepthAbove
		sctx.StoneDepthBelow = y - nextCeilingStoneY + 1
		sctx.WaterHeight = waterHeight
		// A matched rule places its block even when that block is air: the
		// frozen-ocean surface deliberately carves one away. Only "no rule
		// matched" leaves the default block alone.
		if state, ok := rules.Apply(sctx); ok {
			out[i] = state
			if i == top && !isStoneState(state) {
				changedHeight = true
			}
		}
	}
	if (surfaceBiome == "minecraft:frozen_ocean" || surfaceBiome == "minecraft:deep_frozen_ocean") && od.Surface != nil {
		od.Surface.FrozenOceanExtension(out[:], sctx.MinSurfaceLevel, surfaceBiome, wx, wz, topY, minY, SeaLevel)
		changedHeight = true
	}
	return changedHeight
}

// isFluidState reports whether a raw terrain block is a fluid (SurfaceSystem
// branches on getFluidState().isEmpty()). Only the aquifer's own fluids can
// appear here, since the rule pass runs before decoration.
func isFluidState(s uint16) bool { return s == StateWater || s == StateLava }

// isStoneState is SurfaceSystem.isStone: solid, non-fluid, non-air.
func isStoneState(s uint16) bool { return s != StateAir && !isFluidState(s) }

// fillLegacySurface is the biome-blind heuristic used when no surface rule set
// is available (parse failure). It dresses the stone the terrain and aquifer
// passes already laid down, leaving their air and fluids alone.
func fillLegacySurface(out *[WorldHeight]uint16, top int, rng chunkRand) {
	const beachBand = 3
	topY := MinY + top
	beach := top >= 0 && topY >= SeaLevel-beachBand && topY <= SeaLevel+1
	deepWater := top >= 0 && topY < SeaLevel-beachBand
	for i := 0; i < WorldHeight; i++ {
		y := MinY + i
		if !isStoneState(out[i]) {
			continue
		}
		switch {
		case y <= MinY:
			out[i] = StateBedrock
		case y <= MinY+4 && bedrockAt(&rng, y-MinY):
			out[i] = StateBedrock
		case beach && i > top-4:
			out[i] = StateSand
		case deepWater && i == top:
			out[i] = StateGravel
		case i == top && y >= SeaLevel:
			out[i] = StateGrass
		case i > top-4:
			out[i] = StateDirt
		}
	}
}

// bedrockAt reports whether the block d layers above the world floor should be
// bedrock, consuming one draw from rng. It mirrors the datapack's
// vertical_gradient(minecraft:bedrock_floor, above_bottom 0 → above_bottom 5):
// the probability ramps linearly from 1 at the floor to 0 five blocks up, and
// vanilla tests nextFloat() < probability.
//
// rng is a pointer so successive layers draw successive values. Taking it by
// value handed every layer the same number, which nested the layers into a
// prefix condition instead of scattering them. The ramp also used to run the
// wrong way — bedrock was likelier four blocks up than at the floor.
//
// Only fillLegacySurface calls this; the normal path lets the surface rule tree
// place the floor from the same datapack rule.
func bedrockAt(rng *chunkRand, d int) bool {
	if d <= 0 {
		return true
	}
	if d >= 5 {
		return false
	}
	return rng.nextFloat() < 1.0-float64(d)/5.0
}

// decorate is the legacy per-chunk decoration entry point: the hand-written ore
// scatter, then structures. It places no surface decoration — trees, springs,
// flora, desert features and rocks replay from the datapack in the region path
// (vegetation_patches.go, springs.go, block_blob.go). This generator exists to be
// compared against that one, so keeping a second copy of a feature here would only
// measure the wrong thing.
func decorate(c *Chunk, od *worldgen.OverworldDensity, cx, cz int32, seed int64, surfTop *[16][16]int, biomeName *[16][16]string) {
	placeVanillaOres(c, seed, cx, cz, biomeName)
	decorateNonOre(c, od, cx, cz, seed, surfTop, biomeName)
}

func decorateNonOre(c *Chunk, od *worldgen.OverworldDensity, cx, cz int32, seed int64, surfTop *[16][16]int, biomeName *[16][16]string) {
	// Place large structures like villages and strongholds
	worldgen.PlaceStructures(c, od, cx, cz, seed, surfTop, biomeName)
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// chunkRand is a tiny deterministic PRNG (SplitMix64) seeded per chunk.
type chunkRand struct{ s uint64 }

func newChunkRand(cx, cz int32, seed int64) chunkRand {
	h := uint64(seed)
	h ^= uint64(uint32(cx)) * 0x9E3779B97F4A7C15
	h ^= uint64(uint32(cz)) * 0xC2B2AE3D27D4EB4F
	return chunkRand{s: h | 1}
}

// newColumnRand seeds a deterministic PRNG from a column's world coordinates so
// each (x,z) gets a stable but independent stream (used for the random bedrock
// layer). Mixing in the world seed keeps worlds with the same terrain shape but
// different seeds distinct at the floor.
func newColumnRand(wx, wz, seed int) chunkRand {
	h := uint64(seed)
	h ^= uint64(uint32(wx)) * 0x9E3779B97F4A7C15
	h ^= uint64(uint32(wz)) * 0xC2B2AE3D27D4EB4F
	return chunkRand{s: h | 1}
}

func (r *chunkRand) next() uint32 {
	r.s += 0x9E3779B97F4A7C15
	z := r.s
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	z = z ^ (z >> 31)
	return uint32(z >> 32)
}

func (r *chunkRand) nextFloat() float64 {
	return float64(r.next()) / float64(1<<32)
}

// toRand returns a *rand.Rand seeded from this column's state, for surface
// rules (vertical_gradient/bandlands) that consume a stdlib-style RNG. It draws
// once to advance state so repeated calls differ within a column.
func (r *chunkRand) toRand() *rand.Rand {
	return rand.New(rand.NewSource(int64(r.next())))
}

func trilerp(c *cornerGrid, x0, y0, z0 int, fx, fy, fz float64) float64 {
	x1, y1, z1 := x0+1, y0+1, z0+1
	c00 := lerpf(fx, c[x0][z0][y0], c[x1][z0][y0])
	c10 := lerpf(fx, c[x0][z0][y1], c[x1][z0][y1])
	c01 := lerpf(fx, c[x0][z1][y0], c[x1][z1][y0])
	c11 := lerpf(fx, c[x0][z1][y1], c[x1][z1][y1])
	return lerpf(fz, lerpf(fy, c00, c10), lerpf(fy, c01, c11))
}

func lerpf(t, a, b float64) float64 { return a + t*(b-a) }
