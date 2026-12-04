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

// netherGenScratch holds all transient per-chunk buffers for Nether base
// terrain generation so steady-state generation allocates zero scratch buffers.
type netherGenScratch struct {
	columns      [16][16][netherHeight]uint16
	grids        []netherCornerGrid
	interp       [16][16]float64
	interpExtra  [16][]float64
	worldSurface [16][16]int
	carveView    netherCarveView
}

func (s *netherGenScratch) workerInterp(workerID, n int) []float64 {
	if n <= len(s.interp[workerID]) {
		return s.interp[workerID][:n]
	}
	if cap(s.interpExtra[workerID]) < n {
		s.interpExtra[workerID] = make([]float64, n)
	}
	return s.interpExtra[workerID][:n]
}

var netherGenScratchPool = sync.Pool{
	New: func() any {
		return &netherGenScratch{}
	},
}

func acquireNetherScratch(nGrids int) *netherGenScratch {
	s := netherGenScratchPool.Get().(*netherGenScratch)
	if cap(s.grids) < nGrids {
		s.grids = make([]netherCornerGrid, nGrids)
	} else {
		s.grids = s.grids[:nGrids]
	}
	return s
}

func releaseNetherScratch(s *netherGenScratch) {
	if s == nil {
		return
	}
	s.carveView = netherCarveView{}
	netherGenScratchPool.Put(s)
}

func buildNetherChunkBeardifier(od *worldgen.OverworldDensity, sets *worldgen.StructureSets, seed int64, cx, cz int32) *chunkBeardifier {
	if od == nil || sets == nil {
		return nil
	}
	chunkMinX := int(cx) * 16
	chunkMinZ := int(cz) * 16
	closeBox := msBox{
		minX: chunkMinX - 12,
		minY: -1 << 20,
		minZ: chunkMinZ - 12,
		maxX: chunkMinX + 15 + 12,
		maxY: 1 << 20,
		maxZ: chunkMinZ + 15 + 12,
	}

	var rigids []beardifierRigid
	var affected msBox
	hasAffected := false
	includeBox := func(b msBox) {
		if !hasAffected {
			affected = b
			hasAffected = true
		} else {
			affected = msEncapsulate(affected, b)
		}
	}

	if fossilSet := sets.Sets["minecraft:nether_fossils"]; fossilSet != nil && fossilSet.Placement != nil && fossilSet.Placement.RandomSpread != nil && fossilSet.Placement.RandomSpread.Spacing > 0 {
		rs := fossilSet.Placement.RandomSpread
		spacing := int32(rs.Spacing)
		minGX := floorDiv32(cx-2, spacing)
		maxGX := floorDiv32(cx+2, spacing)
		minGZ := floorDiv32(cz-2, spacing)
		maxGZ := floorDiv32(cz+2, spacing)
		for gx := minGX; gx <= maxGX; gx++ {
			for gz := minGZ; gz <= maxGZ; gz++ {
				cand := rs.PotentialChunk(seed, gx*spacing, gz*spacing)
				sx, sz := cand[0], cand[1]
				if sx < cx-2 || sx > cx+2 || sz < cz-2 || sz > cz+2 {
					continue
				}
				stub := NetherFossilGenerationPoint(od, sets, seed, sx, sz)
				if stub == nil || !msBoxesIntersect(stub.Box, closeBox) {
					continue
				}
				rigids = append(rigids, beardifierRigid{
					box:              stub.Box,
					groundLevelDelta: 0,
					adaptation:       "beard_thin",
				})
				includeBox(stub.Box)
			}
		}
	} else {
		for sx := cx - 2; sx <= cx+2; sx++ {
			for sz := cz - 2; sz <= cz+2; sz++ {
				stub := NetherFossilGenerationPoint(od, sets, seed, sx, sz)
				if stub == nil || !msBoxesIntersect(stub.Box, closeBox) {
					continue
				}
				rigids = append(rigids, beardifierRigid{
					box:              stub.Box,
					groundLevelDelta: 0,
					adaptation:       "beard_thin",
				})
				includeBox(stub.Box)
			}
		}
	}

	if def := sets.Structures["minecraft:bastion_remnant"]; def != nil && def.TerrainAdaptation != "" && def.TerrainAdaptation != "none" {
		checkComplexChunk := func(sx, sz int32) {
			stub, ok := FindStructureSetStart(od, sets, "minecraft:nether_complexes", seed, sx, sz)
			if !ok || stub == nil || stub.StructureName != "minecraft:bastion_remnant" {
				return
			}
			jStart, cached := getCachedJigsawStart(seed, "minecraft:nether_complexes", sx, sz)
			if !cached {
				var err error
				jStart, err = BuildJigsawStart(od, sets, def, seed, sx, sz, nil)
				if err != nil {
					jStart = nil
				}
				putCachedJigsawStart(seed, "minecraft:nether_complexes", sx, sz, jStart)
			}
			if jStart == nil || !msBoxesIntersect(jStart.Box, closeBox) {
				return
			}
			for _, p := range jStart.Pieces {
				if p.Element.Projection == "rigid" && msBoxesIntersect(p.Box, closeBox) {
					rigids = append(rigids, beardifierRigid{
						box:              p.Box,
						groundLevelDelta: p.GroundLevelDelta,
						adaptation:       def.TerrainAdaptation,
					})
					includeBox(p.Box)
				}
			}
		}
		if complexSet := sets.Sets["minecraft:nether_complexes"]; complexSet != nil && complexSet.Placement != nil && complexSet.Placement.RandomSpread != nil && complexSet.Placement.RandomSpread.Spacing > 0 {
			rs := complexSet.Placement.RandomSpread
			spacing := int32(rs.Spacing)
			minGX := floorDiv32(cx-6, spacing)
			maxGX := floorDiv32(cx+6, spacing)
			minGZ := floorDiv32(cz-6, spacing)
			maxGZ := floorDiv32(cz+6, spacing)
			for gx := minGX; gx <= maxGX; gx++ {
				for gz := minGZ; gz <= maxGZ; gz++ {
					cand := rs.PotentialChunk(seed, gx*spacing, gz*spacing)
					sx, sz := cand[0], cand[1]
					if sx < cx-6 || sx > cx+6 || sz < cz-6 || sz > cz+6 {
						continue
					}
					checkComplexChunk(sx, sz)
				}
			}
		} else {
			for sx := cx - 6; sx <= cx+6; sx++ {
				for sz := cz - 6; sz <= cz+6; sz++ {
					checkComplexChunk(sx, sz)
				}
			}
		}
	}

	if !hasAffected {
		return nil
	}
	affected.minX -= 24
	affected.minY -= 24
	affected.minZ -= 24
	affected.maxX += 24
	affected.maxY += 24
	affected.maxZ += 24
	return &chunkBeardifier{
		affectedBox: affected,
		rigids:      rigids,
	}
}

// generateNetherBaseTerrain builds the noise, surface, and carved base terrain
// for Nether chunk (cx, cz).
func generateNetherBaseTerrain(od *worldgen.OverworldDensity, carver *worldgen.Carver, seed int64, cx, cz int32) baseTerrain {
	return generateNetherBaseTerrainWithSets(od, carver, nil, seed, cx, cz)
}

