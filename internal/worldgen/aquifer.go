package worldgen

import (
	"math"
	"reflect"
	"runtime"
	"sync"
)

// aquifer.go ports net.minecraft.world.level.levelgen.Aquifer.NoiseBasedAquifer.
//
// The aquifer is what decides, for every position the density function leaves
// empty, whether it becomes air, water or lava. Without it a generator has to
// guess — the usual guess being "water everywhere below sea level", which
// drowns every cave under y=63 and leaves no lava lakes anywhere.
//
// Vanilla scatters aquifer centres on a 16×12×16 grid, jittered by a positional
// RNG. Each centre gets a FluidStatus: a fluid level and a fluid type. A
// position takes the fluid of its nearest centre, unless the barrier noise
// raises enough "pressure" between the two or three nearest centres to seal the
// position off as stone instead. Centres near the open sky inherit the global
// sea level, so oceans and lakes still fill normally; centres buried deep get a
// randomised, usually much lower level, which is why caves are dry.

// Aquifer grid geometry (Aquifer.NoiseBasedAquifer constants).
const (
	aquiferXSpacing = 16
	aquiferYSpacing = 12
	aquiferZSpacing = 16
	aquiferXRange   = 10
	aquiferYRange   = 9
	aquiferZRange   = 10

	// WayBelowMinY is DimensionType.WAY_BELOW_MIN_Y (MIN_Y << 4, MIN_Y=-2032):
	// the "this aquifer holds nothing" sentinel fluid level.
	WayBelowMinY = -32512
)

// deepDark is OverworldBiomeBuilder.isDeepDarkRegion's thresholds, kept at the
// exact double values the float constants widen to.
const (
	deepDarkErosionMax = -0.22499999403953552
	deepDarkDepthMin   = 0.8999999761581421
)

// FluidStatus is a fluid level plus the fluid filling up to it (Aquifer.FluidStatus).
type FluidStatus struct {
	Level int
	Type  uint16
}

// At returns the fluid at blockY, or air above the level.
func (f FluidStatus) At(blockY int) uint16 {
	if blockY < f.Level {
		return f.Type
	}
	return blockAir
}

// FluidPicker is the dimension-wide fluid rule (Aquifer.FluidPicker): what a
// position would hold if there were no aquifer at all.
type FluidPicker func(x, y, z int) FluidStatus

var defaultOverworldFluidPicker FluidPicker = func(_, y, _ int) FluidStatus {
	if y < -54 {
		return FluidStatus{Level: -54, Type: blockLava}
	}
	return FluidStatus{Level: 63, Type: blockWater}
}

var defaultOverworldPickerPC = reflect.ValueOf(defaultOverworldFluidPicker).Pointer()

// OverworldFluidPicker is NoiseBasedChunkGenerator.createFluidPicker: lava
// below y=-54, sea water above it.
func OverworldFluidPicker(seaLevel int) FluidPicker {
	if seaLevel == 63 {
		return defaultOverworldFluidPicker
	}
	lava := FluidStatus{Level: -54, Type: blockLava}
	sea := FluidStatus{Level: seaLevel, Type: blockWater}
	lavaBelow := min(-54, seaLevel)
	return func(_, y, _ int) FluidStatus {
		if y < lavaBelow {
			return lava
		}
		return sea
	}
}

// surfaceSamplingOffsets is SURFACE_SAMPLING_OFFSETS_IN_CHUNKS: the thirteen
// chunk offsets an aquifer centre probes to work out whether it is under open
// sky or buried. The set is lopsided towards -X on purpose — it is vanilla's.
var surfaceSamplingOffsets = [13][2]int{
	{0, 0}, {-2, -1}, {-1, -1}, {0, -1}, {1, -1}, {-3, 0}, {-2, 0},
	{-1, 0}, {1, 0}, {-2, 1}, {-1, 1}, {0, 1}, {1, 1},
}

// Aquifer resolves fluid for one chunk. Its cell grid is computed up front so
// the chunk's columns can be filled in parallel without locking.
type Aquifer struct {
	od                 *OverworldDensity
	global             FluidPicker
	isDefaultOverworld bool

	firstNoiseX, firstNoiseZ        int
	minGridX, minGridY, minGridZ    int
	gridSizeX, gridSizeY, gridSizeZ int

	locations []aquiferPos
	status    []FluidStatus

	// skipSamplingAboveY is the height above which the grid is irrelevant and
	// the global fluid rule answers directly.
	skipSamplingAboveY int
}

