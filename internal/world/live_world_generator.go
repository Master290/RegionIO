package world

import (
	"container/list"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"

	"regionio/internal/worldgen"
)

// Default memory bounds for liveWorldGenerator caches and frontier state.
// Every structure/flag cache is strictly bounded so linear exploration across
// thousands of chunks cannot grow heap usage monotonically.
const (
	defaultLiveMaxStructStarts    = 4096 // ~9 full ±10 structure-start windows
	defaultLiveMaxOceanRuins      = 2048
	defaultLiveMaxProtoChunks     = 512  // cold unfinalized frontier proto cap
	defaultLiveMaxStageFlags      = 2048 // cap for structDone / decorated / portalsPlaced
	defaultLiveMaxFinalizedRegion = 4096 // 4096 regions × 1024 chunks = 4.19M chunks (~512 KiB)

	// liveHaloRadius covers the full read/write footprint of finalizing a target
	// chunk (cx, cz):
	//   - ensureDecorated runs on [cx-1..cx+1]
	//   - ensureChunkStructures runs on [cx-2..cx+2], writing [cx-3..cx+3]
	//   - portalsPlaced checks [cx-4..cx+4]
	//   - ensureOceanRuinPrepared runs on [cx-3..cx+3], building 3x3 [cx-4..cx+4]
	// Locking [minX-4..maxX+4] x [minZ-4..maxZ+4] ensures disjoint halos execute
	// completely in parallel while overlapping halos serialize deterministically.
	liveHaloRadius = 4
)

// NewVanillaLiveGenerators returns a vanilla-faithful single-pass Overworld
// generator pair for live servers.
//
// Unlike NewVanillaRegionGenerators (which replays an independent 5x5 region
// per target chunk for capture-fitted parity benchmarks and therefore can
// disagree across adjacent chunk boundaries when a radius-2 feature alters a
// border tree), NewVanillaLiveGenerators mirrors Minecraft Java 26.1.2's
// persistent chunk-status pipeline:
//   - Base terrain (CARVERS) and frozen WORLDGEN heightmaps are built once per
//     chunk (in parallel across missing chunks).
//   - Structure starts are computed lock-free in a concurrent singleflight LRU.
//   - Each chunk's structure pieces and FEATURES pass execute AT MOST ONCE into
//     persistent shared proto-chunks covering its 3x3 write halo, guarded by a
//     canonical (x,z) halo lock so distant areas decorate in parallel.
//   - A chunk is promoted to FULL once all 9 source chunks in its 3x3
//     neighborhood have completed FEATURES, post-processed, and returned as an
//     isolated snapshot so live mutations never race with neighbor generation.
//
// Because every source chunk places its trees, ores, lakes, and structures
// exactly once into the shared proto-chunks of itself and its 8 neighbors,
// cross-chunk trees and canopies cannot be sheared or orphaned at chunk borders.
func NewVanillaLiveGenerators(seed int64) (Generator, BatchGenerator) {
	gen, filtered := NewVanillaLiveGeneratorsWithOptions(seed, GeneratorOptions{})
	batchGen := BatchGenerator(func(targetX, targetZ int32) (map[[2]int32]*Chunk, error) {
		return filtered(targetX, targetZ, nil)
	})
	return gen, batchGen
}

// NewVanillaLiveGeneratorsWithOptions returns the vanilla-faithful single-pass
// Overworld single-chunk and filtered batch generators configured with
// per-instance options (no global registry or shared worker configuration).
func NewVanillaLiveGeneratorsWithOptions(seed int64, opts GeneratorOptions) (Generator, FilteredBatchGenerator) {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	g := newLiveWorldGenerator(seed, od, fluidPicker, veins, carver, newGenWorkerPool(opts.Workers))
	gen := Generator(func(cx, cz int32) *Chunk {
		ch, err := g.generateOne(cx, cz)
		if err != nil {
			panic("world: live generation: " + err.Error())
		}
		return ch
	})
	runFiltered := FilteredBatchGenerator(func(targetX, targetZ int32, include func(cx, cz int32) bool) (map[[2]int32]*Chunk, error) {
		return g.generateBatch(targetX, targetZ, include)
	})
	return gen, runFiltered
}

// NewVanillaLiveGenerator returns the single-chunk vanilla-faithful live
// Overworld generator.
func NewVanillaLiveGenerator(seed int64) Generator {
	gen, _ := NewVanillaLiveGenerators(seed)
	return gen
}

// ============================================================================
// Canonical (x, z) Halo Lock (deadlock-free coarse 4x4 cell locking)
// ============================================================================

type liveHaloCell struct {
	mu   sync.Mutex
	refs int // guarded by liveHaloLock.mu
}

type liveHaloLock struct {
	mu    sync.Mutex
	cells map[[2]int32]*liveHaloCell
}

func newLiveHaloLock() *liveHaloLock {
	return &liveHaloLock{
		cells: make(map[[2]int32]*liveHaloCell),
	}
}

// lockBox acquires exclusive locks over all 4x4 chunk cells intersecting
// [minX..maxX] x [minZ..maxZ] in strict lexicographical (cellX, cellZ) order.
// Calling the returned unlock function releases all locks and cleans up unused
// cell entries so the lock table never leaks memory.
func (h *liveHaloLock) lockBox(minX, maxX, minZ, maxZ int32) func() {
	cMinX, cMaxX := minX>>2, maxX>>2
	cMinZ, cMaxZ := minZ>>2, maxZ>>2
	nCells := int((cMaxX - cMinX + 1) * (cMaxZ - cMinZ + 1))
	keys := make([][2]int32, 0, nCells)
	cells := make([]*liveHaloCell, 0, nCells)

	h.mu.Lock()
	for cx := cMinX; cx <= cMaxX; cx++ {
		for cz := cMinZ; cz <= cMaxZ; cz++ {
			k := [2]int32{cx, cz}
			c := h.cells[k]
			if c == nil {
				c = &liveHaloCell{}
				h.cells[k] = c
			}
			c.refs++
			keys = append(keys, k)
			cells = append(cells, c)
		}
	}
	h.mu.Unlock()

	for _, c := range cells {
		c.mu.Lock()
	}

	return func() {
		for i := len(cells) - 1; i >= 0; i-- {
			cells[i].mu.Unlock()
		}
		h.mu.Lock()
		for i, c := range cells {
			c.refs--
			if c.refs == 0 {
				delete(h.cells, keys[i])
			}
		}
		h.mu.Unlock()
	}
}

