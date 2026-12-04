package world

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/worldgen"
)

// jigsaw.go ports net.minecraft.world.level.levelgen.structure.structures.JigsawStructure,
// net.minecraft.world.level.levelgen.structure.pools.JigsawPlacement (addPieces + Placer),
// StructurePoolElement (SinglePoolElement, LegacySinglePoolElement, ListPoolElement,
// FeaturePoolElement, EmptyPoolElement), PoolElementStructurePiece, StructureTemplate
// block sorting/processors/waterlogging, and Beardifier from 26.1.2 bytecode.

// JigsawJunction ports net.minecraft.world.level.levelgen.structure.pools.JigsawJunction.
type JigsawJunction struct {
	SourceX       int
	SourceGroundY int
	SourceZ       int
	DeltaY        int
	DestProj      string
}

// JigsawPiece represents one placed PoolElementStructurePiece in a Jigsaw structure start.
type JigsawPiece struct {
	Element          worldgen.PoolElementDef
	Pos              [3]int
	GroundLevelDelta int
	Rotation         int
	Box              msBox
	LiquidSettings   string
	Junctions        []JigsawJunction
}

// JigsawStart represents a generated Jigsaw structure start (Villages, Pillager Outposts,
// Ancient Cities, Trail Ruins, Trial Chambers).
type JigsawStart struct {
	StructureName     string
	Step              string
	TerrainAdaptation string
	ChunkX            int32
	ChunkZ            int32
	StubPos           [3]int
	Box               msBox
	Pieces            []*JigsawPiece
}

// Compact direction encoding for jigsaw blocks.
const (
	jDirNorth uint8 = iota
	jDirEast
	jDirSouth
	jDirWest
	jDirDown
	jDirUp
	jDirOther
)

var (
	jDirOpposite = [7]uint8{jDirSouth, jDirWest, jDirNorth, jDirEast, jDirUp, jDirDown, jDirOther}
	jDirSteps    = [7][3]int{
		jDirNorth: {0, 0, -1},
		jDirEast:  {1, 0, 0},
		jDirSouth: {0, 0, 1},
		jDirWest:  {-1, 0, 0},
		jDirDown:  {0, -1, 0},
		jDirUp:    {0, 1, 0},
		jDirOther: {0, 0, 0},
	}
)

func encodeJigsawDir(dir string) uint8 {
	switch dir {
	case "north":
		return jDirNorth
	case "east":
		return jDirEast
	case "south":
		return jDirSouth
	case "west":
		return jDirWest
	case "down":
		return jDirDown
	case "up":
		return jDirUp
	default:
		return jDirOther
	}
}

type preRotatedJigsaw struct {
	relPos            [3]int
	front             uint8
	top               uint8
	jointRollable     bool
	frontStr          string
	topStr            string
	name              string
	target            string
	pool              string
	selectionPriority int
	placementPriority int
}

var featurePoolPreJigsaws = [4]preRotatedJigsaw{
	{
		relPos: [3]int{0, 0, 0}, front: jDirDown, top: jDirSouth, jointRollable: true,
		frontStr: "down", topStr: "south",
		name: "minecraft:bottom", target: "minecraft:empty", pool: "minecraft:empty",
	},
	{
		relPos: [3]int{0, 0, 0}, front: jDirDown, top: jDirWest, jointRollable: true,
		frontStr: "down", topStr: "west",
		name: "minecraft:bottom", target: "minecraft:empty", pool: "minecraft:empty",
	},
	{
		relPos: [3]int{0, 0, 0}, front: jDirDown, top: jDirNorth, jointRollable: true,
		frontStr: "down", topStr: "north",
		name: "minecraft:bottom", target: "minecraft:empty", pool: "minecraft:empty",
	},
	{
		relPos: [3]int{0, 0, 0}, front: jDirDown, top: jDirEast, jointRollable: true,
		frontStr: "down", topStr: "east",
		name: "minecraft:bottom", target: "minecraft:empty", pool: "minecraft:empty",
	},
}

type preParsedJigsawFinal struct {
	id                      uint16
	name                    string
	snbt                    *nbt.Compound
	keep                    bool
	isRandomizableContainer bool
}

// compactTemplateBlock is a pointer-free 16-byte representation of a template
// block for L1-cache-friendly chunk clipping and placement.
type compactTemplateBlock struct {
	x         int16
	y         int16
	z         int16
	state     uint16
	flags     uint8
	hasNBT    bool
	isRand    bool
	_         uint8
	jigsawIdx int16
	_         int16
}

func jigsawNameBit(s string) uint64 {
	var h uint64 = 14695981039346656037
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return uint64(1) << (h & 63)
}

type cachedJigsawPalette struct {
	blocks              []worldgen.TemplateBlockInfo
	compactBlocks       []compactTemplateBlock
	jigsaws             []worldgen.TemplateBlockInfo
	rotJigsaws          [4][]preRotatedJigsaw
	rotFrontMask        [4]uint8
	jigsawNameMask      uint64
	jigsawsHaveDiffPrio bool
	jigsawUniquePrios   []int // sorted descending when jigsawsHaveDiffPrio
	blockJigsawFinal    []int16
	jigsawFinals        []preParsedJigsawFinal
}

type cachedJigsawTemplate struct {
	size     [3]int
	palettes []cachedJigsawPalette
	entities []worldgen.TemplateEntityInfo
}

const (
	maxJigsawTemplateCacheEntries = 2048
	maxJigsawStartCacheEntries    = 256
)

// Precomputed per-block-state lookup tables built once on first use.
const (
	jFlagStructureBlock uint8 = 1 << iota
	jFlagJigsaw
	jFlagAir
	jFlagStructureVoid
)

var (
	jigsawStateTablesOnce       sync.Once
	rotatedStateTable           [4][totalBlockStates]uint16
	jigsawWaterloggedStateTable [totalBlockStates]uint16
	blackstoneReplStateTable    [totalBlockStates]uint16
	blackstoneReplNameTable     [totalBlockStates]string
	defaultBEIDTable            [totalBlockStates]string
	jigsawBlockStateFlags       [totalBlockStates]uint8
)

func buildJigsawStateTables() {
	stateByIDOnce.Do(buildStateTable)
	for id := uint16(0); int(id) < totalBlockStates; id++ {
		st := stateByIDTable[id]
		rotatedStateTable[0][id] = id
		jigsawWaterloggedStateTable[id] = id
		blackstoneReplStateTable[id] = id
		if st.Name == "" {
			rotatedStateTable[1][id] = id
			rotatedStateTable[2][id] = id
			rotatedStateTable[3][id] = id
			continue
		}
		blackstoneReplNameTable[id] = st.Name

		switch st.Name {
		case "minecraft:structure_block":
			jigsawBlockStateFlags[id] |= jFlagStructureBlock
		case "minecraft:jigsaw":
			jigsawBlockStateFlags[id] |= jFlagJigsaw
		case "minecraft:air":
			jigsawBlockStateFlags[id] |= jFlagAir
		case "minecraft:structure_void":
			jigsawBlockStateFlags[id] |= jFlagStructureVoid
		}

		if defBE, ok := defaultBlockEntityForBlock(st.Name, 0, 0, 0); ok {
			defaultBEIDTable[id] = defBE.ID
		}

		if len(st.Properties) == 0 {
			rotatedStateTable[1][id] = id
			rotatedStateTable[2][id] = id
			rotatedStateTable[3][id] = id
		} else {
			rotatedStateTable[1][id] = computeRotateTemplateState(id, st, 1)
			rotatedStateTable[2][id] = computeRotateTemplateState(id, st, 2)
			rotatedStateTable[3][id] = computeRotateTemplateState(id, st, 3)

			if wl, hasWL := st.Properties["waterlogged"]; hasWL && wl == "false" {
				wlProps := make(map[string]string, len(st.Properties))
				for k, v := range st.Properties {
					wlProps[k] = v
				}
				wlProps["waterlogged"] = "true"
				if wlID, ok := nameToStateID(st.Name, wlProps); ok {
					jigsawWaterloggedStateTable[id] = wlID
				}
			}
		}

		if replName, ok := blackstoneReplacements[st.Name]; ok {
			if len(st.Properties) > 0 {
				if replID, ok := nameToStateID(replName, st.Properties); ok {
					blackstoneReplStateTable[id] = replID
					blackstoneReplNameTable[id] = replName
					continue
				}
			}
			if replID, ok := nameToStateID(replName, nil); ok {
				blackstoneReplStateTable[id] = replID
				blackstoneReplNameTable[id] = replName
			}
		}
	}
}

func defaultBEIDForState(state uint16, curName string) string {
	if int(state) < totalBlockStates && stateByIDTable[state].Name == curName {
		return defaultBEIDTable[state]
	}
	if defBE, ok := defaultBlockEntityForBlock(curName, 0, 0, 0); ok {
		return defBE.ID
	}
	return ""
}

var (
	jigsawTemplateMu    sync.RWMutex
	jigsawTemplateCache = map[string]*cachedJigsawTemplate{}
	poolMaxSizeMu       sync.RWMutex
	poolMaxSizeCache    = map[*worldgen.TemplatePoolDef]int{}
)

func loadCachedJigsawTemplate(location string) (*cachedJigsawTemplate, error) {
	clean := strings.TrimPrefix(location, "minecraft:")
	jigsawTemplateMu.RLock()
	if cached, ok := jigsawTemplateCache[clean]; ok {
		jigsawTemplateMu.RUnlock()
		return cached, nil
	}
	jigsawTemplateMu.RUnlock()

	jigsawStateTablesOnce.Do(buildJigsawStateTables)
	raw, err := worldgen.EmbeddedStructureTemplate(clean)
	if err != nil {
		return nil, err
	}
	rawPalettes, entities, size, err := worldgen.LoadResolvedTemplateFullBytes(raw, nameToStateID)
	if err != nil {
		return nil, err
	}

	// Sort each palette's blocks matching StructureTemplate.loadPalette / buildInfoList:
	// fullBlocks (0) -> otherBlocks (1) -> blocksWithNbt (2), each sorted by (Y, X, Z) ascending.
	cmpBlockPos := func(a, b worldgen.TemplateBlockInfo) int {
		if a.Pos[1] != b.Pos[1] {
			if a.Pos[1] < b.Pos[1] {
				return -1
			}
			return 1
		}
		if a.Pos[0] != b.Pos[0] {
			if a.Pos[0] < b.Pos[0] {
				return -1
			}
			return 1
		}
		if a.Pos[2] != b.Pos[2] {
			if a.Pos[2] < b.Pos[2] {
				return -1
			}
			return 1
		}
		return 0
	}

	palettes := make([]cachedJigsawPalette, len(rawPalettes))
	for pIdx, rawBlocks := range rawPalettes {
		var c0, c1, c2 int
		for i := range rawBlocks {
			if rawBlocks[i].HasNBT {
				c2++
			} else if fullSolidState(rawBlocks[i].State) {
				c0++
			} else {
				c1++
			}
		}
		blocks := make([]worldgen.TemplateBlockInfo, len(rawBlocks))
		i0, i1, i2 := 0, c0, c0+c1
		for i := range rawBlocks {
			b := rawBlocks[i]
			if b.HasNBT {
				blocks[i2] = b
				i2++
			} else if fullSolidState(b.State) {
				blocks[i0] = b
				i0++
			} else {
				blocks[i1] = b
				i1++
			}
		}
		if c0 > 1 {
			slices.SortFunc(blocks[:c0], cmpBlockPos)
		}
		if c1 > 1 {
			slices.SortFunc(blocks[c0:c0+c1], cmpBlockPos)
		}
		if c2 > 1 {
			slices.SortFunc(blocks[c0+c1:], cmpBlockPos)
		}

		jigsawCount := 0
		for i := c0 + c1; i < len(blocks); i++ {
			if blocks[i].Jigsaw != nil {
				jigsawCount++
			}
		}

		var jigsaws []worldgen.TemplateBlockInfo
		var rotJigsaws [4][]preRotatedJigsaw
		var rotFrontMask [4]uint8
		var jigsawNameMask uint64
		var jigsawsHaveDiffPrio bool
		var jigsawUniquePrios []int
		var blockJigsawFinal []int16
		var jigsawFinals []preParsedJigsawFinal

		if jigsawCount > 0 {
			jigsaws = make([]worldgen.TemplateBlockInfo, 0, jigsawCount)
			for rot := 0; rot < 4; rot++ {
				rotJigsaws[rot] = make([]preRotatedJigsaw, 0, jigsawCount)
			}
			jigsawFinals = make([]preParsedJigsawFinal, 0, jigsawCount)
			blockJigsawFinal = make([]int16, len(blocks))
			for i := range blockJigsawFinal {
				blockJigsawFinal[i] = -1
			}
			firstPrio := 0
			hasFirst := false
			for i := c0 + c1; i < len(blocks); i++ {
				b := &blocks[i]
				if b.Jigsaw == nil {
					continue
				}
				b.Jigsaw.Name = normalizeResourceID(b.Jigsaw.Name)
				b.Jigsaw.Target = normalizeResourceID(b.Jigsaw.Target)
				b.Jigsaw.Pool = normalizeResourceID(b.Jigsaw.Pool)
				jigsaws = append(jigsaws, *b)
				jigsawNameMask |= jigsawNameBit(b.Jigsaw.Name)

				if !hasFirst {
					firstPrio = b.Jigsaw.SelectionPriority
					hasFirst = true
				} else if b.Jigsaw.SelectionPriority != firstPrio {
					jigsawsHaveDiffPrio = true
				}

				jointRollable := b.Jigsaw.Joint == "rollable"
				for rot := 0; rot < 4; rot++ {
					rel := transformLocalPos(b.Pos, rot)
					frontStr, topStr := parseJigsawOrientation(b.Jigsaw.Orientation, rot)
					frontDir := encodeJigsawDir(frontStr)
					rotFrontMask[rot] |= 1 << frontDir
					rotJigsaws[rot] = append(rotJigsaws[rot], preRotatedJigsaw{
						relPos:            rel,
						front:             frontDir,
						top:               encodeJigsawDir(topStr),
						jointRollable:     jointRollable,
						frontStr:          frontStr,
						topStr:            topStr,
						name:              b.Jigsaw.Name,
						target:            b.Jigsaw.Target,
						pool:              b.Jigsaw.Pool,
						selectionPriority: b.Jigsaw.SelectionPriority,
						placementPriority: b.Jigsaw.PlacementPriority,
					})
				}

				fID, fName, fSNBT, keep := parseFinalStateWithSNBT(b.Jigsaw.FinalState)
				isRand := keep && fSNBT != nil && beNBTString(fSNBT, "LootTable") != "" && isRandomizableContainerBlockName(fName)
				blockJigsawFinal[i] = int16(len(jigsawFinals))
				jigsawFinals = append(jigsawFinals, preParsedJigsawFinal{
					id:                      fID,
					name:                    fName,
					snbt:                    fSNBT,
					keep:                    keep,
					isRandomizableContainer: isRand,
				})
			}
			if jigsawsHaveDiffPrio {
				for _, b := range jigsaws {
					p := b.Jigsaw.SelectionPriority
					found := false
					for _, up := range jigsawUniquePrios {
						if up == p {
							found = true
							break
						}
					}
					if !found {
						jigsawUniquePrios = append(jigsawUniquePrios, p)
					}
				}
				slices.SortFunc(jigsawUniquePrios, func(a, b int) int {
					if a > b {
						return -1
					}
					if a < b {
						return 1
					}
					return 0
				})
			}
		}

		compactBlocks := make([]compactTemplateBlock, len(blocks))
		for i := range blocks {
			b := &blocks[i]
			var fl uint8
			if int(b.State) < totalBlockStates {
				fl = jigsawBlockStateFlags[b.State]
			}
			jfIdx := int16(-1)
			if len(blockJigsawFinal) == len(blocks) {
				jfIdx = blockJigsawFinal[i]
			}
			compactBlocks[i] = compactTemplateBlock{
				x:         int16(b.Pos[0]),
				y:         int16(b.Pos[1]),
				z:         int16(b.Pos[2]),
				state:     b.State,
				flags:     fl,
				hasNBT:    b.NBT != nil,
				isRand:    b.IsRandomizableContainer,
				jigsawIdx: jfIdx,
			}
		}

		palettes[pIdx] = cachedJigsawPalette{
			blocks:              blocks,
			compactBlocks:       compactBlocks,
			jigsaws:             jigsaws,
			rotJigsaws:          rotJigsaws,
			rotFrontMask:        rotFrontMask,
			jigsawNameMask:      jigsawNameMask,
			jigsawsHaveDiffPrio: jigsawsHaveDiffPrio,
			jigsawUniquePrios:   jigsawUniquePrios,
			blockJigsawFinal:    blockJigsawFinal,
			jigsawFinals:        jigsawFinals,
		}
	}

	res := &cachedJigsawTemplate{
		size:     size,
		palettes: palettes,
		entities: entities,
	}
	jigsawTemplateMu.Lock()
	if len(jigsawTemplateCache) >= maxJigsawTemplateCacheEntries {
		clear(jigsawTemplateCache)
	}
	jigsawTemplateCache[clean] = res
	jigsawTemplateMu.Unlock()
	return res, nil
}

