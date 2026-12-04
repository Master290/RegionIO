package world

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"regionio/internal/registry"
	"regionio/internal/worldgen"
)

// Noise cell dimensions for The End (size_horizontal=2 -> 8 wide,
// size_vertical=1 -> 4 tall, min_y=0, height=128 -> 32 cells tall).
const (
	endMinY       = 0
	endHeight     = 128
	endCellWidth  = 8
	endCellHeight = 4
	endCellsXZ    = 16 / endCellWidth         // 2
	endCellsY     = endHeight / endCellHeight // 32
	endSections   = endHeight / 16            // 8
	endStartSec   = (endMinY - MinY) >> 4     // 4
)

// Exact IEEE-754 cell interpolation fractions (power-of-two denominators).
var (
	endCellFX = [endCellWidth]float64{0.0, 0.125, 0.25, 0.375, 0.5, 0.625, 0.75, 0.875}
	endCellFY = [endCellHeight]float64{0.0, 0.25, 0.5, 0.75}
)

// End biome registry IDs, initialized from the 26.1.2 biome registry.
var (
	BiomeEndHighlands    uint16 = 40
	BiomeEndMidlands     uint16 = 41
	BiomeSmallEndIslands uint16 = 42
	BiomeEndBarrens      uint16 = 43
)

func init() {
	if idx := registry.Index("minecraft:worldgen/biome", "minecraft:end_highlands"); idx >= 0 {
		BiomeEndHighlands = uint16(idx)
	}
	if idx := registry.Index("minecraft:worldgen/biome", "minecraft:end_midlands"); idx >= 0 {
		BiomeEndMidlands = uint16(idx)
	}
	if idx := registry.Index("minecraft:worldgen/biome", "minecraft:small_end_islands"); idx >= 0 {
		BiomeSmallEndIslands = uint16(idx)
	}
	if idx := registry.Index("minecraft:worldgen/biome", "minecraft:end_barrens"); idx >= 0 {
		BiomeEndBarrens = uint16(idx)
	}
}

// endCornerGrid is indexed as [ix][iz][iy] so vertical sampling keeps each
// (wx, wz) column contiguous across all 33 vertical corners.
type endCornerGrid [endCellsXZ + 1][endCellsXZ + 1][endCellsY + 1]float64

type endBlockIDs struct {
	endStone        uint16
	endStoneBricks  uint16
	purpurBlock     uint16
	purpurPillar    uint16
	endRod          uint16
	endGateway      uint16
	endPortal       uint16
	dragonEgg       uint16
	obsidian        uint16
	fire            uint16
	wallTorch       [4]uint16 // 0=north, 1=east, 2=south, 3=west
	chorusFlower    [6]uint16
	chorusPlant     [64]uint16 // bitmask: bit0=down, bit1=up, bit2=north, bit3=east, bit4=south, bit5=west
	ironBars        [16]uint16 // bitmask: bit0=north, bit1=south, bit2=west, bit3=east
	isChorusOrFlow  []bool     // O(1) lookup for chorus_plant or chorus_flower (excluding StateAir)
	isChorusConnect []bool     // O(1) lookup for end_stone, chorus_plant, or chorus_flower
}

var (
	endBlocksOnce sync.Once
	endBlocks     endBlockIDs
)

func loadEndBlocks() *endBlockIDs {
	endBlocksOnce.Do(func() {
		stateByIDOnce.Do(buildStateTable)
		def := func(name string, fallback uint16) uint16 {
			if id, ok := defaultByName[name]; ok {
				return id
			}
			return fallback
		}
		endBlocks.endStone = def("minecraft:end_stone", StateStone)
		endBlocks.endStoneBricks = def("minecraft:end_stone_bricks", endBlocks.endStone)
		endBlocks.purpurBlock = def("minecraft:purpur_block", endBlocks.endStone)
		endBlocks.purpurPillar = def("minecraft:purpur_pillar", endBlocks.endStone)
		endBlocks.endRod = def("minecraft:end_rod", StateAir)
		endBlocks.endGateway = def("minecraft:end_gateway", StateBedrock)
		endBlocks.endPortal = def("minecraft:end_portal", StateAir)
		endBlocks.dragonEgg = def("minecraft:dragon_egg", StateBedrock)
		endBlocks.obsidian = def("minecraft:obsidian", StateBedrock)
		endBlocks.fire = def("minecraft:fire", StateAir)

		defWallTorch := def("minecraft:wall_torch", StateAir)
		for i, dir := range [4]string{"north", "east", "south", "west"} {
			if id, ok := nameToStateID("minecraft:wall_torch", map[string]string{"facing": dir}); ok {
				endBlocks.wallTorch[i] = id
			} else {
				endBlocks.wallTorch[i] = defWallTorch
			}
		}

		defFlower := def("minecraft:chorus_flower", StateAir)
		for age := 0; age <= 5; age++ {
			if id, ok := nameToStateID("minecraft:chorus_flower", map[string]string{"age": strconv.Itoa(age)}); ok {
				endBlocks.chorusFlower[age] = id
			} else {
				endBlocks.chorusFlower[age] = defFlower
			}
		}

		defPlant := def("minecraft:chorus_plant", StateAir)
		boolStr := func(b bool) string {
			if b {
				return "true"
			}
			return "false"
		}
		for mask := 0; mask < 64; mask++ {
			props := map[string]string{
				"down":  boolStr(mask&1 != 0),
				"up":    boolStr(mask&2 != 0),
				"north": boolStr(mask&4 != 0),
				"east":  boolStr(mask&8 != 0),
				"south": boolStr(mask&16 != 0),
				"west":  boolStr(mask&32 != 0),
			}
			if id, ok := nameToStateID("minecraft:chorus_plant", props); ok {
				endBlocks.chorusPlant[mask] = id
			} else {
				endBlocks.chorusPlant[mask] = defPlant
			}
		}

		defBars := def("minecraft:iron_bars", StateAir)
		for mask := 0; mask < 16; mask++ {
			props := map[string]string{
				"north":       boolStr(mask&1 != 0),
				"south":       boolStr(mask&2 != 0),
				"west":        boolStr(mask&4 != 0),
				"east":        boolStr(mask&8 != 0),
				"waterlogged": "false",
			}
			if id, ok := nameToStateID("minecraft:iron_bars", props); ok {
				endBlocks.ironBars[mask] = id
			} else {
				endBlocks.ironBars[mask] = defBars
			}
		}

		endBlocks.isChorusOrFlow = make([]bool, totalBlockStates)
		endBlocks.isChorusConnect = make([]bool, totalBlockStates)
		if int(endBlocks.endStone) < totalBlockStates {
			endBlocks.isChorusConnect[endBlocks.endStone] = true
		}
		for _, id := range endBlocks.chorusPlant {
			if id != StateAir && int(id) < totalBlockStates {
				endBlocks.isChorusOrFlow[id] = true
				endBlocks.isChorusConnect[id] = true
			}
		}
		for _, id := range endBlocks.chorusFlower {
			if id != StateAir && int(id) < totalBlockStates {
				endBlocks.isChorusOrFlow[id] = true
				endBlocks.isChorusConnect[id] = true
			}
		}
	})
	return &endBlocks
}

var (
	defaultEndGenOnce sync.Once
	defaultEndGen     Generator
)

func endGeneratorInputs(seed int64) (*worldgen.OverworldDensity, *worldgen.StructureSets) {
	od, err := worldgen.LoadEndFinalDensity(seed)
	if err != nil {
		panic("world: loading end density: " + err.Error())
	}
	sets, _ := worldgen.LoadStructureSets()
	return od, sets
}

// NewEndGenerators constructs the canonical single-chunk and batch End
// generators for seed while sharing the immutable density and structure
// placement tables.
func NewEndGenerators(seed int64) (Generator, BatchGenerator) {
	od, sets := endGeneratorInputs(seed)
	gen := func(cx, cz int32) *Chunk {
		return generateEndChunk(od, sets, seed, cx, cz)
	}
	batch := func(targetX, targetZ int32) (map[[2]int32]*Chunk, error) {
		return buildParallel3x3Batch(targetX, targetZ, gen), nil
	}
	return gen, batch
}

// NewEndBatchGenerator returns the 3x3 batch generator for The End.
func NewEndBatchGenerator(seed int64) BatchGenerator {
	_, batch := NewEndGenerators(seed)
	return batch
}

func generateEndChunk(od *worldgen.OverworldDensity, sets *worldgen.StructureSets, seed int64, cx, cz int32) *Chunk {
	c, chunkBiome := generateEndBaseTerrainFast(od, cx, cz)
	decorateEndWithBiome(c, od, sets, cx, cz, seed, chunkBiome)
	return c
}

type endGenScratch struct {
	grids []endCornerGrid
}

var endGenScratchPool = sync.Pool{
	New: func() any {
		return &endGenScratch{}
	},
}

func acquireEndScratch(nGrids int) *endGenScratch {
	s := endGenScratchPool.Get().(*endGenScratch)
	if cap(s.grids) < nGrids {
		s.grids = make([]endCornerGrid, nGrids)
	} else {
		s.grids = s.grids[:nGrids]
	}
	return s
}

func releaseEndScratch(s *endGenScratch) {
	if s != nil {
		endGenScratchPool.Put(s)
	}
}

// generateEndBaseTerrain builds the noise and surface terrain for End chunk (cx, cz).
func generateEndBaseTerrain(od *worldgen.OverworldDensity, _ int64, cx, cz int32) baseTerrain {
	c, chunkBiome := generateEndBaseTerrainFast(od, cx, cz)
	biomeName := new([16][16]string)
	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			biomeName[lx][lz] = chunkBiome
		}
	}
	return baseTerrain{
		c:         c,
		biomeName: biomeName,
	}
}

