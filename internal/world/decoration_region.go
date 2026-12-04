package world

import (
	"encoding/json"
	"fmt"
	"math"
	"math/bits"
	"sync"
	"sync/atomic"

	"regionio/internal/worldgen"
)

// worldgenTopY holds one chunk column's two WORLDGEN heightmaps as they stood when
// the region was built.
//
// Which heightmaps a write touches is decided by the chunk's status, not by the writer:
// ProtoChunk.setBlockState iterates getPersistedStatus().heightmapsAfter(). ChunkStatus
// gives WORLDGEN_HEIGHTMAPS = {OCEAN_FLOOR_WG, WORLD_SURFACE_WG} to every step through
// SURFACE, and FINAL_HEIGHTMAPS = {OCEAN_FLOOR, WORLD_SURFACE, MOTION_BLOCKING,
// MOTION_BLOCKING_NO_LEAVES} to CARVERS and FEATURES. The status is raised only after a
// step's task returns - ChunkStep.completeChunkGeneration calls setPersistedStatus in the
// continuation - so the carver task runs while the chunk is still at SURFACE and keeps
// writing the WG pair. That is the whole window: carvers are inside it, and FEATURES, where
// structure pieces and every feature write, is outside it. Reading a WG name live therefore
// hands a feature the lakes, veins, springs and canopies that earlier passes painted into
// this same region.
//
// Two things to know before doubting a snapshot instead of an update. It is value-identical
// to vanilla's map because Heightmap.update ignores writes below the tracked height,
// rescans only when the cell at height-1 is replaced, and stores minY for an all-air column;
// so what would break it is a write that bypasses ChunkAccess.setBlockState, not a column
// scan. And OreFeature.place's vein gate is not the only consumer: 34 placed features hand a
// *_WG name to a placement modifier (18 WORLD_SURFACE_WG, 16 OCEAN_FLOOR_WG - the disk,
// seagrass, kelp, patch_grass, leaf_litter, berry, dead_bush, waterlily, sea_pickle and
// lake_lava families) and HeightmapPlacement filters nothing, so all of them read this
// snapshot now.
type worldgenTopY struct {
	surface [256]int32
	floor   [256]int32
}

// Static lookup tables for decoration hot paths, initialized once from blocks.json.
var (
	decorStaticOnce      sync.Once
	decorCountLayerEmpty [totalBlockStates]bool
	decorPostProcessKind [totalBlockStates]uint8
)

const (
	ppKindNone uint8 = iota
	ppKindFence
	ppKindWallTorch
	ppKindSnow
	ppKindBubbleHolder
)

func initDecorStaticTables() {
	decorStaticOnce.Do(func() {
		stateByIDOnce.Do(buildStateTable)
		for id := 0; id < totalBlockStates; id++ {
			st := uint16(id)
			info := stateByIDTable[id]
			if info.Name == "" {
				continue
			}
			if isAirState(st) || info.Name == "minecraft:water" || stateSpecialTable[id]&specialLava != 0 {
				decorCountLayerEmpty[id] = true
			}
			switch {
			case IsFenceBlock(st):
				decorPostProcessKind[id] = ppKindFence
			case info.Name == "minecraft:wall_torch":
				decorPostProcessKind[id] = ppKindWallTorch
			case info.Name == "minecraft:snow":
				decorPostProcessKind[id] = ppKindSnow
			case canHoldBubbleColumn(st):
				decorPostProcessKind[id] = ppKindBubbleHolder
			}
		}
	})
}

// featureSetFastIndex caches per-stage feature->biomeID bitmasks,
// biome-subset feature schedules, and compiled fast block predicates for a
// *worldgen.FeatureSet so repeated decorationRegion calls avoid per-block
// string/map lookups and slice allocs.
type featureSetFastIndex struct {
	set            *worldgen.FeatureSet
	stageMasks     []map[string][4]uint64
	scheduleMu     sync.RWMutex
	scheduleCache  map[scheduleCacheKey][]worldgen.ScheduledFeature
	netherSchedBuf [10][32][]worldgen.ScheduledFeature
	netherSchedSet [10][32]bool
	predMu         sync.RWMutex
	predCache      map[string]*fastBlockPredicate
}

type fastPredKind uint8

const (
	fpFallback fastPredKind = iota
	fpTrue
	fpSolid
	fpHasSturdyFace
	fpInsideWorldBounds
	fpSingleState
	fpStateTable
	fpAllOf
	fpAnyOf
	fpNot
)

type fastBlockPredicate struct {
	kind        fastPredKind
	offset      [3]int
	singleState uint16
	table       *[totalBlockStates]bool
	child       *fastBlockPredicate
	children    []*fastBlockPredicate
	orig        *compiledBlockPredicate
}

func compileFastBlockPredicate(set *worldgen.FeatureSet, p *compiledBlockPredicate) *fastBlockPredicate {
	if p == nil || p.err != nil {
		return &fastBlockPredicate{kind: fpFallback, orig: p}
	}
	fp := &fastBlockPredicate{
		offset: p.offset,
		orig:   p,
	}
	switch p.typ {
	case "minecraft:true":
		fp.kind = fpTrue
	case "minecraft:solid":
		fp.kind = fpSolid
	case "minecraft:has_sturdy_face":
		fp.kind = fpHasSturdyFace
	case "minecraft:inside_world_bounds":
		fp.kind = fpInsideWorldBounds
	case "minecraft:replaceable":
		stateByIDOnce.Do(buildStateTable)
		tbl := new([totalBlockStates]bool)
		bt := getCachedBlockTag(set, "minecraft:replaceable")
		for name := range bt.set {
			for _, id := range idsByName[name] {
				if int(id) < totalBlockStates {
					tbl[id] = true
				}
			}
		}
		fp.kind = fpStateTable
		fp.table = tbl
	case "minecraft:matching_blocks":
		stateByIDOnce.Do(buildStateTable)
		count := 0
		var only uint16
		for _, name := range p.blocks {
			for _, id := range idsByName[name] {
				if int(id) < totalBlockStates {
					only = id
					count++
				}
			}
		}
		if count == 1 {
			fp.kind = fpSingleState
			fp.singleState = only
		} else {
			tbl := new([totalBlockStates]bool)
			for _, name := range p.blocks {
				for _, id := range idsByName[name] {
					if int(id) < totalBlockStates {
						tbl[id] = true
					}
				}
			}
			fp.kind = fpStateTable
			fp.table = tbl
		}
	case "minecraft:matching_block_tag":
		stateByIDOnce.Do(buildStateTable)
		tbl := new([totalBlockStates]bool)
		bt := getCachedBlockTag(set, p.tag)
		for name := range bt.set {
			for _, id := range idsByName[name] {
				if int(id) < totalBlockStates {
					tbl[id] = true
				}
			}
		}
		fp.kind = fpStateTable
		fp.table = tbl
	case "minecraft:matching_fluids":
		stateByIDOnce.Do(buildStateTable)
		tbl := new([totalBlockStates]bool)
		for id := 0; id < totalBlockStates; id++ {
			st := uint16(id)
			if stateFlags(st)&flagFluid == 0 {
				if p.matchEmpty {
					tbl[id] = true
				}
			} else if (p.matchWater && isWaterState(st)) || (p.matchLava && isLavaState(st)) {
				tbl[id] = true
			}
		}
		fp.kind = fpStateTable
		fp.table = tbl
	case "minecraft:all_of":
		fp.kind = fpAllOf
		fp.children = make([]*fastBlockPredicate, len(p.children))
		for i, ch := range p.children {
			fp.children[i] = compileFastBlockPredicate(set, ch)
		}
	case "minecraft:any_of":
		fp.kind = fpAnyOf
		fp.children = make([]*fastBlockPredicate, len(p.children))
		for i, ch := range p.children {
			fp.children[i] = compileFastBlockPredicate(set, ch)
		}
	case "minecraft:not":
		fp.kind = fpNot
		fp.child = compileFastBlockPredicate(set, p.child)
	default:
		fp.kind = fpFallback
	}
	return fp
}