// ============================================================================
// Concurrent Singleflight + Bounded LRU Cache for Structure Starts
// ============================================================================

type structStartsLoad struct {
	done chan struct{}
	st   *liveChunkStructureStarts
	err  error
}

type structStartsLRUEntry struct {
	key [2]int32
	st  *liveChunkStructureStarts
}

type liveStructStartsCache struct {
	mu      sync.Mutex
	max     int
	entries map[[2]int32]*list.Element
	order   *list.List // MRU front -> LRU back
	loads   map[[2]int32]*structStartsLoad
}

func newLiveStructStartsCache(max int) *liveStructStartsCache {
	if max <= 0 {
		max = defaultLiveMaxStructStarts
	}
	return &liveStructStartsCache{
		max:     max,
		entries: make(map[[2]int32]*list.Element, min(max, 1024)),
		order:   list.New(),
		loads:   make(map[[2]int32]*structStartsLoad),
	}
}

func (c *liveStructStartsCache) len() int {
	c.mu.Lock()
	n := len(c.entries)
	c.mu.Unlock()
	return n
}

func (c *liveStructStartsCache) putLocked(key [2]int32, st *liveChunkStructureStarts) {
	if el, ok := c.entries[key]; ok {
		el.Value.(*structStartsLRUEntry).st = st
		c.order.MoveToFront(el)
		return
	}
	for len(c.entries) >= c.max {
		back := c.order.Back()
		if back == nil {
			break
		}
		c.order.Remove(back)
		delete(c.entries, back.Value.(*structStartsLRUEntry).key)
	}
	el := c.order.PushFront(&structStartsLRUEntry{key: key, st: st})
	c.entries[key] = el
}

func (c *liveStructStartsCache) get(key [2]int32, build func(sx, sz int32) (*liveChunkStructureStarts, error)) (*liveChunkStructureStarts, error) {
	c.mu.Lock()
	if el, ok := c.entries[key]; ok {
		c.order.MoveToFront(el)
		st := el.Value.(*structStartsLRUEntry).st
		c.mu.Unlock()
		return st, nil
	}
	if load := c.loads[key]; load != nil {
		c.mu.Unlock()
		<-load.done
		return load.st, load.err
	}
	load := &structStartsLoad{done: make(chan struct{})}
	c.loads[key] = load
	c.mu.Unlock()

	st, err := build(key[0], key[1])

	c.mu.Lock()
	if err == nil {
		c.putLocked(key, st)
	}
	load.st = st
	load.err = err
	delete(c.loads, key)
	close(load.done)
	c.mu.Unlock()
	return st, err
}

func (c *liveStructStartsCache) tryClaim(key [2]int32) (*liveChunkStructureStarts, *structStartsLoad, bool) {
	c.mu.Lock()
	if el, ok := c.entries[key]; ok {
		c.order.MoveToFront(el)
		st := el.Value.(*structStartsLRUEntry).st
		c.mu.Unlock()
		return st, nil, false
	}
	if load := c.loads[key]; load != nil {
		c.mu.Unlock()
		return nil, load, false
	}
	load := &structStartsLoad{done: make(chan struct{})}
	c.loads[key] = load
	c.mu.Unlock()
	return nil, load, true
}

func (c *liveStructStartsCache) finishClaim(key [2]int32, load *structStartsLoad, st *liveChunkStructureStarts, err error) {
	c.mu.Lock()
	if err == nil {
		c.putLocked(key, st)
	}
	load.st = st
	load.err = err
	delete(c.loads, key)
	close(load.done)
	c.mu.Unlock()
}

func (c *liveStructStartsCache) prewarmParallel(keys [][2]int32, pool *genWorkerPool, build func(sx, sz int32) (*liveChunkStructureStarts, error)) {
	if len(keys) == 0 {
		return
	}
	var missing [][2]int32
	c.mu.Lock()
	for _, k := range keys {
		if el, ok := c.entries[k]; ok {
			c.order.MoveToFront(el)
			continue
		}
		missing = append(missing, k)
	}
	c.mu.Unlock()
	if len(missing) == 0 {
		return
	}

	var nextIdx atomic.Int32
	workLoop := func() {
		for {
			i := int(nextIdx.Add(1) - 1)
			if i >= len(missing) {
				return
			}
			k := missing[i]
			_, load, claimed := c.tryClaim(k)
			if claimed {
				st, err := build(k[0], k[1])
				c.finishClaim(k, load, st, err)
			}
		}
	}

	maxHelpers := pool.limit() - 1
	if maxHelpers > len(missing)-1 {
		maxHelpers = len(missing) - 1
	}
	var wg sync.WaitGroup
	for w := 0; w < maxHelpers; w++ {
		if !pool.tryAcquire() {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer pool.release()
			workLoop()
		}()
	}
	workLoop()
	wg.Wait()
}

// ============================================================================
// Compact Region Bitset for Finalized Chunks (128 bytes per 32x32 region)
// ============================================================================

type regionBitsetEntry struct {
	key  [2]int32
	bits [16]uint64 // 1024 bits for (lx, lz) in 0..31
}

type finalizedRegionBitset struct {
	maxRegions int
	entries    map[[2]int32]*list.Element
	order      *list.List // MRU front -> LRU back
}

func newFinalizedRegionBitset(maxRegions int) *finalizedRegionBitset {
	if maxRegions <= 0 {
		maxRegions = defaultLiveMaxFinalizedRegion
	}
	return &finalizedRegionBitset{
		maxRegions: maxRegions,
		entries:    make(map[[2]int32]*list.Element, 16),
		order:      list.New(),
	}
}

func (b *finalizedRegionBitset) has(cx, cz int32) bool {
	rk := [2]int32{cx >> 5, cz >> 5}
	el, ok := b.entries[rk]
	if !ok {
		return false
	}
	lx := int(cx & 31)
	lz := int(cz & 31)
	bit := (lz << 5) | lx
	return (el.Value.(*regionBitsetEntry).bits[bit>>6] & (uint64(1) << (bit & 63))) != 0
}

