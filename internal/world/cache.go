package world

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"regionio/internal/protocol"
)

// Generator produces the chunk at the given coordinate.
type Generator func(cx, cz int32) *Chunk

// BatchGenerator builds the requested chunk and may return neighboring base
// terrain chunks in the same operation. Free coordinates are published
// together; coordinates with an active load retain that load's ownership.
type BatchGenerator func(cx, cz int32) (map[[2]int32]*Chunk, error)

// Cache is the live world: it owns the mutable chunk data and memoizes the
// framed, compression-ready level_chunk packet for each chunk. A block edit
// mutates the chunk and invalidates its cached frame so the next request
// re-encodes it.
//
// When a Store is attached (NewCacheWithStore / NewCacheWithLimit), the cache is
// read-through — a chunk miss first tries disk, then generation — and edits mark
// chunks dirty for the background autosave. Frames are built for a fixed
// compression threshold shared by all play connections, so one frame is valid
// for every client.
//
// When maxChunks > 0, the cache evicts least-recently-used chunks to keep memory
// bounded (LRU via a doubly-linked list + index map, O(1) touch/evict). Dirty
// chunks are never evicted until the autosave flushes them, so no edit is lost.
//
// Generation can be expensive; it runs outside the lock to avoid blocking other
// chunk requests.
type lruEntry struct {
	key       [2]int32
	listEpoch uint64        // guarded by c.mu
	epoch     atomic.Uint64 // stamped atomically on RLock hits and under c.mu in touch
}

type Cache struct {
	threshold     int32
	gen           Generator
	batchGen      BatchGenerator
	store         *Store // nil = in-memory only (tests, flat worlds)
	maxChunks     int    // LRU capacity; 0 = unbounded
	dimType       *DimensionType
	dimTypeAtomic atomic.Pointer[DimensionType]
	hasBatchGen   atomic.Bool
	hasCanonical  atomic.Bool
	accessEpoch   atomic.Uint64
	onChunkEvict  atomic.Pointer[func(cx, cz int32, chunk *Chunk)]

	mu               sync.RWMutex
	lightMu          sync.RWMutex
	chunks           map[[2]int32]*Chunk
	frames           map[[2]int32][]byte
	dirty            map[[2]int32]uint64
	persistGenerated bool
	unsavedGen       map[[2]int32]bool
	tickets          map[[2]int32]int
	inflight         map[[2]int32]int
	// frameSlots bounds expensive load/light/encode work across all players.
	// Streamers may have their own workers, but they share this admission gate.
	frameSlots chan struct{}
	// LRU bookkeeping: order is MRU(front)→LRU(back); index gives O(1) lookup.
	order         *list.List // elements are *lruEntry; nil when maxChunks==0
	index         map[[2]int32]*list.Element
	loads         map[[2]int32]*chunkLoad
	batchLoads    map[[2]int32]*batchLoad
	frameLoads    map[[2]int32]*frameLoad
	batchAnchor   func(int32, int32) [2]int32
	filteredBatch FilteredBatchGenerator
}

// SetPersistGenerated enables persisting newly generated chunks to disk on
// autosave and SaveAll so subsequent server restarts load them from the region
// store instead of regenerating.
func (c *Cache) SetPersistGenerated(enabled bool) {
	c.mu.Lock()
	c.persistGenerated = enabled
	c.mu.Unlock()
}

// SetDimensionType configures the dimension type for this world cache.
func (c *Cache) SetDimensionType(dt DimensionType) {
	if c == nil {
		return
	}
	if cur := c.dimTypeAtomic.Load(); cur != nil && *cur == dt {
		return
	}
	c.mu.Lock()
	if cur := c.dimType; cur != nil && *cur == dt {
		c.mu.Unlock()
		return
	}
	dtCopy := dt
	c.dimType = &dtCopy
	if c.store != nil {
		c.store.dimType = &dtCopy
	}
	c.dimTypeAtomic.Store(&dtCopy)
	c.mu.Unlock()
}

// DimensionType returns the configured dimension type, defaulting to OverworldDimensionType.
func (c *Cache) DimensionType() DimensionType {
	if dt := c.dimTypeAtomic.Load(); dt != nil {
		return *dt
	}
	return OverworldDimensionType
}

func (c *Cache) minY() int {
	minY, _ := c.yBounds()
	return minY
}

func (c *Cache) maxY() int {
	_, maxY := c.yBounds()
	return maxY
}

// MinY returns the inclusive minimum build Y coordinate for this cache's dimension.
func (c *Cache) MinY() int {
	minY, _ := c.yBounds()
	return minY
}

// MaxY returns the exclusive maximum build Y coordinate for this cache's dimension.
func (c *Cache) MaxY() int {
	_, maxY := c.yBounds()
	return maxY
}

func (c *Cache) yBounds() (minY, maxY int) {
	if c == nil {
		return MinY, MinY + WorldHeight
	}
	if dt := c.dimTypeAtomic.Load(); dt != nil && dt.Height > 0 {
		return int(dt.MinY), int(dt.MinY + dt.Height)
	}
	return MinY, MinY + WorldHeight
}

func (c *Cache) inYBounds(y int) bool {
	minY, maxY := c.yBounds()
	return y >= minY && y < maxY
}

func applyDimensionTypeToChunk(ch *Chunk, dt *DimensionType) {
	if ch == nil || dt == nil {
		return
	}
	if dt.Height > 0 && (int(dt.MinY) != MinY || int(dt.Height) != WorldHeight) {
		ch.customBounds = true
		ch.dimMinY = int(dt.MinY)
		ch.dimHeight = int(dt.Height)
	}
	ch.noSkylight = !dt.HasSkylight
}

// SetBatchGenerator enables optional batch generation. It must be called before
// the cache is used; existing single-chunk generators remain the default.
func (c *Cache) SetBatchGenerator(gen BatchGenerator) {
	c.mu.Lock()
	c.batchGen = gen
	c.batchAnchor = nil
	c.filteredBatch = nil
	c.hasBatchGen.Store(gen != nil)
	c.hasCanonical.Store(false)
	c.mu.Unlock()
}

// SetFilteredBatchGenerator enables optional filtered batch generation bound
// directly to this cache instance without any global lookup table. It must be
// called before the cache is used.
func (c *Cache) SetFilteredBatchGenerator(gen FilteredBatchGenerator) {
	c.mu.Lock()
	c.filteredBatch = gen
	if gen != nil {
		c.batchGen = func(cx, cz int32) (map[[2]int32]*Chunk, error) {
			return gen(cx, cz, nil)
		}
	} else {
		c.batchGen = nil
	}
	c.batchAnchor = nil
	c.hasBatchGen.Store(gen != nil)
	c.hasCanonical.Store(false)
	c.mu.Unlock()
}

