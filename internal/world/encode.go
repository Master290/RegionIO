package world

import (
	"encoding/binary"
	"math/bits"
	"sync"
	"sync/atomic"

	"regionio/internal/nbt"
	"regionio/internal/protocol"
)

// World vertical geometry for the overworld dimension type.
const (
	MinY         = -64
	WorldHeight  = 384
	SectionCount = WorldHeight / 16 // 24 sections
	sectionVol   = 16 * 16 * 16     // 4096 blocks
)

// Common block-state network IDs (from the generated block report).
// Surface-rule-relevant blocks are included so tests and parity checks can
// reference them by name; the full name→ID table lives in worldgen/blockids.go.
const (
	StateAir     uint16 = 0
	StateStone   uint16 = 1
	StateGrass   uint16 = 9
	StateDirt    uint16 = 10
	StateBedrock uint16 = 85
	StateWater   uint16 = 86
	StateLava    uint16 = 102
	StateSand    uint16 = 118
	StateGravel  uint16 = 124
	StateOakLog  uint16 = 137
	StateOakLeaf uint16 = 279

	// Surface-rule blocks (IDs captured from blocks.json 26.1.2).
	StateCoarseDirt   uint16 = 11
	StatePodzol       uint16 = 13
	StateRedSand      uint16 = 123
	StateSandstone    uint16 = 578
	StateSnow         uint16 = 6919 // snow, layers=1
	StateSnowBlock    uint16 = 6928
	StateIce          uint16 = 6927
	StateGlowstone    uint16 = 7016
	StateMycelium     uint16 = 8919
	StateTerracotta   uint16 = 12912
	StateRedSandstone uint16 = 13247
	StateCalcite      uint16 = 24687
	StatePowderSnow   uint16 = 24689
	StateVoidAir      uint16 = 15292
)

// BiomePlains is the network ID (registry index) of minecraft:plains.
const BiomePlains uint16 = 40

// totalBlockStates is one past the largest block-state ID; it sets the
// direct-palette bit width.
const totalBlockStates = 29873

// Biome-cell geometry for the overworld. A biome cell is biomeCellSize³ blocks
// (4×4×4), so each 16-block chunk section holds biomeCellsPerSection biome
// cells. totalBiomes is the size of the synchronized biome registry and sets
// the biome direct-palette bit width.
const (
	biomeCellSize        = 4
	biomeCellsXZ         = 16 / biomeCellSize                         // 4
	biomeCellsPerSection = biomeCellsXZ * biomeCellsXZ * biomeCellsXZ // 64
	totalBiomes          = 65                                         // synced minecraft:worldgen/biome registry size

	// maxBiomeLinearBits is the widest indirect (linear) biome palette the client
	// will read. Vanilla's SECTION_BIOMES strategy switches on the bit count with
	// `tableswitch {0..3}`: 0 is single-valued, 1-3 are linear, and everything
	// else falls through to the global palette — there is no hashmap tier for
	// biomes, unlike block states. Writing a linear palette at 4+ bits makes the
	// client read the container as global: it consumes no palette prefix and
	// re-reads the long array at bitsFor(totalBiomes), so the rest of the chunk
	// payload is misaligned.
	maxBiomeLinearBits = 3
)

// Chunk is a 16xWorldHeightx16 column of block states. Each section may carry a
// per-cell biome array (4×4×4); when biomes[si] is nil the section falls back to
// the column-wide biome field (used by flat/simple generators).
type Chunk struct {
	mu         sync.RWMutex
	revision   atomic.Uint64
	X, Z       int32
	sections   [SectionCount]*[sectionVol]uint16
	biomes     [SectionCount]*[biomeCellsPerSection]uint16
	skyLight   [SectionCount]*[2048]byte
	blockLight [SectionCount]*[2048]byte
	lightReady bool
	// lightValidated is runtime-only. Persisted arrays are ready to read but are
	// reconciled with current neighbor blocks once after entering a live cache.
	lightValidated bool
	biome          uint16 // fallback uniform biome when biomes[si] is nil

	// Custom dimension vertical bounds (when customBounds is true, e.g. Nether/End 0..256).
	customBounds           bool
	dimMinY                int
	dimHeight              int
	noSkylight             bool
	blockEntities          []StructureBlockEntity
	rawBlockEntities       []*nbt.Compound
	entities               []StructureEntity
	structureStarts        []StructureStartRecord
	intersectingStarts     []StructureStartRecord
	structureRefs          map[string][][2]int32
	persistedTicks         []ScheduledBlockTickEntry
	persistedFallingBlocks []FallingBlockEntitySnapshot
}

func (c *Chunk) minY() int {
	if c.customBounds {
		return c.dimMinY
	}
	return MinY
}

