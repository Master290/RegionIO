package blockstate

import (
	_ "embed"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"regionio/internal/nbt"
)

// state_names.go bridges in-memory uint16 block-state IDs and the named palette
// form used by on-disk chunk NBT ({Name, Properties}). The wire/network format
// uses integer IDs; the disk format uses names, so serialization needs both
// directions. The table is built once from the embedded blocks.json report.

//go:embed blocks.json
var blocksReportJSON []byte

// StateName describes one block state for the on-disk palette.
type StateName struct {
	Name       string
	Properties map[string]string // nil when the block has no state properties
}

const (
	specialAir uint8 = 1 << iota
	specialLava
	specialNonSpawnFloor
)

type PropAxis struct {
	Key        string
	DefaultIdx int
	Stride     int
	Values     []string
	ValueMap   map[string]int // populated when len(values) > 8
}

type BlockStateLookup struct {
	DefaultID  uint16
	SortedKeys []string
	Axes       []PropAxis
	Table      []uint16 // stores stateID + 1; 0 means absent
}

var (
	stateByIDOnce     sync.Once
	stateByIDTable    [totalBlockStates]StateName
	stateSpecialTable [totalBlockStates]uint8
	idsByName         map[string][]uint16
	defaultByName     map[string]uint16
	blockLookupByName map[string]*BlockStateLookup
)

// stateLabel returns the block name of a state ID for diagnostics, or
// "unknown" for IDs outside the table.
func stateLabel(id uint16) string {
	if state, ok := stateByID(id); ok {
		return state.Name
	}
	return "unknown"
}

// stateByID returns the named form of a block-state ID, building the lookup
// table on first use. The default state of each block (or its lowest-id state)
// is recorded; this matches what our generator emits, where each StateXxx
// constant is the default-state ID. For multi-state blocks the full ID→state
// map is loaded so every state round-trips.
func stateByID(id uint16) (StateName, bool) {
	stateByIDOnce.Do(buildStateTable)
	if int(id) >= totalBlockStates {
		return StateName{}, false
	}
	s := stateByIDTable[id]
	return s, s.Name != ""
}

// isNonSpawnFloorName reports whether a zero-opacity block name is decorative
// and cannot support an entity spawn. Computed once per block in buildStateTable.
func isNonSpawnFloorName(name string) bool {
	for _, suffix := range [...]string{
		"_sapling", "_flower", "_tulip", "_mushroom", "_torch",
		"_rail", "_button", "_pressure_plate", "_carpet", "_banner",
		"_sign", "_hanging_sign", "_roots", "_fungus", "_vines", "_vines_plant",
	} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	switch name {
	case "minecraft:short_grass", "minecraft:tall_grass", "minecraft:fern",
		"minecraft:large_fern", "minecraft:dead_bush", "minecraft:dandelion",
		"minecraft:poppy", "minecraft:allium", "minecraft:azure_bluet",
		"minecraft:oxeye_daisy", "minecraft:cornflower",
		"minecraft:lily_of_the_valley", "minecraft:sunflower",
		"minecraft:fire", "minecraft:soul_fire", "minecraft:nether_sprouts", "minecraft:lava":
		return true
	}
	return false
}

// supportsEntitySpawn distinguishes collision floors from decorative blocks.
// Light opacity is not sufficient here: stairs and slabs can have opacity zero
// while still supporting an entity.
func supportsEntitySpawn(id uint16) bool {
	if id == StateAir || id == StateWater || id == StateLava {
		return false
	}
	if lightOpacity(id) > 0 {
		return true
	}
	stateByIDOnce.Do(buildStateTable)
	if int(id) >= totalBlockStates || stateByIDTable[id].Name == "" {
		return false
	}
	return stateSpecialTable[id]&specialNonSpawnFloor == 0
}

func buildStateTable() {
	var err error
	idsByName, defaultByName, blockLookupByName, err = parseBlocksJSONInto(
		blocksReportJSON,
		&stateByIDTable,
		&stateSpecialTable,
	)
	if err != nil {
		panic("world: parsing embedded blocks.json: " + err.Error())
	}
}

type propInternEntry struct {
	str string
	id  uint16
}

type propKV struct {
	key   string
	val   string
	keyID uint16
	valID uint16
}

var emptyPropMap = map[string]string{}

