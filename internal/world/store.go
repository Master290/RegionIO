package world

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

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

// Store reads and writes chunks under a world directory's region/ folder,
// entities under entities/, and points of interest under poi/.
type Store struct {
	dir           string
	mu            sync.RWMutex
	regions       map[[2]int]*RegionFile
	entityRegions map[[2]int]*RegionFile
	poiRegions    map[[2]int]*RegionFile

	metaMu sync.Mutex
	meta   worldMetadata

	fallbackDir    string
	dimType        *DimensionType
	dimMu          sync.Mutex
	dimStores      map[string]*Store
	anvilDimStores map[string]*Store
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
	regionDir := filepath.Join(dir, "region")
	if err := mkdirAll(regionDir); err != nil {
		return nil, err
	}
	store := &Store{
		dir:           dir,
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

// regionFor returns the cached RegionFile for the chunk's region, opening it on
// first use. Caller is responsible for any higher-level locking; the RegionFile
// itself is goroutine-safe.
func (s *Store) regionFor(cx, cz int32) (*RegionFile, error) {
	rx, rz, _, _ := regionIndex(cx, cz)
	key := [2]int{rx, rz}
	s.mu.RLock()
	rf, ok := s.regions[key]
	s.mu.RUnlock()
	if ok {
		return rf, nil
	}
	rf, err := OpenRegion(filepath.Join(s.dir, "region"), rx, rz)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	// Another goroutine may have opened the same region concurrently.
	if existing, dup := s.regions[key]; dup {
		rf.Close()
		rf = existing
	} else {
		s.regions[key] = rf
	}
	s.mu.Unlock()
	return rf, nil
}

// entityRegionFor returns the cached Anvil entity RegionFile (`entities/r.<rx>.<rz>.mca`)
// for chunk (cx, cz). When create is false and the entity region file does not exist on
// disk, (nil, nil) is returned without creating an empty `entities/` directory, and the
// absence is cached so repeated loads/saves in the same region skip os.Stat.
func (s *Store) entityRegionFor(cx, cz int32, create bool) (*RegionFile, error) {
	rx, rz, _, _ := regionIndex(cx, cz)
	key := [2]int{rx, rz}
	s.mu.RLock()
	rf, ok := s.entityRegions[key]
	s.mu.RUnlock()
	if ok {
		if rf != nil || !create {
			return rf, nil
		}
	}
	entitiesDir := filepath.Join(s.dir, "entities")
	if !create {
		entPath := filepath.Join(entitiesDir, fmt.Sprintf("r.%d.%d.mca", rx, rz))
		if _, err := os.Stat(entPath); err != nil {
			if os.IsNotExist(err) {
				s.mu.Lock()
				if s.entityRegions == nil {
					s.entityRegions = make(map[[2]int]*RegionFile)
				}
				if _, exists := s.entityRegions[key]; !exists {
					s.entityRegions[key] = nil
				}
				s.mu.Unlock()
				return nil, nil
			}
			return nil, err
		}
	}
	rf, err := OpenRegion(entitiesDir, rx, rz)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.entityRegions == nil {
		s.entityRegions = make(map[[2]int]*RegionFile)
	}
	if existing, dup := s.entityRegions[key]; dup && existing != nil {
		rf.Close()
		rf = existing
	} else {
		s.entityRegions[key] = rf
	}
	s.mu.Unlock()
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
	rf, err := s.regionFor(cx, cz)
	if err != nil {
		return out, err
	}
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
	rf, err := s.regionFor(cx, cz)
	if err != nil {
		return nil, err
	}
	rawBuf := acquireCodecBuf()
	defer releaseCodecBuf(rawBuf)
	err = rf.readChunkInto(lx, lz, rawBuf)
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
	if entRF, entErr := s.entityRegionFor(cx, cz, false); entErr == nil && entRF != nil {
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

func (s *Store) writeEncodedChunk(cx, cz int32, raw []byte, falling []FallingBlockEntitySnapshot) error {
	rf, err := s.regionFor(cx, cz)
	if err != nil {
		return err
	}
	_, _, lx, lz := regionIndex(cx, cz)
	if err := rf.WriteChunk(lx, lz, raw); err != nil {
		return err
	}
	return s.saveChunkEntities(cx, cz, lx, lz, falling)
}

func (s *Store) saveChunkEntities(cx, cz int32, lx, lz int, falling []FallingBlockEntitySnapshot) error {
	hasFalling := len(falling) > 0
	entRF, err := s.entityRegionFor(cx, cz, hasFalling)
	if err != nil || entRF == nil {
		return err
	}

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

// Close releases all open region files. Called on shutdown.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	firstErr := s.closeDimensionStores()
	if err := s.closeAnvilDimensionStores(); err != nil && firstErr == nil {
		firstErr = err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rf := range s.regions {
		if rf == nil {
			continue
		}
		if err := rf.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	s.regions = nil
	for _, rf := range s.entityRegions {
		if rf == nil {
			continue
		}
		if err := rf.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	s.entityRegions = nil
	for _, rf := range s.poiRegions {
		if rf == nil {
			continue
		}
		if err := rf.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	s.poiRegions = nil
	return firstErr
}