func (c *Chunk) worldHeight() int {
	if c.customBounds && c.dimHeight > 0 {
		return c.dimHeight
	}
	return WorldHeight
}

func (c *Chunk) maxY() int {
	return c.minY() + c.worldHeight()
}

func (c *Chunk) inSectionBounds(si int) bool {
	if !c.customBounds || c.dimHeight <= 0 {
		return si >= 0 && si < SectionCount
	}
	startSec, endSec := c.sectionBounds()
	return si >= startSec && si < endSec
}

func (c *Chunk) sectionBounds() (startSec, endSec int) {
	if !c.customBounds || c.dimHeight <= 0 {
		return 0, SectionCount
	}
	startSec = (c.dimMinY - MinY) >> 4
	if startSec < 0 {
		startSec = 0
	}
	endSec = startSec + (c.dimHeight >> 4)
	if endSec > SectionCount {
		endSec = SectionCount
	}
	return startSec, endSec
}

// ParityHeightmaps returns the three client heightmaps as absolute top-block Y
// values. It is used by the vanilla capture harness; wire encoding stores the
// same predicates in packed relative form.
func (c *Chunk) ParityHeightmaps() [3][256]int16 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	minY := int16(c.minY())
	surface, motion, noLeaves := c.heightmaps()
	var maps [3][256]int16
	for i := 0; i < 256; i++ {
		maps[0][i] = int16(surface[i]) + minY - 1
		maps[1][i] = int16(motion[i]) + minY - 1
		maps[2][i] = int16(noLeaves[i]) + minY - 1
	}
	return maps
}

// NewChunk returns an empty (all-air) chunk at (x, z) with the given biome.
func NewChunk(x, z int32, biome uint16) *Chunk {
	return &Chunk{X: x, Z: z, biome: biome}
}

// blockIndex maps local coordinates to the YZX-ordered section array index.
func blockIndex(lx, ly, lz int) int { return (ly&15)<<8 | (lz&15)<<4 | (lx & 15) }

// section returns section i, allocating it on first write.
func (c *Chunk) section(i int) *[sectionVol]uint16 {
	if c.sections[i] == nil {
		c.sections[i] = new([sectionVol]uint16)
	}
	return c.sections[i]
}

// GetBlock returns the block state at local (lx, lz) and world height y, or
// StateAir if the section is empty or y is out of range.
func (c *Chunk) GetBlock(lx, y, lz int) uint16 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.getBlock(lx, y, lz)
}

// getBlock is the lock-free form used while operating on a private snapshot.
func (c *Chunk) getBlock(lx, y, lz int) uint16 {
	si := (y - MinY) >> 4
	if !c.inSectionBounds(si) {
		return StateAir
	}
	s := c.sections[si]
	if s == nil {
		return StateAir
	}
	return s[blockIndex(lx, y, lz)]
}

// GetBiome returns the biome of the 4×4×4 cell containing block (lx, y, lz). It
// mirrors GetBlock: the per-section biome array if present, else the column's
// uniform fallback biome. Needed for on-disk chunk serialization.
func (c *Chunk) GetBiome(lx, y, lz int) uint16 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	si := (y - MinY) >> 4
	if !c.inSectionBounds(si) {
		return c.biome
	}
	b := c.biomes[si]
	if b == nil {
		return c.biome
	}
	return b[biomeIndex(lx, y, lz)]
}

// SetBlock sets the block at local (lx, lz) and absolute world height y.
func (c *Chunk) SetBlock(lx, y, lz int, state uint16) {
	_, changed := c.setBlock(lx, y, lz, state)
	if changed {
		c.mu.Lock()
		c.lightReady = false
		c.lightValidated = false
		c.mu.Unlock()
	}
}

// setBlockRaw writes to an unpublished chunk during generation. Generators call
// it only after their parallel sampling phases have joined and before the chunk
// enters Cache, avoiding a mutex operation for every solid terrain block.
func (c *Chunk) setBlockRaw(lx, y, lz int, state uint16) {
	si := (y - MinY) >> 4
	if !c.inSectionBounds(si) {
		return
	}
	c.section(si)[blockIndex(lx, y, lz)] = state
}

// setBlock changes a block and returns the resulting revision. The changed flag
// lets the cache avoid dirtying a chunk for a no-op client prediction.
func (c *Chunk) setBlock(lx, y, lz int, state uint16) (revision uint64, changed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	si := (y - MinY) >> 4
	if !c.inSectionBounds(si) {
		return c.revision.Load(), false
	}
	idx := blockIndex(lx, y, lz)
	s := c.section(si)
	if s[idx] == state {
		return c.revision.Load(), false
	}
	s[idx] = state
	return c.revision.Add(1), true
}