type aquiferPos struct{ x, y, z int32 }

var aquiferPool = sync.Pool{
	New: func() any {
		return &Aquifer{}
	},
}

// ReleaseAquifer returns an Aquifer to the pool for reuse.
func ReleaseAquifer(a *Aquifer) {
	if a == nil {
		return
	}
	a.od = nil
	a.global = nil
	a.isDefaultOverworld = false
	aquiferPool.Put(a)
}

// NewAquifer builds the aquifer covering the given chunk.
//
// Vanilla fills the cell grid lazily as columns are generated; we fill it
// eagerly because our columns are generated concurrently. That is not a
// fidelity change: every cell's centre and status is a pure function of its
// grid coordinate, and every cell in the range computed here is consulted by
// some position in the chunk anyway.
func NewAquifer(od *OverworldDensity, chunkX, chunkZ int, picker FluidPicker) *Aquifer {
	minBlockX, minBlockZ := chunkX*16, chunkZ*16
	maxBlockX, maxBlockZ := minBlockX+15, minBlockZ+15

	a := aquiferPool.Get().(*Aquifer)
	a.od = od
	a.global = picker
	a.isDefaultOverworld = picker != nil && reflect.ValueOf(picker).Pointer() == defaultOverworldPickerPC
	a.firstNoiseX = chunkX * 4
	a.firstNoiseZ = chunkZ * 4
	a.minGridX = aquiferGridX(minBlockX - 5)
	maxGridX := aquiferGridX(maxBlockX-5) + 1
	a.gridSizeX = maxGridX - a.minGridX + 1
	a.minGridY = aquiferGridY(od.MinY+1) - 1
	maxGridY := aquiferGridY(od.MinY+od.Height+1) + 1
	a.gridSizeY = maxGridY - a.minGridY + 1
	a.minGridZ = aquiferGridZ(minBlockZ - 5)
	maxGridZ := aquiferGridZ(maxBlockZ-5) + 1
	a.gridSizeZ = maxGridZ - a.minGridZ + 1

	n := a.gridSizeX * a.gridSizeY * a.gridSizeZ
	if cap(a.locations) < n {
		a.locations = make([]aquiferPos, n)
	} else {
		a.locations = a.locations[:n]
		clear(a.locations)
	}
	if cap(a.status) < n {
		a.status = make([]FluidStatus, n)
	} else {
		a.status = a.status[:n]
		clear(a.status)
	}

	maxAdjusted := adjustSurfaceLevel(od.MaxPreliminarySurfaceLevel(
		fromAquiferGridX(a.minGridX, 0), fromAquiferGridZ(a.minGridZ, 0),
		fromAquiferGridX(maxGridX, 9), fromAquiferGridZ(maxGridZ, 9)))
	a.skipSamplingAboveY = fromAquiferGridY(aquiferGridY(maxAdjusted+12)+1, 11) - 1

	// Cells above the highest consulted anchor are never read: computeSubstance
	// returns the global fluid before touching the grid once y climbs past
	// skipSamplingAboveY, and the anchor search reaches at most one cell higher.
	topUsedGridY := min(aquiferGridY(a.skipSamplingAboveY+1)+1, maxGridY)

	xp, isXoro := od.AquiferRandom.(*xoroshiroPositional)
	numY := topUsedGridY - a.minGridY + 1
	// Bound per-chunk goroutine fan-out to avoid spawning ~30+ goroutines per
	// chunk on top of the world generator's outer worker pool. Interleaved Y
	// striding balances expensive deep-underground cells against cheap shallow
	// early-returns across workers.
	workers := min(numY, min(runtime.GOMAXPROCS(0), 4))
	if workers <= 1 {
		if numY > 0 {
			a.fillGridStride(xp, isXoro, topUsedGridY, 0, 1)
		}
	} else {
		var wg sync.WaitGroup
		wg.Add(workers - 1)
		for w := 1; w < workers; w++ {
			go func(offset int) {
				defer wg.Done()
				a.fillGridStride(xp, isXoro, topUsedGridY, offset, workers)
			}(w)
		}
		a.fillGridStride(xp, isXoro, topUsedGridY, 0, workers)
		wg.Wait()
	}
	return a
}

// aquiferWorkerCache holds per-worker stack-allocated memoization tables used
// while populating the aquifer grid. It avoids repeated sharded-mutex lookups
// into od.prelim and repeated 5x5 quart Erosion evaluations across vertical
// cells in the same column, with zero heap allocations.
const (
	prelimCacheW    = 28
	prelimCacheH    = 20
	prelimCacheBias = 1 << 20
)