func generateNetherBaseTerrainWithSets(od *worldgen.OverworldDensity, carver *worldgen.Carver, sets *worldgen.StructureSets, seed int64, cx, cz int32) baseTerrain {
	baseX, baseZ := int(cx)*16, int(cz)*16
	beard := buildNetherChunkBeardifier(od, sets, seed, cx, cz)

	nInterp := len(od.Interpolated)
	scratch := acquireNetherScratch(nInterp)
	defer releaseNetherScratch(scratch)
	grids := scratch.grids

	// Sample the 5x5x17 cell-corner grid. Walking (ix, iz) outer and iy inner
	// writes sequentially into netherCornerGrid[ix][iz][iy] and uses bounded
	// parallelism so worker 0 runs inline on the calling goroutine.
	const cornerCols = (netherCellsXZ + 1) * (netherCellsXZ + 1) // 25
	cornerWorkers := genParallelWorkers(cornerCols)
	if cornerWorkers == 1 {
		for ix := 0; ix <= netherCellsXZ; ix++ {
			wx := float64(baseX + ix*netherCellWidth)
			for iz := 0; iz <= netherCellsXZ; iz++ {
				wz := float64(baseZ + iz*netherCellWidth)
				for iy := 0; iy <= netherCellsY; iy++ {
					ctx := worldgen.FunctionContext{X: wx, Y: float64(netherMinY + iy*netherCellHeight), Z: wz}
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
				ix := col / (netherCellsXZ + 1)
				iz := col % (netherCellsXZ + 1)
				wx := float64(baseX + ix*netherCellWidth)
				wz := float64(baseZ + iz*netherCellWidth)
				for iy := 0; iy <= netherCellsY; iy++ {
					ctx := worldgen.FunctionContext{X: wx, Y: float64(netherMinY + iy*netherCellHeight), Z: wz}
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

	// Precompute the 6x6 biome quart window once for both the chunk's 4x4 biomes
	// (interior [1..4][1..4]) and lock-free zoomed biome lookups during surface
	// rules and carving.
	zoomed := newNetherZoomedBiomes(od, seed, cx, cz)
	defer releaseNetherZoomedBiomes(zoomed)

	biomeName := new([16][16]string)
	var qBiomeIDs [biomeCellsXZ][biomeCellsXZ]uint16
	firstBiomeID := biomeID(zoomed.names[1][1])
	uniformChunkBiome := true
	for bx := 0; bx < biomeCellsXZ; bx++ {
		lx0 := bx * biomeCellSize
		for bz := 0; bz < biomeCellsXZ; bz++ {
			lz0 := bz * biomeCellSize
			name := zoomed.names[bx+1][bz+1]
			bID := biomeID(name)
			qBiomeIDs[bx][bz] = bID
			if bID != firstBiomeID {
				uniformChunkBiome = false
			}
			for dx := 0; dx < biomeCellSize; dx++ {
				for dz := 0; dz < biomeCellSize; dz++ {
					biomeName[lx0+dx][lz0+dz] = name
				}
			}
		}
	}

	c := NewDimensionChunk(cx, cz, firstBiomeID, NetherDimensionType)
	surfaceRule, ruleErr := od.SurfaceRule()

	columns := &scratch.columns
	worldSurface := &scratch.worldSurface
	fastSqueeze := isStandardSqueeze64Final(od)

	colWorkers := genParallelWorkers(16)
	if colWorkers == 1 {
		interp := scratch.workerInterp(0, nInterp)
		for lx := 0; lx < 16; lx++ {
			for lz := 0; lz < 16; lz++ {
				worldSurface[lx][lz] = fillNetherColumn(od, grids, interp, beard, fastSqueeze, &columns[lx][lz], baseX+lx, baseZ+lz, lx, lz)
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
					worldSurface[lx][lz] = fillNetherColumn(od, grids, interp, beard, fastSqueeze, &columns[lx][lz], baseX+lx, baseZ+lz, lx, lz)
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

	if ruleErr == nil && surfaceRule != nil {
		surfWorkers := genParallelWorkers(16)
		if surfWorkers == 1 {
			sctx := surfaceRule.AcquireContext()
			sctx.BiomeGetter = zoomed
			defer worldgen.ReleaseSurfaceContext(sctx)
			for lx := 0; lx < 16; lx++ {
				for lz := 0; lz < 16; lz++ {
					applyNetherSurfaceRule(od, surfaceRule, sctx, zoomed, &columns[lx][lz],
						baseX+lx, baseZ+lz, worldSurface[lx][lz], biomeName[lx][lz])
				}
			}
		} else {
			var nextLX atomic.Int32
			runSurfWorker := func() {
				sctx := surfaceRule.AcquireContext()
				sctx.BiomeGetter = zoomed
				defer worldgen.ReleaseSurfaceContext(sctx)
				for {
					lx := int(nextLX.Add(1) - 1)
					if lx >= 16 {
						return
					}
					for lz := 0; lz < 16; lz++ {
						applyNetherSurfaceRule(od, surfaceRule, sctx, zoomed, &columns[lx][lz],
							baseX+lx, baseZ+lz, worldSurface[lx][lz], biomeName[lx][lz])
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
	}

	if carver != nil && ruleErr == nil && surfaceRule != nil {
		carveCtx := surfaceRule.AcquireContext()
		carveCtx.BiomeGetter = zoomed
		scratch.carveView = netherCarveView{
			cols: columns, od: od, rules: surfaceRule,
			sctx: carveCtx, biomes: biomeName,
			worldSurface: worldSurface, baseX: baseX, baseZ: baseZ,
		}
		carver.CarveChunk(&scratch.carveView, nil, int(cx), int(cz))
		worldgen.ReleaseSurfaceContext(carveCtx)
	}

	// Populate the unshared chunk's Nether sections (y = 0..127, si = 4..11)
	// directly in section-major order, avoiding per-block bounds/nil checks.
	for off := 0; off < netherSections; off++ {
		yBase := off << 4
		si := netherStartSec + off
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
	if !uniformChunkBiome {
		fillNetherBiomes3DDirect(c, qBiomeIDs)
	}
	return baseTerrain{
		c:         c,
		biomeName: biomeName,
	}
}

func fillNetherColumn(od *worldgen.OverworldDensity, grids []netherCornerGrid, interp []float64, beard *chunkBeardifier, fastSqueeze bool, out *[netherHeight]uint16, wx, wz, lx, lz int) int {
	cx0 := lx >> 2
	cx1 := cx0 + 1
	cz0 := lz >> 2
	cz1 := cz0 + 1
	fx := netherCellFX[lx&3]
	fz := netherCellFX[lz&3]

	seaLevel := od.SeaLevel
	if seaLevel <= 0 {
		seaLevel = NetherLavaSeaLevel
	}

	// Check once per column whether the beardifier's affectedBox even touches (wx, wz).
	colBeard := beard
	if colBeard != nil && (wx < colBeard.affectedBox.minX || wx > colBeard.affectedBox.maxX || wz < colBeard.affectedBox.minZ || wz > colBeard.affectedBox.maxZ) {
		colBeard = nil
	}

	// Fast path for standard Nether density (len(grids) == 1, Final == Squeeze(0.64 * interp[0])).
	if fastSqueeze {
		g := &grids[0]
		c00 := lerpf(fx, g[cx0][cz0][0], g[cx1][cz0][0])
		c01 := lerpf(fx, g[cx0][cz1][0], g[cx1][cz1][0])
		worldSurface := netherMinY - 1
		for cy0 := 0; cy0 < netherCellsY; cy0++ {
			cy1 := cy0 + 1
			c10 := lerpf(fx, g[cx0][cz0][cy1], g[cx1][cz0][cy1])
			c11 := lerpf(fx, g[cx0][cz1][cy1], g[cx1][cz1][cy1])
			baseY := cy0 * netherCellHeight

			if colBeard == nil {
				if c00 > 1e-300 && c10 > 1e-300 && c01 > 1e-300 && c11 > 1e-300 {
					for ly := 0; ly < netherCellHeight; ly++ {
						out[baseY+ly] = StateNetherrack
					}
					worldSurface = baseY + netherCellHeight - 1
					c00, c01 = c10, c11
					continue
				}
				if c00 <= 0 && c10 <= 0 && c01 <= 0 && c11 <= 0 {
					if baseY+netherCellHeight <= seaLevel {
						for ly := 0; ly < netherCellHeight; ly++ {
							out[baseY+ly] = StateLava
						}
						worldSurface = baseY + netherCellHeight - 1
					} else if baseY >= seaLevel {
						for ly := 0; ly < netherCellHeight; ly++ {
							out[baseY+ly] = StateAir
						}
					} else {
						for ly := 0; ly < netherCellHeight; ly++ {
							y := baseY + ly
							if y < seaLevel {
								out[y] = StateLava
								worldSurface = y
							} else {
								out[y] = StateAir
							}
						}
					}
					c00, c01 = c10, c11
					continue
				}
			}

			d0 := c10 - c00
			d1 := c11 - c01
			for ly := 0; ly < netherCellHeight; ly++ {
				fy := netherCellFY[ly]
				v0 := c00 + fy*d0
				v1 := c01 + fy*d1
				v := v0 + fz*(v1-v0)
				density := squeeze64(v)
				y := baseY + ly
				if colBeard != nil {
					density += colBeard.compute(wx, y, wz)
				}
				var state uint16
				if density > 0 {
					state = StateNetherrack
					worldSurface = y
				} else if y < seaLevel {
					state = StateLava
					worldSurface = y
				} else {
					state = StateAir
				}
				out[y] = state
			}
			c00, c01 = c10, c11
		}
		return worldSurface
	}

	// Generic fallback for any custom density graph.
	nGrids := len(grids)
	var cellsBuf [16]interpCell
	var cells []interpCell
	if nGrids <= len(cellsBuf) {
		cells = cellsBuf[:nGrids]
	} else {
		cells = make([]interpCell, nGrids)
	}
	for n := 0; n < nGrids; n++ {
		g := &grids[n]
		cells[n].c00 = lerpf(fx, g[cx0][cz0][0], g[cx1][cz0][0])
		cells[n].c01 = lerpf(fx, g[cx0][cz1][0], g[cx1][cz1][0])
	}
	interp = interp[:nGrids]
	ctx := worldgen.FunctionContext{X: float64(wx), Z: float64(wz)}.WithInterp(interp)
	worldSurface := netherMinY - 1
	for cy0 := 0; cy0 < netherCellsY; cy0++ {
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
		baseY := cy0 * netherCellHeight
		for ly := 0; ly < netherCellHeight; ly++ {
			fy := netherCellFY[ly]
			for n := range cells {
				c := &cells[n]
				v0 := c.c00 + fy*c.d0
				v1 := c.c01 + fy*c.d1
				interp[n] = v0 + fz*(v1-v0)
			}
			y := baseY + ly
			ctx.Y = float64(y)
			density := od.Final.Compute(ctx)
			if colBeard != nil {
				density += colBeard.compute(wx, y, wz)
			}
			var state uint16
			if density > 0 {
				state = StateNetherrack
				worldSurface = y
			} else if y < seaLevel {
				state = StateLava
				worldSurface = y
			} else {
				state = StateAir
			}
			out[y] = state
		}
		for n := range cells {
			c := &cells[n]
			c.c00 = c.c10
			c.c01 = c.c11
		}
	}
	return worldSurface
}

func applyNetherSurfaceRule(od *worldgen.OverworldDensity, rules *worldgen.SurfaceRuleSet, sctx *worldgen.SurfaceContext, zoomed *netherZoomedBiomes, out *[netherHeight]uint16, wx, wz, topY int, biomeName string) {
	if topY < netherMinY {
		return
	}

	// Defer rules.BeginColumn (6 NormalNoise samples) until a block actually
	// reaches a noise-dependent surface rule (y <= 121 within stone-depth range).
	// Bedrock floor/roof gradients only read sctx.X, sctx.Y, sctx.Z.
	sctx.X, sctx.Z = wx, wz
	begun := false
	surfaceDepth := od.Surface.SurfaceDepth(wx, wz)
	sctx.SeaLevel = od.SeaLevel
	sctx.BiomeName = biomeName
	sctx.MinY = netherMinY
	sctx.SurfaceSecondary = 0
	sctx.SurfaceDepth = surfaceDepth
	sctx.MinSurfaceLevel = netherMinY
	sctx.Steep = false

	// Check if every Y in column (wx, wz) resolves to a single zoomed biome.
	colBiome := ""
	if zoomed != nil {
		colBiome = zoomed.columnUniformBiome(wx, wz)
	}
	isForest := colBiome == "minecraft:crimson_forest" || colBiome == "minecraft:warped_forest"
	isWastes := colBiome == "minecraft:nether_wastes"

	// In vanilla nether.json surface_rule:
	//   - y == 127: always bedrock; y == 0: always bedrock
	//   - y in [123..126]: bedrock_roof gradient / netherrack (no noise_threshold)
	//   - y == 122: always netherrack (y_above below_top 5)
	//   - y in [1..4]: bedrock_floor gradient, falling through to biome rules only if within stone_depth
	//   - y in [5..121]:
	//       * crimson/warped_forest: only stoneDepthAbove == 1 (global floor) can change netherrack
	//       * nether_wastes: only y <= 34 && stoneDepthAbove <= maxDepth can change netherrack
	//       * basalt_deltas / soul_sand_valley / border: only stoneDepthAbove <= maxDepth || stoneDepthBelow <= maxDepth
	maxDepth := 1 + surfaceDepth
	if maxDepth < 1 {
		maxDepth = 1
	}

	stoneDepthAbove := 0
	waterHeight := worldgen.NoWaterAbove
	nextCeilingStoneY := math.MaxInt

	for y := topY; y >= netherMinY; y-- {
		old := out[y]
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
			nextCeilingStoneY = worldgen.WayBelowMinY
			for vy := y - 1; vy >= netherMinY-1; vy-- {
				if vy >= netherMinY && isStoneState(out[vy]) {
					continue
				}
				nextCeilingStoneY = vy + 1
				break
			}
		}
		stoneDepthAbove++
		if old != StateNetherrack {
			continue
		}
		if y == 127 || y == 0 {
			out[y] = StateBedrock
			continue
		}
		if y == 122 {
			continue
		}
		stoneDepthBelow := y - nextCeilingStoneY + 1
		if y >= 5 && y <= 121 {
			if isForest {
				if stoneDepthAbove > 1 {
					skipTo := nextCeilingStoneY
					if skipTo < 5 {
						skipTo = 5
					}
					if skipTo < y {
						stoneDepthAbove += y - skipTo
						y = skipTo
					}
					continue
				}
			} else if isWastes {
				if stoneDepthAbove > maxDepth {
					skipTo := nextCeilingStoneY
					if skipTo < 5 {
						skipTo = 5
					}
					if skipTo < y {
						stoneDepthAbove += y - skipTo
						y = skipTo
					}
					continue
				}
				if y >= 35 {
					skipTo := nextCeilingStoneY
					if skipTo < 35 {
						skipTo = 35
					}
					if skipTo < y {
						stoneDepthAbove += y - skipTo
						y = skipTo
					}
					continue
				}
			} else if stoneDepthAbove > maxDepth && stoneDepthBelow > maxDepth {
				skipTo := nextCeilingStoneY + maxDepth
				if skipTo < 5 {
					skipTo = 5
				}
				if skipTo < y {
					stoneDepthAbove += y - skipTo
					y = skipTo
				}
				continue
			}
			if !begun {
				rules.BeginColumn(sctx, wx, wz)
				begun = true
			}
		} else if y <= 4 && (stoneDepthAbove <= maxDepth || stoneDepthBelow <= maxDepth) {
			if !begun {
				rules.BeginColumn(sctx, wx, wz)
				begun = true
			}
		}
		sctx.Y = y
		sctx.StoneDepthAbove = stoneDepthAbove
		sctx.StoneDepthBelow = stoneDepthBelow
		sctx.WaterHeight = waterHeight
		if state, ok := rules.Apply(sctx); ok {
			out[y] = state
		}
	}
}

type netherZoomedBiomes struct {
	od          *worldgen.OverworldDensity
	zoomSeed    int64
	qx0, qz0    int
	uniform     bool
	uniformName string
	names       [biomeZoomSpan][biomeZoomSpan]string
	quadUniform [biomeZoomSpan - 1][biomeZoomSpan - 1]string
}

var netherZoomedBiomesPool = sync.Pool{
	New: func() any {
		return &netherZoomedBiomes{}
	},
}

func newNetherZoomedBiomes(od *worldgen.OverworldDensity, seed int64, cx, cz int32) *netherZoomedBiomes {
	z := netherZoomedBiomesPool.Get().(*netherZoomedBiomes)
	z.od = od
	z.zoomSeed = obfuscateBiomeSeed(seed)
	z.qx0 = int(cx)*4 - 1
	z.qz0 = int(cz)*4 - 1

	table := worldgen.NetherBiomeTable()
	seaLevel := od.SeaLevel
	uniform := true
	var first string
	for i := 0; i < biomeZoomSpan; i++ {
		wx := (z.qx0 + i) * 4
		for k := 0; k < biomeZoomSpan; k++ {
			wz := (z.qz0 + k) * 4
			pt := worldgen.SampleColumn(od, seaLevel, wx, wz)
			name := table.FindBiome(pt)
			z.names[i][k] = name
			if i == 0 && k == 0 {
				first = name
			} else if name != first {
				uniform = false
			}
		}
	}
	z.uniform = uniform
	z.uniformName = first
	if !uniform {
		for i := 0; i < biomeZoomSpan-1; i++ {
			for k := 0; k < biomeZoomSpan-1; k++ {
				n00 := z.names[i][k]
				if n00 == z.names[i][k+1] && n00 == z.names[i+1][k] && n00 == z.names[i+1][k+1] {
					z.quadUniform[i][k] = n00
				} else {
					z.quadUniform[i][k] = ""
				}
			}
		}
	}
	return z
}

func releaseNetherZoomedBiomes(z *netherZoomedBiomes) {
	if z == nil {
		return
	}
	z.od = nil
	netherZoomedBiomesPool.Put(z)
}

func (z *netherZoomedBiomes) BiomeAt(x, y, zc int) string {
	return z.at(x, y, zc)
}

// columnUniformBiome returns the unique zoomed biome for column (x, zc) across
// all Y if all four surrounding quart cells share that biome, or "" otherwise.
func (z *netherZoomedBiomes) columnUniformBiome(x, zc int) string {
	li := ((x - 2) >> 2) - z.qx0
	ki := ((zc - 2) >> 2) - z.qz0
	if uint(li) < biomeZoomSpan-1 && uint(ki) < biomeZoomSpan-1 {
		if z.uniform {
			return z.uniformName
		}
		return z.quadUniform[li][ki]
	}
	return ""
}

func (z *netherZoomedBiomes) at(x, y, zc int) string {
	li := ((x - 2) >> 2) - z.qx0
	ki := ((zc - 2) >> 2) - z.qz0
	if uint(li) < biomeZoomSpan-1 && uint(ki) < biomeZoomSpan-1 {
		if z.uniform {
			return z.uniformName
		}
		if b := z.quadUniform[li][ki]; b != "" {
			return b
		}
	}
	qx, _, qz := zoomQuart(z.zoomSeed, x, y, zc)
	i, k := qx-z.qx0, qz-z.qz0
	if uint(i) < biomeZoomSpan && uint(k) < biomeZoomSpan {
		return z.names[i][k]
	}
	pt := worldgen.SampleColumn(z.od, z.od.SeaLevel, qx*4, qz*4)
	return worldgen.NetherBiomeTable().FindBiome(pt)
}

func fillNetherBiomes3DDirect(c *Chunk, qBiomeIDs [biomeCellsXZ][biomeCellsXZ]uint16) {
	var secCells [biomeCellsPerSection]uint16
	for by := 0; by < biomeCellsXZ; by++ {
		yOff := by << (biomeCellsXZBits * 2)
		for bz := 0; bz < biomeCellsXZ; bz++ {
			yzOff := yOff | (bz << biomeCellsXZBits)
			for bx := 0; bx < biomeCellsXZ; bx++ {
				secCells[yzOff|bx] = qBiomeIDs[bx][bz]
			}
		}
	}
	for off := 0; off < netherDimSections; off++ {
		buf := new([biomeCellsPerSection]uint16)
		*buf = secCells
		c.biomes[netherStartSec+off] = buf
	}
}

type netherCarveView struct {
	cols         *[16][16][netherHeight]uint16
	od           *worldgen.OverworldDensity
	rules        *worldgen.SurfaceRuleSet
	sctx         *worldgen.SurfaceContext
	biomes       *[16][16]string
	worldSurface *[16][16]int
	baseX, baseZ int
}

func (v *netherCarveView) Block(lx, y, lz int) uint16 {
	if uint(y) >= netherHeight || uint(lx) >= 16 || uint(lz) >= 16 {
		return StateAir
	}
	return v.cols[lx][lz][y]
}

func (v *netherCarveView) SetBlock(lx, y, lz int, state uint16) {
	if uint(y) >= netherHeight || uint(lx) >= 16 || uint(lz) >= 16 {
		return
	}
	v.cols[lx][lz][y] = state
}

func (v *netherCarveView) Replaceable(state uint16) bool {
	return netherCarverReplaceable(state)
}

func (v *netherCarveView) TopMaterial(_, _, _ int, _ bool) (uint16, bool) {
	return 0, false
}

var (
	netherCarverReplaceableOnce sync.Once
	netherCarverReplaceableSet  []bool
)

func initNetherCarverReplaceable(names []string) {
	netherCarverReplaceableOnce.Do(func() {
		stateByIDOnce.Do(buildStateTable)
		netherCarverReplaceableSet = make([]bool, totalBlockStates)
		for _, name := range names {
			for _, id := range idsByName[name] {
				if int(id) < len(netherCarverReplaceableSet) {
					netherCarverReplaceableSet[id] = true
				}
			}
		}
	})
}

func netherCarverReplaceable(state uint16) bool {
	if int(state) >= len(netherCarverReplaceableSet) {
		return false
	}
	return netherCarverReplaceableSet[state]
}

// ---- Nether Features -------------------------------------------------------

type netherRegion struct {
	centerX, centerZ int32
	single           *Chunk
	chunks           [3][3]*Chunk
	biomes           [3][3]*[16][16]string
	chunkMap         map[[2]int32]*Chunk
}

func singleChunkNetherRegion(c *Chunk) *netherRegion {
	return &netherRegion{single: c}
}

func (r *netherRegion) getBlock(x, y, z int) uint16 {
	if y < netherMinY || y >= netherHeight {
		return StateAir
	}
	if r.single != nil {
		return getNetherBlock(r.single, x, y, z)
	}
	if r.chunkMap != nil {
		c := r.chunkMap[[2]int32{int32(x >> 4), int32(z >> 4)}]
		if c == nil {
			return StateAir
		}
		return c.GetBlock(x&15, y, z&15)
	}
	ix := int(int32(x>>4) - r.centerX + 1)
	iz := int(int32(z>>4) - r.centerZ + 1)
	if uint(ix) >= 3 || uint(iz) >= 3 {
		return StateAir
	}
	c := r.chunks[ix][iz]
	if c == nil {
		return StateAir
	}
	return c.GetBlock(x&15, y, z&15)
}

func (r *netherRegion) setBlock(x, y, z int, state uint16) {
	if y < netherMinY || y >= netherHeight {
		return
	}
	if r.single != nil {
		setNetherBlock(r.single, x, y, z, state)
		return
	}
	if r.chunkMap != nil {
		c := r.chunkMap[[2]int32{int32(x >> 4), int32(z >> 4)}]
		if c == nil {
			return
		}
		c.setBlockRaw(x&15, y, z&15, state)
		return
	}
	ix := int(int32(x>>4) - r.centerX + 1)
	iz := int(int32(z>>4) - r.centerZ + 1)
	if uint(ix) >= 3 || uint(iz) >= 3 {
		return
	}
	c := r.chunks[ix][iz]
	if c == nil {
		return
	}
	c.setBlockRaw(x&15, y, z&15, state)
}

func getNetherBlock(c *Chunk, x, y, z int) uint16 {
	if y < netherMinY || y >= netherHeight || c == nil {
		return StateAir
	}
	lx, lz := x-int(c.X)*16, z-int(c.Z)*16
	if lx < 0 || lx > 15 || lz < 0 || lz > 15 {
		return StateAir
	}
	return c.GetBlock(lx, y, lz)
}

func setNetherBlock(c *Chunk, x, y, z int, state uint16) {
	if y < netherMinY || y >= netherHeight || c == nil {
		return
	}
	lx, lz := x-int(c.X)*16, z-int(c.Z)*16
	if lx < 0 || lx > 15 || lz < 0 || lz > 15 {
		return
	}
	c.setBlockRaw(lx, y, lz, state)
}

func sampleUniformInt(r worldgen.RandomSource, minInclusive, maxInclusive int) int {
	if maxInclusive <= minInclusive {
		return minInclusive
	}
	return minInclusive + int(r.NextIntN(int32(maxInclusive-minInclusive+1)))
}

// PlaceBasaltPillar ports BasaltPillarFeature.place.
func PlaceBasaltPillar(c *Chunk, x, y, z int, r worldgen.RandomSource) bool {
	return placeBasaltPillarRegion(singleChunkNetherRegion(c), x, y, z, r)
}

func placeBasaltPillarRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource) bool {
	if !isNetherAir(reg.getBlock(x, y, z)) || isNetherAir(reg.getBlock(x, y+1, z)) {
		return false
	}
	py := y
	placeN, placeS, placeW, placeE := true, true, true, true
	for isNetherAir(reg.getBlock(x, py, z)) {
		if py < netherMinY || py >= netherHeight {
			return true
		}
		reg.setBlock(x, py, z, StateBasalt)
		if placeN {
			placeN = basaltPlaceHangOff(reg, r, x, py, z-1)
		}
		if placeS {
			placeS = basaltPlaceHangOff(reg, r, x, py, z+1)
		}
		if placeW {
			placeW = basaltPlaceHangOff(reg, r, x-1, py, z)
		}
		if placeE {
			placeE = basaltPlaceHangOff(reg, r, x+1, py, z)
		}
		py--
	}
	py++
	basaltPlaceBaseHangOff(reg, r, x, py, z-1)
	basaltPlaceBaseHangOff(reg, r, x, py, z+1)
	basaltPlaceBaseHangOff(reg, r, x-1, py, z)
	basaltPlaceBaseHangOff(reg, r, x+1, py, z)
	py--

	for dx := -3; dx < 4; dx++ {
		for dz := -3; dz < 4; dz++ {
			prob := abs(dx) * abs(dz)
			if int(r.NextIntN(10)) >= 10-prob {
				continue
			}
			bx, by, bz := x+dx, py, z+dz
			steps := 3
			for isNetherAir(reg.getBlock(bx, by-1, bz)) {
				by--
				steps--
				if steps <= 0 {
					break
				}
			}
			if !isNetherAir(reg.getBlock(bx, by-1, bz)) {
				reg.setBlock(bx, by, bz, StateBasalt)
			}
		}
	}
	return true
}

func basaltPlaceBaseHangOff(reg *netherRegion, r worldgen.RandomSource, x, y, z int) {
	if r.NextBoolean() {
		reg.setBlock(x, y, z, StateBasalt)
	}
}

func basaltPlaceHangOff(reg *netherRegion, r worldgen.RandomSource, x, y, z int) bool {
	if r.NextIntN(10) != 0 {
		reg.setBlock(x, y, z, StateBasalt)
		return true
	}
	return false
}

// PlaceDeltaFeature ports DeltaFeature.place.
func PlaceDeltaFeature(c *Chunk, x, y, z int, r worldgen.RandomSource, contents, rim uint16, sizeMin, sizeMax, rimMin, rimMax int) bool {
	return placeDeltaFeatureRegion(singleChunkNetherRegion(c), x, y, z, r, contents, rim, sizeMin, sizeMax, rimMin, rimMax)
}

func placeDeltaFeatureRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, contents, rim uint16, sizeMin, sizeMax, rimMin, rimMax int) bool {
	placed := false
	hasRim := r.NextDouble() < 0.9
	rimX, rimZ := 0, 0
	if hasRim {
		rimX = sampleUniformInt(r, rimMin, rimMax)
		rimZ = sampleUniformInt(r, rimMin, rimMax)
	}
	placeRim := hasRim && rimX != 0 && rimZ != 0
	rx := sampleUniformInt(r, sizeMin, sizeMax)
	rz := sampleUniformInt(r, sizeMin, sizeMax)
	maxR := max(rx, rz)

	withinManhattan(x, y, z, rx, 0, rz, func(px, py, pz, dist int) bool {
		if dist > maxR {
			return false
		}
		if deltaIsClear(reg, px, py, pz, contents) {
			if placeRim {
				placed = true
				reg.setBlock(px, py, pz, rim)
			}
			cx, cy, cz := px+rimX, py, pz+rimZ
			if deltaIsClear(reg, cx, cy, cz, contents) {
				placed = true
				reg.setBlock(cx, cy, cz, contents)
			}
		}
		return true
	})
	return placed
}

func deltaCannotReplace(st uint16) bool {
	if st == StateBedrock {
		return true
	}
	nb := loadNetherBlocks()
	return int(st) < len(nb.deltaCannotReplace) && nb.deltaCannotReplace[st]
}

func deltaIsClear(reg *netherRegion, x, y, z int, contents uint16) bool {
	st := reg.getBlock(x, y, z)
	if st == contents || deltaCannotReplace(st) {
		return false
	}
	// Must have air directly above and non-air in all 5 other directions.
	if !isNetherAir(reg.getBlock(x, y+1, z)) {
		return false
	}
	if isNetherAir(reg.getBlock(x, y-1, z)) ||
		isNetherAir(reg.getBlock(x, y, z-1)) ||
		isNetherAir(reg.getBlock(x, y, z+1)) ||
		isNetherAir(reg.getBlock(x-1, y, z)) ||
		isNetherAir(reg.getBlock(x+1, y, z)) {
		return false
	}
	return true
}

// withinManhattan iterates positions in the exact order of BlockPos.withinManhattan.
func withinManhattan(ox, oy, oz, maxX, maxY, maxZ int, fn func(x, y, z, dist int) bool) {
	maxDist := maxX + maxY + maxZ
	for dist := 0; dist <= maxDist; dist++ {
		limX := min(maxX, dist)
		for dx := -limX; dx <= limX; dx++ {
			limY := min(maxY, dist-abs(dx))
			for dy := -limY; dy <= limY; dy++ {
				dz := dist - abs(dx) - abs(dy)
				if dz > maxZ {
					continue
				}
				if !fn(ox+dx, oy+dy, oz+dz, dist) {
					return
				}
				if dz != 0 {
					if !fn(ox+dx, oy+dy, oz-dz, dist) {
						return
					}
				}
			}
		}
	}
}

// PlaceBasaltColumns ports BasaltColumnsFeature.place.
func PlaceBasaltColumns(c *Chunk, x, y, z int, r worldgen.RandomSource, reachMin, reachMax, heightMin, heightMax int) bool {
	return placeBasaltColumnsRegion(singleChunkNetherRegion(c), x, y, z, r, reachMin, reachMax, heightMin, heightMax)
}

func placeBasaltColumnsRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, reachMin, reachMax, heightMin, heightMax int) bool {
	seaLevel := NetherDimensionType.SeaLevel
	if !basaltCanPlaceAt(reg, seaLevel, x, y, z) {
		return false
	}
	h := sampleUniformInt(r, heightMin, heightMax)
	clustered := r.NextFloat() < 0.9
	reach := min(h, 8)
	count := 15
	if clustered {
		reach = min(h, 5)
		count = 50
	}
	placed := false
	span := int32(2*reach + 1)
	for i := 0; i < count; i++ {
		px := x - reach + int(r.NextIntN(span))
		py := y + int(r.NextIntN(1))
		pz := z - reach + int(r.NextIntN(span))
		colH := h - (abs(px-x) + abs(py-y) + abs(pz-z))
		if colH >= 0 {
			colReach := sampleUniformInt(r, reachMin, reachMax)
			if basaltPlaceColumn(reg, seaLevel, px, py, pz, colH, colReach) {
				placed = true
			}
		}
	}
	return placed
}

func basaltPlaceColumn(reg *netherRegion, seaLevel, x, y, z, colH, reach int) bool {
	placed := false
	for pz := z - reach; pz <= z+reach; pz++ {
		for px := x - reach; px <= x+reach; px++ {
			dist := abs(px-x) + abs(pz-z)
			var sy int
			var ok bool
			if basaltIsAirOrLavaOcean(reg, seaLevel, px, y, pz) {
				sy, ok = basaltFindSurface(reg, seaLevel, px, y, pz, dist)
			} else {
				sy, ok = basaltFindAir(reg, px, y, pz, dist)
			}
			if !ok {
				continue
			}
			rem := colH - dist/2
			cy := sy
			for rem >= 0 {
				if basaltIsAirOrLavaOcean(reg, seaLevel, px, cy, pz) {
					reg.setBlock(px, cy, pz, StateBasalt)
					cy++
					placed = true
				} else if reg.getBlock(px, cy, pz) == StateBasalt {
					cy++
				} else {
					break
				}
				rem--
			}
		}
	}
	return placed
}

func basaltFindSurface(reg *netherRegion, seaLevel, x, y, z, limit int) (int, bool) {
	for y > netherMinY+1 && limit > 0 {
		limit--
		if basaltCanPlaceAt(reg, seaLevel, x, y, z) {
			return y, true
		}
		y--
	}
	return 0, false
}

func basaltFindAir(reg *netherRegion, x, y, z, limit int) (int, bool) {
	for y <= netherHeight-1 && limit > 0 {
		limit--
		st := reg.getBlock(x, y, z)
		if basaltCannotPlaceOn(st) {
			return 0, false
		}
		if isNetherAir(st) {
			return y, true
		}
		y++
	}
	return 0, false
}

func basaltCanPlaceAt(reg *netherRegion, seaLevel, x, y, z int) bool {
	if !basaltIsAirOrLavaOcean(reg, seaLevel, x, y, z) {
		return false
	}
	below := reg.getBlock(x, y-1, z)
	return !isNetherAir(below) && !basaltCannotPlaceOn(below)
}

func basaltIsAirOrLavaOcean(reg *netherRegion, seaLevel, x, y, z int) bool {
	st := reg.getBlock(x, y, z)
	return isNetherAir(st) || (st == StateLava && y <= seaLevel)
}

func basaltCannotPlaceOn(st uint16) bool {
	if st == StateLava || st == StateBedrock || st == StateMagmaBlock || st == StateSoulSand {
		return true
	}
	nb := loadNetherBlocks()
	return int(st) < len(nb.basaltCannotPlaceOn) && nb.basaltCannotPlaceOn[st]
}

// PlaceReplaceBlobs ports ReplaceBlobsFeature.place.
func PlaceReplaceBlobs(c *Chunk, x, y, z int, r worldgen.RandomSource, targetState, replaceState uint16, radiusMin, radiusMax int) bool {
	return placeReplaceBlobsRegion(singleChunkNetherRegion(c), x, y, z, r, targetState, replaceState, radiusMin, radiusMax)
}

func placeReplaceBlobsRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, targetState, replaceState uint16, radiusMin, radiusMax int) bool {
	cy := min(max(y, netherMinY+1), netherHeight-1)
	found := false
	for cy > netherMinY+1 {
		if reg.getBlock(x, cy, z) == targetState {
			found = true
			break
		}
		cy--
	}
	if !found {
		return false
	}
	rx := sampleUniformInt(r, radiusMin, radiusMax)
	ry := sampleUniformInt(r, radiusMin, radiusMax)
	rz := sampleUniformInt(r, radiusMin, radiusMax)
	maxR := max(rx, max(ry, rz))
	placed := false
	withinManhattan(x, cy, z, rx, ry, rz, func(px, py, pz, dist int) bool {
		if dist > maxR {
			return false
		}
		if reg.getBlock(px, py, pz) == targetState {
			reg.setBlock(px, py, pz, replaceState)
			placed = true
		}
		return true
	})
	return placed
}

// PlaceGlowstoneBlob ports GlowstoneFeature.place.
func PlaceGlowstoneBlob(c *Chunk, x, y, z int, r worldgen.RandomSource) bool {
	return placeGlowstoneBlobRegion(singleChunkNetherRegion(c), x, y, z, r)
}

func placeGlowstoneBlobRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource) bool {
	if !isNetherAir(reg.getBlock(x, y, z)) {
		return false
	}
	above := reg.getBlock(x, y+1, z)
	if above != StateNetherrack && above != StateBasalt && above != StateBlackstone {
		return false
	}
	reg.setBlock(x, y, z, StateGlowstone)
	dirs := [6][3]int{{0, -1, 0}, {0, 1, 0}, {0, 0, -1}, {0, 0, 1}, {-1, 0, 0}, {1, 0, 0}}
	for i := 0; i < 1500; i++ {
		px := x + int(r.NextIntN(8)) - int(r.NextIntN(8))
		py := y - int(r.NextIntN(12))
		pz := z + int(r.NextIntN(8)) - int(r.NextIntN(8))
		if !isNetherAir(reg.getBlock(px, py, pz)) {
			continue
		}
		neighbors := 0
		for _, d := range dirs {
			if reg.getBlock(px+d[0], py+d[1], pz+d[2]) == StateGlowstone {
				neighbors++
				if neighbors > 1 {
					break
				}
			}
		}
		if neighbors == 1 {
			reg.setBlock(px, py, pz, StateGlowstone)
		}
	}
	return true
}

// PlaceNetherLargeDripstone ports LargeDripstoneFeature.place for Nether caverns
// across a chunk or 3x3 netherRegion.
func PlaceNetherLargeDripstone(c *Chunk, x, y, z int, r worldgen.RandomSource) bool {
	return placeNetherLargeDripstoneRegion(singleChunkNetherRegion(c), x, y, z, r)
}

func placeNetherLargeDripstoneRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource) bool {
	if !isNetherAir(reg.getBlock(x, y, z)) {
		return false
	}
	dripstoneState, ok := nameToStateID("minecraft:dripstone_block", nil)
	if !ok {
		dripstoneState = StateBasalt
	}
	isBase := func(st uint16) bool {
		return st == StateNetherrack || st == StateBasalt || st == StateBlackstone || st == dripstoneState
	}
	ceiling, hasCeiling := 0, false
	for cy := y + 1; cy < min(netherHeight-1, y+30); cy++ {
		st := reg.getBlock(x, cy, z)
		if !isNetherAir(st) {
			if isBase(st) {
				ceiling, hasCeiling = cy, true
			}
			break
		}
	}
	floor, hasFloor := 0, false
	for fy := y - 1; fy > max(netherMinY, y-30); fy-- {
		st := reg.getBlock(x, fy, z)
		if !isNetherAir(st) {
			if isBase(st) || st == StateLava {
				floor, hasFloor = fy, true
			}
			break
		}
	}
	if !hasCeiling || !hasFloor || ceiling-floor-1 < 4 {
		return false
	}
	rangeH := ceiling - floor - 1
	maxRad := min(max(int(float32(rangeH)*0.33), 3), 19)
	radius := 3 + int(r.NextIntN(int32(maxRad-3+1)))
	placed := false
	for dx := -radius; dx <= radius; dx++ {
		for dz := -radius; dz <= radius; dz++ {
			dist := math.Sqrt(float64(dx*dx + dz*dz))
			if dist > float64(radius) {
				continue
			}
			colH := max(1, int(float64(rangeH)*0.4*(1.0-dist/float64(radius+1))))
			for i := 0; i < colH; i++ {
				if isNetherAir(reg.getBlock(x+dx, ceiling-1-i, z+dz)) {
					reg.setBlock(x+dx, ceiling-1-i, z+dz, dripstoneState)
					placed = true
				}
				if isNetherAir(reg.getBlock(x+dx, floor+1+i, z+dz)) {
					reg.setBlock(x+dx, floor+1+i, z+dz, dripstoneState)
					placed = true
				}
			}
		}
	}
	return placed
}

// PlaceWeepingVines ports WeepingVinesFeature.place.
func PlaceWeepingVines(c *Chunk, x, y, z int, r worldgen.RandomSource) bool {
	return placeWeepingVinesRegion(singleChunkNetherRegion(c), x, y, z, r)
}

func placeWeepingVinesRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource) bool {
	if !isNetherAir(reg.getBlock(x, y, z)) {
		return false
	}
	above := reg.getBlock(x, y+1, z)
	if above != StateNetherrack && above != StateNetherWartBlock {
		return false
	}
	reg.setBlock(x, y, z, StateNetherWartBlock)
	dirs := [6][3]int{{0, -1, 0}, {0, 1, 0}, {0, 0, -1}, {0, 0, 1}, {-1, 0, 0}, {1, 0, 0}}
	for i := 0; i < 200; i++ {
		px := x + int(r.NextIntN(6)) - int(r.NextIntN(6))
		py := y + int(r.NextIntN(2)) - int(r.NextIntN(5))
		pz := z + int(r.NextIntN(6)) - int(r.NextIntN(6))
		if !isNetherAir(reg.getBlock(px, py, pz)) {
			continue
		}
		neighbors := 0
		for _, d := range dirs {
			nb := reg.getBlock(px+d[0], py+d[1], pz+d[2])
			if nb == StateNetherrack || nb == StateNetherWartBlock {
				neighbors++
				if neighbors > 1 {
					break
				}
			}
		}
		if neighbors == 1 {
			reg.setBlock(px, py, pz, StateNetherWartBlock)
		}
	}
	for i := 0; i < 100; i++ {
		px := x + int(r.NextIntN(8)) - int(r.NextIntN(8))
		py := y + int(r.NextIntN(2)) - int(r.NextIntN(7))
		pz := z + int(r.NextIntN(8)) - int(r.NextIntN(8))
		if !isNetherAir(reg.getBlock(px, py, pz)) {
			continue
		}
		ab := reg.getBlock(px, py+1, pz)
		if ab != StateNetherrack && ab != StateNetherWartBlock {
			continue
		}
		length := sampleUniformInt(r, 1, 8)
		if r.NextIntN(6) == 0 {
			length *= 2
		}
		if r.NextIntN(5) == 0 {
			length = 1
		}
		placeWeepingVinesColumn(reg, r, px, py, pz, length, 17, 25)
	}
	return true
}

func placeWeepingVinesColumn(reg *netherRegion, r worldgen.RandomSource, x, y, z, length, minAge, maxAge int) {
	nb := loadNetherBlocks()
	cy := y
	for i := 0; i <= length; i++ {
		if isNetherAir(reg.getBlock(x, cy, z)) {
			if i == length || !isNetherAir(reg.getBlock(x, cy-1, z)) {
				age := min(max(sampleUniformInt(r, minAge, maxAge), 0), 25)
				reg.setBlock(x, cy, z, nb.weepingVines[age])
				break
			}
			reg.setBlock(x, cy, z, nb.weepingVinesPlant)
		}
		cy--
	}
}

// PlaceTwistingVines ports TwistingVinesFeature.place.
func PlaceTwistingVines(c *Chunk, x, y, z int, r worldgen.RandomSource, spreadWidth, spreadHeight, maxHeight int) bool {
	return placeTwistingVinesRegion(singleChunkNetherRegion(c), x, y, z, r, spreadWidth, spreadHeight, maxHeight)
}

func placeTwistingVinesRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, spreadWidth, spreadHeight, maxHeight int) bool {
	if twistingVinesInvalidLocation(reg, x, y, z) {
		return false
	}
	nb := loadNetherBlocks()
	for i := 0; i < spreadWidth*spreadWidth; i++ {
		px := x + sampleUniformInt(r, -spreadWidth, spreadWidth)
		py := y + sampleUniformInt(r, -spreadHeight, spreadHeight)
		pz := z + sampleUniformInt(r, -spreadWidth, spreadWidth)
		var ok bool
		py, ok = findFirstAirAboveGround(reg, px, py, pz)
		if !ok || twistingVinesInvalidLocation(reg, px, py, pz) {
			continue
		}
		length := sampleUniformInt(r, 1, maxHeight)
		if r.NextIntN(6) == 0 {
			length *= 2
		}
		if r.NextIntN(5) == 0 {
			length = 1
		}
		cy := py
		for step := 1; step <= length; step++ {
			if isNetherAir(reg.getBlock(px, cy, pz)) {
				if step == length || !isNetherAir(reg.getBlock(px, cy+1, pz)) {
					age := min(max(sampleUniformInt(r, 17, 25), 0), 25)
					reg.setBlock(px, cy, pz, nb.twistingVines[age])
					break
				}
				reg.setBlock(px, cy, pz, nb.twistingVinesPlant)
			}
			cy++
		}
	}
	return true
}

func findFirstAirAboveGround(reg *netherRegion, x, y, z int) (int, bool) {
	for {
		y--
		if y < netherMinY || y >= netherHeight {
			return 0, false
		}
		if !isNetherAir(reg.getBlock(x, y, z)) {
			return y + 1, true
		}
	}
}

func twistingVinesInvalidLocation(reg *netherRegion, x, y, z int) bool {
	if !isNetherAir(reg.getBlock(x, y, z)) {
		return true
	}
	below := reg.getBlock(x, y-1, z)
	return below != StateNetherrack && below != StateWarpedNylium && below != StateWarpedWartBlock
}

// PlaceNetherForestVegetation ports NetherForestVegetationFeature.place.
func PlaceNetherForestVegetation(c *Chunk, x, y, z int, r worldgen.RandomSource, crimson bool, spreadWidth, spreadHeight int) bool {
	return placeNetherForestVegetationRegion(singleChunkNetherRegion(c), x, y, z, r, crimson, spreadWidth, spreadHeight)
}

func placeNetherForestVegetationRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, crimson bool, spreadWidth, spreadHeight int) bool {
	below := reg.getBlock(x, y-1, z)
	if below != StateCrimsonNylium && below != StateWarpedNylium {
		return false
	}
	if y < netherMinY+1 || y+1 >= netherHeight {
		return false
	}
	nb := loadNetherBlocks()
	placed := 0
	for i := 0; i < spreadWidth*spreadWidth; i++ {
		px := x + int(r.NextIntN(int32(spreadWidth))) - int(r.NextIntN(int32(spreadWidth)))
		py := y + int(r.NextIntN(int32(spreadHeight))) - int(r.NextIntN(int32(spreadHeight)))
		pz := z + int(r.NextIntN(int32(spreadWidth))) - int(r.NextIntN(int32(spreadWidth)))
		state := pickNetherVegetationState(r, nb, crimson)
		if isNetherAir(reg.getBlock(px, py, pz)) && py > netherMinY {
			ground := reg.getBlock(px, py-1, pz)
			if ground == StateCrimsonNylium || ground == StateWarpedNylium || ground == StateSoulSoil || ground == StateNetherrack {
				reg.setBlock(px, py, pz, state)
				placed++
			}
		}
	}
	return placed > 0
}

func pickNetherVegetationState(r worldgen.RandomSource, nb *netherBlockIDs, crimson bool) uint16 {
	if crimson {
		// crimson_forest_vegetation.json: crimson_roots (87), crimson_fungus (11), warped_fungus (1) -> total 99.
		roll := int(r.NextIntN(99))
		switch {
		case roll < 87:
			return nb.crimsonRoots
		case roll < 98:
			return nb.crimsonFungus
		default:
			return nb.warpedFungus
		}
	}
	// warped_forest_vegetation.json: warped_roots (85), crimson_roots (1), warped_fungus (13), crimson_fungus (1) -> total 100.
	roll := int(r.NextIntN(100))
	switch {
	case roll < 85:
		return nb.warpedRoots
	case roll < 86:
		return nb.crimsonRoots
	case roll < 99:
		return nb.warpedFungus
	default:
		return nb.crimsonFungus
	}
}

// PlaceNetherSprouts ports NetherForestVegetationFeature for minecraft:nether_sprouts
// (spread_width=8, spread_height=4, simple_state_provider(nether_sprouts)).
func PlaceNetherSprouts(c *Chunk, x, y, z int, r worldgen.RandomSource, spreadWidth, spreadHeight int) bool {
	return placeNetherSproutsRegion(singleChunkNetherRegion(c), x, y, z, r, spreadWidth, spreadHeight)
}

func placeNetherSproutsRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, spreadWidth, spreadHeight int) bool {
	below := reg.getBlock(x, y-1, z)
	if below != StateCrimsonNylium && below != StateWarpedNylium {
		return false
	}
	if y < netherMinY+1 || y+1 >= netherHeight {
		return false
	}
	nb := loadNetherBlocks()
	placed := 0
	for i := 0; i < spreadWidth*spreadWidth; i++ {
		px := x + int(r.NextIntN(int32(spreadWidth))) - int(r.NextIntN(int32(spreadWidth)))
		py := y + int(r.NextIntN(int32(spreadHeight))) - int(r.NextIntN(int32(spreadHeight)))
		pz := z + int(r.NextIntN(int32(spreadWidth))) - int(r.NextIntN(int32(spreadWidth)))
		if isNetherAir(reg.getBlock(px, py, pz)) && py > netherMinY {
			ground := reg.getBlock(px, py-1, pz)
			if ground == StateCrimsonNylium || ground == StateWarpedNylium || ground == StateSoulSoil || ground == StateNetherrack {
				reg.setBlock(px, py, pz, nb.netherSprouts)
				placed++
			}
		}
	}
	return placed > 0
}

// PlaceHugeFungus ports HugeFungusFeature.place.
func PlaceHugeFungus(c *Chunk, x, y, z int, r worldgen.RandomSource, crimson bool) bool {
	return placeHugeFungusRegion(singleChunkNetherRegion(c), x, y, z, r, crimson)
}

func placeHugeFungusRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, crimson bool) bool {
	validBase := StateWarpedNylium
	if crimson {
		validBase = StateCrimsonNylium
	}
	if reg.getBlock(x, y-1, z) != validBase {
		return false
	}
	height := sampleUniformInt(r, 4, 13)
	if r.NextIntN(12) == 0 {
		height *= 2
	}
	if y+height+1 >= netherHeight {
		return false
	}
	huge := r.NextFloat() < 0.06
	reg.setBlock(x, y, z, StateAir)

	nb := loadNetherBlocks()
	stemState := nb.warpedStem
	hatState := StateWarpedWartBlock
	if crimson {
		stemState = nb.crimsonStem
		hatState = StateNetherWartBlock
	}

	// placeStem
	stemRadius := 0
	if huge {
		stemRadius = 1
	}
	for dx := -stemRadius; dx <= stemRadius; dx++ {
		for dz := -stemRadius; dz <= stemRadius; dz++ {
			corner := huge && abs(dx) == stemRadius && abs(dz) == stemRadius
			for dy := 0; dy < height; dy++ {
				px, py, pz := x+dx, y+dy, z+dz
				if isNetherAir(reg.getBlock(px, py, pz)) {
					if corner {
						if r.NextFloat() < 0.1 {
							reg.setBlock(px, py, pz, stemState)
						}
					} else {
						reg.setBlock(px, py, pz, stemState)
					}
				}
			}
		}
	}

	// placeHat
	hatHeight := min(int(r.NextIntN(int32(1+height/3)))+5, height)
	startY := height - hatHeight
	for dy := startY; dy <= height; dy++ {
		radius := 1
		if dy < height-int(r.NextIntN(3)) {
			radius = 2
		}
		if hatHeight > 8 && dy < startY+4 {
			radius = 3
		}
		if huge {
			radius++
		}
		for dx := -radius; dx <= radius; dx++ {
			for dz := -radius; dz <= radius; dz++ {
				edgeX := dx == -radius || dx == radius
				edgeZ := dz == -radius || dz == radius
				inner := !edgeX && !edgeZ && dy != height
				corner := edgeX && edgeZ
				lower := dy < startY+3
				px, py, pz := x+dx, y+dy, z+dz
				if !isNetherAir(reg.getBlock(px, py, pz)) {
					continue
				}
				if lower {
					if !inner {
						placeFungusHatDropBlock(reg, r, px, py, pz, hatState, crimson)
					}
				} else if inner {
					vineChance := float32(0)
					if crimson {
						vineChance = 0.1
					}
					placeFungusHatBlock(reg, r, px, py, pz, hatState, StateShroomlight, 0.1, 0.2, vineChance)
				} else if corner {
					vineChance := float32(0)
					if crimson {
						vineChance = 0.083
					}
					placeFungusHatBlock(reg, r, px, py, pz, hatState, StateShroomlight, 0.01, 0.7, vineChance)
				} else {
					vineChance := float32(0)
					if crimson {
						vineChance = 0.07
					}
					placeFungusHatBlock(reg, r, px, py, pz, hatState, StateShroomlight, 0.0005, 0.98, vineChance)
				}
			}
		}
	}
	return true
}

func placeFungusHatBlock(reg *netherRegion, r worldgen.RandomSource, x, y, z int, hatState, decorState uint16, decorChance, hatChance, vineChance float32) {
	if r.NextFloat() < decorChance {
		reg.setBlock(x, y, z, decorState)
	} else if r.NextFloat() < hatChance {
		reg.setBlock(x, y, z, hatState)
		if r.NextFloat() < vineChance {
			tryPlaceFungusWeepingVines(reg, r, x, y, z)
		}
	}
}

func placeFungusHatDropBlock(reg *netherRegion, r worldgen.RandomSource, x, y, z int, hatState uint16, crimson bool) {
	if reg.getBlock(x, y-1, z) == hatState {
		reg.setBlock(x, y, z, hatState)
	} else if float64(r.NextFloat()) < 0.15 {
		reg.setBlock(x, y, z, hatState)
		if crimson && r.NextIntN(11) == 0 {
			tryPlaceFungusWeepingVines(reg, r, x, y, z)
		}
	}
}

func tryPlaceFungusWeepingVines(reg *netherRegion, r worldgen.RandomSource, x, y, z int) {
	if !isNetherAir(reg.getBlock(x, y-1, z)) {
		return
	}
	length := sampleUniformInt(r, 1, 5)
	if r.NextIntN(7) == 0 {
		length *= 2
	}
	placeWeepingVinesColumn(reg, r, x, y-1, z, length, 23, 25)
}

func netherChunkHasBiome(biomeName *[16][16]string, target string) bool {
	if biomeName == nil {
		return false
	}
	for lx := 0; lx < 16; lx += 4 {
		for lz := 0; lz < 16; lz += 4 {
			if biomeName[lx][lz] == target {
				return true
			}
		}
	}
	return false
}

func isValidNetherSpringRock(st uint16) bool {
	return st == StateNetherrack || st == StateSoulSand || st == StateGravel || st == StateMagmaBlock || st == StateBlackstone
}

// PlaceNetherSpring implements SpringFeature.place for Nether lava springs:
//   - closed == false (spring_open / spring_delta): requires 4 rock neighbors and 1 air neighbor among {W,E,N,S,D}
//   - closed == true (spring_closed / spring_closed_double): requires 5 rock neighbors and 0 air neighbors among {W,E,N,S,D}
func PlaceNetherSpring(c *Chunk, x, y, z int, closed bool) bool {
	return placeNetherSpringRegion(singleChunkNetherRegion(c), x, y, z, closed)
}

func placeNetherSpringRegion(reg *netherRegion, x, y, z int, closed bool) bool {
	if !isValidNetherSpringRock(reg.getBlock(x, y+1, z)) {
		return false
	}
	self := reg.getBlock(x, y, z)
	if !isNetherAir(self) && !isValidNetherSpringRock(self) {
		return false
	}
	rock, holes := 0, 0
	for _, off := range [5][3]int{{-1, 0, 0}, {1, 0, 0}, {0, 0, -1}, {0, 0, 1}, {0, -1, 0}} {
		st := reg.getBlock(x+off[0], y+off[1], z+off[2])
		if isValidNetherSpringRock(st) {
			rock++
		} else if isNetherAir(st) {
			holes++
		}
	}
	wantRock, wantHoles := 4, 1
	if closed {
		wantRock, wantHoles = 5, 0
	}
	if rock != wantRock || holes != wantHoles {
		return false
	}
	reg.setBlock(x, y, z, StateLava)
	return true
}

// PlaceNetherMushroomPatch implements RandomPatchFeature (tries=64, xzSpread=7, ySpread=3)
// for brown_mushroom_nether and red_mushroom_nether.
func PlaceNetherMushroomPatch(c *Chunk, x, y, z int, r worldgen.RandomSource, mushroomState uint16) bool {
	return placeNetherMushroomPatchRegion(singleChunkNetherRegion(c), x, y, z, r, mushroomState)
}

func placeNetherMushroomPatchRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, mushroomState uint16) bool {
	placed := false
	for i := 0; i < 64; i++ {
		px := x + int(r.NextIntN(8)) - int(r.NextIntN(8))
		py := y + int(r.NextIntN(4)) - int(r.NextIntN(4))
		pz := z + int(r.NextIntN(8)) - int(r.NextIntN(8))
		if !isNetherAir(reg.getBlock(px, py, pz)) {
			continue
		}
		below := reg.getBlock(px, py-1, pz)
		if below == StateNetherrack || below == StateSoulSoil || below == StateCrimsonNylium || below == StateWarpedNylium || below == StateBasalt || below == StateBlackstone {
			reg.setBlock(px, py, pz, mushroomState)
			placed = true
		}
	}
	return placed
}

