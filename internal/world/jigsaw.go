package world

import (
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
