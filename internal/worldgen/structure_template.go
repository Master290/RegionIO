package worldgen

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
	"sync"

	"regionio/internal/nbt"
)

// structure_template.go loads vanilla structure-template NBTs into palette-
// resolved block lists and transforms positions the way StructureTemplate does.
//
// The state resolver is injected because only the caller knows how names plus
// properties map onto the runtime's state IDs (surface rules know a subset,
// the full table knows everything).

// JigsawBlockTag holds the NBT attributes of a minecraft:jigsaw block inside a StructureTemplate.
type JigsawBlockTag struct {
	Orientation       string
	Name              string
	Target            string
	Pool              string
	FinalState        string
	Joint             string
	SelectionPriority int
	PlacementPriority int
}

// TemplateBlockInfo is one resolved template cell.
type TemplateBlockInfo struct {
	Pos    [3]int
	State  uint16
	HasNBT bool
	// Marker is the data-marker metadata string for structure_block blocks
	// with a nested NBT compound (e.g. "chest", "drowned"), empty otherwise.
	Marker                  string
	BlockName               string
	BlockProps              map[string]string
	Jigsaw                  *JigsawBlockTag
	IsRandomizableContainer bool
	NBT                     *nbt.Compound
}

// TemplateEntityInfo is one entity entry from a StructureTemplate's "entities" list.
type TemplateEntityInfo struct {
	Pos      [3]float64
	BlockPos [3]int
	ID       string
	NBT      *nbt.Compound
}

// LoadResolvedTemplate reads a template file from disk.
func LoadResolvedTemplate(path string, resolve func(name string, props map[string]string) (uint16, bool)) ([]TemplateBlockInfo, [3]int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, [3]int{}, err
	}
	data, release, err := readMaybeGzipPooled(raw)
	if err != nil {
		return nil, [3]int{}, err
	}
	defer release()
	return LoadResolvedTemplateBytes(data, resolve)
}

// EmbeddedStructureTemplate reads a template from the embedded structure archive
// by its resource-path name, e.g. "ruined_portal/portal_1" or "village/plains/houses/plains_small_house_1".
func EmbeddedStructureTemplate(name string) ([]byte, error) {
	if b, ok := EmbeddedStructureTemplateZip(name); ok {
		return b, nil
	}
	return nil, fmt.Errorf("embedded structure template %q: %w", name, os.ErrNotExist)
}

type resolvedPaletteEntry struct {
	id    uint16
	valid bool
	name  string
	props map[string]string
}

func parsePaletteList(tag nbt.List, resolve func(name string, props map[string]string) (uint16, bool)) []resolvedPaletteEntry {
	palette := make([]resolvedPaletteEntry, 0, len(tag.Elems))
	for _, entry := range tag.Elems {
		stateComp, ok := entry.(*nbt.Compound)
		if !ok {
			palette = append(palette, resolvedPaletteEntry{})
			continue
		}
		name := ""
		if nameTag, ok := stateComp.Get("Name"); ok {
			name = string(nameTag.(nbt.String))
		}
		var props map[string]string
		if propTag, ok := stateComp.Get("Properties"); ok {
			if propComp, isCompound := propTag.(*nbt.Compound); isCompound {
				keys := propComp.Keys()
				if len(keys) > 0 {
					props = make(map[string]string, len(keys))
					for _, key := range keys {
						if v, ok := propComp.Get(key); ok {
							props[key] = string(v.(nbt.String))
						}
					}
				}
			}
		}
		id, valid := resolve(name, props)
		palette = append(palette, resolvedPaletteEntry{
			id:    id,
			valid: valid,
			name:  name,
			props: props,
		})
	}
	return palette
}

func nbtStringOr(nc *nbt.Compound, key, def string) string {
	if v, ok := nc.Get(key); ok {
		if s, isStr := v.(nbt.String); isStr && string(s) != "" {
			return string(s)
		}
	}
	return def
}

func nbtIntOr(nc *nbt.Compound, key string, def int) int {
	if v, ok := nc.Get(key); ok {
		switch iv := v.(type) {
		case nbt.Int:
			return int(iv)
		case nbt.Short:
			return int(iv)
		case nbt.Byte:
			return int(iv)
		case nbt.Long:
			return int(iv)
		}
	}
	return def
}

func isRandomizableContainerBlock(name string) bool {
	switch name {
	case "minecraft:chest", "minecraft:trapped_chest", "minecraft:barrel",
		"minecraft:dispenser", "minecraft:dropper", "minecraft:hopper",
		"minecraft:furnace", "minecraft:blast_furnace", "minecraft:smoker",
		"minecraft:brewing_stand", "minecraft:shulker_box", "minecraft:decorated_pot",
		"minecraft:crafter":
		return true
	}
	return false
}

