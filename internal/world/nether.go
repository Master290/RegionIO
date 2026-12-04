package world

import (
	"math"
	"strconv"
	"sync"
	"sync/atomic"

	"regionio/internal/worldgen"
)

// Nether block-state constants from blocks.json (26.1.2).
const (
	StateNetherrack      uint16 = 6997
	StateSoulSand        uint16 = 6998
	StateSoulSoil        uint16 = 6999
	StateBasalt          uint16 = 7001
	StateCaveAir         uint16 = 15293
	StateMagmaBlock      uint16 = 14845
	StateNetherWartBlock uint16 = 14846
	StateWarpedNylium    uint16 = 20957
	StateWarpedWartBlock uint16 = 20959
	StateShroomlight     uint16 = 20962
	StateCrimsonNylium   uint16 = 20974
	StateBlackstone      uint16 = 21831
)

func isNetherAir(st uint16) bool {
	return st == StateAir || st == StateCaveAir
}

// Noise cell dimensions for the Nether (size_horizontal=1 -> 4 wide,
// size_vertical=2 -> 8 tall, min_y=0, height=128 -> 16 cells tall).
const (
	netherMinY        = 0
	netherHeight      = 128
	netherCellWidth   = 4
	netherCellHeight  = 8
	netherCellsXZ     = 16 / netherCellWidth            // 4
	netherCellsY      = netherHeight / netherCellHeight // 16
	netherSections    = netherHeight / 16               // 8
	netherStartSec    = (netherMinY - MinY) >> 4        // 4
	netherDimSections = 16                              // NetherDimensionType.Height (256) / 16
)

// netherCornerGrid is indexed as [ix][iz][iy] so vertical column fills walk
// contiguous 17-element Y strips and corner sampling keeps each (wx, wz)
// column hot across all 17 vertical corners.
type netherCornerGrid [netherCellsXZ + 1][netherCellsXZ + 1][netherCellsY + 1]float64

// Exact IEEE-754 cell interpolation fractions (power-of-two denominators).
var (
	netherCellFX = [netherCellWidth]float64{0.0, 0.25, 0.5, 0.75}
	netherCellFY = [netherCellHeight]float64{0.0, 0.125, 0.25, 0.375, 0.5, 0.625, 0.75, 0.875}
)

// squeeze64 computes Squeeze(0.64 * v) with bit-identical IEEE-754 arithmetic
// to worldgen's unaryOp(Squeeze, binaryOp(Mul, Constant(0.64), Interpolated)).
func squeeze64(v float64) float64 {
	d := 0.64 * v
	if d < -1.0 {
		d = -1.0
	} else if d > 1.0 {
		d = 1.0
	}
	return d/2.0 - d*d*d/24.0
}

// isStandardSqueeze64Final verifies that od.Final matches squeeze64(interp[0])
// across representative probe points so Nether/End hot loops can evaluate
// Squeeze(0.64 * interp[0]) directly without per-block virtual dispatch.
func isStandardSqueeze64Final(od *worldgen.OverworldDensity) bool {
	if od == nil || od.Final == nil || len(od.Interpolated) != 1 {
		return false
	}
	probes := [4]float64{-2.0, -0.5, 0.5, 2.0}
	var buf [1]float64
	for i, v := range probes {
		buf[0] = v
		ctx := worldgen.FunctionContext{X: float64(i * 17), Y: float64(i * 31), Z: float64(i * -13)}.WithInterp(buf[:])
		if math.Float64bits(od.Final.Compute(ctx)) != math.Float64bits(squeeze64(v)) {
			return false
		}
	}
	return true
}

type netherBlockIDs struct {
	quartzOre           uint16
	goldOre             uint16
	ancientDebris       uint16
	fire                uint16
	soulFire            uint16
	crimsonStem         uint16
	warpedStem          uint16
	crimsonRoots        uint16
	warpedRoots         uint16
	netherSprouts       uint16
	crimsonFungus       uint16
	warpedFungus        uint16
	weepingVinesPlant   uint16
	weepingVines        [26]uint16
	twistingVinesPlant  uint16
	twistingVines       [26]uint16
	boneBlock           uint16
	brownMushroom       uint16
	redMushroom         uint16
	deltaCannotReplace  []bool
	basaltCannotPlaceOn []bool
}

