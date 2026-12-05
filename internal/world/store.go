package world

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
const generatorVersion = 65

// generatorVersionTag is the NBT key holding generatorVersion. It is namespaced
// because it is ours, not part of the vanilla chunk format.
const generatorVersionTag = "RegionIOGeneratorVersion"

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

// Store reads and writes chunks under a world directory's region/ folder.
type Store struct {
	dir           string
	mu            sync.RWMutex
	regions       map[[2]int]*RegionFile
	entityRegions map[[2]int]*RegionFile

	metaMu sync.Mutex
	meta   worldMetadata

	fallbackDir string
	dimType     *DimensionType
	dimMu       sync.Mutex
	dimStores   map[string]*Store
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
	return firstErr
}

// chunkToNBT builds the on-disk NBT for a chunk. The wire Encode() format is
// not reusable here: disk uses named palettes and per-section biomes.
//
// The layout is vanilla Anvil, flat at the root. It used to nest everything
// under a "Level" compound, which is where chunk data lived until 1.18 and
// where SerializableChunkData has not looked since — so nothing outside this
// package could read our region files, and we could not read a world the
// official server generated. That last part is what the surface-height parity
// capture needs.
//
// The returned tree owns all of its data: light arrays are copied out of the
// chunk. The save path, which marshals a private snapshot immediately, uses
// chunkToNBTAliased to skip those copies.
func chunkToNBT(c *Chunk) *nbt.Compound { return buildChunkNBT(c, false) }

// chunkToNBTAliased is chunkToNBT for a detached snapshot that is marshaled
// straight away: the light arrays are referenced rather than copied, so the
// result must not outlive, or be mutated alongside, the snapshot.
func chunkToNBTAliased(c *Chunk) *nbt.Compound { return buildChunkNBT(c, true) }

func buildChunkNBT(c *Chunk, aliasLight bool) *nbt.Compound {
	startSec, endSec := c.sectionBounds()
	yPos := int32(startSec + minYSection)
	root := nbt.NewCompound().
		Set("DataVersion", nbt.Int(dataVersion26)).
		Set(generatorVersionTag, nbt.Int(generatorVersion)).
		Set("xPos", nbt.Int(c.X)).
		Set("zPos", nbt.Int(c.Z)).
		Set("yPos", nbt.Int(yPos)).
		Set("Status", nbt.String("minecraft:full")).
		Set("LastUpdate", nbt.Long(0)).
		Set("InhabitedTime", nbt.Long(0))
	if c.lightReady {
		root.Set("isLightOn", nbt.Byte(1))
	}

	// Sections: one compound per vertical section, including empty ones so the
	// section Y range is contiguous (vanilla expects all sections present for
	// the full height, though absent sections are tolerated as air).
	enc := acquireSectionEncoder()
	defer enc.release()
	enc.aliasLight = aliasLight
	sections := nbt.List{ElemID: nbt.TagCompound, Elems: make([]nbt.Tag, 0, max(endSec-startSec, 0))}
	for si := startSec; si < endSec; si++ {
		sections.Elems = append(sections.Elems, enc.section(c, si))
	}
	root.Set("sections", sections)

	root.Set("Heightmaps", buildHeightmaps(c))
	// Required-but-empty fields so vanilla loads the chunk without complaints.
	root.Set("block_entities", structureBlockEntitiesToNBT(c))
	root.Set("structures", structuresToNBT(c))
	var blockTickEntries, fluidTickEntries []ScheduledBlockTickEntry
	for _, e := range c.persistedTicks {
		if e.Kind == UpdateFluid {
			fluidTickEntries = append(fluidTickEntries, e)
		} else {
			blockTickEntries = append(blockTickEntries, e)
		}
	}
	root.Set("block_ticks", EncodeScheduledBlockTicksNBT(blockTickEntries))
	root.Set("fluid_ticks", EncodeScheduledBlockTicksNBT(fluidTickEntries))

	return root
}

// sectionEncoder holds the reusable working state for turning sections into
// NBT: palette discovery tables (so no per-section map or slice is allocated).
//
// blockIdx maps any uint16 block-state ID to (paletteIndex + 1), 0 meaning not
// yet seen in the current section. Only the entries recorded in
// palette[:paletteLen] are cleared afterwards, which avoids a 128 KiB clear per
// section.
type sectionEncoder struct {
	blockIdx [65536]uint16
	palette  [sectionVol]uint16
	mapped   [sectionVol]uint16

	aliasLight bool
}

var (
	sectionEncoderPool = sync.Pool{New: func() any {
		return &sectionEncoder{}
	}}

	// chunkEncodeBufPool holds reusable []byte buffers for direct binary NBT
	// chunk encoding in Store.SaveChunk / saveSnapshot. Buffers exceeding
	// maxPooledCodecBufCap are dropped on release so huge dense chunks do not
	// pin memory.
	chunkEncodeBufPool = sync.Pool{New: func() any {
		b := make([]byte, 0, 64*1024)
		return &b
	}}

	// paletteEntryCompoundCache caches immutable blockPaletteEntry compounds by
	// block-state ID across chunkToNBT / sectionToNBT calls.
	paletteEntryCompoundCache [totalBlockStates]atomic.Pointer[nbt.Compound]

	// paletteEntryBytesCache caches pre-encoded binary NBT compound payloads
	// (without leading TagCompound byte) for each block-state ID, used by the
	// direct binary chunk encoder.
	paletteEntryBytesCache [totalBlockStates]atomic.Pointer[[]byte]
)

func acquireSectionEncoder() *sectionEncoder { return sectionEncoderPool.Get().(*sectionEncoder) }

// release clears per-chunk state and returns the encoder to the pool.
func (e *sectionEncoder) release() {
	e.aliasLight = false
	sectionEncoderPool.Put(e)
}

func acquireChunkEncodeBuf() *[]byte { return chunkEncodeBufPool.Get().(*[]byte) }

func releaseChunkEncodeBuf(bp *[]byte) {
	if bp == nil || cap(*bp) > maxPooledCodecBufCap {
		return
	}
	*bp = (*bp)[:0]
	chunkEncodeBufPool.Put(bp)
}

// paletteEntry returns the cached read-only block palette compound for id.
func (e *sectionEncoder) paletteEntry(id uint16) *nbt.Compound {
	if int(id) < len(paletteEntryCompoundCache) {
		if cached := paletteEntryCompoundCache[id].Load(); cached != nil {
			return cached
		}
		entry := blockPaletteEntry(id)
		paletteEntryCompoundCache[id].CompareAndSwap(nil, entry)
		return paletteEntryCompoundCache[id].Load()
	}
	return blockPaletteEntry(id)
}

// blockPaletteEntryBytes returns the cached binary NBT compound payload
// (entries + TagEnd, without the leading TagCompound byte) for block-state id,
// matching nbt.Marshal(blockPaletteEntry(id))[1:] bit-for-bit.
func blockPaletteEntryBytes(id uint16) []byte {
	if int(id) < len(paletteEntryBytesCache) {
		if cached := paletteEntryBytesCache[id].Load(); cached != nil {
			return *cached
		}
		raw := nbt.Marshal(blockPaletteEntry(id))
		payload := raw[1:]
		paletteEntryBytesCache[id].CompareAndSwap(nil, &payload)
		return *paletteEntryBytesCache[id].Load()
	}
	return nbt.Marshal(blockPaletteEntry(id))[1:]
}

// sectionToNBT builds one section compound: Y + block_states + biomes. Palettes
// are emitted even for single-value sections (no "data" array) which vanilla
// reads as "the whole section is this one entry".
func sectionToNBT(c *Chunk, si int) *nbt.Compound {
	enc := acquireSectionEncoder()
	defer enc.release()
	return enc.section(c, si)
}

func (e *sectionEncoder) section(c *Chunk, si int) *nbt.Compound {
	yIdx := int32(si + minYSection)
	// Vanilla writes Y as a byte and reads it with getByteOr; an Int here makes
	// every section decode as index 0 on the other side.
	sec := nbt.NewCompound().Set("Y", nbt.Byte(int8(yIdx)))
	sec.Set("block_states", e.blockStates(c.sections[si]))
	sec.Set("biomes", e.biomes(c, si))
	if c.lightReady {
		if sky := c.skyLight[si]; sky != nil {
			sec.Set("SkyLight", e.lightArray(sky))
		}
		if block := c.blockLight[si]; block != nil {
			sec.Set("BlockLight", e.lightArray(block))
		}
	}
	return sec
}

func (e *sectionEncoder) lightArray(light *[2048]byte) nbt.ByteArray {
	if e.aliasLight {
		return nbt.ByteArray(light[:])
	}
	return nbt.ByteArray(append([]byte(nil), light[:]...))
}

// blockStates builds a section's block_states compound: a palette of the
// distinct IDs in first-seen order, and a packed long array of indices (only
// when more than one distinct value). A nil section is a single air entry.
func (e *sectionEncoder) blockStates(s *[sectionVol]uint16) *nbt.Compound {
	blockStates := nbt.NewCompound()
	if s == nil {
		// Empty section → air palette, no data.
		blockStates.Set("palette", nbt.List{
			ElemID: nbt.TagCompound,
			Elems:  []nbt.Tag{e.paletteEntry(StateAir)},
		})
		return blockStates
	}

	// Collect the palette in first-seen order, recording each cell's index.
	// Runs of equal IDs reuse the previous cell's index without a table lookup.
	first := s[0]
	e.palette[0] = first
	e.blockIdx[first] = 1
	paletteLen := 1
	lastV := first
	var lastIdx uint16
	for i := range s {
		v := s[i]
		if v != lastV {
			lastV = v
			slot := e.blockIdx[v]
			if slot == 0 {
				e.palette[paletteLen] = v
				paletteLen++
				slot = uint16(paletteLen)
				e.blockIdx[v] = slot
			}
			lastIdx = slot - 1
		}
		e.mapped[i] = lastIdx
	}
	for i := 0; i < paletteLen; i++ {
		e.blockIdx[e.palette[i]] = 0
	}

	elems := make([]nbt.Tag, paletteLen)
	for i := range elems {
		elems[i] = e.paletteEntry(e.palette[i])
	}
	blockStates.Set("palette", nbt.List{ElemID: nbt.TagCompound, Elems: elems})
	if bits := blockStorageBits(paletteLen); bits > 0 {
		blockStates.Set("data", packMapped(e.mapped[:], bits))
	}
	return blockStates
}

// biomes builds a section's biomes compound over its 4×4×4 cells: the
// per-section array if present, else the chunk's uniform biome.
func (e *sectionEncoder) biomes(c *Chunk, si int) *nbt.Compound {
	biomes := nbt.NewCompound()
	cells := c.biomes[si]
	if cells == nil {
		biomes.Set("palette", nbt.List{
			ElemID: nbt.TagString,
			Elems:  []nbt.Tag{nbt.String(biomeNameByID(c.biome))},
		})
		return biomes
	}

	// A section has at most 64 cells, so a linear scan over the palette built
	// so far beats a map by a wide margin.
	var palette, mapped [biomeCellsPerSection]uint16
	lastID, lastIdx := cells[0], uint16(0)
	palette[0] = lastID
	paletteLen := 1
	for i, id := range cells {
		if id != lastID {
			lastID = id
			idx := -1
			for j := 0; j < paletteLen; j++ {
				if palette[j] == id {
					idx = j
					break
				}
			}
			if idx < 0 {
				idx = paletteLen
				palette[paletteLen] = id
				paletteLen++
			}
			lastIdx = uint16(idx)
		}
		mapped[i] = lastIdx
	}

	elems := make([]nbt.Tag, paletteLen)
	for i := range elems {
		elems[i] = nbt.String(biomeNameByID(palette[i]))
	}
	biomes.Set("palette", nbt.List{ElemID: nbt.TagString, Elems: elems})
	if bits := biomeStorageBits(paletteLen); bits > 0 {
		biomes.Set("data", packMapped(mapped[:], bits))
	}
	return biomes
}

