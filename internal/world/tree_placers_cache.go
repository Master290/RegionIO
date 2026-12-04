package world

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"regionio/internal/worldgen"
)

// Static block-state tables for tree, decorator, leaf-distance, and vegetation
// patch hot paths, built once from stateByIDTable.
const (
	treeFlagVine uint16 = 1 << iota
	treeFlagPersistentLeaf
	treeFlagWaterSource
	treeFlagWaterFluid
	treeFlagHasWaterlogged
	treeFlagEdgeCare
	treeFlagGlowLichen
	treeFlagGlowLichenWaterlogged
	treeFlagHasAxis
	treeFlagKelp
	treeFlagKelpPlant
	treeFlagPaleHangingMoss
)

const (
	tfLeaf uint16 = 1 << iota
	tfReplaceableByTrees
	tfLog
	tfReplaceableByMushrooms
	tfCannotSupportKelp
	tfCannotSupportSeagrass
	tfSupportsBamboo
	tfBeneathBambooPodzol
	tfSupportsVegetation
	tfSupportsMangrovePropagule
	tfReplaceable
	tfCorals
)

var (
	treeStaticOnce          sync.Once
	treeStaticFlags         [totalBlockStates]uint16
	treeLeafStoredDist      [totalBlockStates]uint8
	treeLeafStateIdx        [totalBlockStates]uint16 // 1-based index into treeLeafDistVariants
	treeLeafDistVariants    [][8]uint16
	treeWaterlogIdx         [totalBlockStates]uint16 // 1-based index into treeWaterlogVariants
	treeWaterlogVariants    [][2]uint16              // [0]=false, [1]=true
	treeAxisIdx             [totalBlockStates]uint16 // 1-based index into treeAxisVariants
	treeAxisVariants        [][3]uint16              // [0]=x, [1]=y, [2]=z
	treeDoublePlantUpper    [totalBlockStates]uint16 // lower -> upper state ID
	treePaleMossProps       [totalBlockStates]uint16 // bit0=isCarpet, bit1=bottom, bits2..9=4x2bit sides
	treePaleMossTable       [2][3][3][3][3]uint16    // [bottom][n][e][s][w] -> stateID
	treePaleMossTableReady  bool
	treeMushroomBlockIdx    [totalBlockStates]uint8 // 1..3
	treeMushroomBaseBits    [totalBlockStates]uint8 // bit0=down, bit1=up
	treeMushroomFaceTable   [4][64]uint16           // [idx][down|up<<1|west<<2|east<<3|north<<4|south<<5]
	treeStateGlowLichenMin  uint16                  = totalBlockStates - 1
	treeStateGlowLichenMax  uint16
	treeStateVineEast       uint16
	treeStateVineWest       uint16
	treeStateVineNorth      uint16
	treeStateVineSouth      uint16
	treeStateVineOK         bool
	treeStateBeeNestSouth   uint16
	treeStateBeeNestOK      bool
	treeStateCocoa          [4][3]uint16 // [north,east,south,west][age 0..2]
	treeStateCocoaOK        bool
	treeStateCreakingHeart  uint16
	treeStateCreakingOK     bool
	treeStatePaleHangBody   uint16
	treeStatePaleHangTip    uint16
	treeStatePaleHangOK     bool
	treeStateKelpPlant      uint16
	treeStateKelpPlantOK    bool
	treeStateKelpHead       [26]uint16
	treeStateSeagrass       uint16
	treeStateSeagrassOK     bool
	treeStateTallSeagrassLo uint16
	treeStateTallSeagrassHi uint16
	treeStateTallSeagrassOK bool
	treeStateSeaPickle      [5]uint16
	treeStatePodzol         uint16
	treeStatePodzolOK       bool
	treeStateBambooStalk    uint16
	treeStateBambooTopLarge uint16
	treeStateBambooMidLarge uint16
	treeStateBambooSmall    uint16
)

func paleMossSideCode(s string) uint8 {
	switch s {
	case "low":
		return 1
	case "tall":
		return 2
	default:
		return 0
	}
}