type aquiferWorkerCache struct {
	baseQX, baseQZ int
	prelim         [prelimCacheW * prelimCacheH]int32
	erosionQuart   [25]uint8 // 0=unset, 1=false (>= deepDarkErosionMax), 2=true (< deepDarkErosionMax)
}

func (c *aquiferWorkerCache) prelimAt(od *OverworldDensity, x, z int) int {
	qx := x >> 2
	qz := z >> 2
	dx := qx - c.baseQX
	dz := qz - c.baseQZ
	if uint(dx) < prelimCacheW && uint(dz) < prelimCacheH {
		idx := dz*prelimCacheW + dx
		if v := c.prelim[idx]; v != 0 {
			return int(v - prelimCacheBias)
		}
		v := od.PreliminarySurfaceLevelAt(x, z)
		c.prelim[idx] = int32(v + prelimCacheBias)
		return v
	}
	return od.PreliminarySurfaceLevelAt(x, z)
}

func (a *Aquifer) fillGridStride(xp *xoroshiroPositional, isXoro bool, topUsedGridY, offset, step int) {
	// Quart bounding box of all surfaceSamplingOffsets probes:
	// x in [minGridX*16 .. (minGridX+gridSizeX-1)*16+9] + [-48 .. +16]
	// z in [minGridZ*16 .. (minGridZ+gridSizeZ-1)*16+9] + [-16 .. +16]
	var cache aquiferWorkerCache
	cache.baseQX = a.minGridX*4 - 12
	cache.baseQZ = a.minGridZ*4 - 4
	erosionCache2D, _ := a.od.Erosion.(*cache2D)

	minGX, maxGX := a.minGridX, a.minGridX+a.gridSizeX
	minGZ, maxGZ := a.minGridZ, a.minGridZ+a.gridSizeZ
	sx := a.gridSizeX
	sxz := sx * a.gridSizeZ

	for gy := a.minGridY + offset; gy <= topUsedGridY; gy += step {
		yBase := (gy - a.minGridY) * sxz
		for gz := minGZ; gz < maxGZ; gz++ {
			yzBase := yBase + (gz-minGZ)*sx
			for gx := minGX; gx < maxGX; gx++ {
				i := yzBase + (gx - minGX)
				var px, py, pz int
				if isXoro {
					r := xp.atValue(gx, gy, gz)
					px = fromAquiferGridX(gx, int(r.NextIntN(aquiferXRange)))
					py = fromAquiferGridY(gy, int(r.NextIntN(aquiferYRange)))
					pz = fromAquiferGridZ(gz, int(r.NextIntN(aquiferZRange)))
				} else {
					r := a.od.AquiferRandom.At(gx, gy, gz)
					px = fromAquiferGridX(gx, int(r.NextIntN(aquiferXRange)))
					py = fromAquiferGridY(gy, int(r.NextIntN(aquiferYRange)))
					pz = fromAquiferGridZ(gz, int(r.NextIntN(aquiferZRange)))
				}
				a.locations[i] = aquiferPos{x: int32(px), y: int32(py), z: int32(pz)}
				a.status[i] = a.computeFluidCached(px, py, pz, &cache, erosionCache2D)
			}
		}
	}
}

func (a *Aquifer) index(gridX, gridY, gridZ int) int {
	x := gridX - a.minGridX
	y := gridY - a.minGridY
	z := gridZ - a.minGridZ
	return (y*a.gridSizeZ+z)*a.gridSizeX + x
}

