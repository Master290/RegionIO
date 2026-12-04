package world

import (
	"strings"
	"sync"

	"regionio/internal/nbt"
	"regionio/internal/worldgen"
)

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