// biomeIndex maps a block within a section to its YZX-ordered 4×4×4 biome cell.
// Coordinates are folded into 0..15 (block coords) then divided to cell coords.
func biomeIndex(lx, ly, lz int) int {
	bx := (lx & 15) / biomeCellSize
	by := (ly & 15) / biomeCellSize
	bz := (lz & 15) / biomeCellSize
	return by<<(biomeCellsXZBits*2) | bz<<biomeCellsXZBits | bx
}

// biomeCellsXZBits is log2(biomeCellsXZ) for the YZX index assembly.
const biomeCellsXZBits = 2 // biomeCellsXZ=4 → 2 bits

// SetBiome sets the biome for the 4×4×4 cell containing block (lx, y, lz). The
// section's per-cell biome array is allocated lazily on first write. Any block
// in the cell shares its biome, matching the 4-block resolution vanilla uses.
func (c *Chunk) SetBiome(lx, y, lz int, biome uint16) {
	c.mu.Lock()
	defer c.mu.Unlock()
	si := (y - MinY) >> 4
	if !c.inSectionBounds(si) {
		return
	}
	if c.biomes[si] == nil {
		cells := new([biomeCellsPerSection]uint16)
		for i := range cells {
			cells[i] = c.biome
		}
		c.biomes[si] = cells
	}
	idx := biomeIndex(lx, y, lz)
	if c.biomes[si][idx] != biome {
		c.biomes[si][idx] = biome
		c.revision.Add(1)
	}
}

// Encode serializes the level_chunk_with_light body for this chunk.
func (c *Chunk) Encode() []byte {
	snapshot, _ := c.snapshot()
	return snapshot.encode()
}

// snapshot returns a detached, immutable copy and the revision it represents.
// Section arrays are copied so encoding and persistence never race block edits.
func (c *Chunk) snapshot() (*Chunk, uint64) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	revision := c.revision.Load()
	clone := &Chunk{
		X:            c.X,
		Z:            c.Z,
		biome:        c.biome,
		customBounds: c.customBounds,
		dimMinY:      c.dimMinY,
		dimHeight:    c.dimHeight,
		noSkylight:   c.noSkylight,
	}
	clone.revision.Store(revision)
	for i := 0; i < SectionCount; i++ {
		if c.sections[i] != nil {
			section := *c.sections[i]
			clone.sections[i] = &section
		}
		if c.biomes[i] != nil {
			biomes := *c.biomes[i]
			clone.biomes[i] = &biomes
		}
		if c.skyLight[i] != nil {
			light := *c.skyLight[i]
			clone.skyLight[i] = &light
		}
		if c.blockLight[i] != nil {
			light := *c.blockLight[i]
			clone.blockLight[i] = &light
		}
	}
	clone.lightReady = c.lightReady
	clone.lightValidated = c.lightValidated
	if len(c.blockEntities) > 0 {
		clone.blockEntities = make([]StructureBlockEntity, len(c.blockEntities))
		copy(clone.blockEntities, c.blockEntities)
	}
	if len(c.rawBlockEntities) > 0 {
		clone.rawBlockEntities = make([]*nbt.Compound, 0, len(c.rawBlockEntities))
		for _, rawBE := range c.rawBlockEntities {
			if rawBE != nil {
				clone.rawBlockEntities = append(clone.rawBlockEntities, CloneNBTCompound(rawBE))
			}
		}
	}
	if len(c.entities) > 0 {
		clone.entities = make([]StructureEntity, len(c.entities))
		copy(clone.entities, c.entities)
	}
	if len(c.structureStarts) > 0 {
		clone.structureStarts = cloneStructureStarts(c.structureStarts)
	}
	if len(c.intersectingStarts) > 0 {
		clone.intersectingStarts = cloneStructureStarts(c.intersectingStarts)
	}
	if len(c.persistedTicks) > 0 {
		clone.persistedTicks = make([]ScheduledBlockTickEntry, len(c.persistedTicks))
		copy(clone.persistedTicks, c.persistedTicks)
	}
	if len(c.persistedFallingBlocks) > 0 {
		clone.persistedFallingBlocks = make([]FallingBlockEntitySnapshot, len(c.persistedFallingBlocks))
		for i, fb := range c.persistedFallingBlocks {
			clone.persistedFallingBlocks[i] = fb.clone()
		}
	}
	if len(c.structureRefs) > 0 {
		clone.structureRefs = make(map[string][][2]int32, len(c.structureRefs))
		for k, v := range c.structureRefs {
			cp := make([][2]int32, len(v))
			copy(cp, v)
			clone.structureRefs[k] = cp
		}
	}
	return clone, revision
}