// ComputeSubstance decides what fills (x,y,z) given the final density there.
// ok=false means the position stays the settings' default block (stone);
// otherwise the returned state is the fluid — which may be air.
//
// Vanilla additionally tracks shouldScheduleFluidUpdate here, to mark positions
// where two neighbouring aquifers disagree so the fluid flows on first tick. We
// have no fluid ticking yet and the flag never affects the block placed, so it
// is left out; the fourth-nearest centre, which only feeds that flag, is not
// tracked either.
func (a *Aquifer) ComputeSubstance(x, y, z int, density float64) (uint16, bool) {
	if density > 0 {
		return 0, false
	}
	if a.isDefaultOverworld {
		if y > a.skipSamplingAboveY {
			if y < -54 {
				return blockLava, true
			}
			if y < 63 {
				return blockWater, true
			}
			return blockAir, true
		}
		if y < -54 {
			return blockLava, true
		}
	} else {
		global := a.global(x, y, z)
		if y > a.skipSamplingAboveY {
			return global.At(y), true
		}
		if global.At(y) == blockLava {
			return blockLava, true
		}
	}

	xAnchor := aquiferGridX(x - 5)
	yAnchor := aquiferGridY(y + 1)
	zAnchor := aquiferGridZ(z - 5)

	var dist1, dist2, dist3 int
	var idx1, idx2, idx3 int
	if a.gridSizeX == 3 && a.gridSizeZ == 3 {
		// Standard 3x3 chunk aquifer grid: unroll all 12 neighbour cells in exact
		// (dx=0..1, dy=-1..1, dz=0..1) visitation order for bit-exact tie breaking,
		// packing (dist<<9 | (11-step)<<5 | offset) into a single uint32 so ties
		// strictly favour later cells while cutting live registers in half.
		base := ((yAnchor-1-a.minGridY)*3+(zAnchor-a.minGridZ))*3 + (xAnchor - a.minGridX)
		locs := a.locations[base : base+23]
		x32, y32, z32 := int32(x), int32(y), int32(z)

		// Cell 0: step=0, off=0 -> tag = (11<<5)|0 = 352
		p := locs[0]
		ox, oy, oz := p.x-x32, p.y-y32, p.z-z32
		k1 := uint32(ox*ox+oy*oy+oz*oz)<<9 | 352

		// Cell 1: step=1, off=3 -> tag = (10<<5)|3 = 323
		p = locs[3]
		ox, oy, oz = p.x-x32, p.y-y32, p.z-z32
		k := uint32(ox*ox+oy*oy+oz*oz)<<9 | 323
		var k2, k3 uint32
		if k < k1 {
			k2, k1 = k1, k
		} else {
			k2 = k
		}

		// Cell 2: step=2, off=9 -> tag = (9<<5)|9 = 297
		p = locs[9]
		ox, oy, oz = p.x-x32, p.y-y32, p.z-z32
		k = uint32(ox*ox+oy*oy+oz*oz)<<9 | 297
		if k < k1 {
			k3, k2, k1 = k2, k1, k
		} else if k < k2 {
			k3, k2 = k2, k
		} else {
			k3 = k
		}

		// Cell 3: step=3, off=12 -> tag = (8<<5)|12 = 268
		p = locs[12]
		ox, oy, oz = p.x-x32, p.y-y32, p.z-z32
		k = uint32(ox*ox+oy*oy+oz*oz)<<9 | 268
		if k < k3 {
			if k < k1 {
				k3, k2, k1 = k2, k1, k
			} else if k < k2 {
				k3, k2 = k2, k
			} else {
				k3 = k
			}
		}

		// Cell 4: step=4, off=18 -> tag = (7<<5)|18 = 242
		p = locs[18]
		ox, oy, oz = p.x-x32, p.y-y32, p.z-z32
		k = uint32(ox*ox+oy*oy+oz*oz)<<9 | 242
		if k < k3 {
			if k < k1 {
				k3, k2, k1 = k2, k1, k
			} else if k < k2 {
				k3, k2 = k2, k
			} else {
				k3 = k
			}
		}

		// Cell 5: step=5, off=21 -> tag = (6<<5)|21 = 213
		p = locs[21]
		ox, oy, oz = p.x-x32, p.y-y32, p.z-z32
		k = uint32(ox*ox+oy*oy+oz*oz)<<9 | 213
		if k < k3 {
			if k < k1 {
				k3, k2, k1 = k2, k1, k
			} else if k < k2 {
				k3, k2 = k2, k
			} else {
				k3 = k
			}
		}

		// Cell 6: step=6, off=1 -> tag = (5<<5)|1 = 161
		p = locs[1]
		ox, oy, oz = p.x-x32, p.y-y32, p.z-z32
		k = uint32(ox*ox+oy*oy+oz*oz)<<9 | 161
		if k < k3 {
			if k < k1 {
				k3, k2, k1 = k2, k1, k
			} else if k < k2 {
				k3, k2 = k2, k
			} else {
				k3 = k
			}
		}

		// Cell 7: step=7, off=4 -> tag = (4<<5)|4 = 132
		p = locs[4]
		ox, oy, oz = p.x-x32, p.y-y32, p.z-z32
		k = uint32(ox*ox+oy*oy+oz*oz)<<9 | 132
		if k < k3 {
			if k < k1 {
				k3, k2, k1 = k2, k1, k
			} else if k < k2 {
				k3, k2 = k2, k
			} else {
				k3 = k
			}
		}

		// Cell 8: step=8, off=10 -> tag = (3<<5)|10 = 106
		p = locs[10]
		ox, oy, oz = p.x-x32, p.y-y32, p.z-z32
		k = uint32(ox*ox+oy*oy+oz*oz)<<9 | 106
		if k < k3 {
			if k < k1 {
				k3, k2, k1 = k2, k1, k
			} else if k < k2 {
				k3, k2 = k2, k
			} else {
				k3 = k
			}
		}

		// Cell 9: step=9, off=13 -> tag = (2<<5)|13 = 77
		p = locs[13]
		ox, oy, oz = p.x-x32, p.y-y32, p.z-z32
		k = uint32(ox*ox+oy*oy+oz*oz)<<9 | 77
		if k < k3 {
			if k < k1 {
				k3, k2, k1 = k2, k1, k
			} else if k < k2 {
				k3, k2 = k2, k
			} else {
				k3 = k
			}
		}

		// Cell 10: step=10, off=19 -> tag = (1<<5)|19 = 51
		p = locs[19]
		ox, oy, oz = p.x-x32, p.y-y32, p.z-z32
		k = uint32(ox*ox+oy*oy+oz*oz)<<9 | 51
		if k < k3 {
			if k < k1 {
				k3, k2, k1 = k2, k1, k
			} else if k < k2 {
				k3, k2 = k2, k
			} else {
				k3 = k
			}
		}

		// Cell 11: step=11, off=22 -> tag = (0<<5)|22 = 22
		p = locs[22]
		ox, oy, oz = p.x-x32, p.y-y32, p.z-z32
		k = uint32(ox*ox+oy*oy+oz*oz)<<9 | 22
		if k < k3 {
			if k < k1 {
				k3, k2, k1 = k2, k1, k
			} else if k < k2 {
				k3, k2 = k2, k
			} else {
				k3 = k
			}
		}

		dist1, dist2, dist3 = int(k1>>9), int(k2>>9), int(k3>>9)
		idx1, idx2, idx3 = base+int(k1&31), base+int(k2&31), base+int(k3&31)
	} else {
		dist1, dist2, dist3 = math.MaxInt32, math.MaxInt32, math.MaxInt32
		for dx := 0; dx <= 1; dx++ {
			for dy := -1; dy <= 1; dy++ {
				for dz := 0; dz <= 1; dz++ {
					i := a.index(xAnchor+dx, yAnchor+dy, zAnchor+dz)
					p := a.locations[i]
					ox, oy, oz := int(p.x)-x, int(p.y)-y, int(p.z)-z
					d := ox*ox + oy*oy + oz*oz
					if d <= dist3 {
						if d <= dist1 {
							idx3, idx2, idx1 = idx2, idx1, i
							dist3, dist2, dist1 = dist2, dist1, d
						} else if d <= dist2 {
							idx3, idx2 = idx2, i
							dist3, dist2 = dist2, d
						} else {
							idx3, dist3 = i, d
						}
					}
				}
			}
		}
	}

	closest1 := a.status[idx1]
	fluid := closest1.At(y)
	if dist2-dist1 >= 25 {
		return fluid, true
	}
	// Water sitting directly on the global lava level always wins: it is what
	// makes the lava-lake shorelines steam rather than vanish.
	if fluid == blockWater {
		if a.isDefaultOverworld {
			if y == -54 {
				return fluid, true
			}
		} else if a.global(x, y-1, z).At(y-1) == blockLava {
			return fluid, true
		}
	}

	sim12 := 1.0 - float64(dist2-dist1)/25.0
	barrierNoise := math.NaN()
	closest2 := a.status[idx2]
	if closest1 != closest2 {
		if density+sim12*a.calculatePressure(x, y, z, &barrierNoise, closest1, closest2) > 0 {
			return 0, false
		}
	}
	if dist3-dist2 < 25 {
		closest3 := a.status[idx3]
		if dist3-dist1 < 25 && closest1 != closest3 {
			sim13 := 1.0 - float64(dist3-dist1)/25.0
			if density+sim12*sim13*a.calculatePressure(x, y, z, &barrierNoise, closest1, closest3) > 0 {
				return 0, false
			}
		}
		if closest2 != closest3 {
			sim23 := 1.0 - float64(dist3-dist2)/25.0
			if density+sim12*sim23*a.calculatePressure(x, y, z, &barrierNoise, closest2, closest3) > 0 {
				return 0, false
			}
		}
	}
	return fluid, true
}