// buildHeightmaps emits the three client heightmaps (WORLD_SURFACE,
// MOTION_BLOCKING, MOTION_BLOCKING_NO_LEAVES), packed 9 bits/value, 7 per long
// like vanilla.
func buildHeightmaps(c *Chunk) *nbt.Compound {
	surface, motion, motionNoLeaves := c.heightmaps()
	return nbt.NewCompound().
		Set("WORLD_SURFACE", packHeightmapLongs(&surface)).
		Set("MOTION_BLOCKING", packHeightmapLongs(&motion)).
		Set("MOTION_BLOCKING_NO_LEAVES", packHeightmapLongs(&motionNoLeaves))
}

// packHeightmapLongs is packHeightmap writing straight into an NBT long array:
// 256 heights at 9 bits each, 7 per long, 37 longs.
func packHeightmapLongs(h *[256]uint16) nbt.LongArray {
	longs := make(nbt.LongArray, 37)
	for l := 0; l < 36; l++ {
		base := l * 7
		longs[l] = int64(uint64(h[base]&0x1FF) |
			uint64(h[base+1]&0x1FF)<<9 |
			uint64(h[base+2]&0x1FF)<<18 |
			uint64(h[base+3]&0x1FF)<<27 |
			uint64(h[base+4]&0x1FF)<<36 |
			uint64(h[base+5]&0x1FF)<<45 |
			uint64(h[base+6]&0x1FF)<<54)
	}
	longs[36] = int64(uint64(h[252]&0x1FF) |
		uint64(h[253]&0x1FF)<<9 |
		uint64(h[254]&0x1FF)<<18 |
		uint64(h[255]&0x1FF)<<27)
	return longs
}

// topNonAirY returns the Y of the highest non-air block in column (x,z), or
// minY-1 if the column is empty.
func topNonAirY(c *Chunk, x, z int) int {
	startSec, endSec := c.sectionBounds()
	for si := endSec - 1; si >= startSec; si-- {
		s := c.sections[si]
		if s == nil {
			continue
		}
		for ly := 15; ly >= 0; ly-- {
			if !isAirState(s[blockIndex(x, MinY+si*16+ly, z)]) {
				return MinY + si*16 + ly
			}
		}
	}
	return c.minY() - 1
}

// blockStorageBits is Strategy$1.getConfigurationForPaletteSize(...).bitsInStorage()
// for a block palette: nothing at all for a single entry, and never fewer than
// four bits otherwise. Vanilla's tableswitch sends bit counts 1 through 4 all to
// the same four-bit linear configuration, so a palette of 2..16 states is stored
// four bits wide even though two would fit. Packing it tighter, as we did,
// produces a long array of the wrong length and vanilla refuses the section.
func blockStorageBits(paletteSize int) int {
	bits := bitsFor(paletteSize)
	if bits > 0 && bits < 4 {
		return 4
	}
	return bits
}

// biomeStorageBits is the same for a biome palette, where Strategy$2 has no
// floor: the width really is ceil(log2(size)), and a Global configuration above
// three bits still stores palette indices, just at its own width.
func biomeStorageBits(paletteSize int) int { return bitsFor(paletteSize) }

// packMapped packs palette indices into a long array at the given bit width,
// with no value spanning a long boundary — vanilla's SimpleBitStorage layout.
// A width of zero means the container carries no data array at all.
func packMapped(indices []uint16, bits int) nbt.LongArray {
	if bits < 1 {
		return nil
	}
	perLong := 64 / bits
	numLongs := (len(indices) + perLong - 1) / perLong
	longs := make(nbt.LongArray, numLongs)
	switch bits {
	case 4:
		full := len(indices) / 16
		for l := 0; l < full; l++ {
			m := indices[l*16 : l*16+16 : l*16+16]
			longs[l] = int64(uint64(m[0]) | uint64(m[1])<<4 | uint64(m[2])<<8 | uint64(m[3])<<12 |
				uint64(m[4])<<16 | uint64(m[5])<<20 | uint64(m[6])<<24 | uint64(m[7])<<28 |
				uint64(m[8])<<32 | uint64(m[9])<<36 | uint64(m[10])<<40 | uint64(m[11])<<44 |
				uint64(m[12])<<48 | uint64(m[13])<<52 | uint64(m[14])<<56 | uint64(m[15])<<60)
		}
		if i := full * 16; i < len(indices) {
			var word uint64
			for shift := uint(0); i < len(indices); i, shift = i+1, shift+4 {
				word |= uint64(indices[i]) << shift
			}
			longs[full] = int64(word)
		}
		return longs
	case 5:
		full := len(indices) / 12
		for l := 0; l < full; l++ {
			m := indices[l*12 : l*12+12 : l*12+12]
			longs[l] = int64(uint64(m[0]) | uint64(m[1])<<5 | uint64(m[2])<<10 | uint64(m[3])<<15 |
				uint64(m[4])<<20 | uint64(m[5])<<25 | uint64(m[6])<<30 | uint64(m[7])<<35 |
				uint64(m[8])<<40 | uint64(m[9])<<45 | uint64(m[10])<<50 | uint64(m[11])<<55)
		}
		if i := full * 12; i < len(indices) {
			var word uint64
			for shift := uint(0); i < len(indices); i, shift = i+1, shift+5 {
				word |= uint64(indices[i]) << shift
			}
			longs[full] = int64(word)
		}
		return longs
	case 6:
		full := len(indices) / 10
		for l := 0; l < full; l++ {
			m := indices[l*10 : l*10+10 : l*10+10]
			longs[l] = int64(uint64(m[0]) | uint64(m[1])<<6 | uint64(m[2])<<12 | uint64(m[3])<<18 |
				uint64(m[4])<<24 | uint64(m[5])<<30 | uint64(m[6])<<36 | uint64(m[7])<<42 |
				uint64(m[8])<<48 | uint64(m[9])<<54)
		}
		if i := full * 10; i < len(indices) {
			var word uint64
			for shift := uint(0); i < len(indices); i, shift = i+1, shift+6 {
				word |= uint64(indices[i]) << shift
			}
			longs[full] = int64(word)
		}
		return longs
	}
	i := 0
	uBits := uint(bits)
	for l := range longs {
		var word uint64
		shift := uint(0)
		for end := min(i+perLong, len(indices)); i < end; i++ {
			word |= uint64(indices[i]) << shift
			shift += uBits
		}
		longs[l] = int64(word)
	}
	return longs
}

// ---------------------------------------------------------------------------
// Direct binary NBT chunk encoder
//
// appendChunkNBT emits the exact same named-NBT byte sequence as
// nbt.MarshalNamed("", buildChunkNBT(c, true)) without allocating intermediate
// *nbt.Compound, nbt.List, or nbt.LongArray trees.
// ---------------------------------------------------------------------------

// Pre-encoded static NBT fragments for fixed keys and empty optional containers.
var (
	nbtRootPrefix = func() []byte {
		// TagCompound + root name ""
		// TagInt "DataVersion" = dataVersion26
		// TagInt "RegionIOGeneratorVersion" = generatorVersion
		var b []byte
		b = append(b, nbt.TagCompound, 0, 0)
		b = appendNBTIntTag(b, "DataVersion", dataVersion26)
		b = appendNBTIntTag(b, generatorVersionTag, generatorVersion)
		return b
	}()
	nbtStatusAndTimes = func() []byte {
		var b []byte
		b = appendNBTStringTag(b, "Status", "minecraft:full")
		b = appendNBTLongTag(b, "LastUpdate", 0)
		b = appendNBTLongTag(b, "InhabitedTime", 0)
		return b
	}()
	nbtIsLightOnTag       = appendNBTByteTag(nil, "isLightOn", 1)
	nbtEmptyBlockEntities = appendNBTEmptyListTag(nil, "block_entities")
	nbtEmptyStructures    = func() []byte {
		var b []byte
		b = appendNBTTagHeader(b, nbt.TagCompound, "structures")
		b = appendNBTTagHeader(b, nbt.TagCompound, "starts")
		b = append(b, nbt.TagEnd)
		b = appendNBTTagHeader(b, nbt.TagCompound, "References")
		b = append(b, nbt.TagEnd)
		b = append(b, nbt.TagEnd)
		return b
	}()
	nbtEmptyBlockAndFluidTicks = func() []byte {
		var b []byte
		b = appendNBTEmptyListTag(b, "block_ticks")
		b = appendNBTEmptyListTag(b, "fluid_ticks")
		return b
	}()
	nbtKeyXPos           = appendNBTTagHeader(nil, nbt.TagInt, "xPos")
	nbtKeyZPos           = appendNBTTagHeader(nil, nbt.TagInt, "zPos")
	nbtKeyYPos           = appendNBTTagHeader(nil, nbt.TagInt, "yPos")
	nbtKeySections       = appendNBTTagHeader(nil, nbt.TagList, "sections")
	nbtKeySectionY       = appendNBTTagHeader(nil, nbt.TagByte, "Y")
	nbtKeyBlockStates    = appendNBTTagHeader(nil, nbt.TagCompound, "block_states")
	nbtKeyPalette        = appendNBTTagHeader(nil, nbt.TagList, "palette")
	nbtKeyData           = appendNBTTagHeader(nil, nbt.TagLongArray, "data")
	nbtKeyBiomes         = appendNBTTagHeader(nil, nbt.TagCompound, "biomes")
	nbtKeySkyLight       = appendNBTTagHeader(nil, nbt.TagByteArray, "SkyLight")
	nbtKeyBlockLight     = appendNBTTagHeader(nil, nbt.TagByteArray, "BlockLight")
	nbtKeyHeightmaps     = appendNBTTagHeader(nil, nbt.TagCompound, "Heightmaps")
	nbtKeyWorldSurface   = appendNBTTagHeader(nil, nbt.TagLongArray, "WORLD_SURFACE")
	nbtKeyMotionBlocking = appendNBTTagHeader(nil, nbt.TagLongArray, "MOTION_BLOCKING")
	nbtKeyMotionNoLeaves = appendNBTTagHeader(nil, nbt.TagLongArray, "MOTION_BLOCKING_NO_LEAVES")
	nbtKeyBlockEntities  = appendNBTTagHeader(nil, nbt.TagList, "block_entities")
	nbtKeyStructures     = appendNBTTagHeader(nil, nbt.TagCompound, "structures")
	nbtKeyBlockTicks     = appendNBTTagHeader(nil, nbt.TagList, "block_ticks")
	nbtKeyFluidTicks     = appendNBTTagHeader(nil, nbt.TagList, "fluid_ticks")
)

func appendNBTTagHeader(dst []byte, tagID byte, key string) []byte {
	dst = append(dst, tagID)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(key)))
	return append(dst, key...)
}

func appendNBTByteTag(dst []byte, key string, v int8) []byte {
	dst = appendNBTTagHeader(dst, nbt.TagByte, key)
	return append(dst, byte(v))
}

func appendNBTIntTag(dst []byte, key string, v int32) []byte {
	dst = appendNBTTagHeader(dst, nbt.TagInt, key)
	return binary.BigEndian.AppendUint32(dst, uint32(v))
}

func appendNBTLongTag(dst []byte, key string, v int64) []byte {
	dst = appendNBTTagHeader(dst, nbt.TagLong, key)
	return binary.BigEndian.AppendUint64(dst, uint64(v))
}

func appendNBTStringTag(dst []byte, key, val string) []byte {
	dst = appendNBTTagHeader(dst, nbt.TagString, key)
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(val)))
	return append(dst, val...)
}

func appendNBTEmptyListTag(dst []byte, key string) []byte {
	dst = appendNBTTagHeader(dst, nbt.TagList, key)
	return append(dst, nbt.TagEnd, 0, 0, 0, 0)
}