func (idx *featureSetFastIndex) getFastPredicate(raw json.RawMessage) *fastBlockPredicate {
	idx.predMu.RLock()
	if fp, ok := idx.predCache[string(raw)]; ok {
		idx.predMu.RUnlock()
		return fp
	}
	idx.predMu.RUnlock()

	cp := getCompiledBlockPredicate(raw)
	fp := compileFastBlockPredicate(idx.set, cp)
	idx.predMu.Lock()
	if len(idx.predCache) >= maxCompiledBlockPredicates {
		clear(idx.predCache)
	}
	idx.predCache[string(raw)] = fp
	idx.predMu.Unlock()
	return fp
}

func (r *decorationRegion) evalFastBlockPredicate(set *worldgen.FeatureSet, fp *fastBlockPredicate, pos worldgen.FeaturePosition) (bool, error) {
	pos.X += fp.offset[0]
	pos.Y += fp.offset[1]
	pos.Z += fp.offset[2]
	switch fp.kind {
	case fpTrue:
		return true, nil
	case fpSingleState:
		return r.getBlock(pos.X, pos.Y, pos.Z) == fp.singleState, nil
	case fpStateTable:
		st := r.getBlock(pos.X, pos.Y, pos.Z)
		return int(st) < totalBlockStates && fp.table[st], nil
	case fpSolid:
		return isSolidState(r.getBlock(pos.X, pos.Y, pos.Z)), nil
	case fpHasSturdyFace:
		return fullSolidState(r.getBlock(pos.X, pos.Y, pos.Z)), nil
	case fpInsideWorldBounds:
		if !r.boundsReady {
			r.initBounds()
		}
		return pos.Y >= r.cachedMinY && pos.Y < r.cachedMaxY, nil
	case fpAllOf:
		for _, ch := range fp.children {
			ok, err := r.evalFastBlockPredicate(set, ch, pos)
			if err != nil || !ok {
				return ok, err
			}
		}
		return true, nil
	case fpAnyOf:
		for _, ch := range fp.children {
			ok, err := r.evalFastBlockPredicate(set, ch, pos)
			if err != nil {
				return false, err
			}
			if ok {
				return true, nil
			}
		}
		return false, nil
	case fpNot:
		ok, err := r.evalFastBlockPredicate(set, fp.child, pos)
		if err != nil {
			return false, err
		}
		return !ok, nil
	default:
		// Undo offset because evalBlockPredicate applies fp.orig.offset itself.
		pos.X -= fp.offset[0]
		pos.Y -= fp.offset[1]
		pos.Z -= fp.offset[2]
		return r.evalBlockPredicate(set, fp.orig, pos)
	}
}

type scheduleCacheKey struct {
	nether bool
	stage  int
	mask   [4]uint64
}

var (
	defaultFeatureIndexPtr atomic.Pointer[featureSetFastIndex]
	featureIndexMu         sync.RWMutex
	featureIndexBySet      = map[*worldgen.FeatureSet]*featureSetFastIndex{}
)

func getFeatureSetFastIndex(set *worldgen.FeatureSet) *featureSetFastIndex {
	if set == nil {
		return nil
	}
	if idx := defaultFeatureIndexPtr.Load(); idx != nil && idx.set == set {
		return idx
	}
	featureIndexMu.RLock()
	idx := featureIndexBySet[set]
	featureIndexMu.RUnlock()
	if idx != nil {
		return idx
	}
	built := buildFeatureSetFastIndex(set)
	featureIndexMu.Lock()
	if existing := featureIndexBySet[set]; existing != nil {
		featureIndexMu.Unlock()
		return existing
	}
	featureIndexBySet[set] = built
	if defaultFeatureIndexPtr.Load() == nil {
		defaultFeatureIndexPtr.Store(built)
	}
	featureIndexMu.Unlock()
	return built
}

func buildFeatureSetFastIndex(set *worldgen.FeatureSet) *featureSetFastIndex {
	maxStages := 0
	for _, b := range set.Biomes {
		if len(b.Features) > maxStages {
			maxStages = len(b.Features)
		}
	}
	stageMasks := make([]map[string][4]uint64, maxStages)
	for st := 0; st < maxStages; st++ {
		stageMasks[st] = make(map[string][4]uint64, 64)
	}
	for id := 0; id < 256; id++ {
		name := biomeNameByID(uint16(id))
		if name == "" {
			continue
		}
		biome, ok := set.Biomes[name]
		if !ok {
			continue
		}
		word := id >> 6
		bit := uint64(1) << uint(id&63)
		for st, feats := range biome.Features {
			m := stageMasks[st]
			for _, feat := range feats {
				mask := m[feat]
				mask[word] |= bit
				m[feat] = mask
			}
		}
	}
	return &featureSetFastIndex{
		set:           set,
		stageMasks:    stageMasks,
		scheduleCache: make(map[scheduleCacheKey][]worldgen.ScheduledFeature, 64),
		predCache:     make(map[string]*fastBlockPredicate, 64),
	}
}

func (idx *featureSetFastIndex) featureBiomeMask(stage int, feature string) ([4]uint64, bool) {
	if idx == nil || stage < 0 || stage >= len(idx.stageMasks) {
		return [4]uint64{}, false
	}
	mask, ok := idx.stageMasks[stage][feature]
	return mask, ok
}

func maskContainsBiome(mask [4]uint64, id uint16) bool {
	if id >= 256 {
		return false
	}
	return mask[id>>6]&(uint64(1)<<uint(id&63)) != 0
}

// netherBiomeBitIndex maps the 5 Nether biome IDs to compact 5-bit indices 0..4.
var (
	netherBiomeBitsOnce sync.Once
	netherBiomeBitIDs   [5]uint16
)

func initNetherBiomeBitIDs() {
	netherBiomeBitsOnce.Do(func() {
		for i, name := range netherBiomeOrder {
			netherBiomeBitIDs[i] = biomeID(name)
		}
	})
}

func compactNetherMask(mask [4]uint64) (uint8, bool) {
	initNetherBiomeBitIDs()
	var compact uint8
	var covered [4]uint64
	for i, id := range netherBiomeBitIDs {
		w := id >> 6
		b := uint64(1) << uint(id&63)
		if mask[w]&b != 0 {
			compact |= uint8(1) << uint(i)
			covered[w] |= b
		}
	}
	if mask != covered {
		return 0, false
	}
	return compact, true
}

func (idx *featureSetFastIndex) cachedSchedule(nether bool, stage int, mask [4]uint64, sourceBiomes []string) ([]worldgen.ScheduledFeature, error) {
	if nether && stage >= 0 && stage < len(idx.netherSchedSet) {
		if cm, ok := compactNetherMask(mask); ok {
			idx.scheduleMu.RLock()
			if idx.netherSchedSet[stage][cm] {
				res := idx.netherSchedBuf[stage][cm]
				idx.scheduleMu.RUnlock()
				return res, nil
			}
			idx.scheduleMu.RUnlock()
			res, err := idx.set.FeatureSchedule(netherBiomeOrder, sourceBiomes, stage)
			if err != nil {
				return nil, err
			}
			idx.scheduleMu.Lock()
			idx.netherSchedBuf[stage][cm] = res
			idx.netherSchedSet[stage][cm] = true
			idx.scheduleMu.Unlock()
			return res, nil
		}
	}
	key := scheduleCacheKey{nether: nether, stage: stage, mask: mask}
	idx.scheduleMu.RLock()
	if res, ok := idx.scheduleCache[key]; ok {
		idx.scheduleMu.RUnlock()
		return res, nil
	}
	idx.scheduleMu.RUnlock()

	biomeOrder := possibleBiomeOrder()
	if nether {
		biomeOrder = netherBiomeOrder
	}
	res, err := idx.set.FeatureSchedule(biomeOrder, sourceBiomes, stage)
	if err != nil {
		return nil, err
	}
	idx.scheduleMu.Lock()
	idx.scheduleCache[key] = res
	idx.scheduleMu.Unlock()
	return res, nil
}