func parseBlocksJSONInto(
	data []byte,
	byID *[totalBlockStates]StateName,
	special *[totalBlockStates]uint8,
) (map[string][]uint16, map[string]uint16, map[string]*BlockStateLookup, error) {
	sc := jsonScanner{data: data}
	sc.skipWS()
	if sc.readNull() {
		if err := sc.expectEOF(); err != nil {
			return nil, nil, nil, err
		}
		return make(map[string][]uint16), make(map[string]uint16), make(map[string]*BlockStateLookup), nil
	}
	if err := sc.expect('{'); err != nil {
		return nil, nil, nil, err
	}

	blockCap, lookupCap, idSlabCap, propMapCap, strCap := 16, 16, 64, 32, 32
	if len(data) >= 1<<20 {
		blockCap, lookupCap, idSlabCap, propMapCap, strCap = 1200, 800, totalBlockStates, 7000, 256
	}

	idsMap := make(map[string][]uint16, blockCap)
	defMap := make(map[string]uint16, blockCap)
	lookupMap := make(map[string]*BlockStateLookup, lookupCap)
	allIDs := make([]uint16, 0, idSlabCap)

	strIntern := make(map[string]propInternEntry, strCap)
	var nextInternID uint32 = 1
	internPropStr := func(raw []byte) propInternEntry {
		if e, ok := strIntern[string(raw)]; ok {
			return e
		}
		s := string(raw)
		var id uint16
		if nextInternID <= math.MaxUint16 {
			id = uint16(nextInternID)
			nextInternID++
		}
		e := propInternEntry{str: s, id: id}
		strIntern[s] = e
		return e
	}

	propMapIntern := make(map[[8]uint32]map[string]string, propMapCap)
	var kvArr [16]propKV
	var prevKVArr [16]propKV
	var prevKVs []propKV
	kvFlatCap, stateCap := 64, 16
	var lookupSlab []BlockStateLookup
	var keysSlab []string
	var axesSlab []PropAxis
	var valsSlab []string
	var tableSlab []uint16
	if len(data) >= 1<<20 {
		kvFlatCap, stateCap = 6500, 1300
		lookupSlab = make([]BlockStateLookup, 0, 784)
		keysSlab = make([]string, 0, 2000)
		axesSlab = make([]PropAxis, 0, 2000)
		valsSlab = make([]string, 0, 5400)
		tableSlab = make([]uint16, 0, totalBlockStates)
	}
	blockKVFlat := make([]propKV, 0, kvFlatCap)
	blockStateOffs := make([]int, 0, stateCap)
	blockStateLens := make([]int, 0, stateCap)

	sc.skipWS()
	if b, ok := sc.peek(); ok && b == '}' {
		sc.pos++
		if err := sc.expectEOF(); err != nil {
			return nil, nil, nil, err
		}
		return idsMap, defMap, lookupMap, nil
	}

	for {
		nameRaw, _, err := sc.readStringRaw()
		if err != nil {
			return nil, nil, nil, fmt.Errorf("reading block name: %w", err)
		}
		name := string(nameRaw)

		sc.skipWS()
		if err := sc.expect(':'); err != nil {
			return nil, nil, nil, err
		}

		var sp uint8
		switch name {
		case "minecraft:air", "minecraft:cave_air", "minecraft:void_air":
			sp = specialAir
		case "minecraft:lava":
			sp = specialLava
		}
		if isNonSpawnFloorName(name) {
			sp |= specialNonSpawnFloor
		}

		idStart := len(allIDs)
		var defaultID uint16
		hasDefault := false
		defaultStateIdx := -1
		prevKVs = prevKVArr[:0]
		blockKVFlat = blockKVFlat[:0]
		blockStateOffs = blockStateOffs[:0]
		blockStateLens = blockStateLens[:0]

		sc.skipWS()
		if sc.readNull() {
			// Null block object leaves zero states, matching encoding/json.
		} else {
			if err := sc.expect('{'); err != nil {
				return nil, nil, nil, fmt.Errorf("block %q: %w", name, err)
			}
			sc.skipWS()
			if b, ok := sc.peek(); ok && b == '}' {
				sc.pos++
			} else {
				for {
					fieldRaw, _, err := sc.readStringRaw()
					if err != nil {
						return nil, nil, nil, fmt.Errorf("block %q field: %w", name, err)
					}
					sc.skipWS()
					if err := sc.expect(':'); err != nil {
						return nil, nil, nil, err
					}
					if string(fieldRaw) == "states" {
						sc.skipWS()
						if sc.readNull() {
							// Null states array: no states.
						} else {
							if err := sc.expect('['); err != nil {
								return nil, nil, nil, fmt.Errorf("block %q states: %w", name, err)
							}
							sc.skipWS()
							if b, ok := sc.peek(); ok && b == ']' {
								sc.pos++
							} else {
								for {
									sc.skipWS()
									if sc.readNull() {
										// Null state entry -> zero value {ID: 0}
										const id = uint16(0)
										byID[id] = StateName{Name: name}
										special[id] = sp
										allIDs = append(allIDs, id)
										blockStateOffs = append(blockStateOffs, len(blockKVFlat))
										blockStateLens = append(blockStateLens, 0)
									} else {
										if err := sc.expect('{'); err != nil {
											return nil, nil, nil, fmt.Errorf("block %q state: %w", name, err)
										}
										stateID := 0
										isDefault := false
										var props map[string]string
										curKVs := kvArr[:0]
										sc.skipWS()
										if b, ok := sc.peek(); ok && b == '}' {
											sc.pos++
										} else {
											for {
												sFieldRaw, _, err := sc.readStringRaw()
												if err != nil {
													return nil, nil, nil, fmt.Errorf("block %q state field: %w", name, err)
												}
												sc.skipWS()
												if err := sc.expect(':'); err != nil {
													return nil, nil, nil, err
												}
												switch string(sFieldRaw) {
												case "id":
													sc.skipWS()
													if !sc.readNull() {
														v, err := sc.readInt()
														if err != nil {
															return nil, nil, nil, fmt.Errorf("block %q state id: %w", name, err)
														}
														stateID = v
													}
												case "default":
													sc.skipWS()
													if !sc.readNull() {
														v, err := sc.readBool()
														if err != nil {
															return nil, nil, nil, fmt.Errorf("block %q state default: %w", name, err)
														}
														isDefault = v
													}
												case "properties":
													var p map[string]string
													p, curKVs, err = sc.readStateProperties(kvArr[:0], prevKVs, internPropStr, propMapIntern)
													if err != nil {
														return nil, nil, nil, fmt.Errorf("block %q state properties: %w", name, err)
													}
													props = p
													if len(curKVs) <= len(prevKVArr) {
														prevKVs = append(prevKVArr[:0], curKVs...)
													} else {
														prevKVs = nil
													}
												default:
													if err := sc.skipValue(); err != nil {
														return nil, nil, nil, fmt.Errorf("block %q state skip: %w", name, err)
													}
												}
												sc.skipWS()
												b, ok := sc.peek()
												if !ok {
													return nil, nil, nil, fmt.Errorf("block %q: unexpected EOF in state object", name)
												}
												if b == ',' {
													sc.pos++
													continue
												}
												if b == '}' {
													sc.pos++
													break
												}
												return nil, nil, nil, fmt.Errorf("block %q: expected ',' or '}' in state object at offset %d", name, sc.pos)
											}
										}
										if stateID >= 0 && stateID < totalBlockStates {
											id := uint16(stateID)
											byID[id] = StateName{Name: name, Properties: props}
											special[id] = sp
											allIDs = append(allIDs, id)
											blockStateOffs = append(blockStateOffs, len(blockKVFlat))
											blockStateLens = append(blockStateLens, len(curKVs))
											blockKVFlat = append(blockKVFlat, curKVs...)
											if isDefault {
												defaultID = id
												hasDefault = true
												defaultStateIdx = len(blockStateLens) - 1
												defMap[name] = id
											}
										}
									}
									sc.skipWS()
									b, ok := sc.peek()
									if !ok {
										return nil, nil, nil, fmt.Errorf("block %q: unexpected EOF in states array", name)
									}
									if b == ',' {
										sc.pos++
										continue
									}
									if b == ']' {
										sc.pos++
										break
									}
									return nil, nil, nil, fmt.Errorf("block %q: expected ',' or ']' in states array at offset %d", name, sc.pos)
								}
							}
						}
					} else {
						if err := sc.skipValue(); err != nil {
							return nil, nil, nil, fmt.Errorf("block %q skip %q: %w", name, string(fieldRaw), err)
						}
					}
					sc.skipWS()
					b, ok := sc.peek()
					if !ok {
						return nil, nil, nil, fmt.Errorf("block %q: unexpected EOF in block object", name)
					}
					if b == ',' {
						sc.pos++
						continue
					}
					if b == '}' {
						sc.pos++
						break
					}
					return nil, nil, nil, fmt.Errorf("block %q: expected ',' or '}' in block object at offset %d", name, sc.pos)
				}
			}
		}

		idEnd := len(allIDs)
		ids := allIDs[idStart:idEnd:idEnd]
		idsMap[name] = ids
		if hasDefault && len(byID[defaultID].Properties) > 0 {
			lookupMap[name] = buildBlockStateLookupFast(
				byID,
				defaultID,
				ids,
				defaultStateIdx,
				blockKVFlat,
				blockStateOffs,
				blockStateLens,
				&lookupSlab,
				&keysSlab,
				&axesSlab,
				&valsSlab,
				&tableSlab,
			)
		}

		sc.skipWS()
		b, ok := sc.peek()
		if !ok {
			return nil, nil, nil, fmt.Errorf("unexpected EOF in root object")
		}
		if b == ',' {
			sc.pos++
			continue
		}
		if b == '}' {
			sc.pos++
			break
		}
		return nil, nil, nil, fmt.Errorf("expected ',' or '}' in root object at offset %d", sc.pos)
	}

	if err := sc.expectEOF(); err != nil {
		return nil, nil, nil, err
	}
	return idsMap, defMap, lookupMap, nil
}