// LoadResolvedTemplateFullBytes parses a template NBT in a single pass, returning
// all resolved block palettes, template entities, and the template bounding size.
func LoadResolvedTemplateFullBytes(raw []byte, resolve func(name string, props map[string]string) (uint16, bool)) ([][]TemplateBlockInfo, []TemplateEntityInfo, [3]int, error) {
	data, release, err := readMaybeGzipPooled(raw)
	if err != nil {
		return nil, nil, [3]int{}, err
	}
	defer release()
	if palettes, entities, size, ok := fastParseTemplateNBT(data, resolve, true, true); ok {
		return palettes, entities, size, nil
	}
	_, root, err := nbt.UnmarshalNamed(data)
	if err != nil {
		return nil, nil, [3]int{}, err
	}
	comp, ok := root.(*nbt.Compound)
	if !ok {
		return nil, nil, [3]int{}, fmt.Errorf("template root is not a compound")
	}
	palettes, size := parseTemplatePalettesFromCompound(comp, resolve)
	entities := parseTemplateEntitiesFromCompound(comp)
	return palettes, entities, size, nil
}

// LoadResolvedTemplatePalettesBytes parses a template NBT (handling both single
// "palette" and multi-palette "palettes") into one []TemplateBlockInfo per palette.
func LoadResolvedTemplatePalettesBytes(raw []byte, resolve func(name string, props map[string]string) (uint16, bool)) ([][]TemplateBlockInfo, [3]int, error) {
	data, release, err := readMaybeGzipPooled(raw)
	if err != nil {
		return nil, [3]int{}, err
	}
	defer release()
	if palettes, _, size, ok := fastParseTemplateNBT(data, resolve, true, false); ok {
		return palettes, size, nil
	}
	_, root, err := nbt.UnmarshalNamed(data)
	if err != nil {
		return nil, [3]int{}, err
	}
	comp, ok := root.(*nbt.Compound)
	if !ok {
		return nil, [3]int{}, fmt.Errorf("template root is not a compound")
	}
	out, size := parseTemplatePalettesFromCompound(comp, resolve)
	return out, size, nil
}

func buildJigsawBlockTag(pe resolvedPaletteEntry, nc *nbt.Compound) *JigsawBlockTag {
	orient := pe.props["orientation"]
	if orient == "" {
		orient = "north_up"
	}
	joint := nbtStringOr(nc, "joint", "")
	if joint != "rollable" && joint != "aligned" {
		if orient == "up_north" || orient == "up_east" || orient == "up_south" || orient == "up_west" ||
			orient == "down_north" || orient == "down_east" || orient == "down_south" || orient == "down_west" {
			joint = "rollable"
		} else {
			joint = "aligned"
		}
	}
	return &JigsawBlockTag{
		Orientation:       orient,
		Name:              nbtStringOr(nc, "name", "minecraft:empty"),
		Target:            nbtStringOr(nc, "target", "minecraft:empty"),
		Pool:              nbtStringOr(nc, "pool", "minecraft:empty"),
		FinalState:        nbtStringOr(nc, "final_state", "minecraft:air"),
		Joint:             joint,
		SelectionPriority: nbtIntOr(nc, "selection_priority", 0),
		PlacementPriority: nbtIntOr(nc, "placement_priority", 0),
	}
}

func parseTemplatePalettesFromCompound(comp *nbt.Compound, resolve func(name string, props map[string]string) (uint16, bool)) ([][]TemplateBlockInfo, [3]int) {
	var size [3]int
	if rawTag, ok := comp.Get("size"); ok {
		if tag, isList := rawTag.(nbt.List); isList && len(tag.Elems) == 3 {
			size[0] = int(tag.Elems[0].(nbt.Int))
			size[1] = int(tag.Elems[1].(nbt.Int))
			size[2] = int(tag.Elems[2].(nbt.Int))
		}
	}

	var palettes [][]resolvedPaletteEntry
	if rawPalettes, ok := comp.Get("palettes"); ok {
		if palList, isList := rawPalettes.(nbt.List); isList {
			for _, pElem := range palList.Elems {
				if subList, ok := pElem.(nbt.List); ok {
					palettes = append(palettes, parsePaletteList(subList, resolve))
				}
			}
		}
	}
	if len(palettes) == 0 {
		if rawTag, ok := comp.Get("palette"); ok {
			if tag, isList := rawTag.(nbt.List); isList {
				palettes = append(palettes, parsePaletteList(tag, resolve))
			}
		}
	}
	if len(palettes) == 0 {
		return nil, size
	}

	out := make([][]TemplateBlockInfo, len(palettes))
	if rawTag, ok := comp.Get("blocks"); ok {
		if tag, isList := rawTag.(nbt.List); isList {
			for pIdx, palette := range palettes {
				blocks := make([]TemplateBlockInfo, 0, len(tag.Elems))
				for _, entry := range tag.Elems {
					blockComp, ok := entry.(*nbt.Compound)
					if !ok {
						continue
					}
					stateIdx := nbt.Int(0)
					if stateTag, ok := blockComp.Get("state"); ok {
						stateIdx = stateTag.(nbt.Int)
					}
					var pos [3]int
					if posTag, ok := blockComp.Get("pos"); ok {
						if posList, isList := posTag.(nbt.List); isList && len(posList.Elems) == 3 {
							pos[0] = int(posList.Elems[0].(nbt.Int))
							pos[1] = int(posList.Elems[1].(nbt.Int))
							pos[2] = int(posList.Elems[2].(nbt.Int))
						}
					}
					if int(stateIdx) < 0 || int(stateIdx) >= len(palette) || !palette[stateIdx].valid {
						continue
					}
					pe := palette[stateIdx]
					info := TemplateBlockInfo{
						Pos:        pos,
						State:      pe.id,
						BlockName:  pe.name,
						BlockProps: pe.props,
					}
					if nbtTag, hasNBT := blockComp.Get("nbt"); hasNBT {
						info.HasNBT = true
						info.IsRandomizableContainer = isRandomizableContainerBlock(pe.name)
						if nc, isCompound := nbtTag.(*nbt.Compound); isCompound {
							info.NBT = nc
							if mt, ok := nc.Get("metadata"); ok {
								info.Marker = string(mt.(nbt.String))
							}
							if pe.name == "minecraft:jigsaw" {
								info.Jigsaw = buildJigsawBlockTag(pe, nc)
							}
						}
					}
					blocks = append(blocks, info)
				}
				out[pIdx] = blocks
			}
		}
	}
	return out, size
}