var (
	netherBlocksOnce sync.Once
	netherBlocks     netherBlockIDs
)

func loadNetherBlocks() *netherBlockIDs {
	netherBlocksOnce.Do(func() {
		stateByIDOnce.Do(buildStateTable)
		def := func(name string, fallback uint16) uint16 {
			if id, ok := defaultByName[name]; ok {
				return id
			}
			return fallback
		}
		netherBlocks.quartzOre = def("minecraft:nether_quartz_ore", StateNetherrack)
		netherBlocks.goldOre = def("minecraft:nether_gold_ore", StateNetherrack)
		netherBlocks.ancientDebris = def("minecraft:ancient_debris", StateNetherrack)
		netherBlocks.fire = def("minecraft:fire", StateAir)
		netherBlocks.soulFire = def("minecraft:soul_fire", StateAir)
		netherBlocks.crimsonStem = def("minecraft:crimson_stem", StateOakLog)
		netherBlocks.warpedStem = def("minecraft:warped_stem", StateOakLog)
		netherBlocks.crimsonRoots = def("minecraft:crimson_roots", StateAir)
		netherBlocks.warpedRoots = def("minecraft:warped_roots", StateAir)
		netherBlocks.netherSprouts = def("minecraft:nether_sprouts", StateAir)
		netherBlocks.crimsonFungus = def("minecraft:crimson_fungus", StateAir)
		netherBlocks.warpedFungus = def("minecraft:warped_fungus", StateAir)
		netherBlocks.weepingVinesPlant = def("minecraft:weeping_vines_plant", StateAir)
		netherBlocks.twistingVinesPlant = def("minecraft:twisting_vines_plant", StateAir)
		netherBlocks.boneBlock = def("minecraft:bone_block", StateNetherrack)
		netherBlocks.brownMushroom = def("minecraft:brown_mushroom", StateAir)
		netherBlocks.redMushroom = def("minecraft:red_mushroom", StateAir)

		defWeep := def("minecraft:weeping_vines", StateAir)
		defTwist := def("minecraft:twisting_vines", StateAir)
		for age := 0; age <= 25; age++ {
			props := map[string]string{"age": strconv.Itoa(age)}
			if id, ok := nameToStateID("minecraft:weeping_vines", props); ok {
				netherBlocks.weepingVines[age] = id
			} else {
				netherBlocks.weepingVines[age] = defWeep
			}
			if id, ok := nameToStateID("minecraft:twisting_vines", props); ok {
				netherBlocks.twistingVines[age] = id
			} else {
				netherBlocks.twistingVines[age] = defTwist
			}
		}

		// DeltaFeature.CANNOT_REPLACE (26.1.2):
		// BEDROCK, NETHER_BRICKS, NETHER_BRICK_FENCE, NETHER_BRICK_STAIRS, NETHER_WART, CHEST, SPAWNER.
		netherBlocks.deltaCannotReplace = make([]bool, totalBlockStates)
		for _, name := range []string{
			"minecraft:bedrock",
			"minecraft:nether_bricks",
			"minecraft:nether_brick_fence",
			"minecraft:nether_brick_stairs",
			"minecraft:nether_wart",
			"minecraft:chest",
			"minecraft:spawner",
		} {
			for _, id := range idsByName[name] {
				if int(id) < len(netherBlocks.deltaCannotReplace) {
					netherBlocks.deltaCannotReplace[id] = true
				}
			}
		}

		// BasaltColumnsFeature.CANNOT_PLACE_ON (26.1.2):
		// LAVA, BEDROCK, MAGMA_BLOCK, SOUL_SAND, NETHER_BRICKS, NETHER_BRICK_FENCE,
		// NETHER_BRICK_STAIRS, NETHER_WART, CHEST, SPAWNER.
		netherBlocks.basaltCannotPlaceOn = make([]bool, totalBlockStates)
		for _, name := range []string{
			"minecraft:lava",
			"minecraft:bedrock",
			"minecraft:magma_block",
			"minecraft:soul_sand",
			"minecraft:nether_bricks",
			"minecraft:nether_brick_fence",
			"minecraft:nether_brick_stairs",
			"minecraft:nether_wart",
			"minecraft:chest",
			"minecraft:spawner",
		} {
			for _, id := range idsByName[name] {
				if int(id) < len(netherBlocks.basaltCannotPlaceOn) {
					netherBlocks.basaltCannotPlaceOn[id] = true
				}
			}
		}
	})
	return &netherBlocks
}