// endDensityUpperBound returns an unconditional mathematical upper bound on
// The End's interpolated density at height y for a column with end_islands
// value `island`. Since BlendedNoise (16 octaves of ImprovedNoise with
// |NoiseY| <= 2.0, scaled by 1/(512*128)) is strictly < 2.0, any (island, y)
// with endDensityUpperBound(island, y) <= 0 is guaranteed to have negative
// density without evaluating BlendedNoise.
func endDensityUpperBound(island float64, y int) float64 {
	if y <= 4 {
		return -0.234375
	}
	botGrad := 1.0
	if y < 32 {
		botGrad = float64(y-4) / 28.0
	}
	topGrad := 1.0
	if y > 56 {
		topGrad = float64(312-y) / 256.0
	}
	return -0.234375 + botGrad*(-23.203125+topGrad*(25.4375+island))
}

// isStandardEndDensity reports whether od is the standard vanilla End noise
// router (min_y=0, height=128, sea_level=0, non-nil Erosion, and
// Final == Squeeze(0.64 * interp[0])).
func isStandardEndDensity(od *worldgen.OverworldDensity) bool {
	return od != nil && od.MinY == endMinY && od.Height == endHeight &&
		od.SeaLevel == 0 && od.Erosion != nil && isStandardSqueeze64Final(od)
}

// endActiveIYRange returns the inclusive [minIY, maxIY] range of vertical
// noise corner indices (within [2..endCellsY]) where density can possibly
// exceed 0 given the maximum end_islands value across the queried corners.
func endActiveIYRange(maxIsland float64) (minIY, maxIY int) {
	minIY = endCellsY + 1
	maxIY = -1
	for iy := 2; iy <= endCellsY; iy++ {
		if endDensityUpperBound(maxIsland, endMinY+iy*endCellHeight) > 0 {
			if iy < minIY {
				minIY = iy
			}
			maxIY = iy
		}
	}
	return minIY, maxIY
}