// postProcessScratch is a pooled open-addressed deduplication table and position
// buffer for markForPostProcessing / runPostProcessing, avoiding multi-megabyte
// map growth per Nether/Overworld decoration region.
type postProcessScratch struct {
	table     []uint64 // stores packed(x,y,z)+1; 0 means empty
	usedSlots []uint32 // tracks occupied table slots when sparse for O(k) reset
	positions [][3]int
	count     int
}

const (
	ppInitialTableSize = 1024
	ppMaxPooledTable   = 1 << 16
	ppMaxPooledPos     = 32768
)

var postProcessScratchPool = sync.Pool{
	New: func() any {
		return &postProcessScratch{
			table:     make([]uint64, ppInitialTableSize),
			usedSlots: make([]uint32, 0, 256),
			positions: make([][3]int, 0, 256),
		}
	},
}

func packPostProcessPos(x, y, z int) (uint64, bool) {
	if x < -(1<<25) || x >= (1<<25) || z < -(1<<25) || z >= (1<<25) || y < -(1<<11) || y >= (1<<11) {
		return 0, false
	}
	return (uint64(uint32(x)&0x3ffffff)<<38 | uint64(uint32(z)&0x3ffffff)<<12 | uint64(uint32(y)&0xfff)) + 1, true
}

func hashPackedPos(k uint64) uint64 {
	k ^= k >> 33
	k *= 0xff51afd7ed558ccd
	k ^= k >> 33
	return k
}

func (s *postProcessScratch) add(packed uint64) bool {
	if s.count*2 >= len(s.table) {
		s.grow()
	}
	mask := uint64(len(s.table) - 1)
	slot := hashPackedPos(packed) & mask
	for {
		cur := s.table[slot]
		if cur == 0 {
			s.table[slot] = packed
			s.count++
			if len(s.usedSlots) < len(s.table)>>4 {
				s.usedSlots = append(s.usedSlots, uint32(slot))
			}
			return true
		}
		if cur == packed {
			return false
		}
		slot = (slot + 1) & mask
	}
}

func (s *postProcessScratch) grow() {
	newCap := len(s.table) * 2
	if newCap < ppInitialTableSize {
		newCap = ppInitialTableSize
	}
	newTable := make([]uint64, newCap)
	mask := uint64(newCap - 1)
	for _, k := range s.table {
		if k == 0 {
			continue
		}
		slot := hashPackedPos(k) & mask
		for newTable[slot] != 0 {
			slot = (slot + 1) & mask
		}
		newTable[slot] = k
	}
	s.table = newTable
	s.usedSlots = s.usedSlots[:0]
}

func (s *postProcessScratch) resetAndRelease() {
	if len(s.table) > ppMaxPooledTable || cap(s.positions) > ppMaxPooledPos {
		return
	}
	if s.count > 0 {
		if len(s.usedSlots) == s.count {
			for _, slot := range s.usedSlots {
				s.table[slot] = 0
			}
		} else {
			clear(s.table)
		}
	}
	s.count = 0
	s.usedSlots = s.usedSlots[:0]
	s.positions = s.positions[:0]
	postProcessScratchPool.Put(s)
}

// decorationRegion is the mutable terrain view used while replaying source
// chunk feature passes. A target needs base terrain through radius two: its nine
// possible source chunks each inspect biomes in their own radius-one region.
type decorationRegion struct {
	chunks  map[[2]int32]*Chunk
	sourceX int32
	sourceZ int32
	// worldgen freezes the *_WG heightmaps; the region's chunks are mutable from
	// here on, so this is the only moment the frozen values can be taken.
	worldgen          map[[2]int32]*worldgenTopY
	sourceBiomesCache map[[2]int32][]string
	// biomeZoomSeed is BiomeManager.obfuscateSeed(worldSeed), which getBiome needs
	// and the chunks alone cannot supply. Every stage entry point that receives the
	// world seed binds it; see bindSeed.
	biomeZoomSeed            int64
	biomeWorldSeed           int64
	biomeZoomBound           bool
	regionRandoms            map[[2]int32]worldgen.RandomSource
	postProcessPositions     [][3]int
	postProcessSeen          map[[3]int]struct{}
	ppScratch                *postProcessScratch
	deferOceanRuinPhysics    bool
	deferredOceanRuinWritten [][3]int
	pendingOceanRuins        []*pendingOceanRuinBatch
	placedOceanRuinChunks    map[[2]int32]bool
	deferAncientCities       bool
	pendingAncientCities     []*JigsawStart
	placedAncientCityChunks  map[[2]int32]bool

	// Cached dimension bounds and fast flat chunk/topY/biome lookup grid.
	boundsReady      bool
	uniformBounds    bool
	netherRegion     bool
	exclusive        bool
	hasSetBlockTrace bool
	cachedMinY       int
	cachedHeight     int
	cachedMaxY       int
	cachedGenMin     int
	cachedGenH       int

	gridMinX       int32
	gridMinZ       int32
	gridSizeX      int32
	gridSizeZ      int32
	grid           []*Chunk
	gridTopY       []*worldgenTopY
	gridBiomeMasks [][4]uint64
	gridBiomeReady []bool
	gridBuf        [64]*Chunk
	gridTopYBuf    [64]*worldgenTopY
	gridBiomeBuf   [64][4]uint64
	gridReadyBuf   [64]bool

	// Cached 3x3 source biome mask and uniform biome fast-path state.
	sourceMaskValid    bool
	sourceMaskX        int32
	sourceMaskZ        int32
	sourceMask         [4]uint64
	sourceUniformBiome int32 // >=0 when all 9 chunks in 3x3 have identical single biome ID, else -1

	// Cached base PlacementContext closures (eliminates per-feature closure allocs).
	basePlacementReady bool
	basePlacementCtx   worldgen.PlacementContext
	predCache          [4]rawPredSlot
	predCachePos       uint8
}

type rawPredSlot struct {
	ptr  *byte
	n    int
	pred *fastBlockPredicate
}

func newDecorationRegion(chunks []*Chunk) (*decorationRegion, error) {
	return newDecorationRegionWithTopY(chunks, nil)
}