var (
	defaultNetherGenOnce sync.Once
	defaultNetherGen     Generator
)

func netherGeneratorInputs(seed int64) (*worldgen.OverworldDensity, *worldgen.Carver, *worldgen.StructureSets) {
	od, err := worldgen.LoadNetherFinalDensity(seed)
	if err != nil {
		panic("world: loading nether density: " + err.Error())
	}
	carver, err := worldgen.NewNetherCarver(od, seed)
	if err != nil {
		panic("world: loading nether carver: " + err.Error())
	}
	initNetherCarverReplaceable(carver.ReplaceableBlocks())
	sets, _ := worldgen.LoadStructureSets()
	return od, carver, sets
}

const maxNetherTerrainCacheEntries = 512

type netherCachedTerrain struct {
	bt   baseTerrain
	topY *worldgenTopY
}

type netherTerrainCache struct {
	mu      sync.RWMutex
	entries map[[2]int32]netherCachedTerrain
}

func newNetherTerrainCache() *netherTerrainCache {
	return &netherTerrainCache{
		entries: make(map[[2]int32]netherCachedTerrain, maxNetherTerrainCacheEntries),
	}
}

func (tc *netherTerrainCache) getOrGenerateEntry(od *worldgen.OverworldDensity, carver *worldgen.Carver, sets *worldgen.StructureSets, seed int64, cx, cz int32) netherCachedTerrain {
	if tc == nil {
		bt := generateNetherBaseTerrainWithSets(od, carver, sets, seed, cx, cz)
		return netherCachedTerrain{bt: bt, topY: freezeWorldgenTopY(bt.c)}
	}
	key := [2]int32{cx, cz}
	tc.mu.RLock()
	if hit, ok := tc.entries[key]; ok {
		tc.mu.RUnlock()
		return hit
	}
	tc.mu.RUnlock()

	bt := generateNetherBaseTerrainWithSets(od, carver, sets, seed, cx, cz)
	entry := netherCachedTerrain{bt: bt, topY: freezeWorldgenTopY(bt.c)}

	tc.mu.Lock()
	if existing, ok := tc.entries[key]; ok {
		tc.mu.Unlock()
		return existing
	}
	if len(tc.entries) >= maxNetherTerrainCacheEntries {
		clear(tc.entries)
	}
	tc.entries[key] = entry
	tc.mu.Unlock()
	return entry
}

func (tc *netherTerrainCache) getOrGenerate(od *worldgen.OverworldDensity, carver *worldgen.Carver, sets *worldgen.StructureSets, seed int64, cx, cz int32) baseTerrain {
	return tc.getOrGenerateEntry(od, carver, sets, seed, cx, cz).bt
}

func (tc *netherTerrainCache) prewarmWindow(od *worldgen.OverworldDensity, carver *worldgen.Carver, sets *worldgen.StructureSets, seed int64, centerX, centerZ, radius int32) {
	if tc == nil {
		return
	}
	var missing [][2]int32
	tc.mu.RLock()
	for cx := centerX - radius; cx <= centerX+radius; cx++ {
		for cz := centerZ - radius; cz <= centerZ+radius; cz++ {
			key := [2]int32{cx, cz}
			if _, ok := tc.entries[key]; !ok {
				missing = append(missing, key)
			}
		}
	}
	tc.mu.RUnlock()
	if len(missing) == 0 {
		return
	}
	if len(missing) == 1 {
		tc.getOrGenerateEntry(od, carver, sets, seed, missing[0][0], missing[0][1])
		return
	}
	workers := min(len(missing), GeneratorWorkers())
	var idx atomic.Int32
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for {
				i := int(idx.Add(1) - 1)
				if i >= len(missing) {
					return
				}
				tc.getOrGenerateEntry(od, carver, sets, seed, missing[i][0], missing[i][1])
			}
		}()
	}
	wg.Wait()
}