func initTreeStaticTables() {
	treeStaticOnce.Do(func() {
		stateByIDOnce.Do(buildStateTable)
		treeLeafDistVariants = make([][8]uint16, 0, 512)
		treeWaterlogVariants = make([][2]uint16, 0, 2048)
		treeAxisVariants = make([][3]uint16, 0, 256)

		mushroomNames := [3]string{
			"minecraft:red_mushroom_block",
			"minecraft:brown_mushroom_block",
			"minecraft:mushroom_stem",
		}
		mushroomNameToIdx := map[string]uint8{
			mushroomNames[0]: 1,
			mushroomNames[1]: 2,
			mushroomNames[2]: 3,
		}

		for id := 0; id < totalBlockStates; id++ {
			st := stateByIDTable[id]
			if st.Name == "" {
				continue
			}
			var fl uint16
			switch st.Name {
			case "minecraft:vine":
				fl |= treeFlagVine
			case "minecraft:water":
				fl |= treeFlagWaterFluid
				if st.Properties["level"] == "0" {
					fl |= treeFlagWaterSource
				}
			case "minecraft:kelp":
				fl |= treeFlagWaterFluid | treeFlagKelp
			case "minecraft:kelp_plant":
				fl |= treeFlagWaterFluid | treeFlagKelpPlant
			case "minecraft:seagrass", "minecraft:tall_seagrass", "minecraft:bubble_column":
				fl |= treeFlagWaterFluid
			case "minecraft:glow_lichen":
				fl |= treeFlagGlowLichen
				if st.Properties["waterlogged"] == "true" {
					fl |= treeFlagGlowLichenWaterlogged
				}
				if uint16(id) < treeStateGlowLichenMin {
					treeStateGlowLichenMin = uint16(id)
				}
				if uint16(id) > treeStateGlowLichenMax {
					treeStateGlowLichenMax = uint16(id)
				}
			case "minecraft:pale_moss_carpet":
				fl |= treeFlagEdgeCare
				bIdx := uint16(0)
				if st.Properties["bottom"] == "true" {
					bIdx = 1
				}
				n := paleMossSideCode(st.Properties["north"])
				e := paleMossSideCode(st.Properties["east"])
				s := paleMossSideCode(st.Properties["south"])
				w := paleMossSideCode(st.Properties["west"])
				treePaleMossTable[bIdx][n][e][s][w] = uint16(id)
				treePaleMossTableReady = true
				treePaleMossProps[id] = 1 | (bIdx << 1) | (uint16(n) << 2) | (uint16(e) << 4) | (uint16(s) << 6) | (uint16(w) << 8)
			case "minecraft:pale_hanging_moss":
				fl |= treeFlagEdgeCare | treeFlagPaleHangingMoss
			}

			if len(st.Properties) > 0 {
				if st.Properties["persistent"] == "true" {
					fl |= treeFlagPersistentLeaf
				}
				if wl, hasWL := st.Properties["waterlogged"]; hasWL {
					fl |= treeFlagHasWaterlogged
					if wl == "true" {
						fl |= treeFlagWaterFluid
					}
					merged := make(map[string]string, len(st.Properties))
					for k, v := range st.Properties {
						merged[k] = v
					}
					var pair [2]uint16
					merged["waterlogged"] = "false"
					if rid, ok := nameToStateID(st.Name, merged); ok {
						pair[0] = rid
					} else {
						pair[0] = uint16(id)
					}
					merged["waterlogged"] = "true"
					if rid, ok := nameToStateID(st.Name, merged); ok {
						pair[1] = rid
					} else {
						pair[1] = uint16(id)
					}
					treeWaterlogVariants = append(treeWaterlogVariants, pair)
					treeWaterlogIdx[id] = uint16(len(treeWaterlogVariants))
				}
				if distStr, hasDist := st.Properties["distance"]; hasDist {
					if d, err := strconv.Atoi(distStr); err == nil && d >= 1 && d <= 7 {
						treeLeafStoredDist[id] = uint8(d)
						merged := make(map[string]string, len(st.Properties))
						for k, v := range st.Properties {
							merged[k] = v
						}
						var variants [8]uint16
						for dv := 1; dv <= 7; dv++ {
							merged["distance"] = strconv.Itoa(dv)
							if rid, ok := nameToStateID(st.Name, merged); ok {
								variants[dv] = rid
							}
						}
						treeLeafDistVariants = append(treeLeafDistVariants, variants)
						treeLeafStateIdx[id] = uint16(len(treeLeafDistVariants))
					}
				}
				if _, hasAxis := st.Properties["axis"]; hasAxis {
					fl |= treeFlagHasAxis
					merged := make(map[string]string, len(st.Properties))
					for k, v := range st.Properties {
						merged[k] = v
					}
					var axes [3]uint16
					for ai, av := range [3]string{"x", "y", "z"} {
						merged["axis"] = av
						if rid, ok := nameToStateID(st.Name, merged); ok {
							axes[ai] = rid
						} else {
							axes[ai] = uint16(id)
						}
					}
					treeAxisVariants = append(treeAxisVariants, axes)
					treeAxisIdx[id] = uint16(len(treeAxisVariants))
				}
				if half, hasHalf := st.Properties["half"]; hasHalf {
					if half == "lower" || half == "upper" {
						fl |= treeFlagEdgeCare
					}
					if half == "lower" {
						merged := make(map[string]string, len(st.Properties))
						for k, v := range st.Properties {
							merged[k] = v
						}
						merged["half"] = "upper"
						if rid, ok := nameToStateID(st.Name, merged); ok {
							treeDoublePlantUpper[id] = rid
						}
					}
				}
				if mIdx := mushroomNameToIdx[st.Name]; mIdx != 0 {
					var bits uint8
					if st.Properties["down"] == "true" {
						bits |= 1
					}
					if st.Properties["up"] == "true" {
						bits |= 2
					}
					treeMushroomBlockIdx[id] = mIdx
					treeMushroomBaseBits[id] = bits
					mask := bits
					if st.Properties["west"] == "true" {
						mask |= 4
					}
					if st.Properties["east"] == "true" {
						mask |= 8
					}
					if st.Properties["north"] == "true" {
						mask |= 16
					}
					if st.Properties["south"] == "true" {
						mask |= 32
					}
					treeMushroomFaceTable[mIdx][mask] = uint16(id)
				}
			}
			treeStaticFlags[id] = fl
		}

		// Constant block-state IDs used across decorators and vegetation features.
		vE, okE := nameToStateID("minecraft:vine", map[string]string{"east": "true", "north": "false", "south": "false", "up": "false", "west": "false"})
		vW, okW := nameToStateID("minecraft:vine", map[string]string{"east": "false", "north": "false", "south": "false", "up": "false", "west": "true"})
		vN, okN := nameToStateID("minecraft:vine", map[string]string{"east": "false", "north": "true", "south": "false", "up": "false", "west": "false"})
		vS, okS := nameToStateID("minecraft:vine", map[string]string{"east": "false", "north": "false", "south": "true", "up": "false", "west": "false"})
		treeStateVineEast, treeStateVineWest, treeStateVineNorth, treeStateVineSouth = vE, vW, vN, vS
		treeStateVineOK = okE && okW && okN && okS

		treeStateBeeNestSouth, treeStateBeeNestOK = nameToStateID("minecraft:bee_nest", map[string]string{"facing": "south", "honey_level": "0"})

		cocoaOK := true
		for di, facing := range [4]string{"north", "east", "south", "west"} {
			for age := 0; age < 3; age++ {
				id, ok := nameToStateID("minecraft:cocoa", map[string]string{"age": strconv.Itoa(age), "facing": facing})
				if !ok {
					cocoaOK = false
				}
				treeStateCocoa[di][age] = id
			}
		}
		treeStateCocoaOK = cocoaOK

		treeStateCreakingHeart, treeStateCreakingOK = nameToStateID("minecraft:creaking_heart", map[string]string{
			"axis":                 "y",
			"creaking_heart_state": "dormant",
			"natural":              "true",
		})

		pb, okPB := nameToStateID("minecraft:pale_hanging_moss", map[string]string{"tip": "false"})
		pt, okPT := nameToStateID("minecraft:pale_hanging_moss", map[string]string{"tip": "true"})
		treeStatePaleHangBody, treeStatePaleHangTip = pb, pt
		treeStatePaleHangOK = okPB && okPT

		treeStateKelpPlant, treeStateKelpPlantOK = nameToStateID("minecraft:kelp_plant", nil)
		for age := 0; age < len(treeStateKelpHead); age++ {
			if id, ok := nameToStateID("minecraft:kelp", map[string]string{"age": strconv.Itoa(age)}); ok {
				treeStateKelpHead[age] = id
			}
		}

		treeStateSeagrass, treeStateSeagrassOK = nameToStateID("minecraft:seagrass", nil)
		lo, okLo := nameToStateID("minecraft:tall_seagrass", map[string]string{"half": "lower"})
		hi, okHi := nameToStateID("minecraft:tall_seagrass", map[string]string{"half": "upper"})
		treeStateTallSeagrassLo, treeStateTallSeagrassHi = lo, hi
		treeStateTallSeagrassOK = okLo && okHi

		for p := 1; p <= 4; p++ {
			if id, ok := nameToStateID("minecraft:sea_pickle", map[string]string{"pickles": strconv.Itoa(p), "waterlogged": "true"}); ok {
				treeStateSeaPickle[p] = id
			}
		}

		treeStatePodzol, treeStatePodzolOK = nameToStateID("minecraft:podzol", nil)
		treeStateBambooStalk, _ = nameToStateID("minecraft:bamboo", map[string]string{"age": "1", "leaves": "none", "stage": "0"})
		treeStateBambooTopLarge, _ = nameToStateID("minecraft:bamboo", map[string]string{"age": "1", "leaves": "large", "stage": "1"})
		treeStateBambooMidLarge, _ = nameToStateID("minecraft:bamboo", map[string]string{"age": "1", "leaves": "large", "stage": "0"})
		treeStateBambooSmall, _ = nameToStateID("minecraft:bamboo", map[string]string{"age": "1", "leaves": "small", "stage": "0"})
	})
}