func newDecorationRegionWithTopY(chunks []*Chunk, topYs map[[2]int32]*worldgenTopY) (*decorationRegion, error) {
	initDecorStaticTables()
	region := &decorationRegion{
		chunks:             make(map[[2]int32]*Chunk, len(chunks)),
		exclusive:          topYs != nil,
		hasSetBlockTrace:   setBlockTrace() != nil,
		sourceUniformBiome: -1,
	}
	if len(chunks) == 0 {
		region.worldgen = make(map[[2]int32]*worldgenTopY)
		region.boundsReady = true
		region.cachedMinY = MinY
		region.cachedHeight = WorldHeight
		region.cachedMaxY = MinY + WorldHeight
		region.cachedGenMin = MinY
		region.cachedGenH = WorldHeight
		return region, nil
	}

	minCX, maxCX := chunks[0].X, chunks[0].X
	minCZ, maxCZ := chunks[0].Z, chunks[0].Z
	for _, chunk := range chunks {
		if chunk == nil {
			return nil, fmt.Errorf("world: nil chunk in decoration region")
		}
		if chunk.X < minCX {
			minCX = chunk.X
		}
		if chunk.X > maxCX {
			maxCX = chunk.X
		}
		if chunk.Z < minCZ {
			minCZ = chunk.Z
		}
		if chunk.Z > maxCZ {
			maxCZ = chunk.Z
		}
	}

	sizeX := int64(maxCX) - int64(minCX) + 1
	sizeZ := int64(maxCZ) - int64(minCZ) + 1
	useGrid := sizeX > 0 && sizeZ > 0 && sizeX*sizeZ <= 256
	if useGrid {
		n := int(sizeX * sizeZ)
		region.gridMinX = minCX
		region.gridMinZ = minCZ
		region.gridSizeX = int32(sizeX)
		region.gridSizeZ = int32(sizeZ)
		if n <= len(region.gridBuf) {
			region.grid = region.gridBuf[:n]
			region.gridTopY = region.gridTopYBuf[:n]
			region.gridBiomeMasks = region.gridBiomeBuf[:n]
			region.gridBiomeReady = region.gridReadyBuf[:n]
		} else {
			region.grid = make([]*Chunk, n)
			region.gridTopY = make([]*worldgenTopY, n)
			region.gridBiomeMasks = make([][4]uint64, n)
			region.gridBiomeReady = make([]bool, n)
		}
	} else {
		region.worldgen = make(map[[2]int32]*worldgenTopY, len(chunks))
	}

	first := chunks[0]
	nether := first.minY() == netherMinY && first.noSkylight
	firstMinY := first.minY()
	firstH := first.worldHeight()
	region.boundsReady = true
	region.uniformBounds = true
	region.netherRegion = nether
	if nether {
		region.cachedMinY = netherMinY
		region.cachedHeight = NetherDimensionType.Height
		region.cachedMaxY = netherMinY + NetherDimensionType.Height
		region.cachedGenMin = netherMinY
		region.cachedGenH = netherHeight
	} else {
		region.cachedMinY = MinY
		region.cachedHeight = WorldHeight
		region.cachedMaxY = MinY + WorldHeight
		region.cachedGenMin = MinY
		region.cachedGenH = WorldHeight
	}
	if firstMinY != region.cachedMinY || firstH != region.cachedHeight {
		region.uniformBounds = false
	}

	gSizeZ := int(region.gridSizeZ)
	for _, chunk := range chunks {
		if chunk.minY() != firstMinY || chunk.worldHeight() != firstH {
			region.uniformBounds = false
		}
		key := [2]int32{chunk.X, chunk.Z}
		if useGrid {
			idx := int(chunk.X-minCX)*gSizeZ + int(chunk.Z-minCZ)
			if region.grid[idx] != nil {
				return nil, fmt.Errorf("world: duplicate decoration chunk (%d,%d)", chunk.X, chunk.Z)
			}
			region.grid[idx] = chunk
			region.chunks[key] = chunk
			if topY := topYs[key]; topY != nil {
				region.gridTopY[idx] = topY
			} else {
				region.gridTopY[idx] = freezeWorldgenTopY(chunk)
			}
		} else {
			if _, exists := region.chunks[key]; exists {
				return nil, fmt.Errorf("world: duplicate decoration chunk (%d,%d)", chunk.X, chunk.Z)
			}
			region.chunks[key] = chunk
			if topY := topYs[key]; topY != nil {
				region.worldgen[key] = topY
			} else {
				region.worldgen[key] = freezeWorldgenTopY(chunk)
			}
		}
	}
	return region, nil
}

func (r *decorationRegion) initBounds() {
	if r == nil {
		return
	}
	initDecorStaticTables()
	nether := r.isNetherRegion()
	r.netherRegion = nether
	r.hasSetBlockTrace = setBlockTrace() != nil
	if nether {
		r.cachedMinY = netherMinY
		r.cachedHeight = NetherDimensionType.Height
		r.cachedMaxY = netherMinY + NetherDimensionType.Height
		r.cachedGenMin = netherMinY
		r.cachedGenH = netherHeight
	} else {
		r.cachedMinY = MinY
		r.cachedHeight = WorldHeight
		r.cachedMaxY = MinY + WorldHeight
		r.cachedGenMin = MinY
		r.cachedGenH = WorldHeight
	}
	r.sourceUniformBiome = -1
	r.boundsReady = true
}

func freezeWorldgenTopY(chunk *Chunk) *worldgenTopY {
	frozen := &worldgenTopY{}
	minY := chunk.minY()
	startSec, endSec := chunk.sectionBounds()
	chunk.mu.RLock()
	defer chunk.mu.RUnlock()
	topSec := startSec - 1
	for si := endSec - 1; si >= startSec; si-- {
		if chunk.sections[si] != nil {
			topSec = si
			break
		}
	}
	if topSec < startSec {
		for i := range frozen.surface {
			frozen.surface[i] = int32(minY)
			frozen.floor[i] = int32(minY)
		}
		return frozen
	}
	for localZ := 0; localZ < 16; localZ++ {
		zOff := localZ << 4
		for localX := 0; localX < 16; localX++ {
			index := zOff + localX
			surface, floor := minY, minY
			colOff := zOff | localX
		secLoop:
			for si := topSec; si >= startSec; si-- {
				sec := chunk.sections[si]
				if sec == nil {
					continue
				}
				baseY := MinY + (si << 4)
				for ly := 15; ly >= 0; ly-- {
					state := sec[(ly<<8)|colOff]
					if isAirState(state) {
						continue
					}
					y := baseY + ly
					if surface == minY {
						surface = y + 1
					}
					if floor == minY && stateFlags(state)&flagBlocksMotion != 0 {
						floor = y + 1
					}
					if surface != minY && floor != minY {
						break secLoop
					}
				}
			}
			frozen.surface[index] = int32(surface)
			frozen.floor[index] = int32(floor)
		}
	}
	return frozen
}

func (r *decorationRegion) chunkAt(cx, cz int32) *Chunk {
	if r.gridSizeX > 0 {
		ux := uint32(cx - r.gridMinX)
		uz := uint32(cz - r.gridMinZ)
		if ux < uint32(r.gridSizeX) && uz < uint32(r.gridSizeZ) {
			return r.grid[int(ux)*int(r.gridSizeZ)+int(uz)]
		}
		return nil
	}
	return r.chunks[[2]int32{cx, cz}]
}

func (r *decorationRegion) topYAt(cx, cz int32) *worldgenTopY {
	if r.gridSizeX > 0 {
		ux := uint32(cx - r.gridMinX)
		uz := uint32(cz - r.gridMinZ)
		if ux < uint32(r.gridSizeX) && uz < uint32(r.gridSizeZ) {
			return r.gridTopY[int(ux)*int(r.gridSizeZ)+int(uz)]
		}
		return nil
	}
	return r.worldgen[[2]int32{cx, cz}]
}

func (r *decorationRegion) setSource(cx, cz int32) error {
	if r.chunkAt(cx, cz) == nil {
		return fmt.Errorf("world: decoration source (%d,%d) unavailable", cx, cz)
	}
	if r.sourceX != cx || r.sourceZ != cz {
		r.sourceX, r.sourceZ = cx, cz
		r.sourceMaskValid = false
		r.sourceUniformBiome = -1
	}
	return nil
}

func (r *decorationRegion) chunkAtBlock(x, z int) *Chunk {
	return r.chunkAt(int32(x>>4), int32(z>>4))
}