// LoadResolvedTemplateEntitiesBytes parses the "entities" list of a StructureTemplate NBT.
func LoadResolvedTemplateEntitiesBytes(raw []byte) ([]TemplateEntityInfo, error) {
	data, release, err := readMaybeGzipPooled(raw)
	if err != nil {
		return nil, err
	}
	defer release()
	if _, entities, _, ok := fastParseTemplateNBT(data, nil, false, true); ok {
		return entities, nil
	}
	_, root, err := nbt.UnmarshalNamed(data)
	if err != nil {
		return nil, err
	}
	comp, ok := root.(*nbt.Compound)
	if !ok {
		return nil, fmt.Errorf("template root is not a compound")
	}
	return parseTemplateEntitiesFromCompound(comp), nil
}

func parseTemplateEntitiesFromCompound(comp *nbt.Compound) []TemplateEntityInfo {
	rawTag, ok := comp.Get("entities")
	if !ok {
		return nil
	}
	tag, isList := rawTag.(nbt.List)
	if !isList || len(tag.Elems) == 0 {
		return nil
	}
	out := make([]TemplateEntityInfo, 0, len(tag.Elems))
	for _, entry := range tag.Elems {
		ec, ok := entry.(*nbt.Compound)
		if !ok {
			continue
		}
		var info TemplateEntityInfo
		if posTag, ok := ec.Get("pos"); ok {
			if posList, isList := posTag.(nbt.List); isList && len(posList.Elems) == 3 {
				for i := 0; i < 3; i++ {
					switch v := posList.Elems[i].(type) {
					case nbt.Double:
						info.Pos[i] = float64(v)
					case nbt.Float:
						info.Pos[i] = float64(v)
					}
				}
			}
		}
		if bpTag, ok := ec.Get("blockPos"); ok {
			if bpList, isList := bpTag.(nbt.List); isList && len(bpList.Elems) == 3 {
				for i := 0; i < 3; i++ {
					if iv, ok := bpList.Elems[i].(nbt.Int); ok {
						info.BlockPos[i] = int(iv)
					}
				}
			}
		}
		if nbtTag, ok := ec.Get("nbt"); ok {
			if nc, isCompound := nbtTag.(*nbt.Compound); isCompound {
				info.NBT = nc
				info.ID = nbtStringOr(nc, "id", "")
			}
		}
		if info.ID != "" {
			out = append(out, info)
		}
	}
	return out
}

// LoadResolvedTemplateBytes parses template NBT already in memory.
func LoadResolvedTemplateBytes(raw []byte, resolve func(name string, props map[string]string) (uint16, bool)) ([]TemplateBlockInfo, [3]int, error) {
	palettes, size, err := LoadResolvedTemplatePalettesBytes(raw, resolve)
	if err != nil {
		return nil, [3]int{}, err
	}
	if len(palettes) == 0 {
		return nil, size, nil
	}
	return palettes[0], size, nil
}

// --- Fast streaming binary NBT parser for StructureTemplate ---

type rawTemplateBlock struct {
	pos      [3]int32
	stateIdx int32
	nbtIdx   int32 // -1: no nbt tag, -2: non-compound nbt tag, >=0: index into nbts
}

