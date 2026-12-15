package world

import (
	"container/list"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"regionio/internal/nbt"
	"regionio/internal/registry"
)

// store.go is the persistence layer between the in-memory Chunk model and the
// on-disk Anvil region files. It converts a Chunk to/from vanilla's chunk NBT
// (26.1.2: flat root, per-section block_states/biomes, heightmaps, yPos) and
// routes the compressed NBT through RegionFile.
//
// The store keeps one RegionFile per region (32×32 chunks), opened lazily and
// cached for the process lifetime.

// dataVersion26 is the Minecraft world (NBT) DataVersion for 26.1.2, captured
// from versions/.../server.jar's version.json "world_version".
const dataVersion26 = 4790

// generatorVersion identifies the output of the current chunk generator. Every
// chunk we save carries it, and loading rejects any chunk stamped differently.
//
// BUMP THIS in any commit that changes what the generator produces.
//
// Without it a world directory silently pins whatever the generator did the
// first time it ran: chunkAt prefers the store over the generator, so the
// already-explored area around spawn keeps its old terrain and every later fix
// looks like it did nothing in exactly the place you are standing.
// Version 56: Generation parity at far coordinates (±1M, ±10M, ±29,999,984),
// extreme build heights (y = -64, y = 319), and edge/string seeds (0, negative
// int64 bounds, WorldOptions.parseSeed / String.hashCode UTF-16, 32-bit int
// narrowing in Mth.getSeed and WorldgenRandom seed mixers) (vanilla 26.1.2).
// Version 57: Mangrove swamp and cherry grove generation parity: UpwardsBranchingTrunkPlacer
// branch loop condition, per-step and end-of-branch foliage attachments, and
// can_grow_through in validTreePos; MangrovePropaguleBlock floor (clay) and hanging
// (mangrove_leaves) survival in would_survive and vegetation patches; BeehiveDecorator
// bee occupant block entity data and NBT persistence; surface water height refresh
// when top stone becomes fluid (vanilla 26.1.2).
// Version 58: Jungle, sparse jungle, and bamboo jungle generation parity:
// GiantTrunkPlacer / MegaJungleTrunkPlacer top-row log placement, MegaJungleFoliagePlacer
// doubleTrunk RNG draw order, ReplaceablePredicate and empty-fluid MatchingFluidsPredicate
// for patch_melon / patch_melon_sparse, and multi-hop leaf distance propagation across
// touching canopies and fallen trees (vanilla 26.1.2).
// Version 59: Pale garden and dark forest generation parity: MossyCarpetBlock.placeAt
// wall-side connections and bottom=false toppers via WorldGenRegion.getRandom()
// (minecraft:worldgen_region_random), TreeFeature decorator-before-updateLeaves order
// with StructureTemplate.updateShapeAtEdge boundary propagation, and StructureBlockEntity
// write-radius and overwrite cleanup (vanilla 26.1.2).
// Version 60: Savanna and badlands generation parity: cactus/cactus_flower/sugar_cane
// survival rules (26.1.2 tags, horizontal lava/solids, and liquid-above check
// including bubble_column), sequential eroded_badlands spire worldSurface updates
// for SteepMaterialCondition, SHAPE_CHECK_BLOCKS post-processing for mineshaft
// fences/torches, fillPillarDownOrChainUp chain support and direction continuation,
// and FallenTreeFeature updateShapeAtEdge propagation (vanilla 26.1.2).
// Version 61: Cold and mountain biome generation parity: 26.1.2 snow layer survival
// tags (#cannot_support_snow_layer / #support_override_snow_layer), leaf canopy snow
// and powder_snow/scaffolding exclusion in freeze_top_layer, IcebergFeature height vs
// underWaterHeight swap and RNG stream fix, DiskFeature markAboveForPostProcessing snow
// cleanup over ice_patch, and ±1-chunk write guards for icebergs/spikes/blue_ice
// (vanilla 26.1.2).
// Version 62: Warm/lukewarm ocean, swamp, and mushroom fields generation parity:
// CoralClawFeature upward segment after blocked sideways step, FossilFeature
// StructureTemplate RNG order for palette/BlockRotProcessor, SwampHutPiece
// SHAPE_CHECK_BLOCKS fence post-processing, and OceanRuinPieces per-chunk
// StructureTemplate rotation/waterlogging, chest step-4 LootTableSeed, and
// ProtoChunkTicks delay-0 block/fluid/falling-block physics (vanilla 26.1.2).
// Version 63: Cave biome (lush_caves, dripstone_caves, deep_dark) and ancient_city
// generation parity: jigsaw feature_pool_element source-chunk write-guard binding
// and sculk_patch/dripstone/vegetation dispatch, step-7 ancient_city deferral
// before underground_decoration, SculkPatchFeature collision-full-block substrate
// check, MultifaceBlock water-source fluid replacement/waterlogging, 26.1.2
// SmallDripleafBlock survival tags, BlockColumn position-aware state providers,
// UnderwaterMagmaFeature betweenClosedStream Z-Y-X order, Blocks::postProcessAbove
// bubble-column propagation for magma_block/soul_sand, and NoiseChunk$FlatCache
// quart-alignment in Aquifer.isDeepDarkRegion (vanilla 26.1.2).
// Version 64: Flower forest, meadow, old growth taiga, and old growth birch
// generation parity: BeehiveDecorator SPAWN_DIRECTIONS {EAST, SOUTH, WEST}
// candidate order before shufflePositions, TreeFeature.updateLeaves
// HashSet<BlockPos> relaxation with StructureTemplate.updateShapeAtEdge exterior
// LeavesBlock tick settlement, FallenTreeFeature.placeLogBlock
// markAboveForPostProcessing on stumps and fallen logs, and position-aware
// SampleStateAt forwarding in sampleOptionalStateProvider (vanilla 26.1.2).
// Version 65: Nether biome decoration parity (crimson_forest, warped_forest,
// basalt_deltas, soul_sand_valley): 5x5 FeatureSorter stage replay (2/4/7/9)
// over a 7x7 terrain window, exact BlockPos.withinManhattan order,
// count_on_every_layer, biased_to_bottom, block_match, single-string
// valid_blocks, dimension height/fast_lava springs, nether_fossil beard_thin
// and cross-chunk placement (vanilla 26.1.2).
// GeneratorVersion identifies the output of the current chunk generator. Every
// chunk we save carries it, and loading rejects any chunk stamped differently.
const GeneratorVersion = 65

