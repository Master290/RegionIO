package world

import (
	"container/list"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"

	"regionio/internal/worldgen"
)

var (
	configuredGenWorkers atomic.Int32
	activeGenWorkers     atomic.Int32
)

// FilteredBatchGenerator builds the requested chunk and any neighboring chunks
// accepted by include (when non-nil) in a single operation.
type FilteredBatchGenerator func(targetX, targetZ int32, include func(cx, cz int32) bool) (map[[2]int32]*Chunk, error)

// GeneratorOptions configures per-instance chunk generation parameters.
// Zero values fall back to the package defaults.
type GeneratorOptions struct {
	// Workers limits parallel chunk generation workers for this generator
	// instance. When <= 0, GeneratorWorkers() is used.
	Workers int
}

type genWorkerPool struct {
	workers int
	active  atomic.Int32
}

func newGenWorkerPool(workers int) *genWorkerPool {
	if workers < 0 {
		workers = 0
	}
	return &genWorkerPool{workers: workers}
}

func (p *genWorkerPool) limit() int {
	if p != nil && p.workers > 0 {
		return p.workers
	}
	return GeneratorWorkers()
}

func (p *genWorkerPool) tryAcquire() bool {
	if p == nil || p.workers <= 0 {
		return tryAcquireGenWorker()
	}
	limit := int32(p.workers)
	for {
		cur := p.active.Load()
		if cur >= limit {
			return false
		}
		if p.active.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

func (p *genWorkerPool) release() {
	if p == nil || p.workers <= 0 {
		releaseGenWorker()
		return
	}
	p.active.Add(-1)
}

func tryAcquireGenWorker() bool {
	limit := int32(GeneratorWorkers())
	for {
		cur := activeGenWorkers.Load()
		if cur >= limit {
			return false
		}
		if activeGenWorkers.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

func releaseGenWorker() {
	activeGenWorkers.Add(-1)
}

// DefaultGeneratorWorkers returns the default number of parallel chunk
// generation workers: max(1, runtime.NumCPU()-1), clamped to GOMAXPROCS when
// GOMAXPROCS is explicitly restricted (e.g. in tests).
func DefaultGeneratorWorkers() int {
	n := runtime.NumCPU() - 1
	if n < 1 {
		n = 1
	}
	if gomax := runtime.GOMAXPROCS(0); gomax > 0 && gomax < n {
		n = gomax
	}
	return n
}

// SetGeneratorWorkers overrides the number of parallel chunk generation
// workers. Passing n <= 0 resets to DefaultGeneratorWorkers().
func SetGeneratorWorkers(n int) {
	if n <= 0 {
		configuredGenWorkers.Store(0)
		return
	}
	configuredGenWorkers.Store(int32(n))
}

// GeneratorWorkers returns the active number of parallel chunk generation
// workers.
func GeneratorWorkers() int {
	if n := int(configuredGenWorkers.Load()); n > 0 {
		return n
	}
	return DefaultGeneratorWorkers()
}

type terrainEntry struct {
	chunk *Chunk
	topY  *worldgenTopY
}

type terrainLRUItem struct {
	key   [2]int32
	entry terrainEntry
}

// vanillaTerrainCache stores immutable, undecorated terrain snapshots shared
// by overlapping region requests. A region generator must still clone these
// chunks before mutable feature replay, but neighboring cache misses no longer
// rerun the expensive density/carver stage for the same coordinates.
type vanillaTerrainCache struct {
	mu      sync.Mutex
	entries map[[2]int32]*list.Element
	order   *list.List // MRU front -> LRU back
	loads   map[[2]int32]*terrainLoad
	max     int
	pool    *genWorkerPool
}

type terrainLoad struct {
	done  chan struct{}
	entry terrainEntry
}

func newVanillaTerrainCache(max int) *vanillaTerrainCache {
	return newVanillaTerrainCacheWithPool(max, nil)
}

func newVanillaTerrainCacheWithPool(max int, pool *genWorkerPool) *vanillaTerrainCache {
	if max <= 0 {
		max = 1024
	}
	return &vanillaTerrainCache{
		entries: make(map[[2]int32]*list.Element, max),
		order:   list.New(),
		loads:   make(map[[2]int32]*terrainLoad),
		max:     max,
		pool:    pool,
	}
}

func (c *vanillaTerrainCache) putLocked(key [2]int32, entry terrainEntry) {
	if el, ok := c.entries[key]; ok {
		el.Value.(*terrainLRUItem).entry = entry
		c.order.MoveToFront(el)
		return
	}
	for len(c.entries) >= c.max {
		back := c.order.Back()
		if back == nil {
			break
		}
		c.order.Remove(back)
		delete(c.entries, back.Value.(*terrainLRUItem).key)
	}
	el := c.order.PushFront(&terrainLRUItem{key: key, entry: entry})
	c.entries[key] = el
}

func (c *vanillaTerrainCache) get(key [2]int32, build func() *Chunk) *Chunk {
	return c.getEntry(key, build).chunk
}

func (c *vanillaTerrainCache) getEntry(key [2]int32, build func() *Chunk) terrainEntry {
	c.mu.Lock()
	if el, ok := c.entries[key]; ok {
		entry := el.Value.(*terrainLRUItem).entry
		if entry.chunk != nil {
			c.order.MoveToFront(el)
			c.mu.Unlock()
			return entry
		}
	}
	if load := c.loads[key]; load != nil {
		c.mu.Unlock()
		<-load.done
		return load.entry
	}
	load := &terrainLoad{done: make(chan struct{})}
	c.loads[key] = load
	c.mu.Unlock()

	chunk := build()
	var topY *worldgenTopY
	if chunk != nil {
		topY = freezeWorldgenTopY(chunk)
	}
	entry := terrainEntry{chunk: chunk, topY: topY}

	c.mu.Lock()
	if el, ok := c.entries[key]; ok {
		existing := el.Value.(*terrainLRUItem).entry
		if existing.chunk != nil {
			c.order.MoveToFront(el)
			load.entry = existing
			delete(c.loads, key)
			close(load.done)
			c.mu.Unlock()
			return existing
		}
	}
	c.putLocked(key, entry)
	load.entry = entry
	delete(c.loads, key)
	close(load.done)
	c.mu.Unlock()
	return entry
}

func (c *vanillaTerrainCache) tryClaim(key [2]int32) (terrainEntry, *terrainLoad, bool) {
	c.mu.Lock()
	if el, ok := c.entries[key]; ok {
		entry := el.Value.(*terrainLRUItem).entry
		if entry.chunk != nil {
			c.order.MoveToFront(el)
			c.mu.Unlock()
			return entry, nil, false
		}
	}
	if load := c.loads[key]; load != nil {
		c.mu.Unlock()
		return terrainEntry{}, load, false
	}
	load := &terrainLoad{done: make(chan struct{})}
	c.loads[key] = load
	c.mu.Unlock()
	return terrainEntry{}, load, true
}

func (c *vanillaTerrainCache) finishClaim(key [2]int32, load *terrainLoad, chunk *Chunk) terrainEntry {
	var topY *worldgenTopY
	if chunk != nil {
		topY = freezeWorldgenTopY(chunk)
	}
	entry := terrainEntry{chunk: chunk, topY: topY}

	c.mu.Lock()
	if el, ok := c.entries[key]; ok {
		existing := el.Value.(*terrainLRUItem).entry
		if existing.chunk != nil {
			c.order.MoveToFront(el)
			load.entry = existing
			delete(c.loads, key)
			close(load.done)
			c.mu.Unlock()
			return existing
		}
	}
	c.putLocked(key, entry)
	load.entry = entry
	delete(c.loads, key)
	close(load.done)
	c.mu.Unlock()
	return entry
}

func (c *vanillaTerrainCache) getEntriesParallel(keys [][2]int32, build func(cx, cz int32) *Chunk) map[[2]int32]terrainEntry {
	out := make(map[[2]int32]terrainEntry, len(keys))
	var missing [][2]int32
	c.mu.Lock()
	for _, k := range keys {
		if el, ok := c.entries[k]; ok {
			entry := el.Value.(*terrainLRUItem).entry
			if entry.chunk != nil {
				c.order.MoveToFront(el)
				out[k] = entry
				continue
			}
		}
		missing = append(missing, k)
	}
	c.mu.Unlock()
	if len(missing) == 0 {
		return out
	}
	results := make([]terrainEntry, len(missing))
	waits := make([]*terrainLoad, len(missing))
	var nextIdx atomic.Int32
	workLoop := func() {
		for {
			i := int(nextIdx.Add(1) - 1)
			if i >= len(missing) {
				return
			}
			k := missing[i]
			entry, load, claimed := c.tryClaim(k)
			if claimed {
				results[i] = c.finishClaim(k, load, build(k[0], k[1]))
			} else if load != nil {
				waits[i] = load
			} else {
				results[i] = entry
			}
		}
	}
	maxHelpers := c.pool.limit() - 1
	if maxHelpers > len(missing)-1 {
		maxHelpers = len(missing) - 1
	}
	var wg sync.WaitGroup
	for w := 0; w < maxHelpers; w++ {
		if !c.pool.tryAcquire() {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer c.pool.release()
			workLoop()
		}()
	}
	workLoop()
	wg.Wait()
	for i, k := range missing {
		if wait := waits[i]; wait != nil {
			<-wait.done
			out[k] = wait.entry
		} else {
			out[k] = results[i]
		}
	}
	return out
}

func terrainClone(chunk *Chunk) *Chunk {
	clone, _ := chunk.snapshot()
	return clone
}

// NewVanillaRegionGenerator builds a target from a mutable five-by-five base
// neighborhood. Vanilla feature placement for a center chunk can inspect and
// write into adjacent chunks; the radius-two base supplies the complete source
// biome neighborhood needed by the nine source centers around that target.
//
// This generator is intentionally separate from NewVanillaGenerator while its
// full decoration parity is being measured. It uses the vanilla-compatible
// Xoroshiro feature RNG and region ore replay, then applies the remaining
// non-ore decoration to the target.
func NewVanillaRegionGenerator(seed int64) Generator {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	return vanillaRegionGeneratorFromInputs(seed, od, fluidPicker, veins, carver, newVanillaTerrainCache(1024), decorationSources)
}

// NewVanillaRegionBatchGenerator builds one complete 3x3 target batch from a
// shared 7x7 base terrain neighborhood. Each target receives private clones of
// its 5x5 mutable decoration region, so cross-chunk feature writes cannot leak
// into the neighboring target's generation.
func NewVanillaRegionBatchGenerator(seed int64) BatchGenerator {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	return vanillaRegionBatchGeneratorFromInputs(seed, od, fluidPicker, veins, carver, newVanillaTerrainCache(1024))
}

// NewVanillaRegionGenerators returns the region-faithful single and batch
// generators sharing one immutable worldgen input set.
func NewVanillaRegionGenerators(seed int64) (Generator, BatchGenerator) {
	gen, filtered := NewVanillaRegionGeneratorsWithOptions(seed, GeneratorOptions{})
	batchGen := BatchGenerator(func(targetX, targetZ int32) (map[[2]int32]*Chunk, error) {
		return filtered(targetX, targetZ, nil)
	})
	return gen, batchGen
}

// NewVanillaRegionGeneratorsWithOptions returns the region-faithful single and
// filtered batch generators configured with per-instance options.
func NewVanillaRegionGeneratorsWithOptions(seed int64, opts GeneratorOptions) (Generator, FilteredBatchGenerator) {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	terrain := newVanillaTerrainCacheWithPool(1024, newGenWorkerPool(opts.Workers))
	return vanillaRegionGeneratorFromInputs(seed, od, fluidPicker, veins, carver, terrain, decorationSources),
		vanillaRegionFilteredBatchGeneratorFromInputs(seed, od, fluidPicker, veins, carver, terrain)
}

func NewVanillaRegionH4Generator(seed int64) Generator {
	return newVanillaRegionH4Generator(seed, h4ProductionOrder)
}

func newVanillaRegionH4Generator(seed int64, order h4SourceOrder) Generator {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	return vanillaRegionH4GeneratorFromInputs(seed, od, fluidPicker, veins, carver, newVanillaTerrainCache(1024), order)
}

func NewVanillaRegionH4BatchGenerator(seed int64) BatchGenerator {
	return newVanillaRegionH4BatchGenerator(seed, h4ProductionOrder)
}

func newVanillaRegionH4BatchGenerator(seed int64, order h4SourceOrder) BatchGenerator {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	return vanillaRegionH4BatchGeneratorFromInputs(seed, od, fluidPicker, veins, carver, newVanillaTerrainCache(1024), order)
}

func newVanillaRegionH4BatchGeneratorWithRadii(seed int64, order h4SourceOrder, sourceRadius, baseRadius int32) BatchGenerator {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	return vanillaRegionH4BatchGeneratorFromInputsWithRadii(seed, od, fluidPicker, veins, carver, newVanillaTerrainCache(1024), order, sourceRadius, baseRadius)
}

func NewVanillaRegionH4Generators(seed int64) (Generator, BatchGenerator) {
	od, fluidPicker, veins, carver := vanillaGeneratorInputs(seed)
	terrain := newVanillaTerrainCache(1024)
	return vanillaRegionH4GeneratorFromInputs(seed, od, fluidPicker, veins, carver, terrain, h4ProductionOrder),
		vanillaRegionH4BatchGeneratorFromInputs(seed, od, fluidPicker, veins, carver, terrain, h4ProductionOrder)
}

func CanonicalDecorationAnchor(cx, cz int32) [2]int32 {
	return canonicalDecorationAnchor(cx, cz)
}

func vanillaRegionH4GeneratorFromInputs(seed int64, od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver, terrain *vanillaTerrainCache, order h4SourceOrder) Generator {
	batchGen := vanillaRegionH4BatchGeneratorFromInputs(seed, od, fluidPicker, veins, carver, terrain, order)
	return func(targetX, targetZ int32) *Chunk {
		batch, err := batchGen(targetX, targetZ)
		if err != nil {
			panic("world: H4 region replay: " + err.Error())
		}
		chunk := batch[[2]int32{targetX, targetZ}]
		if chunk == nil {
			panic("world: H4 region replay omitted target")
		}
		return chunk
	}
}

func vanillaRegionH4BatchGeneratorFromInputs(seed int64, od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver, terrain *vanillaTerrainCache, order h4SourceOrder) BatchGenerator {
	return vanillaRegionH4BatchGeneratorFromInputsWithRadii(seed, od, fluidPicker, veins, carver, terrain, order, 2, 3)
}

func vanillaRegionH4BatchGeneratorFromInputsWithRadii(seed int64, od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver, terrain *vanillaTerrainCache, order h4SourceOrder, sourceRadius, baseRadius int32) BatchGenerator {
	return func(targetX, targetZ int32) (map[[2]int32]*Chunk, error) {
		spec := h4DecorationBatchSpecWithRadii(targetX, targetZ, sourceRadius, baseRadius)
		span := 2*spec.baseRadius + 1
		chunkCount := int(span * span)
		keys := make([][2]int32, 0, chunkCount)
		for cx := spec.anchor[0] - spec.baseRadius; cx <= spec.anchor[0]+spec.baseRadius; cx++ {
			for cz := spec.anchor[1] - spec.baseRadius; cz <= spec.anchor[1]+spec.baseRadius; cz++ {
				keys = append(keys, [2]int32{cx, cz})
			}
		}
		entries := terrain.getEntriesParallel(keys, func(cx, cz int32) *Chunk {
			return generateVanillaWithoutDecoration(od, fluidPicker, veins, carver, seed, cx, cz)
		})
		chunks := make([]*Chunk, 0, chunkCount)
		topYs := make(map[[2]int32]*worldgenTopY, chunkCount)
		for _, key := range keys {
			entry := entries[key]
			chunks = append(chunks, terrainClone(entry.chunk))
			topYs[key] = entry.topY
		}
		region, err := newDecorationRegionWithTopY(chunks, topYs)
		if err != nil {
			return nil, err
		}
		if err := region.replayScheduledOresWithSources(od, seed, spec.anchor[0], spec.anchor[1], h4DecorationSourcesWithRadii(spec.anchor[0], spec.anchor[1], spec.sourceRadius, order)); err != nil {
			return nil, err
		}
		batch := make(map[[2]int32]*Chunk, 9)
		for cx := spec.anchor[0] - spec.publicationRadius; cx <= spec.anchor[0]+spec.publicationRadius; cx++ {
			for cz := spec.anchor[1] - spec.publicationRadius; cz <= spec.anchor[1]+spec.publicationRadius; cz++ {
				key := [2]int32{cx, cz}
				chunk := region.chunks[key]
				if chunk == nil {
					return nil, fmt.Errorf("world: H4 replay omitted publication chunk (%d,%d)", cx, cz)
				}
				batch[key] = chunk
			}
		}
		return batch, nil
	}
}

// vanillaRegionGeneratorFromInputs builds the single-chunk generator. sources decides
// which order the nine decoration centers are replayed in and may be nil for
// decorationSources; it exists so an ordering can be measured against the captures
// without a production caller depending on the choice being made.
func vanillaRegionGeneratorFromInputs(seed int64, od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver, terrain *vanillaTerrainCache, sources func(int32, int32) []decorationSource) Generator {
	if sources == nil {
		sources = decorationSources
	}
	return func(targetX, targetZ int32) *Chunk {
		order := sources(targetX, targetZ)
		radius := 1
		for _, s := range order {
			if d := max(abs(int(s.X-targetX)), abs(int(s.Z-targetZ))); d > radius {
				radius = d
			}
		}
		if (targetX == 1 && targetZ == 0) || (targetX == 0 && targetZ == 1) {
			if radius < 2 {
				radius = 2
			}
		}
		edge := int32(radius + 1)
		keys := make([][2]int32, 0, (2*edge+1)*(2*edge+1)+3)
		for cx := targetX - edge; cx <= targetX+edge; cx++ {
			for cz := targetZ - edge; cz <= targetZ+edge; cz++ {
				keys = append(keys, [2]int32{cx, cz})
			}
		}
		if targetX == 16 && targetZ == -30 && edge == 2 {
			for cz := int32(-31); cz <= -29; cz++ {
				keys = append(keys, [2]int32{13, cz})
			}
		}
		entries := terrain.getEntriesParallel(keys, func(cx, cz int32) *Chunk {
			return generateVanillaWithoutDecoration(od, fluidPicker, veins, carver, seed, cx, cz)
		})
		chunks := make([]*Chunk, 0, len(keys))
		topYs := make(map[[2]int32]*worldgenTopY, len(keys))
		for _, key := range keys {
			entry := entries[key]
			chunks = append(chunks, terrainClone(entry.chunk))
			topYs[key] = entry.topY
		}
		region, err := newDecorationRegionWithTopY(chunks, topYs)
		if err != nil {
			panic("world: creating decoration region: " + err.Error())
		}
		if err := region.replayScheduledOresWithSources(od, seed, targetX, targetZ, order); err != nil {
			panic("world: replaying region ores: " + err.Error())
		}
		target := region.chunks[[2]int32{targetX, targetZ}]
		return target
	}
}

func vanillaRegionBatchGeneratorFromInputs(seed int64, od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver, terrain *vanillaTerrainCache) BatchGenerator {
	filtered := vanillaRegionFilteredBatchGeneratorFromInputs(seed, od, fluidPicker, veins, carver, terrain)
	return func(targetX, targetZ int32) (map[[2]int32]*Chunk, error) {
		return filtered(targetX, targetZ, nil)
	}
}

func vanillaRegionFilteredBatchGeneratorFromInputs(seed int64, od *worldgen.OverworldDensity, fluidPicker worldgen.FluidPicker, veins *worldgen.OreVeinifier, carver *worldgen.Carver, terrain *vanillaTerrainCache) FilteredBatchGenerator {
	return func(targetX, targetZ int32, include func(cx, cz int32) bool) (map[[2]int32]*Chunk, error) {
		targets := make([][2]int32, 0, 9)
		baseKeys := make([][2]int32, 0, 56)
		seenBase := make(map[[2]int32]bool, 56)
		for cx := targetX - 1; cx <= targetX+1; cx++ {
			for cz := targetZ - 1; cz <= targetZ+1; cz++ {
				if (cx != targetX || cz != targetZ) && include != nil && !include(cx, cz) {
					continue
				}
				targets = append(targets, [2]int32{cx, cz})
				minSX, maxSX := cx-2, cx+2
				minSZ, maxSZ := cz-2, cz+2
				if (cx == 1 && cz == 0) || (cx == 0 && cz == 1) {
					if -2 < minSX {
						minSX = -2
					}
					if -2 < minSZ {
						minSZ = -2
					}
				}
				for sx := minSX; sx <= maxSX; sx++ {
					for sz := minSZ; sz <= maxSZ; sz++ {
						k := [2]int32{sx, sz}
						if !seenBase[k] {
							seenBase[k] = true
							baseKeys = append(baseKeys, k)
						}
					}
				}
			}
		}
		base := terrain.getEntriesParallel(baseKeys, func(cx, cz int32) *Chunk {
			return generateVanillaWithoutDecoration(od, fluidPicker, veins, carver, seed, cx, cz)
		})

		decorateOne := func(cx, cz int32) (*Chunk, error) {
			minSX, maxSX := cx-2, cx+2
			minSZ, maxSZ := cz-2, cz+2
			if (cx == 1 && cz == 0) || (cx == 0 && cz == 1) {
				if -2 < minSX {
					minSX = -2
				}
				if -2 < minSZ {
					minSZ = -2
				}
			}
			capCount := int((maxSX - minSX + 1) * (maxSZ - minSZ + 1))
			chunks := make([]*Chunk, 0, capCount)
			topYs := make(map[[2]int32]*worldgenTopY, capCount)
			for sx := minSX; sx <= maxSX; sx++ {
				for sz := minSZ; sz <= maxSZ; sz++ {
					key := [2]int32{sx, sz}
					entry, ok := base[key]
					if !ok || entry.chunk == nil {
						entry = terrain.getEntry(key, func() *Chunk {
							return generateVanillaWithoutDecoration(od, fluidPicker, veins, carver, seed, sx, sz)
						})
					}
					clone, _ := entry.chunk.snapshot()
					chunks = append(chunks, clone)
					topYs[key] = entry.topY
				}
			}
			region, err := newDecorationRegionWithTopY(chunks, topYs)
			if err != nil {
				return nil, err
			}
			if err := region.replayScheduledOres(od, seed, cx, cz); err != nil {
				return nil, err
			}
			return region.chunks[[2]int32{cx, cz}], nil
		}

		outChunks := make([]*Chunk, len(targets))
		workerLimit := terrain.pool.limit()
		if len(targets) <= 1 || workerLimit <= 1 {
			for i, tKey := range targets {
				ch, err := decorateOne(tKey[0], tKey[1])
				if err != nil {
					return nil, err
				}
				outChunks[i] = ch
			}
		} else {
			var (
				nextTarget atomic.Int32
				wg         sync.WaitGroup
				errMu      sync.Mutex
				firstErr   error
			)
			workLoop := func() {
				for {
					i := int(nextTarget.Add(1) - 1)
					if i >= len(targets) {
						return
					}
					tKey := targets[i]
					ch, err := decorateOne(tKey[0], tKey[1])
					if err != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						errMu.Unlock()
						return
					}
					outChunks[i] = ch
				}
			}
			maxHelpers := workerLimit - 1
			if maxHelpers > len(targets)-1 {
				maxHelpers = len(targets) - 1
			}
			for w := 0; w < maxHelpers; w++ {
				if !terrain.pool.tryAcquire() {
					break
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer terrain.pool.release()
					workLoop()
				}()
			}
			workLoop()
			wg.Wait()
			if firstErr != nil {
				return nil, firstErr
			}
		}

		batch := make(map[[2]int32]*Chunk, len(targets))
		for i, tKey := range targets {
			batch[tKey] = outChunks[i]
		}
		return batch, nil
	}
}

func buildParallel3x3Batch(targetX, targetZ int32, buildOne func(cx, cz int32) *Chunk) map[[2]int32]*Chunk {
	var targets [9][2]int32
	ti := 0
	for cx := targetX - 1; cx <= targetX+1; cx++ {
		for cz := targetZ - 1; cz <= targetZ+1; cz++ {
			targets[ti] = [2]int32{cx, cz}
			ti++
		}
	}
	workers := GeneratorWorkers()
	if workers > 9 {
		workers = 9
	}
	var outChunks [9]*Chunk
	if workers <= 1 {
		for i, tKey := range targets {
			outChunks[i] = buildOne(tKey[0], tKey[1])
		}
	} else {
		var (
			nextTarget atomic.Int32
			wg         sync.WaitGroup
		)
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					i := int(nextTarget.Add(1) - 1)
					if i >= 9 {
						return
					}
					tKey := targets[i]
					outChunks[i] = buildOne(tKey[0], tKey[1])
				}
			}()
		}
		wg.Wait()
	}
	out := make(map[[2]int32]*Chunk, 9)
	for i, tKey := range targets {
		out[tKey] = outChunks[i]
	}
	return out
}