func (s *jsonScanner) readStateProperties(
	kvs []propKV,
	prevKVs []propKV,
	intern func([]byte) propInternEntry,
	propMapIntern map[[8]uint32]map[string]string,
) (map[string]string, []propKV, error) {
	s.skipWS()
	if s.readNull() {
		return nil, kvs[:0], nil
	}
	if err := s.expect('{'); err != nil {
		return nil, nil, err
	}
	s.skipWS()
	if b, ok := s.peek(); ok && b == '}' {
		s.pos++
		return emptyPropMap, kvs[:0], nil
	}

	canIntern := true
	idx := 0
	for {
		kRaw, _, err := s.readStringRaw()
		if err != nil {
			return nil, nil, err
		}
		var ke propInternEntry
		if idx < len(prevKVs) && string(kRaw) == prevKVs[idx].key {
			ke = propInternEntry{str: prevKVs[idx].key, id: prevKVs[idx].keyID}
		} else {
			ke = intern(kRaw)
		}
		s.skipWS()
		if err := s.expect(':'); err != nil {
			return nil, nil, err
		}
		vRaw, _, err := s.readStringRaw()
		if err != nil {
			return nil, nil, err
		}
		var ve propInternEntry
		if idx < len(prevKVs) && string(vRaw) == prevKVs[idx].val {
			ve = propInternEntry{str: prevKVs[idx].val, id: prevKVs[idx].valID}
		} else {
			ve = intern(vRaw)
		}
		if ke.id == 0 || ve.id == 0 {
			canIntern = false
		}

		replaced := false
		for i := range kvs {
			if kvs[i].key == ke.str {
				kvs[i].val = ve.str
				kvs[i].valID = ve.id
				replaced = true
				break
			}
		}
		if !replaced {
			kvs = append(kvs, propKV{key: ke.str, val: ve.str, keyID: ke.id, valID: ve.id})
		}
		idx++

		s.skipWS()
		b, ok := s.peek()
		if !ok {
			return nil, nil, fmt.Errorf("unexpected EOF in properties object")
		}
		if b == ',' {
			s.pos++
			continue
		}
		if b == '}' {
			s.pos++
			break
		}
		return nil, nil, fmt.Errorf("expected ',' or '}' in properties object at offset %d", s.pos)
	}

	// Insertion-sort by key string so keys are in canonical sortedKeys order
	// (blocks.json keys are already sorted, so this is O(n) with zero swaps).
	for i := 1; i < len(kvs); i++ {
		cur := kvs[i]
		j := i - 1
		for j >= 0 && kvs[j].key > cur.key {
			kvs[j+1] = kvs[j]
			j--
		}
		kvs[j+1] = cur
	}

	if canIntern && len(kvs) <= 8 {
		var setKey [8]uint32
		for i, kv := range kvs {
			setKey[i] = (uint32(kv.keyID) << 16) | uint32(kv.valID)
		}
		if m, ok := propMapIntern[setKey]; ok {
			return m, kvs, nil
		}
		m := make(map[string]string, len(kvs))
		for _, kv := range kvs {
			m[kv.key] = kv.val
		}
		propMapIntern[setKey] = m
		return m, kvs, nil
	}

	m := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		m[kv.key] = kv.val
	}
	return m, kvs, nil
}