func (b *finalizedRegionBitset) set(cx, cz int32) {
	rk := [2]int32{cx >> 5, cz >> 5}
	el, ok := b.entries[rk]
	if !ok {
		for len(b.entries) >= b.maxRegions {
			back := b.order.Back()
			if back == nil {
				break
			}
			b.order.Remove(back)
			delete(b.entries, back.Value.(*regionBitsetEntry).key)
		}
		el = b.order.PushFront(&regionBitsetEntry{key: rk})
		b.entries[rk] = el
	} else {
		b.order.MoveToFront(el)
	}
	lx := int(cx & 31)
	lz := int(cz & 31)
	bit := (lz << 5) | lx
	el.Value.(*regionBitsetEntry).bits[bit>>6] |= uint64(1) << (bit & 63)
}

func (b *finalizedRegionBitset) regionCount() int {
	return len(b.entries)
}

// ============================================================================
// Bounded LRU Helpers for Frontier Proto / Stage Flags / Ocean Ruins
// ============================================================================

type liveProtoChunk struct {
	key          [2]int32
	chunk        *Chunk
	topY         *worldgenTopY
	postProcess  [][3]int
	postProcSeen map[[3]int]struct{}
	elem         *list.Element // guarded by liveWorldGenerator.stateMu
}

func (p *liveProtoChunk) recordPostProcess(pos [3]int) {
	if p.postProcSeen == nil {
		p.postProcSeen = make(map[[3]int]struct{}, 16)
	}
	if _, exists := p.postProcSeen[pos]; exists {
		return
	}
	p.postProcSeen[pos] = struct{}{}
	p.postProcess = append(p.postProcess, pos)
}

type flagLRU struct {
	max     int
	entries map[[2]int32]*list.Element
	order   *list.List // elements are [2]int32
}

func newFlagLRU(max int) *flagLRU {
	if max <= 0 {
		max = defaultLiveMaxStageFlags
	}
	return &flagLRU{
		max:     max,
		entries: make(map[[2]int32]*list.Element, min(max, 256)),
		order:   list.New(),
	}
}

func (f *flagLRU) has(k [2]int32) bool {
	el, ok := f.entries[k]
	if ok {
		f.order.MoveToFront(el)
	}
	return ok
}

func (f *flagLRU) set(k [2]int32, isPinned func(cx, cz int32) bool) {
	if el, ok := f.entries[k]; ok {
		f.order.MoveToFront(el)
		return
	}
	el := f.order.PushFront(k)
	f.entries[k] = el
	f.evictOverflow(isPinned)
}

func (f *flagLRU) delete(k [2]int32) {
	if el, ok := f.entries[k]; ok {
		f.order.Remove(el)
		delete(f.entries, k)
	}
}

func (f *flagLRU) evictOverflow(isPinned func(cx, cz int32) bool) {
	for el := f.order.Back(); el != nil && len(f.entries) > f.max; {
		prev := el.Prev()
		k := el.Value.([2]int32)
		if isPinned == nil || !isPinned(k[0], k[1]) {
			f.order.Remove(el)
			delete(f.entries, k)
		}
		el = prev
	}
}

func (f *flagLRU) len() int {
	return len(f.entries)
}

type oceanRuinLRUEntry struct {
	key   [2]int32
	batch *pendingOceanRuinBatch
}

type oceanRuinLRU struct {
	max     int
	entries map[[2]int32]*list.Element
	order   *list.List
}

func newOceanRuinLRU(max int) *oceanRuinLRU {
	if max <= 0 {
		max = defaultLiveMaxOceanRuins
	}
	return &oceanRuinLRU{
		max:     max,
		entries: make(map[[2]int32]*list.Element, min(max, 256)),
		order:   list.New(),
	}
}

func (o *oceanRuinLRU) get(k [2]int32) (*pendingOceanRuinBatch, bool) {
	el, ok := o.entries[k]
	if !ok {
		return nil, false
	}
	o.order.MoveToFront(el)
	return el.Value.(*oceanRuinLRUEntry).batch, true
}

func (o *oceanRuinLRU) set(k [2]int32, batch *pendingOceanRuinBatch, isPinned func(cx, cz int32) bool) {
	if el, ok := o.entries[k]; ok {
		el.Value.(*oceanRuinLRUEntry).batch = batch
		o.order.MoveToFront(el)
		return
	}
	el := o.order.PushFront(&oceanRuinLRUEntry{key: k, batch: batch})
	o.entries[k] = el
	o.evictOverflow(isPinned)
}

func (o *oceanRuinLRU) evictOverflow(isPinned func(cx, cz int32) bool) {
	for back := o.order.Back(); back != nil && len(o.entries) > o.max; {
		prev := back.Prev()
		ek := back.Value.(*oceanRuinLRUEntry).key
		if isPinned == nil || !isPinned(ek[0], ek[1]) {
			o.order.Remove(back)
			delete(o.entries, ek)
		}
		back = prev
	}
}

func (o *oceanRuinLRU) len() int {
	return len(o.entries)
}

// ============================================================================
// liveWorldGenerator
// ============================================================================

type liveChunkStructureStarts struct {
	ancientCity   *JigsawStart
	mineshaft     *MineshaftStart
	trailRuins    *JigsawStart
	trialChambers *JigsawStart
	desertPyramid *DesertPyramidStart
	igloo         *IglooStart
	jungleTemple  *JungleTempleStart
	swampHut      *SwampHutStart
	mansion       *WoodlandMansionStart
	monument      *OceanMonumentStart
	outpost       *JigsawStart
	shipwreck     *ShipwreckStart
	village       *JigsawStart
	stronghold    *StrongholdStart
}

type activeHaloBox struct {
	id         uint64
	minX, maxX int32
	minZ, maxZ int32
}