func (r *decorationRegion) minY() int {
	if r == nil {
		return MinY
	}
	if !r.boundsReady {
		r.initBounds()
	}
	return r.cachedMinY
}

func (r *decorationRegion) worldHeight() int {
	if r == nil {
		return WorldHeight
	}
	if !r.boundsReady {
		r.initBounds()
	}
	return r.cachedHeight
}

func (r *decorationRegion) genMinY() int {
	if r == nil {
		return MinY
	}
	if !r.boundsReady {
		r.initBounds()
	}
	return r.cachedGenMin
}

func (r *decorationRegion) genHeight() int {
	if r == nil {
		return WorldHeight
	}
	if !r.boundsReady {
		r.initBounds()
	}
	return r.cachedGenH
}

func (r *decorationRegion) getBlock(x, y, z int) uint16 {
	if !r.boundsReady {
		r.initBounds()
	}
	if y < r.cachedMinY || y >= r.cachedMaxY {
		return StateAir
	}
	chunk := r.chunkAt(int32(x>>4), int32(z>>4))
	if chunk == nil {
		return StateAir
	}
	if r.exclusive {
		if r.uniformBounds {
			s := chunk.sections[(y-MinY)>>4]
			if s == nil {
				return StateAir
			}
			return s[(y&15)<<8|(z&15)<<4|(x&15)]
		}
		return chunk.getBlock(x&15, y, z&15)
	}
	return chunk.GetBlock(x&15, y, z&15)
}

func setChunkBlockExclusiveUniform(chunk *Chunk, lx, y, lz int, state uint16) {
	si := (y - MinY) >> 4
	idx := (y&15)<<8 | (lz&15)<<4 | (lx & 15)
	s := chunk.sections[si]
	if s == nil {
		if state == StateAir {
			return
		}
		s = new([sectionVol]uint16)
		chunk.sections[si] = s
		s[idx] = state
		chunk.lightReady = false
		chunk.lightValidated = false
		return
	}
	if s[idx] == state {
		return
	}
	s[idx] = state
	chunk.lightReady = false
	chunk.lightValidated = false
}

func setChunkBlockExclusive(chunk *Chunk, lx, y, lz int, state uint16) {
	si := (y - MinY) >> 4
	if !chunk.inSectionBounds(si) {
		return
	}
	idx := (y&15)<<8 | (lz&15)<<4 | (lx & 15)
	s := chunk.sections[si]
	if s == nil {
		if state == StateAir {
			return
		}
		s = new([sectionVol]uint16)
		chunk.sections[si] = s
		s[idx] = state
		chunk.lightReady = false
		chunk.lightValidated = false
		return
	}
	if s[idx] == state {
		return
	}
	s[idx] = state
	chunk.lightReady = false
	chunk.lightValidated = false
}

func (r *decorationRegion) setBlock(x, y, z int, state uint16) bool {
	if !r.boundsReady {
		r.initBounds()
	}
	if y < r.cachedMinY || y >= r.cachedMaxY {
		return false
	}
	cx, cz := int32(x>>4), int32(z>>4)
	if r.hasSetBlockTrace && traceSetBlock(x, y, z) {
		fmt.Printf("SETBLOCK (%d,%d,%d) -> %s by source (%d,%d)\n", x, y, z, stateLabel(state), r.sourceX, r.sourceZ)
		dumpTraceStack()
	}
	dx := cx - r.sourceX
	if dx < -1 || dx > 1 {
		return false
	}
	dz := cz - r.sourceZ
	if dz < -1 || dz > 1 {
		return false
	}
	chunk := r.chunkAt(cx, cz)
	if chunk == nil {
		return false
	}
	if len(chunk.blockEntities) != 0 {
		clearOverwrittenBlockEntity(chunk, x, y, z, state)
	}
	if r.exclusive {
		if r.uniformBounds {
			setChunkBlockExclusiveUniform(chunk, x&15, y, z&15, state)
		} else {
			setChunkBlockExclusive(chunk, x&15, y, z&15, state)
		}
	} else {
		chunk.SetBlock(x&15, y, z&15, state)
	}
	if state == StateMagmaBlock || state == StateSoulSand {
		if !r.netherRegion {
			r.markForPostProcessing(x, y+1, z)
		} else if above := r.getBlock(x, y+1, z); int(above) < totalBlockStates && decorPostProcessKind[above] != ppKindNone {
			r.markForPostProcessing(x, y+1, z)
		}
	}
	return true
}

// setBlockGlobal writes into any loaded region chunk, bypassing the ±1
// source guard. Structure pieces write wherever their bounding boxes land
// (mineshaft pieces reach many chunks from their start), clipped by their
// own chunk-box logic.
func (r *decorationRegion) setBlockGlobal(x, y, z int, state uint16) bool {
	if !r.boundsReady {
		r.initBounds()
	}
	if y < r.cachedMinY || y >= r.cachedMaxY {
		return false
	}
	chunk := r.chunkAt(int32(x>>4), int32(z>>4))
	if chunk == nil {
		return false
	}
	if len(chunk.blockEntities) != 0 {
		clearOverwrittenBlockEntity(chunk, x, y, z, state)
	}
	if r.exclusive {
		if r.uniformBounds {
			setChunkBlockExclusiveUniform(chunk, x&15, y, z&15, state)
		} else {
			setChunkBlockExclusive(chunk, x&15, y, z&15, state)
		}
	} else {
		chunk.SetBlock(x&15, y, z&15, state)
	}
	if state == StateMagmaBlock || state == StateSoulSand {
		if !r.netherRegion {
			r.markForPostProcessing(x, y+1, z)
		} else if above := r.getBlock(x, y+1, z); int(above) < totalBlockStates && decorPostProcessKind[above] != ppKindNone {
			r.markForPostProcessing(x, y+1, z)
		}
	}
	return true
}

func isPostProcessAboveBlock(state uint16) bool {
	return state == StateMagmaBlock || state == StateSoulSand
}

func clearOverwrittenBlockEntity(chunk *Chunk, x, y, z int, newState uint16) {
	if len(chunk.blockEntities) == 0 {
		return
	}
	if chunk.GetBlock(x&15, y, z&15) == newState {
		return
	}
	existing, hasExisting := chunk.StructureBlockEntityAt(x, y, z)
	if !hasExisting {
		return
	}
	if st, ok := stateByID(newState); ok {
		if defBE, hasDef := defaultBlockEntityForBlock(st.Name, x, y, z); hasDef && defBE.ID == existing.ID {
			return
		}
	}
	chunk.RemoveStructureBlockEntity(x, y, z)
}