func buildBlockStateLookupFast(
	byID *[totalBlockStates]StateName,
	defaultID uint16,
	ids []uint16,
	defaultStateIdx int,
	kvFlat []propKV,
	stateOffs []int,
	stateLens []int,
	lookupSlab *[]BlockStateLookup,
	keysSlab *[]string,
	axesSlab *[]PropAxis,
	valsSlab *[]string,
	tableSlab *[]uint16,
) *BlockStateLookup {
	if defaultStateIdx < 0 || defaultStateIdx >= len(stateLens) {
		return buildBlockStateLookupFrom(byID, defaultID, ids)
	}
	numKeys := stateLens[defaultStateIdx]
	if numKeys == 0 || numKeys > 16 {
		return buildBlockStateLookupFrom(byID, defaultID, ids)
	}
	defOff := stateOffs[defaultStateIdx]
	defKVs := kvFlat[defOff : defOff+numKeys]
	for i := 0; i < numKeys; i++ {
		if defKVs[i].keyID == 0 || defKVs[i].valID == 0 {
			return buildBlockStateLookupFrom(byID, defaultID, ids)
		}
	}

	// Verify all states share the exact same sorted key schema (100% of blocks.json).
	for si := range ids {
		if stateLens[si] != numKeys {
			return buildBlockStateLookupFrom(byID, defaultID, ids)
		}
		off := stateOffs[si]
		stKVs := kvFlat[off : off+numKeys]
		for i := 0; i < numKeys; i++ {
			if stKVs[i].keyID != defKVs[i].keyID || stKVs[i].valID == 0 {
				return buildBlockStateLookupFrom(byID, defaultID, ids)
			}
		}
	}

	var keys []string
	if len(*keysSlab)+numKeys <= cap(*keysSlab) {
		kStart := len(*keysSlab)
		*keysSlab = (*keysSlab)[:kStart+numKeys]
		keys = (*keysSlab)[kStart : kStart+numKeys : kStart+numKeys]
	} else {
		keys = make([]string, numKeys)
	}
	var axes []PropAxis
	if len(*axesSlab)+numKeys <= cap(*axesSlab) {
		aStart := len(*axesSlab)
		*axesSlab = (*axesSlab)[:aStart+numKeys]
		axes = (*axesSlab)[aStart : aStart+numKeys : aStart+numKeys]
	} else {
		axes = make([]PropAxis, numKeys)
	}

	var smallValIDs [16][8]uint16
	var smallValStrs [16][8]string
	var smallCounts [16]int
	var valIDMaps [16]map[uint16]int

	for i := 0; i < numKeys; i++ {
		keys[i] = defKVs[i].key
		axes[i].Key = defKVs[i].key
	}

	for si := range ids {
		off := stateOffs[si]
		stKVs := kvFlat[off : off+numKeys]
		for i := 0; i < numKeys; i++ {
			vid := stKVs[i].valID
			if valIDMaps[i] != nil {
				if _, seen := valIDMaps[i][vid]; !seen {
					idx := len(axes[i].Values)
					valIDMaps[i][vid] = idx
					axes[i].ValueMap[stKVs[i].val] = idx
					axes[i].Values = append(axes[i].Values, stKVs[i].val)
				}
				continue
			}
			n := smallCounts[i]
			found := false
			for j := 0; j < n; j++ {
				if smallValIDs[i][j] == vid {
					found = true
					break
				}
			}
			if !found {
				if n < 8 {
					smallValIDs[i][n] = vid
					smallValStrs[i][n] = stKVs[i].val
					smallCounts[i] = n + 1
				} else {
					vmID := make(map[uint16]int, 16)
					vmStr := make(map[string]int, 16)
					vals := make([]string, 9, 16)
					for j := 0; j < 8; j++ {
						s := smallValStrs[i][j]
						vmID[smallValIDs[i][j]] = j
						vmStr[s] = j
						vals[j] = s
					}
					vmID[vid] = 8
					vmStr[stKVs[i].val] = 8
					vals[8] = stKVs[i].val
					valIDMaps[i] = vmID
					axes[i].ValueMap = vmStr
					axes[i].Values = vals
				}
			}
		}
	}

	// Materialize small axes' value slices from valsSlab in one pass.
	for i := 0; i < numKeys; i++ {
		if valIDMaps[i] == nil {
			n := smallCounts[i]
			var vals []string
			if len(*valsSlab)+n <= cap(*valsSlab) {
				vStart := len(*valsSlab)
				*valsSlab = (*valsSlab)[:vStart+n]
				vals = (*valsSlab)[vStart : vStart+n : vStart+n]
			} else {
				vals = make([]string, n)
			}
			copy(vals, smallValStrs[i][:n])
			axes[i].Values = vals
		}
	}

	totalSize := 1
	for i := numKeys - 1; i >= 0; i-- {
		ax := &axes[i]
		ax.Stride = totalSize
		defVID := defKVs[i].valID
		if valIDMaps[i] != nil {
			ax.DefaultIdx = valIDMaps[i][defVID]
		} else {
			n := smallCounts[i]
			for j := 0; j < n; j++ {
				if smallValIDs[i][j] == defVID {
					ax.DefaultIdx = j
					break
				}
			}
		}
		totalSize *= len(ax.Values)
	}

	var table []uint16
	if len(*tableSlab)+totalSize <= cap(*tableSlab) {
		tStart := len(*tableSlab)
		*tableSlab = (*tableSlab)[:tStart+totalSize]
		table = (*tableSlab)[tStart : tStart+totalSize : tStart+totalSize]
	} else {
		table = make([]uint16, totalSize)
	}

	for si, id := range ids {
		off := stateOffs[si]
		stKVs := kvFlat[off : off+numKeys]
		flat := 0
		for i := 0; i < numKeys; i++ {
			vid := stKVs[i].valID
			var vi int
			if valIDMaps[i] != nil {
				vi = valIDMaps[i][vid]
			} else {
				n := smallCounts[i]
				for j := 0; j < n; j++ {
					if smallValIDs[i][j] == vid {
						vi = j
						break
					}
				}
			}
			flat += vi * axes[i].Stride
		}
		if flat < len(table) && table[flat] == 0 {
			table[flat] = id + 1
		}
	}

	var out *BlockStateLookup
	if len(*lookupSlab) < cap(*lookupSlab) {
		lIdx := len(*lookupSlab)
		*lookupSlab = (*lookupSlab)[:lIdx+1]
		out = &(*lookupSlab)[lIdx]
	} else {
		out = &BlockStateLookup{}
	}
	*out = BlockStateLookup{
		DefaultID:  defaultID,
		SortedKeys: keys,
		Axes:       axes,
		Table:      table,
	}
	return out
}