var (
	gzipReaderPool = sync.Pool{}
	gzipBufPool    = sync.Pool{
		New: func() any {
			return new(bytes.Buffer)
		},
	}
	rawBlockSlicePool = sync.Pool{
		New: func() any {
			s := make([]rawTemplateBlock, 0, 512)
			return &s
		},
	}
)

func readMaybeGzipPooled(b []byte) ([]byte, func(), error) {
	if len(b) < 2 || b[0] != 0x1f || b[1] != 0x8b {
		return b, func() {}, nil
	}
	var gr *gzip.Reader
	var err error
	if pooled := gzipReaderPool.Get(); pooled != nil {
		gr = pooled.(*gzip.Reader)
		err = gr.Reset(bytes.NewReader(b))
	} else {
		gr, err = gzip.NewReader(bytes.NewReader(b))
	}
	if err != nil {
		return nil, nil, err
	}
	buf := gzipBufPool.Get().(*bytes.Buffer)
	buf.Reset()
	if len(b) >= 18 {
		isize := int(binary.LittleEndian.Uint32(b[len(b)-4:]))
		if isize > len(b) && isize <= 16<<20 {
			buf.Grow(isize + bytes.MinRead)
		}
	}
	_, readErr := buf.ReadFrom(gr)
	closeErr := gr.Close()
	gzipReaderPool.Put(gr)
	if readErr != nil {
		buf.Reset()
		gzipBufPool.Put(buf)
		return nil, nil, readErr
	}
	if closeErr != nil {
		buf.Reset()
		gzipBufPool.Put(buf)
		return nil, nil, closeErr
	}
	release := func() {
		if buf.Cap() <= 4<<20 {
			buf.Reset()
			gzipBufPool.Put(buf)
		}
	}
	return buf.Bytes(), release, nil
}

type tmplNBTReader struct {
	b      []byte
	pos    int
	subBuf []byte
}

func isPureASCIIBytes(b []byte) bool {
	for _, c := range b {
		if byte(c-1) >= 0x7F {
			return false
		}
	}
	return true
}

func (r *tmplNBTReader) readU8() (byte, bool) {
	if r.pos >= len(r.b) {
		return 0, false
	}
	v := r.b[r.pos]
	r.pos++
	return v, true
}

func (r *tmplNBTReader) readU16() (int, bool) {
	if r.pos+2 > len(r.b) {
		return 0, false
	}
	v := int(binary.BigEndian.Uint16(r.b[r.pos:]))
	r.pos += 2
	return v, true
}

func (r *tmplNBTReader) readI32() (int32, bool) {
	if r.pos+4 > len(r.b) {
		return 0, false
	}
	v := int32(binary.BigEndian.Uint32(r.b[r.pos:]))
	r.pos += 4
	return v, true
}

func (r *tmplNBTReader) readRawString() ([]byte, bool) {
	n, ok := r.readU16()
	if !ok || r.pos+n > len(r.b) {
		return nil, false
	}
	s := r.b[r.pos : r.pos+n]
	r.pos += n
	return s, true
}

func (r *tmplNBTReader) readASCIIString() (string, bool) {
	raw, ok := r.readRawString()
	if !ok || !isPureASCIIBytes(raw) {
		return "", false
	}
	return string(raw), true
}

func (r *tmplNBTReader) skipPayload(tagID byte, depth int) bool {
	if depth > 512 {
		return false
	}
	switch tagID {
	case nbt.TagEnd:
		return true
	case nbt.TagByte:
		if r.pos+1 > len(r.b) {
			return false
		}
		r.pos++
		return true
	case nbt.TagShort:
		if r.pos+2 > len(r.b) {
			return false
		}
		r.pos += 2
		return true
	case nbt.TagInt, nbt.TagFloat:
		if r.pos+4 > len(r.b) {
			return false
		}
		r.pos += 4
		return true
	case nbt.TagLong, nbt.TagDouble:
		if r.pos+8 > len(r.b) {
			return false
		}
		r.pos += 8
		return true
	case nbt.TagByteArray:
		n, ok := r.readI32()
		if !ok || n < 0 || r.pos+int(n) > len(r.b) {
			return false
		}
		r.pos += int(n)
		return true
	case nbt.TagString:
		n, ok := r.readU16()
		if !ok || r.pos+n > len(r.b) {
			return false
		}
		r.pos += n
		return true
	case nbt.TagIntArray:
		n, ok := r.readI32()
		if !ok || n < 0 || int64(n)*4 > int64(len(r.b)-r.pos) {
			return false
		}
		r.pos += int(n) * 4
		return true
	case nbt.TagLongArray:
		n, ok := r.readI32()
		if !ok || n < 0 || int64(n)*8 > int64(len(r.b)-r.pos) {
			return false
		}
		r.pos += int(n) * 8
		return true
	case nbt.TagList:
		elemID, ok := r.readU8()
		if !ok {
			return false
		}
		n, ok := r.readI32()
		if !ok || n < 0 {
			return false
		}
		switch elemID {
		case nbt.TagEnd:
			return n == 0
		case nbt.TagByte:
			if int64(n) > int64(len(r.b)-r.pos) {
				return false
			}
			r.pos += int(n)
			return true
		case nbt.TagShort:
			if int64(n)*2 > int64(len(r.b)-r.pos) {
				return false
			}
			r.pos += int(n) * 2
			return true
		case nbt.TagInt, nbt.TagFloat:
			if int64(n)*4 > int64(len(r.b)-r.pos) {
				return false
			}
			r.pos += int(n) * 4
			return true
		case nbt.TagLong, nbt.TagDouble:
			if int64(n)*8 > int64(len(r.b)-r.pos) {
				return false
			}
			r.pos += int(n) * 8
			return true
		default:
			for i := int32(0); i < n; i++ {
				if !r.skipPayload(elemID, depth+1) {
					return false
				}
			}
			return true
		}
	case nbt.TagCompound:
		for {
			tid, ok := r.readU8()
			if !ok {
				return false
			}
			if tid == nbt.TagEnd {
				return true
			}
			if _, ok := r.readRawString(); !ok {
				return false
			}
			if !r.skipPayload(tid, depth+1) {
				return false
			}
		}
	default:
		return false
	}
}