// heightAt mirrors WorldGenRegion.getHeight: one above the highest matching
// block, or MinY when the column has no match. The two *_WG types answer from the
// snapshot this region took at construction; see worldgenTopY.
func (r *decorationRegion) heightAt(kind string, x, z int) int {
	cx, cz := int32(x>>4), int32(z>>4)
	switch kind {
	case "WORLD_SURFACE_WG":
		frozen := r.topYAt(cx, cz)
		if frozen == nil {
			return r.minY()
		}
		return int(frozen.surface[(z&15)*16+(x&15)])
	case "OCEAN_FLOOR_WG":
		frozen := r.topYAt(cx, cz)
		if frozen == nil {
			return r.minY()
		}
		return int(frozen.floor[(z&15)*16+(x&15)])
	}
	chunk := r.chunkAt(cx, cz)
	if chunk == nil {
		return r.minY()
	}
	minY := chunk.minY()
	startSec, endSec := chunk.sectionBounds()
	colOff := (z&15)<<4 | (x & 15)
	if !r.exclusive {
		chunk.mu.RLock()
		defer chunk.mu.RUnlock()
	}
	switch kind {
	case "WORLD_SURFACE":
		for si := endSec - 1; si >= startSec; si-- {
			sec := chunk.sections[si]
			if sec == nil {
				continue
			}
			baseY := MinY + (si << 4)
			for ly := 15; ly >= 0; ly-- {
				if !isAirState(sec[(ly<<8)|colOff]) {
					return baseY + ly + 1
				}
			}
		}
	case "OCEAN_FLOOR":
		for si := endSec - 1; si >= startSec; si-- {
			sec := chunk.sections[si]
			if sec == nil {
				continue
			}
			baseY := MinY + (si << 4)
			for ly := 15; ly >= 0; ly-- {
				if stateFlags(sec[(ly<<8)|colOff])&flagBlocksMotion != 0 {
					return baseY + ly + 1
				}
			}
		}
	case "MOTION_BLOCKING":
		for si := endSec - 1; si >= startSec; si-- {
			sec := chunk.sections[si]
			if sec == nil {
				continue
			}
			baseY := MinY + (si << 4)
			for ly := 15; ly >= 0; ly-- {
				if blocksMotionOrFluid(sec[(ly<<8)|colOff]) {
					return baseY + ly + 1
				}
			}
		}
	case "MOTION_BLOCKING_NO_LEAVES":
		for si := endSec - 1; si >= startSec; si-- {
			sec := chunk.sections[si]
			if sec == nil {
				continue
			}
			baseY := MinY + (si << 4)
			for ly := 15; ly >= 0; ly-- {
				if blocksMotionNoLeaves(sec[(ly<<8)|colOff]) {
					return baseY + ly + 1
				}
			}
		}
	}
	return minY
}

// bindSeed records the world seed the region's biome lookups are zoomed with. It is
// idempotent and cheap after the first call, so every stage entry point calls it.
func (r *decorationRegion) bindSeed(seed int64) {
	if r.biomeZoomBound && r.biomeWorldSeed == seed {
		return
	}
	r.biomeWorldSeed = seed
	r.biomeZoomSeed = obfuscateBiomeSeed(seed)
	r.biomeZoomBound = true
	r.regionRandoms = nil
}

// regionRandom returns WorldGenRegion.getRandom() for the current source chunk.
// In vanilla 26.1.2 this stream is distinct from FeaturePlaceContext.random() and is
// consumed by SimpleBlockFeature when placing MossyCarpetBlock (pale_moss_carpet).
func (r *decorationRegion) regionRandom() worldgen.RandomSource {
	if r.regionRandoms == nil {
		r.regionRandoms = make(map[[2]int32]worldgen.RandomSource, 9)
	}
	key := [2]int32{r.sourceX, r.sourceZ}
	rng, ok := r.regionRandoms[key]
	if !ok {
		rng = worldgen.WorldGenRegionRandom(r.biomeWorldSeed, r.sourceX, r.sourceZ)
		r.regionRandoms[key] = rng
	}
	return rng
}

func getChunkBiomeExclusive(chunk *Chunk, lx, y, lz int) uint16 {
	si := (y - MinY) >> 4
	if !chunk.inSectionBounds(si) {
		return chunk.biome
	}
	b := chunk.biomes[si]
	if b == nil {
		return chunk.biome
	}
	return b[biomeIndex(lx, y, lz)]
}

// getBiome is WorldGenRegion.getBiome, i.e. LevelReader.getBiome ->
// BiomeManager.getBiome, whose seed WorldGenRegion's constructor builds with
// obfuscateSeed and whose noise source is the region's own chunks. That is what
// BiomeFilter.shouldPlace and StructurePiece.isInInvalidLocation call - the zoomed
// biome of the block, not the 4x4x4 cell containing it. The chunks' stored noise
// biomes already match vanilla's cell for cell, so zooming over them is the whole
// lookup; quart Y is clamped to the world as ChunkAccess.getNoiseBiome clamps it.
func (r *decorationRegion) getBiome(x, y, z int) (uint16, bool) {
	if !r.biomeZoomBound {
		panic("world: decorationRegion.getBiome called before bindSeed; the zoomed biome lookup needs the world seed")
	}
	qx, qy, qz := zoomQuart(r.biomeZoomSeed, x, y, z)
	chunk := r.chunkAt(int32(qx>>2), int32(qz>>2))
	if chunk == nil {
		return 0, false
	}
	minQuartY := chunk.minY() >> 2
	maxQuartY := minQuartY + (chunk.worldHeight() >> 2) - 1
	qy = min(max(qy, minQuartY), maxQuartY)
	if r.exclusive {
		return getChunkBiomeExclusive(chunk, (qx&3)*biomeCellSize, qy*biomeCellSize, (qz&3)*biomeCellSize), true
	}
	return chunk.GetBiome((qx&3)*biomeCellSize, qy*biomeCellSize, (qz&3)*biomeCellSize), true
}

func (r *decorationRegion) biomeAllowsMask(mask [4]uint64, position worldgen.FeaturePosition) bool {
	if r.sourceMaskValid && r.sourceUniformBiome >= 0 && r.biomeZoomBound {
		minX := int(r.sourceX-1)*16 + 2
		maxX := int(r.sourceX+2)*16 - 3
		minZ := int(r.sourceZ-1)*16 + 2
		maxZ := int(r.sourceZ+2)*16 - 3
		if position.X >= minX && position.X <= maxX && position.Z >= minZ && position.Z <= maxZ {
			return maskContainsBiome(mask, uint16(r.sourceUniformBiome))
		}
	}
	id, ok := r.getBiome(position.X, position.Y, position.Z)
	if !ok {
		return false
	}
	return maskContainsBiome(mask, id)
}

func (r *decorationRegion) biomeAllowsFeature(set *worldgen.FeatureSet, feature string, stage int, position worldgen.FeaturePosition) bool {
	if idx := getFeatureSetFastIndex(set); idx != nil {
		if mask, ok := idx.featureBiomeMask(stage, feature); ok {
			return r.biomeAllowsMask(mask, position)
		}
		// Feature not present in any biome<256 at this stage: check fallback only if biome >= 256.
		if r.sourceMaskValid && r.sourceUniformBiome >= 0 && r.biomeZoomBound {
			minX := int(r.sourceX-1)*16 + 2
			maxX := int(r.sourceX+2)*16 - 3
			minZ := int(r.sourceZ-1)*16 + 2
			maxZ := int(r.sourceZ+2)*16 - 3
			if position.X >= minX && position.X <= maxX && position.Z >= minZ && position.Z <= maxZ {
				return false
			}
		}
	}
	id, ok := r.getBiome(position.X, position.Y, position.Z)
	if !ok {
		return false
	}
	biome, ok := set.Biomes[biomeNameByID(id)]
	if !ok || stage < 0 || stage >= len(biome.Features) {
		return false
	}
	for _, name := range biome.Features[stage] {
		if name == feature {
			return true
		}
	}
	return false
}

func computeChunkBiomeMask(chunk *Chunk, exclusive bool) [4]uint64 {
	var mask [4]uint64
	if chunk == nil {
		return mask
	}
	startSec, endSec := chunk.sectionBounds()
	if !exclusive {
		chunk.mu.RLock()
		defer chunk.mu.RUnlock()
	}
	for si := startSec; si < endSec; si++ {
		b := chunk.biomes[si]
		if b == nil {
			id := chunk.biome
			if id < 256 {
				mask[id>>6] |= uint64(1) << uint(id&63)
			}
			continue
		}
		for _, id := range b {
			if id < 256 {
				mask[id>>6] |= uint64(1) << uint(id&63)
			}
		}
	}
	return mask
}