type compiledStateProviderKind uint8

const (
	cspFallback compiledStateProviderKind = iota
	cspSimple
	cspWeighted
	cspRuleBased
)

type compiledWeightedEntry struct {
	weight  int
	stateID uint16
}

type compiledRuleEntry struct {
	predicate json.RawMessage
	then      *compiledStateProvider
}

type compiledStateProvider struct {
	kind        compiledStateProviderKind
	spec        worldgen.StateProviderSpec
	simpleID    uint16
	weighted    []compiledWeightedEntry
	totalWeight int
	rules       []compiledRuleEntry
	fallback    *compiledStateProvider
}

type compiledMangroveRootPlacer struct {
	typ              string
	trunkOffsetY     worldgen.NestedIntProvider
	hasTrunkOffset   bool
	maxRootWidth     int
	maxRootLength    int
	randomSkewChance float32
	canGrowThrough   *[totalBlockStates]bool
	muddyRootsIn     *[totalBlockStates]bool
	rootProv         *compiledStateProvider
	muddyProv        *compiledStateProvider
	hasAbove         bool
	aboveProv        *compiledStateProvider
	aboveChance      float32
	parseErr         error
	fullCompileErr   error
	fullCompiled     bool
	compileOnceMu    sync.Mutex
}

type treeFeatureCache struct {
	set      *worldgen.FeatureSet
	tagFlags [totalBlockStates]uint16

	provMu    sync.RWMutex
	provCache map[string]*compiledStateProvider

	blockListMu    sync.RWMutex
	blockListCache map[string]*[totalBlockStates]bool

	mangroveMu    sync.RWMutex
	mangroveCache map[string]*compiledMangroveRootPlacer

	coralBlocksOnce sync.Once
	coralBlockIDs   []uint16
	coralIDs        []uint16
	wallCoralIDs    [4][]uint16 // [north, east, south, west]
}