// currentRevision returns the latest mutation revision.
func (c *Chunk) currentRevision() uint64 {
	return c.revision.Load()
}

// maxPooledSecBufCap caps retained section scratch capacity in encodeScratchPool
// so an unusually large direct-palette chunk does not pin excess memory.
const maxPooledSecBufCap = 256 * 1024

// encodeScratch holds reusable per-encode working buffers so Chunk.encode()
// avoids per-section map, palette slice, and intermediate Writer allocations.
//
// blockIdx maps any uint16 block state ID to (paletteIndex + 1); 0 means unseen.
// After each section only the <= 256 entries recorded in palette[:paletteLen]
// are reset to 0, avoiding a 128 KiB clear per section.
type encodeScratch struct {
	blockIdx [65536]uint16
	mapped   [sectionVol]uint8
	palette  [256]uint16
	secBuf   []byte
}

var encodeScratchPool = sync.Pool{
	New: func() any {
		return &encodeScratch{
			secBuf: make([]byte, 0, 32768),
		}
	},
}

// encode serializes a detached snapshot.
func (c *Chunk) encode() []byte {
	scratch := encodeScratchPool.Get().(*encodeScratch)
	defer func() {
		if cap(scratch.secBuf) > maxPooledSecBufCap {
			scratch.secBuf = nil
		} else {
			scratch.secBuf = scratch.secBuf[:0]
		}
		encodeScratchPool.Put(scratch)
	}()

	startSec, endSec := c.sectionBounds()
	secBuf := scratch.secBuf[:0]
	highest := -1
	for i := startSec; i < endSec; i++ {
		var hasNonZero bool
		secBuf, hasNonZero = c.appendSection(secBuf, i, scratch)
		if hasNonZero {
			highest = i - startSec
		}
	}
	scratch.secBuf = secBuf

	// Pre-size the output Writer to match writeLight's exact section range so
	// the final packet buffer allocates once without over-allocating for
	// unemitted sky/block light sections above terrain.
	numWorldSecs := endSec - startSec
	totalLightSecs := numWorldSecs + 2
	if totalLightSecs > lightSections {
		totalLightSecs = lightSections
	}
	maxLightSection := highest + 2
	if maxLightSection < 0 {
		maxLightSection = 0
	}
	if maxLightSection >= totalLightSecs {
		maxLightSection = totalLightSecs - 1
	}
	lightArrays := 0
	for i := 0; i < numWorldSecs && i+1 <= maxLightSection; i++ {
		if !c.noSkylight && c.skyLight[startSec+i] != nil {
			lightArrays++
		}
		if c.blockLight[startSec+i] != nil {
			lightArrays++
		}
	}
	if !c.noSkylight && maxLightSection == totalLightSecs-1 {
		lightArrays++ // top sky-light section above world ceiling
	}
	// Header (8) + 3 heightmaps (908) + section length VarInt (5) + sections + light bitsets (64) + light arrays.
	estCap := 8 + 908 + 5 + len(secBuf) + 64 + lightArrays*2052
	if nBE := len(c.blockEntities) + len(c.rawBlockEntities); nBE > 0 {
		estCap += nBE * 64
	}

	w := protocol.NewWriter(estCap)
	w.Int32(c.X).Int32(c.Z)
	c.writeHeightmaps(w)

	// Section data is length-prefixed.
	w.VarInt(int32(len(secBuf)))
	w.Raw(secBuf)

	c.writeBlockEntities(w)
	c.writeLight(w)
	return w.Bytes()
}

// Heightmap.Types ids whose Usage is CLIENT. Vanilla sends exactly these three
// and no others.
const (
	hmWorldSurface           = 1
	hmMotionBlocking         = 4
	hmMotionBlockingNoLeaves = 5
)

// writeHeightmaps emits the three heightmaps the client is sent.
//
// They are not the same map, which is what this code used to assume. Each stops
// at a different block: WORLD_SURFACE at the first thing that is not air,
// MOTION_BLOCKING at the first thing that blocks movement or holds fluid, and
// MOTION_BLOCKING_NO_LEAVES at the first such thing that is not leaves. A
// flower, a torch, a sapling or a tree canopy separates them — the client uses
// MOTION_BLOCKING to place rain and snow particles and to decide where a
// fishing bobber lands, so a canopy reported as solid ground rains indoors.
func (c *Chunk) writeHeightmaps(w *protocol.Writer) {
	surface, motion, motionNoLeaves := c.heightmaps()
	w.VarInt(3)
	writePackedHeightmap(w, hmWorldSurface, &surface)
	writePackedHeightmap(w, hmMotionBlocking, &motion)
	writePackedHeightmap(w, hmMotionBlockingNoLeaves, &motionNoLeaves)
}