func (r *tmplNBTReader) decodeSubCompound() (*nbt.Compound, bool) {
	start := r.pos
	if !r.skipPayload(nbt.TagCompound, 1) {
		return nil, false
	}
	end := r.pos
	need := 1 + (end - start)
	if cap(r.subBuf) < need {
		r.subBuf = make([]byte, need)
	} else {
		r.subBuf = r.subBuf[:need]
	}
	r.subBuf[0] = nbt.TagCompound
	copy(r.subBuf[1:], r.b[start:end])
	tag, _, err := nbt.UnmarshalPrefix(r.subBuf)
	if err != nil {
		return nil, false
	}
	nc, ok := tag.(*nbt.Compound)
	return nc, ok
}

func (r *tmplNBTReader) readPaletteList(resolve func(name string, props map[string]string) (uint16, bool)) ([]resolvedPaletteEntry, bool) {
	elemID, ok := r.readU8()
	if !ok {
		return nil, false
	}
	count, ok := r.readI32()
	if !ok || count < 0 {
		return nil, false
	}
	if count == 0 {
		return nil, true
	}
	if elemID != nbt.TagCompound {
		return nil, false
	}
	palette := make([]resolvedPaletteEntry, 0, count)
	for i := int32(0); i < count; i++ {
		var name string
		var props map[string]string
		for {
			tid, ok := r.readU8()
			if !ok {
				return nil, false
			}
			if tid == nbt.TagEnd {
				break
			}
			key, ok := r.readRawString()
			if !ok {
				return nil, false
			}
			if len(key) == 4 && string(key) == "Name" {
				if tid != nbt.TagString {
					return nil, false
				}
				s, ok := r.readASCIIString()
				if !ok {
					return nil, false
				}
				name = s
			} else if len(key) == 10 && string(key) == "Properties" {
				if tid != nbt.TagCompound {
					return nil, false
				}
				for {
					ptid, ok := r.readU8()
					if !ok {
						return nil, false
					}
					if ptid == nbt.TagEnd {
						break
					}
					pk, ok := r.readASCIIString()
					if !ok {
						return nil, false
					}
					if ptid != nbt.TagString {
						return nil, false
					}
					pv, ok := r.readASCIIString()
					if !ok {
						return nil, false
					}
					if props == nil {
						props = make(map[string]string, 4)
					}
					props[pk] = pv
				}
			} else {
				if !r.skipPayload(tid, 2) {
					return nil, false
				}
			}
		}
		id, valid := resolve(name, props)
		palette = append(palette, resolvedPaletteEntry{
			id:    id,
			valid: valid,
			name:  name,
			props: props,
		})
	}
	return palette, true
}