func generateEndBaseTerrainFast(od *worldgen.OverworldDensity, cx, cz int32) (*Chunk, string) {
	eb := loadEndBlocks()
	// EndBiomeAt depends only on chunk coordinates (quartX>>2 == cx, quartZ>>2 == cz),
	// so every quart cell in chunk (cx, cz) shares one uniform biome.
	chunkBiome := worldgen.EndBiomeAt(od.Erosion, int(cx)*4, 0, int(cz)*4)
	firstBiomeID := biomeID(chunkBiome)
	c := NewDimensionChunk(cx, cz, firstBiomeID, EndDimensionType)
	baseX, baseZ := int(cx)*16, int(cz)*16

	nInterp := len(od.Interpolated)
	scratch := acquireEndScratch(nInterp)
	defer releaseEndScratch(scratch)
	grids := scratch.grids

	if isStandardEndDensity(od) {
		g := &grids[0]
		inner := od.Interpolated[0].Inner
		// Compute per-corner end_islands value once (9 cheap cached lookups)
		// to tighten the active vertical corner range [minIY..maxIY].
		maxIsland := math.Inf(-1)
		for ix := 0; ix <= endCellsXZ; ix++ {
			wx := float64(baseX + ix*endCellWidth)
			for iz := 0; iz <= endCellsXZ; iz++ {
				isl := od.Erosion.Compute(worldgen.FunctionContext{X: wx, Z: float64(baseZ + iz*endCellWidth)})
				if isl > maxIsland {
					maxIsland = isl
				}
			}
		}
		minIY, maxIY := endActiveIYRange(maxIsland)
		if maxIY < minIY {
			// Every vertical level is strictly negative -> entire chunk is air.
			return c, chunkBiome
		}

		// Fill inactive levels with strictly negative sentinel values (-0.234375 for y<=4,
		// -1.0 outside [minIY..maxIY]); boundary levels minIY-1 and maxIY+1 are evaluated
		// lazily below only if a corner at minIY or maxIY is positive.
		const cornerCols = (endCellsXZ + 1) * (endCellsXZ + 1) // 9
		sampleEndCol := func(ix, iz int) {
			wx := float64(baseX + ix*endCellWidth)
			wz := float64(baseZ + iz*endCellWidth)
			col := &g[ix][iz]
			col[0] = -0.234375
			col[1] = -0.234375
			for iy := 2; iy < minIY; iy++ {
				col[iy] = -1.0
			}
			for iy := minIY; iy <= maxIY; iy++ {
				col[iy] = inner.Compute(worldgen.FunctionContext{
					X: wx, Y: float64(endMinY + iy*endCellHeight), Z: wz,
				})
			}
			for iy := maxIY + 1; iy <= endCellsY; iy++ {
				col[iy] = -1.0
			}
		}
		cornerWorkers := genParallelWorkers(cornerCols)
		if cornerWorkers == 1 {
			for ix := 0; ix <= endCellsXZ; ix++ {
				for iz := 0; iz <= endCellsXZ; iz++ {
					sampleEndCol(ix, iz)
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
					sampleEndCol(col/(endCellsXZ+1), col%(endCellsXZ+1))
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

		// If any corner on the lower/upper active boundary is positive, compute the
		// adjacent negative boundary plane so trilinear interpolation in straddling
		// cells is 100.000% bit-identical.
		needBelow := false
		needAbove := false
		for ix := 0; ix <= endCellsXZ; ix++ {
			for iz := 0; iz <= endCellsXZ; iz++ {
				if g[ix][iz][minIY] > 0 {
					needBelow = true
				}
				if g[ix][iz][maxIY] > 0 {
					needAbove = true
				}
			}
		}
		if needBelow && minIY-1 >= 2 {
			iy := minIY - 1
			wy := float64(endMinY + iy*endCellHeight)
			for ix := 0; ix <= endCellsXZ; ix++ {
				wx := float64(baseX + ix*endCellWidth)
				for iz := 0; iz <= endCellsXZ; iz++ {
					g[ix][iz][iy] = inner.Compute(worldgen.FunctionContext{X: wx, Y: wy, Z: float64(baseZ + iz*endCellWidth)})
				}
			}
		}
		if needAbove && maxIY+1 <= endCellsY {
			iy := maxIY + 1
			wy := float64(endMinY + iy*endCellHeight)
			for ix := 0; ix <= endCellsXZ; ix++ {
				wx := float64(baseX + ix*endCellWidth)
				for iz := 0; iz <= endCellsXZ; iz++ {
					g[ix][iz][iy] = inner.Compute(worldgen.FunctionContext{X: wx, Y: wy, Z: float64(baseZ + iz*endCellWidth)})
				}
			}
		}

		fillEndSectionsFast(c, g, eb.endStone)
		return c, chunkBiome
	}

	// Generic path for custom End density graphs.
	const cornerCols = (endCellsXZ + 1) * (endCellsXZ + 1) // 9
	cornerWorkers := genParallelWorkers(cornerCols)
	if cornerWorkers == 1 {
		for ix := 0; ix <= endCellsXZ; ix++ {
			wx := float64(baseX + ix*endCellWidth)
			for iz := 0; iz <= endCellsXZ; iz++ {
				wz := float64(baseZ + iz*endCellWidth)
				for iy := 0; iy <= endCellsY; iy++ {
					ctx := worldgen.FunctionContext{X: wx, Y: float64(endMinY + iy*endCellHeight), Z: wz}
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
				ix := col / (endCellsXZ + 1)
				iz := col % (endCellsXZ + 1)
				wx := float64(baseX + ix*endCellWidth)
				wz := float64(baseZ + iz*endCellWidth)
				for iy := 0; iy <= endCellsY; iy++ {
					ctx := worldgen.FunctionContext{X: wx, Y: float64(endMinY + iy*endCellHeight), Z: wz}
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

	if isStandardSqueeze64Final(od) {
		fillEndSectionsFast(c, &grids[0], eb.endStone)
		return c, chunkBiome
	}

	// Generic fallback for any custom End density graph.
	var interpBuf [4]float64
	var interp []float64
	if nInterp <= len(interpBuf) {
		interp = interpBuf[:nInterp]
	} else {
		interp = make([]float64, nInterp)
	}
	for lx := 0; lx < 16; lx++ {
		for lz := 0; lz < 16; lz++ {
			fillEndChunkColumn(c, od, grids, interp, baseX+lx, baseZ+lz, lx, lz, eb.endStone)
		}
	}
	return c, chunkBiome
}

// fillEndSectionsFast populates the End chunk's 8 vertical sections (y = 0..127)
// directly in section-major, cell-by-cell order using bit-identical trilinear
// interpolation and Squeeze(0.64 * v) evaluation. Cells whose 8 corners are all
// <= 0 (the vast majority in void ring and outer islands) or all > 1e-300 are
// handled without per-block interpolation.
func fillEndSectionsFast(c *Chunk, g *endCornerGrid, endStone uint16) {
	for off := 0; off < endSections; off++ {
		si := endStartSec + off
		var sec *[sectionVol]uint16
		for cx0 := 0; cx0 < endCellsXZ; cx0++ {
			cx1 := cx0 + 1
			baseLX := cx0 * endCellWidth
			for cz0 := 0; cz0 < endCellsXZ; cz0++ {
				cz1 := cz0 + 1
				baseLZ := cz0 * endCellWidth
				for cyOff := 0; cyOff < 4; cyOff++ {
					cy0 := off*4 + cyOff
					cy1 := cy0 + 1
					v000 := g[cx0][cz0][cy0]
					v100 := g[cx1][cz0][cy0]
					v001 := g[cx0][cz1][cy0]
					v101 := g[cx1][cz1][cy0]
					v010 := g[cx0][cz0][cy1]
					v110 := g[cx1][cz0][cy1]
					v011 := g[cx0][cz1][cy1]
					v111 := g[cx1][cz1][cy1]

					// All 8 corners <= 0 -> convex combination <= 0 -> all 256 blocks air.
					if v000 <= 0 && v100 <= 0 && v001 <= 0 && v101 <= 0 &&
						v010 <= 0 && v110 <= 0 && v011 <= 0 && v111 <= 0 {
						continue
					}

					secBaseLY := cyOff * endCellHeight
					// All 8 corners strictly positive -> all 256 blocks solid end_stone.
					if v000 > 1e-300 && v100 > 1e-300 && v001 > 1e-300 && v101 > 1e-300 &&
						v010 > 1e-300 && v110 > 1e-300 && v011 > 1e-300 && v111 > 1e-300 {
						if sec == nil {
							sec = new([sectionVol]uint16)
							c.sections[si] = sec
						}
						for dly := 0; dly < endCellHeight; dly++ {
							yOff := (secBaseLY + dly) << 8
							for dlz := 0; dlz < endCellWidth; dlz++ {
								yzOff := yOff | ((baseLZ + dlz) << 4)
								for dlx := 0; dlx < endCellWidth; dlx++ {
									sec[yzOff|(baseLX+dlx)] = endStone
								}
							}
						}
						continue
					}

					// Straddling cell: hoist X-lerp to outer dlx loop and Y-lerp to dly loop.
					for dlx := 0; dlx < endCellWidth; dlx++ {
						fx := endCellFX[dlx]
						c00 := lerpf(fx, v000, v100)
						c10 := lerpf(fx, v010, v110)
						c01 := lerpf(fx, v001, v101)
						c11 := lerpf(fx, v011, v111)
						if c00 <= 0 && c10 <= 0 && c01 <= 0 && c11 <= 0 {
							continue
						}
						d0 := c10 - c00
						d1 := c11 - c01
						lx := baseLX + dlx
						for dly := 0; dly < endCellHeight; dly++ {
							fy := endCellFY[dly]
							w0 := c00 + fy*d0
							w1 := c01 + fy*d1
							if w0 <= 0 && w1 <= 0 {
								continue
							}
							dw := w1 - w0
							yOff := (secBaseLY + dly) << 8
							for dlz := 0; dlz < endCellWidth; dlz++ {
								if squeeze64(w0+endCellFX[dlz]*dw) > 0 {
									if sec == nil {
										sec = new([sectionVol]uint16)
										c.sections[si] = sec
									}
									sec[yOff|((baseLZ+dlz)<<4)|lx] = endStone
								}
							}
						}
					}
				}
			}
		}
	}
}

func fillEndChunkColumn(c *Chunk, od *worldgen.OverworldDensity, grids []endCornerGrid, interp []float64, wx, wz, lx, lz int, endStone uint16) {
	cx0 := lx >> 3
	cz0 := lz >> 3
	fx := endCellFX[lx&7]
	fz := endCellFX[lz&7]

	for y := 0; y < endHeight; y++ {
		cy0 := y >> 2
		fy := endCellFY[y&3]
		for n := range grids {
			interp[n] = trilerpEnd(&grids[n], cx0, cy0, cz0, fx, fy, fz)
		}
		ctx := worldgen.FunctionContext{X: float64(wx), Y: float64(y), Z: float64(wz)}.WithInterp(interp)
		if od.Final.Compute(ctx) > 0 {
			c.setBlockRaw(lx, y, lz, endStone)
		}
	}
}

func trilerpEnd(c *endCornerGrid, x0, y0, z0 int, fx, fy, fz float64) float64 {
	x1, y1, z1 := x0+1, y0+1, z0+1
	c00 := lerpf(fx, c[x0][z0][y0], c[x1][z0][y0])
	c10 := lerpf(fx, c[x0][z0][y1], c[x1][z0][y1])
	c01 := lerpf(fx, c[x0][z1][y0], c[x1][z1][y0])
	c11 := lerpf(fx, c[x0][z1][y1], c[x1][z1][y1])
	return lerpf(fz, lerpf(fy, c00, c10), lerpf(fy, c01, c11))
}

func endZoomedBiomeAt(od *worldgen.OverworldDensity, zoomSeed int64, x, y, z int) string {
	qx, qy, qz := zoomQuart(zoomSeed, x, y, z)
	return worldgen.EndBiomeAt(od.Erosion, qx, qy, qz)
}

// EndFirstOccupiedHeight returns the WORLD_SURFACE_WG firstOccupiedHeight
// (top solid Y, or -1 if column is empty) at world coordinates (wx, wz)
// using The End's noise router. Used by EndCityStructure.
func EndFirstOccupiedHeight(od *worldgen.OverworldDensity, wx, wz int) int {
	cellX := wx >> 3
	cellZ := wz >> 3
	cwx0 := float64(cellX * endCellWidth)
	cwx1 := float64((cellX + 1) * endCellWidth)
	cwz0 := float64(cellZ * endCellWidth)
	cwz1 := float64((cellZ + 1) * endCellWidth)
	fx := endCellFX[wx&7]
	fz := endCellFX[wz&7]

	if isStandardEndDensity(od) {
		inner := od.Interpolated[0].Inner
		i00 := od.Erosion.Compute(worldgen.FunctionContext{X: cwx0, Z: cwz0})
		i10 := od.Erosion.Compute(worldgen.FunctionContext{X: cwx1, Z: cwz0})
		i01 := od.Erosion.Compute(worldgen.FunctionContext{X: cwx0, Z: cwz1})
		i11 := od.Erosion.Compute(worldgen.FunctionContext{X: cwx1, Z: cwz1})
		maxIsl := max(max(i00, i10), max(i01, i11))
		minIY, maxIY := endActiveIYRange(maxIsl)
		if maxIY < minIY {
			return endMinY - 1
		}
		evalLevel := func(iy int) (float64, float64) {
			if iy <= 1 {
				return -0.234375, -0.234375
			}
			wy := float64(endMinY + iy*endCellHeight)
			v00 := inner.Compute(worldgen.FunctionContext{X: cwx0, Y: wy, Z: cwz0})
			v10 := inner.Compute(worldgen.FunctionContext{X: cwx1, Y: wy, Z: cwz0})
			v01 := inner.Compute(worldgen.FunctionContext{X: cwx0, Y: wy, Z: cwz1})
			v11 := inner.Compute(worldgen.FunctionContext{X: cwx1, Y: wy, Z: cwz1})
			return lerpf(fx, v00, v10), lerpf(fx, v01, v11)
		}
		// Start at maxIY: only evaluate maxIY+1 if maxIY itself has a positive corner.
		c00, c01 := evalLevel(maxIY)
		if (c00 > 0 || c01 > 0) && maxIY+1 <= endCellsY {
			c10, c11 := evalLevel(maxIY + 1)
			d0 := c10 - c00
			d1 := c11 - c01
			baseY := maxIY * endCellHeight
			for dly := endCellHeight - 1; dly >= 0; dly-- {
				fy := endCellFY[dly]
				w0 := c00 + fy*d0
				w1 := c01 + fy*d1
				if squeeze64(w0+fz*(w1-w0)) > 0 {
					return baseY + dly
				}
			}
		}
		c10, c11 := c00, c01
		stopCY := minIY - 1
		if stopCY < 1 {
			stopCY = 1
		}
		for cy0 := maxIY - 1; cy0 >= stopCY; cy0-- {
			if cy0 == minIY-1 && c10 <= 0 && c11 <= 0 {
				break
			}
			c00, c01 = evalLevel(cy0)
			if !(c00 <= 0 && c10 <= 0 && c01 <= 0 && c11 <= 0) {
				d0 := c10 - c00
				d1 := c11 - c01
				baseY := cy0 * endCellHeight
				for dly := endCellHeight - 1; dly >= 0; dly-- {
					fy := endCellFY[dly]
					w0 := c00 + fy*d0
					w1 := c01 + fy*d1
					if squeeze64(w0+fz*(w1-w0)) > 0 {
						return baseY + dly
					}
				}
			}
			c10, c11 = c00, c01
		}
		return endMinY - 1
	}

	if isStandardSqueeze64Final(od) {
		inner := od.Interpolated[0].Inner
		evalLevel := func(iy int) (float64, float64) {
			wy := float64(endMinY + iy*endCellHeight)
			v00 := inner.Compute(worldgen.FunctionContext{X: cwx0, Y: wy, Z: cwz0})
			v10 := inner.Compute(worldgen.FunctionContext{X: cwx1, Y: wy, Z: cwz0})
			v01 := inner.Compute(worldgen.FunctionContext{X: cwx0, Y: wy, Z: cwz1})
			v11 := inner.Compute(worldgen.FunctionContext{X: cwx1, Y: wy, Z: cwz1})
			return lerpf(fx, v00, v10), lerpf(fx, v01, v11)
		}
		// Walk top-down lazily so land columns stop as soon as the surface is found
		// without evaluating lower noise levels.
		c10, c11 := evalLevel(endCellsY)
		for cy0 := endCellsY - 1; cy0 >= 0; cy0-- {
			c00, c01 := evalLevel(cy0)
			if !(c00 <= 0 && c10 <= 0 && c01 <= 0 && c11 <= 0) {
				d0 := c10 - c00
				d1 := c11 - c01
				baseY := cy0 * endCellHeight
				for dly := endCellHeight - 1; dly >= 0; dly-- {
					fy := endCellFY[dly]
					w0 := c00 + fy*d0
					w1 := c01 + fy*d1
					if squeeze64(w0+fz*(w1-w0)) > 0 {
						return baseY + dly
					}
				}
			}
			c10, c11 = c00, c01
		}
		return endMinY - 1
	}

	// Generic fallback for any custom End density graph.
	nInterp := len(od.Interpolated)
	var interpBuf [4]float64
	var interp []float64
	if nInterp <= len(interpBuf) {
		interp = interpBuf[:nInterp]
	} else {
		interp = make([]float64, nInterp)
	}
	var c10Buf, c11Buf, c00Buf, c01Buf [4]float64
	c10, c11, c00, c01 := c10Buf[:0], c11Buf[:0], c00Buf[:0], c01Buf[:0]
	if nInterp <= 4 {
		c10, c11, c00, c01 = c10Buf[:nInterp], c11Buf[:nInterp], c00Buf[:nInterp], c01Buf[:nInterp]
	} else {
		c10 = make([]float64, nInterp)
		c11 = make([]float64, nInterp)
		c00 = make([]float64, nInterp)
		c01 = make([]float64, nInterp)
	}
	evalGenericLevel := func(iy int, dst0, dst1 []float64) {
		wy := float64(endMinY + iy*endCellHeight)
		ctx00 := worldgen.FunctionContext{X: cwx0, Y: wy, Z: cwz0}
		ctx10 := worldgen.FunctionContext{X: cwx1, Y: wy, Z: cwz0}
		ctx01 := worldgen.FunctionContext{X: cwx0, Y: wy, Z: cwz1}
		ctx11 := worldgen.FunctionContext{X: cwx1, Y: wy, Z: cwz1}
		for n, node := range od.Interpolated {
			dst0[n] = lerpf(fx, node.Inner.Compute(ctx00), node.Inner.Compute(ctx10))
			dst1[n] = lerpf(fx, node.Inner.Compute(ctx01), node.Inner.Compute(ctx11))
		}
	}
	evalGenericLevel(endCellsY, c10, c11)
	ctx := worldgen.FunctionContext{X: float64(wx), Z: float64(wz)}.WithInterp(interp)
	for cy0 := endCellsY - 1; cy0 >= 0; cy0-- {
		evalGenericLevel(cy0, c00, c01)
		baseY := cy0 * endCellHeight
		for dly := endCellHeight - 1; dly >= 0; dly-- {
			fy := endCellFY[dly]
			for n := 0; n < nInterp; n++ {
				w0 := c00[n] + fy*(c10[n]-c00[n])
				w1 := c01[n] + fy*(c11[n]-c01[n])
				interp[n] = w0 + fz*(w1-w0)
			}
			ctx.Y = float64(baseY + dly)
			if od.Final.Compute(ctx) > 0 {
				return baseY + dly
			}
		}
		copy(c10, c00)
		copy(c11, c01)
	}
	return endMinY - 1
}

// ---- End Features ----------------------------------------------------------

func getEndBlock(c *Chunk, x, y, z int) uint16 {
	if y < endMinY || y >= EndDimensionType.Height {
		return StateAir
	}
	lx, lz := x-int(c.X)*16, z-int(c.Z)*16
	if lx < 0 || lx > 15 || lz < 0 || lz > 15 {
		return StateAir
	}
	return c.GetBlock(lx, y, lz)
}

func setEndBlock(c *Chunk, x, y, z int, state uint16) {
	if y < endMinY || y >= EndDimensionType.Height {
		return
	}
	lx, lz := x-int(c.X)*16, z-int(c.Z)*16
	if lx < 0 || lx > 15 || lz < 0 || lz > 15 {
		return
	}
	c.setBlockRaw(lx, y, lz, state)
}

// PlaceEndIsland ports EndIslandFeature.place (26.1.2).
func PlaceEndIsland(c *Chunk, ox, oy, oz int, r worldgen.RandomSource) bool {
	eb := loadEndBlocks()
	f := float32(r.NextIntN(3)) + 4.0
	for yOff := 0; f > 0.5; yOff-- {
		minI := int(math.Floor(float64(-f)))
		maxI := int(math.Ceil(float64(f)))
		limit := (f + 1.0) * (f + 1.0)
		for ix := minI; ix <= maxI; ix++ {
			for iz := minI; iz <= maxI; iz++ {
				if float32(ix*ix+iz*iz) <= limit {
					setEndBlock(c, ox+ix, oy+yOff, oz+iz, eb.endStone)
				}
			}
		}
		f -= float32(r.NextIntN(2)) + 0.5
	}
	return true
}

// EndSpike describes one of the 10 obsidian pillars on the main End island.
type EndSpike struct {
	CenterX int
	CenterZ int
	Radius  int
	Height  int
	Guarded bool
}

// EndSpikesForSeed ports SpikeFeature.getSpikesForLevel (26.1.2).
func EndSpikesForSeed(seed int64) [10]EndSpike {
	r0 := worldgen.NewLegacy(seed)
	spikeSeed := r0.NextLong() & 65535
	sizes := [10]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	r := worldgen.NewLegacy(spikeSeed)
	for i := 10; i > 1; i-- {
		j := int(r.NextIntN(int32(i)))
		sizes[i-1], sizes[j] = sizes[j], sizes[i-1]
	}
	var out [10]EndSpike
	for i := 0; i < 10; i++ {
		angle := 2.0 * (-math.Pi + (math.Pi/10.0)*float64(i))
		cx := int(math.Floor(42.0 * math.Cos(angle)))
		cz := int(math.Floor(42.0 * math.Sin(angle)))
		l := sizes[i]
		out[i] = EndSpike{
			CenterX: cx,
			CenterZ: cz,
			Radius:  2 + l/3,
			Height:  76 + l*3,
			Guarded: l == 1 || l == 2,
		}
	}
	return out
}

// PlaceEndSpikes places all obsidian spikes from EndSpikesForSeed(seed) whose
// horizontal footprint intersects chunk c.
func PlaceEndSpikes(c *Chunk, seed int64) {
	minX, maxX := int(c.X)*16, int(c.X)*16+15
	minZ, maxZ := int(c.Z)*16, int(c.Z)*16+15
	// All 10 spikes lie on the radius-42 ring with radius <= 5 (footprint within [-47..47]).
	if minX > 47 || maxX < -47 || minZ > 47 || maxZ < -47 {
		return
	}
	eb := loadEndBlocks()
	spikes := EndSpikesForSeed(seed)
	for _, s := range spikes {
		ext := max(s.Radius, 2)
		if s.CenterX+ext < minX || s.CenterX-ext > maxX || s.CenterZ+ext < minZ || s.CenterZ-ext > maxZ {
			continue
		}
		rSq := s.Radius*s.Radius + 1
		for y := 0; y <= s.Height+10; y++ {
			for x := s.CenterX - s.Radius; x <= s.CenterX+s.Radius; x++ {
				for z := s.CenterZ - s.Radius; z <= s.CenterZ+s.Radius; z++ {
					dx := x - s.CenterX
					dz := z - s.CenterZ
					if dx*dx+dz*dz <= rSq && y < s.Height {
						setEndBlock(c, x, y, z, eb.obsidian)
					} else if y > 65 {
						setEndBlock(c, x, y, z, StateAir)
					}
				}
			}
		}
		if s.Guarded {
			for dx := -2; dx <= 2; dx++ {
				for dz := -2; dz <= 2; dz++ {
					edgeX := dx == -2 || dx == 2
					edgeZ := dz == -2 || dz == 2
					for dy := 0; dy <= 3; dy++ {
						top := dy == 3
						if edgeX || edgeZ || top {
							connNS := edgeX || top
							connWE := edgeZ || top
							mask := 0
							if connNS && dz != -2 {
								mask |= 1 // north
							}
							if connNS && dz != 2 {
								mask |= 2 // south
							}
							if connWE && dx != -2 {
								mask |= 4 // west
							}
							if connWE && dx != 2 {
								mask |= 8 // east
							}
							setEndBlock(c, s.CenterX+dx, s.Height+dy, s.CenterZ+dz, eb.ironBars[mask])
						}
					}
				}
			}
		}
		setEndBlock(c, s.CenterX, s.Height, s.CenterZ, StateBedrock)
		setEndBlock(c, s.CenterX, s.Height+1, s.CenterZ, eb.fire)
		if s.CenterX >= minX && s.CenterX <= maxX && s.CenterZ >= minZ && s.CenterZ <= maxZ {
			c.AddStructureEntity(StructureEntity{
				ID:                  "minecraft:end_crystal",
				X:                   float64(s.CenterX) + 0.5,
				Y:                   float64(s.Height + 1),
				Z:                   float64(s.CenterZ) + 0.5,
				BlockX:              s.CenterX,
				BlockY:              s.Height + 1,
				BlockZ:              s.CenterZ,
				PersistenceRequired: true,
			})
		}
	}
}

// PlaceEndPlatform ports EndPlatformFeature.createEndPlatform (26.1.2) centered
// at (100, 49, 0): 5x5 obsidian at y=48 and air at y=49..51.
func PlaceEndPlatform(c *Chunk) {
	eb := loadEndBlocks()
	minX, maxX := int(c.X)*16, int(c.X)*16+15
	minZ, maxZ := int(c.Z)*16, int(c.Z)*16+15
	if 102 < minX || 98 > maxX || 2 < minZ || -2 > maxZ {
		return
	}
	for dz := -2; dz <= 2; dz++ {
		for dx := -2; dx <= 2; dx++ {
			for dy := -1; dy < 3; dy++ {
				wx, wy, wz := 100+dx, 49+dy, 0+dz
				if dy == -1 {
					setEndBlock(c, wx, wy, wz, eb.obsidian)
				} else {
					setEndBlock(c, wx, wy, wz, StateAir)
				}
			}
		}
	}
}

// EndSpawnPointPos is Vanilla's ServerLevel.END_SPAWN_POINT (100, 50, 0), used
// as the exact return target for natural outer-island End gateways.
var EndSpawnPointPos = [3]int{100, 50, 0}

// NewEndGatewayBlockEntity constructs a StructureBlockEntity for a
// minecraft:end_gateway block at (x, y, z) with optional exit target and
// exact-teleport flag encoded in KeyItem/NormalConfig so it round-trips through Anvil NBT.
func NewEndGatewayBlockEntity(x, y, z int, exitPortal *[3]int, exact bool) StructureBlockEntity {
	var cfg string
	if exitPortal != nil {
		mode := "approx"
		if exact {
			mode = "exact"
		}
		cfg = fmt.Sprintf("minecraft:%d,%d,%d:%s", exitPortal[0], exitPortal[1], exitPortal[2], mode)
	}
	return StructureBlockEntity{
		ID:           "minecraft:end_gateway",
		X:            x,
		Y:            y,
		Z:            z,
		NormalConfig: cfg,
		KeyItem:      cfg,
	}
}

// ParseEndGatewayBlockEntity decodes the exit portal coordinates and
// exact-teleport flag from an End gateway StructureBlockEntity.
func ParseEndGatewayBlockEntity(be StructureBlockEntity) (exitPortal [3]int, exact bool, hasExit bool) {
	rawCfg := be.KeyItem
	if rawCfg == "" {
		rawCfg = be.NormalConfig
	}
	if be.ID != "minecraft:end_gateway" || rawCfg == "" {
		return [3]int{}, false, false
	}
	raw := strings.TrimPrefix(rawCfg, "minecraft:")
	parts := strings.SplitN(raw, ":", 2)
	coords := strings.Split(parts[0], ",")
	if len(coords) != 3 {
		return [3]int{}, false, false
	}
	x, errX := strconv.Atoi(coords[0])
	y, errY := strconv.Atoi(coords[1])
	z, errZ := strconv.Atoi(coords[2])
	if errX != nil || errY != nil || errZ != nil {
		return [3]int{}, false, false
	}
	if len(parts) == 2 && parts[1] == "exact" {
		exact = true
	}
	return [3]int{x, y, z}, exact, true
}

// PlaceEndGateway ports EndGatewayFeature.place (26.1.2) using the default
// return gateway exit configuration (ServerLevel.END_SPAWN_POINT = (100, 50, 0), exact=true).
func PlaceEndGateway(c *Chunk, ox, oy, oz int) bool {
	return PlaceEndGatewayWithConfig(c, ox, oy, oz, &EndSpawnPointPos, true)
}

// PlaceEndGatewayWithConfig ports EndGatewayFeature.place (26.1.2) with an
// explicit exit portal target and exact-teleport flag.
func PlaceEndGatewayWithConfig(c *Chunk, ox, oy, oz int, exitPortal *[3]int, exact bool) bool {
	eb := loadEndBlocks()
	minX, maxX := int(c.X)*16, int(c.X)*16+15
	minZ, maxZ := int(c.Z)*16, int(c.Z)*16+15
	if ox+1 < minX || ox-1 > maxX || oz+1 < minZ || oz-1 > maxZ {
		return false
	}
	for z := oz - 1; z <= oz+1; z++ {
		for y := oy - 2; y <= oy+2; y++ {
			for x := ox - 1; x <= ox+1; x++ {
				sameX := x == ox
				sameY := y == oy
				sameZ := z == oz
				capY := abs(y-oy) == 2
				if sameX && sameY && sameZ {
					setEndBlock(c, x, y, z, eb.endGateway)
					if x >= minX && x <= maxX && z >= minZ && z <= maxZ && y >= endMinY && y < EndDimensionType.Height {
						c.AddStructureBlockEntity(NewEndGatewayBlockEntity(x, y, z, exitPortal, exact))
					}
				} else if sameY {
					setEndBlock(c, x, y, z, StateAir)
				} else if capY && sameX && sameZ {
					setEndBlock(c, x, y, z, StateBedrock)
				} else if (!sameX && !sameZ) || capY {
					setEndBlock(c, x, y, z, StateAir)
				} else {
					setEndBlock(c, x, y, z, StateBedrock)
				}
			}
		}
	}
	return true
}

// EndPodiumOrigin computes the (0, y, 0) origin for the central End exit portal
// (EndPodiumFeature) on the given End density router, matching EndDragonFight.spawnExitPortal.
func EndPodiumOrigin(od *worldgen.OverworldDensity) [3]int {
	if od == nil {
		return [3]int{0, 64, 0}
	}
	y := EndFirstOccupiedHeight(od, 0, 0)
	if y < 48 {
		y = 64
	}
	return [3]int{0, y, 0}
}

// PlaceEndPodium ports EndPodiumFeature.place (26.1.2) centered at (ox, oy, oz).
// When active is true, fills the inner basin with minecraft:end_portal; when false,
// leaves the inner basin as air. Clips cleanly to chunk c so it can be applied
// across all 4 chunks intersecting (0, oy, 0).
func PlaceEndPodium(c *Chunk, ox, oy, oz int, active bool) bool {
	if c == nil {
		return false
	}
	eb := loadEndBlocks()
	minX, maxX := int(c.X)*16, int(c.X)*16+15
	minZ, maxZ := int(c.Z)*16, int(c.Z)*16+15
	if ox+4 < minX || ox-4 > maxX || oz+4 < minZ || oz-4 > maxZ {
		return false
	}
	for dz := -4; dz <= 4; dz++ {
		for dx := -4; dx <= 4; dx++ {
			distSq := dx*dx + dz*dz
			if distSq > 12 { // > 3.5^2
				continue
			}
			wx, wz := ox+dx, oz+dz
			for dy := -1; dy <= 32; dy++ {
				wy := oy + dy
				if dy < 0 {
					if distSq <= 6 { // <= 2.5^2
						setEndBlock(c, wx, wy, wz, StateBedrock)
					} else {
						setEndBlock(c, wx, wy, wz, eb.endStone)
					}
				} else if dy > 0 {
					setEndBlock(c, wx, wy, wz, StateAir)
				} else {
					if distSq > 6 {
						setEndBlock(c, wx, wy, wz, StateBedrock)
					} else if active {
						setEndBlock(c, wx, wy, wz, eb.endPortal)
					} else {
						setEndBlock(c, wx, wy, wz, StateAir)
					}
				}
			}
		}
	}
	for dy := 0; dy < 4; dy++ {
		setEndBlock(c, ox, oy+dy, oz, StateBedrock)
	}
	torchY := oy + 2
	// 0=north (dz=-1), 1=east (dx=+1), 2=south (dz=+1), 3=west (dx=-1)
	setEndBlock(c, ox, torchY, oz-1, eb.wallTorch[0])
	setEndBlock(c, ox+1, torchY, oz, eb.wallTorch[1])
	setEndBlock(c, ox, torchY, oz+1, eb.wallTorch[2])
	setEndBlock(c, ox-1, torchY, oz, eb.wallTorch[3])
	return true
}

// EndRingGatewayOrder returns the deterministic 20-element ring gateway spawn
// order for the given world seed (EndDragonFight gateways shuffle).
func EndRingGatewayOrder(seed int64) [20]int {
	var order [20]int
	for i := 0; i < 20; i++ {
		order[i] = i
	}
	r := worldgen.NewLegacy(seed)
	for i := 20; i > 1; i-- {
		j := int(r.NextIntN(int32(i)))
		order[i-1], order[j] = order[j], order[i-1]
	}
	return order
}

// EndRingGatewayPos returns the world block coordinates (x, 75, z) for the
// central-island ring gateway at slot (0..19), matching EndDragonFight.spawnNewGateway.
func EndRingGatewayPos(slot int) [3]int {
	slot = ((slot % 20) + 20) % 20
	angle := 2.0 * (-math.Pi + 0.15707963267948966*float64(slot))
	gx := int(math.Floor(96.0 * math.Cos(angle)))
	gz := int(math.Floor(96.0 * math.Sin(angle)))
	return [3]int{gx, 75, gz}
}

// EndGatewayExitTarget ports TheEndGatewayBlockEntity.findOrCreateValidTeleportPos (26.1.2):
// given a central ring gateway at (gatewayX, gatewayZ), rays 1024 blocks outward along
// the normalized direction vector, steps by 16 blocks across the void ring to the first
// outer-island chunk with solid end_stone (y >= 30), and returns:
//   - exitPos: safe landing block [x, topY+1, z]
//   - returnGatewayPos: [x, topY+10, z] where the paired return gateway is placed
//   - ok: true if a valid outer-island column was found
func EndGatewayExitTarget(od *worldgen.OverworldDensity, gatewayX, gatewayZ int) (exitPos [3]int, returnGatewayPos [3]int, ok bool) {
	if od == nil {
		return [3]int{}, [3]int{}, false
	}
	length := math.Hypot(float64(gatewayX), float64(gatewayZ))
	dirX, dirZ := 1.0, 0.0
	if length > 1e-6 {
		dirX = float64(gatewayX) / length
		dirZ = float64(gatewayZ) / length
	}
	vx := dirX * 1024.0
	vz := dirZ * 1024.0

	chunkHasLand := func(cx, cz int) bool {
		baseX, baseZ := cx*16, cz*16
		for dz := 0; dz < 16; dz += 4 {
			for dx := 0; dx < 16; dx += 4 {
				if EndFirstOccupiedHeight(od, baseX+dx, baseZ+dz) >= 30 {
					return true
				}
			}
		}
		return false
	}

	for steps := 16; steps > 0 && chunkHasLand(int(math.Floor(vx))>>4, int(math.Floor(vz))>>4); steps-- {
		vx -= dirX * 16.0
		vz -= dirZ * 16.0
	}
	for steps := 16; steps > 0 && !chunkHasLand(int(math.Floor(vx))>>4, int(math.Floor(vz))>>4); steps-- {
		vx += dirX * 16.0
		vz += dirZ * 16.0
	}

	targetCX := int(math.Floor(vx)) >> 4
	targetCZ := int(math.Floor(vz)) >> 4
	bestDistSq := math.MaxFloat64
	bestPos := [3]int{}
	found := false

	searchChunk := func(cx, cz int) {
		baseX, baseZ := cx*16, cz*16
		// Precompute the 3x3x33 corner grid once per candidate chunk when using
		// standard End density instead of calling EndFirstOccupiedHeight 256 times.
		if isStandardSqueeze64Final(od) {
			inner := od.Interpolated[0].Inner
			var corners [endCellsXZ + 1][endCellsXZ + 1][endCellsY + 1]float64
			var mask [endCellsXZ + 1][endCellsXZ + 1]uint64
			getCorner := func(ix, iz, iy int) float64 {
				bit := uint64(1) << uint(iy)
				if mask[ix][iz]&bit == 0 {
					corners[ix][iz][iy] = inner.Compute(worldgen.FunctionContext{
						X: float64(baseX + ix*endCellWidth),
						Y: float64(endMinY + iy*endCellHeight),
						Z: float64(baseZ + iz*endCellWidth),
					})
					mask[ix][iz] |= bit
				}
				return corners[ix][iz][iy]
			}
			for z := baseZ; z < baseZ+16; z++ {
				lz := z - baseZ
				cz0 := lz >> 3
				fz := endCellFX[lz&7]
				for x := baseX; x < baseX+16; x++ {
					lx := x - baseX
					cx0 := lx >> 3
					fx := endCellFX[lx&7]
					topY := endMinY - 1
					c10 := lerpf(fx, getCorner(cx0, cz0, endCellsY), getCorner(cx0+1, cz0, endCellsY))
					c11 := lerpf(fx, getCorner(cx0, cz0+1, endCellsY), getCorner(cx0+1, cz0+1, endCellsY))
					for cy0 := endCellsY - 1; cy0 >= 0; cy0-- {
						c00 := lerpf(fx, getCorner(cx0, cz0, cy0), getCorner(cx0+1, cz0, cy0))
						c01 := lerpf(fx, getCorner(cx0, cz0+1, cy0), getCorner(cx0+1, cz0+1, cy0))
						if !(c00 <= 0 && c10 <= 0 && c01 <= 0 && c11 <= 0) {
							d0 := c10 - c00
							d1 := c11 - c01
							baseY := cy0 * endCellHeight
							for dly := endCellHeight - 1; dly >= 0; dly-- {
								fy := endCellFY[dly]
								w0 := c00 + fy*d0
								w1 := c01 + fy*d1
								if squeeze64(w0+fz*(w1-w0)) > 0 {
									topY = baseY + dly
									break
								}
							}
							if topY >= 0 {
								break
							}
						}
						c10, c11 = c00, c01
					}
					if topY < 30 {
						continue
					}
					dx := float64(x) + 0.5 - vx
					dz := float64(z) + 0.5 - vz
					dSq := dx*dx + dz*dz
					if !found || dSq < bestDistSq || (dSq == bestDistSq && topY > bestPos[1]) {
						bestDistSq = dSq
						bestPos = [3]int{x, topY, z}
						found = true
					}
				}
			}
			return
		}
		for z := baseZ; z < baseZ+16; z++ {
			for x := baseX; x < baseX+16; x++ {
				topY := EndFirstOccupiedHeight(od, x, z)
				if topY < 30 {
					continue
				}
				dx := float64(x) + 0.5 - vx
				dz := float64(z) + 0.5 - vz
				dSq := dx*dx + dz*dz
				if !found || dSq < bestDistSq || (dSq == bestDistSq && topY > bestPos[1]) {
					bestDistSq = dSq
					bestPos = [3]int{x, topY, z}
					found = true
				}
			}
		}
	}

	searchChunk(targetCX, targetCZ)
	if !found {
		for r := 1; r <= 4 && !found; r++ {
			for dz := -r; dz <= r; dz++ {
				for dx := -r; dx <= r; dx++ {
					searchChunk(targetCX+dx, targetCZ+dz)
				}
			}
		}
	}
	if !found {
		return [3]int{}, [3]int{}, false
	}
	exitPos = [3]int{bestPos[0], bestPos[1] + 1, bestPos[2]}
	returnGatewayPos = [3]int{bestPos[0], bestPos[1] + 10, bestPos[2]}
	return exitPos, returnGatewayPos, true
}

const (
	endHaloSpan    = 48 // 3 chunks wide: [minX-16 .. minX+31]
	endHaloCorners = 7  // 48 / endCellWidth (8) + 1 = 7 corner lines
)

type endDecorationEnv struct {
	c           *Chunk
	od          *worldgen.OverworldDensity
	fastSqueeze bool
	minX        int
	maxX        int
	minZ        int
	maxZ        int
	haloMinX    int
	haloMaxX    int
	haloMinZ    int
	haloMaxZ    int
	cornerBaseX int
	cornerBaseZ int
	extra       map[[3]int]uint16
	topYGen     uint32
	colTopYGen  [endHaloSpan][endHaloSpan]uint32
	colTopY     [endHaloSpan][endHaloSpan]int16
	cornerMask  [endHaloCorners][endHaloCorners]uint64
	cornerVal   [endHaloCorners][endHaloCorners][endCellsY + 1]float64
}

var endDecorationEnvPool = sync.Pool{
	New: func() any {
		return &endDecorationEnv{}
	},
}

func acquireEndDecorationEnv(c *Chunk, od *worldgen.OverworldDensity) *endDecorationEnv {
	e := endDecorationEnvPool.Get().(*endDecorationEnv)
	minX := int(c.X) * 16
	minZ := int(c.Z) * 16
	e.c = c
	e.od = od
	e.fastSqueeze = isStandardSqueeze64Final(od)
	e.minX = minX
	e.maxX = minX + 15
	e.minZ = minZ
	e.maxZ = minZ + 15
	e.haloMinX = minX - 16
	e.haloMaxX = minX + 31
	e.haloMinZ = minZ - 16
	e.haloMaxZ = minZ + 31
	e.cornerBaseX = e.haloMinX >> 3
	e.cornerBaseZ = e.haloMinZ >> 3
	e.topYGen++
	if e.topYGen == 0 {
		clear(e.colTopYGen[:])
		e.topYGen = 1
	}
	clear(e.cornerMask[:])
	if len(e.extra) > 0 {
		clear(e.extra)
	}
	return e
}

func releaseEndDecorationEnv(e *endDecorationEnv) {
	if e == nil {
		return
	}
	e.c = nil
	e.od = nil
	if len(e.extra) > 0 {
		clear(e.extra)
	}
	endDecorationEnvPool.Put(e)
}

func newEndDecorationEnv(c *Chunk, od *worldgen.OverworldDensity) *endDecorationEnv {
	return acquireEndDecorationEnv(c, od)
}

func (e *endDecorationEnv) setBlock(x, y, z int, st uint16) {
	if y < endMinY || y >= EndDimensionType.Height {
		return
	}
	if x >= e.minX && x <= e.maxX && z >= e.minZ && z <= e.maxZ {
		e.c.setBlockRaw(x-e.minX, y, z-e.minZ, st)
		return
	}
	hx, hz := x-e.haloMinX, z-e.haloMinZ
	if uint(hx) < endHaloSpan && uint(hz) < endHaloSpan {
		if e.extra == nil {
			e.extra = make(map[[3]int]uint16, 64)
		}
		e.extra[[3]int{x, y, z}] = st
		if blocksMotionOrFluid(st) {
			if e.colTopYGen[hx][hz] != e.topYGen || y > int(e.colTopY[hx][hz]) {
				e.colTopY[hx][hz] = int16(y)
				e.colTopYGen[hx][hz] = e.topYGen
			}
		}
	}
}

func (e *endDecorationEnv) haloCorner(ci, ck, iy int) float64 {
	if iy <= 1 {
		return -0.234375
	}
	bit := uint64(1) << uint(iy)
	if e.cornerMask[ci][ck]&bit == 0 {
		e.cornerVal[ci][ck][iy] = e.od.Interpolated[0].Inner.Compute(worldgen.FunctionContext{
			X: float64((e.cornerBaseX + ci) * endCellWidth),
			Y: float64(endMinY + iy*endCellHeight),
			Z: float64((e.cornerBaseZ + ck) * endCellWidth),
		})
		e.cornerMask[ci][ck] |= bit
	}
	return e.cornerVal[ci][ck][iy]
}

func (e *endDecorationEnv) terrainTopY(x, z int) int {
	hx, hz := x-e.haloMinX, z-e.haloMinZ
	if uint(hx) < endHaloSpan && uint(hz) < endHaloSpan {
		if e.colTopYGen[hx][hz] == e.topYGen {
			return int(e.colTopY[hx][hz])
		}
		top := endMinY - 1
		if e.od != nil {
			if e.fastSqueeze && e.od.Erosion != nil {
				ci := hx >> 3
				ck := hz >> 3
				fx := endCellFX[x&7]
				fz := endCellFX[z&7]
				cwx0 := float64((e.cornerBaseX + ci) * endCellWidth)
				cwx1 := float64((e.cornerBaseX + ci + 1) * endCellWidth)
				cwz0 := float64((e.cornerBaseZ + ck) * endCellWidth)
				cwz1 := float64((e.cornerBaseZ + ck + 1) * endCellWidth)
				maxIsl := max(
					max(e.od.Erosion.Compute(worldgen.FunctionContext{X: cwx0, Z: cwz0}),
						e.od.Erosion.Compute(worldgen.FunctionContext{X: cwx1, Z: cwz0})),
					max(e.od.Erosion.Compute(worldgen.FunctionContext{X: cwx0, Z: cwz1}),
						e.od.Erosion.Compute(worldgen.FunctionContext{X: cwx1, Z: cwz1})),
				)
				minIY, maxIY := endActiveIYRange(maxIsl)
				if maxIY >= minIY {
					c00 := lerpf(fx, e.haloCorner(ci, ck, maxIY), e.haloCorner(ci+1, ck, maxIY))
					c01 := lerpf(fx, e.haloCorner(ci, ck+1, maxIY), e.haloCorner(ci+1, ck+1, maxIY))
					if (c00 > 0 || c01 > 0) && maxIY+1 <= endCellsY {
						c10 := lerpf(fx, e.haloCorner(ci, ck, maxIY+1), e.haloCorner(ci+1, ck, maxIY+1))
						c11 := lerpf(fx, e.haloCorner(ci, ck+1, maxIY+1), e.haloCorner(ci+1, ck+1, maxIY+1))
						d0 := c10 - c00
						d1 := c11 - c01
						baseY := maxIY * endCellHeight
						for dly := endCellHeight - 1; dly >= 0; dly-- {
							fy := endCellFY[dly]
							w0 := c00 + fy*d0
							w1 := c01 + fy*d1
							if squeeze64(w0+fz*(w1-w0)) > 0 {
								top = baseY + dly
								goto foundTop
							}
						}
					}
					c10, c11 := c00, c01
					stopCY := minIY - 1
					if stopCY < 1 {
						stopCY = 1
					}
					for cy0 := maxIY - 1; cy0 >= stopCY; cy0-- {
						if cy0 == minIY-1 && c10 <= 0 && c11 <= 0 {
							break
						}
						c00 = lerpf(fx, e.haloCorner(ci, ck, cy0), e.haloCorner(ci+1, ck, cy0))
						c01 = lerpf(fx, e.haloCorner(ci, ck+1, cy0), e.haloCorner(ci+1, ck+1, cy0))
						if !(c00 <= 0 && c10 <= 0 && c01 <= 0 && c11 <= 0) {
							d0 := c10 - c00
							d1 := c11 - c01
							baseY := cy0 * endCellHeight
							for dly := endCellHeight - 1; dly >= 0; dly-- {
								fy := endCellFY[dly]
								w0 := c00 + fy*d0
								w1 := c01 + fy*d1
								if squeeze64(w0+fz*(w1-w0)) > 0 {
									top = baseY + dly
									goto foundTop
								}
							}
						}
						c10, c11 = c00, c01
					}
				}
			} else if e.fastSqueeze {
				ci := hx >> 3
				ck := hz >> 3
				fx := endCellFX[x&7]
				fz := endCellFX[z&7]
				c10 := lerpf(fx, e.haloCorner(ci, ck, endCellsY), e.haloCorner(ci+1, ck, endCellsY))
				c11 := lerpf(fx, e.haloCorner(ci, ck+1, endCellsY), e.haloCorner(ci+1, ck+1, endCellsY))
				for cy0 := endCellsY - 1; cy0 >= 0; cy0-- {
					c00 := lerpf(fx, e.haloCorner(ci, ck, cy0), e.haloCorner(ci+1, ck, cy0))
					c01 := lerpf(fx, e.haloCorner(ci, ck+1, cy0), e.haloCorner(ci+1, ck+1, cy0))
					if !(c00 <= 0 && c10 <= 0 && c01 <= 0 && c11 <= 0) {
						d0 := c10 - c00
						d1 := c11 - c01
						baseY := cy0 * endCellHeight
						for dly := endCellHeight - 1; dly >= 0; dly-- {
							fy := endCellFY[dly]
							w0 := c00 + fy*d0
							w1 := c01 + fy*d1
							if squeeze64(w0+fz*(w1-w0)) > 0 {
								top = baseY + dly
								goto foundTop
							}
						}
					}
					c10, c11 = c00, c01
				}
			} else {
				top = EndFirstOccupiedHeight(e.od, x, z)
			}
		}
	foundTop:
		e.colTopY[hx][hz] = int16(top)
		e.colTopYGen[hx][hz] = e.topYGen
		return top
	}
	if e.od != nil {
		return EndFirstOccupiedHeight(e.od, x, z)
	}
	return endMinY - 1
}

func (e *endDecorationEnv) getBlock(x, y, z int, eb *endBlockIDs) uint16 {
	if y < endMinY || y >= EndDimensionType.Height {
		return StateAir
	}
	if x >= e.minX && x <= e.maxX && z >= e.minZ && z <= e.maxZ {
		return e.c.GetBlock(x-e.minX, y, z-e.minZ)
	}
	if len(e.extra) > 0 {
		if st, ok := e.extra[[3]int{x, y, z}]; ok {
			return st
		}
	}
	if e.od != nil && x >= e.haloMinX && x <= e.haloMaxX && z >= e.haloMinZ && z <= e.haloMaxZ {
		if top := e.terrainTopY(x, z); top >= 0 && y <= top && y >= 16 {
			return eb.endStone
		}
	}
	return StateAir
}

func (e *endDecorationEnv) topMotionBlockingY(x, z int) int {
	if x >= e.minX && x <= e.maxX && z >= e.minZ && z <= e.maxZ {
		lx, lz := x-e.minX, z-e.minZ
		colOff := (lz << 4) | lx
		// Walk non-nil sections directly from top down on the unshared chunk.
		for si := endStartSec + 15; si >= endStartSec; si-- {
			sec := e.c.sections[si]
			if sec == nil {
				continue
			}
			secBaseY := MinY + (si << 4)
			for ly := 15; ly >= 0; ly-- {
				if blocksMotionOrFluid(sec[(ly<<8)|colOff]) {
					return secBaseY + ly
				}
			}
		}
		return -1
	}
	return e.terrainTopY(x, z)
}

// PlaceChorusPlant ports ChorusPlantFeature.place + ChorusFlowerBlock.generatePlant (26.1.2).
func PlaceChorusPlant(c *Chunk, ox, oy, oz int, r worldgen.RandomSource) bool {
	env := acquireEndDecorationEnv(c, nil)
	defer releaseEndDecorationEnv(env)
	return placeChorusPlantInEnv(env, ox, oy, oz, r)
}

func placeChorusPlantInEnv(env *endDecorationEnv, ox, oy, oz int, r worldgen.RandomSource) bool {
	eb := loadEndBlocks()
	if env.getBlock(ox, oy, oz, eb) != StateAir || env.getBlock(ox, oy-1, oz, eb) != eb.endStone {
		return false
	}
	isChorusConnectable := func(st uint16) bool {
		return int(st) < len(eb.isChorusConnect) && eb.isChorusConnect[st]
	}
	isChorusOrFlower := func(st uint16) bool {
		return int(st) < len(eb.isChorusOrFlow) && eb.isChorusOrFlow[st]
	}
	plantStateAt := func(x, y, z int) uint16 {
		below := env.getBlock(x, y-1, z, eb)
		above := env.getBlock(x, y+1, z, eb)
		north := env.getBlock(x, y, z-1, eb)
		east := env.getBlock(x+1, y, z, eb)
		south := env.getBlock(x, y, z+1, eb)
		west := env.getBlock(x-1, y, z, eb)
		mask := 0
		if isChorusConnectable(below) {
			mask |= 1 // down
		}
		if isChorusOrFlower(above) {
			mask |= 2 // up
		}
		if isChorusConnectable(north) {
			mask |= 4 // north
		}
		if isChorusConnectable(east) {
			mask |= 8 // east
		}
		if isChorusConnectable(south) {
			mask |= 16 // south
		}
		if isChorusConnectable(west) {
			mask |= 32 // west
		}
		return eb.chorusPlant[mask]
	}
	horizDX := [4]int{0, 1, 0, -1}
	horizDZ := [4]int{-1, 0, 1, 0}
	oppDir := [4]int{2, 3, 0, 1}
	allNeighborsEmpty := func(x, y, z, excludeDir int) bool {
		for d := 0; d < 4; d++ {
			if d == excludeDir {
				continue
			}
			if env.getBlock(x+horizDX[d], y, z+horizDZ[d], eb) != StateAir {
				return false
			}
		}
		return true
	}
	var growRecursive func(bx, by, bz, depth int)
	growRecursive = func(bx, by, bz, depth int) {
		height := int(r.NextIntN(4)) + 1
		if depth == 0 {
			height++
		}
		for j := 0; j < height; j++ {
			tx, ty, tz := bx, by+j+1, bz
			if !allNeighborsEmpty(tx, ty, tz, -1) {
				return
			}
			env.setBlock(tx, ty, tz, plantStateAt(tx, ty, tz))
			env.setBlock(tx, ty-1, tz, plantStateAt(tx, ty-1, tz))
		}
		branched := false
		if depth < 4 {
			branches := int(r.NextIntN(4))
			if depth == 0 {
				branches++
			}
			for k := 0; k < branches; k++ {
				dir := int(r.NextIntN(4))
				nx, ny, nz := bx+horizDX[dir], by+height, bz+horizDZ[dir]
				if abs(nx-ox) < 8 && abs(nz-oz) < 8 &&
					env.getBlock(nx, ny, nz, eb) == StateAir &&
					env.getBlock(nx, ny-1, nz, eb) == StateAir &&
					allNeighborsEmpty(nx, ny, nz, oppDir[dir]) {
					branched = true
					env.setBlock(nx, ny, nz, plantStateAt(nx, ny, nz))
					env.setBlock(bx, ny, bz, plantStateAt(bx, ny, bz))
					growRecursive(nx, ny, nz, depth+1)
				}
			}
		}
		if !branched {
			env.setBlock(bx, by+height, bz, eb.chorusFlower[5])
		}
	}

	env.setBlock(ox, oy, oz, plantStateAt(ox, oy, oz))
	growRecursive(ox, oy, oz, 0)
	return true
}

func placeEndIslandInEnv(env *endDecorationEnv, ox, oy, oz int, r worldgen.RandomSource) {
	eb := loadEndBlocks()
	f := float32(r.NextIntN(3)) + 4.0
	for yOff := 0; f > 0.5; yOff-- {
		minI := int(math.Floor(float64(-f)))
		maxI := int(math.Ceil(float64(f)))
		limit := (f + 1.0) * (f + 1.0)
		for ix := minI; ix <= maxI; ix++ {
			for iz := minI; iz <= maxI; iz++ {
				if float32(ix*ix+iz*iz) <= limit {
					env.setBlock(ox+ix, oy+yOff, oz+iz, eb.endStone)
				}
			}
		}
		f -= float32(r.NextIntN(2)) + 0.5
	}
}

func endChunkBiomesHas(biomeName *[16][16]string, target string) bool {
	return biomeName[0][0] == target ||
		biomeName[8][0] == target ||
		biomeName[0][8] == target ||
		biomeName[8][8] == target
}

func endChunkMayZoomToBiome(od *worldgen.OverworldDensity, ncx, ncz int32, target string) bool {
	if od == nil {
		return false
	}
	for dx := int32(-1); dx <= 1; dx++ {
		for dz := int32(-1); dz <= 1; dz++ {
			if worldgen.EndBiomeAt(od.Erosion, int(ncx+dx)*4, 0, int(ncz+dz)*4) == target {
				return true
			}
		}
	}
	return false
}

func decorateEnd(c *Chunk, od *worldgen.OverworldDensity, sets *worldgen.StructureSets, cx, cz int32, seed int64, biomeName *[16][16]string) {
	chunkBiome := ""
	if biomeName != nil {
		chunkBiome = biomeName[0][0]
	}
	decorateEndWithBiome(c, od, sets, cx, cz, seed, chunkBiome)
}

func decorateEndWithBiome(c *Chunk, od *worldgen.OverworldDensity, sets *worldgen.StructureSets, cx, cz int32, seed int64, chunkBiome string) {
	PlaceEndStructuresInChunk(c, od, sets, seed, cx, cz)

	hasTheEnd := chunkBiome == "minecraft:the_end"

	// Precompute the 5x5 neighborhood chunk biomes once (cx-2..cx+2, cz-2..cz+2).
	// EndBiomeAt depends only on chunk coords (sectionX, sectionZ), so this
	// replaces up to 243 EndBiomeAt calls and eliminates redundant zoomQuart
	// lookups whenever all four surrounding chunks share the same biome.
	var nbBiomes [5][5]string
	anySmallIslands := false
	anyHighlands := false
	if od != nil {
		for gx := 0; gx < 5; gx++ {
			ncx := int(cx) + gx - 2
			for gz := 0; gz < 5; gz++ {
				ncz := int(cz) + gz - 2
				b := worldgen.EndBiomeAt(od.Erosion, ncx*4, 0, ncz*4)
				nbBiomes[gx][gz] = b
				if b == "minecraft:small_end_islands" {
					anySmallIslands = true
				} else if b == "minecraft:end_highlands" {
					anyHighlands = true
				}
			}
		}
	}

	// Fast path when neither small_end_islands nor end_highlands appears in the 5x5 window
	// (covers the entire central island, void ring, and pure midlands/barrens chunks).
	if !anySmallIslands && !anyHighlands {
		if hasTheEnd {
			PlaceEndSpikes(c, seed)
			PlaceEndPlatform(c)
		}
		return
	}

	nbMayZoomTo := func(dx, dz int, target string) bool {
		// Center of 3x3 around (cx+dx, cz+dz) in nbBiomes is (dx+2, dz+2).
		cxIdx, czIdx := dx+2, dz+2
		for ox := cxIdx - 1; ox <= cxIdx+1; ox++ {
			for oz := czIdx - 1; oz <= czIdx+1; oz++ {
				if nbBiomes[ox][oz] == target {
					return true
				}
			}
		}
		return false
	}

	zoomSeed := obfuscateBiomeSeed(seed)
	zoomedEndBiome := func(x, y, z int) string {
		l := (x - 2) >> 2
		n := (z - 2) >> 2
		c0x, c1x := (l>>2)-int(cx)+2, ((l+1)>>2)-int(cx)+2
		c0z, c1z := (n>>2)-int(cz)+2, ((n+1)>>2)-int(cz)+2
		if uint(c0x) < 5 && uint(c1x) < 5 && uint(c0z) < 5 && uint(c1z) < 5 {
			b00 := nbBiomes[c0x][c0z]
			if c0x == c1x && c0z == c1z {
				return b00
			}
			if b00 == nbBiomes[c0x][c1z] && b00 == nbBiomes[c1x][c0z] && b00 == nbBiomes[c1x][c1z] {
				return b00
			}
			qx, _, qz := zoomQuart(zoomSeed, x, y, z)
			qcx, qcz := (qx>>2)-int(cx)+2, (qz>>2)-int(cz)+2
			if uint(qcx) < 5 && uint(qcz) < 5 {
				return nbBiomes[qcx][qcz]
			}
			return worldgen.EndBiomeAt(od.Erosion, qx, 0, qz)
		}
		return endZoomedBiomeAt(od, zoomSeed, x, y, z)
	}

	env := acquireEndDecorationEnv(c, od)
	defer releaseEndDecorationEnv(env)
	r := worldgen.NewWorldgenRandom(0)

	// Step 0 (RAW_GENERATION, stage=0): end_island_decorated in small_end_islands.
	// Replay across 3x3 chunk neighborhood so small islands near chunk borders aren't clipped
	// and can support chorus plants or heightmap queries near chunk borders.
	if anySmallIslands {
		for dx := -1; dx <= 1; dx++ {
			ncx := cx + int32(dx)
			nBaseX := int(ncx) * 16
			for dz := -1; dz <= 1; dz++ {
				if !nbMayZoomTo(dx, dz, "minecraft:small_end_islands") {
					continue
				}
				ncz := cz + int32(dz)
				nBaseZ := int(ncz) * 16
				decSeed := r.SetDecorationSeed(seed, nBaseX, nBaseZ)
				r.SetFeatureSeed(decSeed, 0, 0)
				if r.NextFloat() < 1.0/float32(14) {
					count := 1
					if r.NextIntN(4) == 3 {
						count = 2
					}
					for i := 0; i < count; i++ {
						px := nBaseX + int(r.NextIntN(16))
						pz := nBaseZ + int(r.NextIntN(16))
						py := 55 + int(r.NextIntN(16))
						if zoomedEndBiome(px, py, pz) == "minecraft:small_end_islands" {
							placeEndIslandInEnv(env, px, py, pz, r)
						}
					}
				}
			}
		}
	}

	// Step 4 (SURFACE_STRUCTURES, stage=4):
	// - the_end: end_spike
	// - end_highlands: end_gateway_return (3x5x3 cage can cross chunk borders by 1 block)
	if hasTheEnd {
		PlaceEndSpikes(c, seed)
	}
	if anyHighlands {
		for dx := -1; dx <= 1; dx++ {
			ncx := cx + int32(dx)
			nBaseX := int(ncx) * 16
			for dz := -1; dz <= 1; dz++ {
				if !nbMayZoomTo(dx, dz, "minecraft:end_highlands") {
					continue
				}
				ncz := cz + int32(dz)
				nBaseZ := int(ncz) * 16
				decSeed := r.SetDecorationSeed(seed, nBaseX, nBaseZ)
				r.SetFeatureSeed(decSeed, 0, 4)
				if r.NextFloat() < 1.0/float32(700) {
					px := nBaseX + int(r.NextIntN(16))
					pz := nBaseZ + int(r.NextIntN(16))
					if px+1 < env.minX || px-1 > env.maxX || pz+1 < env.minZ || pz-1 > env.maxZ {
						continue
					}
					hmY := env.topMotionBlockingY(px, pz) + 1
					if hmY > 0 {
						py := hmY + 3 + int(r.NextIntN(7))
						if zoomedEndBiome(px, py, pz) == "minecraft:end_highlands" {
							PlaceEndGatewayWithConfig(c, px, py, pz, &EndSpawnPointPos, true)
						}
					}
				}
			}
		}

		// Step 9 (VEGETAL_DECORATION, stage=9): chorus_plant in end_highlands.
		// Replay across 3x3 chunk neighborhood because chorus trees branch up to 7 blocks horizontally.
		for dx := -1; dx <= 1; dx++ {
			ncx := cx + int32(dx)
			nBaseX := int(ncx) * 16
			for dz := -1; dz <= 1; dz++ {
				if !nbMayZoomTo(dx, dz, "minecraft:end_highlands") {
					continue
				}
				ncz := cz + int32(dz)
				nBaseZ := int(ncz) * 16
				decSeed := r.SetDecorationSeed(seed, nBaseX, nBaseZ)
				r.SetFeatureSeed(decSeed, 0, 9)
				count := int(r.NextIntN(5))
				for i := 0; i < count; i++ {
					px := nBaseX + int(r.NextIntN(16))
					pz := nBaseZ + int(r.NextIntN(16))
					hmY := env.topMotionBlockingY(px, pz) + 1
					if hmY > 0 && zoomedEndBiome(px, hmY, pz) == "minecraft:end_highlands" {
						placeChorusPlantInEnv(env, px, hmY, pz, r)
					}
				}
			}
		}
	}

	// Step 10 (TOP_LAYER_MODIFICATION, stage=10): end_platform in the_end.
	if hasTheEnd {
		PlaceEndPlatform(c)
	}
}