// aquiferSimilarity falls from 1 to 0 as the second distance pulls away from
// the first; at or below 0 the nearest centre wins outright and no barrier is
// evaluated.
func aquiferSimilarity(distSqr1, distSqr2 int) float64 {
	return 1.0 - float64(distSqr2-distSqr1)/25.0
}

// calculatePressure is the barrier between two aquifers: how hard the rock
// between them resists being carved open. barrierNoise memoises the noise
// sample across the (up to three) pressure evaluations at one position, exactly
// as vanilla's MutableDouble does.
func (a *Aquifer) calculatePressure(x, y, z int, barrierNoise *float64, s1, s2 FluidStatus) float64 {
	type1 := s1.At(y)
	type2 := s2.At(y)
	if (type1 == blockLava && type2 == blockWater) || (type1 == blockWater && type2 == blockLava) {
		return 2.0
	}
	fluidYDiff := s1.Level - s2.Level
	if fluidYDiff < 0 {
		fluidYDiff = -fluidYDiff
	}
	if fluidYDiff == 0 {
		return 0.0
	}
	averageFluidY := 0.5 * float64(s1.Level+s2.Level)
	howFarAboveAverage := float64(y) + 0.5 - averageFluidY
	baseValue := float64(fluidYDiff) / 2.0
	// Distance from the barrier's edge towards its middle; the biases below are
	// vanilla's, and they are asymmetric: rock reaches much further down from a
	// fluid surface than up from it.
	distanceFromEdge := baseValue - math.Abs(howFarAboveAverage)
	var gradient float64
	if howFarAboveAverage > 0 {
		if centerPoint := 0.0 + distanceFromEdge; centerPoint > 0 {
			gradient = centerPoint / 1.5
		} else {
			gradient = centerPoint / 2.5
		}
	} else {
		if centerPoint := 3.0 + distanceFromEdge; centerPoint > 0 {
			gradient = centerPoint / 3.0
		} else {
			gradient = centerPoint / 10.0
		}
	}
	var noiseValue float64
	if gradient >= -2.0 && gradient <= 2.0 {
		if math.IsNaN(*barrierNoise) {
			*barrierNoise = a.od.Barrier.Compute(FunctionContext{X: float64(x), Y: float64(y), Z: float64(z)})
		}
		noiseValue = *barrierNoise
	}
	return 2.0 * (noiseValue + gradient)
}