func transformLocalPos(pos [3]int, rotation int) [3]int {
	switch rotation & 3 {
	case 1:
		return [3]int{-pos[2], pos[1], pos[0]}
	case 2:
		return [3]int{-pos[0], pos[1], -pos[2]}
	case 3:
		return [3]int{pos[2], pos[1], -pos[0]}
	default:
		return pos
	}
}

func selectJigsawPalette(tmpl *cachedJigsawTemplate, pos [3]int) *cachedJigsawPalette {
	if tmpl == nil || len(tmpl.palettes) == 0 {
		return nil
	}
	if len(tmpl.palettes) == 1 {
		return &tmpl.palettes[0]
	}
	var seed int64
	if pos != ([3]int{0, 0, 0}) {
		seed = worldgen.MthGetSeed(pos[0], pos[1], pos[2])
	}
	var rng worldgen.Legacy
	rng.SetSeed(seed)
	return &tmpl.palettes[int(rng.NextIntN(int32(len(tmpl.palettes))))]
}

type rotatedJigsawInfo struct {
	WorldPos          [3]int
	Front             string
	Top               string
	Name              string
	Target            string
	Pool              string
	FinalState        string
	Joint             string
	SelectionPriority int
	PlacementPriority int
}

func rotateJigsawDirection(dir string, rotation int) string {
	switch dir {
	case "north", "east", "south", "west":
		dirs := [4]string{"north", "east", "south", "west"}
		idx := 0
		switch dir {
		case "east":
			idx = 1
		case "south":
			idx = 2
		case "west":
			idx = 3
		}
		return dirs[(idx+rotation)&3]
	default:
		return dir
	}
}

func parseJigsawOrientation(orient string, rotation int) (front, top string) {
	p0, p1, ok := strings.Cut(orient, "_")
	if !ok {
		return rotateJigsawDirection("north", rotation), "up"
	}
	return rotateJigsawDirection(p0, rotation), rotateJigsawDirection(p1, rotation)
}

func jigsawOppositeDir(dir string) string {
	switch dir {
	case "north":
		return "south"
	case "south":
		return "north"
	case "west":
		return "east"
	case "east":
		return "west"
	case "down":
		return "up"
	case "up":
		return "down"
	default:
		return dir
	}
}

func jigsawDirStep(dir string) [3]int {
	switch dir {
	case "north":
		return [3]int{0, 0, -1}
	case "south":
		return [3]int{0, 0, 1}
	case "west":
		return [3]int{-1, 0, 0}
	case "east":
		return [3]int{1, 0, 0}
	case "down":
		return [3]int{0, -1, 0}
	case "up":
		return [3]int{0, 1, 0}
	default:
		return [3]int{}
	}
}

func normalizeResourceID(id string) string {
	if id == "" {
		return "minecraft:empty"
	}
	if strings.HasPrefix(id, "minecraft:") {
		return id
	}
	return "minecraft:" + id
}

func jigsawShuffleSlice[T any](list []T, random worldgen.RandomSource) {
	for i := len(list); i > 1; i-- {
		j := int(random.NextIntN(int32(i)))
		list[i-1], list[j] = list[j], list[i-1]
	}
}

func msEncapsulate(a, b msBox) msBox {
	return msBox{
		minX: min(a.minX, b.minX),
		minY: min(a.minY, b.minY),
		minZ: min(a.minZ, b.minZ),
		maxX: max(a.maxX, b.maxX),
		maxY: max(a.maxY, b.maxY),
		maxZ: max(a.maxZ, b.maxZ),
	}
}

func templateBoundingBox(size [3]int, pos [3]int, rotation int) msBox {
	sx, sy, sz := size[0], size[1], size[2]
	if sx <= 0 || sy <= 0 || sz <= 0 {
		return msBox{pos[0], pos[1], pos[2], pos[0] - 1, pos[1] - 1, pos[2] - 1}
	}
	switch rotation & 3 {
	case 1: // CLOCKWISE_90
		return msBox{pos[0] - sz + 1, pos[1], pos[2], pos[0], pos[1] + sy - 1, pos[2] + sx - 1}
	case 2: // CLOCKWISE_180
		return msBox{pos[0] - sx + 1, pos[1], pos[2] - sz + 1, pos[0], pos[1] + sy - 1, pos[2]}
	case 3: // COUNTERCLOCKWISE_90
		return msBox{pos[0], pos[1], pos[2] - sx + 1, pos[0] + sz - 1, pos[1] + sy - 1, pos[2]}
	default: // NONE
		return msBox{pos[0], pos[1], pos[2], pos[0] + sx - 1, pos[1] + sy - 1, pos[2] + sz - 1}
	}
}

func getElementBoundingBoxCached(elem worldgen.PoolElementDef, pos [3]int, rotation int, tmplCache map[string]*cachedJigsawTemplate) msBox {
	switch elem.ElementType {
	case "minecraft:feature_pool_element":
		return msBox{pos[0], pos[1], pos[2], pos[0], pos[1], pos[2]}
	case "minecraft:list_pool_element":
		first := true
		var box msBox
		for _, sub := range elem.Elements {
			if sub.ElementType == "minecraft:empty_pool_element" {
				continue
			}
			sb := getElementBoundingBoxCached(sub, pos, rotation, tmplCache)
			if first {
				box = sb
				first = false
			} else {
				box = msEncapsulate(box, sb)
			}
		}
		return box
	case "minecraft:single_pool_element", "minecraft:legacy_single_pool_element":
		tmpl := getTemplateLocal(elem.Location, tmplCache)
		if tmpl == nil {
			return msBox{pos[0], pos[1], pos[2], pos[0], pos[1], pos[2]}
		}
		return templateBoundingBox(tmpl.size, pos, rotation)
	default:
		return msBox{pos[0], pos[1], pos[2], pos[0] - 1, pos[1] - 1, pos[2] - 1}
	}
}

func getElementBoundingBox(elem worldgen.PoolElementDef, pos [3]int, rotation int) msBox {
	return getElementBoundingBoxCached(elem, pos, rotation, nil)
}

func getTemplateLocal(location string, localCache map[string]*cachedJigsawTemplate) *cachedJigsawTemplate {
	if localCache != nil {
		if tmpl, ok := localCache[location]; ok {
			return tmpl
		}
	}
	tmpl, err := loadCachedJigsawTemplate(location)
	if err != nil {
		tmpl = nil
	}
	if localCache != nil {
		localCache[location] = tmpl
	}
	return tmpl
}

func stableSortPreJigsawsBySelectionPriority(dst []*preRotatedJigsaw, uniquePrios []int, scratch *[]*preRotatedJigsaw) {
	n := len(dst)
	if n <= 1 {
		return
	}
	if len(uniquePrios) == 2 {
		// O(N) stable two-way partition for the overwhelmingly common 2-priority case.
		high := uniquePrios[0]
		var sc []*preRotatedJigsaw
		if scratch != nil {
			sc = (*scratch)[:0]
		}
		w := 0
		for i := 0; i < n; i++ {
			if dst[i].selectionPriority == high {
				dst[w] = dst[i]
				w++
			} else {
				sc = append(sc, dst[i])
			}
		}
		copy(dst[w:], sc)
		if scratch != nil {
			*scratch = sc
		}
		return
	}
	if len(uniquePrios) > 2 && len(uniquePrios) <= 8 {
		// O(N) stable counting-bucket sort for small number of distinct priorities.
		var counts [8]int
		k := len(uniquePrios)
		for i := 0; i < n; i++ {
			p := dst[i].selectionPriority
			for b := 0; b < k; b++ {
				if uniquePrios[b] == p {
					counts[b]++
					break
				}
			}
		}
		var offs [8]int
		off := 0
		for b := 0; b < k; b++ {
			offs[b] = off
			off += counts[b]
		}
		var sc []*preRotatedJigsaw
		if scratch != nil && cap(*scratch) >= n {
			sc = (*scratch)[:n]
		} else {
			sc = make([]*preRotatedJigsaw, n)
		}
		for i := 0; i < n; i++ {
			p := dst[i].selectionPriority
			for b := 0; b < k; b++ {
				if uniquePrios[b] == p {
					sc[offs[b]] = dst[i]
					offs[b]++
					break
				}
			}
		}
		copy(dst, sc)
		if scratch != nil {
			*scratch = sc
		}
		return
	}
	if n <= 24 {
		for i := 1; i < n; i++ {
			cur := dst[i]
			p := cur.selectionPriority
			j := i - 1
			for j >= 0 && dst[j].selectionPriority < p {
				dst[j+1] = dst[j]
				j--
			}
			dst[j+1] = cur
		}
		return
	}
	slices.SortStableFunc(dst, func(a, b *preRotatedJigsaw) int {
		if a.selectionPriority > b.selectionPriority {
			return -1
		}
		if a.selectionPriority < b.selectionPriority {
			return 1
		}
		return 0
	})
}

func appendShuffledPreJigsawsFromPal(
	dst []*preRotatedJigsaw,
	pal *cachedJigsawPalette,
	rot int,
	random worldgen.RandomSource,
	scratch *[]*preRotatedJigsaw,
) []*preRotatedJigsaw {
	dst = dst[:0]
	if pal == nil {
		return dst
	}
	src := pal.rotJigsaws[rot&3]
	n := len(src)
	if n == 0 {
		return dst
	}
	if cap(dst) < n {
		dst = make([]*preRotatedJigsaw, n)
	} else {
		dst = dst[:n]
	}
	for i := range src {
		dst[i] = &src[i]
	}
	jigsawShuffleSlice(dst, random)
	if pal.jigsawsHaveDiffPrio {
		stableSortPreJigsawsBySelectionPriority(dst, pal.jigsawUniquePrios, scratch)
	}
	return dst
}

func appendShuffledPreJigsaws(
	dst []*preRotatedJigsaw,
	elem worldgen.PoolElementDef,
	pos [3]int,
	rotation int,
	random worldgen.RandomSource,
	tmplCache map[string]*cachedJigsawTemplate,
) ([]*preRotatedJigsaw, *cachedJigsawTemplate) {
	dst = dst[:0]
	rot := rotation & 3
	switch elem.ElementType {
	case "minecraft:feature_pool_element":
		// FeaturePoolElement.getShuffledJigsawBlocks does NOT call Util.shuffle (0 RNG draws).
		return append(dst, &featurePoolPreJigsaws[rot]), nil
	case "minecraft:list_pool_element":
		if len(elem.Elements) == 0 {
			return dst, nil
		}
		dst, _ = appendShuffledPreJigsaws(dst, elem.Elements[0], pos, rotation, random, tmplCache)
		return dst, nil
	case "minecraft:single_pool_element", "minecraft:legacy_single_pool_element":
		tmpl := getTemplateLocal(elem.Location, tmplCache)
		if tmpl == nil {
			return dst, nil
		}
		pal := selectJigsawPalette(tmpl, pos)
		return appendShuffledPreJigsawsFromPal(dst, pal, rot, random, nil), tmpl
	default:
		return dst, nil
	}
}

func getShuffledJigsawBlocks(elem worldgen.PoolElementDef, pos [3]int, rotation int, random worldgen.RandomSource) []rotatedJigsawInfo {
	return appendShuffledJigsawBlocks(nil, elem, pos, rotation, random)
}

func appendShuffledJigsawBlocks(dst []rotatedJigsawInfo, elem worldgen.PoolElementDef, pos [3]int, rotation int, random worldgen.RandomSource) []rotatedJigsawInfo {
	dst = dst[:0]
	pre, _ := appendShuffledPreJigsaws(nil, elem, pos, rotation, random, nil)
	if len(pre) == 0 {
		return dst
	}
	if cap(dst) < len(pre) {
		dst = make([]rotatedJigsawInfo, len(pre))
	} else {
		dst = dst[:len(pre)]
	}
	for i, pj := range pre {
		joint := "aligned"
		if pj.jointRollable {
			joint = "rollable"
		}
		dst[i] = rotatedJigsawInfo{
			WorldPos:          [3]int{pos[0] + pj.relPos[0], pos[1] + pj.relPos[1], pos[2] + pj.relPos[2]},
			Front:             pj.frontStr,
			Top:               pj.topStr,
			Name:              pj.name,
			Target:            pj.target,
			Pool:              pj.pool,
			Joint:             joint,
			SelectionPriority: pj.selectionPriority,
			PlacementPriority: pj.placementPriority,
		}
	}
	return dst
}

func poolMaxSize(pool *worldgen.TemplatePoolDef) int {
	if pool == nil {
		return 0
	}
	poolMaxSizeMu.RLock()
	if v, ok := poolMaxSizeCache[pool]; ok {
		poolMaxSizeMu.RUnlock()
		return v
	}
	poolMaxSizeMu.RUnlock()

	maxY := 0
	for _, we := range pool.Elements {
		if we.Element.ElementType == "minecraft:empty_pool_element" {
			continue
		}
		bb := getElementBoundingBox(we.Element, [3]int{0, 0, 0}, 0)
		if span := bb.ySpan(); span > maxY {
			maxY = span
		}
	}
	poolMaxSizeMu.Lock()
	if len(poolMaxSizeCache) >= 1024 {
		clear(poolMaxSizeCache)
	}
	poolMaxSizeCache[pool] = maxY
	poolMaxSizeMu.Unlock()
	return maxY
}

func poolMaxSizeCached(pool *worldgen.TemplatePoolDef, local map[*worldgen.TemplatePoolDef]int) int {
	if pool == nil {
		return 0
	}
	if v, ok := local[pool]; ok {
		return v
	}
	v := poolMaxSize(pool)
	local[pool] = v
	return v
}

type msBox32 struct {
	minX, minY, minZ, maxX, maxY, maxZ int32
}

// jigsawFreeSpace models VoxelShape collision space (container minus placed piece boxes).
type jigsawFreeSpace struct {
	container  msBox
	subUnion   msBox32
	hasSub     bool
	subtracted []msBox32
}

func (f *jigsawFreeSpace) collides(cand msBox) bool {
	if cand.minX < f.container.minX || cand.maxX > f.container.maxX ||
		cand.minY < f.container.minY || cand.maxY > f.container.maxY ||
		cand.minZ < f.container.minZ || cand.maxZ > f.container.maxZ {
		return true
	}
	if !f.hasSub {
		return false
	}
	cMinX, cMaxX := int32(cand.minX), int32(cand.maxX)
	cMinY, cMaxY := int32(cand.minY), int32(cand.maxY)
	cMinZ, cMaxZ := int32(cand.minZ), int32(cand.maxZ)
	if cMinX > f.subUnion.maxX || cMaxX < f.subUnion.minX ||
		cMinZ > f.subUnion.maxZ || cMaxZ < f.subUnion.minZ ||
		cMinY > f.subUnion.maxY || cMaxY < f.subUnion.minY {
		return false
	}
	subs := f.subtracted
	for i := range subs {
		s := subs[i]
		if cMinX <= s.maxX && cMaxX >= s.minX &&
			cMinZ <= s.maxZ && cMaxZ >= s.minZ &&
			cMinY <= s.maxY && cMaxY >= s.minY {
			return true
		}
	}
	return false
}

func (f *jigsawFreeSpace) subtract(cand msBox) {
	b := msBox32{
		minX: int32(cand.minX),
		minY: int32(cand.minY),
		minZ: int32(cand.minZ),
		maxX: int32(cand.maxX),
		maxY: int32(cand.maxY),
		maxZ: int32(cand.maxZ),
	}
	if !f.hasSub {
		f.subUnion = b
		f.hasSub = true
	} else {
		if b.minX < f.subUnion.minX {
			f.subUnion.minX = b.minX
		}
		if b.minY < f.subUnion.minY {
			f.subUnion.minY = b.minY
		}
		if b.minZ < f.subUnion.minZ {
			f.subUnion.minZ = b.minZ
		}
		if b.maxX > f.subUnion.maxX {
			f.subUnion.maxX = b.maxX
		}
		if b.maxY > f.subUnion.maxY {
			f.subUnion.maxY = b.maxY
		}
		if b.maxZ > f.subUnion.maxZ {
			f.subUnion.maxZ = b.maxZ
		}
	}
	f.subtracted = append(f.subtracted, b)
}