const generatorVersion = GeneratorVersion

// GeneratorVersionTag is the NBT key holding GeneratorVersion. It is namespaced
// because it is ours, not part of the vanilla chunk format.
const GeneratorVersionTag = "RegionIOGeneratorVersion"

const generatorVersionTag = GeneratorVersionTag

// minYSection is the on-disk "yPos": the section index at MinY (-64 → -4),
// since sections are 16 blocks tall and the overworld is 24 sections from
// section index -4 to 19.
const minYSection = -4

// mkdirAll is a thin wrapper over os.MkdirAll kept here so the persistence
// layer reads as a self-contained unit.
func mkdirAll(path string) error { return os.MkdirAll(path, 0o755) }

// initBiomeNames initializes biomeNames and biomeIDByNameMap once from the
// immutable synced biome registry.
func initBiomeNames() {
	biomeNamesOnce.Do(func() {
		for _, reg := range registry.Synced() {
			if reg.Name == "minecraft:worldgen/biome" {
				biomeNames = reg.Entries
				biomeIDByNameMap = make(map[string]uint16, len(reg.Entries))
				for i, name := range reg.Entries {
					biomeIDByNameMap[name] = uint16(i)
				}
				break
			}
		}
	})
}

// biomeNameByID resolves a numeric biome ID back to its registry name. Returns
// "minecraft:plains" as a safe fallback for unknown IDs.
func biomeNameByID(id uint16) string {
	initBiomeNames()
	if int(id) < len(biomeNames) {
		return biomeNames[id]
	}
	return "minecraft:plains"
}

var (
	biomeNamesOnce sync.Once
	// biomeNames is the synced biome registry's entry list, resolved once: the
	// registry is immutable after init, and this runs per palette entry on every
	// chunk save and per biome probe throughout worldgen.
	biomeNames []string
	// biomeIDByNameMap is the direct reverse index of biomeNames for O(1)
	// zero-alloc byte-slice lookups during chunk decoding.
	biomeIDByNameMap map[string]uint16
)

// biomeIDByName is the reverse of biomeNameByID for decoding on-disk chunk NBT.
func biomeIDByName(name string) uint16 {
	initBiomeNames()
	if id, ok := biomeIDByNameMap[name]; ok {
		return id
	}
	return BiomePlains
}

// defaultMaxOpenRegions bounds the total number of simultaneously open Anvil
// .mca file descriptors shared across a root Store and all of its dimension /
// entity / POI sub-stores.
const defaultMaxOpenRegions = 192

// maxMissingRegionCache caps negative os.Stat cache entries for absent
// entities/ and poi/ region files so unbounded exploration cannot leak memory.
const maxMissingRegionCache = 4096

const (
	regionKindChunk uint8 = iota
	regionKindEntity
	regionKindPOI
)

type regionPoolKey struct {
	store *Store
	kind  uint8
	rx    int
	rz    int
}

type regionPoolEntry struct {
	key     regionPoolKey
	rf      *RegionFile
	refs    int
	elem    *list.Element
	evicted bool
}

// regionPool manages a shared refcounted LRU of open Anvil RegionFiles across
// a Store hierarchy (root + dimension + entity/POI sub-stores) so total open
// file descriptors stay bounded without ever closing an in-use handle.
type regionPool struct {
	mu         sync.Mutex
	maxOpen    int
	syncWrites atomic.Bool
	entries    map[regionPoolKey]*regionPoolEntry
	order      *list.List // MRU front -> LRU back
}