func (a *Aquifer) globalAt(x, y, z int) FluidStatus {
	if a.isDefaultOverworld {
		if y < -54 {
			return FluidStatus{Level: -54, Type: blockLava}
		}
		return FluidStatus{Level: 63, Type: blockWater}
	}
	return a.global(x, y, z)
}

// computeFluidCached decides one aquifer centre's fluid level and type, using
// the per-worker stack cache for preliminary surface levels and 5x5 quart
// erosion lookups.
func (a *Aquifer) computeFluidCached(x, y, z int, cache *aquiferWorkerCache, erosionCache2D *cache2D) FluidStatus {
	global := a.globalAt(x, y, z)
	topOfCell := y + aquiferYSpacing
	bottomOfCell := y - aquiferYSpacing
	surfaceAtCentreIsUnderFluid := false

	// Probe offset {0, 0} first (start == true).
	preliminary0 := cache.prelimAt(a.od, x, z)
	adjusted0 := adjustSurfaceLevel(preliminary0)
	if bottomOfCell > adjusted0 {
		return global
	}
	pokes0 := topOfCell > adjusted0
	if atSurface := a.globalAt(x, adjusted0, z); atSurface.At(adjusted0) != blockAir {
		surfaceAtCentreIsUnderFluid = true
		if pokes0 {
			return atSurface
		}
	}
	lowestPreliminarySurface := preliminary0

	// Probe remaining 12 offsets (start == false).
	for k := 1; k < len(surfaceSamplingOffsets); k++ {
		off := surfaceSamplingOffsets[k]
		sampleX := x + off[0]*16
		sampleZ := z + off[1]*16
		preliminary := cache.prelimAt(a.od, sampleX, sampleZ)
		adjusted := adjustSurfaceLevel(preliminary)
		if topOfCell > adjusted {
			if atSurface := a.globalAt(sampleX, adjusted, sampleZ); atSurface.At(adjusted) != blockAir {
				// Breaking the surface under an ocean: take the ocean's level,
				// so sea floors do not dry out.
				return atSurface
			}
		}
		if preliminary < lowestPreliminarySurface {
			lowestPreliminarySurface = preliminary
		}
	}
	level := a.computeSurfaceLevelCached(x, y, z, global, lowestPreliminarySurface, surfaceAtCentreIsUnderFluid, cache, erosionCache2D)
	return FluidStatus{Level: level, Type: a.computeFluidType(x, y, z, global, level)}
}