// SetFrameWorkers configures the per-instance concurrency limit for chunk
// framing/loading on this cache. It must be called before the cache is used.
func (c *Cache) SetFrameWorkers(n int) {
	if c == nil || n <= 0 {
		return
	}
	if n < 2 {
		n = 2
	}
	c.mu.Lock()
	c.frameSlots = make(chan struct{}, n)
	c.mu.Unlock()
}

// FrameWorkers returns the configured per-instance frame concurrency capacity.
func (c *Cache) FrameWorkers() int {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	n := cap(c.frameSlots)
	c.mu.RUnlock()
	return n
}

func (c *Cache) SetCanonicalBatchGenerator(gen BatchGenerator, anchor func(int32, int32) [2]int32) {
	c.mu.Lock()
	c.batchGen = gen
	c.batchAnchor = anchor
	c.filteredBatch = nil
	c.hasBatchGen.Store(gen != nil)
	c.hasCanonical.Store(anchor != nil)
	c.mu.Unlock()
}

// HasBatchGenerator reports whether batch generation is configured on this cache.
func (c *Cache) HasBatchGenerator() bool {
	return c.hasBatchGen.Load()
}

// SetOnChunkEvict registers an optional callback invoked cleanly outside c.mu
// whenever clean chunks are evicted from the LRU cache. Passing nil clears the
// callback. When unset, eviction incurs zero allocation or callback overhead.
func (c *Cache) SetOnChunkEvict(fn func(cx, cz int32, chunk *Chunk)) {
	if c == nil {
		return
	}
	if fn == nil {
		c.onChunkEvict.Store(nil)
		return
	}
	c.onChunkEvict.Store(&fn)
}

// HasOnChunkEvict reports whether an LRU chunk-eviction callback is currently
// registered on this cache.
func (c *Cache) HasOnChunkEvict() bool {
	if c == nil {
		return false
	}
	p := c.onChunkEvict.Load()
	return p != nil && *p != nil
}

type evictedChunk struct {
	cx, cz int32
	chunk  *Chunk
}

func (c *Cache) notifyEvicted(evicted []evictedChunk) {
	if len(evicted) == 0 {
		return
	}
	fnPtr := c.onChunkEvict.Load()
	if fnPtr == nil || *fnPtr == nil {
		return
	}
	fn := *fnPtr
	for _, ev := range evicted {
		fn(ev.cx, ev.cz, ev.chunk)
	}
}

// chunkLoad coordinates concurrent misses for the same coordinate. The first
// caller performs disk I/O or generation; all others wait for that exact result.
type chunkLoad struct {
	done chan struct{}
	ch   *Chunk
	err  error
}

type batchLoad struct {
	done   chan struct{}
	chunks map[[2]int32]*Chunk
	err    error
}

type frameLoad struct {
	done  chan struct{}
	frame []byte
	err   error
	stale bool
}

// NewCache returns a world cache that frames packets at the given compression
// threshold using gen to produce missing chunks. It has no persistence and no
// eviction limit (unbounded; for tests/flat worlds).
func NewCache(threshold int32, gen Generator) *Cache {
	workers := GeneratorWorkers()
	if workers < 2 {
		workers = 2
	}
	c := &Cache{
		threshold:  threshold,
		gen:        gen,
		chunks:     make(map[[2]int32]*Chunk),
		frames:     make(map[[2]int32][]byte),
		dirty:      make(map[[2]int32]uint64),
		unsavedGen: make(map[[2]int32]bool),
		tickets:    make(map[[2]int32]int),
		inflight:   make(map[[2]int32]int),
		loads:      make(map[[2]int32]*chunkLoad),
		batchLoads: make(map[[2]int32]*batchLoad),
		frameLoads: make(map[[2]int32]*frameLoad),
		frameSlots: make(chan struct{}, workers),
	}
	return c
}

// NewCacheWithStore returns a cache backed by store: chunk misses load from disk
// first (then fall back to gen), and edits are persisted by the autosave loop.
// The cache is unbounded.
func NewCacheWithStore(threshold int32, gen Generator, store *Store) *Cache {
	c := NewCache(threshold, gen)
	c.store = store
	return c
}

// NewCacheWithLimit is the full constructor: persistence (store may be nil) and
// an LRU cap of maxChunks chunks (0 = unbounded). When bounded, the cache evicts
// least-recently-used chunks on miss, keeping memory near maxChunks×(chunk+frame)
// ≈ maxChunks×200KiB.
func NewCacheWithLimit(threshold int32, gen Generator, store *Store, maxChunks int) *Cache {
	c := NewCacheWithStore(threshold, gen, store)
	if maxChunks < 0 {
		maxChunks = 0
	}
	c.maxChunks = maxChunks
	if maxChunks > 0 {
		c.order = list.New()
		c.index = make(map[[2]int32]*list.Element)
	}
	return c
}

// touch marks key as most-recently-used. Must be called under c.mu.Lock().
func (c *Cache) touch(key [2]int32) {
	if c.maxChunks <= 0 {
		return
	}
	ep := c.accessEpoch.Add(2)
	if e, ok := c.index[key]; ok {
		entry := e.Value.(*lruEntry)
		entry.listEpoch = ep
		entry.epoch.Store(ep)
		c.order.MoveToFront(e)
	} else {
		entry := &lruEntry{key: key, listEpoch: ep}
		entry.epoch.Store(ep)
		c.index[key] = c.order.PushFront(entry)
	}
}

// markReadLocked records a lock-free LRU recency stamp while holding c.mu.RLock().
// Repeated reads between touch calls only perform atomic loads, avoiding cache-line
// contention across parallel readers while keeping LRU eviction order accurate.
func (c *Cache) markReadLocked(key [2]int32) {
	if c.index == nil {
		return
	}
	if e := c.index[key]; e != nil {
		entry := e.Value.(*lruEntry)
		want := c.accessEpoch.Load() + 1
		if entry.epoch.Load() != want {
			entry.epoch.Store(want)
		}
	}
}

// evictIfNeeded drops least-recently-used chunks until len(chunks) <= maxChunks.
// Dirty chunks are skipped (moved back to MRU and the eviction halts) so the
// autosave can persist them first. Must be called under c.mu.Lock().
// Callers in cache.go prefer evictIfNeededCollect + notifyEvicted after unlock
// for synchronous delivery outside c.mu; external callers in package world that
// invoke evictIfNeeded under c.mu.Lock() still dispatch outside c.mu cleanly.
func (c *Cache) evictIfNeeded() {
	evicted := c.evictIfNeededCollect()
	if len(evicted) > 0 {
		go c.notifyEvicted(evicted)
	}
}