func newRegionPool(maxOpen int) *regionPool {
	if maxOpen <= 0 {
		maxOpen = defaultMaxOpenRegions
	}
	p := &regionPool{
		maxOpen: maxOpen,
		entries: make(map[regionPoolKey]*regionPoolEntry),
		order:   list.New(),
	}
	p.syncWrites.Store(true)
	return p
}

func (p *regionPool) setMaxOpen(maxOpen int) {
	if maxOpen <= 0 {
		maxOpen = defaultMaxOpenRegions
	}
	p.mu.Lock()
	p.maxOpen = maxOpen
	toClose := p.evictOverflowLocked()
	p.mu.Unlock()
	for _, rf := range toClose {
		_ = rf.Close()
	}
}

func (p *regionPool) openCount() int {
	p.mu.Lock()
	n := len(p.entries)
	p.mu.Unlock()
	return n
}

func (p *regionPool) setSyncWrites(enabled bool) {
	p.syncWrites.Store(enabled)
	p.mu.Lock()
	pinned := make([]*regionPoolEntry, 0, len(p.entries))
	for _, e := range p.entries {
		e.refs++
		pinned = append(pinned, e)
	}
	p.mu.Unlock()
	for _, e := range pinned {
		e.rf.SetSyncWrites(enabled)
		p.releaseEntry(e)
	}
}

func (p *regionPool) syncAll() error {
	p.mu.Lock()
	pinned := make([]*regionPoolEntry, 0, len(p.entries))
	for _, e := range p.entries {
		e.refs++
		pinned = append(pinned, e)
	}
	p.mu.Unlock()
	var firstErr error
	for _, e := range pinned {
		if err := e.rf.Sync(); err != nil && firstErr == nil {
			firstErr = err
		}
		p.releaseEntry(e)
	}
	return firstErr
}

func (p *regionPool) getPinned(key regionPoolKey) (*RegionFile, func()) {
	p.mu.Lock()
	e, ok := p.entries[key]
	if !ok {
		p.mu.Unlock()
		return nil, nil
	}
	e.refs++
	p.order.MoveToFront(e.elem)
	p.mu.Unlock()
	return e.rf, func() { p.releaseEntry(e) }
}

func (p *regionPool) insertOrGetPinned(key regionPoolKey, rf *RegionFile) (*RegionFile, func()) {
	p.mu.Lock()
	if existing, dup := p.entries[key]; dup {
		existing.refs++
		p.order.MoveToFront(existing.elem)
		p.mu.Unlock()
		_ = rf.Close()
		return existing.rf, func() { p.releaseEntry(existing) }
	}
	e := &regionPoolEntry{
		key:  key,
		rf:   rf,
		refs: 1,
	}
	e.elem = p.order.PushFront(e)
	p.entries[key] = e
	key.store.setMirrorRegion(key.kind, [2]int{key.rx, key.rz}, rf)
	toClose := p.evictOverflowLocked()
	p.mu.Unlock()
	for _, oldRF := range toClose {
		_ = oldRF.Close()
	}
	return e.rf, func() { p.releaseEntry(e) }
}

func (p *regionPool) releaseEntry(e *regionPoolEntry) {
	if e == nil {
		return
	}
	var toClose []*RegionFile
	p.mu.Lock()
	e.refs--
	if e.refs <= 0 {
		e.refs = 0
		if e.evicted {
			toClose = append(toClose, e.rf)
		} else if len(p.entries) > p.maxOpen {
			toClose = p.evictOverflowLocked()
		}
	}
	p.mu.Unlock()
	for _, rf := range toClose {
		_ = rf.Close()
	}
}

// evictOverflowLocked removes the coldest unpinned entries while len > maxOpen.
// Caller holds p.mu. Returned RegionFiles must be closed outside p.mu.
func (p *regionPool) evictOverflowLocked() []*RegionFile {
	if len(p.entries) <= p.maxOpen {
		return nil
	}
	var toClose []*RegionFile
	for el := p.order.Back(); el != nil && len(p.entries) > p.maxOpen; {
		prev := el.Prev()
		e := el.Value.(*regionPoolEntry)
		if e.refs == 0 {
			p.order.Remove(el)
			delete(p.entries, e.key)
			e.evicted = true
			e.key.store.deleteMirrorRegion(e.key.kind, [2]int{e.key.rx, e.key.rz}, e.rf)
			toClose = append(toClose, e.rf)
		}
		el = prev
	}
	return toClose
}