// writePackedHeightmap writes one heightmap entry (id, 37 longs of 9-bit heights,
// 7 values per long without spanning longs) directly into w with zero allocations.
func writePackedHeightmap(w *protocol.Writer, id int32, h *[256]uint16) {
	w.VarInt(id)
	w.VarInt(37)
	// 36 full longs (36 * 7 = 252 columns) + 1 final long (4 columns: 252..255).
	for l := 0; l < 36; l++ {
		base := l * 7
		v := uint64(h[base]&0x1FF) |
			uint64(h[base+1]&0x1FF)<<9 |
			uint64(h[base+2]&0x1FF)<<18 |
			uint64(h[base+3]&0x1FF)<<27 |
			uint64(h[base+4]&0x1FF)<<36 |
			uint64(h[base+5]&0x1FF)<<45 |
			uint64(h[base+6]&0x1FF)<<54
		w.Int64(int64(v))
	}
	v := uint64(h[252]&0x1FF) |
		uint64(h[253]&0x1FF)<<9 |
		uint64(h[254]&0x1FF)<<18 |
		uint64(h[255]&0x1FF)<<27
	w.Int64(int64(v))
}

// heightmaps walks sections from the highest non-nil section downward in
// cache-friendly YZX layer order, recording the first block in each column that
// satisfies each predicate. The stored value is one above the matching block,
// relative to the world floor — what Heightmap.setHeight writes — so 0 means
// the column has no matching block at all.
func (c *Chunk) heightmaps() (surface, motion, motionNoLeaves [256]uint16) {
	minY := c.minY()
	startSec, endSec := c.sectionBounds()

	// Skip all nil sections above the highest populated section immediately.
	topSec := endSec - 1
	for topSec >= startSec && c.sections[topSec] == nil {
		topSec--
	}
	if topSec < startSec {
		return surface, motion, motionNoLeaves
	}

	// Because blocksMotionNoLeaves implies blocksMotionOrFluid and !isAirState,
	// a column is finished as soon as its motionNoLeaves bit is set. Four 64-bit
	// masks cover all 256 columns (idx = lz*16 + lx, matching layer layout).
	var haveS, haveM, haveNL [4]uint64
	remaining := 256

	for si := topSec; si >= startSec && remaining > 0; si-- {
		s := c.sections[si]
		if s == nil {
			continue
		}
		baseY := MinY + si*16
		for ly := 15; ly >= 0 && remaining > 0; ly-- {
			h := uint16(baseY + ly + 1 - minY)
			layer := s[ly<<8 : ly<<8+256]
			for g := 0; g < 4; g++ {
				nlMask := haveNL[g]
				if nlMask == ^uint64(0) {
					continue
				}
				remMask := ^nlMask
				sMask := haveS[g]
				mMask := haveM[g]
				baseIdx := g << 6
				if remMask == ^uint64(0) {
					row := layer[baseIdx : baseIdx+64 : baseIdx+64]
					for k, state := range row {
						if isAirState(state) {
							continue
						}
						idx := baseIdx + k
						bit := uint64(1) << uint(k)
						if sMask&bit == 0 {
							surface[idx] = h
							sMask |= bit
						}
						f := stateFlags(state)
						if f&(flagBlocksMotion|flagFluid) != 0 {
							if mMask&bit == 0 {
								motion[idx] = h
								mMask |= bit
							}
							if f&flagLeaves == 0 {
								motionNoLeaves[idx] = h
								nlMask |= bit
								remaining--
							}
						}
					}
				} else {
					for remMask != 0 {
						k := bits.TrailingZeros64(remMask)
						remMask &= remMask - 1
						idx := baseIdx + k
						state := layer[idx]
						if isAirState(state) {
							continue
						}
						bit := uint64(1) << uint(k)
						if sMask&bit == 0 {
							surface[idx] = h
							sMask |= bit
						}
						f := stateFlags(state)
						if f&(flagBlocksMotion|flagFluid) != 0 {
							if mMask&bit == 0 {
								motion[idx] = h
								mMask |= bit
							}
							if f&flagLeaves == 0 {
								motionNoLeaves[idx] = h
								nlMask |= bit
								remaining--
							}
						}
					}
				}
				haveS[g] = sMask
				haveM[g] = mMask
				haveNL[g] = nlMask
			}
		}
	}
	return surface, motion, motionNoLeaves
}

// columnHeights returns the WORLD_SURFACE heightmap on its own, for the
// on-disk Heightmaps tag and the parity test.
func (c *Chunk) columnHeights() [256]uint16 {
	surface, _, _ := c.heightmaps()
	return surface
}