func buildBlockStateLookup(defaultID uint16, ids []uint16) *BlockStateLookup {
	return buildBlockStateLookupFrom(&stateByIDTable, defaultID, ids)
}

func buildBlockStateLookupFrom(byID *[totalBlockStates]StateName, defaultID uint16, ids []uint16) *BlockStateLookup {
	base := byID[defaultID].Properties
	keys := make([]string, 0, len(base))
	for k := range base {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	axes := make([]PropAxis, len(keys))
	for i, k := range keys {
		axes[i].Key = k
	}
	for _, id := range ids {
		p := byID[id].Properties
		if len(p) != len(base) {
			continue
		}
		for i, k := range keys {
			v, ok := p[k]
			if !ok {
				continue
			}
			ax := &axes[i]
			if ax.ValueMap != nil {
				if _, seen := ax.ValueMap[v]; !seen {
					ax.ValueMap[v] = len(ax.Values)
					ax.Values = append(ax.Values, v)
				}
				continue
			}
			found := false
			for _, existing := range ax.Values {
				if existing == v {
					found = true
					break
				}
			}
			if !found {
				if len(ax.Values) == 8 {
					vm := make(map[string]int, 16)
					for j, existing := range ax.Values {
						vm[existing] = j
					}
					vm[v] = 8
					ax.ValueMap = vm
				}
				ax.Values = append(ax.Values, v)
			}
		}
	}

	totalSize := 1
	for i := len(axes) - 1; i >= 0; i-- {
		ax := &axes[i]
		ax.Stride = totalSize
		defVal := base[ax.Key]
		if ax.ValueMap != nil {
			ax.DefaultIdx = ax.ValueMap[defVal]
		} else {
			for j, existing := range ax.Values {
				if existing == defVal {
					ax.DefaultIdx = j
					break
				}
			}
		}
		totalSize *= len(ax.Values)
	}

	table := make([]uint16, totalSize)
	for _, id := range ids {
		p := byID[id].Properties
		if len(p) != len(base) {
			continue
		}
		flat := 0
		valid := true
		for i, k := range keys {
			v, ok := p[k]
			if !ok {
				valid = false
				break
			}
			ax := &axes[i]
			vi := -1
			if ax.ValueMap != nil {
				if idx, found := ax.ValueMap[v]; found {
					vi = idx
				}
			} else {
				for j, existing := range ax.Values {
					if existing == v {
						vi = j
						break
					}
				}
			}
			if vi < 0 {
				valid = false
				break
			}
			flat += vi * ax.Stride
		}
		if valid && flat < len(table) && table[flat] == 0 {
			table[flat] = id + 1
		}
	}

	return &BlockStateLookup{
		DefaultID:  defaultID,
		SortedKeys: keys,
		Axes:       axes,
		Table:      table,
	}
}

// jsonScanner is a compact, zero-reflection RFC 8259 byte scanner shared by the
// embedded JSON asset loaders in this package (blocks.json and biome_parameters.json).
type jsonScanner struct {
	data     []byte
	pos      int
	unescBuf []byte
}

const jsonMaxDepth = 512

var jsonPow10 = [23]float64{
	1e0, 1e1, 1e2, 1e3, 1e4, 1e5, 1e6, 1e7, 1e8, 1e9, 1e10,
	1e11, 1e12, 1e13, 1e14, 1e15, 1e16, 1e17, 1e18, 1e19, 1e20, 1e21, 1e22,
}

func (s *jsonScanner) skipWS() {
	d := s.data
	i := s.pos
	n := len(d)
	for i < n && d[i] <= ' ' {
		c := d[i]
		if c != ' ' && c != '\n' && c != '\r' && c != '\t' {
			break
		}
		i++
	}
	s.pos = i
}

func (s *jsonScanner) peek() (byte, bool) {
	if s.pos < len(s.data) {
		return s.data[s.pos], true
	}
	return 0, false
}

func (s *jsonScanner) expect(want byte) error {
	if s.pos >= len(s.data) {
		return fmt.Errorf("unexpected EOF, expected %q", want)
	}
	if s.data[s.pos] != want {
		return fmt.Errorf("expected %q, got %q at offset %d", want, s.data[s.pos], s.pos)
	}
	s.pos++
	return nil
}

func (s *jsonScanner) expectEOF() error {
	s.skipWS()
	if s.pos != len(s.data) {
		return fmt.Errorf("unexpected trailing byte %q at offset %d", s.data[s.pos], s.pos)
	}
	return nil
}

func (s *jsonScanner) readNull() bool {
	if s.pos+4 <= len(s.data) &&
		s.data[s.pos] == 'n' &&
		s.data[s.pos+1] == 'u' &&
		s.data[s.pos+2] == 'l' &&
		s.data[s.pos+3] == 'l' {
		s.pos += 4
		return true
	}
	return false
}

func (s *jsonScanner) readStringRaw() ([]byte, bool, error) {
	s.skipWS()
	d := s.data
	n := len(d)
	if s.pos >= n || d[s.pos] != '"' {
		return nil, false, fmt.Errorf("expected '\"' at offset %d", s.pos)
	}
	start := s.pos + 1
	i := start
	for i < n {
		c := d[i]
		if c == '"' {
			s.pos = i + 1
			return d[start:i], false, nil
		}
		if c == '\\' {
			return s.readStringEscaped(start, i)
		}
		if c < 0x20 {
			return nil, false, fmt.Errorf("unescaped control byte 0x%02x in string at offset %d", c, i)
		}
		i++
	}
	return nil, false, fmt.Errorf("unterminated string at offset %d", start-1)
}

func (s *jsonScanner) readStringEscaped(start, firstSlash int) ([]byte, bool, error) {
	d := s.data
	n := len(d)
	buf := append(s.unescBuf[:0], d[start:firstSlash]...)
	i := firstSlash
	for i < n {
		c := d[i]
		if c == '"' {
			s.pos = i + 1
			s.unescBuf = buf
			return buf, true, nil
		}
		if c < 0x20 {
			return nil, true, fmt.Errorf("unescaped control byte 0x%02x in string at offset %d", c, i)
		}
		if c != '\\' {
			buf = append(buf, c)
			i++
			continue
		}
		i++
		if i >= n {
			return nil, true, fmt.Errorf("unterminated escape at offset %d", i-1)
		}
		switch d[i] {
		case '"', '\\', '/':
			buf = append(buf, d[i])
			i++
		case 'b':
			buf = append(buf, '\b')
			i++
		case 'f':
			buf = append(buf, '\f')
			i++
		case 'n':
			buf = append(buf, '\n')
			i++
		case 'r':
			buf = append(buf, '\r')
			i++
		case 't':
			buf = append(buf, '\t')
			i++
		case 'u':
			if i+5 > n {
				return nil, true, fmt.Errorf("truncated \\u escape at offset %d", i-1)
			}
			r1, ok := parseHex4(d[i+1 : i+5])
			if !ok {
				return nil, true, fmt.Errorf("invalid \\u escape at offset %d", i-1)
			}
			i += 5
			if utf16.IsSurrogate(r1) {
				if r1 >= 0xD800 && r1 <= 0xDBFF && i+6 <= n && d[i] == '\\' && d[i+1] == 'u' {
					if r2, ok2 := parseHex4(d[i+2 : i+6]); ok2 && r2 >= 0xDC00 && r2 <= 0xDFFF {
						buf = utf8.AppendRune(buf, utf16.DecodeRune(r1, r2))
						i += 6
						continue
					}
				}
				buf = utf8.AppendRune(buf, unicode.ReplacementChar)
			} else {
				buf = utf8.AppendRune(buf, r1)
			}
		default:
			return nil, true, fmt.Errorf("invalid escape \\%c at offset %d", d[i], i-1)
		}
	}
	return nil, true, fmt.Errorf("unterminated string at offset %d", start-1)
}

func parseHex4(b []byte) (rune, bool) {
	var r rune
	for i := 0; i < 4; i++ {
		c := b[i]
		var v rune
		switch {
		case c >= '0' && c <= '9':
			v = rune(c - '0')
		case c >= 'a' && c <= 'f':
			v = rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			v = rune(c-'A') + 10
		default:
			return 0, false
		}
		r = (r << 4) | v
	}
	return r, true
}

func (s *jsonScanner) readBool() (bool, error) {
	s.skipWS()
	d := s.data
	i := s.pos
	if i+4 <= len(d) && d[i] == 't' && d[i+1] == 'r' && d[i+2] == 'u' && d[i+3] == 'e' {
		s.pos = i + 4
		return true, nil
	}
	if i+5 <= len(d) && d[i] == 'f' && d[i+1] == 'a' && d[i+2] == 'l' && d[i+3] == 's' && d[i+4] == 'e' {
		s.pos = i + 5
		return false, nil
	}
	return false, fmt.Errorf("expected boolean at offset %d", i)
}

func (s *jsonScanner) readInt() (int, error) {
	s.skipWS()
	d := s.data
	n := len(d)
	i := s.pos
	if i >= n {
		return 0, fmt.Errorf("expected integer at EOF")
	}
	neg := false
	if d[i] == '-' {
		neg = true
		i++
		if i >= n {
			return 0, fmt.Errorf("truncated negative integer at offset %d", s.pos)
		}
	}
	start := i
	var val uint64
	if d[i] == '0' {
		i++
		if i < n && d[i] >= '0' && d[i] <= '9' {
			return 0, fmt.Errorf("leading zero in integer at offset %d", s.pos)
		}
	} else if d[i] >= '1' && d[i] <= '9' {
		for i < n && d[i] >= '0' && d[i] <= '9' {
			digit := uint64(d[i] - '0')
			if val > (math.MaxInt64-digit)/10 {
				return 0, fmt.Errorf("integer overflow at offset %d", s.pos)
			}
			val = val*10 + digit
			i++
		}
	} else {
		return 0, fmt.Errorf("expected integer digit at offset %d", i)
	}
	if i == start {
		return 0, fmt.Errorf("expected integer at offset %d", s.pos)
	}
	if i < n && (d[i] == '.' || d[i] == 'e' || d[i] == 'E') {
		return 0, fmt.Errorf("non-integer number at offset %d", s.pos)
	}
	s.pos = i
	if neg {
		return -int(val), nil
	}
	return int(val), nil
}

func (s *jsonScanner) readFloat64() (float64, error) {
	s.skipWS()
	d := s.data
	n := len(d)
	start := s.pos
	i := start
	if i >= n {
		return 0, fmt.Errorf("expected number at EOF")
	}
	neg := false
	if d[i] == '-' {
		neg = true
		i++
		if i >= n {
			return 0, fmt.Errorf("truncated number at offset %d", start)
		}
	}
	var mant uint64
	digits := 0
	fast := true
	if d[i] == '0' {
		i++
		if i < n && d[i] >= '0' && d[i] <= '9' {
			return 0, fmt.Errorf("leading zero in number at offset %d", start)
		}
	} else if d[i] >= '1' && d[i] <= '9' {
		for i < n && d[i] >= '0' && d[i] <= '9' {
			if digits < 15 {
				mant = mant*10 + uint64(d[i]-'0')
			} else {
				fast = false
			}
			digits++
			i++
		}
	} else {
		return 0, fmt.Errorf("expected number at offset %d", start)
	}
	fracDigits := 0
	if i < n && d[i] == '.' {
		i++
		fracStart := i
		for i < n && d[i] >= '0' && d[i] <= '9' {
			if digits < 15 {
				mant = mant*10 + uint64(d[i]-'0')
				if mant != 0 {
					digits++
				}
			} else {
				fast = false
			}
			fracDigits++
			i++
		}
		if i == fracStart {
			return 0, fmt.Errorf("missing fractional digits at offset %d", i)
		}
	}
	if i < n && (d[i] == 'e' || d[i] == 'E') {
		fast = false
		i++
		if i < n && (d[i] == '+' || d[i] == '-') {
			i++
		}
		expStart := i
		for i < n && d[i] >= '0' && d[i] <= '9' {
			i++
		}
		if i == expStart {
			return 0, fmt.Errorf("missing exponent digits at offset %d", i)
		}
	}
	s.pos = i
	if fast && fracDigits < len(jsonPow10) {
		f := float64(mant) / jsonPow10[fracDigits]
		if neg {
			f = -f
		}
		return f, nil
	}
	f, err := strconv.ParseFloat(string(d[start:i]), 64)
	if err != nil {
		return 0, fmt.Errorf("invalid number at offset %d: %w", start, err)
	}
	return f, nil
}

func (s *jsonScanner) skipValue() error {
	return s.skipValueDepth(0)
}

func (s *jsonScanner) skipValueDepth(depth int) error {
	if depth > jsonMaxDepth {
		return fmt.Errorf("JSON nesting depth exceeded at offset %d", s.pos)
	}
	s.skipWS()
	if s.pos >= len(s.data) {
		return fmt.Errorf("unexpected EOF while skipping value")
	}
	switch s.data[s.pos] {
	case '"':
		return s.skipString()
	case '{':
		s.pos++
		s.skipWS()
		if b, ok := s.peek(); ok && b == '}' {
			s.pos++
			return nil
		}
		for {
			s.skipWS()
			if err := s.skipString(); err != nil {
				return err
			}
			s.skipWS()
			if err := s.expect(':'); err != nil {
				return err
			}
			if err := s.skipValueDepth(depth + 1); err != nil {
				return err
			}
			s.skipWS()
			b, ok := s.peek()
			if !ok {
				return fmt.Errorf("unexpected EOF in skipped object")
			}
			if b == ',' {
				s.pos++
				continue
			}
			if b == '}' {
				s.pos++
				return nil
			}
			return fmt.Errorf("expected ',' or '}' in skipped object at offset %d", s.pos)
		}
	case '[':
		s.pos++
		s.skipWS()
		if b, ok := s.peek(); ok && b == ']' {
			s.pos++
			return nil
		}
		for {
			if err := s.skipValueDepth(depth + 1); err != nil {
				return err
			}
			s.skipWS()
			b, ok := s.peek()
			if !ok {
				return fmt.Errorf("unexpected EOF in skipped array")
			}
			if b == ',' {
				s.pos++
				continue
			}
			if b == ']' {
				s.pos++
				return nil
			}
			return fmt.Errorf("expected ',' or ']' in skipped array at offset %d", s.pos)
		}
	case 't':
		_, err := s.readBool()
		return err
	case 'f':
		_, err := s.readBool()
		return err
	case 'n':
		if !s.readNull() {
			return fmt.Errorf("invalid literal at offset %d", s.pos)
		}
		return nil
	default:
		if s.data[s.pos] == '-' || (s.data[s.pos] >= '0' && s.data[s.pos] <= '9') {
			return s.skipNumber()
		}
		return fmt.Errorf("unexpected byte %q at offset %d", s.data[s.pos], s.pos)
	}
}

func (s *jsonScanner) skipString() error {
	d := s.data
	n := len(d)
	if s.pos >= n || d[s.pos] != '"' {
		return fmt.Errorf("expected '\"' at offset %d", s.pos)
	}
	i := s.pos + 1
	for i < n {
		c := d[i]
		if c == '"' {
			s.pos = i + 1
			return nil
		}
		if c < 0x20 {
			return fmt.Errorf("unescaped control byte 0x%02x in string at offset %d", c, i)
		}
		if c == '\\' {
			i++
			if i >= n {
				return fmt.Errorf("unterminated escape at offset %d", i-1)
			}
			switch d[i] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i++
			case 'u':
				if i+5 > n {
					return fmt.Errorf("truncated \\u escape at offset %d", i-1)
				}
				if _, ok := parseHex4(d[i+1 : i+5]); !ok {
					return fmt.Errorf("invalid \\u escape at offset %d", i-1)
				}
				i += 5
			default:
				return fmt.Errorf("invalid escape \\%c at offset %d", d[i], i-1)
			}
			continue
		}
		i++
	}
	return fmt.Errorf("unterminated string at offset %d", s.pos)
}

