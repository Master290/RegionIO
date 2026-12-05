package world

import (
	"encoding/binary"
	"errors"
	"fmt"

	"regionio/internal/nbt"
)

// store_decode.go decodes vanilla 26.1.2 Anvil chunk NBT back into in-memory
// Chunk values via both the *nbt.Compound tree decoder (nbtToChunkVersioned)
// and the zero-DOM streaming binary decoder (decodeChunkNBTBytes).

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