func appendChunkNBT(dst []byte, c *Chunk) []byte {
	startSec, endSec := c.sectionBounds()
	yPos := int32(startSec + minYSection)
	numSecs := max(endSec-startSec, 0)

	dst = append(dst, nbtRootPrefix...)
	dst = append(dst, nbtKeyXPos...)
	dst = binary.BigEndian.AppendUint32(dst, uint32(c.X))
	dst = append(dst, nbtKeyZPos...)
	dst = binary.BigEndian.AppendUint32(dst, uint32(c.Z))
	dst = append(dst, nbtKeyYPos...)
	dst = binary.BigEndian.AppendUint32(dst, uint32(yPos))
	dst = append(dst, nbtStatusAndTimes...)
	if c.lightReady {
		dst = append(dst, nbtIsLightOnTag...)
	}

	// sections list
	dst = append(dst, nbtKeySections...)
	if numSecs == 0 {
		dst = append(dst, nbt.TagEnd, 0, 0, 0, 0)
	} else {
		dst = append(dst, nbt.TagCompound)
		dst = binary.BigEndian.AppendUint32(dst, uint32(numSecs))
		enc := acquireSectionEncoder()
		for si := startSec; si < endSec; si++ {
			dst = enc.appendSectionNBT(dst, c, si)
		}
		enc.release()
	}

	// Heightmaps
	surface, motion, motionNoLeaves := c.heightmaps()
	dst = append(dst, nbtKeyHeightmaps...)
	dst = append(dst, nbtKeyWorldSurface...)
	dst = appendHeightmapLongsBE(dst, &surface)
	dst = append(dst, nbtKeyMotionBlocking...)
	dst = appendHeightmapLongsBE(dst, &motion)
	dst = append(dst, nbtKeyMotionNoLeaves...)
	dst = appendHeightmapLongsBE(dst, &motionNoLeaves)
	dst = append(dst, nbt.TagEnd)

	// block_entities
	if len(c.blockEntities) == 0 && len(c.rawBlockEntities) == 0 {
		dst = append(dst, nbtEmptyBlockEntities...)
	} else {
		dst = append(dst, nbtKeyBlockEntities...)
		dst = append(dst, nbt.Marshal(structureBlockEntitiesToNBT(c))[1:]...)
	}

	// structures
	if len(c.structureStarts) == 0 && len(c.structureRefs) == 0 {
		dst = append(dst, nbtEmptyStructures...)
	} else {
		dst = append(dst, nbtKeyStructures...)
		dst = append(dst, nbt.Marshal(structuresToNBT(c))[1:]...)
	}

	// block_ticks & fluid_ticks
	if len(c.persistedTicks) == 0 {
		dst = append(dst, nbtEmptyBlockAndFluidTicks...)
	} else {
		var blockTickEntries, fluidTickEntries []ScheduledBlockTickEntry
		for _, e := range c.persistedTicks {
			if e.Kind == UpdateFluid {
				fluidTickEntries = append(fluidTickEntries, e)
			} else {
				blockTickEntries = append(blockTickEntries, e)
			}
		}
		dst = append(dst, nbtKeyBlockTicks...)
		dst = append(dst, nbt.Marshal(EncodeScheduledBlockTicksNBT(blockTickEntries))[1:]...)
		dst = append(dst, nbtKeyFluidTicks...)
		dst = append(dst, nbt.Marshal(EncodeScheduledBlockTicksNBT(fluidTickEntries))[1:]...)
	}

	return append(dst, nbt.TagEnd)
}

func (e *sectionEncoder) appendSectionNBT(dst []byte, c *Chunk, si int) []byte {
	yIdx := int32(si + minYSection)
	dst = append(dst, nbtKeySectionY...)
	dst = append(dst, byte(int8(yIdx)))

	// block_states
	dst = append(dst, nbtKeyBlockStates...)
	dst = e.appendBlockStatesNBT(dst, c.sections[si])
	dst = append(dst, nbt.TagEnd)

	// biomes
	dst = append(dst, nbtKeyBiomes...)
	dst = e.appendBiomesNBT(dst, c, si)
	dst = append(dst, nbt.TagEnd)

	if c.lightReady {
		if sky := c.skyLight[si]; sky != nil {
			dst = append(dst, nbtKeySkyLight...)
			dst = binary.BigEndian.AppendUint32(dst, 2048)
			dst = append(dst, sky[:]...)
		}
		if block := c.blockLight[si]; block != nil {
			dst = append(dst, nbtKeyBlockLight...)
			dst = binary.BigEndian.AppendUint32(dst, 2048)
			dst = append(dst, block[:]...)
		}
	}
	return append(dst, nbt.TagEnd)
}

func (e *sectionEncoder) appendBlockStatesNBT(dst []byte, s *[sectionVol]uint16) []byte {
	dst = append(dst, nbtKeyPalette...)
	dst = append(dst, nbt.TagCompound)
	if s == nil {
		dst = binary.BigEndian.AppendUint32(dst, 1)
		return append(dst, blockPaletteEntryBytes(StateAir)...)
	}

	first := s[0]
	e.palette[0] = first
	e.blockIdx[first] = 1
	paletteLen := 1
	lastV := first
	var lastIdx uint16
	for i := range s {
		v := s[i]
		if v != lastV {
			lastV = v
			slot := e.blockIdx[v]
			if slot == 0 {
				e.palette[paletteLen] = v
				paletteLen++
				slot = uint16(paletteLen)
				e.blockIdx[v] = slot
			}
			lastIdx = slot - 1
		}
		e.mapped[i] = lastIdx
	}
	for i := 0; i < paletteLen; i++ {
		e.blockIdx[e.palette[i]] = 0
	}

	dst = binary.BigEndian.AppendUint32(dst, uint32(paletteLen))
	for i := 0; i < paletteLen; i++ {
		dst = append(dst, blockPaletteEntryBytes(e.palette[i])...)
	}
	if bits := blockStorageBits(paletteLen); bits > 0 {
		dst = append(dst, nbtKeyData...)
		dst = appendPackedLongsBE(dst, e.mapped[:], bits)
	}
	return dst
}

func (e *sectionEncoder) appendBiomesNBT(dst []byte, c *Chunk, si int) []byte {
	dst = append(dst, nbtKeyPalette...)
	dst = append(dst, nbt.TagString)
	cells := c.biomes[si]
	if cells == nil {
		name := biomeNameByID(c.biome)
		dst = binary.BigEndian.AppendUint32(dst, 1)
		dst = binary.BigEndian.AppendUint16(dst, uint16(len(name)))
		return append(dst, name...)
	}

	var palette, mapped [biomeCellsPerSection]uint16
	lastID, lastIdx := cells[0], uint16(0)
	palette[0] = lastID
	paletteLen := 1
	for i, id := range cells {
		if id != lastID {
			lastID = id
			idx := -1
			for j := 0; j < paletteLen; j++ {
				if palette[j] == id {
					idx = j
					break
				}
			}
			if idx < 0 {
				idx = paletteLen
				palette[paletteLen] = id
				paletteLen++
			}
			lastIdx = uint16(idx)
		}
		mapped[i] = lastIdx
	}

	dst = binary.BigEndian.AppendUint32(dst, uint32(paletteLen))
	for i := 0; i < paletteLen; i++ {
		name := biomeNameByID(palette[i])
		dst = binary.BigEndian.AppendUint16(dst, uint16(len(name)))
		dst = append(dst, name...)
	}
	if bits := biomeStorageBits(paletteLen); bits > 0 {
		dst = append(dst, nbtKeyData...)
		dst = appendPackedLongsBE(dst, mapped[:], bits)
	}
	return dst
}

func appendHeightmapLongsBE(dst []byte, h *[256]uint16) []byte {
	dst = slices.Grow(dst, 4+37*8)
	dst = binary.BigEndian.AppendUint32(dst, 37)
	off := len(dst)
	dst = dst[:off+37*8]
	out := dst[off:]
	for l := 0; l < 36; l++ {
		base := l * 7
		w := uint64(h[base]&0x1FF) |
			uint64(h[base+1]&0x1FF)<<9 |
			uint64(h[base+2]&0x1FF)<<18 |
			uint64(h[base+3]&0x1FF)<<27 |
			uint64(h[base+4]&0x1FF)<<36 |
			uint64(h[base+5]&0x1FF)<<45 |
			uint64(h[base+6]&0x1FF)<<54
		binary.BigEndian.PutUint64(out[l*8:], w)
	}
	w36 := uint64(h[252]&0x1FF) |
		uint64(h[253]&0x1FF)<<9 |
		uint64(h[254]&0x1FF)<<18 |
		uint64(h[255]&0x1FF)<<27
	binary.BigEndian.PutUint64(out[36*8:], w36)
	return dst
}

func appendPackedLongsBE(dst []byte, indices []uint16, bits int) []byte {
	perLong := 64 / bits
	numLongs := (len(indices) + perLong - 1) / perLong
	dst = slices.Grow(dst, 4+numLongs*8)
	dst = binary.BigEndian.AppendUint32(dst, uint32(numLongs))
	off := len(dst)
	dst = dst[:off+numLongs*8]
	out := dst[off:]

	switch bits {
	case 4:
		full := len(indices) / 16
		for l := 0; l < full; l++ {
			m := indices[l*16 : l*16+16 : l*16+16]
			w := uint64(m[0]) | uint64(m[1])<<4 | uint64(m[2])<<8 | uint64(m[3])<<12 |
				uint64(m[4])<<16 | uint64(m[5])<<20 | uint64(m[6])<<24 | uint64(m[7])<<28 |
				uint64(m[8])<<32 | uint64(m[9])<<36 | uint64(m[10])<<40 | uint64(m[11])<<44 |
				uint64(m[12])<<48 | uint64(m[13])<<52 | uint64(m[14])<<56 | uint64(m[15])<<60
			binary.BigEndian.PutUint64(out[l*8:], w)
		}
		if i := full * 16; i < len(indices) {
			var word uint64
			for shift := uint(0); i < len(indices); i, shift = i+1, shift+4 {
				word |= uint64(indices[i]) << shift
			}
			binary.BigEndian.PutUint64(out[full*8:], word)
		}
		return dst
	case 5:
		full := len(indices) / 12
		for l := 0; l < full; l++ {
			m := indices[l*12 : l*12+12 : l*12+12]
			w := uint64(m[0]) | uint64(m[1])<<5 | uint64(m[2])<<10 | uint64(m[3])<<15 |
				uint64(m[4])<<20 | uint64(m[5])<<25 | uint64(m[6])<<30 | uint64(m[7])<<35 |
				uint64(m[8])<<40 | uint64(m[9])<<45 | uint64(m[10])<<50 | uint64(m[11])<<55
			binary.BigEndian.PutUint64(out[l*8:], w)
		}
		if i := full * 12; i < len(indices) {
			var word uint64
			for shift := uint(0); i < len(indices); i, shift = i+1, shift+5 {
				word |= uint64(indices[i]) << shift
			}
			binary.BigEndian.PutUint64(out[full*8:], word)
		}
		return dst
	case 6:
		full := len(indices) / 10
		for l := 0; l < full; l++ {
			m := indices[l*10 : l*10+10 : l*10+10]
			w := uint64(m[0]) | uint64(m[1])<<6 | uint64(m[2])<<12 | uint64(m[3])<<18 |
				uint64(m[4])<<24 | uint64(m[5])<<30 | uint64(m[6])<<36 | uint64(m[7])<<42 |
				uint64(m[8])<<48 | uint64(m[9])<<54
			binary.BigEndian.PutUint64(out[l*8:], w)
		}
		if i := full * 10; i < len(indices) {
			var word uint64
			for shift := uint(0); i < len(indices); i, shift = i+1, shift+6 {
				word |= uint64(indices[i]) << shift
			}
			binary.BigEndian.PutUint64(out[full*8:], word)
		}
		return dst
	}

	i := 0
	uBits := uint(bits)
	for l := 0; l < numLongs; l++ {
		var word uint64
		shift := uint(0)
		for end := min(i+perLong, len(indices)); i < end; i++ {
			word |= uint64(indices[i]) << shift
			shift += uBits
		}
		binary.BigEndian.PutUint64(out[l*8:], word)
	}
	return dst
}