var (
	defaultTreeFeatureCache atomic.Pointer[treeFeatureCache]
	treeFeatureCacheMu      sync.RWMutex
	treeFeatureCaches       = map[*worldgen.FeatureSet]*treeFeatureCache{}
)

func getTreeFeatureCache(set *worldgen.FeatureSet) *treeFeatureCache {
	initTreeStaticTables()
	if cur := defaultTreeFeatureCache.Load(); cur != nil && cur.set == set {
		return cur
	}
	treeFeatureCacheMu.RLock()
	c := treeFeatureCaches[set]
	treeFeatureCacheMu.RUnlock()
	if c != nil {
		return c
	}

	built := &treeFeatureCache{
		set:            set,
		provCache:      make(map[string]*compiledStateProvider, 64),
		blockListCache: make(map[string]*[totalBlockStates]bool, 16),
		mangroveCache:  make(map[string]*compiledMangroveRootPlacer, 4),
	}
	if set != nil {
		tagSpecs := [...]struct {
			name string
			bit  uint16
		}{
			{"minecraft:leaves", tfLeaf},
			{"minecraft:replaceable_by_trees", tfReplaceableByTrees},
			{"minecraft:logs", tfLog},
			{"minecraft:replaceable_by_mushrooms", tfReplaceableByMushrooms},
			{"minecraft:cannot_support_kelp", tfCannotSupportKelp},
			{"minecraft:cannot_support_seagrass", tfCannotSupportSeagrass},
			{"minecraft:supports_bamboo", tfSupportsBamboo},
			{"minecraft:beneath_bamboo_podzol_replaceable", tfBeneathBambooPodzol},
			{"minecraft:supports_vegetation", tfSupportsVegetation},
			{"minecraft:supports_mangrove_propagule", tfSupportsMangrovePropagule},
			{"minecraft:replaceable", tfReplaceable},
			{"minecraft:corals", tfCorals},
		}
		for _, ts := range tagSpecs {
			if tbl := getBlockTagStateTable(set, ts.name); tbl != nil {
				for id := 0; id < totalBlockStates; id++ {
					if tbl[id] {
						built.tagFlags[id] |= ts.bit
					}
				}
			}
		}
	}

	treeFeatureCacheMu.Lock()
	if existing := treeFeatureCaches[set]; existing != nil {
		treeFeatureCacheMu.Unlock()
		return existing
	}
	treeFeatureCaches[set] = built
	treeFeatureCacheMu.Unlock()
	defaultTreeFeatureCache.CompareAndSwap(nil, built)
	return built
}