func (r *decorationRegion) chunkBiomeMask(cx, cz int32) ([4]uint64, bool) {
	if r.gridSizeX > 0 {
		ux := uint32(cx - r.gridMinX)
		uz := uint32(cz - r.gridMinZ)
		if ux >= uint32(r.gridSizeX) || uz >= uint32(r.gridSizeZ) {
			return [4]uint64{}, false
		}
		idx := int(ux)*int(r.gridSizeZ) + int(uz)
		chunk := r.grid[idx]
		if chunk == nil {
			return [4]uint64{}, false
		}
		if !r.gridBiomeReady[idx] {
			r.gridBiomeMasks[idx] = computeChunkBiomeMask(chunk, r.exclusive)
			r.gridBiomeReady[idx] = true
		}
		return r.gridBiomeMasks[idx], true
	}
	chunk := r.chunks[[2]int32{cx, cz}]
	if chunk == nil {
		return [4]uint64{}, false
	}
	return computeChunkBiomeMask(chunk, r.exclusive), true
}

func (r *decorationRegion) ensureSourceBiomeMask() [4]uint64 {
	if r.sourceMaskValid && r.sourceMaskX == r.sourceX && r.sourceMaskZ == r.sourceZ {
		return r.sourceMask
	}
	var mask [4]uint64
	allPresent := true
	for cx := r.sourceX - 1; cx <= r.sourceX+1; cx++ {
		for cz := r.sourceZ - 1; cz <= r.sourceZ+1; cz++ {
			cm, ok := r.chunkBiomeMask(cx, cz)
			if !ok {
				allPresent = false
				continue
			}
			mask[0] |= cm[0]
			mask[1] |= cm[1]
			mask[2] |= cm[2]
			mask[3] |= cm[3]
		}
	}
	r.sourceMask = mask
	r.sourceMaskX = r.sourceX
	r.sourceMaskZ = r.sourceZ
	r.sourceMaskValid = true
	r.sourceUniformBiome = -1
	if allPresent {
		totalBits := bits.OnesCount64(mask[0]) + bits.OnesCount64(mask[1]) + bits.OnesCount64(mask[2]) + bits.OnesCount64(mask[3])
		if totalBits == 1 {
			for w := 0; w < 4; w++ {
				if mask[w] != 0 {
					r.sourceUniformBiome = int32(w*64 + bits.TrailingZeros64(mask[w]))
					break
				}
			}
		}
	}
	return mask
}

func (r *decorationRegion) sourceBiomes() []string {
	key := [2]int32{r.sourceX, r.sourceZ}
	if cached, ok := r.sourceBiomesCache[key]; ok {
		return cached
	}
	mask := r.ensureSourceBiomeMask()
	names := make([]string, 0, 8)
	for w := 0; w < 4; w++ {
		word := mask[w]
		for word != 0 {
			bit := bits.TrailingZeros64(word)
			id := uint16(w*64 + bit)
			names = append(names, biomeNameByID(id))
			word &= word - 1
		}
	}
	if r.sourceBiomesCache == nil {
		r.sourceBiomesCache = make(map[[2]int32][]string, 9)
	}
	r.sourceBiomesCache[key] = names
	return names
}

var netherBiomeOrder = []string{
	"minecraft:nether_wastes",
	"minecraft:soul_sand_valley",
	"minecraft:crimson_forest",
	"minecraft:warped_forest",
	"minecraft:basalt_deltas",
}

func (r *decorationRegion) scheduledFeatures(stage int) ([]worldgen.ScheduledFeature, error) {
	set, err := worldgen.LoadFeatureSet()
	if err != nil {
		return nil, err
	}
	return r.scheduledFeaturesWithSet(set, stage)
}

func (r *decorationRegion) scheduledFeaturesWithSet(set *worldgen.FeatureSet, stage int) ([]worldgen.ScheduledFeature, error) {
	if err := r.ensureSourceNeighborhood(); err != nil {
		return nil, err
	}
	if !r.boundsReady {
		r.initBounds()
	}
	mask := r.ensureSourceBiomeMask()
	if idx := getFeatureSetFastIndex(set); idx != nil {
		return idx.cachedSchedule(r.netherRegion, stage, mask, r.sourceBiomes())
	}
	biomeOrder := possibleBiomeOrder()
	if r.netherRegion {
		biomeOrder = netherBiomeOrder
	}
	return set.FeatureSchedule(biomeOrder, r.sourceBiomes(), stage)
}

func (r *decorationRegion) ensureSourceNeighborhood() error {
	for cx := r.sourceX - 1; cx <= r.sourceX+1; cx++ {
		for cz := r.sourceZ - 1; cz <= r.sourceZ+1; cz++ {
			if r.chunkAt(cx, cz) == nil {
				return fmt.Errorf("world: source biome neighborhood missing (%d,%d)", cx, cz)
			}
		}
	}
	return nil
}

func isCountLayerEmpty(state uint16) bool {
	initDecorStaticTables()
	return int(state) < totalBlockStates && decorCountLayerEmpty[state]
}

func (r *decorationRegion) findOnGroundYPosition(x, startY, z, targetLayer int) int {
	if !r.boundsReady {
		r.initBounds()
	}
	minYPlus1 := r.cachedGenMin + 1
	if startY < minYPlus1 {
		return math.MaxInt32
	}
	chunk := r.chunkAt(int32(x>>4), int32(z>>4))
	if chunk == nil {
		return math.MaxInt32
	}
	if !r.exclusive {
		chunk.mu.RLock()
		defer chunk.mu.RUnlock()
	}
	colOff := (z&15)<<4 | (x & 15)
	minY := r.cachedMinY
	maxY := r.cachedMaxY
	getCol := func(y int) uint16 {
		if y < minY || y >= maxY {
			return StateAir
		}
		si := (y - MinY) >> 4
		if !chunk.inSectionBounds(si) {
			return StateAir
		}
		s := chunk.sections[si]
		if s == nil {
			return StateAir
		}
		return s[(y&15)<<8|colOff]
	}

	found := 0
	above := getCol(startY)
	aboveEmpty := int(above) < totalBlockStates && decorCountLayerEmpty[above]
	y := startY
	for y >= minYPlus1 {
		by := y - 1
		if by >= minY && by < maxY {
			si := (by - MinY) >> 4
			if chunk.inSectionBounds(si) {
				sec := chunk.sections[si]
				if sec == nil {
					// Entire section is StateAir (empty). Jump straight to its bottom edge.
					secBottomY := MinY + (si << 4)
					nextY := secBottomY
					if nextY < minYPlus1 {
						return math.MaxInt32
					}
					aboveEmpty = true
					y = nextY
					continue
				}
				// Walk remaining rows inside this section down to max(secBottomY, minYPlus1-1).
				secBottomY := MinY + (si << 4)
				stopBY := minYPlus1 - 1
				if secBottomY > stopBY {
					stopBY = secBottomY
				}
				for ly := by - secBottomY; ly >= stopBY-secBottomY; ly-- {
					below := sec[(ly<<8)|colOff]
					belowEmpty := int(below) < totalBlockStates && decorCountLayerEmpty[below]
					if !belowEmpty && aboveEmpty && below != StateBedrock {
						if found == targetLayer {
							return secBottomY + ly + 1
						}
						found++
					}
					aboveEmpty = belowEmpty
				}
				y = stopBY
				continue
			}
		}
		// Out-of-bounds Y is StateAir (empty).
		aboveEmpty = true
		y--
	}
	return math.MaxInt32
}