// nbtToChunk decodes the Level-nested chunk NBT back into a Chunk. The chunk's
// absolute coordinates are derived from the on-disk xPos/zPos (authoritative);
// the region/local coords passed in are used only to validate.
func nbtToChunk(root *nbt.Compound, regionX, regionZ, localX, localZ int) (*Chunk, error) {
	return nbtToChunkVersioned(root, regionX, regionZ, localX, localZ, true)
}

func nbtToChunkVersioned(root *nbt.Compound, regionX, regionZ, localX, localZ int, requireGeneratorVersion bool) (*Chunk, error) {
	// Reject anything the current generator did not produce so the caller
	// regenerates instead of serving stale terrain. Chunks written before the
	// stamp existed have no tag and decode as 0, so they are invalidated too.
	// This is per-chunk on purpose: the world metadata file guards the seed,
	// which is a hard mismatch, while a generator change is routine and should
	// quietly regenerate rather than refuse to open the world.
	if requireGeneratorVersion && nbtAsInt(root, generatorVersionTag) != generatorVersion {
		return nil, ErrChunkNotFound
	}

	cx := int32(nbtAsInt(root, "xPos"))
	cz := int32(nbtAsInt(root, "zPos"))
	wantX := int32(regionX*32 + localX)
	wantZ := int32(regionZ*32 + localZ)
	if cx != wantX || cz != wantZ {
		return nil, fmt.Errorf("world: chunk coordinates (%d,%d) do not match region slot (%d,%d)", cx, cz, wantX, wantZ)
	}

	c := &Chunk{X: cx, Z: cz, biome: BiomePlains}
	if lightTag, ok := root.Get("isLightOn"); ok {
		if enabled, ok := lightTag.(nbt.Byte); ok && enabled != 0 {
			c.lightReady = true
		}
	}

	secTag, ok := root.Get("sections")
	if !ok {
		return nil, errors.New("world: chunk NBT missing sections")
	}
	secList, ok := secTag.(nbt.List)
	if !ok || secList.ElemID != nbt.TagCompound {
		return nil, errors.New("world: chunk sections is not a compound list")
	}
	if yPosTag, hasYPos := root.Get("yPos"); hasYPos {
		if yPos, ok := yPosTag.(nbt.Int); ok && int(yPos) > minYSection && len(secList.Elems) > 0 && len(secList.Elems) < SectionCount {
			c.customBounds = true
			c.dimMinY = int(yPos) * 16
			c.dimHeight = len(secList.Elems) * 16
		}
	}
	var seenSections [SectionCount]bool
	biomeSet := false
	for index, st := range secList.Elems {
		sc, ok := st.(*nbt.Compound)
		if !ok {
			return nil, fmt.Errorf("world: section %d is not a compound", index)
		}
		yIdx, ok := nbtAsSectionY(sc, "Y")
		if !ok {
			return nil, fmt.Errorf("world: section %d has no valid Y", index)
		}
		si := yIdx - minYSection
		if si < 0 || si >= SectionCount {
			continue
		}
		if seenSections[si] {
			return nil, fmt.Errorf("world: duplicate section Y %d", yIdx)
		}
		seenSections[si] = true
		if err := readBlockStates(c, si, sc); err != nil {
			return nil, fmt.Errorf("world: section Y %d block states: %w", yIdx, err)
		}
		if err := readBiomesWithDefault(c, si, sc, &biomeSet); err != nil {
			return nil, fmt.Errorf("world: section Y %d biomes: %w", yIdx, err)
		}
		readLightSection(c, si, sc)
	}
	if biomeSet && c.biome != BiomePlains {
		fillMissingBiomeSections(c, &seenSections)
	}
	structureBlockEntitiesFromNBT(c, root)
	structuresFromNBT(c, root)
	if btTag, ok := root.Get("block_ticks"); ok {
		if list, ok := btTag.(nbt.List); ok {
			c.persistedTicks = append(c.persistedTicks, DecodeScheduledBlockTicksNBT(list, false)...)
		}
	}
	if ftTag, ok := root.Get("fluid_ticks"); ok {
		if list, ok := ftTag.(nbt.List); ok {
			c.persistedTicks = append(c.persistedTicks, DecodeScheduledBlockTicksNBT(list, true)...)
		}
	}
	return c, nil
}

func readLightSection(c *Chunk, si int, sc *nbt.Compound) {
	read := func(name string) *[2048]byte {
		tag, ok := sc.Get(name)
		if !ok {
			return nil
		}
		data, ok := tag.(nbt.ByteArray)
		if !ok || len(data) != 2048 {
			c.lightReady = false
			return nil
		}
		out := new([2048]byte)
		copy(out[:], data)
		return out
	}
	c.skyLight[si] = read("SkyLight")
	c.blockLight[si] = read("BlockLight")
}

// readBlockStates decodes a section's block_states {palette, data?} into the
// chunk's section array. A palette of size 1 fills the whole section; otherwise
// the packed data array is unpacked.
func readBlockStates(c *Chunk, si int, sc *nbt.Compound) error {
	bsTag, ok := sc.Get("block_states")
	if !ok {
		return errors.New("missing block_states")
	}
	bs, ok := bsTag.(*nbt.Compound)
	if !ok {
		return errors.New("block_states is not a compound")
	}
	palTag, ok := bs.Get("palette")
	if !ok {
		return errors.New("missing palette")
	}
	pal, ok := palTag.(nbt.List)
	if !ok || pal.ElemID != nbt.TagCompound {
		return errors.New("palette is not a compound list")
	}
	if len(pal.Elems) == 0 || len(pal.Elems) > totalBlockStates {
		return fmt.Errorf("palette size %d out of range", len(pal.Elems))
	}
	// Decode palette entries to state IDs. Real palettes are small, so the IDs
	// live on the stack unless a section genuinely carries a large palette.
	var idsBuf [64]uint16
	ids := idsBuf[:0]
	if len(pal.Elems) > len(idsBuf) {
		ids = make([]uint16, 0, len(pal.Elems))
	}
	for i, e := range pal.Elems {
		ec, ok := e.(*nbt.Compound)
		if !ok {
			return fmt.Errorf("palette entry %d is not a compound", i)
		}
		nameTag, ok := ec.Get("Name")
		if !ok {
			return fmt.Errorf("palette entry %d has no Name", i)
		}
		nameValue, ok := nameTag.(nbt.String)
		if !ok || nameValue == "" {
			return fmt.Errorf("palette entry %d has invalid Name", i)
		}
		name := string(nameValue)
		id, resolved := paletteStateID(name, ec)
		if !resolved {
			return fmt.Errorf("unknown block state %q", name)
		}
		ids = append(ids, id)
	}
	if len(ids) == 1 {
		id := ids[0]
		if id == StateAir {
			c.sections[si] = nil
			return nil
		}
		s := c.section(si)
		s[0] = id
		for n := 1; n < len(s); n *= 2 {
			copy(s[n:], s[:n])
		}
		return nil
	}
	dataTag, ok := bs.Get("data")
	if !ok {
		return errors.New("multi-entry palette has no data")
	}
	data, ok := dataTag.(nbt.LongArray)
	if !ok {
		return errors.New("data is not a long array")
	}
	bits := blockStorageBits(len(ids))
	if err := validatePackedData(sectionVol, bits, data); err != nil {
		return err
	}
	s := c.section(si)
	return unpackIndices(s[:], ids, data, bits)
}

// readBiomes decodes a section's biomes {palette, data?} into the per-cell array.
func readBiomes(c *Chunk, si int, sc *nbt.Compound) error {
	biomeSet := true
	return readBiomesWithDefault(c, si, sc, &biomeSet)
}

func fillMissingBiomeSections(c *Chunk, seenSections *[SectionCount]bool) {
	startSec, endSec := c.sectionBounds()
	for si := startSec; si < endSec; si++ {
		if !seenSections[si] && c.biomes[si] == nil {
			cells := new([biomeCellsPerSection]uint16)
			for i := range cells {
				cells[i] = BiomePlains
			}
			c.biomes[si] = cells
		}
	}
}

func readBiomesWithDefault(c *Chunk, si int, sc *nbt.Compound, biomeSet *bool) error {
	bTag, ok := sc.Get("biomes")
	if !ok {
		return errors.New("missing biomes")
	}
	bc, ok := bTag.(*nbt.Compound)
	if !ok {
		return errors.New("biomes is not a compound")
	}
	palTag, ok := bc.Get("palette")
	if !ok {
		return errors.New("missing palette")
	}
	pal, ok := palTag.(nbt.List)
	if !ok || pal.ElemID != nbt.TagString {
		return errors.New("palette is not a string list")
	}
	if len(pal.Elems) == 0 || len(pal.Elems) > totalBiomes {
		return fmt.Errorf("palette size %d out of range", len(pal.Elems))
	}
	initBiomeNames()
	var idsBuf [totalBiomes]uint16 // palette length is bounded by totalBiomes above
	ids := idsBuf[:len(pal.Elems)]
	for i, e := range pal.Elems {
		name, ok := e.(nbt.String)
		if !ok {
			return fmt.Errorf("palette entry %d is not a string", i)
		}
		id, found := biomeIDByNameMap[string(name)]
		if !found {
			return fmt.Errorf("unknown biome %q", name)
		}
		ids[i] = id
	}
	if len(ids) == 1 {
		if !*biomeSet {
			c.biome = ids[0]
			*biomeSet = true
			c.biomes[si] = nil
			return nil
		}
		if ids[0] == c.biome {
			c.biomes[si] = nil
			return nil
		}
		cells := new([biomeCellsPerSection]uint16)
		for i := range cells {
			cells[i] = ids[0]
		}
		c.biomes[si] = cells
		return nil
	}
	dataTag, ok := bc.Get("data")
	if !ok {
		return errors.New("multi-entry palette has no data")
	}
	data, ok := dataTag.(nbt.LongArray)
	if !ok {
		return errors.New("data is not a long array")
	}
	bits := biomeStorageBits(len(ids))
	if err := validatePackedData(biomeCellsPerSection, bits, data); err != nil {
		return err
	}
	cells := new([biomeCellsPerSection]uint16)
	if err := unpackIndices(cells[:], ids, data, bits); err != nil {
		return err
	}
	c.biomes[si] = cells
	return nil
}

// paletteStateID resolves a block palette entry ({Name, Properties?}) to a
// state ID. It returns exactly nameToStateID(name, readProps(entry)) but reads
// the properties in place instead of copying them into a map per palette entry.
// Keep it in step with nameToStateID; TestPaletteStateIDMatchesNameToStateID
// checks every block state and a set of malformed property lists.
func paletteStateID(name string, entry *nbt.Compound) (uint16, bool) {
	stateByIDOnce.Do(buildStateTable)
	pTag, ok := entry.Get("Properties")
	if !ok {
		id, found := defaultByName[name]
		if !found {
			return StateAir, false
		}
		return id, true
	}
	pc, ok := pTag.(*nbt.Compound)
	if !ok || pc.Len() == 0 {
		id, found := defaultByName[name]
		if !found {
			return StateAir, false
		}
		return id, true
	}
	lookup := blockLookupByName[name]
	if lookup == nil {
		id, found := defaultByName[name]
		if !found {
			return StateAir, false
		}
		return id, true
	}
	idx := 0
	for i := range lookup.axes {
		ax := &lookup.axes[i]
		valIdx := ax.defaultIdx
		if tag, present := pc.Get(ax.key); present {
			if override, isString := tag.(nbt.String); isString {
				if ax.valueMap != nil {
					vi, ok := ax.valueMap[string(override)]
					if !ok {
						return lookup.defaultID, true
					}
					valIdx = vi
				} else {
					found := -1
					for j, v := range ax.values {
						if v == string(override) {
							found = j
							break
						}
					}
					if found < 0 {
						return lookup.defaultID, true
					}
					valIdx = found
				}
			}
		}
		idx += valIdx * ax.stride
	}
	if idx < len(lookup.table) {
		if encoded := lookup.table[idx]; encoded != 0 {
			return encoded - 1, true
		}
	}
	return lookup.defaultID, true
}