func (c *treeFeatureCache) initCorals() {
	c.coralBlocksOnce.Do(func() {
		if c.set == nil {
			return
		}
		for _, name := range flattenBlockTag(c.set, "minecraft:coral_blocks", nil) {
			if id, ok := nameToStateID(name, nil); ok {
				c.coralBlockIDs = append(c.coralBlockIDs, id)
			} else {
				c.coralBlockIDs = append(c.coralBlockIDs, 0)
			}
		}
		for _, name := range flattenBlockTag(c.set, "minecraft:corals", nil) {
			if id, ok := nameToStateID(name, nil); ok {
				c.coralIDs = append(c.coralIDs, id)
			} else {
				c.coralIDs = append(c.coralIDs, 0)
			}
		}
		wallNames := flattenBlockTag(c.set, "minecraft:wall_corals", nil)
		facings := [4]string{"north", "east", "south", "west"}
		for fi, f := range facings {
			ids := make([]uint16, len(wallNames))
			for i, name := range wallNames {
				if id, ok := nameToStateID(name, map[string]string{"facing": f, "waterlogged": "true"}); ok {
					ids[i] = id
				}
			}
			c.wallCoralIDs[fi] = ids
		}
	})
}

func (c *treeFeatureCache) compileStateProviderSpec(spec worldgen.StateProviderSpec) *compiledStateProvider {
	switch spec.Type {
	case "simple":
		if id, ok := nameToStateID(spec.State.Name, spec.State.Properties); ok {
			return &compiledStateProvider{kind: cspSimple, spec: spec, simpleID: id}
		}
	case "weighted":
		total := 0
		entries := make([]compiledWeightedEntry, 0, len(spec.Entries))
		allOK := true
		for _, e := range spec.Entries {
			id, ok := nameToStateID(e.State.Name, e.State.Properties)
			if !ok {
				allOK = false
				break
			}
			total += e.Weight
			entries = append(entries, compiledWeightedEntry{weight: e.Weight, stateID: id})
		}
		if allOK && total > 0 {
			return &compiledStateProvider{kind: cspWeighted, spec: spec, weighted: entries, totalWeight: total}
		}
	case "rule_based":
		rules := make([]compiledRuleEntry, len(spec.Rules))
		allOK := true
		for i, rule := range spec.Rules {
			thenP, err := c.getCompiledStateProvider(rule.Then)
			if err != nil {
				allOK = false
				break
			}
			rules[i] = compiledRuleEntry{predicate: rule.Predicate, then: thenP}
		}
		if allOK {
			var fb *compiledStateProvider
			if spec.Fallback != nil {
				fb = c.compileStateProviderSpec(*spec.Fallback)
			}
			return &compiledStateProvider{kind: cspRuleBased, spec: spec, rules: rules, fallback: fb}
		}
	}
	return &compiledStateProvider{kind: cspFallback, spec: spec}
}