func isNetherLayerEmpty(st uint16) bool {
	return isNetherAir(st) || st == StateWater || st == StateLava
}

// findNetherOnGroundY ports CountOnEveryLayerPlacement.findOnGroundYPosition.
func findNetherOnGroundY(reg *netherRegion, x, z, targetLayer int) (int, bool) {
	above := StateAir
	currentLayer := 0
	for y := netherHeight; y >= netherMinY+1; y-- {
		below := reg.getBlock(x, y-1, z)
		if !isNetherLayerEmpty(below) && isNetherLayerEmpty(above) && below != StateBedrock {
			if currentLayer == targetLayer {
				return y, true
			}
			currentLayer++
		}
		above = below
	}
	return 0, false
}

func netherCountOnEveryLayer(reg *netherRegion, baseX, baseZ, count int, r worldgen.RandomSource, biomeName *[16][16]string, wantBiome string, fn func(ox, oy, oz int)) {
	for targetLayer := 0; ; targetLayer++ {
		foundAny := false
		for i := 0; i < count; i++ {
			ox := baseX + int(r.NextIntN(16))
			oz := baseZ + int(r.NextIntN(16))
			oy, ok := findNetherOnGroundY(reg, ox, oz, targetLayer)
			if !ok {
				continue
			}
			foundAny = true
			if wantBiome == "" || (biomeName != nil && biomeName[ox&15][oz&15] == wantBiome) {
				fn(ox, oy, oz)
			}
		}
		if !foundAny {
			break
		}
	}
}