func (c *Cache) evictIfNeededCollect() []evictedChunk {
	if c.maxChunks <= 0 || len(c.chunks) <= c.maxChunks {
		return nil
	}
	hasHook := c.onChunkEvict.Load() != nil
	var evicted []evictedChunk
	remaining := c.order.Len()
	for len(c.chunks) > c.maxChunks && remaining > 0 {
		back := c.order.Back()
		if back == nil {
			return evicted
		}
		entry := back.Value.(*lruEntry)
		if ep := entry.epoch.Load(); ep > entry.listEpoch {
			entry.listEpoch = ep
			if prev := back.Prev(); prev != nil {
				cur := prev
				for cur != nil && cur.Value.(*lruEntry).listEpoch < ep {
					cur = cur.Prev()
				}
				if cur == nil {
					c.order.MoveToFront(back)
					continue
				}
				if cur != prev {
					c.order.MoveAfter(back, cur)
					continue
				}
			}
		}
		remaining--
		key := entry.key
		if c.tickets[key] > 0 || c.inflight[key] > 0 {
			c.order.MoveToFront(back)
			continue
		}
		// Never drop a dirty chunk: it has unsaved edits. Bump it to MRU and
		// stop evicting this cycle; the autosave flush will clear it and the
		// next eviction pass can reclaim it.
		if _, dirty := c.dirty[key]; dirty && c.store != nil {
			c.order.MoveToFront(back)
			continue
		}
		if hasHook {
			evicted = append(evicted, evictedChunk{
				cx:    key[0],
				cz:    key[1],
				chunk: c.chunks[key],
			})
		}
		delete(c.chunks, key)
		delete(c.frames, key)
		delete(c.unsavedGen, key)
		c.order.Remove(back)
		delete(c.index, key)
	}
	return evicted
}

func (c *Cache) adjacentBatchLoadLocked(cx, cz int32) *chunkLoad {
	for dz := int32(-1); dz <= 1; dz++ {
		for dx := int32(-1); dx <= 1; dx++ {
			if dx == 0 && dz == 0 {
				continue
			}
			if load := c.loads[[2]int32{cx + dx, cz + dz}]; load != nil {
				return load
			}
		}
	}
	return nil
}

// chunkAt returns the chunk at (cx, cz). Resolution order: in-memory cache →
// disk (if a store is attached) → generation. Generation and disk reads run
// outside the lock.
func (c *Cache) chunkAt(cx, cz int32) *Chunk {
	ch, _ := c.chunkAtErr(cx, cz)
	return ch
}

// chunkAtErr is the error-preserving form used by network and mutation paths.
// A corrupt or unreadable stored chunk is never replaced by generated terrain.
func (c *Cache) chunkAtErr(cx, cz int32) (*Chunk, error) {
	if c.hasCanonical.Load() {
		return c.chunkAtCanonicalErr(cx, cz)
	}

	key := [2]int32{cx, cz}

	c.mu.RLock()
	if ch := c.chunks[key]; ch != nil {
		c.markReadLocked(key)
		c.mu.RUnlock()
		return ch, nil
	}
	c.mu.RUnlock()

	c.mu.Lock()
	for {
		if ch, ok := c.chunks[key]; ok {
			c.touch(key)
			c.mu.Unlock()
			return ch, nil
		}
		if pending, ok := c.loads[key]; ok {
			c.mu.Unlock()
			<-pending.done
			return pending.ch, pending.err
		}
		if c.batchGen != nil && c.batchAnchor == nil && len(c.inflight) > 0 {
			if neighbor := c.adjacentBatchLoadLocked(cx, cz); neighbor != nil {
				c.mu.Unlock()
				<-neighbor.done
				c.mu.Lock()
				continue
			}
		}
		break
	}
	pending := &chunkLoad{done: make(chan struct{})}
	c.loads[key] = pending
	c.mu.Unlock()

	// Try disk before generation so saved edits survive restarts.
	var ch *Chunk
	var loadErr error
	var generatedBatch map[[2]int32]*Chunk
	fromStore := false
	if c.store != nil {
		if loaded, err := c.store.LoadChunk(cx, cz); err == nil {
			ch = loaded
			fromStore = true
		} else if !errors.Is(err, ErrChunkNotFound) {
			loadErr = fmt.Errorf("world: load chunk (%d,%d): %w", cx, cz, err)
		}
	}
	if ch == nil && loadErr == nil {
		var batchGen BatchGenerator
		var filteredBatch FilteredBatchGenerator
		if c.hasBatchGen.Load() {
			c.mu.RLock()
			batchGen = c.batchGen
			filteredBatch = c.filteredBatch
			c.mu.RUnlock()
		}
		if batchGen != nil {
			var batch map[[2]int32]*Chunk
			var err error
			if filteredBatch != nil {
				batch, err = filteredBatch(cx, cz, func(nx, nz int32) bool {
					nKey := [2]int32{nx, nz}
					c.mu.RLock()
					_, exists := c.chunks[nKey]
					inTickets := len(c.tickets) == 0 || c.tickets[nKey] > 0
					c.mu.RUnlock()
					return !exists && inTickets
				})
			} else {
				batch, err = batchGen(cx, cz)
			}
			if err != nil {
				loadErr = err
			} else {
				ch = batch[key]
				if ch == nil {
					loadErr = fmt.Errorf("world: batch generator omitted chunk (%d,%d)", cx, cz)
				} else if ch.X != cx || ch.Z != cz {
					loadErr = fmt.Errorf("world: batch generator returned chunk (%d,%d) for target (%d,%d)", ch.X, ch.Z, cx, cz)
				}
				if loadErr == nil {
					generatedBatch, loadErr = c.reconcileBatchStore(key, batch)
				}
			}
		} else {
			ch = c.gen(cx, cz) // generate outside the lock
			if ch == nil {
				loadErr = fmt.Errorf("world: generator returned nil chunk (%d,%d)", cx, cz)
			}
		}
	}

	c.mu.Lock()
	if loadErr == nil && ch != nil && c.dimType != nil {
		applyDimensionTypeToChunk(ch, c.dimType)
	}
	if c.loads[key] != pending {
		// An overlapping batch completed this target while its own generation was
		// running. Keep the first published result and do not close done twice.
		ch, loadErr = pending.ch, pending.err
		c.mu.Unlock()
		return ch, loadErr
	}
	var evicted []evictedChunk
	if loadErr == nil {
		for batchKey, batchChunk := range generatedBatch {
			if batchKey == key || batchChunk == nil || batchChunk.X != batchKey[0] || batchChunk.Z != batchKey[1] {
				continue
			}
			if c.dimType != nil {
				applyDimensionTypeToChunk(batchChunk, c.dimType)
			}
			if _, exists := c.chunks[batchKey]; !exists {
				c.chunks[batchKey] = batchChunk
				if c.persistGenerated && c.store != nil {
					c.unsavedGen[batchKey] = true
				}
				c.touch(batchKey)
			}
			if neighborLoad := c.loads[batchKey]; neighborLoad != nil {
				neighborLoad.ch = c.chunks[batchKey]
				delete(c.loads, batchKey)
				close(neighborLoad.done)
			}
		}
		c.chunks[key] = ch
		if !fromStore && c.persistGenerated && c.store != nil {
			c.unsavedGen[key] = true
		}
		c.touch(key)
		evicted = c.evictIfNeededCollect()
	}
	pending.ch, pending.err = ch, loadErr
	delete(c.loads, key)
	close(pending.done)
	c.mu.Unlock()
	c.notifyEvicted(evicted)
	if fromStore && loadErr == nil && ch != nil {
		c.importLoadedChunkRuntime(cx, cz, ch)
	}
	return ch, loadErr
}