func adjustSurfaceLevel(preliminarySurfaceLevel int) int { return preliminarySurfaceLevel + 8 }

// computeSurfaceLevelCached picks the aquifer's fluid level: the global one when
// the floodedness noise says "fully flooded", a randomised low one when it says
// "partially", and nothing at all otherwise — which is what leaves caves dry.
func (a *Aquifer) computeSurfaceLevelCached(x, y, z int, global FluidStatus, lowestPreliminarySurface int, surfaceAtCentreIsUnderFluid bool, cache *aquiferWorkerCache, erosionCache2D *cache2D) int {
	var partiallyFloodedness, fullyFloodedness float64
	if a.isDeepDarkRegionCached(x, y, z, cache, erosionCache2D) {
		// The deep dark is never flooded.
		partiallyFloodedness, fullyFloodedness = -1.0, -1.0
	} else {
		ctx := FunctionContext{X: float64(x), Y: float64(y), Z: float64(z)}
		distanceBelowSurface := lowestPreliminarySurface + 8 - y
		floodednessFactor := 0.0
		if surfaceAtCentreIsUnderFluid {
			floodednessFactor = clampedMap(float64(distanceBelowSurface), 0.0, 64.0, 1.0, 0.0)
		}
		floodednessNoise := clamp(a.od.FluidLevelFloodedness.Compute(ctx), -1.0, 1.0)
		fullyFloodedThreshold := mapRange(floodednessFactor, 1.0, 0.0, -0.3, 0.8)
		partiallyFloodedThreshold := mapRange(floodednessFactor, 1.0, 0.0, -0.8, 0.4)
		partiallyFloodedness = floodednessNoise - partiallyFloodedThreshold
		fullyFloodedness = floodednessNoise - fullyFloodedThreshold
	}
	switch {
	case fullyFloodedness > 0:
		return global.Level
	case partiallyFloodedness > 0:
		return a.computeRandomizedFluidSurfaceLevel(x, y, z, lowestPreliminarySurface)
	default:
		return WayBelowMinY
	}
}

// computeRandomizedFluidSurfaceLevel puts the water table somewhere in the
// middle of a 40-block-tall cell, nudged by the spread noise and quantised to
// three blocks so neighbouring cells share levels often enough to connect.
func (a *Aquifer) computeRandomizedFluidSurfaceLevel(x, y, z, lowestPreliminarySurface int) int {
	const cellHeight, maxSpread = 40, 10
	cellX := x >> 4
	cellY := floorDiv40(y)
	cellZ := z >> 4
	middleY := cellY*cellHeight + cellHeight/2
	spread := a.od.FluidLevelSpread.Compute(FunctionContext{X: float64(cellX), Y: float64(cellY), Z: float64(cellZ)}) * maxSpread
	return min(lowestPreliminarySurface, middleY+quantizeToMultiple(spread, 3))
}

// computeFluidType turns deep aquifers into lava lakes.
func (a *Aquifer) computeFluidType(x, y, z int, global FluidStatus, fluidSurfaceLevel int) uint16 {
	if fluidSurfaceLevel > -10 || fluidSurfaceLevel == WayBelowMinY || global.Type == blockLava {
		return global.Type
	}
	lavaNoise := a.od.Lava.Compute(FunctionContext{
		X: float64(x >> 6),
		Y: float64(floorDiv40(y)),
		Z: float64(z >> 6),
	})
	if math.Abs(lavaNoise) > 0.3 {
		return blockLava
	}
	return global.Type
}

// isDeepDarkRegion is OverworldBiomeBuilder.isDeepDarkRegion evaluated through
// NoiseChunk's wrapped NoiseRouter.
func (a *Aquifer) isDeepDarkRegion(x, y, z int) bool {
	if a.od.Erosion == nil || a.od.Depth == nil {
		return false
	}
	qx, qz := x>>2, z>>2
	fx, fz := float64(x), float64(z)
	if qx >= a.firstNoiseX && qx <= a.firstNoiseX+4 &&
		qz >= a.firstNoiseZ && qz <= a.firstNoiseZ+4 {
		fx, fz = float64(qx<<2), float64(qz<<2)
	}
	ctx := FunctionContext{X: fx, Y: float64(y), Z: fz}
	return a.od.Erosion.Compute(ctx) < deepDarkErosionMax && a.od.Depth.Compute(ctx) > deepDarkDepthMin
}