func decorateNether(c *Chunk, od *worldgen.OverworldDensity, sets *worldgen.StructureSets, cx, cz int32, seed int64, biomeName *[16][16]string) {
	PlaceNetherStructuresInChunk(c, od, sets, seed, cx, cz)
	decorateNetherRegionSource(singleChunkNetherRegion(c), cx, cz, seed, biomeName)
}

func decorateNetherRegionSource(reg *netherRegion, cx, cz int32, seed int64, biomeName *[16][16]string) {
	if biomeName == nil {
		return
	}
	baseX, baseZ := int(cx)*16, int(cz)*16
	nb := loadNetherBlocks()
	r, decSeed := worldgen.DecorationRandom(seed, int(cx), int(cz))

	hasBasaltDeltas := netherChunkHasBiome(biomeName, "minecraft:basalt_deltas")
	hasSoulSandValley := netherChunkHasBiome(biomeName, "minecraft:soul_sand_valley")
	hasCrimsonForest := netherChunkHasBiome(biomeName, "minecraft:crimson_forest")
	hasWarpedForest := netherChunkHasBiome(biomeName, "minecraft:warped_forest")

	// 1. Biome-specific terrain features (stage 2 basalt_pillar; stage 4 delta & basalt columns; stage 7 blobs).
	if hasBasaltDeltas {
		// delta: stage 4 index 0, count_on_every_layer = 40
		r.SetFeatureSeed(decSeed, 0, 4)
		netherCountOnEveryLayer(reg, baseX, baseZ, 40, r, biomeName, "minecraft:basalt_deltas", func(ox, oy, oz int) {
			placeDeltaFeatureRegion(reg, ox, oy, oz, r, StateLava, StateMagmaBlock, 3, 7, 0, 2)
		})
		// small_basalt_columns: stage 4 index 1, count_on_every_layer = 4, reach = 1, height = 1..4
		r.SetFeatureSeed(decSeed, 1, 4)
		netherCountOnEveryLayer(reg, baseX, baseZ, 4, r, biomeName, "minecraft:basalt_deltas", func(ox, oy, oz int) {
			placeBasaltColumnsRegion(reg, ox, oy, oz, r, 1, 1, 1, 4)
		})
		// large_basalt_columns: stage 4 index 2, count_on_every_layer = 2, reach = 2..3, height = 5..10
		r.SetFeatureSeed(decSeed, 2, 4)
		netherCountOnEveryLayer(reg, baseX, baseZ, 2, r, biomeName, "minecraft:basalt_deltas", func(ox, oy, oz int) {
			placeBasaltColumnsRegion(reg, ox, oy, oz, r, 2, 3, 5, 10)
		})
		// basalt_blobs: stage 7 index 0, count = 75, y = 0..127
		r.SetFeatureSeed(decSeed, 0, 7)
		for i := 0; i < 75; i++ {
			ox := baseX + int(r.NextIntN(16))
			oy := int(r.NextIntN(128))
			oz := baseZ + int(r.NextIntN(16))
			if biomeName[ox&15][oz&15] == "minecraft:basalt_deltas" {
				placeReplaceBlobsRegion(reg, ox, oy, oz, r, StateNetherrack, StateBasalt, 3, 7)
			}
		}
		// blackstone_blobs: stage 7 index 1, count = 25, y = 0..127
		r.SetFeatureSeed(decSeed, 1, 7)
		for i := 0; i < 25; i++ {
			ox := baseX + int(r.NextIntN(16))
			oy := int(r.NextIntN(128))
			oz := baseZ + int(r.NextIntN(16))
			if biomeName[ox&15][oz&15] == "minecraft:basalt_deltas" {
				placeReplaceBlobsRegion(reg, ox, oy, oz, r, StateNetherrack, StateBlackstone, 3, 7)
			}
		}
	}
	if hasSoulSandValley {
		// basalt_pillar: stage 2 index 0, count = 10, y = 0..127
		r.SetFeatureSeed(decSeed, 0, 2)
		for i := 0; i < 10; i++ {
			ox := baseX + int(r.NextIntN(16))
			oy := int(r.NextIntN(128))
			oz := baseZ + int(r.NextIntN(16))
			if biomeName[ox&15][oz&15] == "minecraft:soul_sand_valley" {
				placeBasaltPillarRegion(reg, ox, oy, oz, r)
			}
		}
		// patch_crimson_roots: stage 7 index 5, y = 0..127, 96 tries with xz_spread=7, y_spread=3.
		r.SetFeatureSeed(decSeed, 5, 7)
		{
			ox := baseX + int(r.NextIntN(16))
			oy := int(r.NextIntN(128))
			oz := baseZ + int(r.NextIntN(16))
			if biomeName[ox&15][oz&15] == "minecraft:soul_sand_valley" {
				placeNetherCrimsonRootsPatchRegion(reg, ox, oy, oz, r, nb.crimsonRoots)
			}
		}
		// ore_soul_sand: stage 7 index 8, count = 12, y = 0..31, size = 12
		r.SetFeatureSeed(decSeed, 8, 7)
		placeNetherOreVeinForBiomeRegion(reg, r, baseX, baseZ, StateSoulSand, 12, 0, 31, 12, biomeName, "minecraft:soul_sand_valley", false)
	}

	// 2. Stage 7 ceiling glowstone clusters (glowstone_extra + glowstone).
	r.SetFeatureSeed(decSeed, 3, 7)
	extraGlow := int(r.NextIntN(int32(r.NextIntN(10) + 1)))
	for i := 0; i < extraGlow; i++ {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(120)) + 4
		oz := baseZ + int(r.NextIntN(16))
		placeGlowstoneBlobRegion(reg, ox, oy, oz, r)
	}
	r.SetFeatureSeed(decSeed, 4, 7)
	for i := 0; i < 10; i++ {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(128))
		oz := baseZ + int(r.NextIntN(16))
		placeGlowstoneBlobRegion(reg, ox, oy, oz, r)
	}

	// 3. Stage 7 Nether ores (ellipsoid OreFeature for quartz, gold, magma, gravel, blackstone;
	// ScatteredOreFeature for ancient debris; 2x gold/quartz in basalt_deltas).
	r.SetFeatureSeed(decSeed, 12, 7)
	placeNetherOreVeinRegion(reg, r, baseX, baseZ, nb.quartzOre, 16, 10, 117, 14, biomeName, false)
	r.SetFeatureSeed(decSeed, 11, 7)
	placeNetherOreVeinRegion(reg, r, baseX, baseZ, nb.goldOre, 10, 10, 117, 10, biomeName, false)
	if hasBasaltDeltas {
		// ore_quartz_deltas (32) and ore_gold_deltas (20) add +16 quartz and +10 gold veins in basalt_deltas.
		r.SetFeatureSeed(decSeed, 13, 7)
		placeNetherOreVeinRegion(reg, r, baseX, baseZ, nb.quartzOre, 16, 10, 117, 14, biomeName, true)
		r.SetFeatureSeed(decSeed, 14, 7)
		placeNetherOreVeinRegion(reg, r, baseX, baseZ, nb.goldOre, 10, 10, 117, 10, biomeName, true)
	}
	r.SetFeatureSeed(decSeed, 7, 7)
	placeNetherOreVeinRegion(reg, r, baseX, baseZ, StateMagmaBlock, 4, 27, 36, 33, biomeName, false)
	r.SetFeatureSeed(decSeed, 9, 7)
	placeNetherOreVeinForBiomeRegion(reg, r, baseX, baseZ, StateGravel, 2, 5, 41, 33, biomeName, "minecraft:basalt_deltas", true)
	r.SetFeatureSeed(decSeed, 10, 7)
	placeNetherOreVeinForBiomeRegion(reg, r, baseX, baseZ, StateBlackstone, 2, 5, 31, 33, biomeName, "minecraft:basalt_deltas", true)
	// Ancient debris: 1 large scattered vein (size 3) in trapezoid [8..24] and 1 small scattered vein (size 2) in uniform [8..119].
	r.SetFeatureSeed(decSeed, 15, 7)
	placeNetherScatteredOreRegion(reg, r, baseX, baseZ, nb.ancientDebris, 1, 8, 24, 3, true)
	r.SetFeatureSeed(decSeed, 16, 7)
	placeNetherScatteredOreRegion(reg, r, baseX, baseZ, nb.ancientDebris, 1, 8, 119, 2, false)

	// 4. Stage 9 Crimson & Warped forest fungi, vegetation, and vines (with per-position biome checks).
	if hasCrimsonForest {
		r.SetFeatureSeed(decSeed, 3, 9)
		for i := 0; i < 10; i++ {
			ox := baseX + int(r.NextIntN(16))
			oy := int(r.NextIntN(128))
			oz := baseZ + int(r.NextIntN(16))
			if biomeName[ox&15][oz&15] == "minecraft:crimson_forest" {
				placeWeepingVinesRegion(reg, ox, oy, oz, r)
			}
		}
		r.SetFeatureSeed(decSeed, 4, 9)
		netherCountOnEveryLayer(reg, baseX, baseZ, 8, r, biomeName, "minecraft:crimson_forest", func(ox, oy, oz int) {
			placeHugeFungusRegion(reg, ox, oy, oz, r, true)
		})
		r.SetFeatureSeed(decSeed, 5, 9)
		netherCountOnEveryLayer(reg, baseX, baseZ, 6, r, biomeName, "minecraft:crimson_forest", func(ox, oy, oz int) {
			placeNetherForestVegetationRegion(reg, ox, oy, oz, r, true, 8, 4)
		})
	}
	if hasWarpedForest {
		r.SetFeatureSeed(decSeed, 6, 9)
		netherCountOnEveryLayer(reg, baseX, baseZ, 8, r, biomeName, "minecraft:warped_forest", func(ox, oy, oz int) {
			placeHugeFungusRegion(reg, ox, oy, oz, r, false)
		})
		r.SetFeatureSeed(decSeed, 7, 9)
		netherCountOnEveryLayer(reg, baseX, baseZ, 5, r, biomeName, "minecraft:warped_forest", func(ox, oy, oz int) {
			placeNetherForestVegetationRegion(reg, ox, oy, oz, r, false, 8, 4)
		})
		r.SetFeatureSeed(decSeed, 8, 9)
		netherCountOnEveryLayer(reg, baseX, baseZ, 4, r, biomeName, "minecraft:warped_forest", func(ox, oy, oz int) {
			placeNetherSproutsRegion(reg, ox, oy, oz, r, 8, 4)
		})
		r.SetFeatureSeed(decSeed, 9, 9)
		for i := 0; i < 10; i++ {
			ox := baseX + int(r.NextIntN(16))
			oy := int(r.NextIntN(128))
			oz := baseZ + int(r.NextIntN(16))
			if biomeName[ox&15][oz&15] == "minecraft:warped_forest" {
				placeTwistingVinesRegion(reg, ox, oy, oz, r, 8, 4, 8)
			}
		}
	}

	// 5. Nether lava springs (spring_open, spring_closed, spring_lava) and Nether mushrooms.
	openSpringCount, closedSpringCount := 8, 16
	if hasBasaltDeltas {
		openSpringCount, closedSpringCount = 16, 32
	}
	r.SetFeatureSeed(decSeed, 2, 7)
	for i := 0; i < openSpringCount; i++ {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(120)) + 4
		oz := baseZ + int(r.NextIntN(16))
		placeNetherSpringRegion(reg, ox, oy, oz, false)
	}
	r.SetFeatureSeed(decSeed, 6, 7)
	for i := 0; i < closedSpringCount; i++ {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(108)) + 10
		oz := baseZ + int(r.NextIntN(16))
		placeNetherSpringRegion(reg, ox, oy, oz, true)
	}
	// Step 9 spring_lava (count = 20, very_biased_to_bottom in [0..119], inner = 8).
	r.SetFeatureSeed(decSeed, 0, 9)
	for i := 0; i < 20; i++ {
		ox := baseX + int(r.NextIntN(16))
		inner := int(r.NextIntN(112)) + 8
		mid := int(r.NextIntN(int32(inner))) + 8
		oy := int(r.NextIntN(int32(mid)))
		oz := baseZ + int(r.NextIntN(16))
		if biomeName[ox&15][oz&15] != "minecraft:basalt_deltas" {
			placeNetherSpringRegion(reg, ox, oy, oz, false)
		}
	}
	r.SetFeatureSeed(decSeed, 1, 9)
	if r.NextIntN(2) == 0 {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(128))
		oz := baseZ + int(r.NextIntN(16))
		placeNetherMushroomPatchRegion(reg, ox, oy, oz, r, nb.brownMushroom)
	}
	r.SetFeatureSeed(decSeed, 2, 9)
	if r.NextIntN(2) == 0 {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(128))
		oz := baseZ + int(r.NextIntN(16))
		placeNetherMushroomPatchRegion(reg, ox, oy, oz, r, nb.redMushroom)
	}

	// 6. Stage 7 fire and soul fire patches (placed_feature/patch_fire.json & patch_soul_fire.json:
	// count = 0..5, y = 4..123, 96 tries with trapezoid xz_spread=7, y_spread=3).
	r.SetFeatureSeed(decSeed, 17, 7)
	firePatchCount := int(r.NextIntN(6))
	for i := 0; i < firePatchCount; i++ {
		ox := baseX + int(r.NextIntN(16))
		oy := int(r.NextIntN(120)) + 4
		oz := baseZ + int(r.NextIntN(16))
		placeNetherFirePatchRegion(reg, ox, oy, oz, r, nb.fire, nb.soulFire, biomeName[ox&15][oz&15] != "minecraft:crimson_forest")
	}
}

func placeNetherCrimsonRootsPatchRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, rootsState uint16) bool {
	placed := false
	for i := 0; i < 96; i++ {
		px := x + int(r.NextIntN(8)) - int(r.NextIntN(8))
		py := y + int(r.NextIntN(4)) - int(r.NextIntN(4))
		pz := z + int(r.NextIntN(8)) - int(r.NextIntN(8))
		if py <= netherMinY || py >= netherHeight || !isNetherAir(reg.getBlock(px, py, pz)) {
			continue
		}
		below := reg.getBlock(px, py-1, pz)
		if below == StateSoulSoil || below == StateSoulSand || below == StateNetherrack || below == StateCrimsonNylium || below == StateWarpedNylium {
			reg.setBlock(px, py, pz, rootsState)
			placed = true
		}
	}
	return placed
}

func placeNetherFirePatchRegion(reg *netherRegion, x, y, z int, r worldgen.RandomSource, fireState, soulFireState uint16, allowSoulFire bool) bool {
	placed := false
	for i := 0; i < 96; i++ {
		px := x + int(r.NextIntN(8)) - int(r.NextIntN(8))
		py := y + int(r.NextIntN(4)) - int(r.NextIntN(4))
		pz := z + int(r.NextIntN(8)) - int(r.NextIntN(8))
		if py <= netherMinY || py >= netherHeight || !isNetherAir(reg.getBlock(px, py, pz)) {
			continue
		}
		below := reg.getBlock(px, py-1, pz)
		if below == StateNetherrack || below == StateMagmaBlock {
			reg.setBlock(px, py, pz, fireState)
			placed = true
		} else if allowSoulFire && (below == StateSoulSoil || below == StateSoulSand) {
			reg.setBlock(px, py, pz, soulFireState)
			placed = true
		}
	}
	return placed
}