type jigsawPieceState struct {
	piece *JigsawPiece
	free  *jigsawFreeSpace
	depth int
}

type prioBucket struct {
	prio  int
	head  int
	items []jigsawPieceState
}

type sequencedPriorityQueue struct {
	buckets []prioBucket // kept sorted by prio descending
	total   int
}

func newSequencedPriorityQueue() *sequencedPriorityQueue {
	return &sequencedPriorityQueue{}
}

func (q *sequencedPriorityQueue) add(state jigsawPieceState, prio int) {
	q.total++
	// Fast path: match first bucket (common when all priorities are 0).
	if len(q.buckets) > 0 && q.buckets[0].prio == prio {
		q.buckets[0].items = append(q.buckets[0].items, state)
		return
	}
	idx := len(q.buckets)
	for i := range q.buckets {
		if q.buckets[i].prio == prio {
			q.buckets[i].items = append(q.buckets[i].items, state)
			return
		}
		if q.buckets[i].prio < prio {
			idx = i
			break
		}
	}
	q.buckets = append(q.buckets, prioBucket{})
	copy(q.buckets[idx+1:], q.buckets[idx:])
	q.buckets[idx] = prioBucket{
		prio:  prio,
		items: []jigsawPieceState{state},
	}
}

func (q *sequencedPriorityQueue) hasNext() bool {
	return q.total > 0
}

func (q *sequencedPriorityQueue) next() jigsawPieceState {
	for i := range q.buckets {
		b := &q.buckets[i]
		if b.head < len(b.items) {
			item := b.items[b.head]
			b.items[b.head] = jigsawPieceState{}
			b.head++
			if b.head == len(b.items) {
				b.head = 0
				b.items = b.items[:0]
			}
			q.total--
			return item
		}
	}
	return jigsawPieceState{}
}

func jigsawCanAttachPre(parent, child *preRotatedJigsaw) bool {
	if parent.front != jDirOther && child.front != jDirOther {
		if parent.front != jDirOpposite[child.front] {
			return false
		}
		if !parent.jointRollable && parent.top != child.top {
			return false
		}
		return parent.target == child.name
	}
	if parent.frontStr != jigsawOppositeDir(child.frontStr) {
		return false
	}
	if !parent.jointRollable && parent.topStr != child.topStr {
		return false
	}
	return parent.target == child.name
}

func jigsawCanAttach(parent, child rotatedJigsawInfo) bool {
	if parent.Front != jigsawOppositeDir(child.Front) {
		return false
	}
	if parent.Joint != "rollable" && parent.Top != child.Top {
		return false
	}
	return parent.Target == child.Name
}

type rawPoolAliasBinding struct {
	Type    string `json:"type"`
	Alias   string `json:"alias"`
	Target  string `json:"target"`
	Targets []struct {
		Data   string `json:"data"`
		Weight int    `json:"weight"`
	} `json:"targets"`
	Groups []struct {
		Data   []rawPoolAliasBinding `json:"data"`
		Weight int                   `json:"weight"`
	} `json:"groups"`
}

func applyPoolAliasBinding(b rawPoolAliasBinding, rng worldgen.RandomSource, out map[string]string) {
	switch normalizeResourceID(b.Type) {
	case "minecraft:direct":
		if b.Alias != "" && b.Target != "" {
			out[normalizeResourceID(b.Alias)] = normalizeResourceID(b.Target)
		}
	case "minecraft:random":
		if b.Alias == "" || len(b.Targets) == 0 {
			return
		}
		total := 0
		for _, t := range b.Targets {
			if t.Weight > 0 {
				total += t.Weight
			}
		}
		if total <= 0 {
			return
		}
		pick := int(rng.NextIntN(int32(total)))
		for _, t := range b.Targets {
			if t.Weight <= 0 {
				continue
			}
			if pick < t.Weight {
				out[normalizeResourceID(b.Alias)] = normalizeResourceID(t.Data)
				return
			}
			pick -= t.Weight
		}
	case "minecraft:random_group":
		if len(b.Groups) == 0 {
			return
		}
		total := 0
		for _, g := range b.Groups {
			if g.Weight > 0 {
				total += g.Weight
			}
		}
		if total <= 0 {
			return
		}
		pick := int(rng.NextIntN(int32(total)))
		for _, g := range b.Groups {
			if g.Weight <= 0 {
				continue
			}
			if pick < g.Weight {
				for _, sub := range g.Data {
					applyPoolAliasBinding(sub, rng, out)
				}
				return
			}
			pick -= g.Weight
		}
	}
}

// resolvePoolAliases ports PoolAliasLookup.create(List<PoolAliasBinding>, BlockPos, long).
func resolvePoolAliases(raw json.RawMessage, startPos [3]int, seed int64) map[string]string {
	if len(raw) == 0 {
		return nil
	}
	var bindings []rawPoolAliasBinding
	if err := json.Unmarshal(raw, &bindings); err != nil || len(bindings) == 0 {
		return nil
	}
	var fRng worldgen.Legacy
	fRng.SetSeed(seed)
	factorySeed := fRng.NextLong()
	var aliasRng worldgen.Legacy
	aliasRng.SetSeed(worldgen.MthGetSeed(startPos[0], startPos[1], startPos[2]) ^ factorySeed)
	out := make(map[string]string, len(bindings)*2)
	for _, b := range bindings {
		applyPoolAliasBinding(b, &aliasRng, out)
	}
	return out
}

func lookupPoolAlias(aliases map[string]string, pool string) string {
	norm := normalizeResourceID(pool)
	if len(aliases) > 0 {
		if target, ok := aliases[norm]; ok {
			return target
		}
	}
	return norm
}

func getPoolFallback(reg *worldgen.JigsawDataRegistry, pool *worldgen.TemplatePoolDef) *worldgen.TemplatePoolDef {
	if pool == nil {
		return nil
	}
	if pool.FallbackPool != nil {
		return pool.FallbackPool
	}
	return reg.GetPool(pool.Fallback)
}

// jigsawGenerationStubPos ports the start-element placement and biome check of
// JigsawStructure.findGenerationPoint + JigsawPlacement.addPieces.
func jigsawGenerationStubPos(
	od *worldgen.OverworldDensity,
	sets *worldgen.StructureSets,
	def *worldgen.StructureDef,
	seed int64,
	chunkX, chunkZ int32,
	random worldgen.RandomSource,
) ([3]int, bool) {
	if def == nil {
		return [3]int{}, false
	}
	reg, err := worldgen.LoadJigsawDataRegistry()
	if err != nil {
		return [3]int{}, false
	}
	if random == nil {
		r := worldgen.NewLegacy(0)
		r.SetLargeFeatureSeed(seed, int(chunkX), int(chunkZ))
		random = r
	}

	startY := def.SampleStartHeight(random)
	startPos := [3]int{int(chunkX) * 16, startY, int(chunkZ) * 16}
	poolAliases := resolvePoolAliases(def.PoolAliases, startPos, seed)

	rotation := int(random.NextIntN(4))
	startPool := reg.GetPool(lookupPoolAlias(poolAliases, def.StartPool))
	if startPool == nil || len(startPool.Expanded) == 0 {
		return [3]int{}, false
	}
	startElem := startPool.Expanded[int(random.NextIntN(int32(len(startPool.Expanded))))]
	if startElem.ElementType == "minecraft:empty_pool_element" {
		return [3]int{}, false
	}

	anchorPos := startPos
	if def.StartJigsawName != "" {
		wantName := normalizeResourceID(def.StartJigsawName)
		jigsaws, _ := appendShuffledPreJigsaws(nil, startElem, startPos, rotation, random, nil)
		found := false
		for _, j := range jigsaws {
			if j.name == wantName {
				anchorPos = [3]int{startPos[0] + j.relPos[0], startPos[1] + j.relPos[1], startPos[2] + j.relPos[2]}
				found = true
				break
			}
		}
		if !found {
			return [3]int{}, false
		}
	}

	offsetToAnchor := [3]int{anchorPos[0] - startPos[0], anchorPos[1] - startPos[1], anchorPos[2] - startPos[2]}
	piecePos := [3]int{startPos[0] - offsetToAnchor[0], startPos[1] - offsetToAnchor[1], startPos[2] - offsetToAnchor[2]}
	bb := getElementBoundingBox(startElem, piecePos, rotation)

	centerX := (bb.maxX + bb.minX) / 2
	centerZ := (bb.maxZ + bb.minZ) / 2
	targetY := piecePos[1]
	if def.ProjectStartToHeightmap != "" {
		oceanFloor := strings.Contains(def.ProjectStartToHeightmap, "OCEAN_FLOOR")
		targetY = startPos[1] + preCarveFirstOccupiedHeight(od, seed, centerX, centerZ, oceanFloor) + 1
	}
	oldGroundY := bb.minY + 1
	dy := targetY - oldGroundY
	bb.minY += dy
	bb.maxY += dy

	dimMinY := MinY
	dimHeight := WorldHeight
	if od != nil && od.Height > 0 {
		dimMinY = od.MinY
		dimHeight = od.Height
	}
	if def.DimensionPadding > 0 {
		if bb.minY < dimMinY+def.DimensionPadding || bb.maxY > dimMinY+dimHeight-1-def.DimensionPadding {
			return [3]int{}, false
		}
	}

	stubY := targetY + offsetToAnchor[1]
	stubPos := [3]int{centerX, stubY, centerZ}
	if !isStructureBiomeAllowed(od, sets, def, stubPos[0], stubPos[1], stubPos[2]) {
		return [3]int{}, false
	}
	return stubPos, true
}