func (c *treeFeatureCache) getCompiledStateProvider(raw json.RawMessage) (*compiledStateProvider, error) {
	key := string(raw)
	c.provMu.RLock()
	if p, ok := c.provCache[key]; ok {
		c.provMu.RUnlock()
		return p, nil
	}
	c.provMu.RUnlock()

	spec, err := c.set.StateProvider(raw)
	if err != nil {
		return nil, err
	}
	p := c.compileStateProviderSpec(spec)
	c.provMu.Lock()
	if existing, ok := c.provCache[key]; ok {
		c.provMu.Unlock()
		return existing, nil
	}
	c.provCache[key] = p
	c.provMu.Unlock()
	return p, nil
}

func (c *treeFeatureCache) getBlockListOrTagTable(raw json.RawMessage) (*[totalBlockStates]bool, error) {
	key := string(raw)
	c.blockListMu.RLock()
	if tbl, ok := c.blockListCache[key]; ok {
		c.blockListMu.RUnlock()
		return tbl, nil
	}
	c.blockListMu.RUnlock()

	entries, err := parseBlockListOrTag(raw)
	if err != nil {
		return nil, err
	}
	stateByIDOnce.Do(buildStateTable)
	tbl := new([totalBlockStates]bool)
	for _, entry := range entries {
		if strings.HasPrefix(entry, "#") {
			if tagTbl := getBlockTagStateTable(c.set, entry); tagTbl != nil {
				for id := 0; id < totalBlockStates; id++ {
					if tagTbl[id] {
						tbl[id] = true
					}
				}
			}
		} else {
			for _, id := range idsByName[entry] {
				if int(id) < totalBlockStates {
					tbl[id] = true
				}
			}
		}
	}
	c.blockListMu.Lock()
	if existing, ok := c.blockListCache[key]; ok {
		c.blockListMu.Unlock()
		return existing, nil
	}
	c.blockListCache[key] = tbl
	c.blockListMu.Unlock()
	return tbl, nil
}

func (c *treeFeatureCache) getMangroveRootPlacer(raw json.RawMessage) (*compiledMangroveRootPlacer, error) {
	key := string(raw)
	c.mangroveMu.RLock()
	if m, ok := c.mangroveCache[key]; ok {
		c.mangroveMu.RUnlock()
		return m, m.parseErr
	}
	c.mangroveMu.RUnlock()

	var cfg mangroveRootPlacerConfig
	m := &compiledMangroveRootPlacer{}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		m.parseErr = err
		return nil, err
	}
	m.typ = cfg.Type
	m.maxRootWidth = cfg.MangroveRootPlacement.MaxRootWidth
	m.maxRootLength = cfg.MangroveRootPlacement.MaxRootLength
	m.randomSkewChance = cfg.MangroveRootPlacement.RandomSkewChance
	if len(cfg.TrunkOffsetY) > 0 {
		var dummy worldgen.TreeTrunkPlacer
		dummy.Fields = map[string]json.RawMessage{"trunk_offset_y": cfg.TrunkOffsetY}
		if prov, ok, err := dummy.Provider("trunk_offset_y"); err == nil && ok {
			m.trunkOffsetY = prov
			m.hasTrunkOffset = true
		}
	}
	if cfg.Type == "minecraft:mangrove_root_placer" {
		if tbl, err := c.getBlockListOrTagTable(cfg.MangroveRootPlacement.CanGrowThrough); err == nil {
			m.canGrowThrough = tbl
		} else {
			m.fullCompileErr = err
		}
		if m.fullCompileErr == nil {
			if tbl, err := c.getBlockListOrTagTable(cfg.MangroveRootPlacement.MuddyRootsIn); err == nil {
				m.muddyRootsIn = tbl
			} else {
				m.fullCompileErr = err
			}
		}
		if m.fullCompileErr == nil {
			if p, err := c.getCompiledStateProvider(cfg.RootProvider); err == nil {
				m.rootProv = p
			} else {
				m.fullCompileErr = err
			}
		}
		if m.fullCompileErr == nil {
			if p, err := c.getCompiledStateProvider(cfg.MangroveRootPlacement.MuddyRootsProvider); err == nil {
				m.muddyProv = p
			} else {
				m.fullCompileErr = err
			}
		}
		if m.fullCompileErr == nil && cfg.AboveRootPlacement != nil {
			m.hasAbove = true
			m.aboveChance = cfg.AboveRootPlacement.AboveRootPlacementChance
			if p, err := c.getCompiledStateProvider(cfg.AboveRootPlacement.AboveRootProvider); err == nil {
				m.aboveProv = p
			} else {
				m.fullCompileErr = err
			}
		}
		m.fullCompiled = true
	}

	c.mangroveMu.Lock()
	if existing, ok := c.mangroveCache[key]; ok {
		c.mangroveMu.Unlock()
		return existing, existing.parseErr
	}
	c.mangroveCache[key] = m
	c.mangroveMu.Unlock()
	return m, nil
}