func placeNetherOreVeinRegion(reg *netherRegion, r worldgen.RandomSource, baseX, baseZ int, oreState uint16, count, minY, maxY, size int, biomeName *[16][16]string, onlyDeltas bool) {
	want := ""
	if onlyDeltas {
		want = "minecraft:basalt_deltas"
	}
	placeNetherOreVeinForBiomeRegion(reg, r, baseX, baseZ, oreState, count, minY, maxY, size, biomeName, want, false)
}

func placeNetherOreVeinForBiomeRegion(reg *netherRegion, r worldgen.RandomSource, baseX, baseZ int, oreState uint16, count, minY, maxY, size int, biomeName *[16][16]string, filterBiome string, exclude bool) {
	var sphereBuf [64]oreSphere
	for i := 0; i < count; i++ {
		ox := baseX + int(r.NextIntN(16))
		oy := sampleUniformInt(r, minY, maxY)
		oz := baseZ + int(r.NextIntN(16))
		if filterBiome != "" {
			match := biomeName != nil && biomeName[ox&15][oz&15] == filterBiome
			if (!exclude && !match) || (exclude && match) {
				continue
			}
		}
		setup := drawOreVeinSetup(r, ox, oy, oz, size)
		spheres := buildOreSpheresInto(r, setup, sphereBuf[:0])
		walkOreBlocks(spheres, func(px, py, pz int) {
			if py < netherMinY || py >= netherHeight {
				return
			}
			cur := reg.getBlock(px, py, pz)
			if cur == StateNetherrack {
				reg.setBlock(px, py, pz, oreState)
			}
		})
	}
}