// BuildJigsawStart ports JigsawStructure.findGenerationPoint and JigsawPlacement.addPieces.
// Returns (nil, nil) if the start pool is empty, dimension padding fails, or biome check fails.
func BuildJigsawStart(
	od *worldgen.OverworldDensity,
	sets *worldgen.StructureSets,
	def *worldgen.StructureDef,
	seed int64,
	chunkX, chunkZ int32,
	surfaceFirstFreeAt func(x, z int, oceanFloor bool) int,
) (*JigsawStart, error) {
	if def == nil {
		return nil, nil
	}
	reg, err := worldgen.LoadJigsawDataRegistry()
	if err != nil {
		return nil, err
	}
	if surfaceFirstFreeAt == nil {
		surfaceFirstFreeAt = func(x, z int, oceanFloor bool) int {
			return preCarveFirstOccupiedHeight(od, seed, x, z, oceanFloor) + 1
		}
	}

	var randomStorage worldgen.Legacy
	randomStorage.SetLargeFeatureSeed(seed, int(chunkX), int(chunkZ))
	random := &randomStorage

	startY := def.SampleStartHeight(random)
	startPos := [3]int{int(chunkX) * 16, startY, int(chunkZ) * 16}
	poolAliases := resolvePoolAliases(def.PoolAliases, startPos, seed)

	// RNG draw 1: Rotation.getRandom(random)
	rotation := int(random.NextIntN(4))

	startPool := reg.GetPool(lookupPoolAlias(poolAliases, def.StartPool))
	if startPool == nil || len(startPool.Expanded) == 0 {
		return nil, nil
	}

	// RNG draw 2: startPool.getRandomTemplate(random)
	startElem := startPool.Expanded[int(random.NextIntN(int32(len(startPool.Expanded))))]
	if startElem.ElementType == "minecraft:empty_pool_element" {
		return nil, nil
	}

	tmplCache := make(map[string]*cachedJigsawTemplate, 32)

	anchorPos := startPos
	if def.StartJigsawName != "" {
		wantName := normalizeResourceID(def.StartJigsawName)
		jigsaws, _ := appendShuffledPreJigsaws(nil, startElem, startPos, rotation, random, tmplCache)
		found := false
		for _, j := range jigsaws {
			if j.name == wantName {
				anchorPos = [3]int{startPos[0] + j.relPos[0], startPos[1] + j.relPos[1], startPos[2] + j.relPos[2]}
				found = true
				break
			}
		}
		if !found {
			return nil, nil
		}
	}

	offsetToAnchor := [3]int{anchorPos[0] - startPos[0], anchorPos[1] - startPos[1], anchorPos[2] - startPos[2]}
	piecePos := [3]int{startPos[0] - offsetToAnchor[0], startPos[1] - offsetToAnchor[1], startPos[2] - offsetToAnchor[2]}
	bb := getElementBoundingBoxCached(startElem, piecePos, rotation, tmplCache)

	centerX := (bb.maxX + bb.minX) / 2
	centerZ := (bb.maxZ + bb.minZ) / 2
	targetY := piecePos[1]
	if def.ProjectStartToHeightmap != "" {
		oceanFloor := strings.Contains(def.ProjectStartToHeightmap, "OCEAN_FLOOR")
		targetY = startPos[1] + surfaceFirstFreeAt(centerX, centerZ, oceanFloor)
	}
	oldGroundY := bb.minY + 1
	dy := targetY - oldGroundY
	bb.minY += dy
	bb.maxY += dy
	piecePos[1] += dy

	dimMinY := MinY
	dimHeight := WorldHeight
	if od != nil && od.Height > 0 {
		dimMinY = od.MinY
		dimHeight = od.Height
	}

	if def.DimensionPadding > 0 {
		if bb.minY < dimMinY+def.DimensionPadding || bb.maxY > dimMinY+dimHeight-1-def.DimensionPadding {
			return nil, nil
		}
	}

	stubY := targetY + offsetToAnchor[1]
	stubPos := [3]int{centerX, stubY, centerZ}

	// Structure.findValidGenerationPoint filters the stub through isValidBiome
	// before invoking the pieces builder callback.
	if od != nil && sets != nil && !isStructureBiomeAllowed(od, sets, def, stubPos[0], stubPos[1], stubPos[2]) {
		return nil, nil
	}

	defLiq := def.LiquidSettings
	if defLiq == "" {
		defLiq = "apply_waterlogging"
	}
	liquidSettings := defLiq
	if startElem.OverrideLiquidSettings != "" {
		liquidSettings = startElem.OverrideLiquidSettings
	}

	startPiece := &JigsawPiece{
		Element:          startElem,
		Pos:              piecePos,
		GroundLevelDelta: 1,
		Rotation:         rotation,
		Box:              bb,
		LiquidSettings:   liquidSettings,
	}
	pieces := make([]*JigsawPiece, 1, 32)
	pieces[0] = startPiece

	maxDepth := def.Size
	if maxDepth > 0 {
		maxDist := def.MaxDistanceFromCenter
		if maxDist <= 0 {
			maxDist = 80
		}
		minOuterY := stubY - maxDist
		if minOuterY < dimMinY+def.DimensionPadding {
			minOuterY = dimMinY + def.DimensionPadding
		}
		maxOuterY := stubY + maxDist
		if maxOuterY > dimMinY+dimHeight-1-def.DimensionPadding {
			maxOuterY = dimMinY + dimHeight - 1 - def.DimensionPadding
		}
		outerBox := msBox{
			minX: centerX - maxDist,
			minY: minOuterY,
			minZ: centerZ - maxDist,
			maxX: centerX + maxDist,
			maxY: maxOuterY,
			maxZ: centerZ + maxDist,
		}
		free := &jigsawFreeSpace{
			container:  outerBox,
			subtracted: make([]msBox32, 0, 32),
		}
		free.subtract(bb)

		placing := newSequencedPriorityQueue()
		var parentJigsawsBuf []*preRotatedJigsaw
		var childJigsawsBuf []*preRotatedJigsaw
		var prioScratchBuf []*preRotatedJigsaw
		var candidatesBuf []*worldgen.PoolElementDef
		var expandYCache map[string]int
		var poolMaxSizeLocal map[*worldgen.TemplatePoolDef]int
		if def.UseExpansionHack {
			expandYCache = make(map[string]int, 32)
			poolMaxSizeLocal = make(map[*worldgen.TemplatePoolDef]int, 32)
		}

		computeExpandY := func(candidate worldgen.PoolElementDef, childJigsaws []*preRotatedJigsaw, zeroBB msBox) int {
			if zeroBB.ySpan() > 16 {
				return 0
			}
			isSingle := candidate.ElementType == "minecraft:single_pool_element" || candidate.ElementType == "minecraft:legacy_single_pool_element"
			if isSingle {
				if cached, ok := expandYCache[candidate.Location]; ok {
					return cached
				}
			}
			expandY := 0
			for _, cj := range childJigsaws {
				cStep := jDirSteps[cj.front]
				nx := cj.relPos[0] + cStep[0]
				ny := cj.relPos[1] + cStep[1]
				nz := cj.relPos[2] + cStep[2]
				if nx < zeroBB.minX || nx > zeroBB.maxX ||
					ny < zeroBB.minY || ny > zeroBB.maxY ||
					nz < zeroBB.minZ || nz > zeroBB.maxZ {
					continue
				}
				poolName := cj.pool
				if len(poolAliases) > 0 {
					if target, ok := poolAliases[poolName]; ok {
						poolName = target
					}
				}
				cp := reg.GetPool(poolName)
				cfb := getPoolFallback(reg, cp)
				m1 := poolMaxSizeCached(cp, poolMaxSizeLocal)
				m2 := poolMaxSizeCached(cfb, poolMaxSizeLocal)
				if m2 > m1 {
					m1 = m2
				}
				if m1 > expandY {
					expandY = m1
				}
			}
			if isSingle {
				expandYCache[candidate.Location] = expandY
			}
			return expandY
		}

		tryPlacingChildren := func(piece *JigsawPiece, freeSpace *jigsawFreeSpace, depth int) {
			parentElem := piece.Element
			parentPos := piece.Pos
			parentRot := piece.Rotation
			parentRigid := parentElem.Projection == "rigid"
			var pieceFreeSpace *jigsawFreeSpace
			parentBB := piece.Box
			parentMinY := parentBB.minY

			parentJigsawsBuf, _ = appendShuffledPreJigsaws(parentJigsawsBuf, parentElem, parentPos, parentRot, random, tmplCache)
			parentJigsaws := parentJigsawsBuf
			for _, parentJigsaw := range parentJigsaws {
				step := jDirSteps[parentJigsaw.front]
				jigsawPos := [3]int{
					parentPos[0] + parentJigsaw.relPos[0],
					parentPos[1] + parentJigsaw.relPos[1],
					parentPos[2] + parentJigsaw.relPos[2],
				}
				targetPos := [3]int{jigsawPos[0] + step[0], jigsawPos[1] + step[1], jigsawPos[2] + step[2]}
				jigsawLocalY := jigsawPos[1] - parentMinY
				cachedSurfaceY := -1 << 30

				poolName := parentJigsaw.pool
				if len(poolAliases) > 0 {
					if target, ok := poolAliases[poolName]; ok {
						poolName = target
					}
				}
				pool := reg.GetPool(poolName)
				if pool == nil || (len(pool.Expanded) == 0 && pool.Name != "minecraft:empty") {
					continue
				}
				fallback := getPoolFallback(reg, pool)
				if fallback == nil || (len(fallback.Expanded) == 0 && fallback.Name != "minecraft:empty") {
					continue
				}

				insideParent := targetPos[0] >= parentBB.minX && targetPos[0] <= parentBB.maxX &&
					targetPos[1] >= parentBB.minY && targetPos[1] <= parentBB.maxY &&
					targetPos[2] >= parentBB.minZ && targetPos[2] <= parentBB.maxZ
				var collisionShape *jigsawFreeSpace
				if insideParent {
					if pieceFreeSpace == nil {
						pieceFreeSpace = &jigsawFreeSpace{container: parentBB}
					}
					collisionShape = pieceFreeSpace
				} else {
					collisionShape = freeSpace
				}

				candidates := candidatesBuf[:0]
				if depth != maxDepth && len(pool.Expanded) > 0 {
					startIdx := len(candidates)
					for i := range pool.Expanded {
						candidates = append(candidates, &pool.Expanded[i])
					}
					jigsawShuffleSlice(candidates[startIdx:], random)
				}
				if len(fallback.Expanded) > 0 {
					fbStart := len(candidates)
					for i := range fallback.Expanded {
						candidates = append(candidates, &fallback.Expanded[i])
					}
					jigsawShuffleSlice(candidates[fbStart:], random)
				}
				candidatesBuf = candidates

				placementPrio := parentJigsaw.placementPriority
				pFront := parentJigsaw.front
				wantFront := jDirOpposite[pFront]
				wantFrontBit := uint8(1) << wantFront
				needTop := !parentJigsaw.jointRollable
				wantTop := parentJigsaw.top
				wantTarget := parentJigsaw.target
				wantTargetBit := jigsawNameBit(wantTarget)

			candidateLoop:
				for _, candPtr := range candidates {
					candidate := *candPtr
					if candidate.ElementType == "minecraft:empty_pool_element" {
						break
					}
					isSingle := candidate.ElementType == "minecraft:single_pool_element" || candidate.ElementType == "minecraft:legacy_single_pool_element"
					var candTmpl *cachedJigsawTemplate
					var candPal *cachedJigsawPalette
					if isSingle {
						candTmpl = getTemplateLocal(candidate.Location, tmplCache)
						if candTmpl != nil {
							candPal = selectJigsawPalette(candTmpl, [3]int{0, 0, 0})
						}
						// Fast-skip all 4 rotations when no jigsaw in the template has
						// a matching target name, while preserving exact RNG draw count.
						if candPal == nil || len(candPal.jigsaws) == 0 || (candPal.jigsawNameMask&wantTargetBit) == 0 {
							_ = random.NextIntN(4)
							_ = random.NextIntN(3)
							_ = random.NextIntN(2)
							if candPal != nil {
								n := len(candPal.jigsaws)
								if n > 1 {
									for r := 0; r < 4; r++ {
										for i := n; i > 1; i-- {
											_ = random.NextIntN(int32(i))
										}
									}
								}
							}
							continue
						}
					}

					rotsArr := [4]int{0, 1, 2, 3}
					rots := rotsArr[:]
					jigsawShuffleSlice(rots, random)
					for _, candidateRot := range rots {
						var childJigsaws []*preRotatedJigsaw
						if isSingle {
							// Fast-skip rotation when no jigsaw faces wantFront, preserving exact RNG draws.
							if pFront != jDirOther && (candPal.rotFrontMask[candidateRot]&wantFrontBit) == 0 {
								for i := len(candPal.jigsaws); i > 1; i-- {
									_ = random.NextIntN(int32(i))
								}
								continue
							}
							childJigsawsBuf = appendShuffledPreJigsawsFromPal(childJigsawsBuf, candPal, candidateRot, random, &prioScratchBuf)
							childJigsaws = childJigsawsBuf
						} else {
							childJigsawsBuf, candTmpl = appendShuffledPreJigsaws(childJigsawsBuf, candidate, [3]int{0, 0, 0}, candidateRot, random, tmplCache)
							childJigsaws = childJigsawsBuf
						}

						var zeroBB msBox
						zeroBBReady := false
						expandY := -1

						for _, childJigsaw := range childJigsaws {
							if pFront != jDirOther && childJigsaw.front != jDirOther {
								if childJigsaw.front != wantFront {
									continue
								}
								if needTop && wantTop != childJigsaw.top {
									continue
								}
								if wantTarget != childJigsaw.name {
									continue
								}
							} else if !jigsawCanAttachPre(parentJigsaw, childJigsaw) {
								continue
							}
							if !zeroBBReady {
								if candTmpl != nil {
									zeroBB = templateBoundingBox(candTmpl.size, [3]int{0, 0, 0}, candidateRot)
								} else {
									zeroBB = getElementBoundingBoxCached(candidate, [3]int{0, 0, 0}, candidateRot, tmplCache)
								}
								zeroBBReady = true
							}
							if def.UseExpansionHack && expandY < 0 {
								expandY = computeExpandY(candidate, childJigsaws, zeroBB)
							}

							childOffset := childJigsaw.relPos
							rawPos := [3]int{
								targetPos[0] - childOffset[0],
								targetPos[1] - childOffset[1],
								targetPos[2] - childOffset[2],
							}
							rawBB := msBox{
								minX: zeroBB.minX + rawPos[0],
								minY: zeroBB.minY + rawPos[1],
								minZ: zeroBB.minZ + rawPos[2],
								maxX: zeroBB.maxX + rawPos[0],
								maxY: zeroBB.maxY + rawPos[1],
								maxZ: zeroBB.maxZ + rawPos[2],
							}
							rawMinY := rawBB.minY
							childRigid := candidate.Projection == "rigid"
							childJigsawY := childOffset[1]
							deltaY := jigsawLocalY - childJigsawY + step[1]

							var placedMinY int
							if parentRigid && childRigid {
								placedMinY = parentMinY + deltaY
							} else {
								if cachedSurfaceY == -1<<30 {
									cachedSurfaceY = surfaceFirstFreeAt(jigsawPos[0], jigsawPos[2], false)
								}
								placedMinY = cachedSurfaceY - childJigsawY
							}
							moveY := placedMinY - rawMinY
							movedBB := rawBB
							movedBB.minY += moveY
							movedBB.maxY += moveY
							movedPos := [3]int{rawPos[0], rawPos[1] + moveY, rawPos[2]}

							if expandY > 0 {
								span := expandY + 1
								if cur := movedBB.maxY - movedBB.minY; cur > span {
									span = cur
								}
								movedBB.maxY = movedBB.minY + span
							}

							if collisionShape.collides(movedBB) {
								continue
							}
							collisionShape.subtract(movedBB)

							parentGroundDelta := piece.GroundLevelDelta
							childGroundDelta := 1
							if childRigid {
								childGroundDelta = parentGroundDelta - deltaY
							}

							childLiq := defLiq
							if candidate.OverrideLiquidSettings != "" {
								childLiq = candidate.OverrideLiquidSettings
							}

							childPiece := &JigsawPiece{
								Element:          candidate,
								Pos:              movedPos,
								GroundLevelDelta: childGroundDelta,
								Rotation:         candidateRot,
								Box:              movedBB,
								LiquidSettings:   childLiq,
							}

							var junctionY int
							if parentRigid {
								junctionY = parentMinY + jigsawLocalY
							} else if childRigid {
								junctionY = placedMinY + childJigsawY
							} else {
								if cachedSurfaceY == -1<<30 {
									cachedSurfaceY = surfaceFirstFreeAt(jigsawPos[0], jigsawPos[2], false)
								}
								junctionY = cachedSurfaceY + deltaY/2
							}

							piece.Junctions = append(piece.Junctions, JigsawJunction{
								SourceX:       targetPos[0],
								SourceGroundY: junctionY - jigsawLocalY + parentGroundDelta,
								SourceZ:       targetPos[2],
								DeltaY:        deltaY,
								DestProj:      candidate.Projection,
							})
							childPiece.Junctions = append(childPiece.Junctions, JigsawJunction{
								SourceX:       jigsawPos[0],
								SourceGroundY: junctionY - childJigsawY + childGroundDelta,
								SourceZ:       jigsawPos[2],
								DeltaY:        -deltaY,
								DestProj:      parentElem.Projection,
							})

							pieces = append(pieces, childPiece)
							if depth+1 <= maxDepth {
								placing.add(jigsawPieceState{
									piece: childPiece,
									free:  collisionShape,
									depth: depth + 1,
								}, placementPrio)
							}
							break candidateLoop
						}
					}
				}
			}
		}

		tryPlacingChildren(startPiece, free, 0)
		for placing.hasNext() {
			st := placing.next()
			tryPlacingChildren(st.piece, st.free, st.depth)
		}
	}

	totalBox := pieces[0].Box
	for _, p := range pieces[1:] {
		totalBox = msEncapsulate(totalBox, p.Box)
	}

	return &JigsawStart{
		StructureName:     def.Name,
		Step:              def.Step,
		TerrainAdaptation: def.TerrainAdaptation,
		ChunkX:            chunkX,
		ChunkZ:            chunkZ,
		StubPos:           stubPos,
		Box:               totalBox,
		Pieces:            pieces,
	}, nil
}

type jigsawCacheKey struct {
	setID string
	seed  int64
	sx    int32
	sz    int32
}

var (
	jigsawStartMu    sync.RWMutex
	jigsawStartCache = map[jigsawCacheKey]*JigsawStart{}
	jigsawInflight   = map[jigsawCacheKey]chan struct{}{}
)

func getCachedJigsawStart(seed int64, setID string, sx, sz int32) (*JigsawStart, bool) {
	jigsawStartMu.RLock()
	cached, ok := jigsawStartCache[jigsawCacheKey{setID: setID, seed: seed, sx: sx, sz: sz}]
	jigsawStartMu.RUnlock()
	return cached, ok
}

func putCachedJigsawStart(seed int64, setID string, sx, sz int32, start *JigsawStart) {
	jigsawStartMu.Lock()
	if len(jigsawStartCache) >= maxJigsawStartCacheEntries {
		clear(jigsawStartCache)
	}
	jigsawStartCache[jigsawCacheKey{setID: setID, seed: seed, sx: sx, sz: sz}] = start
	jigsawStartMu.Unlock()
}

// JigsawSetGenerationPoint checks if (sx, sz) is a valid start chunk for the
// given Jigsaw structure set (e.g. "minecraft:villages", "minecraft:pillager_outposts",
// "minecraft:ancient_cities", "minecraft:trail_ruins", "minecraft:trial_chambers")
// and returns its assembled JigsawStart.
func JigsawSetGenerationPoint(od *worldgen.OverworldDensity, sets *worldgen.StructureSets, setID string, seed int64, sx, sz int32) (*JigsawStart, error) {
	if sets == nil {
		return nil, nil
	}
	setID = normalizeResourceID(setID)
	set := sets.Sets[setID]
	if set == nil || !set.IsStartChunk(seed, sx, sz) {
		return nil, nil
	}
	if od != nil {
		key := jigsawCacheKey{setID: setID, seed: seed, sx: sx, sz: sz}
		for {
			jigsawStartMu.RLock()
			cached, ok := jigsawStartCache[key]
			wait := jigsawInflight[key]
			jigsawStartMu.RUnlock()
			if ok {
				return cached, nil
			}
			if wait != nil {
				<-wait
				continue
			}
			jigsawStartMu.Lock()
			if cached, ok := jigsawStartCache[key]; ok {
				jigsawStartMu.Unlock()
				return cached, nil
			}
			if wait := jigsawInflight[key]; wait != nil {
				jigsawStartMu.Unlock()
				<-wait
				continue
			}
			inflight := make(chan struct{})
			jigsawInflight[key] = inflight
			jigsawStartMu.Unlock()
			defer func() {
				jigsawStartMu.Lock()
				delete(jigsawInflight, key)
				close(inflight)
				jigsawStartMu.Unlock()
			}()
			break
		}
	}
	stub, ok := FindStructureSetStart(od, sets, setID, seed, sx, sz)
	if !ok || stub == nil {
		if od != nil {
			putCachedJigsawStart(seed, setID, sx, sz, nil)
		}
		return nil, nil
	}
	def := sets.Structures[stub.StructureName]
	if def == nil {
		return nil, nil
	}
	start, err := BuildJigsawStart(od, sets, def, seed, sx, sz, nil)
	if err == nil && od != nil {
		putCachedJigsawStart(seed, setID, sx, sz, start)
	}
	return start, err
}

// VillageGenerationPoint checks if (sx, sz) is a valid Village start chunk and
// returns its assembled JigsawStart.
func VillageGenerationPoint(od *worldgen.OverworldDensity, sets *worldgen.StructureSets, seed int64, sx, sz int32) (*JigsawStart, error) {
	return JigsawSetGenerationPoint(od, sets, "minecraft:villages", seed, sx, sz)
}

func parseFinalStateString(finalState string) (uint16, string, bool) {
	id, name, _, ok := parseFinalStateWithSNBT(finalState)
	return id, name, ok
}

func parseFinalStateWithSNBT(finalState string) (uint16, string, *nbt.Compound, bool) {
	finalState = strings.TrimSpace(finalState)
	if finalState == "" {
		return StateAir, "minecraft:air", nil, true
	}
	var snbtComp *nbt.Compound
	if cb := strings.IndexByte(finalState, '{'); cb >= 0 && strings.HasSuffix(finalState, "}") {
		snbtComp = parseSNBTCompound(finalState[cb:])
		finalState = strings.TrimSpace(finalState[:cb])
	}
	name := finalState
	var props map[string]string
	if br := strings.IndexByte(finalState, '['); br >= 0 && strings.HasSuffix(finalState, "]") {
		name = finalState[:br]
		propStr := finalState[br+1 : len(finalState)-1]
		if propStr != "" {
			props = make(map[string]string)
			for _, pair := range strings.Split(propStr, ",") {
				kv := strings.SplitN(pair, "=", 2)
				if len(kv) == 2 {
					props[strings.TrimSpace(kv[0])] = strings.TrimSpace(kv[1])
				}
			}
		}
	}
	if !strings.HasPrefix(name, "minecraft:") {
		name = "minecraft:" + name
	}
	if name == "minecraft:structure_void" {
		return 0, name, nil, false
	}
	id, ok := nameToStateID(name, props)
	if !ok {
		id, ok = nameToStateID(name, nil)
	}
	return id, name, snbtComp, ok
}