// packHeightmap packs 256 column heights at 9 bits each, 7 values per long,
// without spanning longs (37 longs).
func packHeightmap(h [256]uint16) []uint64 {
	out := make([]uint64, 37)
	for l := 0; l < 36; l++ {
		base := l * 7
		out[l] = uint64(h[base]&0x1FF) |
			uint64(h[base+1]&0x1FF)<<9 |
			uint64(h[base+2]&0x1FF)<<18 |
			uint64(h[base+3]&0x1FF)<<27 |
			uint64(h[base+4]&0x1FF)<<36 |
			uint64(h[base+5]&0x1FF)<<45 |
			uint64(h[base+6]&0x1FF)<<54
	}
	out[36] = uint64(h[252]&0x1FF) |
		uint64(h[253]&0x1FF)<<9 |
		uint64(h[254]&0x1FF)<<18 |
		uint64(h[255]&0x1FF)<<27
	return out
}

// appendSection emits one chunk section into dst: block count, fluid count,
// block paletted container, then biome paletted container. It also reports
// whether the section contains any state != StateAir (matching highestFilledSection).
func (c *Chunk) appendSection(dst []byte, i int, scratch *encodeScratch) ([]byte, bool) {
	s := c.sections[i]
	hasNonZero := false
	if s == nil {
		dst = binary.BigEndian.AppendUint16(dst, 0) // nonEmptyBlockCount
		dst = binary.BigEndian.AppendUint16(dst, 0) // fluidCount
		dst = appendSingleValued(dst, uint32(StateAir))
	} else {
		dst, hasNonZero = appendBlockSection(dst, s, scratch)
	}
	// Biome container: per-cell palette when present, else the uniform fallback.
	if b := c.biomes[i]; b != nil {
		dst = appendBiomePalette(dst, b)
	} else {
		dst = appendSingleValued(dst, uint32(c.biome))
	}
	return dst, hasNonZero
}

// appendBlockSection computes nonEmpty/fluid counts, discovers the palette in
// first-appearance order, and encodes the block-state paletted container in a
// single pass with zero heap allocations.
func appendBlockSection(dst []byte, s *[sectionVol]uint16, scratch *encodeScratch) ([]byte, bool) {
	first := s[0]
	var lastNonEmpty, lastFluid uint16
	if !isAirState(first) {
		lastNonEmpty = 1
		if stateFlags(first)&flagFluid != 0 {
			lastFluid = 1
		}
	}
	nonEmpty := lastNonEmpty
	fluid := lastFluid

	scratch.palette[0] = first
	scratch.blockIdx[first] = 1
	scratch.mapped[0] = 0
	paletteLen := 1
	lastV := first
	var lastSlot uint8
	direct := false

	for i := 1; i < sectionVol; i++ {
		v := s[i]
		if v == lastV {
			nonEmpty += lastNonEmpty
			fluid += lastFluid
			scratch.mapped[i] = lastSlot
			continue
		}
		lastV = v
		if !isAirState(v) {
			lastNonEmpty = 1
			if stateFlags(v)&flagFluid != 0 {
				lastFluid = 1
			} else {
				lastFluid = 0
			}
		} else {
			lastNonEmpty = 0
			lastFluid = 0
		}
		nonEmpty += lastNonEmpty
		fluid += lastFluid

		slot := scratch.blockIdx[v]
		if slot == 0 {
			if paletteLen == 256 {
				direct = true
				for j := i + 1; j < sectionVol; j++ {
					u := s[j]
					if !isAirState(u) {
						nonEmpty++
						if stateFlags(u)&flagFluid != 0 {
							fluid++
						}
					}
				}
				break
			}
			scratch.palette[paletteLen] = v
			paletteLen++
			slot = uint16(paletteLen)
			scratch.blockIdx[v] = slot
		}
		lastSlot = uint8(slot - 1)
		scratch.mapped[i] = lastSlot
	}

	// Reset only the slots touched in this section.
	for i := 0; i < paletteLen; i++ {
		scratch.blockIdx[scratch.palette[i]] = 0
	}

	dst = binary.BigEndian.AppendUint16(dst, nonEmpty)
	dst = binary.BigEndian.AppendUint16(dst, fluid)

	hasNonZero := direct || paletteLen > 1 || scratch.palette[0] != StateAir
	if !direct && paletteLen == 1 {
		return appendSingleValued(dst, uint32(scratch.palette[0])), hasNonZero
	}
	if direct {
		bpe := bitsFor(totalBlockStates)
		dst = append(dst, byte(bpe))
		return appendPackedUint16(dst, bpe, s[:]), true
	}

	bpe := bitsFor(paletteLen)
	if bpe < 4 {
		bpe = 4 // minimum for the indirect block format
	}
	dst = append(dst, byte(bpe))
	dst = protocol.AppendVarInt(dst, int32(paletteLen))
	for i := 0; i < paletteLen; i++ {
		dst = protocol.AppendVarInt(dst, int32(scratch.palette[i]))
	}
	return appendPackedMapped4096(dst, bpe, &scratch.mapped), hasNonZero
}