type liveWorldGenerator struct {
	seed         int64
	od           *worldgen.OverworldDensity
	fluidPicker  worldgen.FluidPicker
	veins        *worldgen.OreVeinifier
	carver       *worldgen.Carver
	terrain      *vanillaTerrainCache
	structStarts *liveStructStartsCache

	halo *liveHaloLock

	// stateMu protects only fast map/LRU metadata operations and activeBoxes;
	// heavy structure/feature placement runs without holding stateMu under the
	// canonical halo lock.
	stateMu       sync.Mutex
	nextBoxID     uint64
	activeBoxes   []activeHaloBox
	maxProto      int
	proto         map[[2]int32]*liveProtoChunk
	protoOrder    *list.List // MRU front -> LRU back
	structDone    *flagLRU
	decorated     *flagLRU
	portalsPlaced *flagLRU
	oceanRuins    *oceanRuinLRU
	finalized     *finalizedRegionBitset
}

func newLiveWorldGenerator(
	seed int64,
	od *worldgen.OverworldDensity,
	fluidPicker worldgen.FluidPicker,
	veins *worldgen.OreVeinifier,
	carver *worldgen.Carver,
	pool *genWorkerPool,
) *liveWorldGenerator {
	return &liveWorldGenerator{
		seed:          seed,
		od:            od,
		fluidPicker:   fluidPicker,
		veins:         veins,
		carver:        carver,
		terrain:       newVanillaTerrainCacheWithPool(1024, pool),
		structStarts:  newLiveStructStartsCache(defaultLiveMaxStructStarts),
		halo:          newLiveHaloLock(),
		maxProto:      defaultLiveMaxProtoChunks,
		proto:         make(map[[2]int32]*liveProtoChunk, 256),
		protoOrder:    list.New(),
		structDone:    newFlagLRU(defaultLiveMaxStageFlags),
		decorated:     newFlagLRU(defaultLiveMaxStageFlags),
		portalsPlaced: newFlagLRU(defaultLiveMaxStageFlags),
		oceanRuins:    newOceanRuinLRU(defaultLiveMaxOceanRuins),
		finalized:     newFinalizedRegionBitset(defaultLiveMaxFinalizedRegion),
	}
}

func (g *liveWorldGenerator) registerActiveBox(minX, maxX, minZ, maxZ int32) func() {
	g.stateMu.Lock()
	g.nextBoxID++
	id := g.nextBoxID
	g.activeBoxes = append(g.activeBoxes, activeHaloBox{
		id:   id,
		minX: minX, maxX: maxX,
		minZ: minZ, maxZ: maxZ,
	})
	g.stateMu.Unlock()

	return func() {
		g.stateMu.Lock()
		for i := range g.activeBoxes {
			if g.activeBoxes[i].id == id {
				last := len(g.activeBoxes) - 1
				g.activeBoxes[i] = g.activeBoxes[last]
				g.activeBoxes = g.activeBoxes[:last]
				break
			}
		}
		g.evictColdFrontierLocked()
		g.structDone.evictOverflow(g.isPinnedLocked)
		g.decorated.evictOverflow(g.isPinnedLocked)
		g.portalsPlaced.evictOverflow(g.isPinnedLocked)
		g.oceanRuins.evictOverflow(g.isPinnedLocked)
		g.stateMu.Unlock()
	}
}

// isPinnedLocked reports whether chunk (cx, cz) lies inside any active halo
// lock box and therefore must not be evicted by cold-frontier LRU sweeps.
// Caller holds g.stateMu.
func (g *liveWorldGenerator) isPinnedLocked(cx, cz int32) bool {
	for i := range g.activeBoxes {
		b := &g.activeBoxes[i]
		if cx >= b.minX && cx <= b.maxX && cz >= b.minZ && cz <= b.maxZ {
			return true
		}
	}
	return false
}