func readProps(c *nbt.Compound) map[string]string {
	pTag, ok := c.Get("Properties")
	if !ok {
		return nil
	}
	pc, ok := pTag.(*nbt.Compound)
	if !ok {
		return nil
	}
	out := make(map[string]string, pc.Len())
	for _, k := range pc.Keys() {
		v, _ := pc.Get(k)
		if s, ok := v.(nbt.String); ok {
			out[k] = string(s)
		}
	}
	return out
}

func nbtAsInt(c *nbt.Compound, name string) int32 {
	if t, ok := c.Get(name); ok {
		if v, ok := t.(nbt.Int); ok {
			return int32(v)
		}
	}
	return 0
}

// nbtAsSectionY reads a section index, which vanilla writes as a byte. It also
// accepts a short or an int so a chunk written before we matched vanilla still
// decodes, and reports whether the tag was there at all — a section with no Y
// is not section 0, it is malformed.
func nbtAsSectionY(c *nbt.Compound, name string) (int, bool) {
	t, ok := c.Get(name)
	if !ok {
		return 0, false
	}
	switch v := t.(type) {
	case nbt.Byte:
		return int(int8(v)), true
	case nbt.Short:
		return int(int16(v)), true
	case nbt.Int:
		return int(int32(v)), true
	}
	return 0, false
}

func nbtAsString(c *nbt.Compound, name string) nbt.String {
	if t, ok := c.Get(name); ok {
		if v, ok := t.(nbt.String); ok {
			return v
		}
	}
	return "minecraft:air"
}

// unpackIndices reverses packIndices: fills dst with palette IDs using the
// packed long array.
func validatePackedData(entries, bits int, data nbt.LongArray) error {
	if bits < 1 {
		return errors.New("invalid zero-bit packed data")
	}
	perLong := 64 / bits
	want := (entries + perLong - 1) / perLong
	if len(data) != want {
		return fmt.Errorf("packed data has %d longs, want %d", len(data), want)
	}
	return nil
}

func findInvalidPaletteIndex(w uint64, perLong, count int, uBits uint, mask uint64, palLen int) error {
	for k := 0; k < perLong && k < count; k++ {
		idx := int(w & mask)
		w >>= uBits
		if idx >= palLen {
			return fmt.Errorf("palette index %d out of range %d", idx, palLen)
		}
	}
	return nil
}