func fastParseTemplateNBT(
	data []byte,
	resolve func(name string, props map[string]string) (uint16, bool),
	wantPalettes bool,
	wantEntities bool,
) ([][]TemplateBlockInfo, []TemplateEntityInfo, [3]int, bool) {
	r := tmplNBTReader{b: data}
	rootType, ok := r.readU8()
	if !ok || rootType != nbt.TagCompound {
		return nil, nil, [3]int{}, false
	}
	if _, ok := r.readRawString(); !ok {
		return nil, nil, [3]int{}, false
	}

	var size [3]int
	var singlePalette []resolvedPaletteEntry
	var multiPalettes [][]resolvedPaletteEntry
	var hasMultiPalettes bool
	var entities []TemplateEntityInfo

	var rawBlocksPtr *[]rawTemplateBlock
	var rawBlocks []rawTemplateBlock
	var hasBlocks bool
	var blockNBTs []*nbt.Compound
	defer func() {
		if rawBlocksPtr != nil {
			if cap(rawBlocks) <= 65536 {
				*rawBlocksPtr = rawBlocks[:0]
				rawBlockSlicePool.Put(rawBlocksPtr)
			}
		}
	}()

	for {
		tid, ok := r.readU8()
		if !ok {
			return nil, nil, [3]int{}, false
		}
		if tid == nbt.TagEnd {
			break
		}
		key, ok := r.readRawString()
		if !ok {
			return nil, nil, [3]int{}, false
		}
		switch string(key) {
		case "size":
			if !wantPalettes {
				if !r.skipPayload(tid, 1) {
					return nil, nil, [3]int{}, false
				}
				continue
			}
			if tid != nbt.TagList {
				if !r.skipPayload(tid, 1) {
					return nil, nil, [3]int{}, false
				}
				continue
			}
			elemID, ok := r.readU8()
			if !ok {
				return nil, nil, [3]int{}, false
			}
			n, ok := r.readI32()
			if !ok || n < 0 {
				return nil, nil, [3]int{}, false
			}
			if elemID == nbt.TagInt && n == 3 {
				x, ok1 := r.readI32()
				y, ok2 := r.readI32()
				z, ok3 := r.readI32()
				if !ok1 || !ok2 || !ok3 {
					return nil, nil, [3]int{}, false
				}
				size = [3]int{int(x), int(y), int(z)}
			} else {
				for i := int32(0); i < n; i++ {
					if !r.skipPayload(elemID, 2) {
						return nil, nil, [3]int{}, false
					}
				}
			}

		case "palette":
			if !wantPalettes || tid != nbt.TagList {
				if !r.skipPayload(tid, 1) {
					return nil, nil, [3]int{}, false
				}
				continue
			}
			pal, ok := r.readPaletteList(resolve)
			if !ok {
				return nil, nil, [3]int{}, false
			}
			singlePalette = pal

		case "palettes":
			if !wantPalettes || tid != nbt.TagList {
				if !r.skipPayload(tid, 1) {
					return nil, nil, [3]int{}, false
				}
				continue
			}
			elemID, ok := r.readU8()
			if !ok {
				return nil, nil, [3]int{}, false
			}
			n, ok := r.readI32()
			if !ok || n < 0 {
				return nil, nil, [3]int{}, false
			}
			if n > 0 && elemID != nbt.TagList {
				return nil, nil, [3]int{}, false
			}
			multiPalettes = make([][]resolvedPaletteEntry, 0, n)
			for i := int32(0); i < n; i++ {
				pal, ok := r.readPaletteList(resolve)
				if !ok {
					return nil, nil, [3]int{}, false
				}
				multiPalettes = append(multiPalettes, pal)
			}
			hasMultiPalettes = len(multiPalettes) > 0

		case "blocks":
			if !wantPalettes || tid != nbt.TagList {
				if !r.skipPayload(tid, 1) {
					return nil, nil, [3]int{}, false
				}
				continue
			}
			elemID, ok := r.readU8()
			if !ok {
				return nil, nil, [3]int{}, false
			}
			n, ok := r.readI32()
			if !ok || n < 0 {
				return nil, nil, [3]int{}, false
			}
			hasBlocks = true
			if n == 0 {
				continue
			}
			if elemID != nbt.TagCompound {
				return nil, nil, [3]int{}, false
			}
			rawBlocksPtr = rawBlockSlicePool.Get().(*[]rawTemplateBlock)
			rawBlocks = (*rawBlocksPtr)[:0]
			if cap(rawBlocks) < int(n) {
				rawBlocks = make([]rawTemplateBlock, 0, n)
			}
			for i := int32(0); i < n; i++ {
				rb := rawTemplateBlock{nbtIdx: -1}
				for {
					btid, ok := r.readU8()
					if !ok {
						return nil, nil, [3]int{}, false
					}
					if btid == nbt.TagEnd {
						break
					}
					bkey, ok := r.readRawString()
					if !ok {
						return nil, nil, [3]int{}, false
					}
					switch string(bkey) {
					case "state":
						if btid != nbt.TagInt {
							return nil, nil, [3]int{}, false
						}
						v, ok := r.readI32()
						if !ok {
							return nil, nil, [3]int{}, false
						}
						rb.stateIdx = v
					case "pos":
						if btid != nbt.TagList {
							return nil, nil, [3]int{}, false
						}
						peid, ok := r.readU8()
						if !ok {
							return nil, nil, [3]int{}, false
						}
						pn, ok := r.readI32()
						if !ok || pn < 0 {
							return nil, nil, [3]int{}, false
						}
						if peid == nbt.TagInt && pn == 3 {
							x, ok1 := r.readI32()
							y, ok2 := r.readI32()
							z, ok3 := r.readI32()
							if !ok1 || !ok2 || !ok3 {
								return nil, nil, [3]int{}, false
							}
							rb.pos = [3]int32{x, y, z}
						} else {
							for k := int32(0); k < pn; k++ {
								if !r.skipPayload(peid, 3) {
									return nil, nil, [3]int{}, false
								}
							}
						}
					case "nbt":
						if btid == nbt.TagCompound {
							nc, ok := r.decodeSubCompound()
							if !ok {
								return nil, nil, [3]int{}, false
							}
							rb.nbtIdx = int32(len(blockNBTs))
							blockNBTs = append(blockNBTs, nc)
						} else {
							if !r.skipPayload(btid, 2) {
								return nil, nil, [3]int{}, false
							}
							rb.nbtIdx = -2
						}
					default:
						if !r.skipPayload(btid, 2) {
							return nil, nil, [3]int{}, false
						}
					}
				}
				rawBlocks = append(rawBlocks, rb)
			}

		case "entities":
			if !wantEntities || tid != nbt.TagList {
				if !r.skipPayload(tid, 1) {
					return nil, nil, [3]int{}, false
				}
				continue
			}
			elemID, ok := r.readU8()
			if !ok {
				return nil, nil, [3]int{}, false
			}
			n, ok := r.readI32()
			if !ok || n < 0 {
				return nil, nil, [3]int{}, false
			}
			if n == 0 {
				continue
			}
			if elemID != nbt.TagCompound {
				return nil, nil, [3]int{}, false
			}
			entities = make([]TemplateEntityInfo, 0, n)
			for i := int32(0); i < n; i++ {
				var info TemplateEntityInfo
				for {
					etid, ok := r.readU8()
					if !ok {
						return nil, nil, [3]int{}, false
					}
					if etid == nbt.TagEnd {
						break
					}
					ekey, ok := r.readRawString()
					if !ok {
						return nil, nil, [3]int{}, false
					}
					switch string(ekey) {
					case "pos":
						if etid != nbt.TagList {
							if !r.skipPayload(etid, 2) {
								return nil, nil, [3]int{}, false
							}
							continue
						}
						peid, ok := r.readU8()
						if !ok {
							return nil, nil, [3]int{}, false
						}
						pn, ok := r.readI32()
						if !ok || pn < 0 {
							return nil, nil, [3]int{}, false
						}
						if pn == 3 && peid == nbt.TagDouble {
							if r.pos+24 > len(r.b) {
								return nil, nil, [3]int{}, false
							}
							info.Pos[0] = math.Float64frombits(binary.BigEndian.Uint64(r.b[r.pos:]))
							info.Pos[1] = math.Float64frombits(binary.BigEndian.Uint64(r.b[r.pos+8:]))
							info.Pos[2] = math.Float64frombits(binary.BigEndian.Uint64(r.b[r.pos+16:]))
							r.pos += 24
						} else if pn == 3 && peid == nbt.TagFloat {
							if r.pos+12 > len(r.b) {
								return nil, nil, [3]int{}, false
							}
							info.Pos[0] = float64(math.Float32frombits(binary.BigEndian.Uint32(r.b[r.pos:])))
							info.Pos[1] = float64(math.Float32frombits(binary.BigEndian.Uint32(r.b[r.pos+4:])))
							info.Pos[2] = float64(math.Float32frombits(binary.BigEndian.Uint32(r.b[r.pos+8:])))
							r.pos += 12
						} else {
							for k := int32(0); k < pn; k++ {
								if !r.skipPayload(peid, 3) {
									return nil, nil, [3]int{}, false
								}
							}
						}
					case "blockPos":
						if etid != nbt.TagList {
							if !r.skipPayload(etid, 2) {
								return nil, nil, [3]int{}, false
							}
							continue
						}
						beid, ok := r.readU8()
						if !ok {
							return nil, nil, [3]int{}, false
						}
						bn, ok := r.readI32()
						if !ok || bn < 0 {
							return nil, nil, [3]int{}, false
						}
						if bn == 3 && beid == nbt.TagInt {
							x, ok1 := r.readI32()
							y, ok2 := r.readI32()
							z, ok3 := r.readI32()
							if !ok1 || !ok2 || !ok3 {
								return nil, nil, [3]int{}, false
							}
							info.BlockPos = [3]int{int(x), int(y), int(z)}
						} else {
							for k := int32(0); k < bn; k++ {
								if !r.skipPayload(beid, 3) {
									return nil, nil, [3]int{}, false
								}
							}
						}
					case "nbt":
						if etid == nbt.TagCompound {
							nc, ok := r.decodeSubCompound()
							if !ok {
								return nil, nil, [3]int{}, false
							}
							info.NBT = nc
							info.ID = nbtStringOr(nc, "id", "")
						} else {
							if !r.skipPayload(etid, 2) {
								return nil, nil, [3]int{}, false
							}
						}
					default:
						if !r.skipPayload(etid, 2) {
							return nil, nil, [3]int{}, false
						}
					}
				}
				if info.ID != "" {
					entities = append(entities, info)
				}
			}

		default:
			if !r.skipPayload(tid, 1) {
				return nil, nil, [3]int{}, false
			}
		}
	}

	if !wantPalettes {
		return nil, entities, size, true
	}

	var palettes [][]resolvedPaletteEntry
	if hasMultiPalettes {
		palettes = multiPalettes
	} else if singlePalette != nil {
		palettes = [][]resolvedPaletteEntry{singlePalette}
	}
	if len(palettes) == 0 {
		return nil, entities, size, true
	}

	out := make([][]TemplateBlockInfo, len(palettes))
	if hasBlocks {
		for pIdx, palette := range palettes {
			blocks := make([]TemplateBlockInfo, 0, len(rawBlocks))
			palLen := len(palette)
			for i := range rawBlocks {
				rb := rawBlocks[i]
				sIdx := int(rb.stateIdx)
				if sIdx < 0 || sIdx >= palLen {
					continue
				}
				pe := palette[sIdx]
				if !pe.valid {
					continue
				}
				info := TemplateBlockInfo{
					Pos:        [3]int{int(rb.pos[0]), int(rb.pos[1]), int(rb.pos[2])},
					State:      pe.id,
					BlockName:  pe.name,
					BlockProps: pe.props,
				}
				if rb.nbtIdx != -1 {
					info.HasNBT = true
					info.IsRandomizableContainer = isRandomizableContainerBlock(pe.name)
					if rb.nbtIdx >= 0 {
						nc := blockNBTs[rb.nbtIdx]
						info.NBT = nc
						if mt, ok := nc.Get("metadata"); ok {
							info.Marker = string(mt.(nbt.String))
						}
						if pe.name == "minecraft:jigsaw" {
							info.Jigsaw = buildJigsawBlockTag(pe, nc)
						}
					}
				}
				blocks = append(blocks, info)
			}
			out[pIdx] = blocks
		}
	}
	return out, entities, size, true
}