// acquireWindow7x7 populates out[0..48] with the 7x7 cached base terrain window
// around (centerX, centerZ) using a single RLock on the warm hit path.
func (tc *netherTerrainCache) acquireWindow7x7(od *worldgen.OverworldDensity, carver *worldgen.Carver, sets *worldgen.StructureSets, seed int64, centerX, centerZ int32, out *[49]netherCachedTerrain) {
	var missing [49][2]int32
	nMissing := 0
	tc.mu.RLock()
	idx := 0
	for dx := int32(-3); dx <= 3; dx++ {
		sx := centerX + dx
		for dz := int32(-3); dz <= 3; dz++ {
			sz := centerZ + dz
			key := [2]int32{sx, sz}
			if hit, ok := tc.entries[key]; ok {
				out[idx] = hit
			} else {
				out[idx] = netherCachedTerrain{}
				missing[nMissing] = key
				nMissing++
			}
			idx++
		}
	}
	tc.mu.RUnlock()
	if nMissing == 0 {
		return
	}
	if nMissing == 1 {
		tc.getOrGenerateEntry(od, carver, sets, seed, missing[0][0], missing[0][1])
	} else {
		workers := min(nMissing, GeneratorWorkers())
		var next atomic.Int32
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for {
					i := int(next.Add(1) - 1)
					if i >= nMissing {
						return
					}
					tc.getOrGenerateEntry(od, carver, sets, seed, missing[i][0], missing[i][1])
				}
			}()
		}
		wg.Wait()
	}
	// Fill any slots that missed on the initial RLock pass.
	idx = 0
	for dx := int32(-3); dx <= 3; dx++ {
		sx := centerX + dx
		for dz := int32(-3); dz <= 3; dz++ {
			sz := centerZ + dz
			if out[idx].bt.c == nil {
				out[idx] = tc.getOrGenerateEntry(od, carver, sets, seed, sx, sz)
			}
			idx++
		}
	}
}

// netherDecRegionScratch pools the 48 disposable neighbor chunks (and their
// Nether block/biome section arrays) used during 7x7 Nether decoration replay.
// The center chunk (slot 24) is always cloned onto fresh heap memory because it
// is returned to the caller.
type netherDecRegionScratch struct {
	chunks   [48]Chunk
	sections [48][netherSections][sectionVol]uint16
	biomes   [48][netherDimSections][biomeCellsPerSection]uint16
	decList  [49]*Chunk
}

var netherDecRegionScratchPool = sync.Pool{
	New: func() any {
		return &netherDecRegionScratch{}
	},
}

func cloneNetherChunkDetached(src *Chunk) *Chunk {
	clone := &Chunk{
		X:            src.X,
		Z:            src.Z,
		biome:        src.biome,
		customBounds: src.customBounds,
		dimMinY:      src.dimMinY,
		dimHeight:    src.dimHeight,
		noSkylight:   src.noSkylight,
	}
	for i := netherStartSec; i < netherStartSec+netherDimSections; i++ {
		if src.sections[i] != nil {
			sec := *src.sections[i]
			clone.sections[i] = &sec
		}
		if src.biomes[i] != nil {
			bm := *src.biomes[i]
			clone.biomes[i] = &bm
		}
	}
	return clone
}

func cloneNetherNeighborInto(s *netherDecRegionScratch, slot int, src *Chunk) *Chunk {
	dst := &s.chunks[slot]
	*dst = Chunk{
		X:            src.X,
		Z:            src.Z,
		biome:        src.biome,
		customBounds: src.customBounds,
		dimMinY:      src.dimMinY,
		dimHeight:    src.dimHeight,
		noSkylight:   src.noSkylight,
	}
	for off := 0; off < netherDimSections; off++ {
		si := netherStartSec + off
		if src.sections[si] != nil {
			if off < netherSections {
				s.sections[slot][off] = *src.sections[si]
				dst.sections[si] = &s.sections[slot][off]
			} else {
				sec := *src.sections[si]
				dst.sections[si] = &sec
			}
		}
		if src.biomes[si] != nil {
			s.biomes[slot][off] = *src.biomes[si]
			dst.biomes[si] = &s.biomes[slot][off]
		}
	}
	return dst
}