func (g *liveWorldGenerator) computeStructureStarts(sets *worldgen.StructureSets, sx, sz int32) (*liveChunkStructureStarts, error) {
	var st liveChunkStructureStarts
	var any bool
	var err error
	if st.ancientCity, err = JigsawSetGenerationPoint(g.od, sets, "minecraft:ancient_cities", g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.ancientCity != nil {
		any = true
	}
	if st.mineshaft, err = MineshaftGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.mineshaft != nil {
		any = true
	}
	if st.trailRuins, err = JigsawSetGenerationPoint(g.od, sets, "minecraft:trail_ruins", g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.trailRuins != nil {
		any = true
	}
	if st.trialChambers, err = JigsawSetGenerationPoint(g.od, sets, "minecraft:trial_chambers", g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.trialChambers != nil {
		any = true
	}
	if st.desertPyramid, err = DesertPyramidGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.desertPyramid != nil {
		any = true
	}
	if st.igloo, err = IglooGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.igloo != nil {
		any = true
	}
	if st.jungleTemple, err = JungleTempleGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.jungleTemple != nil {
		any = true
	}
	if st.swampHut, err = SwampHutGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.swampHut != nil {
		any = true
	}
	if st.mansion, err = WoodlandMansionGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.mansion != nil {
		any = true
	}
	if st.monument, err = OceanMonumentGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.monument != nil {
		any = true
	}
	if st.outpost, err = JigsawSetGenerationPoint(g.od, sets, "minecraft:pillager_outposts", g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.outpost != nil {
		any = true
	}
	if st.shipwreck, err = ShipwreckGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.shipwreck != nil {
		any = true
	}
	if st.village, err = VillageGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.village != nil {
		any = true
	}
	if st.stronghold, err = StrongholdGenerationPoint(g.od, sets, g.seed, sx, sz); err != nil {
		return nil, err
	}
	if st.stronghold != nil {
		any = true
	}
	if !any {
		return nil, nil
	}
	return &st, nil
}

func (g *liveWorldGenerator) getStructureStarts(sets *worldgen.StructureSets, sx, sz int32) (*liveChunkStructureStarts, error) {
	return g.structStarts.get([2]int32{sx, sz}, func(x, z int32) (*liveChunkStructureStarts, error) {
		return g.computeStructureStarts(sets, x, z)
	})
}

func (g *liveWorldGenerator) prewarmStructureStarts(minX, maxX, minZ, maxZ int32) {
	sets, err := worldgen.LoadStructureSets()
	if err != nil {
		return
	}
	spanX := int(maxX - minX + 1)
	spanZ := int(maxZ - minZ + 1)
	keys := make([][2]int32, 0, spanX*spanZ)
	for sx := minX; sx <= maxX; sx++ {
		for sz := minZ; sz <= maxZ; sz++ {
			keys = append(keys, [2]int32{sx, sz})
		}
	}
	g.structStarts.prewarmParallel(keys, g.terrain.pool, func(x, z int32) (*liveChunkStructureStarts, error) {
		return g.computeStructureStarts(sets, x, z)
	})
}

func (g *liveWorldGenerator) warmTerrainKeys(keys [][2]int32) {
	if len(keys) == 0 {
		return
	}
	g.terrain.getEntriesParallel(keys, func(cx, cz int32) *Chunk {
		return generateVanillaWithoutDecoration(g.od, g.fluidPicker, g.veins, g.carver, g.seed, cx, cz)
	})
}

func (g *liveWorldGenerator) generateOne(targetX, targetZ int32) (*Chunk, error) {
	// Pre-build the 5x5 base terrain halo and structure starts in parallel
	// outside the halo lock so heavy density/noise/carver/jigsaw stages scale
	// across CPU cores.
	keys := make([][2]int32, 0, 25)
	for cx := targetX - 2; cx <= targetX+2; cx++ {
		for cz := targetZ - 2; cz <= targetZ+2; cz++ {
			keys = append(keys, [2]int32{cx, cz})
		}
	}
	g.warmTerrainKeys(keys)
	g.prewarmStructureStarts(targetX-12, targetX+12, targetZ-12, targetZ+12)

	minX, maxX := targetX-liveHaloRadius, targetX+liveHaloRadius
	minZ, maxZ := targetZ-liveHaloRadius, targetZ+liveHaloRadius
	unlockHalo := g.halo.lockBox(minX, maxX, minZ, maxZ)
	defer unlockHalo()
	unpinBox := g.registerActiveBox(minX, maxX, minZ, maxZ)
	defer unpinBox()

	return g.finalizeTarget(targetX, targetZ)
}

func (g *liveWorldGenerator) generateBatch(targetX, targetZ int32, include func(cx, cz int32) bool) (map[[2]int32]*Chunk, error) {
	targets := make([][2]int32, 0, 9)
	seenBase := make(map[[2]int32]bool, 49)
	baseKeys := make([][2]int32, 0, 49)
	minTX, maxTX := targetX, targetX
	minTZ, maxTZ := targetZ, targetZ
	for cx := targetX - 1; cx <= targetX+1; cx++ {
		for cz := targetZ - 1; cz <= targetZ+1; cz++ {
			if (cx != targetX || cz != targetZ) && include != nil && !include(cx, cz) {
				continue
			}
			targets = append(targets, [2]int32{cx, cz})
			if cx < minTX {
				minTX = cx
			}
			if cx > maxTX {
				maxTX = cx
			}
			if cz < minTZ {
				minTZ = cz
			}
			if cz > maxTZ {
				maxTZ = cz
			}
			for bx := cx - 2; bx <= cx+2; bx++ {
				for bz := cz - 2; bz <= cz+2; bz++ {
					k := [2]int32{bx, bz}
					if !seenBase[k] {
						seenBase[k] = true
						baseKeys = append(baseKeys, k)
					}
				}
			}
		}
	}
	g.warmTerrainKeys(baseKeys)
	g.prewarmStructureStarts(minTX-12, maxTX+12, minTZ-12, maxTZ+12)

	minX, maxX := minTX-liveHaloRadius, maxTX+liveHaloRadius
	minZ, maxZ := minTZ-liveHaloRadius, maxTZ+liveHaloRadius
	unlockHalo := g.halo.lockBox(minX, maxX, minZ, maxZ)
	defer unlockHalo()
	unpinBox := g.registerActiveBox(minX, maxX, minZ, maxZ)
	defer unpinBox()

	batch := make(map[[2]int32]*Chunk, len(targets))
	for _, t := range targets {
		ch, err := g.finalizeTarget(t[0], t[1])
		if err != nil {
			return nil, err
		}
		batch[t] = ch
	}
	return batch, nil
}

func (g *liveWorldGenerator) ensureProto(cx, cz int32) *liveProtoChunk {
	key := [2]int32{cx, cz}
	g.stateMu.Lock()
	if p := g.proto[key]; p != nil {
		g.protoOrder.MoveToFront(p.elem)
		g.stateMu.Unlock()
		return p
	}
	g.stateMu.Unlock()

	entry := g.terrain.getEntry(key, func() *Chunk {
		return generateVanillaWithoutDecoration(g.od, g.fluidPicker, g.veins, g.carver, g.seed, cx, cz)
	})
	clone, _ := entry.chunk.snapshot()
	p := &liveProtoChunk{
		key:   key,
		chunk: clone,
		topY:  entry.topY,
	}

	g.stateMu.Lock()
	if existing := g.proto[key]; existing != nil {
		g.protoOrder.MoveToFront(existing.elem)
		g.stateMu.Unlock()
		return existing
	}
	p.elem = g.protoOrder.PushFront(p)
	g.proto[key] = p
	g.evictColdFrontierLocked()
	g.stateMu.Unlock()
	return p
}

func (g *liveWorldGenerator) buildRegion(centerX, centerZ, radius int32) (*decorationRegion, error) {
	span := int(2*radius + 1)
	chunks := make([]*Chunk, 0, span*span)
	topYs := make(map[[2]int32]*worldgenTopY, span*span)
	for cx := centerX - radius; cx <= centerX+radius; cx++ {
		for cz := centerZ - radius; cz <= centerZ+radius; cz++ {
			p := g.ensureProto(cx, cz)
			chunks = append(chunks, p.chunk)
			topYs[[2]int32{cx, cz}] = p.topY
		}
	}
	r, err := newDecorationRegionWithTopY(chunks, topYs)
	if err != nil {
		return nil, err
	}
	r.bindSeed(g.seed)
	return r, nil
}

func (g *liveWorldGenerator) harvestPostProcess(r *decorationRegion) {
	if r == nil || len(r.postProcessPositions) == 0 {
		if r != nil && r.ppScratch != nil {
			r.ppScratch.resetAndRelease()
			r.ppScratch = nil
		}
		return
	}
	g.stateMu.Lock()
	for _, pos := range r.postProcessPositions {
		key := [2]int32{int32(pos[0] >> 4), int32(pos[2] >> 4)}
		if p := g.proto[key]; p != nil {
			p.recordPostProcess(pos)
		}
	}
	g.stateMu.Unlock()
	if r.ppScratch != nil {
		r.ppScratch.positions = r.postProcessPositions[:0]
		r.ppScratch.resetAndRelease()
		r.ppScratch = nil
		r.postProcessPositions = nil
		r.postProcessSeen = nil
	}
}

// ensureChunkStructures places every structure piece clipped to (cx, cz)
// exactly once before any FEATURES pass reads or writes (cx, cz).
func (g *liveWorldGenerator) ensureChunkStructures(cx, cz int32) error {
	key := [2]int32{cx, cz}
	g.stateMu.Lock()
	done := g.structDone.has(key)
	g.stateMu.Unlock()
	if done {
		return nil
	}

	sets, err := worldgen.LoadStructureSets()
	if err != nil {
		return err
	}
	r, err := g.buildRegion(cx, cz, 1)
	if err != nil {
		return err
	}
	defer g.harvestPostProcess(r)

	// Step 3 (underground_structures): buried_treasure, mineshafts, trail_ruins,
	// trial_chambers. Ancient cities are placed right after ores inside
	// ensureDecorated (matching vanilla's deferred ancient city timing).
	if BuriedTreasureGenerationPoint(g.od, sets, g.seed, cx, cz) {
		PlaceBuriedTreasureInChunk(r, g.seed, cx, cz)
	}
	var (
		mineshafts     []*MineshaftStart
		trailRuins     []*JigsawStart
		trialChambers  []*JigsawStart
		desertPyramids []*DesertPyramidStart
		igloos         []*IglooStart
		jungleTemples  []*JungleTempleStart
		swampHuts      []*SwampHutStart
		mansions       []*WoodlandMansionStart
		monuments      []*OceanMonumentStart
		outposts       []*JigsawStart
		shipwrecks     []*ShipwreckStart
		villages       []*JigsawStart
		strongholds    []*StrongholdStart
	)
	for sx := cx - 10; sx <= cx+10; sx++ {
		dx := sx - cx
		if dx < 0 {
			dx = -dx
		}
		for sz := cz - 10; sz <= cz+10; sz++ {
			dz := sz - cz
			if dz < 0 {
				dz = -dz
			}
			dist := dx
			if dz > dist {
				dist = dz
			}
			st, err := g.getStructureStarts(sets, sx, sz)
			if err != nil {
				return err
			}
			if st == nil {
				continue
			}
			if dist <= 10 && st.trialChambers != nil {
				trialChambers = append(trialChambers, st.trialChambers)
			}
			if dist <= 8 {
				if st.mineshaft != nil {
					mineshafts = append(mineshafts, st.mineshaft)
				}
				if st.trailRuins != nil {
					trailRuins = append(trailRuins, st.trailRuins)
				}
				if st.stronghold != nil {
					strongholds = append(strongholds, st.stronghold)
				}
			}
			if dist <= 6 {
				if st.mansion != nil {
					mansions = append(mansions, st.mansion)
				}
				if st.monument != nil {
					monuments = append(monuments, st.monument)
				}
				if st.outpost != nil {
					outposts = append(outposts, st.outpost)
				}
				if st.village != nil {
					villages = append(villages, st.village)
				}
			}
			if dist <= 3 && st.shipwreck != nil {
				shipwrecks = append(shipwrecks, st.shipwreck)
			}
			if dist <= 2 {
				if st.desertPyramid != nil {
					desertPyramids = append(desertPyramids, st.desertPyramid)
				}
				if st.igloo != nil {
					igloos = append(igloos, st.igloo)
				}
				if st.jungleTemple != nil {
					jungleTemples = append(jungleTemples, st.jungleTemple)
				}
				if st.swampHut != nil {
					swampHuts = append(swampHuts, st.swampHut)
				}
			}
		}
	}

	if len(mineshafts) > 0 {
		placeMineshaftsForChunk(r, mineshafts, g.seed, cx, cz, false)
	}
	if len(trailRuins) > 0 {
		PlaceJigsawStartsForChunk(r, trailRuins, "minecraft:trail_ruins", 3, g.seed, cx, cz)
	}
	if len(trialChambers) > 0 {
		PlaceJigsawStartsForChunk(r, trialChambers, "minecraft:trial_chambers", 3, g.seed, cx, cz)
	}

	// Step 4 (surface_structures)
	if len(desertPyramids) > 0 {
		PlaceDesertPyramidsForChunk(r, desertPyramids, g.seed, cx, cz)
	}
	if len(igloos) > 0 {
		PlaceIgloosForChunk(r, igloos, g.seed, cx, cz)
	}
	if len(jungleTemples) > 0 {
		PlaceJungleTemplesForChunk(r, jungleTemples, g.seed, cx, cz)
	}
	if len(mansions) > 0 {
		PlaceWoodlandMansionsForChunk(r, mansions, g.seed, cx, cz)
	}
	if len(monuments) > 0 {
		PlaceOceanMonumentsForChunk(r, monuments, g.seed, cx, cz)
	}
	if len(outposts) > 0 {
		PlaceJigsawStartsForChunk(r, outposts, "minecraft:pillager_outpost", 4, g.seed, cx, cz)
	}

	// Ruined portals: PlaceRuinedPortalPiece places into the portal's center chunk
	// and its immediate neighbors, so guard by start key to guarantee once-only placement.
	for sx := cx - 2; sx <= cx+2; sx++ {
		for sz := cz - 2; sz <= cz+2; sz++ {
			sKey := [2]int32{sx, sz}
			g.stateMu.Lock()
			placed := g.portalsPlaced.has(sKey)
			g.stateMu.Unlock()
			if placed {
				continue
			}
			stub, err := RuinedPortalGenerationPoint(g.od, sets, g.seed, sx, sz)
			if err != nil {
				return err
			}
			if stub == nil {
				continue
			}
			// Only place when the portal's center chunk is (cx, cz) so the 3x3
			// region around (cx, cz) covers the entire portal template footprint.
			_, size, err := loadTemplateCached(stub.Template)
			if err != nil {
				return err
			}
			pivot := [3]int{size[0] / 2, 0, size[2] / 2}
			mirror := stub.Mirror
			if mirror == "" {
				mirror = "none"
			}
			minX, _, minZ, maxX, _, maxZ := boundingBoxOf(size, mirror, stub.Rotation, pivot, stub.X, stub.Y, stub.Z)
			centerX := minX + (maxX-minX+1)/2
			centerZ := minZ + (maxZ-minZ+1)/2
			if int32(centerX>>4) != cx || int32(centerZ>>4) != cz {
				continue
			}
			if err := PlaceRuinedPortalPiece(r, stub, g.seed, cx, cz); err != nil {
				return err
			}
			g.stateMu.Lock()
			g.portalsPlaced.set(sKey, g.isPinnedLocked)
			g.stateMu.Unlock()
		}
	}

	if len(shipwrecks) > 0 {
		for _, sName := range []string{"minecraft:shipwreck", "minecraft:shipwreck_beached"} {
			PlaceShipwrecksForChunk(r, shipwrecks, sName, g.seed, cx, cz)
		}
	}
	if len(swampHuts) > 0 {
		PlaceSwampHutsForChunk(r, swampHuts, g.seed, cx, cz)
	}
	if len(villages) > 0 {
		for _, vName := range []string{
			"minecraft:village_desert",
			"minecraft:village_plains",
			"minecraft:village_savanna",
			"minecraft:village_snowy",
			"minecraft:village_taiga",
		} {
			PlaceJigsawStartsForChunk(r, villages, vName, 4, g.seed, cx, cz)
		}
	}

	// Step 5 (strongholds)
	if len(strongholds) > 0 {
		PlaceStrongholdsForChunk(r, strongholds, g.seed, cx, cz)
	}

	g.stateMu.Lock()
	g.structDone.set(key, g.isPinnedLocked)
	g.stateMu.Unlock()
	return nil
}

func (g *liveWorldGenerator) ensureOceanRuinPrepared(sets *worldgen.StructureSets, rx, rz int32) (*pendingOceanRuinBatch, error) {
	key := [2]int32{rx, rz}
	g.stateMu.Lock()
	if batch, ok := g.oceanRuins.get(key); ok {
		g.stateMu.Unlock()
		return batch, nil
	}
	g.stateMu.Unlock()

	stub, random, err := OceanRuinGenerationPoint(g.od, sets, g.seed, rx, rz)
	if err != nil {
		return nil, err
	}
	if stub == nil {
		g.stateMu.Lock()
		g.oceanRuins.set(key, nil, g.isPinnedLocked)
		g.stateMu.Unlock()
		return nil, nil
	}
	r, err := g.buildRegion(rx, rz, 1)
	if err != nil {
		return nil, err
	}
	r.deferOceanRuinPhysics = true
	if err := r.setSource(rx, rz); err != nil {
		return nil, err
	}
	if err := PlaceOceanRuinPieces(r, random, stub, g.seed); err != nil {
		return nil, err
	}
	var batch *pendingOceanRuinBatch
	if len(r.pendingOceanRuins) > 0 {
		batch = r.pendingOceanRuins[0]
	}
	g.stateMu.Lock()
	g.oceanRuins.set(key, batch, g.isPinnedLocked)
	g.stateMu.Unlock()
	g.harvestPostProcess(r)
	return batch, nil
}

// ensureDecorated executes source chunk (sx, sz)'s FEATURES pass AT MOST
// ONCE directly into the live shared 3x3 proto-chunks around (sx, sz).
func (g *liveWorldGenerator) ensureDecorated(sx, sz int32) error {
	key := [2]int32{sx, sz}
	g.stateMu.Lock()
	done := g.decorated.has(key)
	g.stateMu.Unlock()
	if done {
		return nil
	}
	for cx := sx - 1; cx <= sx+1; cx++ {
		for cz := sz - 1; cz <= sz+1; cz++ {
			if err := g.ensureChunkStructures(cx, cz); err != nil {
				return err
			}
		}
	}

	sets, err := worldgen.LoadStructureSets()
	if err != nil {
		return err
	}
	r, err := g.buildRegion(sx, sz, 1)
	if err != nil {
		return err
	}
	defer g.harvestPostProcess(r)

	r.deferOceanRuinPhysics = true
	r.deferAncientCities = true
	r.setExpectedSpringPasses(1)

	// Attach any ocean ruins whose start is within radius 2 of (sx, sz) so
	// placePendingOceanRuinsForChunk places pieces clipped to (sx, sz).
	for rx := sx - 2; rx <= sx+2; rx++ {
		for rz := sz - 2; rz <= sz+2; rz++ {
			batch, err := g.ensureOceanRuinPrepared(sets, rx, rz)
			if err != nil {
				return err
			}
			if batch != nil {
				r.pendingOceanRuins = append(r.pendingOceanRuins, batch)
			}
		}
	}
	// Attach ancient cities whose start is within radius 10 of (sx, sz).
	for ax := sx - 10; ax <= sx+10; ax++ {
		for az := sz - 10; az <= sz+10; az++ {
			st, err := g.getStructureStarts(sets, ax, az)
			if err != nil {
				return err
			}
			if st != nil && st.ancientCity != nil {
				r.pendingAncientCities = append(r.pendingAncientCities, st.ancientCity)
			}
		}
	}

	if err := r.setSource(sx, sz); err != nil {
		return err
	}
	r.placePendingOceanRuinsForChunk(sx, sz)
	if err := r.placeScheduledLakes(g.seed); err != nil {
		return fmt.Errorf("world: live lakes (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledGeodes(g.seed); err != nil {
		return fmt.Errorf("world: live geodes (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledMonsterRooms(g.seed); err != nil {
		return fmt.Errorf("world: live monster rooms (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledSurfaceStructures(g.seed); err != nil {
		return fmt.Errorf("world: live surface structures (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledUndergroundOresStage(g.seed); err != nil {
		return fmt.Errorf("world: live underground ores (%d,%d): %w", sx, sz, err)
	}
	r.placePendingAncientCitiesForChunk(g.seed, sx, sz)
	if err := r.placeScheduledUndergroundDecoration(g.seed); err != nil {
		return fmt.Errorf("world: live underground decoration (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledSprings(g.seed); err != nil {
		return fmt.Errorf("world: live springs (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledVegetationPatches(g.seed); err != nil {
		return fmt.Errorf("world: live vegetation (%d,%d): %w", sx, sz, err)
	}
	if err := r.placeScheduledFreezeTopLayer(g.seed); err != nil {
		return fmt.Errorf("world: live freeze top layer (%d,%d): %w", sx, sz, err)
	}
	if len(r.deferredOceanRuinWritten) > 0 {
		applyOceanRuinPhysics(r, r.deferredOceanRuinWritten)
		r.deferredOceanRuinWritten = nil
	}

	g.stateMu.Lock()
	g.decorated.set(key, g.isPinnedLocked)
	g.stateMu.Unlock()
	return nil
}

func (g *liveWorldGenerator) finalizeTarget(targetX, targetZ int32) (*Chunk, error) {
	// Ensure all 9 sources that can write into (targetX, targetZ) have executed
	// their single FEATURES pass.
	for sx := targetX - 1; sx <= targetX+1; sx++ {
		for sz := targetZ - 1; sz <= targetZ+1; sz++ {
			if err := g.ensureDecorated(sx, sz); err != nil {
				return nil, err
			}
		}
	}

	// Run deferred post-processing positions belonging to (targetX, targetZ)
	// against its fully-decorated 3x3 neighborhood.
	targetKey := [2]int32{targetX, targetZ}
	g.stateMu.Lock()
	tp := g.proto[targetKey]
	wasFinalized := g.finalized.has(targetX, targetZ)
	g.stateMu.Unlock()

	if tp == nil {
		// Re-request of an already-finalized and evicted chunk (for example,
		// after an in-memory LRU eviction without an on-disk store). Fall back
		// cleanly to the stateless region generator for this coordinate.
		if wasFinalized {
			fb := vanillaRegionGeneratorFromInputs(g.seed, g.od, g.fluidPicker, g.veins, g.carver, g.terrain, decorationSources)
			return fb(targetX, targetZ), nil
		}
		return nil, fmt.Errorf("world: live generator missing target proto chunk (%d,%d)", targetX, targetZ)
	}
	if len(tp.postProcess) > 0 {
		r, err := g.buildRegion(targetX, targetZ, 1)
		if err != nil {
			return nil, err
		}
		sort.Slice(tp.postProcess, func(i, j int) bool {
			if tp.postProcess[i][0] != tp.postProcess[j][0] {
				return tp.postProcess[i][0] < tp.postProcess[j][0]
			}
			if tp.postProcess[i][1] != tp.postProcess[j][1] {
				return tp.postProcess[i][1] < tp.postProcess[j][1]
			}
			return tp.postProcess[i][2] < tp.postProcess[j][2]
		})
		r.postProcessPositions = tp.postProcess
		r.runPostProcessing(nil)
		tp.postProcess = nil
		tp.postProcSeen = nil
	}

	// Return an isolated snapshot so Cache/gameplay edits never race with
	// neighboring chunks that still read tp.chunk during their own FEATURES or
	// post-processing stages.
	out, _ := tp.chunk.snapshot()

	g.stateMu.Lock()
	g.finalized.set(targetX, targetZ)
	// Evict any proto-chunks and stage flags in the neighborhood whose
	// surrounding chunks are now finalized and can never be read/written again.
	for px := targetX - 1; px <= targetX+1; px++ {
		for pz := targetZ - 1; pz <= targetZ+1; pz++ {
			g.maybeEvictProtoLocked(px, pz)
		}
	}
	for px := targetX - 2; px <= targetX+2; px++ {
		for pz := targetZ - 2; pz <= targetZ+2; pz++ {
			g.maybeEvictPortalLocked(px, pz)
		}
	}
	g.evictColdFrontierLocked()
	g.stateMu.Unlock()
	return out, nil
}

func (g *liveWorldGenerator) maybeEvictProtoLocked(px, pz int32) {
	key := [2]int32{px, pz}
	for nx := px - 1; nx <= px+1; nx++ {
		for nz := pz - 1; nz <= pz+1; nz++ {
			if !g.finalized.has(nx, nz) {
				return
			}
		}
	}
	if p := g.proto[key]; p != nil {
		g.protoOrder.Remove(p.elem)
		delete(g.proto, key)
	}
	g.structDone.delete(key)
	g.decorated.delete(key)
}

func (g *liveWorldGenerator) maybeEvictPortalLocked(px, pz int32) {
	key := [2]int32{px, pz}
	if !g.portalsPlaced.has(key) {
		return
	}
	for nx := px - 2; nx <= px+2; nx++ {
		for nz := pz - 2; nz <= pz+2; nz++ {
			if !g.finalized.has(nx, nz) {
				return
			}
		}
	}
	g.portalsPlaced.delete(key)
}

// evictColdFrontierLocked caps cold proto-chunks (for example along the outer
// edge of a straight-line flight path) while never evicting any chunk inside
// an active halo lock box. Already-finalized cold proto-chunks are evicted
// first (preserving their stage flags in the bounded flag LRU), followed by
// cold unfinalized frontier entries if still over budget. Caller holds g.stateMu.
func (g *liveWorldGenerator) evictColdFrontierLocked() {
	if len(g.proto) <= g.maxProto {
		return
	}
	// Pass 1: evict cold proto-chunks that are already finalized.
	for el := g.protoOrder.Back(); el != nil && len(g.proto) > g.maxProto; {
		prev := el.Prev()
		p := el.Value.(*liveProtoChunk)
		if !g.isPinnedLocked(p.key[0], p.key[1]) && g.finalized.has(p.key[0], p.key[1]) {
			g.protoOrder.Remove(el)
			delete(g.proto, p.key)
		}
		el = prev
	}
	// Pass 2: if still over budget, evict coldest unfinalized frontier entries.
	for el := g.protoOrder.Back(); el != nil && len(g.proto) > g.maxProto; {
		prev := el.Prev()
		p := el.Value.(*liveProtoChunk)
		if !g.isPinnedLocked(p.key[0], p.key[1]) {
			g.protoOrder.Remove(el)
			delete(g.proto, p.key)
			g.structDone.delete(p.key)
			g.decorated.delete(p.key)
		}
		el = prev
	}
}