func (s *jsonScanner) skipNumber() error {
	d := s.data
	n := len(d)
	start := s.pos
	i := start
	if i < n && d[i] == '-' {
		i++
	}
	if i >= n {
		return fmt.Errorf("truncated number at offset %d", start)
	}
	if d[i] == '0' {
		i++
		if i < n && d[i] >= '0' && d[i] <= '9' {
			return fmt.Errorf("leading zero in number at offset %d", start)
		}
	} else if d[i] >= '1' && d[i] <= '9' {
		for i < n && d[i] >= '0' && d[i] <= '9' {
			i++
		}
	} else {
		return fmt.Errorf("expected digit in number at offset %d", i)
	}
	if i < n && d[i] == '.' {
		i++
		fracStart := i
		for i < n && d[i] >= '0' && d[i] <= '9' {
			i++
		}
		if i == fracStart {
			return fmt.Errorf("missing fractional digits at offset %d", i)
		}
	}
	if i < n && (d[i] == 'e' || d[i] == 'E') {
		i++
		if i < n && (d[i] == '+' || d[i] == '-') {
			i++
		}
		expStart := i
		for i < n && d[i] >= '0' && d[i] <= '9' {
			i++
		}
		if i == expStart {
			return fmt.Errorf("missing exponent digits at offset %d", i)
		}
	}
	s.pos = i
	return nil
}