func readMaybeGzipBytes(b []byte) ([]byte, error) {
	if len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b {
		gr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		defer gr.Close()
		return io.ReadAll(gr)
	}
	return b, nil
}

// TransformBlockPos mirrors StructureTemplate.transform(BlockPos, mirror,
// rotation, pivot): the mirror flips around the template origin first, then the
// rotation turns the point around the pivot's X/Z pair. Rotation ordinals are
// none/clockwise_90/clockwise_180/counterclockwise_90.
func TransformBlockPos(pos [3]int, mirror string, rotation int, pivot [3]int) [3]int {
	x, y, z := pos[0], pos[1], pos[2]
	switch mirror {
	case "left_right":
		z = -z
	case "front_back":
		x = -x
	}
	px, pz := pivot[0], pivot[2]
	switch rotation {
	case 1: // clockwise_90 ($SwitchMap ordinal 1 -> bytecode target 172)
		return [3]int{px + pz - z, y, pz - px + x}
	case 2: // clockwise_180 (target 120)
		return [3]int{px + px - x, y, pz + pz - z}
	case 3: // counterclockwise_90 (target 146)
		return [3]int{px - pz + z, y, px + pz - x}
	}
	return [3]int{x, y, z}
}

// TransformEntityPos mirrors StructureTemplate.transform(Vec3, mirror, rotation, pivot).
func TransformEntityPos(pos [3]float64, mirror string, rotation int, pivot [3]int) [3]float64 {
	x, y, z := pos[0], pos[1], pos[2]
	switch mirror {
	case "left_right":
		z = 1.0 - z
	case "front_back":
		x = 1.0 - x
	}
	px, pz := float64(pivot[0]), float64(pivot[2])
	switch rotation {
	case 1: // clockwise_90
		return [3]float64{px + pz + 1.0 - z, y, pz - px + x}
	case 2: // clockwise_180
		return [3]float64{px + px + 1.0 - x, y, pz + pz + 1.0 - z}
	case 3: // counterclockwise_90
		return [3]float64{px - pz + z, y, px + pz + 1.0 - x}
	}
	return [3]float64{x, y, z}
}

// MthGetSeed is Mth.getSeed(x,y,z), the positional seed every template
// processor derives its per-block random source from:
//
//	l = (long)(x*3129871) ^ (long)z*116129781 ^ y
//	l = l*l*42317861 + l*11
//	return l >> 16
func MthGetSeed(x, y, z int) int64 {
	l := int64(int32(x)*3129871) ^ int64(int32(z))*116129781 ^ int64(int32(y))
	l = l*l*42317861 + l*11
	return l >> 16
}