func isRandomizableContainerBlockName(name string) bool {
	switch normalizeResourceID(name) {
	case "minecraft:chest",
		"minecraft:trapped_chest",
		"minecraft:barrel",
		"minecraft:dispenser",
		"minecraft:dropper",
		"minecraft:hopper",
		"minecraft:crafter",
		"minecraft:decorated_pot":
		return true
	default:
		return strings.HasSuffix(name, "_shulker_box") || name == "minecraft:shulker_box"
	}
}

func testRulePredicate(pred worldgen.RulePredicateDef, stateID uint16, rng worldgen.RandomSource, fs *worldgen.FeatureSet) bool {
	switch pred.PredicateType {
	case "", "minecraft:always_true":
		return true
	case "minecraft:block_match":
		st, ok := stateByID(stateID)
		if !ok {
			return false
		}
		want := normalizeResourceID(pred.Block)
		return st.Name == want
	case "minecraft:blockstate_match":
		wantID, ok := nameToStateID(pred.BlockState.Name, pred.BlockState.Properties)
		if !ok {
			return false
		}
		return stateID == wantID
	case "minecraft:random_block_match":
		st, ok := stateByID(stateID)
		if !ok {
			return false
		}
		want := normalizeResourceID(pred.Block)
		return st.Name == want && rng.NextFloat() < pred.Probability
	case "minecraft:tag_match":
		if fs == nil {
			return false
		}
		st, ok := stateByID(stateID)
		if !ok {
			return false
		}
		tag := strings.TrimPrefix(pred.Tag, "#")
		tag = normalizeResourceID(tag)
		return blockTagContains(fs, tag, st.Name)
	default:
		return false
	}
}

func testPosPredicate(pred worldgen.PosPredicateDef, localPos, worldPos, pivot [3]int, rng worldgen.RandomSource) bool {
	switch pred.PredicateType {
	case "", "minecraft:always_true":
		return true
	case "minecraft:axis_aligned_linear_pos":
		var dist int
		switch pred.Axis {
		case "x":
			dist = absInt(localPos[0] - pivot[0])
		case "z":
			dist = absInt(localPos[2] - pivot[2])
		default: // "y"
			dist = absInt(localPos[1] - pivot[1])
		}
		t := float32(0)
		if pred.MaxDist > pred.MinDist {
			t = (float32(dist) - float32(pred.MinDist)) / float32(pred.MaxDist-pred.MinDist)
		}
		chance := pred.MinChance + t*(pred.MaxChance-pred.MinChance)
		return rng.NextFloat() <= chance
	default:
		return true
	}
}

// --- Precompiled StructureProcessor lists ---

type stateBitset [(totalBlockStates + 63) / 64]uint64

func (b *stateBitset) has(id uint16) bool {
	return int(id) < totalBlockStates && (b[id>>6]&(1<<(id&63))) != 0
}

func (b *stateBitset) set(id uint16) {
	if int(id) < totalBlockStates {
		b[id>>6] |= 1 << (id & 63)
	}
}

const (
	cPredAlwaysTrue uint8 = iota
	cPredNever
	cPredBlockMatchRange
	cPredBlockMatchName
	cPredBlockStateMatch
	cPredRandomBlockMatchRange
	cPredRandomBlockMatchName
	cPredTagMatch
)

type compiledRulePredicate struct {
	kind      uint8
	minID     uint16
	maxID     uint16
	stateID   uint16
	prob      float32
	blockName string
	tagBits   *stateBitset
}

const (
	cPosAlwaysTrue uint8 = iota
	cPosAxisLinear
)

const (
	cBEModNone uint8 = iota
	cBEModAppendLoot
	cBEModAppendStatic
	cBEModClear
)

type compiledRule struct {
	input        compiledRulePredicate
	loc          compiledRulePredicate
	posKind      uint8
	posAxis      uint8 // 0=x, 1=y, 2=z
	posMinDist   int
	posMaxDist   int
	posMinChance float32
	posMaxChance float32
	outID        uint16
	outName      string
	outOK        bool
	beModKind    uint8
	beLootTable  string
	beStaticNBT  *nbt.Compound
}

const (
	cProcRule uint8 = iota
	cProcBlockRot
	cProcProtectedBlocks
	cProcBlackstoneReplace
	cProcBlockIgnore
	cProcCapped
)

type compiledProcessor struct {
	kind             uint8
	rules            []compiledRule
	anyRuleUsesLoc   bool
	inputAnyMatchAll bool
	inputAnyBits     *stateBitset
	integrity        float32
	rottableAll      bool
	rottableBits     *stateBitset
	protectedBits    *stateBitset
	ignoreBits       *stateBitset
	limit            int
	delegate         *compiledProcessor
}

type compiledProcessorList struct {
	procs        []compiledProcessor
	hasCapped    bool
	hasNonCapped bool
}

type compiledProcRefKey struct {
	ref string
	fs  *worldgen.FeatureSet
}

type compiledInlineProcKey struct {
	ptr *worldgen.ProcessorDef
	n   int
	fs  *worldgen.FeatureSet
}

var (
	compiledProcMu          sync.RWMutex
	compiledProcRefCache    = map[compiledProcRefKey]*compiledProcessorList{}
	compiledInlineProcCache = map[compiledInlineProcKey]*compiledProcessorList{}
	tagBitsetMu             sync.RWMutex
	tagBitsetCache          = map[tagBitsetKey]*stateBitset{}
)

type tagBitsetKey struct {
	tag string
	fs  *worldgen.FeatureSet
}

func getTagBitset(fs *worldgen.FeatureSet, tag string) *stateBitset {
	if fs == nil || tag == "" {
		return nil
	}
	norm := normalizeResourceID(strings.TrimPrefix(tag, "#"))
	key := tagBitsetKey{tag: norm, fs: fs}
	tagBitsetMu.RLock()
	if bs, ok := tagBitsetCache[key]; ok {
		tagBitsetMu.RUnlock()
		return bs
	}
	tagBitsetMu.RUnlock()

	jigsawStateTablesOnce.Do(buildJigsawStateTables)
	bs := new(stateBitset)
	for name, ids := range idsByName {
		if blockTagContains(fs, norm, name) {
			for _, id := range ids {
				bs.set(id)
			}
		}
	}
	tagBitsetMu.Lock()
	if len(tagBitsetCache) >= 512 {
		clear(tagBitsetCache)
	}
	tagBitsetCache[key] = bs
	tagBitsetMu.Unlock()
	return bs
}

func compileRulePredicate(pred worldgen.RulePredicateDef, fs *worldgen.FeatureSet) compiledRulePredicate {
	switch pred.PredicateType {
	case "", "minecraft:always_true":
		return compiledRulePredicate{kind: cPredAlwaysTrue}
	case "minecraft:block_match":
		want := normalizeResourceID(pred.Block)
		if ids := idsByName[want]; len(ids) > 0 {
			minID, maxID := ids[0], ids[0]
			for _, id := range ids[1:] {
				if id < minID {
					minID = id
				}
				if id > maxID {
					maxID = id
				}
			}
			if int(maxID-minID)+1 == len(ids) {
				return compiledRulePredicate{kind: cPredBlockMatchRange, minID: minID, maxID: maxID, blockName: want}
			}
		}
		return compiledRulePredicate{kind: cPredBlockMatchName, blockName: want}
	case "minecraft:blockstate_match":
		wantID, ok := nameToStateID(pred.BlockState.Name, pred.BlockState.Properties)
		if !ok {
			return compiledRulePredicate{kind: cPredNever}
		}
		return compiledRulePredicate{kind: cPredBlockStateMatch, stateID: wantID}
	case "minecraft:random_block_match":
		want := normalizeResourceID(pred.Block)
		if ids := idsByName[want]; len(ids) > 0 {
			minID, maxID := ids[0], ids[0]
			for _, id := range ids[1:] {
				if id < minID {
					minID = id
				}
				if id > maxID {
					maxID = id
				}
			}
			if int(maxID-minID)+1 == len(ids) {
				return compiledRulePredicate{kind: cPredRandomBlockMatchRange, minID: minID, maxID: maxID, prob: pred.Probability, blockName: want}
			}
		}
		return compiledRulePredicate{kind: cPredRandomBlockMatchName, prob: pred.Probability, blockName: want}
	case "minecraft:tag_match":
		if fs == nil {
			return compiledRulePredicate{kind: cPredNever}
		}
		return compiledRulePredicate{kind: cPredTagMatch, tagBits: getTagBitset(fs, pred.Tag)}
	default:
		return compiledRulePredicate{kind: cPredNever}
	}
}

func compileRuleProcessor(proc worldgen.ProcessorDef, fs *worldgen.FeatureSet) compiledProcessor {
	rules := make([]compiledRule, len(proc.Rules))
	anyLoc := false
	inputAnyAll := false
	var inputAnyBits *stateBitset
	for i, rule := range proc.Rules {
		inp := compileRulePredicate(rule.InputPredicate, fs)
		loc := compileRulePredicate(rule.LocationPredicate, fs)
		if loc.kind != cPredAlwaysTrue {
			anyLoc = true
		}
		if !inputAnyAll {
			switch inp.kind {
			case cPredAlwaysTrue:
				inputAnyAll = true
				inputAnyBits = nil
			case cPredBlockMatchRange, cPredRandomBlockMatchRange:
				if inputAnyBits == nil {
					inputAnyBits = new(stateBitset)
				}
				for id := int(inp.minID); id <= int(inp.maxID); id++ {
					inputAnyBits.set(uint16(id))
				}
			case cPredBlockMatchName, cPredRandomBlockMatchName:
				if inputAnyBits == nil {
					inputAnyBits = new(stateBitset)
				}
				for _, id := range idsByName[inp.blockName] {
					inputAnyBits.set(id)
				}
			case cPredBlockStateMatch:
				if inputAnyBits == nil {
					inputAnyBits = new(stateBitset)
				}
				inputAnyBits.set(inp.stateID)
			case cPredTagMatch:
				if inp.tagBits != nil {
					if inputAnyBits == nil {
						inputAnyBits = new(stateBitset)
					}
					for w := range inputAnyBits {
						inputAnyBits[w] |= inp.tagBits[w]
					}
				}
			}
		}
		cr := compiledRule{
			input: inp,
			loc:   loc,
		}
		if rule.PositionPredicate.PredicateType == "minecraft:axis_aligned_linear_pos" {
			cr.posKind = cPosAxisLinear
			switch rule.PositionPredicate.Axis {
			case "x":
				cr.posAxis = 0
			case "z":
				cr.posAxis = 2
			default:
				cr.posAxis = 1
			}
			cr.posMinDist = rule.PositionPredicate.MinDist
			cr.posMaxDist = rule.PositionPredicate.MaxDist
			cr.posMinChance = rule.PositionPredicate.MinChance
			cr.posMaxChance = rule.PositionPredicate.MaxChance
		}
		if outID, ok := nameToStateID(rule.OutputState.Name, rule.OutputState.Properties); ok {
			cr.outID = outID
			cr.outName = rule.OutputState.Name
			cr.outOK = true
		}
		switch rule.BlockEntityModifier.Type {
		case "minecraft:append_loot":
			if rule.BlockEntityModifier.LootTable != "" {
				cr.beModKind = cBEModAppendLoot
				cr.beLootTable = rule.BlockEntityModifier.LootTable
			}
		case "minecraft:append_static":
			if len(rule.BlockEntityModifier.Data) > 0 {
				cr.beModKind = cBEModAppendStatic
				cr.beStaticNBT = mapToNBTCompound(rule.BlockEntityModifier.Data)
			}
		case "minecraft:clear":
			cr.beModKind = cBEModClear
		}
		rules[i] = cr
	}
	return compiledProcessor{
		kind:             cProcRule,
		rules:            rules,
		anyRuleUsesLoc:   anyLoc,
		inputAnyMatchAll: inputAnyAll,
		inputAnyBits:     inputAnyBits,
	}
}

func compileProcessors(procs []worldgen.ProcessorDef, fs *worldgen.FeatureSet) *compiledProcessorList {
	if len(procs) == 0 {
		return nil
	}
	jigsawStateTablesOnce.Do(buildJigsawStateTables)
	out := &compiledProcessorList{
		procs: make([]compiledProcessor, 0, len(procs)),
	}
	for _, proc := range procs {
		switch proc.ProcessorType {
		case "minecraft:rule":
			out.procs = append(out.procs, compileRuleProcessor(proc, fs))
			out.hasNonCapped = true
		case "minecraft:block_rot":
			cp := compiledProcessor{
				kind:      cProcBlockRot,
				integrity: proc.Integrity,
			}
			if len(proc.RottableBlocks) == 0 {
				cp.rottableAll = true
			} else {
				bs := new(stateBitset)
				for _, entry := range proc.RottableBlocks {
					if strings.HasPrefix(entry, "#") {
						if tbs := getTagBitset(fs, entry); tbs != nil {
							for i := range bs {
								bs[i] |= tbs[i]
							}
						}
					} else {
						want := normalizeResourceID(entry)
						for _, id := range idsByName[want] {
							bs.set(id)
						}
					}
				}
				cp.rottableBits = bs
			}
			out.procs = append(out.procs, cp)
			out.hasNonCapped = true
		case "minecraft:protected_blocks":
			if fs != nil && proc.ProtectedTag != "" {
				out.procs = append(out.procs, compiledProcessor{
					kind:          cProcProtectedBlocks,
					protectedBits: getTagBitset(fs, proc.ProtectedTag),
				})
				out.hasNonCapped = true
			}
		case "minecraft:blackstone_replace":
			out.procs = append(out.procs, compiledProcessor{kind: cProcBlackstoneReplace})
			out.hasNonCapped = true
		case "minecraft:block_ignore":
			bs := new(stateBitset)
			for _, b := range proc.Blocks {
				want := normalizeResourceID(b.Name)
				for _, id := range idsByName[want] {
					bs.set(id)
				}
			}
			out.procs = append(out.procs, compiledProcessor{
				kind:       cProcBlockIgnore,
				ignoreBits: bs,
			})
			out.hasNonCapped = true
		case "minecraft:capped":
			if proc.Delegate != nil && proc.Delegate.ProcessorType == "minecraft:rule" && proc.Limit > 0 {
				del := compileRuleProcessor(*proc.Delegate, fs)
				out.procs = append(out.procs, compiledProcessor{
					kind:     cProcCapped,
					limit:    proc.Limit,
					delegate: &del,
				})
				out.hasCapped = true
			}
		}
	}
	if len(out.procs) == 0 {
		return nil
	}
	return out
}

func resolveCompiledProcessors(reg *worldgen.JigsawDataRegistry, elem worldgen.PoolElementDef, fs *worldgen.FeatureSet) *compiledProcessorList {
	if len(elem.InlineProcessors) > 0 {
		key := compiledInlineProcKey{ptr: &elem.InlineProcessors[0], n: len(elem.InlineProcessors), fs: fs}
		compiledProcMu.RLock()
		if cached, ok := compiledInlineProcCache[key]; ok {
			compiledProcMu.RUnlock()
			return cached
		}
		compiledProcMu.RUnlock()

		compiled := compileProcessors(elem.InlineProcessors, fs)
		compiledProcMu.Lock()
		if len(compiledInlineProcCache) >= 1024 {
			clear(compiledInlineProcCache)
		}
		compiledInlineProcCache[key] = compiled
		compiledProcMu.Unlock()
		return compiled
	}
	if elem.ProcessorsRef == "" || elem.ProcessorsRef == "minecraft:empty" {
		return nil
	}
	ref := elem.ProcessorsRef
	if !strings.HasPrefix(ref, "minecraft:") {
		ref = "minecraft:" + ref
	}
	key := compiledProcRefKey{ref: ref, fs: fs}
	compiledProcMu.RLock()
	if cached, ok := compiledProcRefCache[key]; ok {
		compiledProcMu.RUnlock()
		return cached
	}
	compiledProcMu.RUnlock()

	raw := reg.ProcessorLists[ref]
	compiled := compileProcessors(raw, fs)
	compiledProcMu.Lock()
	if len(compiledProcRefCache) >= 1024 {
		clear(compiledProcRefCache)
	}
	compiledProcRefCache[key] = compiled
	compiledProcMu.Unlock()
	return compiled
}