// closeStore detaches all open RegionFiles owned by s from the pool and closes
// every unpinned handle (pinned handles close upon final release).
func (p *regionPool) closeStore(s *Store) error {
	if p == nil || s == nil {
		return nil
	}
	var toClose []*RegionFile
	p.mu.Lock()
	for k, e := range p.entries {
		if k.store != s {
			continue
		}
		p.order.Remove(e.elem)
		delete(p.entries, k)
		e.evicted = true
		if e.refs == 0 {
			toClose = append(toClose, e.rf)
		}
	}
	p.mu.Unlock()
	var firstErr error
	for _, rf := range toClose {
		if err := rf.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Store reads and writes chunks under a world directory's region/ folder,
// entities under entities/, and points of interest under poi/.
type Store struct {
	dir                  string
	mu                   sync.RWMutex
	pool                 *regionPool
	regions              map[[2]int]*RegionFile
	entityRegions        map[[2]int]*RegionFile
	poiRegions           map[[2]int]*RegionFile
	missingEntityRegions map[[2]int]struct{}
	missingPOIRegions    map[[2]int]struct{}

	metaMu sync.Mutex
	meta   worldMetadata

	fallbackDir    string
	dimType        *DimensionType
	dimMu          sync.Mutex
	dimStores      map[string]*Store
	anvilDimStores map[string]*Store
}

func (s *Store) ensurePool() *regionPool {
	s.mu.RLock()
	p := s.pool
	s.mu.RUnlock()
	if p != nil {
		return p
	}
	s.mu.Lock()
	if s.pool == nil {
		s.pool = newRegionPool(defaultMaxOpenRegions)
	}
	p = s.pool
	s.mu.Unlock()
	return p
}

func (s *Store) setMirrorRegion(kind uint8, key [2]int, rf *RegionFile) {
	s.mu.Lock()
	switch kind {
	case regionKindChunk:
		if s.regions == nil {
			s.regions = make(map[[2]int]*RegionFile)
		}
		s.regions[key] = rf
	case regionKindEntity:
		if s.entityRegions == nil {
			s.entityRegions = make(map[[2]int]*RegionFile)
		}
		s.entityRegions[key] = rf
		delete(s.missingEntityRegions, key)
	case regionKindPOI:
		if s.poiRegions == nil {
			s.poiRegions = make(map[[2]int]*RegionFile)
		}
		s.poiRegions[key] = rf
		delete(s.missingPOIRegions, key)
	}
	s.mu.Unlock()
}

func (s *Store) deleteMirrorRegion(kind uint8, key [2]int, rf *RegionFile) {
	s.mu.Lock()
	switch kind {
	case regionKindChunk:
		if s.regions[key] == rf {
			delete(s.regions, key)
		}
	case regionKindEntity:
		if s.entityRegions[key] == rf {
			delete(s.entityRegions, key)
		}
	case regionKindPOI:
		if s.poiRegions[key] == rf {
			delete(s.poiRegions, key)
		}
	}
	s.mu.Unlock()
}

// SetMaxOpenRegions configures the shared LRU file-descriptor cap across this
// Store and all of its dimension/entity/POI sub-stores. Passing n <= 0 resets
// to defaultMaxOpenRegions.
func (s *Store) SetMaxOpenRegions(n int) {
	if s == nil {
		return
	}
	s.ensurePool().setMaxOpen(n)
}

// OpenRegionCount returns the number of currently open .mca file descriptors
// held in this Store's shared LRU pool.
func (s *Store) OpenRegionCount() int {
	if s == nil {
		return 0
	}
	return s.ensurePool().openCount()
}

// SetSyncChunkWrites configures whether Anvil chunk/entity/POI writes call
// fsync synchronously. Propagates across all open and future dimension stores
// sharing this Store's pool.
func (s *Store) SetSyncChunkWrites(enabled bool) {
	if s == nil {
		return
	}
	s.ensurePool().setSyncWrites(enabled)
}

// SyncChunkWrites reports whether synchronous fsync is enabled on this Store.
func (s *Store) SyncChunkWrites() bool {
	if s == nil {
		return false
	}
	return s.ensurePool().syncWrites.Load()
}

// Sync flushes all open RegionFiles in this Store's shared pool to disk and
// releases deferred copy-on-write sector reservations.
func (s *Store) Sync() error {
	if s == nil {
		return nil
	}
	return s.ensurePool().syncAll()
}

const worldMetadataFile = "regionio-world.json"

type worldMetadata struct {
	Format int   `json:"format"`
	Seed   int64 `json:"seed"`
	// GameTime and DayTime persist the world clock. A file written before they
	// existed simply lacks them, and the world resumes at dawn as it used to.
	GameTime int64 `json:"gameTime"`
	DayTime  int64 `json:"dayTime"`
}

// NewStore opens (or creates) the world directory at dir, ensuring region/
// exists. Chunks are loaded/saved relative to dir/region.
func NewStore(dir string) (*Store, error) {
	return newStore(dir, nil)
}

// NewStoreForSeed opens a persistent world and records its generation seed.
// Reopening the same directory with another seed is rejected to prevent seams
// between previously stored chunks and newly generated terrain.
func NewStoreForSeed(dir string, seed int64) (*Store, error) {
	return newStore(dir, &seed)
}

func newStore(dir string, seed *int64) (*Store, error) {
	return newStoreWithPool(dir, seed, newRegionPool(defaultMaxOpenRegions))
}

func newStoreWithPool(dir string, seed *int64, pool *regionPool) (*Store, error) {
	regionDir := filepath.Join(dir, "region")
	if err := mkdirAll(regionDir); err != nil {
		return nil, err
	}
	if pool == nil {
		pool = newRegionPool(defaultMaxOpenRegions)
	}
	store := &Store{
		dir:           dir,
		pool:          pool,
		regions:       make(map[[2]int]*RegionFile),
		entityRegions: make(map[[2]int]*RegionFile),
		poiRegions:    make(map[[2]int]*RegionFile),
	}
	if seed != nil {
		meta, err := validateWorldMetadata(dir, *seed)
		if err != nil {
			return nil, err
		}
		store.meta = meta
	}
	return store, nil
}

// WorldTime returns the clock stored with the world. It is zero for a world
// opened without a seed (which skips the metadata file) or written before the
// clock was persisted.
func (s *Store) WorldTime() (gameTime, dayTime int64) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	return s.meta.GameTime, s.meta.DayTime
}

// SaveWorldTime rewrites the metadata file with a new clock. It is a no-op for
// a world with no metadata file, which has no seed to write back.
func (s *Store) SaveWorldTime(gameTime, dayTime int64) error {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if s.meta.Format == 0 {
		return nil
	}
	if s.meta.GameTime == gameTime && s.meta.DayTime == dayTime {
		return nil
	}
	meta := s.meta
	meta.GameTime, meta.DayTime = gameTime, dayTime
	if err := writeWorldMetadata(s.dir, meta); err != nil {
		return err
	}
	s.meta = meta
	return nil
}

func validateWorldMetadata(dir string, seed int64) (worldMetadata, error) {
	path := filepath.Join(dir, worldMetadataFile)
	raw, err := os.ReadFile(path)
	if err == nil {
		var meta worldMetadata
		if err := json.Unmarshal(raw, &meta); err != nil {
			return worldMetadata{}, fmt.Errorf("world: decode %s: %w", path, err)
		}
		if meta.Format != 1 {
			return worldMetadata{}, fmt.Errorf("world: unsupported metadata format %d", meta.Format)
		}
		if meta.Seed != seed {
			return worldMetadata{}, fmt.Errorf("world: seed mismatch for %s: stored %d, configured %d", dir, meta.Seed, seed)
		}
		return meta, nil
	}
	if !os.IsNotExist(err) {
		return worldMetadata{}, err
	}
	meta := worldMetadata{Format: 1, Seed: seed}
	return meta, writeWorldMetadata(dir, meta)
}

// writeWorldMetadata replaces the metadata file atomically: write a temporary
// beside it, fsync, then rename over the original.
func writeWorldMetadata(dir string, meta worldMetadata) error {
	path := filepath.Join(dir, worldMetadataFile)
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(dir, ".regionio-world-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// acquireRegion returns a refcounted RegionFile for chunk (cx, cz)'s region
// along with a release function that MUST be called when I/O completes so the
// shared LRU pool can safely evict cold file descriptors.
func (s *Store) acquireRegion(cx, cz int32) (*RegionFile, func(), error) {
	rx, rz, _, _ := regionIndex(cx, cz)
	p := s.ensurePool()
	pk := regionPoolKey{store: s, kind: regionKindChunk, rx: rx, rz: rz}
	if rf, rel := p.getPinned(pk); rf != nil {
		return rf, rel, nil
	}
	rf, err := OpenRegion(filepath.Join(s.dir, "region"), rx, rz)
	if err != nil {
		return nil, nil, err
	}
	rf.SetSyncWrites(p.syncWrites.Load())
	rf, rel := p.insertOrGetPinned(pk, rf)
	return rf, rel, nil
}

// regionFor returns the cached RegionFile for the chunk's region, opening it on
// first use. Prefer acquireRegion inside Store so the handle stays pinned for
// the duration of the operation.
func (s *Store) regionFor(cx, cz int32) (*RegionFile, error) {
	rf, rel, err := s.acquireRegion(cx, cz)
	if err != nil {
		return nil, err
	}
	rel()
	return rf, nil
}

// acquireEntityRegion returns a refcounted Anvil entity RegionFile
// (`entities/r.<rx>.<rz>.mca`) for chunk (cx, cz). When create is false and
// the file does not exist on disk, (nil, noop, nil) is returned without
// creating an empty `entities/` directory.
func (s *Store) acquireEntityRegion(cx, cz int32, create bool) (*RegionFile, func(), error) {
	rx, rz, _, _ := regionIndex(cx, cz)
	p := s.ensurePool()
	pk := regionPoolKey{store: s, kind: regionKindEntity, rx: rx, rz: rz}
	if rf, rel := p.getPinned(pk); rf != nil {
		return rf, rel, nil
	}
	key := [2]int{rx, rz}
	if !create {
		s.mu.RLock()
		_, missing := s.missingEntityRegions[key]
		s.mu.RUnlock()
		if missing {
			return nil, func() {}, nil
		}
	}
	entitiesDir := filepath.Join(s.dir, "entities")
	if !create {
		entPath := filepath.Join(entitiesDir, fmt.Sprintf("r.%d.%d.mca", rx, rz))
		if _, err := os.Stat(entPath); err != nil {
			if os.IsNotExist(err) {
				s.mu.Lock()
				if s.missingEntityRegions == nil || len(s.missingEntityRegions) >= maxMissingRegionCache {
					s.missingEntityRegions = make(map[[2]int]struct{})
				}
				s.missingEntityRegions[key] = struct{}{}
				s.mu.Unlock()
				return nil, func() {}, nil
			}
			return nil, nil, err
		}
	}
	rf, err := OpenRegion(entitiesDir, rx, rz)
	if err != nil {
		return nil, nil, err
	}
	rf.SetSyncWrites(p.syncWrites.Load())
	rf, rel := p.insertOrGetPinned(pk, rf)
	return rf, rel, nil
}

func (s *Store) entityRegionFor(cx, cz int32, create bool) (*RegionFile, error) {
	rf, rel, err := s.acquireEntityRegion(cx, cz, create)
	if err != nil || rf == nil {
		return rf, err
	}
	rel()
	return rf, nil
}

// LoadChunk reads and decodes the chunk at (cx, cz). It returns ErrChunkNotFound
// when the chunk is not stored.
func (s *Store) LoadChunk(cx, cz int32) (*Chunk, error) {
	return s.loadChunk(cx, cz, true)
}

// LoadVanillaChunk reads an official-server chunk without requiring RegionIO's
// generator stamp. It exists for parity tooling; runtime world loading must use
// LoadChunk so stale RegionIO terrain still regenerates.
func (s *Store) LoadVanillaChunk(cx, cz int32) (*Chunk, error) {
	return s.loadChunk(cx, cz, false)
}

// LoadVanillaHeightmaps reads the three packed heightmaps directly from an
// official chunk. Unlike Chunk.ParityHeightmaps this does not recompute them
// with RegionIO predicates, so parity reports remain independent.
func (s *Store) LoadVanillaHeightmaps(cx, cz int32) ([3][256]int16, error) {
	var out [3][256]int16
	rx, rz, lx, lz := regionIndex(cx, cz)
	rf, release, err := s.acquireRegion(cx, cz)
	if err != nil {
		return out, err
	}
	defer release()
	rawBuf := acquireCodecBuf()
	defer releaseCodecBuf(rawBuf)
	if err := rf.readChunkInto(lx, lz, rawBuf); err != nil {
		return out, err
	}
	_, tag, err := nbt.UnmarshalNamed(rawBuf.Bytes())
	if err != nil {
		return out, err
	}
	root, ok := tag.(*nbt.Compound)
	if !ok {
		return out, errors.New("world: vanilla chunk root is not a compound")
	}
	if int32(nbtAsInt(root, "xPos")) != int32(rx*32+lx) || int32(nbtAsInt(root, "zPos")) != int32(rz*32+lz) {
		return out, errors.New("world: vanilla heightmap chunk coordinates mismatch")
	}
	heightmaps, ok := root.Get("Heightmaps")
	if !ok {
		return out, errors.New("world: vanilla chunk missing Heightmaps")
	}
	compound, ok := heightmaps.(*nbt.Compound)
	if !ok {
		return out, errors.New("world: vanilla Heightmaps is not a compound")
	}
	minY := MinY
	if s.dimType != nil {
		minY = int(s.dimType.MinY)
	}
	for kind, name := range []string{"WORLD_SURFACE", "MOTION_BLOCKING", "MOTION_BLOCKING_NO_LEAVES"} {
		tag, ok := compound.Get(name)
		if !ok {
			return out, fmt.Errorf("world: vanilla Heightmaps missing %s", name)
		}
		longs, ok := tag.(nbt.LongArray)
		if !ok || len(longs) != 37 {
			return out, fmt.Errorf("world: vanilla heightmap %s has invalid length", name)
		}
		for index := 0; index < 256; index++ {
			longIndex := index / 7
			bitOffset := uint((index % 7) * 9)
			value := (uint64(longs[longIndex]) >> bitOffset) & 0x1ff
			out[kind][index] = int16(minY + int(value) - 1)
		}
	}
	return out, nil
}

func (s *Store) loadChunk(cx, cz int32, requireGeneratorVersion bool) (*Chunk, error) {
	rx, rz, lx, lz := regionIndex(cx, cz)
	rf, release, err := s.acquireRegion(cx, cz)
	if err != nil {
		return nil, err
	}
	rawBuf := acquireCodecBuf()
	defer releaseCodecBuf(rawBuf)
	err = rf.readChunkInto(lx, lz, rawBuf)
	release()
	if errors.Is(err, ErrChunkNotFound) && s.fallbackDir != "" {
		fbDir := filepath.Join(s.fallbackDir, "region")
		fbPath := filepath.Join(fbDir, fmt.Sprintf("r.%d.%d.mca", rx, rz))
		if _, statErr := os.Stat(fbPath); statErr == nil {
			if fbRF, fbErr := OpenRegion(fbDir, rx, rz); fbErr == nil {
				rawBuf.Reset()
				err = fbRF.readChunkInto(lx, lz, rawBuf)
				fbRF.Close()
			}
		}
	}
	if err != nil {
		return nil, err
	}
	raw := rawBuf.Bytes()
	ch, err := decodeChunkNBTBytes(raw, rx, rz, lx, lz, requireGeneratorVersion)
	if errors.Is(err, errFallbackToTree) {
		_, tag, decErr := nbt.UnmarshalNamed(raw)
		if decErr != nil {
			return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", cx, cz, decErr)
		}
		root, ok := tag.(*nbt.Compound)
		if !ok {
			return nil, fmt.Errorf("world: chunk (%d,%d) root is not a compound", cx, cz)
		}
		ch, err = nbtToChunkVersioned(root, rx, rz, lx, lz, requireGeneratorVersion)
	}
	if err != nil {
		return nil, err
	}
	if s.dimType != nil {
		if int(s.dimType.MinY) != MinY || int(s.dimType.Height) != WorldHeight {
			ch.customBounds = true
			ch.dimMinY = int(s.dimType.MinY)
			ch.dimHeight = int(s.dimType.Height)
		}
		ch.noSkylight = !s.dimType.HasSkylight
	}
	if entRF, releaseEnt, entErr := s.acquireEntityRegion(cx, cz, false); entErr == nil && entRF != nil {
		entBuf := acquireCodecBuf()
		if readErr := entRF.readChunkInto(lx, lz, entBuf); readErr == nil {
			if _, entTag, decErr := nbt.UnmarshalNamed(entBuf.Bytes()); decErr == nil {
				if entRoot, ok := entTag.(*nbt.Compound); ok && entRoot != nil {
					if listTag, hasList := entRoot.Get("Entities"); hasList {
						if list, ok := listTag.(nbt.List); ok {
							ch.persistedFallingBlocks = DecodeFallingBlocksNBT(list)
						}
					}
				}
			}
		}
		releaseEnt()
		releaseCodecBuf(entBuf)
	}
	return ch, nil
}

// SaveChunk encodes the chunk and writes it to its region file.
func (s *Store) SaveChunk(c *Chunk) error {
	bp := acquireChunkEncodeBuf()
	defer releaseChunkEncodeBuf(bp)

	c.mu.RLock()
	cx, cz := c.X, c.Z
	raw := appendChunkNBT((*bp)[:0], c)
	var falling []FallingBlockEntitySnapshot
	if len(c.persistedFallingBlocks) > 0 {
		falling = make([]FallingBlockEntitySnapshot, len(c.persistedFallingBlocks))
		for i, fb := range c.persistedFallingBlocks {
			falling[i] = fb.clone()
		}
	}
	c.mu.RUnlock()

	*bp = raw
	return s.writeEncodedChunk(cx, cz, raw, falling)
}

// saveSnapshot writes a detached chunk snapshot without copying it again.
func (s *Store) saveSnapshot(c *Chunk) error {
	bp := acquireChunkEncodeBuf()
	defer releaseChunkEncodeBuf(bp)

	raw := appendChunkNBT((*bp)[:0], c)
	*bp = raw
	return s.writeEncodedChunk(c.X, c.Z, raw, c.persistedFallingBlocks)
}

// saveRegionSnapshotsBatch writes a slice of detached chunk snapshots belonging
// to the same region (rx, rz) in a single batched RegionFile write (at most 2
// fsyncs for the entire region when SyncChunkWrites is true), then persists any
// falling-block entities for those chunks in one batched entity region write.
func (s *Store) saveRegionSnapshotsBatch(snapshots []*Chunk) error {
	if len(snapshots) == 0 {
		return nil
	}
	if len(snapshots) == 1 {
		return s.saveSnapshot(snapshots[0])
	}

	bufs := make([]*[]byte, len(snapshots))
	writes := make([]RegionChunkWrite, len(snapshots))
	defer func() {
		for _, bp := range bufs {
			if bp != nil {
				releaseChunkEncodeBuf(bp)
			}
		}
	}()
	for i, c := range snapshots {
		bp := acquireChunkEncodeBuf()
		raw := appendChunkNBT((*bp)[:0], c)
		*bp = raw
		bufs[i] = bp
		_, _, lx, lz := regionIndex(c.X, c.Z)
		writes[i] = RegionChunkWrite{LocalX: lx, LocalZ: lz, NBT: raw}
	}

	first := snapshots[0]
	rf, release, err := s.acquireRegion(first.X, first.Z)
	if err != nil {
		return err
	}
	err = rf.WriteChunksBatch(writes)
	release()
	if err != nil {
		return err
	}

	return s.saveRegionEntitiesBatch(snapshots)
}

func (s *Store) saveRegionEntitiesBatch(snapshots []*Chunk) error {
	hasAnyFalling := false
	for _, c := range snapshots {
		if len(c.persistedFallingBlocks) > 0 {
			hasAnyFalling = true
			break
		}
	}
	first := snapshots[0]
	entRF, releaseEnt, err := s.acquireEntityRegion(first.X, first.Z, hasAnyFalling)
	if err != nil || entRF == nil {
		return err
	}
	defer releaseEnt()

	var entWrites []RegionChunkWrite
	entBuf := acquireCodecBuf()
	defer releaseCodecBuf(entBuf)
	for _, c := range snapshots {
		_, _, lx, lz := regionIndex(c.X, c.Z)
		hasFalling := len(c.persistedFallingBlocks) > 0
		var preserved []nbt.Tag
		hadStoredChunk := false
		entBuf.Reset()
		if readErr := entRF.readChunkInto(lx, lz, entBuf); readErr == nil {
			hadStoredChunk = true
			if _, entTag, decErr := nbt.UnmarshalNamed(entBuf.Bytes()); decErr == nil {
				if entRoot, ok := entTag.(*nbt.Compound); ok && entRoot != nil {
					if listTag, hasList := entRoot.Get("Entities"); hasList {
						if list, ok := listTag.(nbt.List); ok {
							for _, elem := range list.Elems {
								comp, ok := elem.(*nbt.Compound)
								if !ok || comp == nil {
									continue
								}
								if _, isFB := DecodeFallingBlockEntityNBT(comp); !isFB {
									preserved = append(preserved, comp)
								}
							}
						}
					}
				}
			}
		}
		if !hasFalling && !hadStoredChunk {
			continue
		}
		allElems := make([]nbt.Tag, 0, len(preserved)+len(c.persistedFallingBlocks))
		allElems = append(allElems, preserved...)
		for _, fb := range c.persistedFallingBlocks {
			allElems = append(allElems, EncodeFallingBlockEntityNBT(fb))
		}
		elemID := byte(nbt.TagEnd)
		if len(allElems) > 0 {
			elemID = nbt.TagCompound
		}
		entRoot := nbt.NewCompound().
			Set("DataVersion", nbt.Int(dataVersion26)).
			Set("Position", nbt.IntArray{c.X, c.Z}).
			Set("Entities", nbt.List{ElemID: elemID, Elems: allElems})
		entWrites = append(entWrites, RegionChunkWrite{
			LocalX: lx,
			LocalZ: lz,
			NBT:    nbt.MarshalNamed("", entRoot),
		})
	}
	if len(entWrites) == 0 {
		return nil
	}
	return entRF.WriteChunksBatch(entWrites)
}

func (s *Store) writeEncodedChunk(cx, cz int32, raw []byte, falling []FallingBlockEntitySnapshot) error {
	rf, release, err := s.acquireRegion(cx, cz)
	if err != nil {
		return err
	}
	_, _, lx, lz := regionIndex(cx, cz)
	err = rf.WriteChunk(lx, lz, raw)
	release()
	if err != nil {
		return err
	}
	return s.saveChunkEntities(cx, cz, lx, lz, falling)
}

func (s *Store) saveChunkEntities(cx, cz int32, lx, lz int, falling []FallingBlockEntitySnapshot) error {
	hasFalling := len(falling) > 0
	entRF, releaseEnt, err := s.acquireEntityRegion(cx, cz, hasFalling)
	if err != nil || entRF == nil {
		return err
	}
	defer releaseEnt()

	var preserved []nbt.Tag
	hadStoredChunk := false
	entBuf := acquireCodecBuf()
	if readErr := entRF.readChunkInto(lx, lz, entBuf); readErr == nil {
		hadStoredChunk = true
		if _, entTag, decErr := nbt.UnmarshalNamed(entBuf.Bytes()); decErr == nil {
			if entRoot, ok := entTag.(*nbt.Compound); ok && entRoot != nil {
				if listTag, hasList := entRoot.Get("Entities"); hasList {
					if list, ok := listTag.(nbt.List); ok {
						for _, elem := range list.Elems {
							comp, ok := elem.(*nbt.Compound)
							if !ok || comp == nil {
								continue
							}
							if _, isFB := DecodeFallingBlockEntityNBT(comp); !isFB {
								preserved = append(preserved, comp)
							}
						}
					}
				}
			}
		}
	}
	releaseCodecBuf(entBuf)
	if !hasFalling && !hadStoredChunk {
		return nil
	}

	allElems := make([]nbt.Tag, 0, len(preserved)+len(falling))
	allElems = append(allElems, preserved...)
	for _, fb := range falling {
		allElems = append(allElems, EncodeFallingBlockEntityNBT(fb))
	}
	elemID := byte(nbt.TagEnd)
	if len(allElems) > 0 {
		elemID = nbt.TagCompound
	}
	entRoot := nbt.NewCompound().
		Set("DataVersion", nbt.Int(dataVersion26)).
		Set("Position", nbt.IntArray{cx, cz}).
		Set("Entities", nbt.List{ElemID: elemID, Elems: allElems})
	return entRF.WriteChunk(lx, lz, nbt.MarshalNamed("", entRoot))
}

// Close flushes and releases all open region files owned by this Store and its
// dimension sub-stores. Called on shutdown.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	firstErr := s.closeDimensionStores()
	if err := s.closeAnvilDimensionStores(); err != nil && firstErr == nil {
		firstErr = err
	}
	s.mu.Lock()
	p := s.pool
	s.regions = nil
	s.entityRegions = nil
	s.poiRegions = nil
	s.missingEntityRegions = nil
	s.missingPOIRegions = nil
	s.mu.Unlock()
	if p != nil {
		if err := p.closeStore(s); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