func placeNetherScatteredOreRegion(reg *netherRegion, r worldgen.RandomSource, baseX, baseZ int, oreState uint16, count, minY, maxY, size int, trapezoid bool) {
	for i := 0; i < count; i++ {
		ox := baseX + int(r.NextIntN(16))
		var oy int
		if trapezoid && maxY > minY {
			span := maxY - minY
			half := span / 2
			rem := span - half
			oy = sampleUniformInt(r, 0, rem) + sampleUniformInt(r, 0, half) + minY
		} else {
			oy = sampleUniformInt(r, minY, maxY)
		}
		oz := baseZ + int(r.NextIntN(16))
		n := int(r.NextIntN(int32(size + 1)))
		for j := 0; j < n; j++ {
			dist := min(j, 7)
			dx := int(math.Round(float64((r.NextFloat() - r.NextFloat()) * float32(dist))))
			dy := int(math.Round(float64((r.NextFloat() - r.NextFloat()) * float32(dist))))
			dz := int(math.Round(float64((r.NextFloat() - r.NextFloat()) * float32(dist))))
			px, py, pz := ox+dx, oy+dy, oz+dz
			cur := reg.getBlock(px, py, pz)
			if cur != StateNetherrack && cur != StateBasalt && cur != StateBlackstone {
				continue
			}
			if isNetherAir(reg.getBlock(px+1, py, pz)) ||
				isNetherAir(reg.getBlock(px-1, py, pz)) ||
				isNetherAir(reg.getBlock(px, py+1, pz)) ||
				isNetherAir(reg.getBlock(px, py-1, pz)) ||
				isNetherAir(reg.getBlock(px, py, pz+1)) ||
				isNetherAir(reg.getBlock(px, py, pz-1)) {
				continue
			}
			reg.setBlock(px, py, pz, oreState)
		}
	}
}