// sectionCounts is LevelChunkSection.recalcBlockCounts, restricted to the two
// counters that go on the wire: how many blocks are not air, and how many hold
// a fluid.
//
// The second one used to be written as a constant zero, with a comment calling
// it a reserved field. It is not reserved — a client told a section has no
// fluid skips that section when it looks for water to swim in or lava to burn
// on, and the aquifer means almost every section below sea level has some.
// Waterlogged blocks count, which is why the flag is per block state.
func sectionCounts(s *[sectionVol]uint16) (nonEmpty, fluid uint16) {
	for _, v := range s {
		if isAirState(v) {
			continue
		}
		nonEmpty++
		if stateFlags(v)&flagFluid != 0 {
			fluid++
		}
	}
	return nonEmpty, fluid
}

// appendSingleValued appends a bits-per-entry-0 paletted container (no data).
func appendSingleValued(dst []byte, value uint32) []byte {
	dst = append(dst, 0)
	return protocol.AppendVarInt(dst, int32(value))
}

// writeBiomePalette writes a biome paletted container over the 64 cells of a
// section. It mirrors writeBlockPalette but with biome-specific thresholds: the
// indirect palette allows a minimum of 1 bit per entry (vs 4 for blocks), and
// the direct form is used once the palette bit width exceeds the biome
// registry width.
func writeBiomePalette(w *protocol.Writer, s *[biomeCellsPerSection]uint16) {
	var buf [128]byte
	w.Raw(appendBiomePalette(buf[:0], s))
}

// appendBiomePalette encodes a 64-cell biome paletted container directly into
// dst using stack-only storage (at most 8 linear entries before direct mode).
func appendBiomePalette(dst []byte, s *[biomeCellsPerSection]uint16) []byte {
	var palette [8]uint16
	var mapped [biomeCellsPerSection]uint8
	palette[0] = s[0]
	paletteLen := 1
	direct := false

	for i := 1; i < biomeCellsPerSection; i++ {
		v := s[i]
		if v == palette[0] {
			mapped[i] = 0
			continue
		}
		found := -1
		for j := 1; j < paletteLen; j++ {
			if palette[j] == v {
				found = j
				break
			}
		}
		if found >= 0 {
			mapped[i] = uint8(found)
			continue
		}
		if paletteLen == 8 {
			direct = true
			break
		}
		palette[paletteLen] = v
		mapped[i] = uint8(paletteLen)
		paletteLen++
	}

	if !direct && paletteLen == 1 {
		return appendSingleValued(dst, uint32(palette[0]))
	}
	if direct {
		bpe := bitsFor(totalBiomes)
		dst = append(dst, byte(bpe))
		return appendPackedUint16(dst, bpe, s[:])
	}

	bpe := bitsFor(paletteLen)
	if bpe < 1 {
		bpe = 1 // minimum for the indirect biome format
	}
	dst = append(dst, byte(bpe))
	dst = protocol.AppendVarInt(dst, int32(paletteLen))
	for i := 0; i < paletteLen; i++ {
		dst = protocol.AppendVarInt(dst, int32(palette[i]))
	}
	return appendPackedUint8(dst, bpe, mapped[:])
}

// growBytes extends len(dst) by n bytes, growing capacity geometrically when needed.
func growBytes(dst []byte, n int) []byte {
	if cap(dst)-len(dst) < n {
		newCap := cap(dst) * 2
		if newCap < len(dst)+n {
			newCap = len(dst) + n
		}
		grown := make([]byte, len(dst), newCap)
		copy(grown, dst)
		dst = grown
	}
	return dst[:len(dst)+n]
}