func testCompiledRulePredicate(pred *compiledRulePredicate, stateID uint16, rng *worldgen.Legacy) bool {
	switch pred.kind {
	case cPredAlwaysTrue:
		return true
	case cPredBlockMatchRange:
		return stateID >= pred.minID && stateID <= pred.maxID
	case cPredBlockMatchName:
		return int(stateID) < totalBlockStates && stateByIDTable[stateID].Name == pred.blockName
	case cPredBlockStateMatch:
		return stateID == pred.stateID
	case cPredRandomBlockMatchRange:
		return stateID >= pred.minID && stateID <= pred.maxID && rng.NextFloat() < pred.prob
	case cPredRandomBlockMatchName:
		return int(stateID) < totalBlockStates && stateByIDTable[stateID].Name == pred.blockName && rng.NextFloat() < pred.prob
	case cPredTagMatch:
		return pred.tagBits != nil && pred.tagBits.has(stateID)
	default:
		return false
	}
}

func testCompiledPosPredicate(rule *compiledRule, localPos [3]int, rng *worldgen.Legacy) bool {
	if rule.posKind == cPosAlwaysTrue {
		return true
	}
	var dist int
	switch rule.posAxis {
	case 0:
		dist = absInt(localPos[0])
	case 2:
		dist = absInt(localPos[2])
	default:
		dist = absInt(localPos[1])
	}
	t := float32(0)
	if rule.posMaxDist > rule.posMinDist {
		t = (float32(dist) - float32(rule.posMinDist)) / float32(rule.posMaxDist-rule.posMinDist)
	}
	chance := rule.posMinChance + t*(rule.posMaxChance-rule.posMinChance)
	return rng.NextFloat() <= chance
}

// computeRotateTemplateState computes the rotated state ID for a single state.
func computeRotateTemplateState(state uint16, entry stateName, rot int) uint16 {
	props := make(map[string]string, len(entry.Properties))
	for k, v := range entry.Properties {
		props[k] = v
	}
	changed := false
	if f, has := props["facing"]; has {
		nf := rotateJigsawDirection(f, rot)
		if nf != f {
			props["facing"] = nf
			changed = true
		}
	}
	if ax, has := props["axis"]; has && (rot == 1 || rot == 3) {
		switch ax {
		case "x":
			props["axis"] = "z"
			changed = true
		case "z":
			props["axis"] = "x"
			changed = true
		}
	}
	_, hasN := props["north"]
	_, hasE := props["east"]
	_, hasS := props["south"]
	_, hasW := props["west"]
	if hasN && hasE && hasS && hasW {
		n, e, s, w := props["north"], props["east"], props["south"], props["west"]
		switch rot {
		case 1:
			props["east"], props["south"], props["west"], props["north"] = n, e, s, w
		case 2:
			props["south"], props["west"], props["north"], props["east"] = n, e, s, w
		case 3:
			props["west"], props["north"], props["east"], props["south"] = n, e, s, w
		}
		changed = true
	}
	if rotStr, hasRot := props["rotation"]; hasRot {
		if rVal, err := strconv.Atoi(rotStr); err == nil {
			nr := (rVal + rot*4) & 15
			if nr != rVal {
				props["rotation"] = strconv.Itoa(nr)
				changed = true
			}
		}
	}
	if !changed {
		return state
	}
	if id, ok := nameToStateID(entry.Name, props); ok {
		return id
	}
	return state
}

// rotateTemplateState applies StructureTemplate's Rotation (0=NONE, 1=CW_90, 2=CW_180, 3=CCW_90)
// to a block state ID.
func rotateTemplateState(state uint16, rotation int) uint16 {
	rot := rotation & 3
	if rot == 0 || int(state) >= totalBlockStates {
		return state
	}
	jigsawStateTablesOnce.Do(buildJigsawStateTables)
	return rotatedStateTable[rot][state]
}

func (r *decorationRegion) placeBlockPileFeature(random worldgen.RandomSource, origin [3]int, featureName string) {
	if origin[1] < MinY+5 {
		return
	}
	rx := 2 + int(random.NextIntN(2))
	rz := 2 + int(random.NextIntN(2))

	clean := strings.TrimPrefix(featureName, "minecraft:")
	samplePileState := func() uint16 {
		switch clean {
		case "pile_hay":
			axes := [3]string{"x", "y", "z"}
			ax := axes[int(random.NextIntN(3))]
			id, _ := nameToStateID("minecraft:hay_block", map[string]string{"axis": ax})
			return id
		case "pile_melon":
			id, _ := nameToStateID("minecraft:melon", nil)
			return id
		case "pile_snow":
			id, _ := nameToStateID("minecraft:snow_block", nil)
			return id
		case "pile_ice":
			// weight 5 ice, weight 1 blue_ice
			if random.NextIntN(6) == 5 {
				id, _ := nameToStateID("minecraft:blue_ice", nil)
				return id
			}
			id, _ := nameToStateID("minecraft:ice", nil)
			return id
		case "pile_pumpkin":
			// weight 19 pumpkin, weight 1 jack_o_lantern
			if random.NextIntN(20) == 19 {
				id, _ := nameToStateID("minecraft:jack_o_lantern", map[string]string{"facing": "north"})
				return id
			}
			id, _ := nameToStateID("minecraft:pumpkin", nil)
			return id
		default:
			id, _ := nameToStateID("minecraft:hay_block", map[string]string{"axis": "y"})
			return id
		}
	}

	// BlockPos.betweenClosed iterates Z outer, Y middle, X inner.
	for z := origin[2] - rz; z <= origin[2]+rz; z++ {
		for y := origin[1]; y <= origin[1]+1; y++ {
			for x := origin[0] - rx; x <= origin[0]+rx; x++ {
				dx := origin[0] - x
				dz := origin[2] - z
				distSq := float32(dx*dx + dz*dz)
				thresh := random.NextFloat()*10.0 - random.NextFloat()*6.0
				shouldTry := false
				if distSq <= thresh {
					shouldTry = true
				} else if float64(random.NextFloat()) < 0.031 {
					shouldTry = true
				}
				if !shouldTry {
					continue
				}
				if !isAirState(r.getBlock(x, y, z)) {
					continue
				}
				below := r.getBlock(x, y-1, z)
				mayPlace := false
				if st, ok := stateByID(below); ok && st.Name == "minecraft:dirt_path" {
					mayPlace = random.NextBoolean()
				} else {
					mayPlace = isFaceSturdy(below)
				}
				if mayPlace {
					state := samplePileState()
					r.setBlockGlobal(x, y, z, state)
				}
			}
		}
	}
}

var blackstoneReplacements = map[string]string{
	"minecraft:cobblestone":              "minecraft:blackstone",
	"minecraft:mossy_cobblestone":        "minecraft:blackstone",
	"minecraft:stone":                    "minecraft:polished_blackstone",
	"minecraft:stone_bricks":             "minecraft:polished_blackstone_bricks",
	"minecraft:mossy_stone_bricks":       "minecraft:polished_blackstone_bricks",
	"minecraft:cobblestone_stairs":       "minecraft:blackstone_stairs",
	"minecraft:mossy_cobblestone_stairs": "minecraft:blackstone_stairs",
	"minecraft:stone_stairs":             "minecraft:polished_blackstone_stairs",
	"minecraft:stone_brick_stairs":       "minecraft:polished_blackstone_brick_stairs",
	"minecraft:mossy_stone_brick_stairs": "minecraft:polished_blackstone_brick_stairs",
	"minecraft:cobblestone_slab":         "minecraft:blackstone_slab",
	"minecraft:mossy_cobblestone_slab":   "minecraft:blackstone_slab",
	"minecraft:smooth_stone_slab":        "minecraft:polished_blackstone_slab",
	"minecraft:stone_slab":               "minecraft:polished_blackstone_slab",
	"minecraft:stone_brick_slab":         "minecraft:polished_blackstone_brick_slab",
	"minecraft:mossy_stone_brick_slab":   "minecraft:polished_blackstone_brick_slab",
	"minecraft:stone_brick_wall":         "minecraft:polished_blackstone_brick_wall",
	"minecraft:mossy_stone_brick_wall":   "minecraft:polished_blackstone_brick_wall",
	"minecraft:cobblestone_wall":         "minecraft:blackstone_wall",
	"minecraft:mossy_cobblestone_wall":   "minecraft:blackstone_wall",
	"minecraft:chiseled_stone_bricks":    "minecraft:chiseled_polished_blackstone",
	"minecraft:cracked_stone_bricks":     "minecraft:cracked_polished_blackstone_bricks",
	"minecraft:iron_bars":                "minecraft:chain",
}

func applyBlackstoneReplacement(curState uint16, curName string) (uint16, string) {
	jigsawStateTablesOnce.Do(buildJigsawStateTables)
	if int(curState) < totalBlockStates && stateByIDTable[curState].Name == curName {
		return blackstoneReplStateTable[curState], blackstoneReplNameTable[curState]
	}
	replName, ok := blackstoneReplacements[normalizeResourceID(curName)]
	if !ok {
		return curState, curName
	}
	if st, ok := stateByID(curState); ok && len(st.Properties) > 0 {
		if id, ok := nameToStateID(replName, st.Properties); ok {
			return id, replName
		}
	}
	if id, ok := nameToStateID(replName, nil); ok {
		return id, replName
	}
	return curState, curName
}

func matchesRottableBlocks(blockName string, rottable []string, fs *worldgen.FeatureSet) bool {
	if len(rottable) == 0 {
		return true
	}
	want := normalizeResourceID(blockName)
	for _, entry := range rottable {
		if strings.HasPrefix(entry, "#") {
			if fs != nil {
				tag := normalizeResourceID(strings.TrimPrefix(entry, "#"))
				if blockTagContains(fs, tag, want) {
					return true
				}
			}
			continue
		}
		if normalizeResourceID(entry) == want {
			return true
		}
	}
	return false
}

type processedJigsawBlock struct {
	origPos       [3]int
	worldPos      [3]int
	curState      uint16
	origIsRand    bool
	origBlockName string
	curName       string
	origNBT       *nbt.Compound
	ruleLootTable string
	ruleLootSeed  int64
}

var (
	jigsawSurvivorsPool = sync.Pool{
		New: func() any {
			s := make([]processedJigsawBlock, 0, 256)
			return &s
		},
	}
	jigsawOrderPool = sync.Pool{
		New: func() any {
			s := make([]int, 0, 256)
			return &s
		},
	}
)

func localClipBounds(chunkBox msBox, pos [3]int, rot int) (minX, maxX, minZ, maxZ int) {
	switch rot & 3 {
	case 1: // wx = pos[0] - z, wz = pos[2] + x
		return chunkBox.minZ - pos[2], chunkBox.maxZ - pos[2], pos[0] - chunkBox.maxX, pos[0] - chunkBox.minX
	case 2: // wx = pos[0] - x, wz = pos[2] - z
		return pos[0] - chunkBox.maxX, pos[0] - chunkBox.minX, pos[2] - chunkBox.maxZ, pos[2] - chunkBox.minZ
	case 3: // wx = pos[0] + z, wz = pos[2] - x
		return pos[2] - chunkBox.maxZ, pos[2] - chunkBox.minZ, chunkBox.minX - pos[0], chunkBox.maxX - pos[0]
	default: // wx = pos[0] + x, wz = pos[2] + z
		return chunkBox.minX - pos[0], chunkBox.maxX - pos[0], chunkBox.minZ - pos[2], chunkBox.maxZ - pos[2]
	}
}