func extractNetherChunkBiomes(c *Chunk, od *worldgen.OverworldDensity) *[16][16]string {
	var grid [16][16]string
	if c == nil {
		return &grid
	}
	baseX, baseZ := int(c.X)*16, int(c.Z)*16
	netherBiomes := worldgen.NetherBiomeTable()
	for bx := 0; bx < biomeCellsXZ; bx++ {
		lx0 := bx * biomeCellSize
		for bz := 0; bz < biomeCellsXZ; bz++ {
			lz0 := bz * biomeCellSize
			name := biomeNameByID(c.GetBiome(lx0, NetherLavaSeaLevel, lz0))
			if name == "" && od != nil {
				s2D := worldgen.SampleColumn2D(od, od.SeaLevel, baseX+lx0, baseZ+lz0)
				name = netherBiomes.FindBiome(
					worldgen.NewTargetPoint(s2D.Temperature, s2D.Humidity,
						s2D.Continentalness, s2D.Erosion, s2D.Weirdness, 0))
			}
			if name == "" {
				name = "minecraft:nether_wastes"
			}
			for dx := 0; dx < biomeCellSize; dx++ {
				for dz := 0; dz < biomeCellSize; dz++ {
					grid[lx0+dx][lz0+dz] = name
				}
			}
		}
	}
	return &grid
}
