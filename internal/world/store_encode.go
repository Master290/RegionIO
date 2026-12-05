package world

import (
	"encoding/binary"
	"sync"
	"sync/atomic"

	"regionio/internal/nbt"
)

// store_encode.go encodes in-memory Chunk values into vanilla 26.1.2 Anvil
// chunk NBT, both as an *nbt.Compound tree (chunkToNBT / sectionToNBT) and
// directly into a big-endian named-NBT byte stream (appendChunkNBT).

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