func unpackIndices(dst []uint16, ids []uint16, data nbt.LongArray, bits int) error {
	if bits < 1 {
		return errors.New("invalid zero-bit packed data")
	}
	perLong := 64 / bits
	needLongs := (len(dst) + perLong - 1) / perLong
	if len(data) < needLongs {
		return unpackIndicesGeneric(dst, ids, data, bits)
	}
	palLen := len(ids)

	switch bits {
	case 4:
		var lut [16]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 16; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 16
		var bad uint32
		for l := 0; l < full; l++ {
			w := uint64(data[l])
			d := dst[l*16 : l*16+16 : l*16+16]
			v := lut[w&0xF]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>4)&0xF]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>8)&0xF]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>12)&0xF]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>16)&0xF]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>20)&0xF]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>24)&0xF]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>28)&0xF]
			bad |= v
			d[7] = uint16(v)
			v = lut[(w>>32)&0xF]
			bad |= v
			d[8] = uint16(v)
			v = lut[(w>>36)&0xF]
			bad |= v
			d[9] = uint16(v)
			v = lut[(w>>40)&0xF]
			bad |= v
			d[10] = uint16(v)
			v = lut[(w>>44)&0xF]
			bad |= v
			d[11] = uint16(v)
			v = lut[(w>>48)&0xF]
			bad |= v
			d[12] = uint16(v)
			v = lut[(w>>52)&0xF]
			bad |= v
			d[13] = uint16(v)
			v = lut[(w>>56)&0xF]
			bad |= v
			d[14] = uint16(v)
			v = lut[(w>>60)&0xF]
			bad |= v
			d[15] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(uint64(data[l]), 16, 16, 4, 0xF, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 16; i < len(dst) {
			w := uint64(data[full])
			for ; i < len(dst); i++ {
				idx := int(w & 0xF)
				w >>= 4
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil

	case 5:
		var lut [32]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 32; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 12
		var bad uint32
		for l := 0; l < full; l++ {
			w := uint64(data[l])
			d := dst[l*12 : l*12+12 : l*12+12]
			v := lut[w&0x1F]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>5)&0x1F]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>10)&0x1F]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>15)&0x1F]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>20)&0x1F]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>25)&0x1F]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>30)&0x1F]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>35)&0x1F]
			bad |= v
			d[7] = uint16(v)
			v = lut[(w>>40)&0x1F]
			bad |= v
			d[8] = uint16(v)
			v = lut[(w>>45)&0x1F]
			bad |= v
			d[9] = uint16(v)
			v = lut[(w>>50)&0x1F]
			bad |= v
			d[10] = uint16(v)
			v = lut[(w>>55)&0x1F]
			bad |= v
			d[11] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(uint64(data[l]), 12, 12, 5, 0x1F, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 12; i < len(dst) {
			w := uint64(data[full])
			for ; i < len(dst); i++ {
				idx := int(w & 0x1F)
				w >>= 5
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil

	case 6:
		var lut [64]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 64; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 10
		var bad uint32
		for l := 0; l < full; l++ {
			w := uint64(data[l])
			d := dst[l*10 : l*10+10 : l*10+10]
			v := lut[w&0x3F]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>6)&0x3F]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>12)&0x3F]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>18)&0x3F]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>24)&0x3F]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>30)&0x3F]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>36)&0x3F]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>42)&0x3F]
			bad |= v
			d[7] = uint16(v)
			v = lut[(w>>48)&0x3F]
			bad |= v
			d[8] = uint16(v)
			v = lut[(w>>54)&0x3F]
			bad |= v
			d[9] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(uint64(data[l]), 10, 10, 6, 0x3F, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 10; i < len(dst) {
			w := uint64(data[full])
			for ; i < len(dst); i++ {
				idx := int(w & 0x3F)
				w >>= 6
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil

	case 8:
		var lut [256]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 256; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 8
		var bad uint32
		for l := 0; l < full; l++ {
			w := uint64(data[l])
			d := dst[l*8 : l*8+8 : l*8+8]
			v := lut[w&0xFF]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>8)&0xFF]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>16)&0xFF]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>24)&0xFF]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>32)&0xFF]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>40)&0xFF]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>48)&0xFF]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>56)&0xFF]
			bad |= v
			d[7] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(uint64(data[l]), 8, 8, 8, 0xFF, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 8; i < len(dst) {
			w := uint64(data[full])
			for ; i < len(dst); i++ {
				idx := int(w & 0xFF)
				w >>= 8
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil
	}
	return unpackIndicesGeneric(dst, ids, data, bits)
}

func unpackIndicesGeneric(dst []uint16, ids []uint16, data nbt.LongArray, bits int) error {
	perLong := 64 / bits
	mask := uint64(1)<<uint(bits) - 1
	uBits := uint(bits)
	palLen := uint(len(ids))
	i := 0
	for _, word := range data {
		w := uint64(word)
		end := i + perLong
		if end > len(dst) {
			end = len(dst)
		}
		for ; i < end; i++ {
			idx := uint(w & mask)
			w >>= uBits
			if idx >= palLen {
				return fmt.Errorf("palette index %d out of range %d", idx, len(ids))
			}
			dst[i] = ids[idx]
		}
		if i == len(dst) {
			return nil
		}
	}
	return fmt.Errorf("packed data holds %d entries, want %d", i, len(dst))
}

// unpackIndicesBytes unpacks palette indices directly from big-endian packed
// int64 bytes (as stored in an NBT TagLongArray) into dst without allocating an
// intermediate nbt.LongArray.
func unpackIndicesBytes(dst []uint16, ids []uint16, raw []byte, bits int) error {
	if bits < 1 {
		return errors.New("invalid zero-bit packed data")
	}
	perLong := 64 / bits
	wantLongs := (len(dst) + perLong - 1) / perLong
	numLongs := len(raw) / 8
	if numLongs != wantLongs {
		return fmt.Errorf("packed data has %d longs, want %d", numLongs, wantLongs)
	}
	palLen := len(ids)

	switch bits {
	case 4:
		var lut [16]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 16; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 16
		var bad uint32
		for l := 0; l < full; l++ {
			w := binary.BigEndian.Uint64(raw[l*8:])
			d := dst[l*16 : l*16+16 : l*16+16]
			v := lut[w&0xF]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>4)&0xF]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>8)&0xF]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>12)&0xF]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>16)&0xF]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>20)&0xF]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>24)&0xF]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>28)&0xF]
			bad |= v
			d[7] = uint16(v)
			v = lut[(w>>32)&0xF]
			bad |= v
			d[8] = uint16(v)
			v = lut[(w>>36)&0xF]
			bad |= v
			d[9] = uint16(v)
			v = lut[(w>>40)&0xF]
			bad |= v
			d[10] = uint16(v)
			v = lut[(w>>44)&0xF]
			bad |= v
			d[11] = uint16(v)
			v = lut[(w>>48)&0xF]
			bad |= v
			d[12] = uint16(v)
			v = lut[(w>>52)&0xF]
			bad |= v
			d[13] = uint16(v)
			v = lut[(w>>56)&0xF]
			bad |= v
			d[14] = uint16(v)
			v = lut[(w>>60)&0xF]
			bad |= v
			d[15] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(binary.BigEndian.Uint64(raw[l*8:]), 16, 16, 4, 0xF, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 16; i < len(dst) {
			w := binary.BigEndian.Uint64(raw[full*8:])
			for ; i < len(dst); i++ {
				idx := int(w & 0xF)
				w >>= 4
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil

	case 5:
		var lut [32]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 32; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 12
		var bad uint32
		for l := 0; l < full; l++ {
			w := binary.BigEndian.Uint64(raw[l*8:])
			d := dst[l*12 : l*12+12 : l*12+12]
			v := lut[w&0x1F]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>5)&0x1F]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>10)&0x1F]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>15)&0x1F]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>20)&0x1F]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>25)&0x1F]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>30)&0x1F]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>35)&0x1F]
			bad |= v
			d[7] = uint16(v)
			v = lut[(w>>40)&0x1F]
			bad |= v
			d[8] = uint16(v)
			v = lut[(w>>45)&0x1F]
			bad |= v
			d[9] = uint16(v)
			v = lut[(w>>50)&0x1F]
			bad |= v
			d[10] = uint16(v)
			v = lut[(w>>55)&0x1F]
			bad |= v
			d[11] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(binary.BigEndian.Uint64(raw[l*8:]), 12, 12, 5, 0x1F, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 12; i < len(dst) {
			w := binary.BigEndian.Uint64(raw[full*8:])
			for ; i < len(dst); i++ {
				idx := int(w & 0x1F)
				w >>= 5
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil

	case 6:
		var lut [64]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 64; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 10
		var bad uint32
		for l := 0; l < full; l++ {
			w := binary.BigEndian.Uint64(raw[l*8:])
			d := dst[l*10 : l*10+10 : l*10+10]
			v := lut[w&0x3F]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>6)&0x3F]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>12)&0x3F]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>18)&0x3F]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>24)&0x3F]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>30)&0x3F]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>36)&0x3F]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>42)&0x3F]
			bad |= v
			d[7] = uint16(v)
			v = lut[(w>>48)&0x3F]
			bad |= v
			d[8] = uint16(v)
			v = lut[(w>>54)&0x3F]
			bad |= v
			d[9] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(binary.BigEndian.Uint64(raw[l*8:]), 10, 10, 6, 0x3F, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 10; i < len(dst) {
			w := binary.BigEndian.Uint64(raw[full*8:])
			for ; i < len(dst); i++ {
				idx := int(w & 0x3F)
				w >>= 6
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil

	case 8:
		var lut [256]uint32
		for j := range lut {
			lut[j] = 0x10000
		}
		for j := 0; j < palLen && j < 256; j++ {
			lut[j] = uint32(ids[j])
		}
		full := len(dst) / 8
		var bad uint32
		for l := 0; l < full; l++ {
			w := binary.BigEndian.Uint64(raw[l*8:])
			d := dst[l*8 : l*8+8 : l*8+8]
			v := lut[w&0xFF]
			bad |= v
			d[0] = uint16(v)
			v = lut[(w>>8)&0xFF]
			bad |= v
			d[1] = uint16(v)
			v = lut[(w>>16)&0xFF]
			bad |= v
			d[2] = uint16(v)
			v = lut[(w>>24)&0xFF]
			bad |= v
			d[3] = uint16(v)
			v = lut[(w>>32)&0xFF]
			bad |= v
			d[4] = uint16(v)
			v = lut[(w>>40)&0xFF]
			bad |= v
			d[5] = uint16(v)
			v = lut[(w>>48)&0xFF]
			bad |= v
			d[6] = uint16(v)
			v = lut[(w>>56)&0xFF]
			bad |= v
			d[7] = uint16(v)
		}
		if bad&0x10000 != 0 {
			for l := 0; l < full; l++ {
				if err := findInvalidPaletteIndex(binary.BigEndian.Uint64(raw[l*8:]), 8, 8, 8, 0xFF, palLen); err != nil {
					return err
				}
			}
		}
		if i := full * 8; i < len(dst) {
			w := binary.BigEndian.Uint64(raw[full*8:])
			for ; i < len(dst); i++ {
				idx := int(w & 0xFF)
				w >>= 8
				if idx >= palLen {
					return fmt.Errorf("palette index %d out of range %d", idx, palLen)
				}
				dst[i] = ids[idx]
			}
		}
		return nil
	}

	mask := uint64(1)<<uint(bits) - 1
	uBits := uint(bits)
	uPalLen := uint(palLen)
	i := 0
	for l := 0; l < numLongs; l++ {
		w := binary.BigEndian.Uint64(raw[l*8:])
		end := i + perLong
		if end > len(dst) {
			end = len(dst)
		}
		for ; i < end; i++ {
			idx := uint(w & mask)
			w >>= uBits
			if idx >= uPalLen {
				return fmt.Errorf("palette index %d out of range %d", idx, palLen)
			}
			dst[i] = ids[idx]
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Fast streaming binary NBT chunk decoder
//
// decodeChunkNBTBytes decodes a named-NBT Anvil chunk payload directly into a
// *Chunk without constructing an intermediate *nbt.Compound DOM tree or
// allocating transient LongArrays, ByteArrays, or palette strings. Any exotic
// non-ASCII modified-UTF-8 key/identifier falls back cleanly via
// errFallbackToTree to nbt.UnmarshalNamed + nbtToChunkVersioned.
// ---------------------------------------------------------------------------

var (
	errFallbackToTree = errors.New("world: fallback to tree NBT decoder")
	errChunkNBTTrunc  = errors.New("nbt: truncated input")
	errChunkNBTBadTag = errors.New("nbt: unknown tag id")
	errChunkNBTNegLen = errors.New("nbt: negative length")
	errChunkNBTDeep   = errors.New("nbt: nesting exceeds limit")
)

const chunkNBTMaxDepth = 512

type chunkNBTReader struct {
	b     []byte
	pos   int
	depth int
}

func isPureASCIIBytes(b []byte) bool {
	for _, c := range b {
		if byte(c-1) >= 0x7F {
			return false
		}
	}
	return true
}

func (r *chunkNBTReader) u8() (byte, error) {
	if r.pos >= len(r.b) {
		return 0, errChunkNBTTrunc
	}
	v := r.b[r.pos]
	r.pos++
	return v, nil
}

func (r *chunkNBTReader) u16() (uint16, error) {
	if len(r.b)-r.pos < 2 {
		return 0, errChunkNBTTrunc
	}
	v := binary.BigEndian.Uint16(r.b[r.pos:])
	r.pos += 2
	return v, nil
}

func (r *chunkNBTReader) u32() (uint32, error) {
	if len(r.b)-r.pos < 4 {
		return 0, errChunkNBTTrunc
	}
	v := binary.BigEndian.Uint32(r.b[r.pos:])
	r.pos += 4
	return v, nil
}

func (r *chunkNBTReader) readRawString() ([]byte, error) {
	ln, err := r.u16()
	if err != nil {
		return nil, err
	}
	n := int(ln)
	if n > len(r.b)-r.pos {
		return nil, errChunkNBTTrunc
	}
	s := r.b[r.pos : r.pos+n]
	r.pos += n
	if !isPureASCIIBytes(s) {
		return nil, errFallbackToTree
	}
	return s, nil
}

func (r *chunkNBTReader) skipRawString() error {
	ln, err := r.u16()
	if err != nil {
		return err
	}
	n := int(ln)
	if n > len(r.b)-r.pos {
		return errChunkNBTTrunc
	}
	r.pos += n
	return nil
}

func (r *chunkNBTReader) readCount(width int) (int, error) {
	u, err := r.u32()
	if err != nil {
		return 0, err
	}
	cnt := int64(int32(u))
	if cnt < 0 {
		return 0, errChunkNBTNegLen
	}
	if cnt*int64(width) > int64(len(r.b)-r.pos) {
		return 0, errChunkNBTTrunc
	}
	return int(cnt), nil
}

func (r *chunkNBTReader) skipPayload(tagID byte) error {
	switch tagID {
	case nbt.TagByte:
		if len(r.b)-r.pos < 1 {
			return errChunkNBTTrunc
		}
		r.pos++
		return nil
	case nbt.TagShort:
		if len(r.b)-r.pos < 2 {
			return errChunkNBTTrunc
		}
		r.pos += 2
		return nil
	case nbt.TagInt, nbt.TagFloat:
		if len(r.b)-r.pos < 4 {
			return errChunkNBTTrunc
		}
		r.pos += 4
		return nil
	case nbt.TagLong, nbt.TagDouble:
		if len(r.b)-r.pos < 8 {
			return errChunkNBTTrunc
		}
		r.pos += 8
		return nil
	case nbt.TagByteArray:
		cnt, err := r.readCount(1)
		if err != nil {
			return err
		}
		r.pos += cnt
		return nil
	case nbt.TagString:
		return r.skipRawString()
	case nbt.TagIntArray:
		cnt, err := r.readCount(4)
		if err != nil {
			return err
		}
		r.pos += cnt * 4
		return nil
	case nbt.TagLongArray:
		cnt, err := r.readCount(8)
		if err != nil {
			return err
		}
		r.pos += cnt * 8
		return nil
	case nbt.TagList:
		if r.depth >= chunkNBTMaxDepth {
			return errChunkNBTDeep
		}
		r.depth++
		err := r.skipList()
		r.depth--
		return err
	case nbt.TagCompound:
		if r.depth >= chunkNBTMaxDepth {
			return errChunkNBTDeep
		}
		r.depth++
		err := r.skipCompound()
		r.depth--
		return err
	default:
		return errChunkNBTBadTag
	}
}

func (r *chunkNBTReader) skipList() error {
	elemID, err := r.u8()
	if err != nil {
		return err
	}
	u, err := r.u32()
	if err != nil {
		return err
	}
	cnt := int64(int32(u))
	if cnt < 0 {
		return errChunkNBTNegLen
	}
	if cnt == 0 {
		return nil
	}
	var fixed int
	switch elemID {
	case nbt.TagByte:
		fixed = 1
	case nbt.TagShort:
		fixed = 2
	case nbt.TagInt, nbt.TagFloat:
		fixed = 4
	case nbt.TagLong, nbt.TagDouble:
		fixed = 8
	}
	if fixed > 0 {
		if cnt*int64(fixed) > int64(len(r.b)-r.pos) {
			return errChunkNBTTrunc
		}
		r.pos += int(cnt) * fixed
		return nil
	}
	if elemID < nbt.TagByte || elemID > nbt.TagLongArray {
		return errChunkNBTBadTag
	}
	for i := int64(0); i < cnt; i++ {
		if err := r.skipPayload(elemID); err != nil {
			return err
		}
	}
	return nil
}

func (r *chunkNBTReader) skipCompound() error {
	for {
		tagID, err := r.u8()
		if err != nil {
			return err
		}
		if tagID == nbt.TagEnd {
			return nil
		}
		if err := r.skipRawString(); err != nil {
			return err
		}
		if err := r.skipPayload(tagID); err != nil {
			return err
		}
	}
}

// decodeSubTag unmarshals the payload starting at r.pos for tagID using
// nbt.UnmarshalPrefix and advances r.pos past it. Used only for non-empty
// optional metadata (block_entities, structures, block_ticks, fluid_ticks).
func (r *chunkNBTReader) decodeSubTag(tagID byte) (nbt.Tag, error) {
	start := r.pos
	if err := r.skipPayload(tagID); err != nil {
		return nil, err
	}
	end := r.pos
	tmp := make([]byte, 1+(end-start))
	tmp[0] = tagID
	copy(tmp[1:], r.b[start:end])
	tag, consumed, err := nbt.UnmarshalPrefix(tmp)
	if err != nil {
		return nil, err
	}
	if consumed != len(tmp) {
		return nil, errChunkNBTTrunc
	}
	return tag, nil
}

func decodeChunkNBTBytes(raw []byte, regionX, regionZ, localX, localZ int, requireGeneratorVersion bool) (*Chunk, error) {
	r := chunkNBTReader{b: raw}
	rootID, err := r.u8()
	if err != nil {
		return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", int32(regionX*32+localX), int32(regionZ*32+localZ), err)
	}
	if rootID != nbt.TagCompound {
		return nil, fmt.Errorf("world: chunk (%d,%d) root is not a compound", int32(regionX*32+localX), int32(regionZ*32+localZ))
	}
	if err := r.skipRawString(); err != nil {
		return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", int32(regionX*32+localX), int32(regionZ*32+localZ), err)
	}

	stateByIDOnce.Do(buildStateTable)
	initBiomeNames()

	wantX := int32(regionX*32 + localX)
	wantZ := int32(regionZ*32 + localZ)
	c := &Chunk{X: wantX, Z: wantZ, biome: BiomePlains}

	var (
		genVersion    int32
		cx, cz        int32
		hasYPos       bool
		yPosVal       int32
		hasLightOn    bool
		badLight      bool
		hasSections   bool
		sectionsCount int
		seenSections  [SectionCount]bool
		biomeSet      bool

		blockEntitiesTag nbt.Tag
		structuresTag    nbt.Tag
		blockTicksTag    nbt.Tag
		fluidTicksTag    nbt.Tag
	)

	r.depth = 1
	for {
		tagID, err := r.u8()
		if err != nil {
			return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
		}
		if tagID == nbt.TagEnd {
			break
		}
		key, err := r.readRawString()
		if err != nil {
			return nil, err
		}

		switch string(key) {
		case generatorVersionTag:
			if tagID == nbt.TagInt {
				u, err := r.u32()
				if err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
				genVersion = int32(u)
			} else {
				genVersion = 0
				if err := r.skipPayload(tagID); err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
			}
		case "xPos":
			if tagID == nbt.TagInt {
				u, err := r.u32()
				if err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
				cx = int32(u)
			} else {
				cx = 0
				if err := r.skipPayload(tagID); err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
			}
		case "zPos":
			if tagID == nbt.TagInt {
				u, err := r.u32()
				if err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
				cz = int32(u)
			} else {
				cz = 0
				if err := r.skipPayload(tagID); err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
			}
		case "yPos":
			if tagID == nbt.TagInt {
				u, err := r.u32()
				if err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
				hasYPos = true
				yPosVal = int32(u)
			} else {
				hasYPos = false
				if err := r.skipPayload(tagID); err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
			}
		case "isLightOn":
			if tagID == nbt.TagByte {
				v, err := r.u8()
				if err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
				hasLightOn = v != 0
			} else {
				hasLightOn = false
				if err := r.skipPayload(tagID); err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
			}
		case "sections":
			if hasSections {
				return nil, errFallbackToTree
			}
			hasSections = true
			if tagID != nbt.TagList {
				return nil, errors.New("world: chunk sections is not a compound list")
			}
			nSecs, secBadLight, err := r.readSections(c, &seenSections, &biomeSet)
			if err != nil {
				return nil, err
			}
			sectionsCount = nSecs
			if secBadLight {
				badLight = true
			}
		case "block_entities":
			if tagID == nbt.TagList && len(r.b)-r.pos >= 5 && binary.BigEndian.Uint32(r.b[r.pos+1:]) == 0 {
				r.pos += 5
				blockEntitiesTag = nil
			} else {
				tag, err := r.decodeSubTag(tagID)
				if err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
				blockEntitiesTag = tag
			}
		case "structures":
			if tagID == nbt.TagCompound {
				empty, err := r.trySkipEmptyStructures()
				if err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
				if empty {
					structuresTag = nil
					continue
				}
			}
			tag, err := r.decodeSubTag(tagID)
			if err != nil {
				return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
			}
			structuresTag = tag
		case "block_ticks":
			if tagID == nbt.TagList && len(r.b)-r.pos >= 5 && binary.BigEndian.Uint32(r.b[r.pos+1:]) == 0 {
				r.pos += 5
				blockTicksTag = nil
			} else {
				tag, err := r.decodeSubTag(tagID)
				if err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
				blockTicksTag = tag
			}
		case "fluid_ticks":
			if tagID == nbt.TagList && len(r.b)-r.pos >= 5 && binary.BigEndian.Uint32(r.b[r.pos+1:]) == 0 {
				r.pos += 5
				fluidTicksTag = nil
			} else {
				tag, err := r.decodeSubTag(tagID)
				if err != nil {
					return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
				}
				fluidTicksTag = tag
			}
		default:
			if err := r.skipPayload(tagID); err != nil {
				return nil, fmt.Errorf("world: decode chunk (%d,%d) NBT: %w", wantX, wantZ, err)
			}
		}
	}

	if requireGeneratorVersion && genVersion != generatorVersion {
		return nil, ErrChunkNotFound
	}
	if cx != wantX || cz != wantZ {
		return nil, fmt.Errorf("world: chunk coordinates (%d,%d) do not match region slot (%d,%d)", cx, cz, wantX, wantZ)
	}
	if !hasSections {
		return nil, errors.New("world: chunk NBT missing sections")
	}

	c.X = cx
	c.Z = cz
	c.lightReady = hasLightOn && !badLight
	if hasYPos && int(yPosVal) > minYSection && sectionsCount > 0 && sectionsCount < SectionCount {
		c.customBounds = true
		c.dimMinY = int(yPosVal) * 16
		c.dimHeight = sectionsCount * 16
	}
	if biomeSet && c.biome != BiomePlains {
		fillMissingBiomeSections(c, &seenSections)
	}

	if blockEntitiesTag != nil {
		structureBlockEntitiesFromNBT(c, nbt.NewCompound().Set("block_entities", blockEntitiesTag))
	}
	if structuresTag != nil {
		structuresFromNBT(c, nbt.NewCompound().Set("structures", structuresTag))
	}
	if blockTicksTag != nil {
		if list, ok := blockTicksTag.(nbt.List); ok {
			c.persistedTicks = append(c.persistedTicks, DecodeScheduledBlockTicksNBT(list, false)...)
		}
	}
	if fluidTicksTag != nil {
		if list, ok := fluidTicksTag.(nbt.List); ok {
			c.persistedTicks = append(c.persistedTicks, DecodeScheduledBlockTicksNBT(list, true)...)
		}
	}
	return c, nil
}

// trySkipEmptyStructures skips a "structures" compound with zero allocations if
// it contains only empty "starts" and/or "References" sub-compounds. If any
// non-empty structure data is present, it rewinds r.pos and returns (false, nil).
func (r *chunkNBTReader) trySkipEmptyStructures() (bool, error) {
	saved := r.pos
	for {
		tagID, err := r.u8()
		if err != nil {
			return false, err
		}
		if tagID == nbt.TagEnd {
			return true, nil
		}
		if err := r.skipRawString(); err != nil {
			return false, err
		}
		if tagID != nbt.TagCompound {
			r.pos = saved
			return false, nil
		}
		next, err := r.u8()
		if err != nil {
			return false, err
		}
		if next != nbt.TagEnd {
			r.pos = saved
			return false, nil
		}
	}
}

func (r *chunkNBTReader) readSections(c *Chunk, seenSections *[SectionCount]bool, biomeSet *bool) (int, bool, error) {
	elemID, err := r.u8()
	if err != nil {
		return 0, false, err
	}
	u, err := r.u32()
	if err != nil {
		return 0, false, err
	}
	cnt := int64(int32(u))
	if cnt < 0 {
		return 0, false, errChunkNBTNegLen
	}
	if elemID != nbt.TagCompound {
		return 0, false, errors.New("world: chunk sections is not a compound list")
	}
	if cnt > int64(len(r.b)-r.pos) {
		return 0, false, errChunkNBTTrunc
	}
	badLight := false
	nSecs := int(cnt)
	for idx := 0; idx < nSecs; idx++ {
		secBadLight, err := r.readSection(c, idx, seenSections, biomeSet)
		if err != nil {
			return 0, false, err
		}
		if secBadLight {
			badLight = true
		}
	}
	return nSecs, badLight, nil
}

func (r *chunkNBTReader) readSection(c *Chunk, index int, seenSections *[SectionCount]bool, biomeSet *bool) (bool, error) {
	var (
		hasY      bool
		yIdx      int
		si        int
		inBounds  bool
		deferred  bool
		bsPos     int = -1
		bsTagID   byte
		bioPos    int = -1
		bioTagID  byte
		skyPos    int = -1
		skyTagID  byte
		blkPos    int = -1
		blkTagID  byte
		hasBS     bool
		hasBiomes bool
		badLight  bool
	)

	for {
		tagID, err := r.u8()
		if err != nil {
			return false, err
		}
		if tagID == nbt.TagEnd {
			break
		}
		key, err := r.readRawString()
		if err != nil {
			return false, err
		}

		// If Y was already read and is out of chunk vertical bounds (e.g.
		// vanilla light-only sections at Y=-5 or Y=20), skip remaining fields.
		if hasY && !inBounds {
			if err := r.skipPayload(tagID); err != nil {
				return false, err
			}
			continue
		}

		switch string(key) {
		case "Y":
			if hasY {
				// Duplicate Y key in same section: fall back to tree decoder.
				return false, errFallbackToTree
			}
			switch tagID {
			case nbt.TagByte:
				v, err := r.u8()
				if err != nil {
					return false, err
				}
				yIdx = int(int8(v))
				hasY = true
			case nbt.TagShort:
				v, err := r.u16()
				if err != nil {
					return false, err
				}
				yIdx = int(int16(v))
				hasY = true
			case nbt.TagInt:
				v, err := r.u32()
				if err != nil {
					return false, err
				}
				yIdx = int(int32(v))
				hasY = true
			default:
				if err := r.skipPayload(tagID); err != nil {
					return false, err
				}
			}
			if hasY {
				si = yIdx - minYSection
				inBounds = si >= 0 && si < SectionCount
				if inBounds {
					if seenSections[si] {
						return false, fmt.Errorf("world: duplicate section Y %d", yIdx)
					}
					seenSections[si] = true
				}
			}

		case "block_states":
			if hasY && inBounds && !hasBS {
				hasBS = true
				if tagID != nbt.TagCompound {
					return false, fmt.Errorf("world: section Y %d block states: block_states is not a compound", yIdx)
				}
				if err := r.readBlockStatesStream(c, si); err != nil {
					if errors.Is(err, errFallbackToTree) {
						return false, err
					}
					return false, fmt.Errorf("world: section Y %d block states: %w", yIdx, err)
				}
			} else {
				// Either Y not seen yet or duplicate key: defer and decode after loop.
				bsPos = r.pos
				bsTagID = tagID
				deferred = true
				if err := r.skipPayload(tagID); err != nil {
					return false, err
				}
			}

		case "biomes":
			if hasY && inBounds && !hasBiomes {
				hasBiomes = true
				if tagID != nbt.TagCompound {
					return false, fmt.Errorf("world: section Y %d biomes: biomes is not a compound", yIdx)
				}
				if err := r.readBiomesStream(c, si, biomeSet); err != nil {
					if errors.Is(err, errFallbackToTree) {
						return false, err
					}
					return false, fmt.Errorf("world: section Y %d biomes: %w", yIdx, err)
				}
			} else {
				bioPos = r.pos
				bioTagID = tagID
				deferred = true
				if err := r.skipPayload(tagID); err != nil {
					return false, err
				}
			}

		case "SkyLight":
			if hasY && inBounds {
				if tagID == nbt.TagByteArray {
					cnt, err := r.readCount(1)
					if err != nil {
						return false, err
					}
					if cnt == 2048 {
						out := new([2048]byte)
						copy(out[:], r.b[r.pos:r.pos+2048])
						c.skyLight[si] = out
					} else {
						c.skyLight[si] = nil
						badLight = true
					}
					r.pos += cnt
				} else {
					c.skyLight[si] = nil
					badLight = true
					if err := r.skipPayload(tagID); err != nil {
						return false, err
					}
				}
			} else {
				skyPos = r.pos
				skyTagID = tagID
				deferred = true
				if err := r.skipPayload(tagID); err != nil {
					return false, err
				}
			}

		case "BlockLight":
			if hasY && inBounds {
				if tagID == nbt.TagByteArray {
					cnt, err := r.readCount(1)
					if err != nil {
						return false, err
					}
					if cnt == 2048 {
						out := new([2048]byte)
						copy(out[:], r.b[r.pos:r.pos+2048])
						c.blockLight[si] = out
					} else {
						c.blockLight[si] = nil
						badLight = true
					}
					r.pos += cnt
				} else {
					c.blockLight[si] = nil
					badLight = true
					if err := r.skipPayload(tagID); err != nil {
						return false, err
					}
				}
			} else {
				blkPos = r.pos
				blkTagID = tagID
				deferred = true
				if err := r.skipPayload(tagID); err != nil {
					return false, err
				}
			}

		default:
			if err := r.skipPayload(tagID); err != nil {
				return false, err
			}
		}
	}

	if !hasY {
		return false, fmt.Errorf("world: section %d has no valid Y", index)
	}
	if !inBounds {
		return false, nil
	}

	if deferred {
		endPos := r.pos
		if bsPos >= 0 {
			hasBS = true
			if bsTagID != nbt.TagCompound {
				return false, fmt.Errorf("world: section Y %d block states: block_states is not a compound", yIdx)
			}
			r.pos = bsPos
			if err := r.readBlockStatesStream(c, si); err != nil {
				if errors.Is(err, errFallbackToTree) {
					return false, err
				}
				return false, fmt.Errorf("world: section Y %d block states: %w", yIdx, err)
			}
		}
		if bioPos >= 0 {
			hasBiomes = true
			if bioTagID != nbt.TagCompound {
				return false, fmt.Errorf("world: section Y %d biomes: biomes is not a compound", yIdx)
			}
			r.pos = bioPos
			if err := r.readBiomesStream(c, si, biomeSet); err != nil {
				if errors.Is(err, errFallbackToTree) {
					return false, err
				}
				return false, fmt.Errorf("world: section Y %d biomes: %w", yIdx, err)
			}
		}
		if skyPos >= 0 {
			if skyTagID == nbt.TagByteArray {
				r.pos = skyPos
				cnt, err := r.readCount(1)
				if err != nil {
					return false, err
				}
				if cnt == 2048 {
					out := new([2048]byte)
					copy(out[:], r.b[r.pos:r.pos+2048])
					c.skyLight[si] = out
				} else {
					c.skyLight[si] = nil
					badLight = true
				}
			} else {
				c.skyLight[si] = nil
				badLight = true
			}
		}
		if blkPos >= 0 {
			if blkTagID == nbt.TagByteArray {
				r.pos = blkPos
				cnt, err := r.readCount(1)
				if err != nil {
					return false, err
				}
				if cnt == 2048 {
					out := new([2048]byte)
					copy(out[:], r.b[r.pos:r.pos+2048])
					c.blockLight[si] = out
				} else {
					c.blockLight[si] = nil
					badLight = true
				}
			} else {
				c.blockLight[si] = nil
				badLight = true
			}
		}
		r.pos = endPos
	}

	if !hasBS {
		return false, fmt.Errorf("world: section Y %d block states: missing block_states", yIdx)
	}
	if !hasBiomes {
		return false, fmt.Errorf("world: section Y %d biomes: missing biomes", yIdx)
	}
	return badLight, nil
}

func (r *chunkNBTReader) readBlockStatesStream(c *Chunk, si int) error {
	var (
		hasPal    bool
		idsBuf    [64]uint16
		ids       []uint16
		hasData   bool
		dataIsArr bool
		dataRaw   []byte
	)

	for {
		tagID, err := r.u8()
		if err != nil {
			return err
		}
		if tagID == nbt.TagEnd {
			break
		}
		key, err := r.readRawString()
		if err != nil {
			return err
		}
		switch string(key) {
		case "palette":
			hasPal = true
			if tagID != nbt.TagList {
				return errors.New("palette is not a compound list")
			}
			elemID, err := r.u8()
			if err != nil {
				return err
			}
			u, err := r.u32()
			if err != nil {
				return err
			}
			cnt := int64(int32(u))
			if cnt < 0 {
				return errChunkNBTNegLen
			}
			if elemID != nbt.TagCompound {
				return errors.New("palette is not a compound list")
			}
			if cnt == 0 || cnt > totalBlockStates {
				return fmt.Errorf("palette size %d out of range", cnt)
			}
			if cnt > int64(len(r.b)-r.pos) {
				return errChunkNBTTrunc
			}
			n := int(cnt)
			if n <= len(idsBuf) {
				ids = idsBuf[:0]
			} else {
				ids = make([]uint16, 0, n)
			}
			for i := 0; i < n; i++ {
				id, err := r.readBlockPaletteEntry(i)
				if err != nil {
					return err
				}
				ids = append(ids, id)
			}
		case "data":
			hasData = true
			if tagID == nbt.TagLongArray {
				cnt, err := r.readCount(8)
				if err != nil {
					return err
				}
				dataIsArr = true
				dataRaw = r.b[r.pos : r.pos+cnt*8]
				r.pos += cnt * 8
			} else {
				dataIsArr = false
				if err := r.skipPayload(tagID); err != nil {
					return err
				}
			}
		default:
			if err := r.skipPayload(tagID); err != nil {
				return err
			}
		}
	}

	if !hasPal {
		return errors.New("missing palette")
	}
	if len(ids) == 1 {
		id := ids[0]
		if id == StateAir {
			c.sections[si] = nil
			return nil
		}
		s := c.section(si)
		s[0] = id
		for n := 1; n < len(s); n *= 2 {
			copy(s[n:], s[:n])
		}
		return nil
	}
	if !hasData {
		return errors.New("multi-entry palette has no data")
	}
	if !dataIsArr {
		return errors.New("data is not a long array")
	}
	bits := blockStorageBits(len(ids))
	perLong := 64 / bits
	wantLongs := (sectionVol + perLong - 1) / perLong
	if len(dataRaw)/8 != wantLongs {
		return fmt.Errorf("packed data has %d longs, want %d", len(dataRaw)/8, wantLongs)
	}
	s := c.section(si)
	return unpackIndicesBytes(s[:], ids, dataRaw, bits)
}

func (r *chunkNBTReader) readBlockPaletteEntry(entryIndex int) (uint16, error) {
	var (
		hasName    bool
		validName  bool
		nameBytes  []byte
		hasProps   bool
		propsPos   int = -1
		propsTagID byte
		resolvedID uint16
		resolved   bool
	)

	for {
		tagID, err := r.u8()
		if err != nil {
			return 0, err
		}
		if tagID == nbt.TagEnd {
			break
		}
		key, err := r.readRawString()
		if err != nil {
			return 0, err
		}
		switch string(key) {
		case "Name":
			hasName = true
			if tagID == nbt.TagString {
				s, err := r.readRawString()
				if err != nil {
					return 0, err
				}
				nameBytes = s
				validName = len(s) > 0
			} else {
				validName = false
				if err := r.skipPayload(tagID); err != nil {
					return 0, err
				}
			}
		case "Properties":
			if hasName && validName && !hasProps && tagID == nbt.TagCompound {
				hasProps = true
				id, ok, err := r.resolvePropertiesCompound(nameBytes)
				if err != nil {
					return 0, err
				}
				resolvedID, resolved = id, ok
			} else {
				hasProps = true
				resolved = false
				propsPos = r.pos
				propsTagID = tagID
				if err := r.skipPayload(tagID); err != nil {
					return 0, err
				}
			}
		default:
			if err := r.skipPayload(tagID); err != nil {
				return 0, err
			}
		}
	}

	if !hasName {
		return 0, fmt.Errorf("palette entry %d has no Name", entryIndex)
	}
	if !validName {
		return 0, fmt.Errorf("palette entry %d has invalid Name", entryIndex)
	}
	if hasProps && !resolved && propsPos >= 0 && propsTagID == nbt.TagCompound {
		endPos := r.pos
		r.pos = propsPos
		id, ok, err := r.resolvePropertiesCompound(nameBytes)
		r.pos = endPos
		if err != nil {
			return 0, err
		}
		if !ok {
			return 0, fmt.Errorf("unknown block state %q", string(nameBytes))
		}
		return id, nil
	}
	if resolved {
		return resolvedID, nil
	}
	id, ok := defaultByName[string(nameBytes)]
	if !ok {
		return 0, fmt.Errorf("unknown block state %q", string(nameBytes))
	}
	return id, nil
}

func (r *chunkNBTReader) resolvePropertiesCompound(nameBytes []byte) (uint16, bool, error) {
	lookup := blockLookupByName[string(nameBytes)]
	if lookup == nil {
		if err := r.skipCompound(); err != nil {
			return 0, false, err
		}
		id, ok := defaultByName[string(nameBytes)]
		return id, ok, nil
	}

	nAxes := len(lookup.axes)
	if nAxes > 16 {
		return 0, false, errFallbackToTree
	}
	var axisVal [16]int
	var axisInvalid [16]bool
	for i := 0; i < nAxes; i++ {
		axisVal[i] = lookup.axes[i].defaultIdx
	}

	hasString := false
	for {
		tagID, err := r.u8()
		if err != nil {
			return 0, false, err
		}
		if tagID == nbt.TagEnd {
			break
		}
		key, err := r.readRawString()
		if err != nil {
			return 0, false, err
		}
		ai := -1
		for i := 0; i < nAxes; i++ {
			if lookup.axes[i].key == string(key) {
				ai = i
				break
			}
		}
		if tagID != nbt.TagString {
			if err := r.skipPayload(tagID); err != nil {
				return 0, false, err
			}
			if ai >= 0 {
				axisVal[ai] = lookup.axes[ai].defaultIdx
				axisInvalid[ai] = false
			}
			continue
		}
		val, err := r.readRawString()
		if err != nil {
			return 0, false, err
		}
		hasString = true
		if ai < 0 {
			continue
		}
		ax := &lookup.axes[ai]
		if ax.valueMap != nil {
			vi, ok := ax.valueMap[string(val)]
			if ok {
				axisVal[ai] = vi
				axisInvalid[ai] = false
			} else {
				axisInvalid[ai] = true
			}
		} else {
			found := -1
			for j, v := range ax.values {
				if v == string(val) {
					found = j
					break
				}
			}
			if found >= 0 {
				axisVal[ai] = found
				axisInvalid[ai] = false
			} else {
				axisInvalid[ai] = true
			}
		}
	}

	if !hasString {
		return lookup.defaultID, true, nil
	}
	idx := 0
	for i := 0; i < nAxes; i++ {
		if axisInvalid[i] {
			return lookup.defaultID, true, nil
		}
		idx += axisVal[i] * lookup.axes[i].stride
	}
	if idx < len(lookup.table) {
		if encoded := lookup.table[idx]; encoded != 0 {
			return encoded - 1, true, nil
		}
	}
	return lookup.defaultID, true, nil
}

func (r *chunkNBTReader) readBiomesStream(c *Chunk, si int, biomeSet *bool) error {
	var (
		hasPal    bool
		idsBuf    [totalBiomes]uint16
		idsLen    int
		hasData   bool
		dataIsArr bool
		dataRaw   []byte
	)

	for {
		tagID, err := r.u8()
		if err != nil {
			return err
		}
		if tagID == nbt.TagEnd {
			break
		}
		key, err := r.readRawString()
		if err != nil {
			return err
		}
		switch string(key) {
		case "palette":
			hasPal = true
			if tagID != nbt.TagList {
				return errors.New("palette is not a string list")
			}
			elemID, err := r.u8()
			if err != nil {
				return err
			}
			u, err := r.u32()
			if err != nil {
				return err
			}
			cnt := int64(int32(u))
			if cnt < 0 {
				return errChunkNBTNegLen
			}
			if elemID != nbt.TagString {
				return errors.New("palette is not a string list")
			}
			if cnt == 0 || cnt > totalBiomes {
				return fmt.Errorf("palette size %d out of range", cnt)
			}
			if cnt*2 > int64(len(r.b)-r.pos) {
				return errChunkNBTTrunc
			}
			idsLen = int(cnt)
			for i := 0; i < idsLen; i++ {
				name, err := r.readRawString()
				if err != nil {
					return err
				}
				id, found := biomeIDByNameMap[string(name)]
				if !found {
					return fmt.Errorf("unknown biome %q", string(name))
				}
				idsBuf[i] = id
			}
		case "data":
			hasData = true
			if tagID == nbt.TagLongArray {
				cnt, err := r.readCount(8)
				if err != nil {
					return err
				}
				dataIsArr = true
				dataRaw = r.b[r.pos : r.pos+cnt*8]
				r.pos += cnt * 8
			} else {
				dataIsArr = false
				if err := r.skipPayload(tagID); err != nil {
					return err
				}
			}
		default:
			if err := r.skipPayload(tagID); err != nil {
				return err
			}
		}
	}

	if !hasPal {
		return errors.New("missing palette")
	}
	ids := idsBuf[:idsLen]
	if len(ids) == 1 {
		if !*biomeSet {
			c.biome = ids[0]
			*biomeSet = true
			c.biomes[si] = nil
			return nil
		}
		if ids[0] == c.biome {
			c.biomes[si] = nil
			return nil
		}
		cells := new([biomeCellsPerSection]uint16)
		for i := range cells {
			cells[i] = ids[0]
		}
		c.biomes[si] = cells
		return nil
	}
	if !hasData {
		return errors.New("multi-entry palette has no data")
	}
	if !dataIsArr {
		return errors.New("data is not a long array")
	}
	bits := biomeStorageBits(len(ids))
	perLong := 64 / bits
	wantLongs := (biomeCellsPerSection + perLong - 1) / perLong
	if len(dataRaw)/8 != wantLongs {
		return fmt.Errorf("packed data has %d longs, want %d", len(dataRaw)/8, wantLongs)
	}
	cells := new([biomeCellsPerSection]uint16)
	if err := unpackIndicesBytes(cells[:], ids, dataRaw, bits); err != nil {
		return err
	}
	c.biomes[si] = cells
	return nil
}