// blockPaletteEntry builds the NBT compound for a block-state ID: {Name,
// Properties} (Properties omitted when empty). Unknown IDs map to air.
//
// Property keys are sorted. nbt.Compound preserves insertion order so that
// encoding is deterministic, but ranging a Go map is not: the same chunk saved
// twice produced different region-file bytes for every block with more than one
// property, which makes a byte-level diff of two saves useless.
func blockPaletteEntry(id uint16) *nbt.Compound {
	s, ok := stateByID(id)
	if !ok {
		s = StateName{Name: "minecraft:air"}
	}
	c := nbt.NewCompound().Set("Name", nbt.String(s.Name))
	if len(s.Properties) > 0 {
		props := nbt.NewCompound()
		if lookup := blockLookupByName[s.Name]; lookup != nil && len(lookup.SortedKeys) == len(s.Properties) {
			for _, k := range lookup.SortedKeys {
				props.Set(k, nbt.String(s.Properties[k]))
			}
		} else {
			keys := make([]string, 0, len(s.Properties))
			for k := range s.Properties {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				props.Set(k, nbt.String(s.Properties[k]))
			}
		}
		c.Set("Properties", props)
	}
	return c
}

// paletteEntryKey is a stable hashable key for deduplicating palette entries by
// (name, properties) during reverse lookup.
type paletteEntryKey struct {
	name string
	sig  string
}