func (c *Cache) importLoadedChunkRuntime(cx, cz int32, ch *Chunk) {
	if c == nil || ch == nil {
		return
	}
	remTicks := c.importChunkSculkFromChunk(ch)
	if len(remTicks) > 0 {
		c.ImportChunkScheduledBlockTicks(cx, cz, remTicks)
	}
	c.importChunkPistonBlockEntitiesFromChunk(ch)
	if len(ch.persistedFallingBlocks) > 0 {
		c.ImportChunkFallingBlocks(cx, cz, ch.persistedFallingBlocks)
	}
}

func validateCanonicalBatch(anchor [2]int32, batch map[[2]int32]*Chunk) error {
	if len(batch) != 9 {
		return fmt.Errorf("world: canonical batch (%d,%d) returned %d chunks, want 9", anchor[0], anchor[1], len(batch))
	}
	for x := anchor[0] - 1; x <= anchor[0]+1; x++ {
		for z := anchor[1] - 1; z <= anchor[1]+1; z++ {
			key := [2]int32{x, z}
			chunk := batch[key]
			if chunk == nil || chunk.X != x || chunk.Z != z {
				return fmt.Errorf("world: canonical batch (%d,%d) has invalid chunk %v", anchor[0], anchor[1], key)
			}
		}
	}
	return nil
}

func (c *Cache) chunkAtCanonicalErr(cx, cz int32) (*Chunk, error) {
	key := [2]int32{cx, cz}
	c.mu.RLock()
	chunk := c.chunks[key]
	if chunk != nil {
		c.markReadLocked(key)
		c.mu.RUnlock()
		return chunk, nil
	}
	c.mu.RUnlock()
	c.mu.Lock()
	if chunk := c.chunks[key]; chunk != nil {
		c.touch(key)
		c.mu.Unlock()
		return chunk, nil
	}
	batchGen := c.batchGen
	anchorFor := c.batchAnchor
	c.mu.Unlock()
	if batchGen == nil || anchorFor == nil {
		return nil, errors.New("world: canonical batch generator is not configured")
	}

	if c.store != nil {
		loaded, err := c.store.LoadChunk(cx, cz)
		if err == nil {
			inserted := false
			c.mu.Lock()
			if existing := c.chunks[key]; existing != nil {
				loaded = existing
			} else {
				c.chunks[key] = loaded
				c.touch(key)
				inserted = true
			}
			evicted := c.evictIfNeededCollect()
			c.mu.Unlock()
			c.notifyEvicted(evicted)
			if inserted && loaded != nil {
				c.importLoadedChunkRuntime(cx, cz, loaded)
			}
			return loaded, nil
		}
		if !errors.Is(err, ErrChunkNotFound) {
			return nil, err
		}
	}

	anchor := anchorFor(cx, cz)
	c.mu.Lock()
	if chunk := c.chunks[key]; chunk != nil {
		c.touch(key)
		c.mu.Unlock()
		return chunk, nil
	}
	if pending := c.batchLoads[anchor]; pending != nil {
		c.mu.Unlock()
		<-pending.done
		if pending.err != nil {
			return nil, pending.err
		}
		chunk := pending.chunks[key]
		if chunk == nil {
			return nil, fmt.Errorf("world: canonical batch (%d,%d) omitted target (%d,%d)", anchor[0], anchor[1], cx, cz)
		}
		return chunk, nil
	}
	pending := &batchLoad{done: make(chan struct{})}
	c.batchLoads[anchor] = pending
	c.mu.Unlock()

	batch, err := batchGen(anchor[0], anchor[1])
	if err == nil {
		if batch[key] == nil {
			err = fmt.Errorf("world: canonical batch (%d,%d) omitted target (%d,%d)", anchor[0], anchor[1], cx, cz)
		}
	}
	if err == nil && c.store != nil {
		batch, err = c.reconcileBatchStore(key, batch)
	}
	if err == nil {
		err = validateCanonicalBatch(anchor, batch)
	}
	var batchEvicted []evictedChunk
	c.mu.Lock()
	if err != nil {
		pending.err = err
	} else {
		for batchKey, chunk := range batch {
			if chunk == nil || chunk.X != batchKey[0] || chunk.Z != batchKey[1] {
				err = fmt.Errorf("world: canonical batch returned invalid chunk %v", batchKey)
				break
			}
		}
		if err == nil {
			for batchKey, chunk := range batch {
				if existing := c.chunks[batchKey]; existing != nil {
					batch[batchKey] = existing
					continue
				}
				c.chunks[batchKey] = chunk
				if c.persistGenerated && c.store != nil {
					c.unsavedGen[batchKey] = true
				}
				c.touch(batchKey)
			}
			pending.chunks = batch
			batchEvicted = c.evictIfNeededCollect()
		} else {
			pending.err = err
		}
	}
	delete(c.batchLoads, anchor)
	close(pending.done)
	c.mu.Unlock()
	c.notifyEvicted(batchEvicted)
	if err != nil {
		return nil, err
	}
	return batch[key], nil
}

func (c *Cache) reconcileBatchStore(target [2]int32, batch map[[2]int32]*Chunk) (map[[2]int32]*Chunk, error) {
	if c.store == nil {
		return batch, nil
	}
	for key, chunk := range batch {
		if key == target || chunk == nil || chunk.X != key[0] || chunk.Z != key[1] {
			continue
		}
		loaded, err := c.store.LoadChunk(key[0], key[1])
		if err == nil {
			batch[key] = loaded
		} else if !errors.Is(err, ErrChunkNotFound) {
			return nil, fmt.Errorf("world: load batch neighbor (%d,%d): %w", key[0], key[1], err)
		}
	}
	return batch, nil
}