func releaseNetherDecRegionScratch(s *netherDecRegionScratch) {
	if s == nil {
		return
	}
	for i := range s.chunks {
		c := &s.chunks[i]
		c.sections = [SectionCount]*[sectionVol]uint16{}
		c.biomes = [SectionCount]*[biomeCellsPerSection]uint16{}
		c.blockEntities = nil
		c.rawBlockEntities = nil
		c.entities = nil
		c.structureStarts = nil
		c.intersectingStarts = nil
	}
	clear(s.decList[:])
	netherDecRegionScratchPool.Put(s)
}

// NewNetherGenerators constructs the canonical single-chunk and batch Nether
// generators for seed while sharing the immutable density, carver, structure
// placement tables, and base terrain cache.
func NewNetherGenerators(seed int64) (Generator, BatchGenerator) {
	od, carver, sets := netherGeneratorInputs(seed)
	tc := newNetherTerrainCache()
	gen := func(cx, cz int32) *Chunk {
		return generateNetherChunkWithCache(od, carver, sets, tc, seed, cx, cz)
	}
	batch := func(targetX, targetZ int32) (map[[2]int32]*Chunk, error) {
		tc.prewarmWindow(od, carver, sets, seed, targetX, targetZ, 4)
		return buildParallel3x3Batch(targetX, targetZ, gen), nil
	}
	return gen, batch
}

// NewNetherBatchGenerator returns the 3x3 batch generator for the Nether.
func NewNetherBatchGenerator(seed int64) BatchGenerator {
	_, batch := NewNetherGenerators(seed)
	return batch
}

func generateNetherChunk(od *worldgen.OverworldDensity, carver *worldgen.Carver, sets *worldgen.StructureSets, seed int64, cx, cz int32) *Chunk {
	return generateNetherChunkWithCache(od, carver, sets, nil, seed, cx, cz)
}

func generateNetherChunkWithCache(od *worldgen.OverworldDensity, carver *worldgen.Carver, sets *worldgen.StructureSets, tc *netherTerrainCache, seed int64, cx, cz int32) *Chunk {
	var decChunks []*Chunk
	var topYs map[[2]int32]*worldgenTopY
	var regScratch *netherDecRegionScratch
	if tc == nil {
		decChunks = make([]*Chunk, 0, 49)
		var grid [7][7]*Chunk
		workers := min(49, GeneratorWorkers())
		var idx atomic.Int32
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for {
					i := int(idx.Add(1) - 1)
					if i >= 49 {
						return
					}
					dx, dz := i/7, i%7
					sx, sz := cx+int32(dx-3), cz+int32(dz-3)
					grid[dx][dz] = generateNetherBaseTerrainWithSets(od, carver, sets, seed, sx, sz).c
				}
			}()
		}
		wg.Wait()
		for dx := 0; dx < 7; dx++ {
			for dz := 0; dz < 7; dz++ {
				decChunks = append(decChunks, grid[dx][dz])
			}
		}
	} else {
		var window [49]netherCachedTerrain
		tc.acquireWindow7x7(od, carver, sets, seed, cx, cz, &window)
		regScratch = netherDecRegionScratchPool.Get().(*netherDecRegionScratch)
		defer releaseNetherDecRegionScratch(regScratch)
		topYs = make(map[[2]int32]*worldgenTopY, 49)
		slot := 0
		for i := 0; i < 49; i++ {
			entry := window[i]
			src := entry.bt.c
			topYs[[2]int32{src.X, src.Z}] = entry.topY
			if i == 24 {
				regScratch.decList[i] = cloneNetherChunkDetached(src)
			} else {
				regScratch.decList[i] = cloneNetherNeighborInto(regScratch, slot, src)
				slot++
			}
		}
		decChunks = regScratch.decList[:]
	}

	if decReg, err := newDecorationRegionWithTopY(decChunks, topYs); err == nil {
		if err := decReg.replayScheduledNetherWithSources(od, seed, cx, cz, nil); err != nil {
			panic(err)
		}
		if center := decReg.chunks[[2]int32{cx, cz}]; center != nil {
			return center
		}
	}
	return decChunks[24]
}