func (r *decorationRegion) sampleCompiledStateProvider(set *worldgen.FeatureSet, p *compiledStateProvider, random worldgen.RandomSource, position worldgen.FeaturePosition) (uint16, error) {
	switch p.kind {
	case cspSimple:
		return p.simpleID, nil
	case cspWeighted:
		roll := int(random.NextIntN(int32(p.totalWeight)))
		for _, e := range p.weighted {
			if roll < e.weight {
				return e.stateID, nil
			}
			roll -= e.weight
		}
		return 0, fmt.Errorf("world: state provider %q produced no state", p.spec.Type)
	default:
		state, ok, err := r.sampleOptionalCompiledStateProvider(set, p, random, position)
		if err != nil {
			return 0, err
		}
		if !ok {
			return r.getBlock(position.X, position.Y, position.Z), nil
		}
		return state, nil
	}
}

func (r *decorationRegion) sampleOptionalCompiledStateProvider(set *worldgen.FeatureSet, p *compiledStateProvider, random worldgen.RandomSource, position worldgen.FeaturePosition) (uint16, bool, error) {
	switch p.kind {
	case cspSimple:
		return p.simpleID, true, nil
	case cspWeighted:
		roll := int(random.NextIntN(int32(p.totalWeight)))
		for _, e := range p.weighted {
			if roll < e.weight {
				return e.stateID, true, nil
			}
			roll -= e.weight
		}
		return 0, false, fmt.Errorf("world: state provider %q produced no state", p.spec.Type)
	case cspRuleBased:
		for _, rule := range p.rules {
			matched, err := r.testBlockPredicate(set, rule.predicate, position)
			if err != nil {
				return 0, false, err
			}
			if !matched {
				continue
			}
			state, err := r.sampleCompiledStateProvider(set, rule.then, random, position)
			return state, err == nil, err
		}
		if p.fallback != nil {
			state, err := r.sampleCompiledStateProvider(set, p.fallback, random, position)
			return state, err == nil, err
		}
		return 0, false, nil
	default:
		return r.sampleOptionalStateProvider(set, p.spec, random, position)
	}
}

func stateWithAxisFast(state uint16, axis string) uint16 {
	initTreeStaticTables()
	if int(state) < totalBlockStates {
		if ai := treeAxisIdx[state]; ai != 0 {
			switch axis {
			case "x":
				return treeAxisVariants[ai-1][0]
			case "y":
				return treeAxisVariants[ai-1][1]
			case "z":
				return treeAxisVariants[ai-1][2]
			}
		}
	}
	return state
}

func parseBlockListOrTag(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if raw[0] == '"' {
		var single string
		if err := json.Unmarshal(raw, &single); err != nil {
			return nil, err
		}
		return []string{single}, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	return list, nil
}

func isWaterFluidState(id uint16) bool {
	initTreeStaticTables()
	return int(id) < totalBlockStates && treeStaticFlags[id]&treeFlagWaterFluid != 0
}

func isWaterSourceState(id uint16) bool {
	initTreeStaticTables()
	return int(id) < totalBlockStates && treeStaticFlags[id]&treeFlagWaterSource != 0
}