func placeJigsawElementInChunk(
	region *decorationRegion,
	reg *worldgen.JigsawDataRegistry,
	fs *worldgen.FeatureSet,
	elem worldgen.PoolElementDef,
	pos [3]int,
	rotation int,
	chunkBox msBox,
	random worldgen.RandomSource,
	liquidSettings string,
) {
	switch elem.ElementType {
	case "minecraft:empty_pool_element":
		return
	case "minecraft:list_pool_element":
		for _, sub := range elem.Elements {
			placeJigsawElementInChunk(region, reg, fs, sub, pos, rotation, chunkBox, random, liquidSettings)
		}
		return
	case "minecraft:feature_pool_element":
		if pos[0] < chunkBox.minX || pos[0] > chunkBox.maxX ||
			pos[1] < chunkBox.minY || pos[1] > chunkBox.maxY ||
			pos[2] < chunkBox.minZ || pos[2] > chunkBox.maxZ {
			return
		}
		clean := strings.TrimPrefix(elem.Feature, "minecraft:")
		if strings.HasPrefix(clean, "pile_") {
			region.placeBlockPileFeature(random, pos, clean)
			return
		}
		if fs != nil {
			fpos := worldgen.FeaturePosition{X: pos[0], Y: pos[1], Z: pos[2]}
			placedName := "minecraft:" + clean
			if placed, ok := fs.Placed[placedName]; ok {
				ctx := region.placementContext(nil)
				_ = fs.ForEachPlacementPosition(placedName, random, fpos, ctx, func(p worldgen.FeaturePosition) error {
					return region.placeConfiguredVegetation(fs, random, p, placed.Feature, ctx)
				})
			} else {
				_ = region.placeConfiguredVegetation(fs, random, fpos, placedName, region.placementContext(nil))
			}
		}
		return
	case "minecraft:single_pool_element", "minecraft:legacy_single_pool_element":
		tmpl, err := loadCachedJigsawTemplate(elem.Location)
		if err != nil || tmpl == nil {
			return
		}
		pal := selectJigsawPalette(tmpl, pos)
		if pal == nil {
			return
		}
		jigsawStateTablesOnce.Do(buildJigsawStateTables)

		rot := rotation & 3
		isLegacy := elem.ElementType == "minecraft:legacy_single_pool_element"
		terrainMatching := elem.Projection == "terrain_matching"
		applyWaterlogging := liquidSettings == "apply_waterlogging"
		cList := resolveCompiledProcessors(reg, elem, fs)
		hasCapped := cList != nil && cList.hasCapped
		hasNonCapped := cList != nil && cList.hasNonCapped

		// Determine if chunkBox lies within a single chunk and snapshot a 128-bit
		// bloom filter of existing block entity positions so non-BE blocks skip
		// removeStructureBlockEntity mutex locks with zero false negatives.
		singleChunk := region != nil && (chunkBox.minX>>4 == chunkBox.maxX>>4) && (chunkBox.minZ>>4 == chunkBox.maxZ>>4)
		var beBloom0, beBloom1 uint64
		if singleChunk {
			if ch := region.chunkAt(int32(chunkBox.minX>>4), int32(chunkBox.minZ>>4)); ch != nil {
				ch.mu.RLock()
				for bi := range ch.blockEntities {
					be := &ch.blockEntities[bi]
					h := uint(be.X*73856093^be.Y*19349663^be.Z*83492791) & 127
					if h < 64 {
						beBloom0 |= 1 << h
					} else {
						beBloom1 |= 1 << (h - 64)
					}
				}
				ch.mu.RUnlock()
			}
		}

		// Precompute local-space clipping bounds so out-of-chunk template blocks skip
		// immediately with 4 integer compares and zero coordinate transform calls.
		lMinX, lMaxX, lMinZ, lMaxZ := localClipBounds(chunkBox, pos, rot)
		lMinY := chunkBox.minY - pos[1]
		lMaxY := chunkBox.maxY - pos[1]

		placeFinalBlock := func(
			worldPos [3]int,
			curState uint16,
			curName string,
			origBlockName string,
			origNBT *nbt.Compound,
			origIsRand bool,
			ruleLootTable string,
			ruleLootSeed int64,
			existing uint16,
			haveExisting bool,
		) {
			if int(curState) < totalBlockStates {
				if jigsawBlockStateFlags[curState]&jFlagStructureVoid != 0 {
					return
				}
			} else if curName == "minecraft:structure_void" {
				return
			}

			stateToPlace := curState
			if rot != 0 && int(curState) < totalBlockStates {
				stateToPlace = rotatedStateTable[rot][curState]
			}

			// RandomizableContainer LootTableSeed draw on chunk's decoration random.
			// In StructureTemplate.placeInWorld, blockInfo.nbt is only applied when
			// the placed block at worldPos still creates a matching BlockEntity.
			keepTemplateNBT := origNBT != nil && origBlockName != "minecraft:jigsaw" && curName == origBlockName
			var containerLootSeed int64
			if keepTemplateNBT && origIsRand && ruleLootTable == "" {
				containerLootSeed = random.NextLong()
			}

			// Waterlogging check if APPLY_WATERLOGGING.
			// Only read the existing world block when stateToPlace can actually be waterlogged.
			if applyWaterlogging && int(stateToPlace) < totalBlockStates {
				if wlID := jigsawWaterloggedStateTable[stateToPlace]; wlID != stateToPlace {
					if !haveExisting {
						existing = region.getBlock(worldPos[0], worldPos[1], worldPos[2])
					}
					if isWaterState(existing) {
						stateToPlace = wlID
					}
				}
			}

			region.setBlockGlobal(worldPos[0], worldPos[1], worldPos[2], stateToPlace)

			if ruleLootTable != "" {
				if keepTemplateNBT {
					if be, ok := extractTemplateBlockEntity(worldPos[0], worldPos[1], worldPos[2], curName, origNBT, ruleLootSeed); ok {
						be.LootTable = ruleLootTable
						be.LootTableSeed = ruleLootSeed
						be.Items = nil
						region.addStructureBlockEntity(be)
						h := uint(worldPos[0]*73856093^worldPos[1]*19349663^worldPos[2]*83492791) & 127
						if h < 64 {
							beBloom0 |= 1 << h
						} else {
							beBloom1 |= 1 << (h - 64)
						}
						return
					}
				}
				beID := defaultBEIDForState(curState, curName)
				if beID == "" {
					beID = "minecraft:brushable_block"
				}
				region.addStructureBlockEntity(StructureBlockEntity{
					ID:            beID,
					X:             worldPos[0],
					Y:             worldPos[1],
					Z:             worldPos[2],
					LootTable:     ruleLootTable,
					LootTableSeed: ruleLootSeed,
				})
				h := uint(worldPos[0]*73856093^worldPos[1]*19349663^worldPos[2]*83492791) & 127
				if h < 64 {
					beBloom0 |= 1 << h
				} else {
					beBloom1 |= 1 << (h - 64)
				}
			} else if keepTemplateNBT {
				if be, ok := extractTemplateBlockEntity(worldPos[0], worldPos[1], worldPos[2], curName, origNBT, containerLootSeed); ok {
					region.addStructureBlockEntity(be)
					h := uint(worldPos[0]*73856093^worldPos[1]*19349663^worldPos[2]*83492791) & 127
					if h < 64 {
						beBloom0 |= 1 << h
					} else {
						beBloom1 |= 1 << (h - 64)
					}
				} else if !singleChunk {
					region.removeStructureBlockEntity(worldPos[0], worldPos[1], worldPos[2])
				} else if beBloom0 != 0 || beBloom1 != 0 {
					h := uint(worldPos[0]*73856093^worldPos[1]*19349663^worldPos[2]*83492791) & 127
					if (h < 64 && beBloom0&(1<<h) != 0) || (h >= 64 && beBloom1&(1<<(h-64)) != 0) {
						region.removeStructureBlockEntity(worldPos[0], worldPos[1], worldPos[2])
					}
				}
			} else if beID := defaultBEIDForState(curState, curName); beID != "" {
				region.addStructureBlockEntity(StructureBlockEntity{
					ID: beID,
					X:  worldPos[0],
					Y:  worldPos[1],
					Z:  worldPos[2],
				})
				h := uint(worldPos[0]*73856093^worldPos[1]*19349663^worldPos[2]*83492791) & 127
				if h < 64 {
					beBloom0 |= 1 << h
				} else {
					beBloom1 |= 1 << (h - 64)
				}
			} else if !singleChunk {
				region.removeStructureBlockEntity(worldPos[0], worldPos[1], worldPos[2])
			} else if beBloom0 != 0 || beBloom1 != 0 {
				h := uint(worldPos[0]*73856093^worldPos[1]*19349663^worldPos[2]*83492791) & 127
				if (h < 64 && beBloom0&(1<<h) != 0) || (h >= 64 && beBloom1&(1<<(h-64)) != 0) {
					region.removeStructureBlockEntity(worldPos[0], worldPos[1], worldPos[2])
				}
			}
		}

		// When neither CappedProcessor nor terrainMatching is active, every template
		// block lands at a unique worldPos and does not interfere with later blocks'
		// processBlock reads, so we process and place directly in a single pass with
		// zero survivors buffer allocation.
		singlePass := !hasCapped && !terrainMatching

		var survPtr *[]processedJigsawBlock
		var survivors []processedJigsawBlock
		if !singlePass {
			survPtr = jigsawSurvivorsPool.Get().(*[]processedJigsawBlock)
			survivors = (*survPtr)[:0]
			defer func() {
				clear(survivors)
				if cap(survivors) <= 16384 {
					*survPtr = survivors[:0]
					jigsawSurvivorsPool.Put(survPtr)
				}
			}()
		}

		blocks := pal.blocks
		cBlocks := pal.compactBlocks
		var ruleRng worldgen.Legacy

		for i := range cBlocks {
			cb := cBlocks[i]
			ox, oy, oz := int(cb.x), int(cb.y), int(cb.z)
			if ox < lMinX || ox > lMaxX || oz < lMinZ || oz > lMaxZ {
				continue
			}
			if !terrainMatching && (oy < lMinY || oy > lMaxY) {
				continue
			}
			origPos := [3]int{ox, oy, oz}

			var worldPos [3]int
			switch rot {
			case 1:
				worldPos = [3]int{pos[0] - oz, pos[1] + oy, pos[2] + ox}
			case 2:
				worldPos = [3]int{pos[0] - ox, pos[1] + oy, pos[2] - oz}
			case 3:
				worldPos = [3]int{pos[0] + oz, pos[1] + oy, pos[2] - ox}
			default:
				worldPos = [3]int{pos[0] + ox, pos[1] + oy, pos[2] + oz}
			}

			curState := cb.state
			flags := cb.flags

			// 1. SinglePoolElement runs BlockIgnoreProcessor.STRUCTURE_BLOCK first.
			if !isLegacy && flags&jFlagStructureBlock != 0 {
				continue
			}

			var curName, origBlockName string
			if int(curState) < totalBlockStates {
				curName = stateByIDTable[curState].Name
				origBlockName = curName
			} else {
				curName = blocks[i].BlockName
				origBlockName = curName
			}
			var origNBT *nbt.Compound
			if cb.hasNBT {
				origNBT = blocks[i].NBT
			}
			origIsRand := cb.isRand

			// 2. JigsawReplacementProcessor.
			if flags&jFlagJigsaw != 0 {
				jfIdx := cb.jigsawIdx
				if jfIdx < 0 {
					continue
				}
				jf := &pal.jigsawFinals[jfIdx]
				if !jf.keep {
					continue
				}
				curState = jf.id
				curName = jf.name
				origBlockName = jf.name
				origNBT = jf.snbt
				origIsRand = jf.isRandomizableContainer
			}

			// 3. Configured processBlock processors (compiled).
			discarded := false
			var ruleLootTable string
			var ruleLootSeed int64
			var existing uint16
			haveExisting := false
			if hasNonCapped {
				for pIdx := range cList.procs {
					proc := &cList.procs[pIdx]
					switch proc.kind {
					case cProcRule:
						if !proc.inputAnyMatchAll && (proc.inputAnyBits == nil || !proc.inputAnyBits.has(curState)) {
							continue
						}
						ruleRng.SetSeed(worldgen.MthGetSeed(worldPos[0], worldPos[1], worldPos[2]))
						for rIdx := range proc.rules {
							rule := &proc.rules[rIdx]
							if !testCompiledRulePredicate(&rule.input, curState, &ruleRng) {
								continue
							}
							if rule.loc.kind != cPredAlwaysTrue {
								if !haveExisting {
									existing = region.getBlock(worldPos[0], worldPos[1], worldPos[2])
									haveExisting = true
								}
								if !testCompiledRulePredicate(&rule.loc, existing, &ruleRng) {
									continue
								}
							}
							if !testCompiledPosPredicate(rule, origPos, &ruleRng) {
								continue
							}
							if rule.outOK {
								curState = rule.outID
								curName = rule.outName
							}
							switch rule.beModKind {
							case cBEModAppendLoot:
								ruleLootTable = rule.beLootTable
								ruleLootSeed = ruleRng.NextLong()
							case cBEModAppendStatic:
								origNBT = rule.beStaticNBT
								origBlockName = curName
							case cBEModClear:
								origNBT = nil
							}
							break
						}
					case cProcBlockRot:
						if proc.integrity < 1.0 && (proc.rottableAll || (proc.rottableBits != nil && proc.rottableBits.has(curState))) {
							ruleRng.SetSeed(worldgen.MthGetSeed(worldPos[0], worldPos[1], worldPos[2]))
							if proc.integrity <= 0.0 || ruleRng.NextFloat() > proc.integrity {
								discarded = true
							}
						}
					case cProcProtectedBlocks:
						if proc.protectedBits != nil {
							if !haveExisting {
								existing = region.getBlock(worldPos[0], worldPos[1], worldPos[2])
								haveExisting = true
							}
							if proc.protectedBits.has(existing) {
								discarded = true
							}
						}
					case cProcBlackstoneReplace:
						if int(curState) < totalBlockStates && stateByIDTable[curState].Name == curName {
							curState = blackstoneReplStateTable[curState]
							curName = blackstoneReplNameTable[curState]
						} else {
							curState, curName = applyBlackstoneReplacement(curState, curName)
						}
					case cProcBlockIgnore:
						if proc.ignoreBits != nil && proc.ignoreBits.has(curState) {
							discarded = true
						}
					}
					if discarded {
						break
					}
				}
			}
			if discarded {
				continue
			}

			// 4. Projection processors: TERRAIN_MATCHING adds GravityProcessor(WORLD_SURFACE_WG, -1).
			if terrainMatching {
				surfY := region.heightAt("WORLD_SURFACE_WG", worldPos[0], worldPos[2])
				worldPos[1] = (surfY - 1) + oy
				if worldPos[1] < chunkBox.minY || worldPos[1] > chunkBox.maxY {
					continue
				}
			}

			// 5. LegacySinglePoolElement runs BlockIgnoreProcessor.STRUCTURE_AND_AIR last.
			if isLegacy {
				if int(curState) < totalBlockStates {
					if jigsawBlockStateFlags[curState]&(jFlagStructureBlock|jFlagAir) != 0 {
						continue
					}
				} else if curName == "minecraft:structure_block" || curName == "minecraft:air" {
					continue
				}
			}

			if singlePass {
				placeFinalBlock(worldPos, curState, curName, origBlockName, origNBT, origIsRand, ruleLootTable, ruleLootSeed, existing, haveExisting)
			} else {
				survivors = append(survivors, processedJigsawBlock{
					origPos:       origPos,
					worldPos:      worldPos,
					curState:      curState,
					origIsRand:    origIsRand,
					origBlockName: origBlockName,
					curName:       curName,
					origNBT:       origNBT,
					ruleLootTable: ruleLootTable,
					ruleLootSeed:  ruleLootSeed,
				})
			}
		}

		if !singlePass {
			// 6. CappedProcessor.finalizeProcessing runs on the survivor list after processBlock.
			if hasCapped && len(survivors) > 0 {
				var fRng worldgen.Legacy
				var shuffle worldgen.Legacy
				for pIdx := range cList.procs {
					proc := &cList.procs[pIdx]
					if proc.kind != cProcCapped || proc.delegate == nil || proc.limit <= 0 {
						continue
					}
					fRng.SetSeed(region.biomeWorldSeed)
					factorySeed := fRng.NextLong()
					shuffle.SetSeed(worldgen.MthGetSeed(pos[0], pos[1], pos[2]) ^ factorySeed)
					limit := min(proc.limit, len(survivors))
					if limit < 1 {
						continue
					}
					orderPtr := jigsawOrderPool.Get().(*[]int)
					order := *orderPtr
					if cap(order) < len(survivors) {
						order = make([]int, len(survivors))
					} else {
						order = order[:len(survivors)]
					}
					for i := range order {
						order[i] = i
					}
					for i := len(order); i > 1; i-- {
						j := int(shuffle.NextIntN(int32(i)))
						order[i-1], order[j] = order[j], order[i-1]
					}
					converted := 0
					del := proc.delegate
					for _, idx := range order {
						if converted >= limit {
							break
						}
						sb := &survivors[idx]
						if !del.inputAnyMatchAll && (del.inputAnyBits == nil || !del.inputAnyBits.has(sb.curState)) {
							continue
						}
						ruleRng.SetSeed(worldgen.MthGetSeed(sb.worldPos[0], sb.worldPos[1], sb.worldPos[2]))
						var existing uint16
						haveExisting := false
						for rIdx := range del.rules {
							rule := &del.rules[rIdx]
							if !testCompiledRulePredicate(&rule.input, sb.curState, &ruleRng) {
								continue
							}
							if rule.loc.kind != cPredAlwaysTrue {
								if !haveExisting {
									existing = region.getBlock(sb.worldPos[0], sb.worldPos[1], sb.worldPos[2])
									haveExisting = true
								}
								if !testCompiledRulePredicate(&rule.loc, existing, &ruleRng) {
									continue
								}
							}
							if !testCompiledPosPredicate(rule, sb.origPos, &ruleRng) {
								continue
							}
							changed := false
							if rule.outOK {
								if rule.outID != sb.curState {
									changed = true
								}
								sb.curState = rule.outID
								sb.curName = rule.outName
							}
							switch rule.beModKind {
							case cBEModAppendLoot:
								sb.ruleLootTable = rule.beLootTable
								sb.ruleLootSeed = ruleRng.NextLong()
								changed = true
							case cBEModAppendStatic:
								sb.origNBT = rule.beStaticNBT
								sb.origBlockName = sb.curName
								changed = true
							case cBEModClear:
								sb.origNBT = nil
								changed = true
							}
							if changed {
								converted++
							}
							break
						}
					}
					if cap(order) <= 16384 {
						*orderPtr = order[:0]
						jigsawOrderPool.Put(orderPtr)
					}
				}
			}

			for i := range survivors {
				sb := &survivors[i]
				placeFinalBlock(sb.worldPos, sb.curState, sb.curName, sb.origBlockName, sb.origNBT, sb.origIsRand, sb.ruleLootTable, sb.ruleLootSeed, 0, false)
			}
		}

		// Place template entities (e.g. piglin_brute, piglin, hoglin in Bastion; iron_golem, allay in Outpost; villagers/animals in Village).
		for _, ent := range tmpl.entities {
			relPos := worldgen.TransformEntityPos(ent.Pos, "none", rot, [3]int{0, 0, 0})
			relBlock := transformLocalPos(ent.BlockPos, rot)
			wPos := [3]float64{float64(pos[0]) + relPos[0], float64(pos[1]) + relPos[1], float64(pos[2]) + relPos[2]}
			wBlock := [3]int{pos[0] + relBlock[0], pos[1] + relBlock[1], pos[2] + relBlock[2]}
			if terrainMatching {
				surfY := region.heightAt("WORLD_SURFACE_WG", wBlock[0], wBlock[2])
				wBlock[1] = (surfY - 1) + ent.BlockPos[1]
				wPos[1] = float64(surfY-1) + ent.Pos[1]
			}
			if wBlock[0] < chunkBox.minX || wBlock[0] > chunkBox.maxX ||
				wBlock[1] < chunkBox.minY || wBlock[1] > chunkBox.maxY ||
				wBlock[2] < chunkBox.minZ || wBlock[2] > chunkBox.maxZ {
				continue
			}
			region.addStructureEntity(StructureEntity{
				ID:                  ent.ID,
				X:                   wPos[0],
				Y:                   wPos[1],
				Z:                   wPos[2],
				BlockX:              wBlock[0],
				BlockY:              wBlock[1],
				BlockZ:              wBlock[2],
				Rotation:            rotation,
				PersistenceRequired: true,
			})
		}

		// Pillager Outpost watchtower spawns persistent pillagers (spawn_overrides in pillager_outpost.json).
		if strings.TrimPrefix(elem.Location, "minecraft:") == "pillager_outpost/watchtower" {
			for _, localPos := range [2][3]int{{7, 1, 7}, {7, 15, 7}} {
				relBlock := transformLocalPos(localPos, rot)
				wBlock := [3]int{pos[0] + relBlock[0], pos[1] + relBlock[1], pos[2] + relBlock[2]}
				if wBlock[0] < chunkBox.minX || wBlock[0] > chunkBox.maxX ||
					wBlock[1] < chunkBox.minY || wBlock[1] > chunkBox.maxY ||
					wBlock[2] < chunkBox.minZ || wBlock[2] > chunkBox.maxZ {
					continue
				}
				region.addStructureEntity(StructureEntity{
					ID:                  "minecraft:pillager",
					X:                   float64(wBlock[0]) + 0.5,
					Y:                   float64(wBlock[1]),
					Z:                   float64(wBlock[2]) + 0.5,
					BlockX:              wBlock[0],
					BlockY:              wBlock[1],
					BlockZ:              wBlock[2],
					Rotation:            rotation,
					PersistenceRequired: true,
				})
			}
		}
	}
}