// isDeepDarkRegionCached is OverworldBiomeBuilder.isDeepDarkRegion evaluated
// through NoiseChunk's wrapped NoiseRouter: inside the chunk's 5x5 quart
// FlatCache window [firstNoiseX..firstNoiseX+4] x [firstNoiseZ..firstNoiseZ+4],
// flat_cache nodes read quart-aligned X/Z while depth's y_clamped_gradient
// still uses exact Y.
//
// Inside the 5x5 quart window, the Erosion threshold result is memoized per
// worker; outside it, unaligned jittered coordinates probe cache2D read-only
// and fall through to inner.Compute without allocating or evicting shared
// quart-aligned cache2D slots.
func (a *Aquifer) isDeepDarkRegionCached(x, y, z int, cache *aquiferWorkerCache, erosionCache2D *cache2D) bool {
	if a.od.Erosion == nil || a.od.Depth == nil {
		return false
	}
	qx, qz := x>>2, z>>2
	dqx := qx - a.firstNoiseX
	dqz := qz - a.firstNoiseZ
	if uint(dqx) <= 4 && uint(dqz) <= 4 {
		fx, fz := float64(qx<<2), float64(qz<<2)
		qIdx := dqz*5 + dqx
		state := cache.erosionQuart[qIdx]
		if state == 0 {
			if a.od.Erosion.Compute(FunctionContext{X: fx, Y: 0, Z: fz}) < deepDarkErosionMax {
				state = 2
			} else {
				state = 1
			}
			cache.erosionQuart[qIdx] = state
		}
		if state != 2 {
			return false
		}
		return a.od.Depth.Compute(FunctionContext{X: fx, Y: float64(y), Z: fz}) > deepDarkDepthMin
	}

	fx, fz := float64(x), float64(z)
	var erosion float64
	if erosionCache2D != nil {
		xb := math.Float64bits(fx)
		zb := math.Float64bits(fz)
		ix := uint64(int64(fx))
		iz := uint64(int64(fz))
		hx := (ix ^ ((ix >> 6) & 3)) & (cache2DWidth - 1)
		hz := (iz ^ ((iz >> 6) & 3)) & (cache2DWidth - 1)
		slot := (hx << 6) | hz
		if ent := erosionCache2D.slots[slot].Load(); ent != nil && ent.xb == xb && ent.zb == zb {
			erosion = ent.val
		} else {
			erosion = erosionCache2D.inner.Compute(FunctionContext{X: fx, Y: 0, Z: fz})
		}
	} else {
		erosion = a.od.Erosion.Compute(FunctionContext{X: fx, Y: float64(y), Z: fz})
	}
	if erosion >= deepDarkErosionMax {
		return false
	}
	return a.od.Depth.Compute(FunctionContext{X: fx, Y: float64(y), Z: fz}) > deepDarkDepthMin
}

// ---- grid arithmetic ---------------------------------------------------

func aquiferGridX(blockCoord int) int { return blockCoord >> 4 }
func aquiferGridZ(blockCoord int) int { return blockCoord >> 4 }
func aquiferGridY(blockCoord int) int {
	if blockCoord >= 0 {
		return blockCoord / aquiferYSpacing
	}
	return (blockCoord - (aquiferYSpacing - 1)) / aquiferYSpacing
}
func fromAquiferGridX(grid, offset int) int { return grid<<4 + offset }
func fromAquiferGridZ(grid, offset int) int { return grid<<4 + offset }
func fromAquiferGridY(grid, offset int) int { return grid*aquiferYSpacing + offset }

func floorDiv40(v int) int {
	if v >= 0 {
		return v / 40
	}
	return (v - 39) / 40
}

// floorDivInt is Math.floorDiv: division rounding towards negative infinity.
func floorDivInt(a, b int) int {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

// quantizeToMultiple is Mth.quantize: round down to a multiple of factor.
func quantizeToMultiple(value float64, factor int) int {
	return int(math.Floor(value/float64(factor))) * factor
}

// mapRange is Mth.map: an unclamped linear remap (clampedMap is the clamped one).
func mapRange(value, from0, to0, from1, to1 float64) float64 {
	t := (value - from0) / (to0 - from0)
	return from1 + t*(to1-from1)
}