// appendPackedMapped4096 packs 4096 pre-mapped palette indices at bpe in [4..8]
// into big-endian uint64 words (never spanning a long boundary).
func appendPackedMapped4096(dst []byte, bpe int, mapped *[sectionVol]uint8) []byte {
	switch bpe {
	case 4:
		// 16 entries per long, 256 exact longs (2048 bytes).
		off := len(dst)
		dst = growBytes(dst, 256*8)
		out := dst[off:]
		for l := 0; l < 256; l++ {
			m := mapped[l*16 : l*16+16 : l*16+16]
			v := uint64(m[0]) |
				uint64(m[1])<<4 |
				uint64(m[2])<<8 |
				uint64(m[3])<<12 |
				uint64(m[4])<<16 |
				uint64(m[5])<<20 |
				uint64(m[6])<<24 |
				uint64(m[7])<<28 |
				uint64(m[8])<<32 |
				uint64(m[9])<<36 |
				uint64(m[10])<<40 |
				uint64(m[11])<<44 |
				uint64(m[12])<<48 |
				uint64(m[13])<<52 |
				uint64(m[14])<<56 |
				uint64(m[15])<<60
			binary.BigEndian.PutUint64(out[l*8:], v)
		}
		return dst
	case 5:
		// 12 entries per long, 341 full longs + 1 tail long of 4 entries (342 longs).
		off := len(dst)
		dst = growBytes(dst, 342*8)
		out := dst[off:]
		for l := 0; l < 341; l++ {
			m := mapped[l*12 : l*12+12 : l*12+12]
			v := uint64(m[0]) |
				uint64(m[1])<<5 |
				uint64(m[2])<<10 |
				uint64(m[3])<<15 |
				uint64(m[4])<<20 |
				uint64(m[5])<<25 |
				uint64(m[6])<<30 |
				uint64(m[7])<<35 |
				uint64(m[8])<<40 |
				uint64(m[9])<<45 |
				uint64(m[10])<<50 |
				uint64(m[11])<<55
			binary.BigEndian.PutUint64(out[l*8:], v)
		}
		v := uint64(mapped[4092]) |
			uint64(mapped[4093])<<5 |
			uint64(mapped[4094])<<10 |
			uint64(mapped[4095])<<15
		binary.BigEndian.PutUint64(out[341*8:], v)
		return dst
	case 8:
		// 8 entries per long, 512 exact longs (4096 bytes).
		off := len(dst)
		dst = growBytes(dst, 512*8)
		out := dst[off:]
		for l := 0; l < 512; l++ {
			m := mapped[l*8 : l*8+8 : l*8+8]
			v := uint64(m[0]) |
				uint64(m[1])<<8 |
				uint64(m[2])<<16 |
				uint64(m[3])<<24 |
				uint64(m[4])<<32 |
				uint64(m[5])<<40 |
				uint64(m[6])<<48 |
				uint64(m[7])<<56
			binary.BigEndian.PutUint64(out[l*8:], v)
		}
		return dst
	default:
		return appendPackedUint8(dst, bpe, mapped[:])
	}
}

// appendPackedUint8 packs pre-mapped uint8 indices at bpe bits each into dst.
func appendPackedUint8(dst []byte, bpe int, vals []uint8) []byte {
	perLong := 64 / bpe
	count := len(vals)
	numLongs := (count + perLong - 1) / perLong
	off := len(dst)
	dst = growBytes(dst, numLongs*8)
	out := dst[off:]

	fullLongs := count / perLong
	idx := 0
	for l := 0; l < fullLongs; l++ {
		var packed uint64
		shift := uint(0)
		for j := 0; j < perLong; j++ {
			packed |= uint64(vals[idx]) << shift
			shift += uint(bpe)
			idx++
		}
		binary.BigEndian.PutUint64(out[l*8:], packed)
	}
	if idx < count {
		var packed uint64
		shift := uint(0)
		for idx < count {
			packed |= uint64(vals[idx]) << shift
			shift += uint(bpe)
			idx++
		}
		binary.BigEndian.PutUint64(out[fullLongs*8:], packed)
	}
	return dst
}

// appendPackedUint16 packs direct uint16 IDs at bpe bits each into dst.
func appendPackedUint16(dst []byte, bpe int, vals []uint16) []byte {
	perLong := 64 / bpe
	count := len(vals)
	numLongs := (count + perLong - 1) / perLong
	off := len(dst)
	dst = growBytes(dst, numLongs*8)
	out := dst[off:]

	mask := uint64(1)<<uint(bpe) - 1
	fullLongs := count / perLong
	idx := 0
	for l := 0; l < fullLongs; l++ {
		var packed uint64
		shift := uint(0)
		for j := 0; j < perLong; j++ {
			packed |= (uint64(vals[idx]) & mask) << shift
			shift += uint(bpe)
			idx++
		}
		binary.BigEndian.PutUint64(out[l*8:], packed)
	}
	if idx < count {
		var packed uint64
		shift := uint(0)
		for idx < count {
			packed |= (uint64(vals[idx]) & mask) << shift
			shift += uint(bpe)
			idx++
		}
		binary.BigEndian.PutUint64(out[fullLongs*8:], packed)
	}
	return dst
}

// bitsFor returns the bits needed to index n distinct values (min 1).
func bitsFor(n int) int {
	if n <= 1 {
		return 0
	}
	return bits.Len(uint(n - 1))
}