func chunkHasStructureStart(ch *Chunk, structureID string, cx, cz int32, pieceCount int) bool {
	ch.mu.RLock()
	for i := range ch.structureStarts {
		s := &ch.structureStarts[i]
		if s.StructureID == structureID && s.ChunkX == cx && s.ChunkZ == cz && len(s.Pieces) == pieceCount {
			ch.mu.RUnlock()
			return true
		}
	}
	ch.mu.RUnlock()
	return false
}

func chunkHasIntersectingStart(ch *Chunk, structureID string, cx, cz int32, pieceCount int) bool {
	ch.mu.RLock()
	for i := range ch.intersectingStarts {
		s := &ch.intersectingStarts[i]
		if s.StructureID == structureID && s.ChunkX == cx && s.ChunkZ == cz && len(s.Pieces) == pieceCount {
			ch.mu.RUnlock()
			return true
		}
	}
	ch.mu.RUnlock()
	return false
}

// recordJigsawStartInRegionIfMissing records st into all intersecting chunks of
// region without cloning piece slices for chunks that already have this start recorded.
func recordJigsawStartInRegionIfMissing(region *decorationRegion, st *JigsawStart, wantName string) {
	if region == nil || st == nil || len(st.Pieces) == 0 {
		return
	}
	fullBox := msBoxToArray(st.Box)
	pieceCount := len(st.Pieces)

	var rec StructureStartRecord
	recBuilt := false
	ensureRec := func() StructureStartRecord {
		if !recBuilt {
			rec = jigsawStartRecord(st)
			normalizeStructureStart(&rec)
			recBuilt = true
		}
		return rec
	}

	if startChunk := region.chunks[[2]int32{st.ChunkX, st.ChunkZ}]; startChunk != nil {
		if !chunkHasStructureStart(startChunk, wantName, st.ChunkX, st.ChunkZ, pieceCount) {
			startChunk.AddStructureStart(ensureRec())
		}
	}
	for key, ch := range region.chunks {
		if ch == nil || !boxIntersectsChunkXZ(fullBox, key[0], key[1]) {
			continue
		}
		if key[0] == st.ChunkX && key[1] == st.ChunkZ {
			if !chunkHasStructureStart(ch, wantName, st.ChunkX, st.ChunkZ, pieceCount) {
				ch.AddStructureStart(ensureRec())
			}
			continue
		}
		if !chunkHasIntersectingStart(ch, wantName, st.ChunkX, st.ChunkZ, pieceCount) {
			ch.AddIntersectingStructureStart(ensureRec())
		}
	}
}

// PlaceJigsawStartsForChunk places all Jigsaw structure starts intersecting
// (chunkX, chunkZ) that belong to the given structureName and generation step.
func PlaceJigsawStartsForChunk(region *decorationRegion, starts []*JigsawStart, structureName string, step int, seed int64, chunkX, chunkZ int32) {
	if len(starts) == 0 {
		return
	}
	region.bindSeed(seed)
	jigsawStateTablesOnce.Do(buildJigsawStateTables)
	reg, err := worldgen.LoadJigsawDataRegistry()
	if err != nil {
		return
	}
	fs, _ := worldgen.LoadFeatureSet()
	chunkBox := msChunkBox(chunkX, chunkZ)

	type startCandidate struct {
		start *JigsawStart
		key   int64
	}
	var candidatesBuf [4]startCandidate
	candidates := candidatesBuf[:0]
	var set fastutilLongSet
	wantName := normalizeResourceID(structureName)
	for _, st := range starts {
		if normalizeResourceID(st.StructureName) != wantName {
			continue
		}
		if !msBoxesIntersect(st.Box, chunkBox) {
			continue
		}
		recordJigsawStartInRegionIfMissing(region, st, wantName)
		hasIntersecting := false
		for _, p := range st.Pieces {
			if msBoxesIntersect(p.Box, chunkBox) {
				hasIntersecting = true
				break
			}
		}
		if !hasIntersecting {
			continue
		}
		key := packChunkPos(st.ChunkX, st.ChunkZ)
		set.add(key)
		candidates = append(candidates, startCandidate{start: st, key: key})
	}
	if len(candidates) == 0 {
		return
	}

	random, decorationSeed := worldgen.DecorationRandom(seed, int(chunkX), int(chunkZ))
	random.SetFeatureSeed(decorationSeed, worldgen.StructureIndexInStep(wantName), step)

	if region != nil {
		prevSX, prevSZ := region.sourceX, region.sourceZ
		region.sourceX, region.sourceZ = chunkX, chunkZ
		defer func() {
			region.sourceX, region.sourceZ = prevSX, prevSZ
		}()
	}

	for _, key := range set.elements() {
		for _, cand := range candidates {
			if cand.key == key {
				for _, piece := range cand.start.Pieces {
					if !msBoxesIntersect(piece.Box, chunkBox) {
						continue
					}
					placeJigsawElementInChunk(region, reg, fs, piece.Element, piece.Pos, piece.Rotation, chunkBox, random, piece.LiquidSettings)
				}
				break
			}
		}
	}
}

// BeardifierForJigsawStarts computes the Beardifier density contribution at
// (x, y, z) from all provided JigsawStarts overlapping chunk (chunkX, chunkZ),
// matching net.minecraft.world.level.levelgen.Beardifier.compute.
func BeardifierForJigsawStarts(starts []*JigsawStart, chunkX, chunkZ int32, x, y, z int) float64 {
	if len(starts) == 0 {
		return 0.0
	}
	chunkMinX := int(chunkX) * 16
	chunkMinZ := int(chunkZ) * 16
	closeBox := msBox{
		minX: chunkMinX - 12,
		minY: -1 << 20,
		minZ: chunkMinZ - 12,
		maxX: chunkMinX + 15 + 12,
		maxY: 1 << 20,
		maxZ: chunkMinZ + 15 + 12,
	}

	total := 0.0
	for _, st := range starts {
		adapt := st.TerrainAdaptation
		if adapt == "" || adapt == "none" {
			continue
		}
		for _, p := range st.Pieces {
			if !msBoxesIntersect(p.Box, closeBox) {
				continue
			}
			if p.Element.Projection == "rigid" {
				box := p.Box
				dx := max(0, max(box.minX-x, x-box.maxX))
				dz := max(0, max(box.minZ-z, z-box.maxZ))
				if dx < 12 && dz < 12 {
					groundY := box.minY + p.GroundLevelDelta
					dyFromGround := y - groundY
					switch adapt {
					case "bury":
						if dx < 6 && dz < 6 && dyFromGround > -12 && dyFromGround < 12 {
							total += worldgen.BuryContribution(float64(dx), float64(dyFromGround)/2.0, float64(dz))
						}
					case "beard_thin":
						if uint(dyFromGround+12) < 24 {
							total += worldgen.BeardContribution(dx, dyFromGround, dz, dyFromGround) * 0.8
						}
					case "beard_box":
						dy := max(0, max(groundY-y, y-box.maxY))
						if dy < 12 {
							total += worldgen.BeardContribution(dx, dy, dz, dyFromGround) * 0.8
						}
					case "encapsulate":
						dy := max(0, max(box.minY-y, y-box.maxY))
						if dy < 12 {
							total += worldgen.BuryContribution(float64(dx)/2.0, float64(dy)/2.0, float64(dz)/2.0) * 0.8
						}
					}
				}
			}
			for _, j := range p.Junctions {
				if j.SourceX > chunkMinX-12 && j.SourceZ > chunkMinZ-12 &&
					j.SourceX < chunkMinX+15+12 && j.SourceZ < chunkMinZ+15+12 {
					jdx := x - j.SourceX
					jdy := y - j.SourceGroundY
					jdz := z - j.SourceZ
					if uint(jdx+12) < 24 && uint(jdy+12) < 24 && uint(jdz+12) < 24 {
						total += worldgen.BeardContribution(jdx, jdy, jdz, jdy) * 0.4
					}
				}
			}
		}
	}
	return total
}

type beardifierRigid struct {
	box              msBox
	groundLevelDelta int
	adaptation       string
}

type chunkBeardifier struct {
	affectedBox msBox
	rigids      []beardifierRigid
	junctions   []JigsawJunction
}

func buildChunkBeardifier(od *worldgen.OverworldDensity, seed int64, cx, cz int32) *chunkBeardifier {
	if od == nil {
		return nil
	}
	sets, err := worldgen.LoadStructureSets()
	if err != nil || sets == nil {
		return nil
	}
	chunkMinX := int(cx) * 16
	chunkMinZ := int(cz) * 16
	closeBox := msBox{
		minX: chunkMinX - 12,
		minY: -1 << 20,
		minZ: chunkMinZ - 12,
		maxX: chunkMinX + 15 + 12,
		maxY: 1 << 20,
		maxZ: chunkMinZ + 15 + 12,
	}

	var rigids []beardifierRigid
	var junctions []JigsawJunction
	var affected msBox
	hasAffected := false
	includeBox := func(b msBox) {
		if !hasAffected {
			affected = b
			hasAffected = true
		} else {
			affected = msEncapsulate(affected, b)
		}
	}

	addJigsawChunk := func(setID string, sx, sz int32) {
		st, err := JigsawSetGenerationPoint(od, sets, setID, seed, sx, sz)
		if err != nil || st == nil {
			return
		}
		adapt := st.TerrainAdaptation
		if adapt == "" || adapt == "none" {
			return
		}
		if !msBoxesIntersect(st.Box, closeBox) {
			return
		}
		for _, p := range st.Pieces {
			if !msBoxesIntersect(p.Box, closeBox) {
				continue
			}
			if p.Element.Projection == "rigid" {
				rigids = append(rigids, beardifierRigid{
					box:              p.Box,
					groundLevelDelta: p.GroundLevelDelta,
					adaptation:       adapt,
				})
				includeBox(p.Box)
			}
			for _, j := range p.Junctions {
				if j.SourceX > chunkMinX-12 && j.SourceZ > chunkMinZ-12 &&
					j.SourceX < chunkMinX+15+12 && j.SourceZ < chunkMinZ+15+12 {
					junctions = append(junctions, j)
					includeBox(msBox{
						minX: j.SourceX, minY: j.SourceGroundY, minZ: j.SourceZ,
						maxX: j.SourceX, maxY: j.SourceGroundY, maxZ: j.SourceZ,
					})
				}
			}
		}
	}

	for _, jSet := range []struct {
		setID  string
		radius int32
	}{
		{"minecraft:ancient_cities", 8},
		{"minecraft:trail_ruins", 6},
		{"minecraft:trial_chambers", 8},
		{"minecraft:pillager_outposts", 6},
		{"minecraft:villages", 6},
	} {
		set := sets.Sets[jSet.setID]
		if set == nil {
			continue
		}
		if set.Placement != nil && set.Placement.RandomSpread != nil && set.Placement.RandomSpread.Spacing > 0 && set.Placement.ExclusionZone == nil {
			rs := set.Placement.RandomSpread
			spacing := int32(rs.Spacing)
			minGX := floorDiv32(cx-jSet.radius, spacing)
			maxGX := floorDiv32(cx+jSet.radius, spacing)
			minGZ := floorDiv32(cz-jSet.radius, spacing)
			maxGZ := floorDiv32(cz+jSet.radius, spacing)
			for gx := minGX; gx <= maxGX; gx++ {
				for gz := minGZ; gz <= maxGZ; gz++ {
					cand := rs.PotentialChunk(seed, gx*spacing, gz*spacing)
					sx, sz := cand[0], cand[1]
					if sx < cx-jSet.radius || sx > cx+jSet.radius || sz < cz-jSet.radius || sz > cz+jSet.radius {
						continue
					}
					if !set.IsStartChunk(seed, sx, sz) {
						continue
					}
					addJigsawChunk(jSet.setID, sx, sz)
				}
			}
		} else {
			for sx := cx - jSet.radius; sx <= cx+jSet.radius; sx++ {
				for sz := cz - jSet.radius; sz <= cz+jSet.radius; sz++ {
					if !set.IsStartChunk(seed, sx, sz) {
						continue
					}
					addJigsawChunk(jSet.setID, sx, sz)
				}
			}
		}
	}

	if int64(cx)*int64(cx)+int64(cz)*int64(cz) >= 60*60 {
		for sx := cx - 8; sx <= cx+8; sx++ {
			for sz := cz - 8; sz <= cz+8; sz++ {
				st, err := StrongholdGenerationPoint(od, sets, seed, sx, sz)
				if err != nil || st == nil {
					continue
				}
				if st.Box != (msBox{}) && !msBoxesIntersect(st.Box, closeBox) {
					continue
				}
				for _, p := range st.Pieces {
					if !msBoxesIntersect(p.box, closeBox) {
						continue
					}
					rigids = append(rigids, beardifierRigid{
						box:              p.box,
						groundLevelDelta: 0,
						adaptation:       "bury",
					})
					includeBox(p.box)
				}
			}
		}
	}

	if !hasAffected {
		return nil
	}
	affected.minX -= 24
	affected.minY -= 24
	affected.minZ -= 24
	affected.maxX += 24
	affected.maxY += 24
	affected.maxZ += 24
	return &chunkBeardifier{
		affectedBox: affected,
		rigids:      rigids,
		junctions:   junctions,
	}
}

func (b *chunkBeardifier) compute(x, y, z int) float64 {
	if b == nil {
		return 0.0
	}
	if x < b.affectedBox.minX || x > b.affectedBox.maxX ||
		y < b.affectedBox.minY || y > b.affectedBox.maxY ||
		z < b.affectedBox.minZ || z > b.affectedBox.maxZ {
		return 0.0
	}
	total := 0.0
	rigids := b.rigids
	for i := range rigids {
		r := &rigids[i]
		box := r.box
		dx := 0
		if x < box.minX {
			dx = box.minX - x
		} else if x > box.maxX {
			dx = x - box.maxX
		}
		if dx >= 12 {
			continue
		}
		dz := 0
		if z < box.minZ {
			dz = box.minZ - z
		} else if z > box.maxZ {
			dz = z - box.maxZ
		}
		if dz >= 12 {
			continue
		}
		groundY := box.minY + r.groundLevelDelta
		dyFromGround := y - groundY
		switch r.adaptation {
		case "bury":
			if dx < 6 && dz < 6 && dyFromGround > -12 && dyFromGround < 12 {
				total += worldgen.BuryContribution(float64(dx), float64(dyFromGround)/2.0, float64(dz))
			}
		case "beard_thin":
			if uint(dyFromGround+12) < 24 {
				total += worldgen.BeardContribution(dx, dyFromGround, dz, dyFromGround) * 0.8
			}
		case "beard_box":
			dy := 0
			if y < groundY {
				dy = groundY - y
			} else if y > box.maxY {
				dy = y - box.maxY
			}
			if dy < 12 {
				total += worldgen.BeardContribution(dx, dy, dz, dyFromGround) * 0.8
			}
		case "encapsulate":
			dy := 0
			if y < box.minY {
				dy = box.minY - y
			} else if y > box.maxY {
				dy = y - box.maxY
			}
			if dy < 12 {
				total += worldgen.BuryContribution(float64(dx)/2.0, float64(dy)/2.0, float64(dz)/2.0) * 0.8
			}
		}
	}
	junctions := b.junctions
	for i := range junctions {
		j := &junctions[i]
		jdx := x - j.SourceX
		if uint(jdx+12) >= 24 {
			continue
		}
		jdz := z - j.SourceZ
		if uint(jdz+12) >= 24 {
			continue
		}
		jdy := y - j.SourceGroundY
		if uint(jdy+12) >= 24 {
			continue
		}
		total += worldgen.BeardContribution(jdx, jdy, jdz, jdy) * 0.4
	}
	return total
}