// nameToStateID resolves a block name plus any properties to a state ID,
// mirroring how vanilla reads a palette entry: start from the block's default
// state and apply the properties it recognises, keeping the default's value for
// anything it does not.
//
// It used to return the block's *first* state — blocks.json lists states in
// StateDefinition.getPossibleStates() order, the property cartesian product,
// which has nothing to do with the default. For 642 of 1168 blocks those
// differ, so every caller passing nil got a corner state: redstone ore came out
// permanently lit, a sunflower came out as its own top half, oak stairs came out
// upside down and waterlogged. blocks.json marks the default state and the
// parser was dropping the flag.
//
// ok is false only for a name that is not a block at all.
func nameToStateID(name string, props map[string]string) (uint16, bool) {
	stateByIDOnce.Do(buildStateTable)
	if len(props) == 0 {
		defaultID, ok := defaultByName[name]
		if !ok {
			return StateAir, false
		}
		return defaultID, true
	}
	lookup := blockLookupByName[name]
	if lookup == nil {
		defaultID, ok := defaultByName[name]
		if !ok {
			return StateAir, false
		}
		return defaultID, true
	}
	idx := 0
	for i := range lookup.Axes {
		ax := &lookup.Axes[i]
		valIdx := ax.DefaultIdx
		if override, present := props[ax.Key]; present {
			if ax.ValueMap != nil {
				vi, ok := ax.ValueMap[override]
				if !ok {
					return lookup.DefaultID, true
				}
				valIdx = vi
			} else {
				found := -1
				for j, v := range ax.Values {
					if v == override {
						found = j
						break
					}
				}
				if found < 0 {
					return lookup.DefaultID, true
				}
				valIdx = found
			}
		}
		idx += valIdx * ax.Stride
	}
	if idx < len(lookup.Table) {
		if encoded := lookup.Table[idx]; encoded != 0 {
			return encoded - 1, true
		}
	}
	return lookup.DefaultID, true
}

func propsMatchOverlay(cand, base, overrides map[string]string) bool {
	if len(cand) != len(base) {
		return false
	}
	for k, baseVal := range base {
		want := baseVal
		if override, present := overrides[k]; present {
			want = override
		}
		if cand[k] != want {
			return false
		}
	}
	return true
}

func propsMatch(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