// Frame returns the prebuilt level_chunk packet for (cx, cz), building it on
// first request and caching until the chunk is edited. The slice must not be
// mutated.
func (c *Cache) Frame(cx, cz int32) []byte {
	frame, _ := c.FrameErr(cx, cz)
	return frame
}

// FrameErr returns a framed chunk packet while preserving storage failures.
// Callers serving clients should prefer it to Frame so corruption is observable.
func (c *Cache) FrameErr(cx, cz int32) ([]byte, error) {
	return c.FrameErrContext(context.Background(), cx, cz)
}

// FrameErrContext is FrameErr with cancellable admission to the shared frame
// worker budget. Cancellation prevents obsolete streamer jobs from starting;
// an operation already admitted completes so cache state is never half-built.
func (c *Cache) FrameErrContext(ctx context.Context, cx, cz int32) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key := [2]int32{cx, cz}
	for {
		c.mu.RLock()
		if f, ok := c.frames[key]; ok {
			c.markReadLocked(key)
			c.mu.RUnlock()
			return f, nil
		}
		fl := c.frameLoads[key]
		c.mu.RUnlock()
		if fl == nil {
			break
		}
		select {
		case <-fl.done:
			if fl.err != nil {
				return nil, fl.err
			}
			if !fl.stale && fl.frame != nil {
				return fl.frame, nil
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	select {
	case c.frameSlots <- struct{}{}:
		defer func() { <-c.frameSlots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	c.startUse(key)
	defer c.endUse(key)
	return c.frameErr(cx, cz)
}

// PreloadErrContext loads or generates a chunk without calculating lighting or
// encoding a network frame. Streamers use it for predictive terrain work so a
// prefetch ring does not recursively expand through lighting neighborhoods.
func (c *Cache) PreloadErrContext(ctx context.Context, cx, cz int32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	key := [2]int32{cx, cz}
	for {
		c.mu.RLock()
		if _, ok := c.chunks[key]; ok {
			c.markReadLocked(key)
			c.mu.RUnlock()
			return nil
		}
		var waitCh <-chan struct{}
		if c.batchAnchor != nil {
			if pending := c.batchLoads[c.batchAnchor(cx, cz)]; pending != nil {
				waitCh = pending.done
			}
		} else if pending := c.loads[key]; pending != nil {
			waitCh = pending.done
		} else if c.batchGen != nil {
			if neighbor := c.adjacentBatchLoadLocked(cx, cz); neighbor != nil {
				waitCh = neighbor.done
			}
		}
		c.mu.RUnlock()
		if waitCh == nil {
			break
		}
		select {
		case <-waitCh:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	select {
	case c.frameSlots <- struct{}{}:
		defer func() { <-c.frameSlots }()
	case <-ctx.Done():
		return ctx.Err()
	}
	c.startUse(key)
	defer c.endUse(key)
	_, err := c.chunkAtErr(cx, cz)
	return err
}

// PreloadBatchContext loads or generates a slice of chunk coordinates in
// parallel. When a BatchGenerator is configured, it schedules non-overlapping
// 3x3 batch centers first so concurrent workers do not redundantly decorate
// overlapping neighborhoods.
func (c *Cache) PreloadBatchContext(ctx context.Context, centerX, centerZ int32, keys [][2]int32) error {
	if len(keys) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	missing := make([][2]int32, 0, len(keys))
	seen := make(map[[2]int32]bool, len(keys))
	for _, k := range keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		if _, ok := c.chunks[k]; ok {
			c.touch(k)
			continue
		}
		missing = append(missing, k)
	}
	hasBatch := c.batchGen != nil && c.batchAnchor == nil
	allowTileAnchors := c.maxChunks == 0 || c.maxChunks >= 25
	c.mu.Unlock()
	if len(missing) == 0 {
		return nil
	}

	if hasBatch {
		if allowTileAnchors {
			anchors := make([][2]int32, 0, (len(missing)+8)/9)
			anchorSeen := make(map[[2]int32]bool, (len(missing)+8)/9)
			c.mu.Lock()
			hasTickets := len(c.tickets) > 0
			for _, k := range missing {
				anchor := [2]int32{
					centerX + 3*int32(floorDivCoordinate(int64(k[0]-centerX)+1, 3)),
					centerZ + 3*int32(floorDivCoordinate(int64(k[1]-centerZ)+1, 3)),
				}
				if hasTickets && c.tickets[anchor] == 0 {
					if anchor[0] > centerX && c.tickets[[2]int32{anchor[0] - 1, centerZ}] > 0 {
						anchor[0]--
					} else if anchor[0] < centerX && c.tickets[[2]int32{anchor[0] + 1, centerZ}] > 0 {
						anchor[0]++
					}
					if anchor[1] > centerZ && c.tickets[[2]int32{centerX, anchor[1] - 1}] > 0 {
						anchor[1]--
					} else if anchor[1] < centerZ && c.tickets[[2]int32{centerX, anchor[1] + 1}] > 0 {
						anchor[1]++
					}
				}
				if !anchorSeen[anchor] {
					anchorSeen[anchor] = true
					anchors = append(anchors, anchor)
				}
			}
			c.mu.Unlock()
			if err := c.runParallelPreload(ctx, anchors); err != nil {
				return err
			}
		}
		for {
			c.mu.Lock()
			remaining := missing[:0]
			for _, k := range missing {
				if _, ok := c.chunks[k]; !ok {
					remaining = append(remaining, k)
				}
			}
			missing = remaining
			c.mu.Unlock()
			if len(missing) == 0 {
				return nil
			}
			wave := selectDisjointBatchCenters(missing)
			if err := c.runParallelPreload(ctx, wave); err != nil {
				return err
			}
		}
	}
	return c.runParallelPreload(ctx, missing)
}

func selectDisjointBatchCenters(keys [][2]int32) [][2]int32 {
	out := make([][2]int32, 0, (len(keys)+8)/9+1)
	for _, k := range keys {
		disjoint := true
		for _, a := range out {
			if abs32(k[0]-a[0]) < 3 && abs32(k[1]-a[1]) < 3 {
				disjoint = false
				break
			}
		}
		if disjoint {
			out = append(out, k)
		}
	}
	return out
}

func (c *Cache) runParallelPreload(ctx context.Context, keys [][2]int32) error {
	if len(keys) == 0 {
		return nil
	}
	if len(keys) == 1 {
		return c.PreloadErrContext(ctx, keys[0][0], keys[0][1])
	}
	workers := cap(c.frameSlots)
	if workers < 1 {
		workers = 1
	}
	if workers > len(keys) {
		workers = len(keys)
	}
	jobs := make(chan [2]int32, len(keys))
	for _, k := range keys {
		jobs <- k
	}
	close(jobs)

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range jobs {
				if err := c.PreloadErrContext(ctx, k[0], k[1]); err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					errMu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	return firstErr
}

// Pregenerate warms the chunk and frame cache around (centerX, centerZ) out to
// the given Chebyshev chunk radius, including the radius+1 outer terrain ring
// required for lighting and predictive streaming.
func (c *Cache) Pregenerate(ctx context.Context, centerX, centerZ int32, radius int) error {
	if radius < 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	outerOrder := cacheSpiralOrder(centerX, centerZ, radius+1)
	viewCap := (2*radius + 1) * (2*radius + 1)
	viewKeys := outerOrder[:viewCap]
	prefetchKeys := outerOrder[viewCap:]

	viewTickets := make([]ChunkPos, len(viewKeys))
	for i, k := range viewKeys {
		viewTickets[i] = ChunkPos{X: k[0], Z: k[1]}
	}
	prefetchTickets := make([]ChunkPos, len(prefetchKeys))
	for i, k := range prefetchKeys {
		prefetchTickets[i] = ChunkPos{X: k[0], Z: k[1]}
	}
	tickets := c.NewTicketSet()
	tickets.Replace(viewTickets, prefetchTickets)
	defer tickets.Close()

	if err := c.PreloadBatchContext(ctx, centerX, centerZ, outerOrder); err != nil {
		return err
	}

	workers := cap(c.frameSlots)
	if workers < 1 {
		workers = 1
	}
	if workers > len(viewKeys) {
		workers = len(viewKeys)
	}
	jobs := make(chan [2]int32, len(viewKeys))
	for _, k := range viewKeys {
		jobs <- k
	}
	close(jobs)

	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range jobs {
				if _, err := c.FrameErrContext(ctx, k[0], k[1]); err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					errMu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}

	c.mu.Lock()
	for i := len(viewKeys) - 1; i >= 0; i-- {
		c.touch(viewKeys[i])
	}
	c.mu.Unlock()
	return nil
}

func cacheSpiralOrder(cx, cz int32, radius int) [][2]int32 {
	if radius < 0 {
		radius = 0
	}
	out := make([][2]int32, 0, (2*radius+1)*(2*radius+1))
	out = append(out, [2]int32{cx, cz})
	for r := 1; r <= radius; r++ {
		for x := -r; x <= r; x++ {
			out = append(out, [2]int32{cx + int32(x), cz - int32(r)})
		}
		for z := -r + 1; z <= r; z++ {
			out = append(out, [2]int32{cx + int32(r), cz + int32(z)})
		}
		for x := r - 1; x >= -r; x-- {
			out = append(out, [2]int32{cx + int32(x), cz + int32(r)})
		}
		for z := r - 1; z >= -r+1; z-- {
			out = append(out, [2]int32{cx - int32(r), cz + int32(z)})
		}
	}
	return out
}

// IsChunkLoaded reports whether a chunk is currently resident in the live
// cache. It does not load, generate, touch, or retain the chunk.
func (c *Cache) IsChunkLoaded(cx, cz int32) bool {
	c.mu.RLock()
	_, ok := c.chunks[[2]int32{cx, cz}]
	c.mu.RUnlock()
	return ok
}

// HasFrame reports whether a framed level_chunk packet is currently cached for
// (cx, cz). It does not load, generate, light, touch, or retain the chunk.
func (c *Cache) HasFrame(cx, cz int32) bool {
	c.mu.RLock()
	_, ok := c.frames[[2]int32{cx, cz}]
	c.mu.RUnlock()
	return ok
}

func (c *Cache) frameErr(cx, cz int32) ([]byte, error) {
	key := [2]int32{cx, cz}

	for {
		c.mu.Lock()
		if f, ok := c.frames[key]; ok {
			c.touch(key)
			c.mu.Unlock()
			return f, nil
		}
		if fl := c.frameLoads[key]; fl != nil {
			c.mu.Unlock()
			<-fl.done
			if fl.err != nil {
				return nil, fl.err
			}
			if !fl.stale && fl.frame != nil {
				return fl.frame, nil
			}
			continue
		}
		fl := &frameLoad{done: make(chan struct{})}
		c.frameLoads[key] = fl
		c.mu.Unlock()

		ch, err := c.chunkAtErr(cx, cz)
		if err == nil {
			err = c.ensureLight(ch)
		}
		if err != nil {
			c.mu.Lock()
			fl.err = err
			delete(c.frameLoads, key)
			close(fl.done)
			c.mu.Unlock()
			return nil, err
		}
		snapshot, revision := ch.snapshot()
		frame := protocol.AppendPacket(nil, c.threshold, protocol.PlayLevelChunk, snapshot.encode())

		c.mu.Lock()
		if existing, ok := c.frames[key]; ok {
			c.touch(key)
			fl.frame = existing
			delete(c.frameLoads, key)
			close(fl.done)
			c.mu.Unlock()
			return existing, nil
		}
		// An edit or eviction while the frame was being built makes it stale.
		// Retry from a fresh snapshot instead of publishing old bytes forever.
		if c.chunks[key] != ch || ch.currentRevision() != revision {
			fl.stale = true
			delete(c.frameLoads, key)
			close(fl.done)
			c.mu.Unlock()
			continue
		}
		c.frames[key] = frame
		c.touch(key)
		evicted := c.evictIfNeededCollect()
		fl.frame = frame
		delete(c.frameLoads, key)
		close(fl.done)
		c.mu.Unlock()
		c.notifyEvicted(evicted)
		return frame, nil
	}
}

// GetBlock returns the block state at world coordinates (x, y, z).
// It loads or generates the chunk if necessary.
func (c *Cache) GetBlock(x, y, z int) uint16 {
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return 0 // StateAir
	}
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	key := [2]int32{cx, cz}

	c.mu.RLock()
	ch := c.chunks[key]
	if ch != nil {
		c.markReadLocked(key)
		c.mu.RUnlock()
		return ch.GetBlock(x, y, z)
	}
	c.mu.RUnlock()

	return c.getBlockSlow(x, y, z, cx, cz)
}

func (c *Cache) getBlockSlow(x, y, z int, cx, cz int32) uint16 {
	key := [2]int32{cx, cz}
	c.startUse(key)
	defer c.endUse(key)
	ch, err := c.chunkAtErr(cx, cz)
	if err != nil {
		return StateAir
	}
	return ch.GetBlock(x, y, z)
}

// IsPressurePlateBlock reports whether state is any pressure plate block.
func IsPressurePlateBlock(state uint16) bool {
	if state == StateAir {
		return false
	}
	ensureBlockUpdateTables()
	return int(state) < totalBlockStates && buStateTable[state].flags&buFlagPressurePlate != 0
}

// GetColumnBlocks populates dst[y-loY] with block states at (x, y, z) for y in
// the clamped inclusive range [loY, hiY] intersecting [minY, maxY] and the
// cache's Y bounds, using a single cache and chunk read-lock acquisition on
// cache hit. Returns (0, -1) if the clamped range is empty or dst is too small.
func (c *Cache) GetColumnBlocks(x, z, minY, maxY int, dst []uint16) (loY, hiY int) {
	if c == nil {
		return 0, -1
	}
	cMinY, cMaxY := c.yBounds()
	if minY < cMinY {
		minY = cMinY
	}
	if maxY >= cMaxY {
		maxY = cMaxY - 1
	}
	if minY > maxY || len(dst) < maxY-minY+1 {
		return 0, -1
	}
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	key := [2]int32{cx, cz}

	c.mu.RLock()
	ch := c.chunks[key]
	if ch != nil {
		c.markReadLocked(key)
		c.mu.RUnlock()
		ch.mu.RLock()
		for y := minY; y <= maxY; y++ {
			dst[y-minY] = ch.getBlock(x, y, z)
		}
		ch.mu.RUnlock()
		return minY, maxY
	}
	c.mu.RUnlock()

	c.startUse(key)
	defer c.endUse(key)
	ch, err := c.chunkAtErr(cx, cz)
	if err != nil || ch == nil {
		for y := minY; y <= maxY; y++ {
			dst[y-minY] = StateAir
		}
		return minY, maxY
	}
	ch.mu.RLock()
	for y := minY; y <= maxY; y++ {
		dst[y-minY] = ch.getBlock(x, y, z)
	}
	ch.mu.RUnlock()
	return minY, maxY
}

// SafeSpawnY returns a feet-level Y with a supporting floor and two air blocks
// above it. Water columns and decorative plants are skipped rather than
// spawning an entity inside them. Loading happens once for the whole column.
func (c *Cache) SafeSpawnY(x, z int) (int, bool) {
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	key := [2]int32{cx, cz}

	c.mu.RLock()
	ch := c.chunks[key]
	if ch != nil {
		c.markReadLocked(key)
	}
	c.mu.RUnlock()

	if ch == nil {
		c.startUse(key)
		defer c.endUse(key)
		var err error
		ch, err = c.chunkAtErr(cx, cz)
		if err != nil {
			return 0, false
		}
	}

	minY, maxY := c.yBounds()
	topY := maxY - 3
	dt := c.dimTypeAtomic.Load()
	if dt != nil && dt.HasCeiling && dt.LogicalHeight > 0 {
		if ceilingScan := int(dt.MinY+dt.LogicalHeight) - 4; ceilingScan < topY {
			topY = ceilingScan
		}
	} else if ch.noSkylight && topY > 124 {
		topY = 124
	}

	ch.mu.RLock()
	defer ch.mu.RUnlock()
	for y := topY; y >= minY; y-- {
		floor := ch.getBlock(x, y, z)
		if !supportsEntitySpawn(floor) {
			continue
		}
		if ch.getBlock(x, y+1, z) == StateAir && ch.getBlock(x, y+2, z) == StateAir {
			return y + 1, true
		}
	}
	return 0, false
}

// LightUpdate returns the standalone light_update body for a loaded chunk.
func (c *Cache) LightUpdate(cx, cz int32) ([]byte, error) {
	key := [2]int32{cx, cz}
	c.startUse(key)
	defer c.endUse(key)
	ch, err := c.chunkAtErr(cx, cz)
	if err != nil {
		return nil, err
	}
	if err := c.ensureLight(ch); err != nil {
		return nil, err
	}
	return ch.EncodeLightUpdate(), nil
}

// SetBlock changes a block and incrementally updates lighting. Callers that need
// to broadcast every affected light chunk should use SetBlockWithLight.
func (c *Cache) SetBlock(x, y, z int, state uint16) bool {
	valid, _ := c.SetBlockWithLight(x, y, z, state)
	return valid
}

// ChunkPos identifies a chunk changed by a lighting update.
type ChunkPos struct {
	X, Z int32
}

// SetBlockWithLight changes a block and returns the loaded chunks whose stored
// light changed. Lighting operations are serialized so concurrent edits cannot
// publish mutually stale propagation results.
func (c *Cache) SetBlockWithLight(x, y, z int, state uint16) (bool, []ChunkPos) {
	minY, maxY := c.yBounds()
	if y < minY || y >= maxY {
		return false, nil
	}
	cx := int32(x >> 4)
	cz := int32(z >> 4)
	key := [2]int32{cx, cz}
	c.startUse(key)
	defer c.endUse(key)
	ch, err := c.chunkAtErr(cx, cz)
	if err != nil {
		return false, nil
	}

	c.lightMu.Lock()
	defer c.lightMu.Unlock()
	live := c.cachedLightNeighborhood(cx, cz)
	for _, neighbor := range live {
		if err := c.ensureLightLocked(neighbor); err != nil {
			return false, nil
		}
	}
	prevState := ch.GetBlock(x, y, z)
	_, changed := ch.setBlock(x, y, z, state)
	if !changed {
		return true, nil
	}
	if IsBellBlock(state) && !IsBellBlock(prevState) {
		ch.AddStructureBlockEntity(StructureBlockEntity{ID: "minecraft:bell", X: x, Y: y, Z: z})
	} else if !IsBellBlock(state) && IsBellBlock(prevState) {
		ch.RemoveStructureBlockEntity(x, y, z)
	}
	lightChanged, err := c.updateLightAfterBlockLocked(x, y, z, live)
	if err != nil {
		// The block edit is still valid and dirty; a later Frame call will rebuild
		// its light from the authoritative blocks.
		ch.mu.Lock()
		ch.lightReady = false
		ch.lightValidated = false
		ch.mu.Unlock()
		lightChanged = []ChunkPos{{X: cx, Z: cz}}
	}

	c.mu.Lock()
	delete(c.frames, key)
	if c.store != nil {
		c.dirty[key] = ch.currentRevision()
	}
	c.touch(key) // edited chunk is most-recently-used
	c.mu.Unlock()
	return true, lightChanged
}

// markDirty flags the chunk at (cx, cz) for the next autosave. Public so tests
// can simulate edits that the generator made worth persisting.
func (c *Cache) markDirty(cx, cz int32) {
	if c.store == nil {
		return
	}
	c.mu.Lock()
	key := [2]int32{cx, cz}
	if ch := c.chunks[key]; ch != nil {
		c.dirty[key] = ch.currentRevision()
	}
	c.mu.Unlock()
}

// StartAutosave launches a goroutine that periodically persists dirty chunks
// until ctx is cancelled, then performs a final flush. It returns a done channel
// that is closed once the goroutine has fully exited (including the final
// SaveAll) — callers must wait on it before closing the underlying Store to
// avoid racing the saver against Close. Call this once per server lifetime.
func (c *Cache) StartAutosave(ctx context.Context, log *slog.Logger, interval time.Duration) <-chan struct{} {
	done := make(chan struct{})
	if c.store == nil {
		close(done)
		return done // in-memory cache: nothing to save
	}
	go func() {
		defer close(done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				if err := c.SaveAll(); err != nil && log != nil {
					log.Error("world: final autosave failed", "err", err)
				}
				return
			case <-t.C:
				if err := c.flushDirty(); err != nil && log != nil {
					log.Error("world: autosave failed", "err", err)
				}
			}
		}
	}()
	return done
}

// flushDirty saves every chunk currently marked dirty or newly generated and clears the sets.
func (c *Cache) flushDirty() error {
	var pendingTickChunks [][2]int32
	seenTickChunk := make(map[[2]int32]bool)
	if rawSched, hasSched := cacheSchedulers.Load(c); hasSched {
		sched := rawSched.(*BlockUpdateScheduler)
		sched.mu.Lock()
		for _, u := range sched.pending {
			ck := [2]int32{int32(u.pos.X >> 4), int32(u.pos.Z >> 4)}
			if !seenTickChunk[ck] {
				seenTickChunk[ck] = true
				pendingTickChunks = append(pendingTickChunks, ck)
			}
		}
		sched.mu.Unlock()
	}
	for _, ck := range c.activeMovingPistonChunks() {
		if !seenTickChunk[ck] {
			seenTickChunk[ck] = true
			pendingTickChunks = append(pendingTickChunks, ck)
		}
	}
	for _, ck := range c.activeSculkChunks() {
		if !seenTickChunk[ck] {
			seenTickChunk[ck] = true
			pendingTickChunks = append(pendingTickChunks, ck)
		}
	}
	for _, ck := range c.activeFallingBlockChunks() {
		if !seenTickChunk[ck] {
			seenTickChunk[ck] = true
			pendingTickChunks = append(pendingTickChunks, ck)
		}
	}

	c.mu.Lock()
	keys := make([][2]int32, 0, len(c.dirty)+len(c.unsavedGen)+len(pendingTickChunks))
	seen := make(map[[2]int32]bool, len(c.dirty)+len(c.unsavedGen)+len(pendingTickChunks))
	for k := range c.dirty {
		seen[k] = true
		keys = append(keys, k)
	}
	for k := range c.unsavedGen {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	for _, k := range pendingTickChunks {
		if !seen[k] && c.chunks[k] != nil {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	chunks := make(map[[2]int32]*Chunk, len(keys))
	for _, k := range keys {
		chunks[k] = c.chunks[k]
	}
	c.mu.Unlock()

	// Group keys by region (rx, rz) so each region flushes all its dirty chunks
	// in a single batched RegionFile write (at most 2 fsyncs per region).
	byRegion := make(map[[2]int][][2]int32)
	var regionOrder [][2]int
	for _, k := range keys {
		ch := chunks[k]
		if ch == nil {
			c.mu.Lock()
			delete(c.dirty, k)
			delete(c.unsavedGen, k)
			c.mu.Unlock()
			continue
		}
		rx, rz, _, _ := regionIndex(k[0], k[1])
		rk := [2]int{rx, rz}
		if _, exists := byRegion[rk]; !exists {
			regionOrder = append(regionOrder, rk)
		}
		byRegion[rk] = append(byRegion[rk], k)
	}

	_, hasSched := cacheSchedulers.Load(c)
	var firstErr error
	for _, rk := range regionOrder {
		rKeys := byRegion[rk]
		type pendingSave struct {
			key           [2]int32
			savedRevision uint64
		}
		snapshots := make([]*Chunk, 0, len(rKeys))
		meta := make([]pendingSave, 0, len(rKeys))
		for _, k := range rKeys {
			ch := chunks[k]
			if ch == nil {
				continue
			}
			snapshot, savedRevision := ch.snapshot()
			if hasSched {
				snapshot.persistedTicks = c.ExportChunkScheduledBlockTicks(k[0], k[1])
				snapshot.persistedFallingBlocks = c.ExportChunkFallingBlocks(k[0], k[1])
			}
			c.syncChunkPistonBlockEntitiesToSnapshot(k[0], k[1], snapshot)
			c.syncChunkSculkToSnapshot(k[0], k[1], snapshot)
			snapshots = append(snapshots, snapshot)
			meta = append(meta, pendingSave{key: k, savedRevision: savedRevision})
		}
		if len(snapshots) == 0 {
			continue
		}
		if err := c.store.saveRegionSnapshotsBatch(snapshots); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		c.mu.Lock()
		for _, m := range meta {
			delete(c.unsavedGen, m.key)
			if dirtyRevision, ok := c.dirty[m.key]; ok && dirtyRevision <= m.savedRevision {
				delete(c.dirty, m.key)
			}
		}
		evicted := c.evictIfNeededCollect()
		c.mu.Unlock()
		c.notifyEvicted(evicted)
	}
	return firstErr
}

// SaveAll synchronously persists every chunk currently in memory and ensures
// buffered region writes are synced to disk. Used at shutdown to guarantee no
// edit is lost.
func (c *Cache) SaveAll() error {
	if c.store == nil {
		return nil
	}
	firstErr := c.flushDirty()
	if err := c.store.Sync(); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

var (
	cacheCleanupMu    sync.RWMutex
	cacheCleanupHooks []func(*Cache)
)

// registerCacheCleanup registers a subsystem hook called by Cache.Close to
// purge per-cache state from package-level registries.
func registerCacheCleanup(fn func(*Cache)) {
	if fn == nil {
		return
	}
	cacheCleanupMu.Lock()
	cacheCleanupHooks = append(cacheCleanupHooks, fn)
	cacheCleanupMu.Unlock()
}

// Close releases per-cache subsystem state held in package-level registries so
// discarded Cache instances can be garbage collected. It is safe to call on a
// nil receiver or multiple times. Close does not close the underlying Store.
func (c *Cache) Close() {
	if c == nil {
		return
	}
	c.onChunkEvict.Store(nil)
	cacheCleanupMu.RLock()
	hooks := make([]func(*Cache), len(cacheCleanupHooks))
	copy(hooks, cacheCleanupHooks)
	cacheCleanupMu.RUnlock()
	for _, fn := range hooks {
		fn(c)
	}
}