func (r *decorationRegion) placementContext(biomeAllows func(worldgen.FeaturePosition) bool) worldgen.PlacementContext {
	if !r.basePlacementReady {
		set, err := worldgen.LoadFeatureSet()
		if err != nil {
			panic("world: loading feature datapack: " + err.Error())
		}
		fastIdx := getFeatureSetFastIndex(set)
		r.basePlacementCtx = worldgen.PlacementContext{
			MinY:          r.genMinY(),
			Height:        r.genHeight(),
			HeightAt:      r.heightAt,
			FindOnGroundY: r.findOnGroundYPosition,
			BlockPredicate: func(predicate json.RawMessage, position worldgen.FeaturePosition) (bool, error) {
				if n := len(predicate); n > 0 && fastIdx != nil {
					ptr := &predicate[0]
					if r.predCache[0].ptr == ptr && r.predCache[0].n == n {
						return r.evalFastBlockPredicate(set, r.predCache[0].pred, position)
					}
					if r.predCache[1].ptr == ptr && r.predCache[1].n == n {
						return r.evalFastBlockPredicate(set, r.predCache[1].pred, position)
					}
					if r.predCache[2].ptr == ptr && r.predCache[2].n == n {
						return r.evalFastBlockPredicate(set, r.predCache[2].pred, position)
					}
					if r.predCache[3].ptr == ptr && r.predCache[3].n == n {
						return r.evalFastBlockPredicate(set, r.predCache[3].pred, position)
					}
					fp := fastIdx.getFastPredicate(predicate)
					slot := r.predCachePos & 3
					r.predCache[slot] = rawPredSlot{ptr: ptr, n: n, pred: fp}
					r.predCachePos = slot + 1
					return r.evalFastBlockPredicate(set, fp, position)
				}
				return r.testBlockPredicate(set, predicate, position)
			},
		}
		r.basePlacementReady = true
	}
	ctx := r.basePlacementCtx
	ctx.BiomeAllows = biomeAllows
	return ctx
}

func abs32(value int32) int32 {
	if value < 0 {
		return -value
	}
	return value
}

func (r *decorationRegion) markForPostProcessing(x, y, z int) {
	if r == nil {
		return
	}
	if !r.boundsReady {
		r.initBounds()
	}
	if y < r.cachedMinY || y >= r.cachedMaxY || r.chunkAt(int32(x>>4), int32(z>>4)) == nil {
		return
	}
	if packed, ok := packPostProcessPos(x, y, z); ok {
		s := r.ppScratch
		if s == nil {
			s = postProcessScratchPool.Get().(*postProcessScratch)
			r.ppScratch = s
			if len(r.postProcessPositions) == 0 {
				r.postProcessPositions = s.positions[:0]
			}
		}
		if !s.add(packed) {
			return
		}
		r.postProcessPositions = append(r.postProcessPositions, [3]int{x, y, z})
		return
	}
	if r.postProcessSeen == nil {
		r.postProcessSeen = make(map[[3]int]struct{})
	}
	pos := [3]int{x, y, z}
	if _, exists := r.postProcessSeen[pos]; exists {
		return
	}
	r.postProcessSeen[pos] = struct{}{}
	r.postProcessPositions = append(r.postProcessPositions, pos)
}

// markAboveForPostProcessing ports Feature.markAboveForPostProcessing: walks up
// to two blocks above (x, y, z), stopping as soon as an air block is reached,
// and marks each occupied cell for post-processing.
func (r *decorationRegion) markAboveForPostProcessing(x, y, z int) {
	if !r.boundsReady {
		r.initBounds()
	}
	minY := r.cachedMinY
	maxY := r.cachedMaxY
	for dy := 1; dy <= 2; dy++ {
		ay := y + dy
		if ay < minY || ay >= maxY {
			return
		}
		if isAirState(r.getBlock(x, ay, z)) {
			return
		}
		r.markForPostProcessing(x, ay, z)
	}
}

func (r *decorationRegion) fenceConnectsTo(fenceName string, nx, ny, nz int, dirToNeighbor string) bool {
	nb := r.getBlock(nx, ny, nz)
	if isAirState(nb) {
		return false
	}
	if IsFenceBlock(nb) {
		return sameFenceMaterialGroup(fenceName, BlockName(nb))
	}
	if IsFenceGateBlock(nb) {
		gateFacing := BlockProperties(nb)["facing"]
		return horizontalAxis(gateFacing) != "" && horizontalAxis(gateFacing) != horizontalAxis(dirToNeighbor)
	}
	if isConnectionExceptionBlock(nb) {
		return false
	}
	return isFaceSturdy(nb)
}

func (r *decorationRegion) resolvedFenceState(x, y, z int, state uint16) uint16 {
	info, ok := stateByID(state)
	if !ok || !IsFenceBlock(state) {
		return state
	}
	wl := info.Properties["waterlogged"]
	if wl == "" {
		wl = "false"
	}
	props := map[string]string{
		"north":       boolToProp(r.fenceConnectsTo(info.Name, x, y, z-1, "north")),
		"east":        boolToProp(r.fenceConnectsTo(info.Name, x+1, y, z, "east")),
		"south":       boolToProp(r.fenceConnectsTo(info.Name, x, y, z+1, "south")),
		"west":        boolToProp(r.fenceConnectsTo(info.Name, x-1, y, z, "west")),
		"waterlogged": wl,
	}
	if resolved, ok := nameToStateID(info.Name, props); ok {
		return resolved
	}
	return state
}

// runPostProcessing replays StructurePiece SHAPE_CHECK_BLOCKS and Feature
// markAboveForPostProcessing shape updates (LevelChunk.postProcessGeneration ->
// Block.updateFromNeighbourShapes) against final neighborhood blocks.
func (r *decorationRegion) runPostProcessing(set *worldgen.FeatureSet) {
	if r == nil || len(r.postProcessPositions) == 0 {
		if r != nil && r.ppScratch != nil {
			r.ppScratch.resetAndRelease()
			r.ppScratch = nil
		}
		return
	}
	initDecorStaticTables()
	minY := r.minY()
	maxY := minY + r.worldHeight()
	for _, pos := range r.postProcessPositions {
		x, y, z := pos[0], pos[1], pos[2]
		cur := r.getBlock(x, y, z)
		if int(cur) >= totalBlockStates {
			continue
		}
		kind := decorPostProcessKind[cur]
		if kind == ppKindNone {
			continue
		}
		switch kind {
		case ppKindFence:
			if next := r.resolvedFenceState(x, y, z, cur); next != cur {
				r.setBlockGlobal(x, y, z, next)
			}
		case ppKindWallTorch:
			if info, ok := stateByID(cur); ok {
				if sup, ok := wallSupportPos(x, y, z, info.Name, info.Properties); ok {
					if !isFaceSturdy(r.getBlock(sup.X, sup.Y, sup.Z)) {
						r.setBlockGlobal(x, y, z, StateAir)
					}
				}
			}
		case ppKindSnow:
			if set == nil {
				set, _ = worldgen.LoadFeatureSet()
			}
			if set != nil && !snowLayerCanSurviveOn(r.getBlock(x, y-1, z), set) {
				r.setBlockGlobal(x, y, z, StateAir)
			}
		case ppKindBubbleHolder:
			if y > minY {
				want := desiredBubbleColumnStateForBelow(r.getBlock(x, y-1, z))
				if cur != want {
					for ay := y; ay < maxY; ay++ {
						if !canHoldBubbleColumn(r.getBlock(x, ay, z)) {
							break
						}
						r.setBlockGlobal(x, ay, z, want)
					}
				}
			}
		}
	}
	if r.ppScratch != nil {
		r.ppScratch.positions = r.postProcessPositions[:0]
		r.ppScratch.resetAndRelease()
		r.ppScratch = nil
		r.postProcessPositions = nil
		r.postProcessSeen = nil
	}
}
